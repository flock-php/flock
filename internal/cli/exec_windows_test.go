//go:build windows

package cli

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestBlockedError(t *testing.T) {
	// What exec returns for a program Smart App Control refuses to run.
	blocked := &os.PathError{Op: "fork/exec", Path: `C:\flock\laravel-cli\0.3.0\laravel.exe`, Err: windows.ERROR_SYSTEM_INTEGRITY_POLICY_VIOLATION}
	err := blockedError(blocked.Path, blocked)
	if !strings.HasPrefix(err.Error(), "Windows blocked laravel.exe: Smart App Control") || !strings.Contains(err.Error(), blocked.Path) {
		t.Fatalf("blocked: %v", err)
	}

	other := errors.New("file not found")
	if got := blockedError(`C:\flock\php.exe`, other); got != other {
		t.Fatalf("another error: %v", got)
	}
}
