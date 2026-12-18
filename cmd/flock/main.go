package main

import (
	"os"
	"syscall"

	"flock/internal/cli"
)

func main() {
	// On Linux, util-linux has a flock too: calls meant for it go to it unchanged.
	if path, ok := cli.PassThrough(os.Args); ok {
		err := syscall.Exec(path, os.Args, os.Environ())
		os.Stderr.WriteString("flock: " + err.Error() + "\n")
		os.Exit(1)
	}

	// Where the system has no flock of its own (macOS), Flock's does its work for the scripts that
	// find it in place of it.
	if status, ok := cli.FileLock(os.Args, os.Stdout, os.Stderr); ok {
		os.Exit(status)
	}

	// On Windows the shims (php.exe, composer.exe, ...) are links to this binary: called by one
	// of those names, it behaves like `flock exec <tool>`.
	if tool := cli.ShimTool(os.Args[0]); tool != "" {
		os.Args = append([]string{os.Args[0], "exec", tool}, os.Args[1:]...)
	}

	if err := cli.NewRootCommand().Execute(); err != nil {
		os.Exit(cli.ExitCode(err))
	}
}
