//go:build unix

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// The tests don't ask the machine's zsh where .zshrc is: /etc/zshenv could move it.
func init() { zshDotDir = func() string { return "" } }

// `flk` runs the same binary as `flock`, and a second install replaces the link.
func TestWriteShimsLinksAliases(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin", "flock")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := writeShims(root, bin); err != nil {
			t.Fatal(err)
		}
	}
	got, err := filepath.EvalSymlinks(filepath.Join(root, "bin", "flk"))
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.EvalSymlinks(bin); got != want {
		t.Fatalf("flk → %s, want %s", got, want)
	}
}

// Every tool, the database clients included, gets a shim that runs `flock exec` under its name.
func TestWriteShimsCreatesEveryTool(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin", "flock")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeShims(root, bin); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		script, err := os.ReadFile(filepath.Join(root, "bin", tool))
		if err != nil {
			t.Errorf("%s has no shim: %v", tool, err)
			continue
		}
		if want := "#!/bin/sh\nexec \"" + bin + "\" exec " + tool + " \"$@\"\n"; string(script) != want {
			t.Errorf("%s's shim is %q, want %q", tool, script, want)
		}
	}

	// The loop follows the list, so it wouldn't notice a name dropped from it: name what people
	// type to reach their MySQL or MariaDB.
	for _, tool := range []string{"mysql", "mysqldump"} {
		if !slices.Contains(tools, tool) {
			t.Errorf("%s is not put on PATH", tool)
		}
	}
}

// A ZDOTDIR that does not exist is ignored, so .zshrc stays in home instead of failing the install.
func TestProfilePathIgnoresMissingZDOTDIR(t *testing.T) {
	home := t.TempDir()
	zdotdir := filepath.Join(home, "zsh")
	t.Setenv("ZDOTDIR", zdotdir)
	if got, want := profilePath(home, ".zshrc"), filepath.Join(home, ".zshrc"); got != want {
		t.Fatalf("missing ZDOTDIR: got %s, want %s", got, want)
	}
	if err := os.Mkdir(zdotdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, want := profilePath(home, ".zshrc"), filepath.Join(zdotdir, ".zshrc"); got != want {
		t.Fatalf("existing ZDOTDIR: got %s, want %s", got, want)
	}
}

// Without ZDOTDIR in the environment, as in an install started by the app, zsh's own answer is
// used, and a wrong one is ignored like a wrong variable.
func TestProfilePathAsksZsh(t *testing.T) {
	home := t.TempDir()
	zdotdir := filepath.Join(home, "zsh")
	if err := os.Mkdir(zdotdir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZDOTDIR", "")
	answer := zdotdir
	old := zshDotDir
	t.Cleanup(func() { zshDotDir = old })
	zshDotDir = func() string { return answer }

	if got, want := profilePath(home, ".zshrc"), filepath.Join(zdotdir, ".zshrc"); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got, want := profilePath(home, ".bashrc"), filepath.Join(home, ".bashrc"); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	answer = filepath.Join(home, "missing")
	if got, want := profilePath(home, ".zshrc"), filepath.Join(home, ".zshrc"); got != want {
		t.Fatalf("missing directory: got %s, want %s", got, want)
	}
	// The variable wins when it is set.
	other := filepath.Join(home, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZDOTDIR", other)
	answer = zdotdir
	if got, want := profilePath(home, ".zshrc"), filepath.Join(other, ".zshrc"); got != want {
		t.Fatalf("with ZDOTDIR: got %s, want %s", got, want)
	}
}

// zsh reports a ZDOTDIR that .zshenv sets without exporting it, whatever else .zshenv prints.
func TestAskZsh(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")
	os.Unsetenv("ZDOTDIR") // zsh takes an empty one as the root directory
	if err := os.WriteFile(filepath.Join(home, ".zshenv"), []byte("echo hello\nZDOTDIR=$HOME/zsh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := askZsh(), filepath.Join(home, "zsh"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// What .zshenv prints itself is never taken for the answer, also when ZDOTDIR is not set.
func TestAskZshIgnoresOtherOutput(t *testing.T) {
	for out, want := range map[string]string{
		"flock-zdotdir=/z\n":            "/z",
		"hello\nflock-zdotdir=/z\n":     "/z",
		"/tmp\nflock-zdotdir=\n":        "",
		"/tmp flock-zdotdir=/z\n":       "/z",
		"/tmp\n":                        "",
		"":                              "",
		"flock-zdotdir=/z with space\n": "/z with space",
	} {
		if got := zshAnswered(out); got != want {
			t.Errorf("%q: got %q, want %q", out, got, want)
		}
	}

	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")
	os.Unsetenv("ZDOTDIR")
	if err := os.WriteFile(filepath.Join(home, ".zshenv"), []byte("echo /tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := askZsh(); got != "" {
		t.Fatalf("got %q, want none", got)
	}
}
