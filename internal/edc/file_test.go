package edc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fileTestEnglish는 문구를 비교하는 테스트가 사용자의 언어 설정에 기대지 않게 한다.
func fileTestEnglish(t *testing.T) {
	t.Helper()
	restore := currentLanguage()
	setLanguage("en")
	t.Cleanup(func() { setLanguage(restore) })
}

func fileTestTerminal(t *testing.T, src *fileSources, args ...string) (int, string) {
	t.Helper()
	fileTestEnglish(t)
	if src == nil {
		src = defaultFileSources()
	}
	var output strings.Builder
	code := runFileWith(args, "test", src, &output)
	return code, output.String()
}

func fileTestJSON(t *testing.T, src *fileSources, args ...string) (int, Report) {
	t.Helper()
	fileTestEnglish(t)
	if src == nil {
		src = defaultFileSources()
	}
	path := filepath.Join(t.TempDir(), "report.json")
	var output strings.Builder
	code := runFileWith(append([]string{"--json", path}, args...), "test", src, &output)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no JSON written (exit %d): %v\n%s", code, err, output.String())
	}
	var report Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("JSON does not decode into Report: %v\n%s", err, data)
	}
	return code, report
}

func fileTestWrite(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func fileTestOne(t *testing.T, report Report) Result {
	t.Helper()
	if len(report.Results) != 1 {
		t.Fatalf("results: %+v", report.Results)
	}
	return report.Results[0]
}

func TestFileIdentityRegularFile(t *testing.T) {
	fileTestInspectors(t)
	path := fileTestWrite(t, t.TempDir(), "a.txt", []byte("hello\n"))
	code, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	real, _ := filepath.EvalSymlinks(path)
	if code != 0 || result.Probe != "file" || result.Status != StatusPass {
		t.Fatalf("code %d result %+v", code, result)
	}
	if result.Metrics["path"] != path || result.Metrics["real_path"] != real || result.Metrics["kind"] != "regular" {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
	if _, ok := result.Metrics["symlink_chain"]; ok {
		t.Fatalf("a regular file has no chain: %+v", result.Metrics)
	}
}

func TestFileIdentityDirectory(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	_, report := fileTestJSON(t, nil, dir)
	if result := fileTestOne(t, report); result.Metrics["kind"] != "directory" || result.Status != StatusPass {
		t.Fatalf("result: %+v", result)
	}
}

func fileTestChain(t *testing.T, result Result) []map[string]interface{} {
	t.Helper()
	raw, _ := result.Metrics["symlink_chain"].([]interface{})
	chain := make([]map[string]interface{}, 0, len(raw))
	for _, hop := range raw {
		item, ok := hop.(map[string]interface{})
		if !ok {
			t.Fatalf("hop is not an object: %#v", hop)
		}
		chain = append(chain, item)
	}
	return chain
}

func TestFileIdentitySymlinkChainOfThreeHops(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	target := fileTestWrite(t, dir, "real.txt", []byte("x"))
	for _, link := range [][2]string{{"real.txt", "l1"}, {"l1", "l2"}, {filepath.Join(dir, "l2"), "l3"}} {
		if err := os.Symlink(link[0], filepath.Join(dir, link[1])); err != nil {
			t.Fatal(err)
		}
	}
	_, report := fileTestJSON(t, nil, filepath.Join(dir, "l3"))
	result := fileTestOne(t, report)
	chain := fileTestChain(t, result)
	if result.Status != StatusPass || result.Metrics["kind"] != "symlink" || len(chain) != 3 {
		t.Fatalf("result: %+v", result)
	}
	want := [][2]string{{filepath.Join(dir, "l3"), filepath.Join(dir, "l2")}, {filepath.Join(dir, "l2"), "l1"}, {filepath.Join(dir, "l1"), "real.txt"}}
	for index, hop := range chain {
		if hop["link"] != want[index][0] || hop["target"] != want[index][1] {
			t.Errorf("hop %d = %v, want %v", index, hop, want[index])
		}
	}
	real, _ := filepath.EvalSymlinks(target)
	if result.Metrics["real_path"] != real {
		t.Fatalf("real_path %v, want %s", result.Metrics["real_path"], real)
	}
}

func TestFileIdentityBrokenLink(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "broken")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	code, report := fileTestJSON(t, nil, link)
	result := fileTestOne(t, report)
	if code != 0 || result.Status != StatusWarn || len(fileTestChain(t, result)) != 1 || len(result.Warnings) == 0 {
		t.Fatalf("code %d result %+v", code, result)
	}
	if _, ok := result.Metrics["real_path"]; ok {
		t.Fatalf("a broken link has no real path: %+v", result.Metrics)
	}
}

func TestFileIdentityLinkLoop(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.Symlink("b", a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a", b); err != nil {
		t.Fatal(err)
	}
	_, report := fileTestJSON(t, nil, a)
	result := fileTestOne(t, report)
	chain := fileTestChain(t, result)
	if result.Status != StatusWarn || len(chain) == 0 || len(chain) > fileLinkHops {
		t.Fatalf("result: %+v", result)
	}
	if !strings.Contains(strings.Join(result.Warnings, " "), "loop") {
		t.Fatalf("warnings: %q", result.Warnings)
	}
}

func TestFileIdentityMissingPathNextToAGoodOne(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	good := fileTestWrite(t, dir, "good", []byte("x"))
	missing := filepath.Join(dir, "missing")
	code, report := fileTestJSON(t, nil, missing, good)
	if code != 1 || len(report.Results) != 2 {
		t.Fatalf("code %d results %+v", code, report.Results)
	}
	first, second := report.Results[0], report.Results[1]
	if first.Status != StatusFail || first.Error == nil || !strings.Contains(first.Summary, "no such file") || first.Metrics["path"] != missing {
		t.Fatalf("first: %+v", first)
	}
	if second.Status != StatusPass || second.Metrics["path"] != good {
		t.Fatalf("second: %+v", second)
	}
}

func TestFileIdentityFIFOReturnsWithoutOpening(t *testing.T) {
	fileTestInspectors(t)
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	src := defaultFileSources()
	opened := 0
	src.Open = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		opened++
		return os.OpenFile(name, flag, perm)
	}
	done := make(chan Report, 1)
	go func() {
		_, report := fileTestJSON(t, src, fifo)
		done <- report
	}()
	select {
	case report := <-done:
		if result := fileTestOne(t, report); result.Metrics["kind"] != "fifo" || opened != 0 {
			t.Fatalf("opened %d, result %+v", opened, result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("edc file blocked on a FIFO")
	}
}

func TestFileIdentityStuckPathIsSkippedAfterTheTimeout(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	good := fileTestWrite(t, dir, "good", []byte("x"))
	stuck, later := filepath.Join(dir, "stuck"), filepath.Join(dir, "later")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	src := defaultFileSources()
	src.Lstat = func(name string) (os.FileInfo, error) {
		if name == stuck {
			<-release
		}
		return os.Lstat(name)
	}
	started := time.Now()
	code, report := fileTestJSON(t, src, "--timeout", "200ms", good, stuck, later)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("took %s", elapsed)
	}
	if code != 0 || len(report.Results) != 3 {
		t.Fatalf("code %d results %+v", code, report.Results)
	}
	if report.Results[0].Status != StatusPass {
		t.Fatalf("good: %+v", report.Results[0])
	}
	for _, result := range report.Results[1:] {
		if result.Status != StatusSkip {
			t.Fatalf("not skipped: %+v", result)
		}
	}
	if !strings.Contains(report.Results[1].Summary, "no answer within 200ms") || report.Results[2].Metrics["path"] != later {
		t.Fatalf("results: %+v", report.Results[1:])
	}
}

func TestFileIdentityEscapeBytesInANameAreNotWrittenRaw(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	path := fileTestWrite(t, dir, "bad\x1b[2Jname", []byte("x"))
	other := fileTestWrite(t, dir, "other", []byte("y"))
	for _, args := range [][]string{{path}, {path, other}} {
		code, output := fileTestTerminal(t, nil, args...)
		if code != 0 || strings.Contains(output, "\x1b") || !strings.Contains(output, "name") {
			t.Fatalf("code %d output %q", code, output)
		}
	}
	_, report := fileTestJSON(t, nil, path)
	if fileTestOne(t, report).Metrics["path"] != path {
		t.Fatal("JSON keeps the name as it is")
	}
}

func TestFileIdentityTerminalShowsABlockForOnePathAndALineForEach(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	one := fileTestWrite(t, dir, "one.txt", []byte("1"))
	two := filepath.Join(dir, "two")
	if err := os.Mkdir(two, 0o755); err != nil {
		t.Fatal(err)
	}
	_, block := fileTestTerminal(t, nil, one)
	for _, want := range []string{one, "kind:", "regular", "real path:"} {
		if !strings.Contains(block, want) {
			t.Errorf("block misses %q:\n%s", want, block)
		}
	}
	_, lines := fileTestTerminal(t, nil, one, two)
	rows := strings.Split(strings.TrimRight(lines, "\n"), "\n")
	if len(rows) != 2 || !strings.Contains(rows[0], "regular") || !strings.Contains(rows[0], one) || !strings.Contains(rows[1], "directory") {
		t.Fatalf("lines: %q", lines)
	}
}

func TestFileIdentityJSONDecodesIntoTheReport(t *testing.T) {
	fileTestInspectors(t)
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	_, report := fileTestJSON(t, nil, path)
	if report.SchemaVersion == "" || report.Tool.Name != "edc" || report.Summary.Pass != 1 {
		t.Fatalf("report: %+v", report)
	}
}

func TestFileIdentityNeedsAPath(t *testing.T) {
	fileTestInspectors(t)
	if code, _ := fileTestTerminal(t, nil); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

func TestFileIdentityMeasuresTheDuration(t *testing.T) {
	fileTestInspectors(t)
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	src := defaultFileSources()
	src.Lstat = func(name string) (os.FileInfo, error) {
		time.Sleep(30 * time.Millisecond)
		return os.Lstat(name)
	}
	_, report := fileTestJSON(t, src, path)
	if result := fileTestOne(t, report); result.DurationMS < 20 {
		t.Fatalf("duration_ms %d", result.DurationMS)
	}
}

func TestFileIdentityRunsThroughTheCommandTable(t *testing.T) {
	fileTestInspectors(t)
	fileTestEnglish(t)
	missing := filepath.Join(t.TempDir(), "missing")
	if code := Run([]string{"file", "--json", filepath.Join(t.TempDir(), "r.json"), missing}, "test"); code != 1 {
		t.Fatalf("edc file on a missing path exits %d, want 1", code)
	}
}

func TestFileIdentityCompletionOffersPathsAndOptions(t *testing.T) {
	for name, script := range map[string]string{"zsh": zshCompletion, "bash": bashCompletion} {
		start := strings.Index(script, "    file)")
		if start < 0 {
			start = strings.Index(script, "        file)")
		}
		if start < 0 {
			t.Fatalf("%s completion has no file block", name)
		}
		block, _, _ := strings.Cut(script[start:], ";;")
		for _, want := range []string{"--full", "--hash"} {
			if !strings.Contains(block, want) {
				t.Errorf("%s file completion misses %s: %q", name, want, block)
			}
		}
		if !strings.Contains(block, "_files") && !strings.Contains(block, "_edc_paths -f") {
			t.Errorf("%s file completion does not complete paths: %q", name, block)
		}
	}
}
