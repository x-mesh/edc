package edc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// logLockWaitSuffix names the second lock file beside a run lock. Only the run that holds it exclusively may
// wait, so a cron line whose job outlasts the interval keeps at most one run and one waiter, never a queue.
const logLockWaitSuffix = ".wait"

const logLockWaitRetry = 5 * time.Millisecond

var logLockNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// logLockDirectory sits beside the log directory, not in it: history reads every subdirectory of the log directory.
func logLockDirectory() string {
	path := recommendedLogOutputPath()
	if path == "" {
		return ""
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(filepath.Dir(path), "edc-locks")
	}
	return filepath.Join(filepath.Dir(path), "locks")
}

func validLogLock(lock string) bool {
	return lock == "" || strings.ContainsRune(lock, '/') || logLockNamePattern.MatchString(lock)
}

// logLockPath is a path when --lock holds a slash, a name in the lock directory otherwise, and the command
// key when only --no-overlap is given. The key hashes argv alone, so the same argv in another directory shares it.
func logLockPath(options logOptions, directory string) (string, error) {
	name := options.lock
	if strings.ContainsRune(name, '/') {
		return filepath.Clean(name), nil
	}
	if name == "" {
		key, err := commandKey(options.command)
		if err != nil {
			return "", err
		}
		name = "command-" + key
	}
	if directory == "" {
		return "", errors.New(T("cli.log.lock_directory"))
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(directory, name+".lock"), nil
}

// openLogLockFile opens read-only: flock needs no write access, and a lock file that another user made for
// flock(1) stays usable.
func openLogLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
}

// acquireLogRunLock returns the held run lock, or done with the exit code when the command must not start.
func acquireLogRunLock(options logOptions, stderr io.Writer, signals <-chan os.Signal, terminal bool) (*os.File, int, bool) {
	fail := func(path string, err error) (*os.File, int, bool) {
		fmt.Fprintln(stderr, T("cli.log.run_lock_failed", path, err))
		return nil, 2, true
	}
	path, err := logLockPath(options, logLockDirectory())
	if err != nil {
		return fail(options.lock, err)
	}
	// Every run shares the wait lock before it tries the run lock. A run that finds a waiter skips, so it cannot
	// take the run lock in the moment between a release and the waiter's next try. Sharing keeps a run that only
	// tries the run lock from looking like a waiter.
	wait, err := openLogLockFile(path + logLockWaitSuffix)
	if err != nil {
		return fail(path+logLockWaitSuffix, err)
	}
	defer wait.Close()
	queueFull := func() (*os.File, int, bool) {
		fmt.Fprintln(stderr, T("cli.log.lock_queue_full", path))
		return nil, 0, true
	}
	if shared, err := tryShareLogFile(wait); err != nil || !shared {
		if err != nil {
			return fail(path+logLockWaitSuffix, err)
		}
		return queueFull()
	}
	run, err := openLogLockFile(path)
	if err != nil {
		return fail(path, err)
	}
	if held, err := tryLockLogFile(run); err != nil || held {
		if err != nil {
			run.Close()
			return fail(path, err)
		}
		return run, 0, false
	}
	if options.noOverlap {
		run.Close()
		fmt.Fprintln(stderr, T("cli.log.lock_skipped", path))
		return nil, 0, true
	}
	queued, interrupted, err := becomeLogLockWaiter(wait, signals)
	if err != nil {
		run.Close()
		return fail(path+logLockWaitSuffix, err)
	}
	if interrupted != nil {
		run.Close()
		return nil, signalExitCode(interrupted), true
	}
	if !queued {
		run.Close()
		return queueFull()
	}
	if terminal {
		fmt.Fprintln(stderr, T("cli.log.lock_waiting", path))
	}
	interrupted, err = lockLogFile(run, signals)
	if err != nil {
		run.Close()
		return fail(path, err)
	}
	if interrupted != nil {
		run.Close()
		return nil, signalExitCode(interrupted), true
	}
	return run, 0, false
}

// becomeLogLockWaiter takes the wait lock exclusively, or returns false when another run already waits. A failed
// exclusive try can also come from runs that share the lock for a moment, and only a waiter refuses a shared try.
func becomeLogLockWaiter(wait *os.File, signals <-chan os.Signal) (bool, os.Signal, error) {
	for {
		if held, err := tryLockLogFile(wait); err != nil || held {
			return held, nil, err
		}
		if shared, err := tryShareLogFile(wait); err != nil || !shared {
			return false, nil, err
		}
		// Two runs that both kept their share here would block each other forever.
		unlockLogFile(wait)
		select {
		case received := <-signals:
			return false, received, nil
		case <-time.After(logLockWaitRetry):
		}
	}
}
