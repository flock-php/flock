//go:build windows

package testdb

import (
	"errors"

	"golang.org/x/sys/windows"
)

// stillActive is the exit code a process has while it runs (STILL_ACTIVE).
const stillActive = 259

// ProcessAlive reports whether a process with that ID runs. One of another user's, which can't
// be opened, runs too; a handle to a process that ended says so with its exit code.
func ProcessAlive(pid int) bool {
	if pid <= 0 || pid > maxPID {
		return false // no process is numbered so, and a wider ID would be another's to the call
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
