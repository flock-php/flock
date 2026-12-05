// Package golang is the Go toolchain (go, gofmt) a Laravel for Go app is built and run with,
// installed from the binaries manifest into <root>/go/<version>/ by rust.Installer, which installs
// the Laravel CLI too (see package rust). Flock has one version of it: the newest the channel
// publishes. An app that asks for a newer Go gets it from Go itself (its toolchain switching).
//
// Someone who has Go already keeps it: Flock's shims run theirs, and Flock installs its own only
// when there is none (see UserTool).
package golang

import (
	"os"
	"path/filepath"
	"runtime"

	"flock/internal/rust"
)

// Toolchain is the package's name in the binaries manifest.
const Toolchain = "go"

// Tools are the toolchain's commands Flock puts on PATH.
var Tools = []string{"go", "gofmt"}

// BinDir is where the installed toolchain's commands are, "" when it isn't installed.
func BinDir(root string) string {
	version := rust.Installed(root, Toolchain)
	if version == "" {
		return ""
	}
	return filepath.Join(rust.Dir(root, Toolchain), version, "bin")
}

// Binary is a command of the installed toolchain (see Tools), "" when it isn't installed.
func Binary(root, tool string) string {
	bin := BinDir(root)
	if bin == "" {
		return ""
	}
	if runtime.GOOS == "windows" {
		tool += ".exe"
	}
	return filepath.Join(bin, tool)
}

// UserTool finds the user's own copy of a toolchain command (see Tools): on path past Flock's
// shims, in GOROOT, or where Go is usually installed (UsualDirs), which a background process's
// PATH often lacks.
func UserTool(path, shimDir, tool string) string {
	if goroot := os.Getenv("GOROOT"); goroot != "" {
		path += string(os.PathListSeparator) + filepath.Join(goroot, "bin")
	}
	for _, dir := range UsualDirs {
		path += string(os.PathListSeparator) + dir
	}
	return rust.Other(path, shimDir, tool)
}

// UsualDirs are the folders Go's own installers and the package managers put its commands in.
// Tests empty it, to be without the Go they are run with.
var UsualDirs = usualDirs()

func usualDirs() []string {
	switch runtime.GOOS {
	case "windows":
		if programs := os.Getenv("ProgramFiles"); programs != "" {
			return []string{filepath.Join(programs, "Go", "bin")}
		}
		return nil
	case "darwin":
		return []string{"/usr/local/go/bin", "/opt/homebrew/bin", "/usr/local/bin"}
	}
	return []string{"/usr/local/go/bin", "/usr/local/bin", "/snap/bin", "/home/linuxbrew/.linuxbrew/bin"}
}
