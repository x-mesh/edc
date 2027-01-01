package edc

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func logLockTestRun(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	full := append([]string{"--output", filepath.Join(dir, "run.log")}, args...)
	code := runLogWithStreams(full, logStreams{stdin: strings.NewReader(""), stdout: &bytes.Buffer{}, stderr: &stderr})
	return code, stderr.String()
}

func logLockTestHold(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := openLogLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	held, err := tryLockLogFile(file)
	if err != nil || !held {
		t.Fatalf("hold %s: %v %v", path, held, err)
	}
	return file
}

func TestLogNoOverlapSkipsWhileTheLockIsHeld(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	marker := filepath.Join(dir, "ran")
	holder := logLockTestHold(t, lock)
	code, stderr := logLockTestRun(t, dir, "--lock", lock, "--no-overlap", "--", "touch", marker)
	if code != 0 || !strings.Contains(stderr, "skipped: another run holds "+lock) {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a skipped run started the command")
	}
	if _, err := os.Stat(filepath.Join(dir, "run.log")); err == nil {
		t.Fatal("a skipped run wrote a log record")
	}
	holder.Close()
	if code, stderr := logLockTestRun(t, dir, "--lock", lock, "--no-overlap", "--", "touch", marker); code != 0 || stderr != "" {
		t.Fatalf("after release: code %d stderr %q", code, stderr)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the command did not run once the lock was free")
	}
}

func TestLogLockWaitsAndAThirdRunSkips(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	marker := filepath.Join(dir, "ran")
	holder := logLockTestHold(t, lock)
	type outcome struct {
		code   int
		stderr string
	}
	waiter := make(chan outcome, 1)
	wait := func() {
		code, stderr := logLockTestRun(t, dir, "--lock", lock, "--", "touch", marker)
		waiter <- outcome{code, stderr}
	}
	go wait()
	deadline := time.Now().Add(5 * time.Second)
	for {
		probe, err := openLogLockFile(lock + logLockWaitSuffix)
		if err == nil {
			free, _ := tryLockLogFile(probe)
			probe.Close()
			if !free {
				break
			}
		}
		// 확인하느라 잠근 순간에 두 번째 실행이 오면 기다리는 실행이 있다고 보고 건너뛴다. 그때는 다시 시작한다.
		select {
		case result := <-waiter:
			if !strings.Contains(result.stderr, "one more is waiting") {
				t.Fatalf("waiter ended early: %+v", result)
			}
			go wait()
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the second run never took the wait lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, stderr := logLockTestRun(t, dir, "--lock", lock, "--", "touch", filepath.Join(dir, "third"))
	if code != 0 || !strings.Contains(stderr, "one more is waiting") {
		t.Fatalf("third run: code %d stderr %q", code, stderr)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the waiting run started while the lock was held")
	}
	holder.Close()
	select {
	case result := <-waiter:
		if result.code != 0 {
			t.Fatalf("waiter: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting run did not start after the release")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the waiting run did not run its command")
	}
	if _, err := os.Stat(filepath.Join(dir, "third")); err == nil {
		t.Fatal("the third run started its command")
	}
}

// logLockTestPass는 lock을 시도하고 지나가는 다른 실행처럼 대기 lock을 공유로 잡는다.
func logLockTestPass(t *testing.T, lock string) *os.File {
	t.Helper()
	file, err := openLogLockFile(lock + logLockWaitSuffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return file
}

// 기다리지 않고 지나가는 실행을 기다리는 실행으로 보면, 기다려야 할 실행이 명령을 돌리지 않고 종료 코드 0으로 끝난다.
func TestLogLockWaitsBesideAPassingRun(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	marker := filepath.Join(dir, "ran")
	holder := logLockTestHold(t, lock)
	defer holder.Close()
	passing := logLockTestPass(t, lock)
	defer passing.Close()
	type outcome struct {
		code   int
		stderr string
	}
	waiter := make(chan outcome, 1)
	go func() {
		code, stderr := logLockTestRun(t, dir, "--lock", lock, "--", "touch", marker)
		waiter <- outcome{code, stderr}
	}()
	select {
	case result := <-waiter:
		t.Fatalf("the run did not wait: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
	// 지나가던 실행이 끝나면 이 실행이 대기 자리를 잡아, 다음 실행은 건너뛴다.
	passing.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, stderr := logLockTestRun(t, dir, "--lock", lock, "--no-overlap", "--", "touch", filepath.Join(dir, "third"))
		if code != 0 {
			t.Fatalf("third run: code %d stderr %q", code, stderr)
		}
		if strings.Contains(stderr, "one more is waiting") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run never took the waiting place: %q", stderr)
		}
		time.Sleep(5 * time.Millisecond)
	}
	holder.Close()
	select {
	case result := <-waiter:
		if result.code != 0 || result.stderr != "" {
			t.Fatalf("waiter: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting run did not start after the release")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the waiting run did not run its command")
	}
}

func TestLogLockIsFreeBesideAPassingRun(t *testing.T) {
	for _, flags := range [][]string{nil, {"--no-overlap"}} {
		dir := t.TempDir()
		lock := filepath.Join(dir, "job.lock")
		marker := filepath.Join(dir, "ran")
		passing := logLockTestPass(t, lock)
		code, stderr := logLockTestRun(t, dir, append(append([]string{"--lock", lock}, flags...), "--", "touch", marker)...)
		passing.Close()
		if _, err := os.Stat(marker); err != nil || code != 0 || stderr != "" {
			t.Errorf("%v: code %d stderr %q, command ran: %v", flags, code, stderr, err == nil)
		}
	}
}

func TestLogLockSignalBesideAPassingRunExits(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	defer logLockTestHold(t, lock).Close()
	defer logLockTestPass(t, lock).Close()
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM
	var stderr bytes.Buffer
	run, code, done := acquireLogRunLock(logOptions{lock: lock, command: []string{"true"}}, &stderr, signals, false)
	if run != nil || code != signalExitCode(syscall.SIGTERM) || !done {
		t.Fatalf("run %v code %d done %v stderr %q", run, code, done, stderr.String())
	}
}

func TestLogLockRunDoesNotPassAWaiter(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	waiter := logLockTestHold(t, lock+logLockWaitSuffix)
	defer waiter.Close()
	for _, args := range [][]string{{"--lock", lock}, {"--lock", lock, "--no-overlap"}} {
		marker := filepath.Join(dir, "ran")
		code, stderr := logLockTestRun(t, dir, append(args, "--", "touch", marker)...)
		if code != 0 || !strings.Contains(stderr, "one more is waiting") {
			t.Fatalf("%v: code %d stderr %q", args, code, stderr)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%v ran ahead of the waiter", args)
		}
	}
}

func TestLogNoOverlapAloneLocksTheCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	command := []string{"touch", marker}
	path, err := logLockPath(logOptions{command: command}, logLockDirectory())
	if err != nil || !strings.HasPrefix(path, home) {
		t.Fatalf("path %s err %v", path, err)
	}
	holder := logLockTestHold(t, path)
	code, stderr := logLockTestRun(t, dir, append([]string{"--no-overlap", "--"}, command...)...)
	if code != 0 || !strings.Contains(stderr, "skipped: another run holds "+path) {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the same argv ran while its lock was held")
	}
	other := filepath.Join(dir, "other")
	if code, stderr := logLockTestRun(t, dir, "--no-overlap", "--", "touch", other); code != 0 || stderr != "" {
		t.Fatalf("another argv: code %d stderr %q", code, stderr)
	}
	holder.Close()
	if code, _ := logLockTestRun(t, dir, append([]string{"--no-overlap", "--"}, command...)...); code != 0 {
		t.Fatalf("after release: code %d", code)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the command did not run after the release")
	}
}

func TestLogLockSignalWhileWaitingExits(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	holder := logLockTestHold(t, lock)
	defer holder.Close()
	signals := make(chan os.Signal, 1)
	signals <- os.Interrupt
	var stderr bytes.Buffer
	held, code, done := acquireLogRunLock(logOptions{lock: lock, command: []string{"true"}}, &stderr, signals, false)
	if held != nil || !done || code != 130 {
		t.Fatalf("held %v done %v code %d", held, done, code)
	}
	probe := logLockTestHold(t, lock+logLockWaitSuffix)
	probe.Close()
}

func TestLogLockIgnoresAStaleFileAndPassesTheLockToTheCommand(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "job.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stderr := logLockTestRun(t, dir, "--lock", lock, "--no-overlap", "--", "sh", "-c", "[ -e /dev/fd/3 ]"); code != 0 {
		t.Fatalf("the command did not get the lock as fd 3: code %d stderr %q", code, stderr)
	}
	if code, _ := logLockTestRun(t, dir, "--", "sh", "-c", "[ -e /dev/fd/3 ]"); code == 0 {
		t.Fatal("without --lock the command must not get an extra descriptor")
	}
}

func TestLogLockPathAndName(t *testing.T) {
	dir := t.TempDir()
	first, err := logLockPath(logOptions{command: []string{"edc", "top", "-w", "a.db"}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	same, _ := logLockPath(logOptions{command: []string{"edc", "top", "-w", "a.db"}}, dir)
	other, _ := logLockPath(logOptions{command: []string{"edc", "top", "-w", "b.db"}}, dir)
	named, _ := logLockPath(logOptions{lock: "edc-poc", command: []string{"true"}}, dir)
	path, _ := logLockPath(logOptions{lock: "/app/data/../data/.edc.lock", command: []string{"true"}}, "")
	if first != same || first == other || filepath.Dir(first) != dir || !strings.HasPrefix(filepath.Base(first), "command-") ||
		named != filepath.Join(dir, "edc-poc.lock") || path != "/app/data/.edc.lock" {
		t.Fatalf("first %s same %s other %s named %s path %s", first, same, other, named, path)
	}
	if _, err := logLockPath(logOptions{lock: "edc-poc", command: []string{"true"}}, ""); err == nil {
		t.Fatal("a name without a lock directory must fail")
	}
	for _, name := range []string{"..", ".hidden", "a b", strings.Repeat("a", 65), "a\x00"} {
		if validLogLock(name) {
			t.Errorf("%q must be rejected", name)
		}
	}
	code, stderr := logLockTestRun(t, dir, "--lock", "a b", "--", "true")
	if code != 2 || !strings.Contains(stderr, "--lock must be") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}
