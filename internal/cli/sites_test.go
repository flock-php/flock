package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"flock/internal/config"
)

// link runs `flock link` in dir, as a terminal would, and returns its output.
func link(t *testing.T, root, dir string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("FLOCK_HOME", root)
	t.Chdir(dir)

	if args == nil {
		args = []string{}
	}
	cmd := newLinkCommand()
	cmd.SetArgs(args)
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetErr(io.Discard)
	err := cmd.Execute()
	return out.String(), err
}

func TestLinkNeedsANameWhenTheFolderMakesNoSiteName(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(t.TempDir(), "我们的项目")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := link(t, root, dir)
	if err == nil || !strings.Contains(err.Error(), "flock link <name>") {
		t.Fatalf("err = %v; want an error that names the fix", err)
	}

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Sites) != 0 {
		t.Fatalf("a site was stored: %+v", cfg.Sites)
	}
}

func TestLinkRejectsNamesThatAreNotHostnames(t *testing.T) {
	root := t.TempDir()
	dir := t.TempDir()

	for _, name := range []string{"", "我们的项目", "!!!"} {
		if _, err := link(t, root, dir, name); err == nil || !strings.Contains(err.Error(), "can't be a site name") {
			t.Errorf("flock link %q: err = %v", name, err)
		}
	}
	if _, err := link(t, root, dir, strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "1-63") {
		t.Errorf("flock link <64 characters>: err = %v; want an error that states the length limit", err)
	}

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Sites) != 0 {
		t.Fatalf("a site was stored: %+v", cfg.Sites)
	}
}

func TestLinkStoresValidSiteNames(t *testing.T) {
	t.Run("from the folder name", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(t.TempDir(), "My_App")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}

		out, err := link(t, root, dir)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "http://my-app.test") {
			t.Errorf("output = %q; want the site's URL", out)
		}

		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Sites) != 1 || cfg.Sites[0].Name != "my-app" || cfg.Sites[0].Path != dir {
			t.Fatalf("sites = %+v", cfg.Sites)
		}
	})

	t.Run("passed name", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(t.TempDir(), "我们的项目")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}

		if _, err := link(t, root, dir, "my-project"); err != nil {
			t.Fatal(err)
		}

		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Sites) != 1 || cfg.Sites[0].Name != "my-project" || cfg.Sites[0].Path != dir {
			t.Fatalf("sites = %+v", cfg.Sites)
		}
	})
}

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
