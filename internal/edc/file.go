package edc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	fileUsage   = "edc file [options] <path...>"
	fileProbeID = "file"
	// fileDefaultTimeout는 모든 경로를 합친 제한 시간이다. 응답하지 않는 NFS나 FUSE mount에서도 명령이 끝나게 한다.
	fileDefaultTimeout = 10 * time.Second
	// fileLinkHops는 symlink를 따라가는 최대 단계다. Linux의 ELOOP 기준과 같다.
	fileLinkHops = 40
)

// fileLinkHop은 symlink 한 단계다. Target은 link에 적힌 그대로다.
type fileLinkHop struct {
	Link   string `json:"link"`
	Target string `json:"target"`
}

// fileSettings는 경로마다 fileFacts에 옮겨 적는 명령 옵션이다.
type fileSettings struct {
	single, full, hash, verbose, redact bool
}

// fileEntry는 경로 하나의 결과와, JSON에는 없이 화면에만 그리는 부분이다.
type fileEntry struct {
	result   Result
	sections []fileSection
	// head는 화면에 그릴 앞부분이다. 읽지 않았거나 --redact면 nil이다.
	head  *fileHeadView
	magic fileMagic
	// size는 여러 경로 화면의 크기 칸이다. 일반 파일(또는 일반 파일을 가리키는 link)만 hasSize다.
	size    int64
	hasSize bool
	// column은 여러 경로 화면의 종류 칸, finding은 그 줄에 붙는 가장 중요한 사실이다.
	column  string
	finding string
	// dirSummary와 dirFinding은 디렉터리 요약이다. 디렉터리가 아니면 비어 있다.
	dirSummary string
	dirFinding string
}

func runFile(args []string, version string) int {
	return runFileWith(args, version, defaultFileSources(), os.Stdout)
}

func runFileWith(args []string, version string, src *fileSources, stdout io.Writer) int {
	options := configuredCommon(fileDefaultTimeout)
	set := newFlagSet("file")
	set.SetOutput(os.Stderr)
	bindCommon(set, &options)
	full := set.Bool("full", false, T("command.file.option.full"))
	hash := set.Bool("hash", false, T("command.file.option.hash"))
	if err := parseReordered(set, args); err != nil {
		return 2
	}
	paths := set.Args()
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, T("cli.usage", fileUsage))
		return 2
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), options.timeout)
	defer cancel()
	settings := fileSettings{single: len(paths) == 1, full: *full, hash: *hash, verbose: options.verbose, redact: options.redact}
	entries := fileExamineAll(ctx, paths, src, settings, options.timeout)
	results := make([]Result, len(entries))
	for index, entry := range entries {
		results[index] = entry.result
	}
	if options.jsonPath != "" {
		return emit(options, buildReport(version, started, map[string]interface{}{"paths": paths}, results, options.redact))
	}
	style := textStyle{}
	if file, ok := stdout.(*os.File); ok {
		style = newTextStyle(richEnabled(file))
	}
	printFileTerminal(stdout, entries, style)
	return exitCode(results)
}

// fileExamineAll은 경로를 인자 순서대로 하나씩 본다. 경로마다 goroutine을 두고 ctx를 기다려, 응답하지 않는 파일 시스템에 걸린
// 경로는 skip으로 두고 넘어간다. 걸린 goroutine은 기다리지 않는다. 그 goroutine은 자기 채널에만 쓰므로 결과에 섞이지 않는다.
func fileExamineAll(ctx context.Context, paths []string, src *fileSources, settings fileSettings, timeout time.Duration) []fileEntry {
	entries := make([]fileEntry, 0, len(paths))
	for _, path := range paths {
		if ctx.Err() != nil {
			entries = append(entries, fileSkipped(path, T("file.not_started", timeout)))
			continue
		}
		done := make(chan fileEntry, 1)
		go func() { done <- fileExamine(ctx, path, src, settings) }()
		select {
		case entry := <-done:
			entries = append(entries, entry)
		case <-ctx.Done():
			select {
			case entry := <-done:
				entries = append(entries, entry)
			default:
				entries = append(entries, fileSkipped(path, T("file.no_answer", timeout)))
			}
		}
	}
	return entries
}

func fileSkipped(path, summary string) fileEntry {
	return fileEntry{result: Result{Probe: fileProbeID, Status: StatusSkip, StartedAt: time.Now().UTC(), Summary: summary,
		Metrics: map[string]interface{}{"path": path}}}
}

// fileExamine은 경로 하나의 결과를 만든다. identity, header, 검사기 순서다.
func fileExamine(ctx context.Context, path string, src *fileSources, settings fileSettings) fileEntry {
	started := time.Now()
	entry := fileEntry{result: Result{Probe: fileProbeID, StartedAt: started.UTC(), Metrics: map[string]interface{}{"path": path}}}
	fileExamineInto(ctx, &entry, src, settings)
	entry.result.DurationMS = time.Since(started).Milliseconds()
	return entry
}

func fileExamineInto(ctx context.Context, entry *fileEntry, src *fileSources, settings fileSettings) {
	result := &entry.result
	path, _ := result.Metrics["path"].(string)
	facts, err := fileIdentify(path, src)
	if err != nil {
		if fileOpenMissing(ctx, entry, path, src, settings, err) {
			return
		}
		result.Status, result.Summary = StatusFail, err.Error()
		result.Error = &DiagnosticError{Kind: "lstat", Message: err.Error()}
		return
	}
	facts.Single, facts.Full, facts.Hash, facts.Verbose, facts.Redact = settings.single, settings.full, settings.hash, settings.verbose, settings.redact
	result.Metrics["kind"] = facts.Kind
	if facts.RealPath != "" {
		result.Metrics["real_path"] = facts.RealPath
	}
	if facts.Kind == "symlink" {
		chain, problem := fileSymlinkChain(path, src)
		result.Metrics["symlink_chain"] = chain
		if problem != "" {
			result.Warnings = append(result.Warnings, problem)
		}
	}
	switch {
	case facts.Kind == "regular":
		entry.size, entry.hasSize = facts.Info.Size(), true
	case facts.Kind == "symlink" && facts.Target != nil && facts.Target.Mode().IsRegular():
		entry.size, entry.hasSize = facts.Target.Size(), true
	}
	fileExamineHead(facts, result, entry)
	fileRunInspectors(ctx, facts, result, &entry.sections)
	if facts.Kind == "directory" {
		fileDirSummarize(ctx, facts, result, entry)
	}
	entry.column = fileSummary(facts)
	result.Summary = entry.column
	if entry.dirSummary != "" {
		result.Summary += " · " + entry.dirSummary
	}
	switch {
	case len(result.Warnings) > 0:
		entry.finding = firstLine(result.Warnings[0])
	case entry.dirFinding != "":
		entry.finding = strings.TrimSpace(entry.dirSummary + " · " + entry.dirFinding)
	default:
		entry.finding = facts.TypeDetail
	}
	result.Status = StatusPass
	if len(result.Warnings) > 0 {
		result.Status = StatusWarn
	}
	if result.Error != nil {
		result.Status = StatusFail
	}
}

// fileIdentify는 파일을 열지 않고 경로의 정체를 읽는다. Lstat이 실패하면 그 오류다.
func fileIdentify(path string, src *fileSources) (*fileFacts, error) {
	info, err := src.Lstat(path)
	if err != nil {
		return nil, err
	}
	facts := &fileFacts{Path: path, Info: info, Kind: fileKind(info.Mode()), Src: src}
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	if real, err := filepath.EvalSymlinks(absolute); err == nil {
		facts.RealPath = real
		if target, err := src.Stat(real); err == nil {
			facts.Target = target
		}
	}
	return facts, nil
}

func fileKind(mode fs.FileMode) string {
	switch {
	case mode.IsRegular():
		return "regular"
	case mode.IsDir():
		return "directory"
	case mode&fs.ModeSymlink != 0:
		return "symlink"
	case mode&fs.ModeNamedPipe != 0:
		return "fifo"
	case mode&fs.ModeSocket != 0:
		return "socket"
	case mode&fs.ModeCharDevice != 0:
		return "char_device"
	case mode&fs.ModeDevice != 0:
		return "block_device"
	}
	return "other"
}

// fileSymlinkChain은 link를 Readlink로 한 단계씩 따라간다. 끊긴 link와 고리는 그때까지 읽은 단계와 경고를 돌려준다.
func fileSymlinkChain(path string, src *fileSources) ([]fileLinkHop, string) {
	var chain []fileLinkHop
	seen := map[string]bool{}
	current := path
	for len(chain) < fileLinkHops {
		info, err := src.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return chain, T("file.warning.broken_link", current)
		}
		if err != nil {
			return chain, T("file.warning.link_unreadable", current, err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			return chain, ""
		}
		if seen[current] {
			return chain, T("file.warning.link_loop", current)
		}
		seen[current] = true
		target, err := src.Readlink(current)
		if err != nil {
			return chain, T("file.warning.link_unreadable", current, err)
		}
		chain = append(chain, fileLinkHop{Link: current, Target: target})
		if filepath.IsAbs(target) {
			current = target
		} else {
			current = filepath.Join(filepath.Dir(current), target)
		}
	}
	if info, err := src.Lstat(current); err == nil && info.Mode()&fs.ModeSymlink == 0 {
		return chain, ""
	}
	return chain, T("file.warning.link_hops", fileLinkHops)
}

// fileSummary는 결과 줄의 요약이다. 종류와, 읽었다면 내용의 형식이다.
func fileSummary(facts *fileFacts) string {
	parts := []string{T("file.kind." + facts.Kind)}
	if facts.Type != "" {
		parts = append(parts, fileTypeLabel(facts.Type, facts.TypeDetail))
	}
	return strings.Join(parts, " · ")
}

func fileTypeLabel(kind, detail string) string {
	if detail == "" {
		return kind
	}
	return kind + " (" + detail + ")"
}

// printFileTerminal은 경로가 하나면 이름 붙은 줄의 묶음을, 여러 개면 경로마다 한 줄을 쓴다. 파일 시스템과 파일에서 온 글자는
// 모두 viewSanitize를 거친다. 파일 이름에 든 escape가 화면을 바꾸지 못하게 한다.
func printFileTerminal(writer io.Writer, entries []fileEntry, style textStyle) {
	if len(entries) == 1 {
		printFileBlock(writer, entries[0], style)
		return
	}
	// 경로마다 한 줄이다. 상태, 종류와 형식, 크기, 경로, 가장 중요한 사실 순이다.
	kinds, sizes := make([]string, len(entries)), make([]string, len(entries))
	kindWidth, sizeWidth := 0, 0
	for index, entry := range entries {
		kinds[index] = viewSanitize(fileEntryKind(entry))
		sizes[index] = "-"
		if entry.hasSize {
			sizes[index] = formatCtrBytes(uint64(entry.size))
		}
		kindWidth, sizeWidth = max(kindWidth, liveWidth(kinds[index])), max(sizeWidth, liveWidth(sizes[index]))
	}
	for index, entry := range entries {
		result := entry.result
		path, _ := result.Metrics["path"].(string)
		line := fmt.Sprintf("%s  %s%s  %s%s  %s", terminalStatus(result.Status, style.color),
			kinds[index], strings.Repeat(" ", kindWidth-liveWidth(kinds[index])),
			strings.Repeat(" ", sizeWidth-liveWidth(sizes[index])), sizes[index], viewSanitize(path))
		finding := entry.finding
		// 종류를 모르는 결과(Lstat 실패, skip)는 이유가 가장 중요한 사실이다.
		if kinds[index] == "" {
			finding = firstLine(result.Summary)
		}
		if finding != "" {
			line += "  " + style.dim(viewSanitize(finding))
		}
		fmt.Fprintln(writer, line)
	}
}

// fileEntryKind는 여러 경로 화면의 종류 칸이다. 종류를 모르는 결과는 빈 문자열이다.
func fileEntryKind(entry fileEntry) string {
	if _, ok := entry.result.Metrics["kind"].(string); ok && entry.result.Status != StatusSkip {
		return entry.column
	}
	return ""
}

func printFileBlock(writer io.Writer, entry fileEntry, style textStyle) {
	result := entry.result
	path, _ := result.Metrics["path"].(string)
	fmt.Fprintf(writer, "%s  %s\n", terminalStatus(result.Status, style.color), style.heading(viewSanitize(path)))
	line := func(label, value string) {
		fmt.Fprintln(writer, "  "+style.kv(label, viewSanitize(value)))
	}
	kind, known := result.Metrics["kind"].(string)
	if !known {
		line(T("file.label.result"), result.Summary)
		printFileSections(writer, entry.sections, style)
		printFileNotes(writer, result, style)
		return
	}
	line(T("file.label.kind"), T("file.kind."+kind))
	if real, ok := result.Metrics["real_path"].(string); ok {
		line(T("file.label.real_path"), real)
	}
	if chain, ok := result.Metrics["symlink_chain"].([]fileLinkHop); ok {
		for _, hop := range chain {
			line(T("file.label.link"), hop.Link+" → "+hop.Target)
		}
	}
	if facts := result.Metrics["type"]; facts != nil {
		detail, _ := result.Metrics["type_detail"].(string)
		line(T("file.label.type"), fileTypeLabel(facts.(string), detail))
	}
	if entry.head != nil {
		fmt.Fprintln(writer, "  "+style.dim(T("file.label.head")+":"))
		for _, row := range formatFileDump(entry.head.bytes, entry.head.magic, style) {
			fmt.Fprintln(writer, "    "+row)
		}
		if entry.head.hidden {
			fmt.Fprintln(writer, "    "+style.dim(T("file.head_hidden")))
		}
	}
	printFileSections(writer, entry.sections, style)
	if result.Error != nil {
		fmt.Fprintln(writer, "  "+style.bad(T("file.label.error")+":")+" "+viewSanitize(result.Error.Message))
	}
	printFileNotes(writer, result, style)
}

func printFileSections(writer io.Writer, sections []fileSection, style textStyle) {
	for _, section := range sections {
		indent := "  "
		if section.Title != "" {
			fmt.Fprintln(writer, "  "+style.heading(viewSanitize(section.Title)))
			indent = "    "
		}
		for _, item := range section.Lines {
			fmt.Fprintln(writer, indent+style.kv(viewSanitize(item.Label), viewSanitize(item.Value)))
		}
	}
}

// printFileNotes는 경고와 다음 명령을 쓴다.
func printFileNotes(writer io.Writer, result Result, style textStyle) {
	for _, warning := range result.Warnings {
		fmt.Fprintln(writer, "  "+style.warn(T("file.label.warning")+":")+" "+viewSanitize(warning))
	}
	next, _ := result.Metrics["next"].([]string)
	if len(next) == 0 && result.Next != "" {
		next = []string{result.Next}
	}
	for _, command := range next {
		fmt.Fprintln(writer, "  "+style.kv(T("file.label.next"), style.command(viewSanitize(command))))
	}
}
