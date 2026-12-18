//go:build windows

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

// stopSignals are the signals that would stop flock test while the tests run: Ctrl+C and
// Ctrl+Break, which Go reports as os.Interrupt, and closing the console, as SIGTERM (Windows then
// gives the process a few seconds, enough to drop the databases).
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// forwardSignal does nothing: the tests share flock's console, so Ctrl+C and closing it reach
// them already, and Windows can't send them a signal.
func forwardSignal(*os.Process, os.Signal) {}

// foregroundTests does nothing: Windows has no terminal process groups to hand over.
func foregroundTests(*exec.Cmd) (restore func()) { return func() {} }

// exitCode is the tests' exit code.
func exitCode(err *exec.ExitError) int { return err.ExitCode() }

// inheritLock does nothing: Go can't hand a child other files on Windows. When flock is killed
// while the tests run, the next run may drop their databases before they end.
func inheritLock(*exec.Cmd, *os.File) {}
