//go:build unix

package testdb

import (
	"errors"
	"syscall"
)

// ProcessAlive reports whether a process with that ID runs. One of another user's runs too: it
// can be seen, only not signalled.
func ProcessAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
