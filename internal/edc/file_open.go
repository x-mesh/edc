package edc

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	fileOpenName = "open"
	// fileOpenShown은 화면과 JSON에 싣는 holder의 최대 수다. 전체 수는 open_total에 둔다.
	fileOpenShown = 20
	// fileOpenCtxEvery는 fd가 아주 많은 process에서도 ctx를 확인하는 간격이다.
	fileOpenCtxEvery = 256
	fileOpenLsof     = "/usr/sbin/lsof"
)

// 아래 변수는 플랫폼 파일이 정하고, 시험이 바꾼다.
var (
	// fileOpenMode는 "proc"(Linux), "lsof"(macOS), "none"(그 밖의 OS)이다.
	fileOpenMode = "none"
	// fileOpenTargetID는 파일의 inode와 장치 번호를 읽는다. 지원하지 않는 OS에서는 nil이다.
	fileOpenTargetID func(fs.FileInfo) (ino, dev uint64, ok bool)
	// fileOpenIdent는 fd 하나의 fdinfo에서 inode와 그 fd가 속한 mount의 장치 번호를 읽는다. hasIno가 false면 커널이
	// ino 줄을 주지 않은 것이다.
	fileOpenIdent       func(procRoot, pid, fd string) (ino, dev uint64, hasIno, ok bool)
	fileOpenLsofTimeout = 3 * time.Second
	fileOpenIsRoot      = func() bool { return os.Geteuid() == 0 }
)

var fileOpenInspector = fileInspector{
	Name:    fileOpenName,
	Order:   400,
	Applies: func(*fileFacts) bool { return true },
	Inspect: fileOpenInspect,
}

func init() { registerFileInspector(fileOpenInspector) }

// fileOpenHolder는 파일을 연 process 하나다. 같은 process가 현재 파일과 지워진 같은 이름의 파일을 함께 열었으면 둘로 나눈다.
type fileOpenHolder struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
	FDs     int    `json:"fds"`
	Deleted bool   `json:"deleted"`
	// Size는 지워진 파일의 크기다. 모르면 0이다.
	Size int64 `json:"bytes,omitempty"`
}

// fileOpenTarget은 찾을 파일이다. Path는 존재하면 실제 경로, 없으면 이름만 남은 경로다.
type fileOpenTarget struct {
	Path   string
	Exists bool
	// HasID이면 Ino와 Dev로도 찾는다.
	HasID    bool
	Ino, Dev uint64
}

type fileOpenScan struct {
	Holders []fileOpenHolder
	// Unreadable은 fd 목록을 읽지 못한 process 수다. 조회 중에 끝난 process는 세지 않는다.
	Unreadable int
	Stopped    bool
	// NoInode는 fdinfo를 읽었는데 ino 줄이 하나도 없었다는 뜻이다.
	NoInode bool
	// Partial은 lsof가 사용자 자신의 process만 보여 준 경우다.
	Partial     bool
	Unsupported bool
	// Err는 holder를 읽지 못한 이유다. 없다는 뜻이 아니다.
	Err error
}

func fileOpenInspect(ctx context.Context, f *fileFacts) fileOutput {
	if !f.Single {
		if f.Kind == "directory" {
			return fileOutput{}
		}
		return fileOutput{Next: []string{"edc file " + cleanShellQuote(f.Path)}}
	}
	if f.Kind == "directory" || f.RealPath == "" {
		return fileOutput{}
	}
	target := fileOpenTarget{Path: f.RealPath, Exists: true}
	if f.Target != nil && fileOpenTargetID != nil {
		target.Ino, target.Dev, target.HasID = fileOpenTargetID(f.Target)
	}
	return fileOpenOutput(fileOpenCollect(ctx, f.Src, target), target)
}

// fileOpenMissing은 Lstat이 없다고 한 경로에 지워졌지만 아직 열려 있는 파일이 있는지 본다. 있으면 결과를 warn으로 바꾸고
// true를 돌려준다. 없거나 읽지 못하면 원래의 fail을 그대로 둔다.
func fileOpenMissing(ctx context.Context, entry *fileEntry, path string, src *fileSources, settings fileSettings, lstatErr error) bool {
	if !settings.single || !errors.Is(lstatErr, fs.ErrNotExist) || fileOpenMode == "none" {
		return false
	}
	target := fileOpenTarget{Path: fileOpenNamePath(path)}
	scan := fileOpenCollect(ctx, src, target)
	var count int
	var size int64
	for _, holder := range scan.Holders {
		if holder.Deleted {
			count++
			if holder.Size > size {
				size = holder.Size
			}
		}
	}
	if scan.Err != nil || count == 0 {
		return false
	}
	output := fileOpenOutput(scan, target)
	result := &entry.result
	for key, value := range output.Metrics {
		result.Metrics[key] = value
	}
	entry.sections = append(entry.sections, output.Sections...)
	result.Warnings = append(result.Warnings, output.Warnings...)
	result.Status = StatusWarn
	result.Summary = T(fileOpenCountKey("file.open.deleted_summary", count), count, fileSizeText(size))
	if len(output.Next) > 0 {
		result.Next = output.Next[0]
		result.Metrics["next"] = output.Next
	}
	return true
}

// fileOpenNamePath는 없는 경로를 /proc의 링크 글자와 맞출 수 있게 절대 경로로 만든다. 상위 디렉터리는 symlink를 푼다.
func fileOpenNamePath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(absolute)); err == nil {
		return filepath.Join(dir, filepath.Base(absolute))
	}
	return absolute
}

func fileOpenCollect(ctx context.Context, src *fileSources, target fileOpenTarget) fileOpenScan {
	var scan fileOpenScan
	switch fileOpenMode {
	case "proc":
		scan = fileOpenScanProc(ctx, src, target)
	case "lsof":
		scan = fileOpenScanLsof(ctx, src, target)
	default:
		return fileOpenScan{Unsupported: true}
	}
	sort.SliceStable(scan.Holders, func(i, j int) bool {
		a, b := scan.Holders[i], scan.Holders[j]
		if a.Deleted != b.Deleted {
			return !a.Deleted
		}
		return a.PID < b.PID
	})
	return scan
}

func fileOpenGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// fileOpenScanProc은 /proc/<pid>/fd를 한 번 훑는다. 링크 글자가 경로와 같으면 holder이고, 경로 뒤에 " (deleted)"가 붙은
// 글자와 같으면 지워진 파일의 holder다. 두 글자를 통째로 비교하므로 이름이 "(deleted)"로 끝나는 파일도 맞게 가른다.
// fd는 지워진 파일에 한해서만 stat한다.
func fileOpenScanProc(ctx context.Context, src *fileSources, target fileOpenTarget) fileOpenScan {
	var scan fileOpenScan
	entries, err := os.ReadDir(src.ProcRoot)
	if err != nil {
		scan.Err = err
		return scan
	}
	deletedName := target.Path + " (deleted)"
	var inodeChecked, inodeSeen bool
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if ctx.Err() != nil {
			scan.Stopped = true
			break
		}
		fdDir := filepath.Join(src.ProcRoot, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			if !fileOpenGone(err) {
				scan.Unreadable++
			}
			continue
		}
		var live, deleted int
		var size int64
		denied := false
		for index, fd := range fds {
			if index%fileOpenCtxEvery == fileOpenCtxEvery-1 && ctx.Err() != nil {
				scan.Stopped = true
				break
			}
			link := filepath.Join(fdDir, fd.Name())
			text, err := src.Readlink(link)
			if err != nil {
				// 목록은 읽혀도 링크 읽기가 막힌 process가 있다. 닫힌 fd가 아니면 조회를 끝냈다고 하지 않는다.
				denied = denied || !fileOpenGone(err)
				continue
			}
			switch {
			case text == target.Path:
				live++
			case text == deletedName:
				deleted++
				if size == 0 {
					if info, err := src.Stat(link); err == nil {
						size = info.Size()
					}
				}
			case target.Exists && target.HasID && fileOpenIdent != nil && fileOpenIdentCandidate(text):
				ino, dev, hasIno, ok := fileOpenIdent(src.ProcRoot, entry.Name(), fd.Name())
				inodeChecked = true
				inodeSeen = inodeSeen || hasIno
				if hasIno && ok && ino == target.Ino && dev == target.Dev {
					live++
				}
			}
		}
		if denied {
			scan.Unreadable++
		}
		if live+deleted > 0 {
			command := fileOpenComm(src.ProcRoot, entry.Name())
			if live > 0 {
				scan.Holders = append(scan.Holders, fileOpenHolder{PID: pid, Command: command, FDs: live})
			}
			if deleted > 0 {
				scan.Holders = append(scan.Holders, fileOpenHolder{PID: pid, Command: command, FDs: deleted, Deleted: true, Size: size})
			}
		}
		if scan.Stopped {
			break
		}
	}
	scan.NoInode = inodeChecked && !inodeSeen
	return scan
}

// fileOpenIdentCandidate는 fdinfo를 읽어 볼 fd다. socket, pipe, 장치와 지워진 파일은 이름 없이 같은 파일일 수 없다.
func fileOpenIdentCandidate(text string) bool {
	return strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "/dev/") && !strings.HasPrefix(text, "/proc/") &&
		!strings.HasSuffix(text, " (deleted)")
}

func fileOpenComm(procRoot, pid string) string {
	data, err := os.ReadFile(filepath.Join(procRoot, pid, "comm"))
	if err != nil {
		return ""
	}
	return viewSanitize(strings.TrimSpace(string(data)))
}

// fileOpenScanLsof는 macOS에서 lsof로 holder를 찾는다. 없는 경로는 지워진 파일만 본다.
func fileOpenScanLsof(ctx context.Context, src *fileSources, target fileOpenTarget) fileOpenScan {
	var scan fileOpenScan
	if target.Exists {
		output, err := fileOpenRunLsof(ctx, src, "-nP", "-F", "pcfan", "--", target.Path)
		scan.Err = err
		scan.Holders = append(scan.Holders, fileOpenParseLsof(output, target.Path, false)...)
	}
	output, err := fileOpenRunLsof(ctx, src, "-nP", "+L1", "-F", "pcfanks")
	if scan.Err == nil {
		scan.Err = err
	}
	scan.Holders = append(scan.Holders, fileOpenParseLsof(output, target.Path, true)...)
	scan.Partial = !fileOpenIsRoot()
	return scan
}

// fileOpenRunLsof는 lsof를 제한 시간 안에서 실행한다. 종료 코드 1과 빈 출력은 holder가 없다는 뜻이다. lsof는 일부 파일을
// 읽지 못해도 1로 끝나므로, 출력이 있으면 종료 코드 1은 오류로 보지 않는다.
func fileOpenRunLsof(ctx context.Context, src *fileSources, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, fileOpenLsofTimeout)
	defer cancel()
	output, err := src.Run(ctx, fileOpenLsof, args...)
	if err == nil {
		return string(output), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return string(output), nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", errors.New(T("file.open.lsof_timeout", fileOpenLsofTimeout))
	}
	return "", err
}

// fileOpenParseLsof는 lsof -F 출력을 읽는다. 줄의 첫 글자가 필드 종류이고, p는 process, f는 fd의 시작이다. deleted면
// 링크 수가 0인 항목만 받는다. 이름이 want와 같은 항목만 holder다.
func fileOpenParseLsof(output, want string, deleted bool) []fileOpenHolder {
	var holders []fileOpenHolder
	index := map[int]int{}
	var pid int
	var command string
	var name, links string
	var size int64
	inFile := false
	flush := func() {
		if inFile && pid > 0 && name == want && (!deleted || links == "" || links == "0") {
			at, ok := index[pid]
			if !ok {
				at = len(holders)
				index[pid] = at
				holders = append(holders, fileOpenHolder{PID: pid, Command: viewSanitize(command), Deleted: deleted})
			}
			holders[at].FDs++
			if deleted {
				if size > holders[at].Size {
					holders[at].Size = size
				}
			}
		}
		name, links, size, inFile = "", "", 0, false
	}
	for _, line := range strings.Split(output, "\n") {
		if line == "" {
			continue
		}
		value := line[1:]
		switch line[0] {
		case 'p':
			flush()
			pid, _ = strconv.Atoi(value)
			command = ""
		case 'c':
			command = value
		case 'f':
			flush()
			inFile = true
		case 'n':
			name = value
		case 'k':
			links = value
		case 's':
			size, _ = strconv.ParseInt(value, 10, 64)
		}
	}
	flush()
	return holders
}

func fileOpenOutput(scan fileOpenScan, target fileOpenTarget) fileOutput {
	var out fileOutput
	out.Metrics = map[string]any{}
	if scan.Unsupported {
		out.Sections = []fileSection{{Title: T("file.open.title"), Lines: []fileLine{{Label: T("file.label.result"), Value: T("file.open.unsupported")}}}}
		return out
	}
	out.Metrics["open_complete"] = scan.Err == nil && !scan.Stopped && scan.Unreadable == 0 && !scan.Partial
	if scan.Err != nil {
		out.Warnings = append(out.Warnings, T("file.open.not_read", scan.Err))
		return out
	}
	shown := scan.Holders
	if len(shown) > fileOpenShown {
		shown = shown[:fileOpenShown]
	}
	out.Metrics["open_by"] = append([]fileOpenHolder{}, shown...)
	out.Metrics["open_total"] = len(scan.Holders)
	var live, deleted []fileOpenHolder
	for _, holder := range shown {
		if holder.Deleted {
			deleted = append(deleted, holder)
		} else {
			live = append(live, holder)
		}
	}
	if target.Exists {
		out.Sections = append(out.Sections, fileOpenSection(T("file.open.title"), live, true))
	}
	if len(deleted) > 0 {
		title := T("file.open.title")
		if target.Exists {
			title = T("file.open.title_deleted")
			out.Warnings = append(out.Warnings, T(fileOpenCountKey("file.open.rotated", fileOpenCountDeleted(scan.Holders)), fileOpenCountDeleted(scan.Holders)))
		}
		out.Sections = append(out.Sections, fileOpenSection(title, deleted, false))
	}
	if more := len(scan.Holders) - len(shown); more > 0 && len(out.Sections) > 0 {
		last := &out.Sections[len(out.Sections)-1]
		last.Lines = append(last.Lines, fileLine{Label: "…", Value: T("file.open.more", more)})
	}
	for _, holder := range scan.Holders {
		if holder.Deleted {
			out.Next = append(out.Next, "edc proc "+strconv.Itoa(holder.PID))
			break
		}
	}
	if len(out.Sections) > 0 {
		if scan.NoInode {
			out.Sections[0].Lines = append(out.Sections[0].Lines, fileLine{Label: T("file.label.result"), Value: T("file.open.no_inode")})
		}
		if scan.Partial {
			out.Sections[0].Lines = append(out.Sections[0].Lines, fileLine{Label: T("file.label.result"), Value: T("file.open.lsof_user_only")})
		}
	}
	if scan.Unreadable > 0 {
		out.Warnings = append(out.Warnings, T(fileOpenCountKey("file.open.unreadable", scan.Unreadable), scan.Unreadable))
	}
	if scan.Stopped {
		out.Warnings = append(out.Warnings, T("file.open.stopped"))
	}
	return out
}

func fileOpenCountDeleted(holders []fileOpenHolder) int {
	var count int
	for _, holder := range holders {
		if holder.Deleted {
			count++
		}
	}
	return count
}

func fileOpenSection(title string, holders []fileOpenHolder, noneLine bool) fileSection {
	section := fileSection{Title: title}
	if len(holders) == 0 && noneLine {
		section.Lines = append(section.Lines, fileLine{Label: T("file.label.result"), Value: T("file.open.none")})
	}
	for _, holder := range holders {
		value := T("file.open.holder", holder.Command, holder.FDs)
		if holder.Deleted {
			value = T("file.open.holder_deleted", holder.Command, holder.FDs, fileSizeText(holder.Size))
		}
		section.Lines = append(section.Lines, fileLine{Label: T("file.open.pid", holder.PID), Value: value})
	}
	return section
}

// fileOpenCountKey는 프로세스 수가 하나일 때 단수 문구 키를 고른다.
func fileOpenCountKey(key string, count int) string {
	if count == 1 {
		return key + "_one"
	}
	return key
}
