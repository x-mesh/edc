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

// Two more lock files stand beside a run lock. Only a run that is going to wait locks the seat, so a cron line
// whose job outlasts the interval keeps at most one run and one waiter, never a queue. The waiter also holds the
// wait lock exclusively, and every other run shares that lock while it tries the run lock, so a new run does not
// take the run lock ahead of the waiter. Only while a stopped run keeps its share can a new run go first.
const (
	logLockSeatSuffix = ".next"
	logLockWaitSuffix = ".wait"
)

const logLockRetry = 25 * time.Millisecond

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
	// A share kept during the output below would hold back the waiter for as long as stderr blocks.
	unlockLogFile(wait)
	if options.noOverlap {
		run.Close()
		fmt.Fprintln(stderr, T("cli.log.lock_skipped", path))
		return nil, 0, true
	}
	seat, err := openLogLockFile(path + logLockSeatSuffix)
	if err != nil {
		run.Close()
		return fail(path+logLockSeatSuffix, err)
	}
	defer seat.Close()
	if seated, err := tryLockLogFile(seat); err != nil || !seated {
		run.Close()
		if err != nil {
			return fail(path+logLockSeatSuffix, err)
		}
		return queueFull()
	}
	if terminal {
		fmt.Fprintln(stderr, T("cli.log.lock_waiting", path))
	}
	interrupted, err := waitLogRunLock(run, wait, signals)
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

// waitLogRunLock does not need the wait lock to go on: a stopped run can share that lock for any length of time.
func waitLogRunLock(run, wait *os.File, signals <-chan os.Signal) (os.Signal, error) {
	announced := false
	for {
		if !announced {
			var err error
			if announced, err = tryLockLogFile(wait); err != nil {
				return nil, err
			}
		}
		if held, err := tryLockLogFile(run); err != nil || held {
			return nil, err
		}
		select {
		case received := <-signals:
			return received, nil
		case <-time.After(logLockRetry):
		}
	}
}
