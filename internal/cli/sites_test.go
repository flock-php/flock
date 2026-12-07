package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"flock/internal/config"
)

func TestLinkNoWorktreesPersistsAndCanBeReenabled(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLOCK_HOME", root)

	siteDir := filepath.Join(t.TempDir(), "myapp")
	if err := os.MkdirAll(siteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(siteDir)

	runLink := func(args ...string) {
		t.Helper()
		cmd := newLinkCommand()
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("flock link %v: %v", args, err)
		}
	}

	runLink("--worktrees=false")
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	site, ok := cfg.FindSite("myapp")
	if !ok || !site.NoWorktrees {
		t.Fatalf("after --worktrees=false: ok=%v site=%+v", ok, site)
	}

	// Re-linking without the flag keeps NoWorktrees.
	runLink("--secure")
	cfg, err = config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	site, _ = cfg.FindSite("myapp")
	if !site.NoWorktrees || !site.Secured {
		t.Fatalf("re-linking without --worktrees: %+v", site)
	}

	// Explicitly passing --worktrees=true turns it back on.
	runLink("--worktrees=true")
	cfg, err = config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	site, _ = cfg.FindSite("myapp")
	if site.NoWorktrees {
		t.Fatalf("after --worktrees=true: %+v", site)
	}
}

func TestWorktreeAddRefusesWhenNoWorktreesIsSet(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLOCK_HOME", root)

	siteDir := filepath.Join(t.TempDir(), "myapp")
	if err := os.MkdirAll(siteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if err := cfg.Upsert(config.Site{Name: "myapp", Path: siteDir, NoWorktrees: true}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}
	t.Chdir(siteDir)

	cmd := newWorktreeAddCommand()
	cmd.SetArgs([]string{"feat"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "worktree serving is off") || !strings.Contains(err.Error(), "flock link myapp --worktrees=true") {
		t.Fatalf("err = %v, want 'worktree serving is off' with recovery command", err)
	}
}
