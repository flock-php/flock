//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// stopSignals are the signals that would stop flock test while the tests run.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// forwardSignal passes sig on to the tests. The signals flock gets are its own: a Ctrl+C in the
// terminal goes to the tests alone, since they are its foreground process group (see
// foregroundTests), or to flock alone, before they are.
func forwardSignal(p *os.Process, sig os.Signal) {
	_ = p.Signal(sig)
}

// foregroundTests makes the tests the terminal's foreground process group, when flock's is: a
// Ctrl+C there then reaches them once, and not flock too (PHPUnit stops gracefully on the first
// interrupt and at once on the second). The tests' own processes (ParaTest's) join their group.
// restore gives the terminal back to flock's group, once the tests are over; calling it again
// does nothing.
func foregroundTests(cmd *exec.Cmd) (restore func()) {
	fd := int(os.Stdin.Fd())
	pgrp, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil || pgrp != unix.Getpgrp() {
		return func() {} // no terminal, or flock runs in the background
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Foreground: true, Ctty: fd}
	var once sync.Once
	return func() {
		once.Do(func() {
			// From the background, taking the terminal back would stop flock with SIGTTOU.
			signal.Ignore(syscall.SIGTTOU)
			defer signal.Reset(syscall.SIGTTOU)
			_ = unix.IoctlSetPointerInt(fd, unix.TIOCSPGRP, pgrp)
		})
	}
}

// exitCode is the tests' exit code, 128 + the signal's number when a signal ended them, as in a
// shell.
func exitCode(err *exec.ExitError) int {
	if status, ok := err.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return err.ExitCode()
}

// inheritLock hands the tests the run's locked registration: the lock is the open file's, so it
// lasts while any process has it open.
func inheritLock(cmd *exec.Cmd, lock *os.File) {
	cmd.ExtraFiles = append(cmd.ExtraFiles, lock)
}
