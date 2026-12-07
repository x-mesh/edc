package edc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fileTestFacts는 runFile이 채우는 것과 같은 방식으로 경로 하나의 사실을 만든다.
func fileTestFacts(t *testing.T, path string) *fileFacts {
	t.Helper()
	facts, err := fileIdentify(path, defaultFileSources())
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

func TestFileReadWholeReadsChunksInOrder(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789abcdef"), 20000)
	path := fileTestWrite(t, t.TempDir(), "big", content)
	var got []byte
	largest := 0
	measured, err := fileReadWhole(context.Background(), fileTestFacts(t, path), 0, func(chunk []byte) error {
		largest = max(largest, len(chunk))
		got = append(got, chunk...)
		return nil
	})
	if err != nil || !measured || !bytes.Equal(got, content) || largest > 64<<10 {
		t.Fatalf("measured %t err %v len %d largest %d", measured, err, len(got), largest)
	}
}

func TestFileReadWholeStopsAtTheLimitUnlessFull(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "big", bytes.Repeat([]byte("x"), 1000))
	facts := fileTestFacts(t, path)
	called := false
	measured, err := fileReadWhole(context.Background(), facts, 100, func([]byte) error { called = true; return nil })
	if measured || err != nil || called {
		t.Fatalf("measured %t err %v called %t", measured, err, called)
	}
	facts.Full = true
	total := 0
	measured, err = fileReadWhole(context.Background(), facts, 100, func(chunk []byte) error { total += len(chunk); return nil })
	if !measured || err != nil || total != 1000 {
		t.Fatalf("--full: measured %t err %v total %d", measured, err, total)
	}
}

func TestFileReadWholeStopsWhenTheContextEnds(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "big", bytes.Repeat([]byte("x"), 300<<10))
	ctx, cancel := context.WithCancel(context.Background())
	chunks := 0
	measured, err := fileReadWhole(ctx, fileTestFacts(t, path), 0, func([]byte) error { chunks++; cancel(); return nil })
	if measured || !errors.Is(err, context.Canceled) || chunks != 1 {
		t.Fatalf("measured %t err %v chunks %d", measured, err, chunks)
	}
}

func TestFileReadWholeReturnsTheCallbackError(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	stop := errors.New("stop")
	if measured, err := fileReadWhole(context.Background(), fileTestFacts(t, path), 0, func([]byte) error { return stop }); measured || !errors.Is(err, stop) {
		t.Fatalf("measured %t err %v", measured, err)
	}
}

func TestFileReadOpenRegularRefusesAFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if file, err := fileOpenRegular(fileTestFacts(t, fifo)); err == nil {
		file.Close()
		t.Fatal("a FIFO must not open")
	}
}

func TestFileReadNotMeasuredNamesTheFullCommand(t *testing.T) {
	fileTestEnglish(t)
	path := filepath.Join(t.TempDir(), "a b")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := fileNotMeasured(fileTestFacts(t, path), "text")
	if len(output.Next) != 1 || output.Next[0] != "edc file --full '"+path+"'" {
		t.Fatalf("next: %q", output.Next)
	}
	if listed, _ := output.Metrics["not_measured"].([]string); len(listed) != 1 || listed[0] != "text: size_limit" {
		t.Fatalf("metrics: %+v", output.Metrics)
	}
	if len(output.Sections) != 1 || len(output.Sections[0].Lines) != 1 || output.Sections[0].Lines[0].Value != "text: the file is larger than the read limit" {
		t.Fatalf("sections: %+v", output.Sections)
	}
}

func TestFileReadDoesNotOpenAPathSwappedToAFIFO(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "swap", []byte("data"))
	facts := fileTestFacts(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skip("mkfifo:", err)
	}
	opened := false
	open := facts.Src.Open
	src := *facts.Src
	src.Open = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		opened = true
		return open(name, flag, perm)
	}
	facts.Src = &src
	if file, err := fileOpenRegular(facts); err == nil {
		file.Close()
		t.Fatal("opened a FIFO")
	}
	if opened {
		t.Fatal("opened the path after it became a FIFO")
	}
}
