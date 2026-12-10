//go:build windows

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// execReplace runs the tool as a child and exits with its code; Windows has no exec(2).
// Ctrl+C reaches both processes (they share the console): the tool decides what to do with it,
// and flock keeps waiting so the shell doesn't get its prompt back while the tool still runs.
func execReplace(path string, argv, env []string) error {
	signal.Ignore(os.Interrupt)

	cmd := exec.Command(path, argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr

	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		os.Exit(exitErr.ExitCode())
	}
	if err != nil {
		return blockedError(path, err)
	}
	os.Exit(0)
	return nil
}

// blockedError says what happened when Windows refused to run a tool: Smart App Control (or an App
// Control policy) only runs programs that are signed or that Microsoft's reputation service knows,
// and much of what Flock installs is published unsigned. Any other err is returned as it is.
func blockedError(path string, err error) error {
	if !errors.Is(err, windows.ERROR_SYSTEM_INTEGRITY_POLICY_VIOLATION) {
		return err
	}
	return fmt.Errorf("Windows blocked %s: Smart App Control (or an App Control policy) only runs programs that are signed or that it knows, and this one is neither (%s)",
		filepath.Base(path), path)
}
