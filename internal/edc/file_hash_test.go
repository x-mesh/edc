package edc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// "abc"의 sha256이다.
const fileHashABC = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

func fileHashRun(t *testing.T, dir, name string, content []byte, args ...string) Result {
	t.Helper()
	fileTestInspectors(t, fileHashInspector)
	path := fileTestWrite(t, dir, name, content)
	_, report := fileTestJSON(t, nil, append([]string{"--hash"}, append(args, path)...)...)
	return fileTestOne(t, report)
}

func TestFileHashKnownDigest(t *testing.T) {
	result := fileHashRun(t, t.TempDir(), "a.bin", []byte("abc"))
	if result.Metrics["hash_sha256"] != fileHashABC || result.Status != StatusPass {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileHashOffByDefault(t *testing.T) {
	fileTestInspectors(t, fileHashInspector)
	path := fileTestWrite(t, t.TempDir(), "a.bin", []byte("abc"))
	_, report := fileTestJSON(t, nil, path)
	if _, ok := fileTestOne(t, report).Metrics["hash_sha256"]; ok {
		t.Fatal("no digest without --hash")
	}
}

func TestFileHashTerminalShowsDigest(t *testing.T) {
	fileTestInspectors(t, fileHashInspector)
	path := fileTestWrite(t, t.TempDir(), "a.bin", []byte("abc"))
	_, output := fileTestTerminal(t, nil, "--hash", path)
	if !strings.Contains(output, fileHashABC) {
		t.Fatalf("output:\n%s", output)
	}
}

func TestFileHashChecksumsMatch(t *testing.T) {
	dir := t.TempDir()
	fileTestWrite(t, dir, "checksums.txt", []byte(fileHashABC+"  a.bin\n"))
	result := fileHashRun(t, dir, "a.bin", []byte("abc"))
	if result.Metrics["hash_checksums"] != "match" || result.Status != StatusPass {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileHashChecksumsStarForm(t *testing.T) {
	dir := t.TempDir()
	fileTestWrite(t, dir, "checksums.txt", []byte(strings.ToUpper(fileHashABC)+" *a.bin\n"))
	if result := fileHashRun(t, dir, "a.bin", []byte("abc")); result.Metrics["hash_checksums"] != "match" {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileHashChecksumsMismatchWarnsWithBothDigests(t *testing.T) {
	dir := t.TempDir()
	other := sha256.Sum256([]byte("other"))
	want := hex.EncodeToString(other[:])
	fileTestWrite(t, dir, "checksums.txt", []byte(want+"  a.bin\n"))
	result := fileHashRun(t, dir, "a.bin", []byte("abc"))
	if result.Metrics["hash_checksums"] != "mismatch" || result.Status != StatusWarn {
		t.Fatalf("result: %+v", result)
	}
	joined := strings.Join(result.Warnings, "|")
	if !strings.Contains(joined, want) || !strings.Contains(joined, fileHashABC) {
		t.Fatalf("warnings: %q", joined)
	}
}

func TestFileHashChecksumsNoEntry(t *testing.T) {
	dir := t.TempDir()
	fileTestWrite(t, dir, "checksums.txt", []byte(fileHashABC+"  other.bin\n"))
	result := fileHashRun(t, dir, "a.bin", []byte("abc"))
	if result.Metrics["hash_checksums"] != "no_entry" || result.Status != StatusPass {
		t.Fatalf("result: %+v", result)
	}
}

func TestFileHashNoChecksumsFileAddsNothing(t *testing.T) {
	result := fileHashRun(t, t.TempDir(), "a.bin", []byte("abc"))
	if _, ok := result.Metrics["hash_checksums"]; ok {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileHashChecksumsFIFOIsIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "checksums.txt"), 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan Result, 1)
	go func() { done <- fileHashRun(t, dir, "a.bin", []byte("abc")) }()
	select {
	case result := <-done:
		if result.Metrics["hash_sha256"] != fileHashABC {
			t.Fatalf("result: %+v", result)
		}
		if _, ok := result.Metrics["hash_checksums"]; ok {
			t.Fatalf("a FIFO list is ignored: %+v", result.Metrics)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hang on a FIFO named checksums.txt")
	}
}

func TestFileHashChecksumsOverOneMiBIsIgnored(t *testing.T) {
	dir := t.TempDir()
	list := fileHashABC + "  a.bin\n" + strings.Repeat("#", 1<<20)
	fileTestWrite(t, dir, "checksums.txt", []byte(list))
	result := fileHashRun(t, dir, "a.bin", []byte("abc"))
	if _, ok := result.Metrics["hash_checksums"]; ok {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileHashOfChecksumsFileItselfComputesNothing(t *testing.T) {
	result := fileHashRun(t, t.TempDir(), "checksums.txt", []byte("abc"))
	if _, ok := result.Metrics["hash_sha256"]; ok {
		t.Fatalf("metrics: %+v", result.Metrics)
	}
}

func TestFileHashDirectoryComputesNothing(t *testing.T) {
	fileTestInspectors(t, fileHashInspector)
	_, report := fileTestJSON(t, nil, "--hash", t.TempDir())
	result := fileTestOne(t, report)
	if _, ok := result.Metrics["hash_sha256"]; ok || result.Status != StatusPass {
		t.Fatalf("result: %+v", result)
	}
	_, output := fileTestTerminal(t, nil, "--hash", t.TempDir())
	if !strings.Contains(output, "not computed") {
		t.Fatalf("the output must say why:\n%s", output)
	}
}

func TestFileHashOverLimitIsNotMeasured(t *testing.T) {
	saved := fileHashLimit
	fileHashLimit = 10
	t.Cleanup(func() { fileHashLimit = saved })
	dir := t.TempDir()
	result := fileHashRun(t, dir, "a.bin", []byte(strings.Repeat("x", 100)))
	if _, ok := result.Metrics["hash_sha256"]; ok || result.Metrics["not_measured"] == nil || !strings.HasPrefix(result.Next, "edc file --full ") {
		t.Fatalf("result: %+v", result)
	}
	full := fileHashRun(t, t.TempDir(), "a.bin", []byte(strings.Repeat("x", 100)), "--full")
	sum := sha256.Sum256([]byte(strings.Repeat("x", 100)))
	if full.Metrics["hash_sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("--full: %+v", full.Metrics)
	}
}

func TestFileHashCancelledContextIsNotMeasured(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.bin", []byte("abc"))
	facts := fileTestFacts(t, path)
	facts.Hash = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output := fileHashInspector.Inspect(ctx, facts)
	list, _ := output.Metrics["not_measured"].([]string)
	if _, ok := output.Metrics["hash_sha256"]; ok || len(list) != 1 || !strings.Contains(list[0], "timeout") {
		t.Fatalf("output: %+v", output)
	}
}

func TestFileHashFollowsSymlinkToRegularFile(t *testing.T) {
	fileTestInspectors(t, fileHashInspector)
	dir := t.TempDir()
	target := fileTestWrite(t, dir, "real.bin", []byte("abc"))
	link := filepath.Join(dir, "link.bin")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, report := fileTestJSON(t, nil, "--hash", link)
	if fileTestOne(t, report).Metrics["hash_sha256"] != fileHashABC {
		t.Fatalf("report: %+v", report)
	}
}
