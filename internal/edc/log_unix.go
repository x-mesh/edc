//go:build darwin || linux

package edc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func lockLogFile(file *os.File, signals <-chan os.Signal) (os.Signal, error) {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return nil, err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case received := <-signals:
			if !timer.Stop() {
				<-timer.C
			}
			return received, nil
		case <-timer.C:
		}
	}
}

func tryLockLogFile(file *os.File) (bool, error) {
	return tryFlockLogFile(file, syscall.LOCK_EX)
}

func tryShareLogFile(file *os.File) (bool, error) {
	return tryFlockLogFile(file, syscall.LOCK_SH)
}

func tryFlockLogFile(file *os.File, mode int) (bool, error) {
	err := syscall.Flock(int(file.Fd()), mode|syscall.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return false, err
}

func unlockLogFile(file *os.File) {
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}

func configureLogProcess(process *exec.Cmd) {
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func signalLogProcess(process *exec.Cmd, received os.Signal) error {
	unixSignal, ok := received.(syscall.Signal)
	if !ok {
		return fmt.Errorf("unsupported signal %v", received)
	}
	err := syscall.Kill(-process.Process.Pid, unixSignal)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func unixSignalName(received syscall.Signal) string {
	switch received {
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGQUIT:
		return "SIGQUIT"
	case syscall.SIGILL:
		return "SIGILL"
	case syscall.SIGABRT:
		return "SIGABRT"
	case syscall.SIGFPE:
		return "SIGFPE"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGSEGV:
		return "SIGSEGV"
	case syscall.SIGPIPE:
		return "SIGPIPE"
	case syscall.SIGALRM:
		return "SIGALRM"
	case syscall.SIGTERM:
		return "SIGTERM"
	default:
		return fmt.Sprintf("SIG%d", received)
	}
}

// logFileLocked reports whether an edc log process holds the lock beside a log.
// The writer keeps an exclusive flock for the whole run, so a shared request
// fails only while that run is alive; a stale lock file left by a crash does not.
func logFileLocked(path string) bool {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		return false
	}
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
