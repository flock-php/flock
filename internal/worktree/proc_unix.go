//go:build !windows

package worktree

import (
	"os/exec"
	"syscall"
)

// stopsTree puts cmd in a process group of its own and makes cancelling it kill the whole group,
// so what it started (npm runs Vite, which runs its plugins' commands) stops with it.
func stopsTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
