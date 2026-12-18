//go:build !windows

package testdb

import (
	"os"

	"golang.org/x/sys/unix"
)

// lock takes f's exclusive lock, waiting for it when wait is set; the system releases it when
// the process ends, however it ends.
func lock(f *os.File, wait bool) error {
	how := unix.LOCK_EX
	if !wait {
		how |= unix.LOCK_NB
	}
	for {
		err := unix.Flock(int(f.Fd()), how)
		if err != unix.EINTR {
			return err
		}
	}
}

func unlock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_UN)
}
