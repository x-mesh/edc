package edc

import (
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// codecSendSignal은 sig를 이 process에 보내고, 등록된 모든 channel이 받을 때까지 기다린다. Go는 신호를 하나씩 나눠 주므로 두
// 번째 신호가 오면 첫 번째는 이미 모두 전달됐다.
func codecSendSignal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	seen := make(chan os.Signal, 2)
	signal.Notify(seen, sig)
	defer signal.Stop(seen)
	for range 2 {
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-seen:
		case <-time.After(10 * time.Second):
			t.Fatal("the signal did not arrive")
		}
	}
}

func codecSignalAt(t *testing.T, stage string, send func()) {
	codecRemoveHook = func(now string) {
		if now == stage {
			send()
		}
	}
	t.Cleanup(func() { codecRemoveHook = nil })
}

// 입력을 옮긴 뒤 신호를 받으면 입력을 제자리로 되돌리고, 남은 입력은 건드리지 않고 끝낸다.
func TestCompressRestoresTheInputOnASignal(t *testing.T) {
	for _, stage := range []string{"move", "delete"} {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
			t.Run(stage+"/"+sig.String(), func(t *testing.T) {
				dir := t.TempDir()
				first, second := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")
				codecWrite(t, first, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
				codecWrite(t, second, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
				codecSignalAt(t, stage, func() { codecSendSignal(t, sig) })
				stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
				if err != nil {
					t.Fatal(err)
				}
				defer stderr.Close()
				if code := compressRun([]string{"--rm", first, second}, os.Stdin, os.Stdout, stderr); code != 128+int(sig) {
					t.Errorf("exit code %d", code)
				}
				codecExpectRestored(t, dir, first)
				if _, err := os.Stat(second + ".gz"); err == nil {
					t.Error("edc went on to the next input")
				}
				if text, _ := os.ReadFile(stderr.Name()); !strings.Contains(string(text), T("compress.error.interrupted")) {
					t.Errorf("stderr %q", text)
				}
			})
		}
	}
}

func TestPackRestoresTheInputOnASignal(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")
	codecWrite(t, first, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
	codecWrite(t, second, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
	codecSignalAt(t, "delete", func() { codecSendSignal(t, syscall.SIGHUP) })
	var output strings.Builder
	if code := packRun(t.Context(), []string{"--rm", first, second}, &output, &output); code != 4 {
		t.Errorf("exit code %d\n%s", code, output.String())
	}
	codecExpectRestored(t, dir, first)
	if _, err := os.Stat(second + ".gz"); err == nil {
		t.Error("pack went on to the next input")
	}
}

// 입력이 바뀌어 남기는 동안 온 신호도 중단으로 알린다. 그러지 않으면 SIGHUP이 pack을 종료 코드 4 대신 신호로 끝낸다.
func TestPackReportsASignalThatCameWithAnotherError(t *testing.T) {
	again := make(chan os.Signal, 8)
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")
	codecWrite(t, first, []byte("old!\n"), 0o644, time.Now().Add(-time.Hour))
	codecWrite(t, second, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
	codecRemoveHook = func(stage string) {
		switch stage {
		case "move":
			if err := os.WriteFile(first, []byte("line\n"), 0o644); err != nil {
				t.Error(err)
			}
		case "restore":
			codecSendSignal(t, syscall.SIGHUP)
			// 다시 보낸 SIGHUP이 이 시험 process를 끝내지 않게 받아 둔다.
			signal.Notify(again, syscall.SIGHUP)
		}
	}
	t.Cleanup(func() { codecRemoveHook = nil; signal.Stop(again) })
	var output strings.Builder
	if code := packRun(t.Context(), []string{"--rm", first, second}, &output, &output); code != 4 {
		t.Errorf("exit code %d\n%s", code, output.String())
	}
	codecExpectRestored(t, dir, first)
	if _, err := os.Stat(second + ".gz"); err == nil {
		t.Error("pack went on to the next input")
	}
	select {
	case <-again:
		t.Error("the signal was sent again")
	case <-time.After(200 * time.Millisecond):
	}
}

// 되돌리지 못한 입력을 그대로 두었다고 알리지 않는다. 원래 오류를 돌려주고 신호는 다시 보낸다.
func TestCodecSignalDoesNotHideAFailedRestore(t *testing.T) {
	again := make(chan os.Signal, 8)
	path := filepath.Join(t.TempDir(), "a.log")
	codecWrite(t, path, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
	codecRemoveHook = func(stage string) {
		switch stage {
		case "delete":
			codecSendSignal(t, syscall.SIGTERM)
		case "restore":
			signal.Notify(again, syscall.SIGTERM)
			if err := os.WriteFile(path, []byte("taken\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { codecRemoveHook = nil; signal.Stop(again) })
	_, err := codecPath(path, codecRemoveOptions(), false)
	var link *os.LinkError
	if !errors.As(err, &link) {
		t.Errorf("err = %v, want the two paths", err)
	}
	select {
	case <-again:
	case <-time.After(10 * time.Second):
		t.Error("the signal was lost")
	}
}

func codecExpectRestored(t *testing.T, dir, path string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != "line\n" {
		t.Errorf("input holds %q err %v", data, err)
	}
	if held, _ := filepath.Glob(filepath.Join(dir, ".edc-*")); len(held) != 0 {
		t.Errorf("left %v", held)
	}
}

// nohup이 무시하게 둔 SIGHUP은 계속 무시한다.
func TestCompressKeepsAnIgnoredSignalIgnored(t *testing.T) {
	signal.Ignore(syscall.SIGHUP)
	t.Cleanup(func() { signal.Reset(syscall.SIGHUP) })
	path := filepath.Join(t.TempDir(), "a.log")
	codecWrite(t, path, []byte("line\n"), 0o644, time.Now().Add(-time.Hour))
	codecSignalAt(t, "delete", func() {
		if !signal.Ignored(syscall.SIGHUP) {
			t.Error("edc took a signal that was ignored")
		}
	})
	if _, err := codecPath(path, codecRemoveOptions(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the input stays")
	}
}

// 마지막 확인 뒤에 온 신호는 사라지지 않고 다시 전달된다.
func TestCodecInterruptSendsALateSignalAgain(t *testing.T) {
	interrupt := codecHoldSignals()
	codecSendSignal(t, syscall.SIGTERM)
	again := make(chan os.Signal, 1)
	signal.Notify(again, syscall.SIGTERM)
	defer signal.Stop(again)
	if err := interrupt.release(nil, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-again:
	case <-time.After(10 * time.Second):
		t.Fatal("the signal was lost")
	}
}
