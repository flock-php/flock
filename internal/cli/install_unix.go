//go:build unix

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func exeName(name string) string { return name }

func writeShims(root, bin string) error {
	dir := filepath.Join(root, "bin")
	for _, tool := range tools {
		script := fmt.Sprintf("#!/bin/sh\nexec %q exec %s \"$@\"\n", bin, tool)
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(script), 0o755); err != nil {
			return err
		}
	}
	for _, alias := range cliAliases {
		link := filepath.Join(dir, alias)
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Symlink(filepath.Base(bin), link); err != nil {
			return err
		}
	}
	return nil
}

// installHelperBinary: only Windows has a hosts helper.
func installHelperBinary(string) error { return nil }

// shellQuote quotes s for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// removeAfterExit is never needed: unix deletes running programs.
func removeAfterExit(string) bool { return false }

// profilePath is where the shell profile name lives: zsh reads .zshrc from $ZDOTDIR when that is
// set, and every other profile is in home. A relative ZDOTDIR is ignored, as appDirs ignores a
// relative XDG_* dir, and so is one that is not an existing directory, so that install does not
// fail where it used to write ~/.zshrc.
func profilePath(home, name string) string {
	if name != ".zshrc" {
		return filepath.Join(home, name)
	}
	dir := os.Getenv("ZDOTDIR")
	if dir == "" {
		dir = zshDotDir()
	}
	if filepath.IsAbs(dir) {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return filepath.Join(dir, name)
		}
	}
	return filepath.Join(home, name)
}

// zshDotDir is askZsh, replaced in tests.
var zshDotDir = askZsh

// askZsh asks zsh for the ZDOTDIR it reads .zshrc from, for when the variable is not in the
// environment: the apps are not started from a shell, and .zshenv can set it without exporting
// it. A zsh running a command reads only .zshenv, which is where ZDOTDIR has to be set to move
// .zshrc. Empty when there is no zsh or it does not answer in time.
func askZsh() string {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, zsh, "-c", `print -r -- "`+zshAnswer+`$ZDOTDIR"`)
	// Something .zshenv started can outlive the killed zsh and keep the output open.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return zshAnswered(string(out))
}

// zshAnswer marks askZsh's answer in zsh's output, as .zshenv may print something itself.
const zshAnswer = "flock-zdotdir="

// zshAnswered is the ZDOTDIR in what askZsh's zsh printed, empty when it printed none.
func zshAnswered(out string) string {
	i := strings.LastIndex(out, zshAnswer)
	if i < 0 {
		return ""
	}
	return strings.TrimSuffix(out[i+len(zshAnswer):], "\n")
}

// profileFiles is every file removeFromShellProfiles cleans for the profiles names: each one's
// profilePath, and ~/.zshrc too when $ZDOTDIR moves .zshrc, where Flock wrote before it followed
// ZDOTDIR.
func profileFiles(home string, names []string) []string {
	var paths []string
	for _, name := range names {
		path := profilePath(home, name)
		paths = append(paths, path)
		if legacy := filepath.Join(home, name); legacy != path {
			paths = append(paths, legacy)
		}
	}
	return paths
}
