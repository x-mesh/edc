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
)

// logLockWaitSuffix names the second lock file beside a run lock. Only the run that holds it may wait,
// so a cron line whose job outlasts the interval keeps at most one run and one waiter, never a queue.
const logLockWaitSuffix = ".wait"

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
	// Every run takes the wait lock before the run lock. A run that finds a waiter skips, so it cannot take the
	// run lock in the moment between a release and the waiter's next try.
	wait, err := openLogLockFile(path + logLockWaitSuffix)
	if err != nil {
		return fail(path+logLockWaitSuffix, err)
	}
	defer wait.Close()
	if queued, err := tryLockLogFile(wait); err != nil || !queued {
		if err != nil {
			return fail(path+logLockWaitSuffix, err)
		}
		fmt.Fprintln(stderr, T("cli.log.lock_queue_full", path))
		return nil, 0, true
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
	if terminal {
		fmt.Fprintln(stderr, T("cli.log.lock_waiting", path))
	}
	interrupted, err := lockLogFile(run, signals)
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
