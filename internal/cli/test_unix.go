//go:build !windows

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

// stopSignals are the signals that would stop flock test while the tests run.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// forwardSignal passes sig on to the tests. Ctrl+C in a terminal may have reached them already
// (they are in its foreground process group), but flock can't tell: it may have come from kill,
// or before the tests were forked. A second interrupt to tests that are stopping is harmless; a
// lost one would leave them running.
func forwardSignal(p *os.Process, sig os.Signal) {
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
