//go:build !windows

package cli

import (
	"errors"
	"os/exec"
	"syscall"
)

// exitCode is how the tests ended: their exit code, or 128 and the signal that killed them, as a
// shell reports it.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 1
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exitErr.ExitCode()
}
