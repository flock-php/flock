//go:build unix

package testdb

import (
	"errors"
	"syscall"
)

// ProcessAlive reports whether a process with that ID runs. One of another user's runs too: it
// can be seen, only not signalled.
func ProcessAlive(pid int) bool {
	if pid <= 0 || pid > maxPID {
		return false // no process is numbered so, and a wider ID would be another's to the call
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
