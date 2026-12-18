//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

// stopSignals are the signals that would stop flock test while the tests run.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// forwardSignal passes sig on to the tests. Ctrl+C in a terminal reaches them already (they are
// in its foreground process group), so then it isn't sent twice.
func forwardSignal(p *os.Process, sig os.Signal, fromTerminal bool) {
	if sig == os.Interrupt && fromTerminal {
		return
	}
	_ = p.Signal(sig)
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
