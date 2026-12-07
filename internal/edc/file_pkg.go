package edc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- dpkg의 md5sums와 맞추려는 값이고 보안 판정에 쓰지 않는다.
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// filePkgRoot는 패키지 기록을 읽는 root다. 비어 있으면 호스트이고, 테스트는 임시 디렉터리를 가리킨다.
var filePkgRoot = ""

// filePkgBrewPrefixes는 Homebrew가 keg를 두는 prefix다.
var filePkgBrewPrefixes = []string{"/opt/homebrew", "/usr/local", "/home/linuxbrew/.linuxbrew"}

// filePkgRecordLimit는 dpkg의 md5sums, status, diversions를 읽는 상한이다. 기록이 이보다 크면 읽다 만 채로 판정하지 않는다.
var filePkgRecordLimit int64 = 64 << 20

var errFilePkgRecordTooLarge = &messageError{"file.pkg.record_too_large"}

func init() {
	registerFileInspector(filePkgInspector)
}

var filePkgInspector = fileInspector{Name: "pkg", Order: 410, Applies: filePkgApplies, Inspect: filePkgInspect}

// filePkgApplies는 일반 파일과 일반 파일을 가리키는 symlink만 받는다.
func filePkgApplies(f *fileFacts) bool {
	switch f.Kind {
	case "regular":
		return true
	case "symlink":
		return f.Target != nil && f.Target.Mode().IsRegular()
	}
	return false
}

// filePkgResult는 패키지와 비교한 결과를 가른다. 화면 문구와 metrics의 reason이 여기서 나온다.
type filePkgResult struct {
	Manager, Name, Version string
	// Owned는 어느 패키지가 이 파일을 가졌는지다. 기록을 읽었는데 없으면 false다.
	Owned    bool
	Compared bool
	Modified bool
	// Comparison은 화면의 비교 줄이다. 비어 있으면 줄을 그리지 않는다.
	Comparison string
	// Reason은 비교하지 못한 까닭이다.
	Reason string
	// NotMeasured는 상한 때문에 재지 않은 값이다. "<무엇>: <까닭>" 모양으로 metrics의 not_measured에 들어간다.
	NotMeasured string
	// Warning이 있으면 Result가 warn이 된다.
	Warning string
	Next    string
}

func filePkgInspect(ctx context.Context, f *fileFacts) fileOutput {
	if !f.Single {
		return fileOutput{Next: []string{"edc file " + cleanShellQuote(f.Path)}}
	}
	if f.RealPath == "" {
		return fileOutput{}
	}
	if result, ok := filePkgHomebrew(f.RealPath); ok {
		return filePkgOutput(result)
	}
	if !filePkgHostDB && filePkgRoot == "" {
		return fileOutput{}
	}
	sources := auditSources{root: filePkgRoot}
	logical := filePkgLogicalPath(f.RealPath)
	owners, found, err := auditDpkgOwnersContext(ctx, sources, []string{logical})
	if err != nil {
		result := filePkgNotCompared(filePkgResult{Manager: "dpkg"}, T("file.pkg.owner_timeout"))
		result.NotMeasured = "package: timeout"
		return filePkgOutput(result)
	}
	if found {
		return filePkgOutput(filePkgDpkg(ctx, f, logical, owners[logical]))
	}
	if auditHasRPMDB(sources) {
		return filePkgOutput(filePkgRPM(ctx, f, logical))
	}
	return fileOutput{}
}

// filePkgLogicalPath는 가짜 root 아래의 실제 경로를 root 기준 경로로 돌린다. root가 호스트이면 그대로다.
func filePkgLogicalPath(real string) string {
	if filePkgRoot == "" {
		return real
	}
	if relative, err := filepath.Rel(filePkgRoot, real); err == nil && !strings.HasPrefix(relative, "..") {
		return "/" + filepath.ToSlash(relative)
	}
	return real
}

func filePkgOutput(result filePkgResult) fileOutput {
	info := map[string]any{"manager": result.Manager, "name": result.Name, "version": result.Version,
		"compared": result.Compared, "modified": result.Modified, "reason": result.Reason}
	section := fileSection{Title: T("file.pkg.title")}
	if result.Owned {
		owner := strings.TrimSpace(result.Name + " " + result.Version)
		section.Lines = append(section.Lines, fileLine{Label: T("file.pkg.label.owner"), Value: T("file.pkg.owner", result.Manager, owner)})
	} else if result.Name == "" && result.Comparison == "" {
		section.Lines = append(section.Lines, fileLine{Label: T("file.pkg.label.owner"), Value: T("file.pkg.unowned", result.Manager)})
	}
	if result.Comparison != "" {
		section.Lines = append(section.Lines, fileLine{Label: T("file.pkg.label.comparison"), Value: result.Comparison})
	}
	output := fileOutput{Metrics: map[string]any{"pkg_package": info}, Sections: []fileSection{section}}
	if result.NotMeasured != "" {
		output.Metrics[fileNotMeasuredKey] = []string{result.NotMeasured}
	}
	if result.Warning != "" {
		output.Warnings = []string{result.Warning}
	}
	if result.Next != "" {
		output.Next = []string{result.Next}
	}
	return output
}

// filePkgHomebrew는 <prefix>/Cellar/<formula>/<version>/ 아래의 파일이면 그 formula다. Homebrew는 파일마다 checksum을 두지 않아 내용은 비교하지 않는다.
func filePkgHomebrew(real string) (filePkgResult, bool) {
	for _, prefix := range filePkgBrewPrefixes {
		rest, ok := strings.CutPrefix(real, strings.TrimSuffix(prefix, "/")+"/Cellar/")
		if !ok {
			continue
		}
		parts := strings.Split(rest, "/")
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" {
			continue
		}
		return filePkgResult{Manager: "brew", Name: parts[0], Version: parts[1], Owned: true, Comparison: T("file.pkg.brew"), Reason: T("file.pkg.brew")}, true
	}
	return filePkgResult{}, false
}

// filePkgDpkg는 owner 패키지의 md5sums와 파일의 md5를 비교한다. owner가 비면 어느 패키지도 이 파일을 갖지 않는다.
func filePkgDpkg(ctx context.Context, f *fileFacts, logical, owner string) filePkgResult {
	result := filePkgResult{Manager: "dpkg", Name: owner, Owned: owner != ""}
	diverted, err := filePkgDiverted(logical)
	if err != nil {
		return filePkgNotCompared(result, err.Error())
	}
	if owner == "" {
		if diverted {
			result.Comparison = T("file.pkg.diverted")
			result.Reason = result.Comparison
		}
		return result
	}
	var conffile string
	result.Version, conffile = filePkgDpkgStatus(owner, logical)
	if diverted {
		result.Comparison = T("file.pkg.diverted")
		result.Reason = result.Comparison
		return result
	}
	want, state := filePkgDpkgChecksum(owner, logical)
	switch state {
	case "none":
		if conffile == "" {
			result.Comparison = T("file.pkg.no_checksum", owner)
			result.Reason = result.Comparison
			return result
		}
		want = conffile
	case "unreadable":
		// 설정 파일은 md5sums에 줄이 없으므로 Conffiles 값만으로 비교할 수 있다.
		if conffile == "" {
			return filePkgNotCompared(result, want)
		}
		want, state = conffile, "none"
	}
	digest := md5.New() // #nosec G401 -- 위 import와 같은 까닭이다.
	measured, err := fileReadWhole(ctx, f, 0, func(chunk []byte) error {
		digest.Write(chunk)
		return nil
	})
	if err != nil {
		return filePkgNotCompared(result, err.Error())
	}
	if !measured {
		result = filePkgNotCompared(result, T("file.pkg.size_limit"))
		result.NotMeasured = "package: size_limit"
		result.Next = fileNotMeasured(f, "package").Next[0]
		return result
	}
	result.Compared = true
	if hex.EncodeToString(digest.Sum(nil)) == want {
		result.Comparison = T("file.pkg.same")
		return result
	}
	result.Modified = true
	// 설정 파일은 관리자가 고치는 것이 보통이라 rpm과 같이 경고하지 않는다.
	if state == "none" {
		result.Comparison = T("file.pkg.content_differs")
		return result
	}
	result.Comparison = T("file.pkg.modified")
	result.Warning = result.Comparison
	result.Next = "dpkg --verify " + cleanShellQuote(owner)
	return result
}

func filePkgNotCompared(result filePkgResult, reason string) filePkgResult {
	result.Compared, result.Modified = false, false
	result.Reason = T("file.pkg.not_compared", reason)
	result.Comparison = result.Reason
	return result
}

// filePkgRecord는 기록 파일을 상한까지 읽는다.
func filePkgRecord(path string) ([]byte, error) {
	handle, err := os.Open(filepath.Join(filePkgRoot, path))
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	data, err := io.ReadAll(io.LimitReader(handle, filePkgRecordLimit+1))
	// 잘린 기록으로 소속이나 checksum을 판정하면 틀린 결과가 나오므로 상한을 넘으면 오류로 돌려준다.
	if err == nil && int64(len(data)) > filePkgRecordLimit {
		return nil, errFilePkgRecordTooLarge
	}
	return data, err
}

// filePkgDiverted는 dpkg-divert가 옮긴 경로인지다. diversions는 원래 경로, 옮긴 경로, 패키지 이름의 세 줄씩이다.
func filePkgDiverted(logical string) (bool, error) {
	data, err := filePkgRecord("/var/lib/dpkg/diversions")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	candidates := []string{logical, auditUsrMergePath(logical)}
	lines := strings.Split(string(data), "\n")
	for index := 0; index+1 < len(lines); index += 3 {
		if slices.Contains(candidates, lines[index]) || slices.Contains(candidates, lines[index+1]) {
			return true, nil
		}
	}
	return false, nil
}

// filePkgDpkgStatus는 status 기록에서 패키지 version과, 경로가 설정 파일이면 Conffiles에 적힌 md5를 읽는다.
// Conffiles 줄은 " <경로> <md5>"이고 뒤에 obsolete 같은 표시가 붙을 수 있다. md5 자리가 newconffile처럼 32자 16진수가 아니면 비교할 값이 없다.
func filePkgDpkgStatus(owner, logical string) (version, conffile string) {
	data, err := filePkgRecord("/var/lib/dpkg/status")
	if err != nil {
		return "", ""
	}
	wanted := []string{logical, auditUsrMergePath(logical)}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(nil, 1<<20)
	inside, conffiles := false, false
	for scanner.Scan() {
		line := scanner.Text()
		if conffiles && strings.HasPrefix(line, " ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && slices.Contains(wanted, fields[0]) && filePkgMD5Text.MatchString(fields[1]) {
				conffile = fields[1]
			}
			continue
		}
		conffiles = false
		switch {
		case line == "":
			if inside {
				return version, conffile
			}
		case strings.HasPrefix(line, "Package: "):
			inside = strings.TrimPrefix(line, "Package: ") == owner
		case inside && strings.HasPrefix(line, "Version: "):
			version = strings.TrimPrefix(line, "Version: ")
		case inside && line == "Conffiles:":
			conffiles = true
		}
	}
	return version, conffile
}

var filePkgMD5Text = regexp.MustCompile(`^[0-9a-f]{32}$`)

// filePkgDpkgChecksum은 패키지의 md5sums에서 경로의 줄을 찾는다. state는 found, none(줄 없음), unreadable이다.
// 설정 파일(conffile)은 md5sums에 줄이 없다.
func filePkgDpkgChecksum(owner, logical string) (checksum, state string) {
	names := []string{"/var/lib/dpkg/info/" + owner + ".md5sums"}
	if matches, err := filepath.Glob(filepath.Join(filePkgRoot, "/var/lib/dpkg/info/"+owner+":*.md5sums")); err == nil {
		for _, match := range matches {
			names = append(names, "/"+filepath.ToSlash(strings.TrimPrefix(match, filePkgRoot+string(filepath.Separator))))
		}
	}
	wanted := []string{strings.TrimPrefix(logical, "/"), strings.TrimPrefix(auditUsrMergePath(logical), "/")}
	state = "none"
	for _, name := range names {
		data, err := filePkgRecord(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err.Error(), "unreadable"
		}
		for _, line := range strings.Split(string(data), "\n") {
			if len(line) > 34 && slices.Contains(wanted, line[34:]) && !strings.Contains(line[:32], " ") {
				return line[:32], "found"
			}
		}
	}
	return "", state
}

// filePkgRPMVerifyLine은 "rpm -V"의 한 줄이다. 결과 9자, 선택적인 파일 종류 한 글자, 경로 순서다.
var filePkgRPMVerifyLine = regexp.MustCompile(`^(\S{9}|missing)\s+(?:([cdglr])\s+)?(/.*)$`)

// filePkgRPM은 rpm -qf로 소속을 묻고 rpm -V -f의 출력에서 이 경로의 줄만 읽는다.
// 읽지 못한 것은 바뀌지 않았다고 하지 않고 비교하지 못했다고 한다.
func filePkgRPM(ctx context.Context, f *fileFacts, logical string) filePkgResult {
	result := filePkgResult{Manager: "rpm"}
	ownerCtx, cancel := context.WithTimeout(ctx, auditRPMTimeout)
	output, err := f.Src.Run(ownerCtx, "rpm", "-qf", "--queryformat", "%{NAME}\n%{VERSION}-%{RELEASE}\n", logical)
	cancel()
	name, err := parseRPMOwner(string(output), err)
	if err != nil {
		return filePkgNotCompared(result, err.Error())
	}
	if name == "" {
		return result
	}
	result.Name, result.Owned = name, true
	if lines := strings.Split(strings.TrimSpace(string(output)), "\n"); len(lines) > 1 {
		result.Version = strings.TrimSpace(lines[1])
	}
	verifyCtx, cancel := context.WithTimeout(ctx, auditRPMTimeout)
	defer cancel()
	output, err = f.Src.Run(verifyCtx, "rpm", "-V", "-f", logical)
	if verifyCtx.Err() != nil {
		return filePkgNotCompared(result, verifyCtx.Err().Error())
	}
	if err != nil && errors.Is(err, context.DeadlineExceeded) {
		return filePkgNotCompared(result, err.Error())
	}
	// 다른 파일이 달라도 rpm -V는 0이 아닌 값으로 끝난다. 그 종료는 ExitError이고 검증 줄이 있을 때만 믿는다.
	// 그 밖의 오류는 출력이 중간에 끊겼을 수 있어 다른 줄이 읽혀도 비교하지 못한 것이다.
	var exit *exec.ExitError
	finished := err == nil || errors.As(err, &exit)
	candidates := []string{logical, auditUsrMergePath(logical)}
	parsed := false
	for _, line := range strings.Split(string(output), "\n") {
		match := filePkgRPMVerifyLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if match == nil {
			continue
		}
		parsed = true
		if !slices.Contains(candidates, match[3]) {
			continue
		}
		return filePkgRPMLine(result, match[1], match[2] == "c")
	}
	if err != nil && (!finished || !parsed) {
		return filePkgNotCompared(result, err.Error())
	}
	result.Compared = true
	result.Comparison = T("file.pkg.same")
	return result
}

func filePkgRPMLine(result filePkgResult, flags string, config bool) filePkgResult {
	switch {
	case flags == "missing":
		return filePkgNotCompared(result, T("file.pkg.missing"))
	case flags[2] == '5':
		result.Compared, result.Modified = true, true
		result.Comparison = T("file.pkg.content_differs")
		// 설정 파일은 관리자가 고치는 것이 보통이라 내용이 달라도 경고하지 않는다.
		if !config {
			result.Warning = result.Comparison
			result.Next = "rpm -V " + cleanShellQuote(result.Name)
		}
		return result
	case flags[2] == '?':
		return filePkgNotCompared(result, T("file.pkg.no_digest"))
	case strings.Contains(flags, "?"):
		return filePkgNotCompared(result, T("file.pkg.no_attribute"))
	}
	result.Compared = true
	var changed []string
	for _, letter := range strings.Split(flags, "") {
		if letter != "." {
			changed = append(changed, letter)
		}
	}
	if len(changed) == 0 {
		result.Comparison = T("file.pkg.same")
		return result
	}
	result.Comparison = T("file.pkg.attrs_differ", strings.Join(changed, ""))
	// 설정 파일은 관리자가 권한과 소유자를 바꾸는 일이 흔해 경고하지 않는다.
	if !config {
		result.Warning = result.Comparison
		result.Next = "rpm -V " + cleanShellQuote(result.Name)
	}
	return result
}
