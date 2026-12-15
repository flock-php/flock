// Package jsproject picks the JavaScript package manager recorded by a project's lockfile.
package jsproject

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	NPM  = "npm"
	PNPM = "pnpm"
	Yarn = "yarn"
	Bun  = "bun"
)

var lockfiles = []struct{ name, manager string }{
	{"package-lock.json", NPM}, {"pnpm-lock.yaml", PNPM}, {"yarn.lock", Yarn}, {"bun.lock", Bun}, {"bun.lockb", Bun},
}

// Lockfile returns the name and package manager indicated by dir's lockfile. When a project has
// conflicting lockfiles, the first in lockfiles wins, matching worktree setup. Without a lockfile,
// it returns an empty name and npm.
func Lockfile(dir string) (name, manager string) {
	for _, lock := range lockfiles {
		if _, err := os.Stat(filepath.Join(dir, lock.name)); err == nil {
			return lock.name, lock.manager
		}
	}
	return "", NPM
}

// Manager returns the package manager indicated by dir's lockfile, or npm when it has none.
func Manager(dir string) string {
	_, manager := Lockfile(dir)
	return manager
}

// HasExecutable reports whether tool can be found on path, the PATH value given to a project.
func HasExecutable(tool, path string) bool {
	names := []string{tool}
	if runtime.GOOS == "windows" {
		names = append(names, tool+".com", tool+".exe", tool+".bat", tool+".cmd")
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		for _, name := range names {
			info, err := os.Stat(filepath.Join(dir, name))
			if err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0) {
				return true
			}
		}
	}
	return false
}

// RunScript returns the shell command that runs a project's package.json script with its selected
// runtime. Bun projects use Bun for the script and for tools whose shebang names Node.
func RunScript(dir, script string, args ...string) string {
	if Manager(dir) == Bun {
		return strings.Join(append([]string{"bun", "run", "--bun", script}, args...), " ")
	}
	command := "npm run " + script
	if len(args) > 0 {
		command += " -- " + strings.Join(args, " ")
	}
	return command
}
