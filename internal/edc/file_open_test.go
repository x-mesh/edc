package edc

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fileOpenTestMode는 시험이 OS와 관계없이 /proc 방식이나 lsof 방식을 고르게 한다.
func fileOpenTestMode(t *testing.T, mode string) {
	t.Helper()
	saved, ident, targetID := fileOpenMode, fileOpenIdent, fileOpenTargetID
	fileOpenMode, fileOpenIdent, fileOpenTargetID = mode, nil, nil
	t.Cleanup(func() { fileOpenMode, fileOpenIdent, fileOpenTargetID = saved, ident, targetID })
	fileTestInspectors(t, fileOpenInspector)
}

// fileOpenFakeProc은 pid마다 comm과 fd 링크를 가진 가짜 /proc을 만든다. links는 fd 번호에서 링크 글자로 가는 표다.
func fileOpenFakeProc(t *testing.T, root string, pid int, comm string, links map[string]string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for fd, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, "fd", fd)); err != nil {
			t.Fatal(err)
		}
	}
}

func fileOpenTestSources(root string) *fileSources {
	src := defaultFileSources()
	src.ProcRoot = root
	return src
}

func fileOpenTestDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileOpenTestHolders(t *testing.T, result Result) []map[string]interface{} {
	t.Helper()
	raw, _ := result.Metrics["open_by"].([]interface{})
	holders := make([]map[string]interface{}, 0, len(raw))
	for _, item := range raw {
		holders = append(holders, item.(map[string]interface{}))
	}
	return holders
}

func TestFileOpenNoHolder(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 10, "sh", map[string]string{"0": "/dev/null", "1": "socket:[5]"})
	code, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	if code != 0 || result.Status != StatusPass || result.Metrics["open_total"] != float64(0) || result.Metrics["open_complete"] != true || len(fileOpenTestHolders(t, result)) != 0 {
		t.Fatalf("code %d result %+v", code, result)
	}
}

func TestFileOpenTwoHolders(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 20, "nginx", map[string]string{"3": path, "4": path})
	fileOpenFakeProc(t, root, 3, "tail", map[string]string{"5": path})
	fileOpenFakeProc(t, root, 30, "other", map[string]string{"3": path + "x"})
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	holders := fileOpenTestHolders(t, result)
	if result.Status != StatusPass || result.Metrics["open_total"] != float64(2) || len(holders) != 2 {
		t.Fatalf("result %+v", result)
	}
	if holders[0]["pid"] != float64(3) || holders[0]["command"] != "tail" || holders[0]["fds"] != float64(1) || holders[0]["deleted"] != false ||
		holders[1]["pid"] != float64(20) || holders[1]["command"] != "nginx" || holders[1]["fds"] != float64(2) {
		t.Fatalf("holders %+v", holders)
	}
}

func TestFileOpenCountKeyPicksTheSingular(t *testing.T) {
	fileTestEnglish(t)
	if got := T(fileOpenCountKey("file.open.unreadable", 1), 1); got != "1 process not readable, run as root to see all" {
		t.Errorf("one: %q", got)
	}
	if got := T(fileOpenCountKey("file.open.unreadable", 2), 2); got != "2 processes not readable, run as root to see all" {
		t.Errorf("two: %q", got)
	}
}

func TestFileOpenDeletedHolderForMissingPath(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := filepath.Join(dir, "gone.log")
	fileTestWrite(t, dir, "gone.log (deleted)", []byte("12345"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 77, "app", map[string]string{"4": path + " (deleted)"})
	code, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	if code != 0 || result.Status != StatusWarn || result.Error != nil || result.Summary != "deleted, but still open by 1 process (5 B)" || result.Next != "edc proc 77" {
		t.Fatalf("code %d result %+v", code, result)
	}
	holders := fileOpenTestHolders(t, result)
	if len(holders) != 1 || holders[0]["deleted"] != true || holders[0]["pid"] != float64(77) {
		t.Fatalf("holders %+v", holders)
	}
	_, output := fileTestTerminal(t, fileOpenTestSources(root), path)
	if !strings.Contains(output, "app") || !strings.Contains(output, "77") || !strings.Contains(output, "5 B") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileOpenMissingPathWithoutHolderStaysFail(t *testing.T) {
	fileOpenTestMode(t, "proc")
	root := t.TempDir()
	fileOpenFakeProc(t, root, 5, "sh", map[string]string{"0": "/dev/null"})
	code, report := fileTestJSON(t, fileOpenTestSources(root), filepath.Join(fileOpenTestDir(t), "none"))
	if result := fileTestOne(t, report); code != 1 || result.Status != StatusFail {
		t.Fatalf("code %d result %+v", code, result)
	}
}

func TestFileOpenRotatedLog(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "app.log", []byte("new"))
	fileTestWrite(t, dir, "app.log (deleted)", []byte("older log"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 40, "writer", map[string]string{"3": path})
	fileOpenFakeProc(t, root, 41, "oldwriter", map[string]string{"3": path + " (deleted)"})
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	holders := fileOpenTestHolders(t, result)
	if result.Status != StatusWarn || len(holders) != 2 || holders[0]["deleted"] != false || holders[0]["pid"] != float64(40) ||
		holders[1]["deleted"] != true || holders[1]["pid"] != float64(41) || result.Next != "edc proc 41" {
		t.Fatalf("result %+v", result)
	}
	_, output := fileTestTerminal(t, fileOpenTestSources(root), path)
	live, old := strings.Index(output, "writer"), strings.Index(output, "oldwriter")
	if live < 0 || old < live || !strings.Contains(output, "Deleted, open by") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileOpenDeniedLinkReadIsNotComplete(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 10, "mine", map[string]string{"3": path})
	fileOpenFakeProc(t, root, 11, "other", map[string]string{"3": path})
	src := fileOpenTestSources(root)
	readlink := src.Readlink
	src.Readlink = func(name string) (string, error) {
		if strings.HasPrefix(name, filepath.Join(root, "11")) {
			return "", fs.ErrPermission
		}
		return readlink(name)
	}
	_, report := fileTestJSON(t, src, path)
	result := fileTestOne(t, report)
	if result.Metrics["open_complete"] != false || result.Metrics["open_total"] != float64(1) ||
		strings.Join(result.Warnings, "|") != "1 process not readable, run as root to see all" {
		t.Fatalf("result %+v", result)
	}
}

func TestFileOpenUnreadableProcess(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 10, "mine", map[string]string{"3": path})
	// fd가 디렉터리가 아니라 읽을 수 없는 process다.
	if err := os.MkdirAll(filepath.Join(root, "11"), 0o755); err != nil {
		t.Fatal(err)
	}
	fileTestWrite(t, filepath.Join(root, "11"), "fd", []byte("x"))
	// fd 디렉터리가 없는 process는 조회 중에 끝난 것이라 세지 않는다.
	if err := os.MkdirAll(filepath.Join(root, "12"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	if result.Status != StatusWarn || result.Metrics["open_complete"] != false || result.Metrics["open_total"] != float64(1) ||
		strings.Join(result.Warnings, "|") != "1 process not readable, run as root to see all" {
		t.Fatalf("result %+v", result)
	}
}

func TestFileOpenNameThatContainsDeleted(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "report (deleted)", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 50, "viewer", map[string]string{"3": path})
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	holders := fileOpenTestHolders(t, result)
	if result.Status != StatusPass || len(holders) != 1 || holders[0]["deleted"] != false || holders[0]["pid"] != float64(50) {
		t.Fatalf("result %+v", result)
	}
}

func TestFileOpenFoundOnlyByInodeAndDevice(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	fileOpenTargetID = func(fs.FileInfo) (uint64, uint64, bool) { return 7, 9, true }
	var asked []string
	fileOpenIdent = func(root, pid, fd string) (uint64, uint64, bool, bool) {
		asked = append(asked, pid+"/"+fd)
		switch pid + "/" + fd {
		case "60/3":
			return 7, 9, true, true
		case "60/4":
			return 7, 8, true, true
		}
		return 0, 0, true, true
	}
	root := t.TempDir()
	fileOpenFakeProc(t, root, 60, "linked", map[string]string{"3": "/mnt/other/name", "4": "/mnt/else/name", "5": "socket:[1]", "6": "/dev/null"})
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	holders := fileOpenTestHolders(t, result)
	if len(holders) != 1 || holders[0]["pid"] != float64(60) || holders[0]["fds"] != float64(1) {
		t.Fatalf("result %+v", result)
	}
	if strings.Join(asked, ",") != "60/3,60/4" {
		t.Fatalf("fdinfo was read for %v: only absolute file names need it", asked)
	}
}

func TestFileOpenWithoutInodeLineKeepsTextMatch(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	fileOpenTargetID = func(fs.FileInfo) (uint64, uint64, bool) { return 7, 9, true }
	fileOpenIdent = func(string, string, string) (uint64, uint64, bool, bool) { return 0, 0, false, true }
	root := t.TempDir()
	fileOpenFakeProc(t, root, 61, "plain", map[string]string{"3": path, "4": "/else/where"})
	_, output := fileTestTerminal(t, fileOpenTestSources(root), path)
	if !strings.Contains(output, "plain") || !strings.Contains(output, "no inode") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileOpenStopsWhenTheContextEnds(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 10, "mine", map[string]string{"3": path})
	facts := fileTestFacts(t, path)
	facts.Single, facts.Src = true, fileOpenTestSources(root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output := fileOpenInspect(ctx, facts)
	fileTestEnglish(t)
	if output.Metrics["open_complete"] != false || len(output.Warnings) != 1 || !strings.Contains(output.Warnings[0], "scan stopped early") {
		t.Fatalf("output %+v", output)
	}
}

func TestFileOpenShowsTwentyHoldersWithTheTotal(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	for pid := 100; pid < 125; pid++ {
		fileOpenFakeProc(t, root, pid, "w"+strconv.Itoa(pid), map[string]string{"3": path})
	}
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	result := fileTestOne(t, report)
	if len(fileOpenTestHolders(t, result)) != 20 || result.Metrics["open_total"] != float64(25) {
		t.Fatalf("result %+v", result)
	}
	_, output := fileTestTerminal(t, fileOpenTestSources(root), path)
	if !strings.Contains(output, "5 more") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileOpenCleansTheCommandName(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	root := t.TempDir()
	fileOpenFakeProc(t, root, 70, "ev\x1b[31mil", map[string]string{"3": path})
	_, output := fileTestTerminal(t, fileOpenTestSources(root), path)
	if strings.Contains(output, "\x1b") || !strings.Contains(output, "ev") {
		t.Fatalf("terminal output:\n%q", output)
	}
	_, report := fileTestJSON(t, fileOpenTestSources(root), path)
	if command := fileOpenTestHolders(t, fileTestOne(t, report))[0]["command"].(string); strings.Contains(command, "\x1b") {
		t.Fatalf("command %q", command)
	}
}

func TestFileOpenSeveralPathsAndDirectoriesDoNotLookUp(t *testing.T) {
	fileOpenTestMode(t, "proc")
	dir := fileOpenTestDir(t)
	first := fileTestWrite(t, dir, "a.txt", []byte("x"))
	second := fileTestWrite(t, dir, "b txt", []byte("y"))
	src := fileOpenTestSources(filepath.Join(dir, "no-proc"))
	_, report := fileTestJSON(t, src, first, second, dir)
	if len(report.Results) != 3 {
		t.Fatalf("results %+v", report.Results)
	}
	for _, result := range report.Results {
		if _, ok := result.Metrics["open_total"]; ok {
			t.Fatalf("the lookup ran for several paths: %+v", result)
		}
		if len(result.Warnings) != 0 {
			t.Fatalf("warnings %+v", result.Warnings)
		}
	}
	// 다른 검사기가 더하는 다음 명령은 허용하고, open이 더하는 것만 확인한다.
	nextOf := func(result Result) []string {
		raw, _ := result.Metrics["next"].([]interface{})
		var list []string
		for _, item := range raw {
			list = append(list, item.(string))
		}
		return list
	}
	if !slices.Contains(nextOf(report.Results[0]), "edc file "+first) || !slices.Contains(nextOf(report.Results[1]), "edc file '"+second+"'") {
		t.Fatalf("next: %q %q", nextOf(report.Results[0]), nextOf(report.Results[1]))
	}
	for _, command := range nextOf(report.Results[2]) {
		if strings.HasPrefix(command, "edc file ") {
			t.Fatalf("a directory gets no edc file next from open: %q", command)
		}
	}
	_, report = fileTestJSON(t, src, dir)
	if result := fileTestOne(t, report); result.Metrics["open_total"] != nil || len(result.Warnings) != 0 {
		t.Fatalf("a directory is not looked up: %+v", result)
	}
}

func TestFileOpenOtherOSIsSaidOnce(t *testing.T) {
	fileOpenTestMode(t, "none")
	path := fileTestWrite(t, fileOpenTestDir(t), "a.txt", []byte("x"))
	_, output := fileTestTerminal(t, nil, path)
	if strings.Count(output, "not supported on this OS") != 1 {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func fileOpenLsofRunner(output string, err error, calls *[][]string) func(context.Context, string, ...string) ([]byte, error) {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if calls != nil {
			*calls = append(*calls, append([]string{name}, args...))
		}
		return []byte(output), err
	}
}

func TestFileOpenLsofParsesSeveralProcesses(t *testing.T) {
	fileOpenTestMode(t, "lsof")
	dir := fileOpenTestDir(t)
	path := fileTestWrite(t, dir, "a.txt", []byte("x"))
	live := "p100\ncnginx\nf3\nar\nn" + path + "\nf4\naw\nn" + path + "\nf5\nar\nn/other\np200\ncvim\nf7\nar\nn" + path + "\n"
	var calls [][]string
	src := defaultFileSources()
	src.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 1 && args[1] == "+L1" {
			return nil, exec.Command("sh", "-c", "exit 1").Run()
		}
		return []byte(live), nil
	}
	savedRoot := fileOpenIsRoot
	fileOpenIsRoot = func() bool { return true }
	t.Cleanup(func() { fileOpenIsRoot = savedRoot })
	_, report := fileTestJSON(t, src, path)
	result := fileTestOne(t, report)
	holders := fileOpenTestHolders(t, result)
	if result.Status != StatusPass || len(holders) != 2 || holders[0]["pid"] != float64(100) || holders[0]["fds"] != float64(2) || holders[0]["command"] != "nginx" ||
		holders[1]["pid"] != float64(200) || result.Metrics["open_complete"] != true {
		t.Fatalf("result %+v", result)
	}
	if len(calls) != 2 || strings.Join(calls[0], " ") != "/usr/sbin/lsof -nP -F pcfan -- "+path || strings.Join(calls[1], " ") != "/usr/sbin/lsof -nP +L1 -F pcfanks" {
		t.Fatalf("calls %v", calls)
	}
}

func TestFileOpenLsofExitOneWithNoOutputMeansNoHolder(t *testing.T) {
	fileOpenTestMode(t, "lsof")
	path := fileTestWrite(t, fileOpenTestDir(t), "a.txt", []byte("x"))
	src := defaultFileSources()
	src.Run = fileOpenLsofRunner("", exec.Command("sh", "-c", "exit 1").Run(), nil)
	savedRoot := fileOpenIsRoot
	fileOpenIsRoot = func() bool { return true }
	t.Cleanup(func() { fileOpenIsRoot = savedRoot })
	_, report := fileTestJSON(t, src, path)
	result := fileTestOne(t, report)
	if result.Status != StatusPass || result.Metrics["open_total"] != float64(0) || result.Metrics["open_complete"] != true {
		t.Fatalf("result %+v", result)
	}
}

func TestFileOpenLsofDeletedKeepsOnlyThisName(t *testing.T) {
	fileOpenTestMode(t, "lsof")
	dir := fileOpenTestDir(t)
	path := filepath.Join(dir, "gone.log")
	deleted := "p300\ncdb\nf9\nau\nn" + path + "\nk0\ns4096\nf10\nau\nn/tmp/unrelated\nk0\ns1\np301\ncother\nf3\naw\nn/var/else\nk0\ns2\n"
	src := defaultFileSources()
	src.Run = fileOpenLsofRunner(deleted, nil, nil)
	savedRoot := fileOpenIsRoot
	fileOpenIsRoot = func() bool { return true }
	t.Cleanup(func() { fileOpenIsRoot = savedRoot })
	code, report := fileTestJSON(t, src, path)
	result := fileTestOne(t, report)
	holders := fileOpenTestHolders(t, result)
	if code != 0 || result.Status != StatusWarn || result.Summary != "deleted, but still open by 1 process (4.0 KiB)" || len(holders) != 1 ||
		holders[0]["pid"] != float64(300) || holders[0]["deleted"] != true || result.Next != "edc proc 300" {
		t.Fatalf("code %d result %+v", code, result)
	}
}

func TestFileOpenLsofFailuresAreNotNone(t *testing.T) {
	path := fileTestWrite(t, fileOpenTestDir(t), "a.txt", []byte("x"))
	cases := map[string]func(context.Context, string, ...string) ([]byte, error){
		"missing": fileOpenLsofRunner("", errors.New("exec: lsof: not found"), nil),
		"timeout": func(ctx context.Context, name string, args ...string) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	savedTimeout := fileOpenLsofTimeout
	fileOpenLsofTimeout = 50 * time.Millisecond
	t.Cleanup(func() { fileOpenLsofTimeout = savedTimeout })
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			fileOpenTestMode(t, "lsof")
			src := defaultFileSources()
			src.Run = run
			_, report := fileTestJSON(t, src, path)
			result := fileTestOne(t, report)
			if result.Status != StatusWarn || result.Metrics["open_complete"] != false || result.Metrics["open_total"] != nil ||
				len(result.Warnings) == 0 || !strings.HasPrefix(result.Warnings[0], "holders not read: ") {
				t.Fatalf("result %+v", result)
			}
		})
	}
}

func TestFileOpenLsofWithoutRootSaysSo(t *testing.T) {
	fileOpenTestMode(t, "lsof")
	path := fileTestWrite(t, fileOpenTestDir(t), "a.txt", []byte("x"))
	src := defaultFileSources()
	src.Run = fileOpenLsofRunner("", exec.Command("sh", "-c", "exit 1").Run(), nil)
	savedRoot := fileOpenIsRoot
	fileOpenIsRoot = func() bool { return false }
	t.Cleanup(func() { fileOpenIsRoot = savedRoot })
	_, report := fileTestJSON(t, src, path)
	result := fileTestOne(t, report)
	if result.Metrics["open_complete"] != false || result.Status != StatusPass {
		t.Fatalf("result %+v", result)
	}
	_, output := fileTestTerminal(t, src, path)
	if !strings.Contains(output, "only the processes of your user") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileOpenParseLsofFields(t *testing.T) {
	holders := fileOpenParseLsof("p1\ncone\nf3\nn/a\nf4\nn/a\np2\ncan\u00a0two\nf1\nn/a\n", "/a", false)
	if len(holders) != 2 || holders[0].PID != 1 || holders[0].FDs != 2 || holders[1].PID != 2 || holders[1].Command != "an\u00a0two" {
		t.Fatalf("holders %+v", holders)
	}
	if got := fileOpenParseLsof("p1\nca\nf3\nn/a\nk1\ns5\n", "/a", true); len(got) != 0 {
		t.Fatalf("a file that still has links is not deleted: %+v", got)
	}
	if got := fileOpenParseLsof("garbage\n\nxx\n", "/a", false); len(got) != 0 {
		t.Fatalf("holders %+v", got)
	}
}
