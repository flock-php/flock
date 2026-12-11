//go:build windows

package worktree

import (
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// stopsTree makes cancelling cmd kill the processes it started too (npm runs Vite, which runs its
// plugins' commands), with taskkill.
func stopsTree(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		kill.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		_ = kill.Run()
		return cmd.Process.Kill()
	}
}
