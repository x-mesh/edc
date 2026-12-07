package edc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var fileDirGzip = []byte{0x1f, 0x8b, 0x08, 0x00, 0, 0, 0, 0, 0, 0xff}

func fileDirTestMetrics(t *testing.T, result Result) map[string]interface{} {
	t.Helper()
	metrics, ok := result.Metrics["directory"].(map[string]interface{})
	if !ok {
		t.Fatalf("metrics.directory missing: %+v", result.Metrics)
	}
	return metrics
}

func fileDirTestTypes(t *testing.T, metrics map[string]interface{}) map[string][2]float64 {
	t.Helper()
	list, _ := metrics["by_type"].([]interface{})
	types := map[string][2]float64{}
	var previous float64 = 1 << 30
	for _, item := range list {
		row := item.(map[string]interface{})
		count := row["count"].(float64)
		if count > previous {
			t.Errorf("by_type is not sorted by count: %v", list)
		}
		previous = count
		types[row["type"].(string)] = [2]float64{count, row["bytes"].(float64)}
	}
	return types
}

func TestFileDirMixedTypes(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	fileTestWrite(t, dir, "a.txt", []byte("hello\n"))
	fileTestWrite(t, dir, "b.txt", []byte("world!\n"))
	fileTestWrite(t, dir, "c.png", []byte("\x89PNG\r\n\x1a\nxx"))
	fileTestWrite(t, dir, "fake.txt", fileDirGzip)
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fileTestWrite(t, sub, "deep.txt", []byte("not counted"))
	_, report := fileTestJSON(t, nil, dir)
	result := fileTestOne(t, report)
	if result.Status != StatusPass {
		t.Fatalf("status: %+v", result)
	}
	metrics := fileDirTestMetrics(t, result)
	if metrics["entries"] != float64(6) || metrics["complete"] != true || metrics["mismatches"] != float64(1) {
		t.Fatalf("directory: %+v", metrics)
	}
	types := fileDirTestTypes(t, metrics)
	if types["text"] != [2]float64{2, 13} || types["png"][0] != 1 || types["gzip"][0] != 1 {
		t.Fatalf("by_type: %+v", types)
	}
	kinds, _ := metrics["kinds"].(map[string]interface{})
	if kinds["symlink"] != float64(1) || kinds["directory"] != float64(1) {
		t.Fatalf("kinds: %+v", kinds)
	}
	want := "edc du " + quoteLocalShellWord(dir)
	if result.Next != want {
		t.Fatalf("next: %q, want %q", result.Next, want)
	}
	if _, ok := result.Metrics["hash"]; ok {
		t.Fatalf("a directory result must not hash: %+v", result.Metrics)
	}
}

func TestFileDirEmptyDirectory(t *testing.T) {
	fileTestInspectors(t)
	_, report := fileTestJSON(t, nil, t.TempDir())
	result := fileTestOne(t, report)
	metrics := fileDirTestMetrics(t, result)
	if result.Status != StatusPass || metrics["entries"] != float64(0) || metrics["complete"] != true || metrics["mismatches"] != float64(0) {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileDirFIFOAndBrokenLinkReturn(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip("no FIFO:", err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "broken")); err != nil {
		t.Fatal(err)
	}
	fileTestWrite(t, dir, "a.txt", []byte("x"))
	done := make(chan Report, 1)
	go func() {
		_, report := fileTestJSON(t, nil, dir)
		done <- report
	}()
	select {
	case report := <-done:
		metrics := fileDirTestMetrics(t, fileTestOne(t, report))
		kinds, _ := metrics["kinds"].(map[string]interface{})
		if metrics["entries"] != float64(3) || kinds["fifo"] != float64(1) || kinds["symlink"] != float64(1) {
			t.Fatalf("directory: %+v", metrics)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the scan blocked on a FIFO or a broken link")
	}
}

func TestFileDirEntryLimit(t *testing.T) {
	fileTestInspectors(t)
	saved := fileDirEntryLimit
	fileDirEntryLimit = 3
	t.Cleanup(func() { fileDirEntryLimit = saved })
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		fileTestWrite(t, dir, name, []byte("x"))
	}
	_, report := fileTestJSON(t, nil, dir)
	result := fileTestOne(t, report)
	metrics := fileDirTestMetrics(t, result)
	if metrics["entries"] != float64(3) || metrics["complete"] != false || !strings.Contains(result.Summary, "first 3 entries") {
		t.Fatalf("result: %+v", result)
	}
	exact := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		fileTestWrite(t, exact, name, []byte("x"))
	}
	_, report = fileTestJSON(t, nil, exact)
	if metrics := fileDirTestMetrics(t, fileTestOne(t, report)); metrics["complete"] != true {
		t.Fatalf("a directory with exactly the limit is complete: %+v", metrics)
	}
}

func TestFileDirStopsEarlyAtTheDeadline(t *testing.T) {
	fileTestEnglish(t)
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c", "d"} {
		fileTestWrite(t, dir, name, []byte("x"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := defaultFileSources()
	real := src.Lstat
	calls := 0
	src.Lstat = func(path string) (os.FileInfo, error) {
		if path != dir {
			if calls++; calls == 2 {
				cancel()
			}
		}
		return real(path)
	}
	facts, err := fileIdentify(dir, src)
	if err != nil {
		t.Fatal(err)
	}
	result := Result{Metrics: map[string]interface{}{}}
	fileDirSummarize(ctx, facts, &result, &fileEntry{})
	metrics, _ := result.Metrics["directory"].(map[string]interface{})
	if metrics == nil || metrics["complete"] != false || metrics["entries"].(int) < 1 || metrics["entries"].(int) >= 4 {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "stopped early") {
		t.Fatalf("warnings: %q", result.Warnings)
	}
}

func TestFileDirUnreadableDirectoryFails(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	src := defaultFileSources()
	open := src.Open
	src.Open = func(path string, flag int, mode os.FileMode) (*os.File, error) {
		if strings.HasSuffix(path, filepath.Base(dir)) {
			return nil, os.ErrPermission
		}
		return open(path, flag, mode)
	}
	code, report := fileTestJSON(t, src, dir)
	result := fileTestOne(t, report)
	if result.Status != StatusFail || result.Error == nil || code == 0 {
		t.Fatalf("exit %d: %+v", code, result)
	}
}

func TestFileDirSeveralPathsPrintOneLineEach(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	one := fileTestWrite(t, dir, "one.txt", []byte("12345"))
	two := fileTestWrite(t, dir, "two.txt", fileDirGzip)
	three := fileTestWrite(t, dir, "three.md", []byte("# t"))
	_, output := fileTestTerminal(t, nil, one, two, three)
	rows := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if len(rows) != 3 {
		t.Fatalf("rows: %q", output)
	}
	for index, want := range []string{one, two, three} {
		if !strings.Contains(rows[index], want) {
			t.Errorf("row %d misses %s: %q", index, want, rows[index])
		}
	}
	if !strings.Contains(rows[0], " 5 B ") || !strings.Contains(rows[1], "gzip") || !strings.Contains(rows[1], ".txt") {
		t.Fatalf("size, type or finding is missing: %q", rows)
	}
}

func TestFileDirOneLineShowsTheTypeDetailOnce(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	one := fileTestWrite(t, dir, "run", []byte("#!/bin/sh\necho\n"))
	two := fileTestWrite(t, dir, "note.txt", []byte("hello\n"))
	_, output := fileTestTerminal(t, nil, one, two)
	rows := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if len(rows) != 2 || strings.Count(rows[0], "/bin/sh") != 1 {
		t.Fatalf("rows: %q", rows)
	}
}

func TestFileDirMixedWithFilesPrintsTheDirectorySummaryLine(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "d")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	fileTestWrite(t, root, "a.txt", []byte("x"))
	fileTestWrite(t, root, "b.txt", []byte("y"))
	file := fileTestWrite(t, dir, "f.txt", []byte("z"))
	_, output := fileTestTerminal(t, nil, root, file, filepath.Join(dir, "missing"))
	rows := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if len(rows) != 3 || !strings.Contains(rows[0], "directory") || !strings.Contains(rows[0], "2 entries") || !strings.Contains(rows[0], "text 2") {
		t.Fatalf("rows: %q", output)
	}
	if code, _ := fileTestTerminal(t, nil, root, file, filepath.Join(dir, "missing")); code == 0 {
		t.Fatal("a missing path must fail the command")
	}
}

func TestFileDirSingleDirectoryBlockListsTheTypes(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	fileTestWrite(t, dir, "a.txt", []byte("x"))
	fileTestWrite(t, dir, "b.gz", fileDirGzip)
	_, output := fileTestTerminal(t, nil, dir)
	for _, want := range []string{"entries: 2", "text", "gzip", "edc du"} {
		if !strings.Contains(output, want) {
			t.Errorf("block misses %q:\n%s", want, output)
		}
	}
}

type fileDirFailingReader struct {
	entries []os.DirEntry
	calls   int
}

func (reader *fileDirFailingReader) ReadDir(n int) ([]os.DirEntry, error) {
	reader.calls++
	if reader.calls == 1 {
		return reader.entries[:min(n, len(reader.entries))], nil
	}
	return nil, syscall.EIO
}

func TestFileDirReadErrorAfterTheLimitIsNotHidden(t *testing.T) {
	fileTestEnglish(t)
	saved := fileDirEntryLimit
	fileDirEntryLimit = 2
	t.Cleanup(func() { fileDirEntryLimit = saved })
	dir := t.TempDir()
	fileTestWrite(t, dir, "a", []byte("x"))
	fileTestWrite(t, dir, "b", []byte("y"))
	listed, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := fileIdentify(dir, defaultFileSources())
	if err != nil {
		t.Fatal(err)
	}
	scan := &fileDirScan{byType: map[string]*fileDirType{}, kinds: map[string]int{}}
	_, readErr := fileDirRead(context.Background(), &fileDirFailingReader{entries: listed}, facts.RealPath, facts, scan)
	if readErr == nil || scan.complete || scan.entries != 2 {
		t.Fatalf("err %v complete %v entries %d", readErr, scan.complete, scan.entries)
	}
}

func TestFileDirSymlinkToAFileShowsTheTargetSize(t *testing.T) {
	fileTestInspectors(t)
	dir := t.TempDir()
	target := fileTestWrite(t, dir, "target.txt", []byte("12345678"))
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, output := fileTestTerminal(t, nil, link, target)
	if first := strings.Split(output, "\n")[0]; !strings.Contains(first, " 8 B ") {
		t.Fatalf("link row: %q", output)
	}
}
