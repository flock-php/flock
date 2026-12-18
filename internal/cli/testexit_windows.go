//go:build windows

package cli

import (
	"errors"
	"os/exec"
)

// exitCode is the tests' exit code.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}
