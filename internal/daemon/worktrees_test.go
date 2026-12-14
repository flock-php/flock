package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"flock/internal/api"
	"flock/internal/config"
	"flock/internal/worktree"
)

func TestCreateWorktreeRefusesNoWorktreesSite(t *testing.T) {
	cfg := config.Default()
	siteDir := t.TempDir()
	if err := cfg.Upsert(config.Site{Name: "app", Path: siteDir, NoWorktrees: true}); err != nil {
		t.Fatal(err)
	}
	d := &daemon{cfg: cfg}

	_, err := d.CreateWorktree(context.Background(), api.WorktreeCreate{Site: "app", Branch: "feat"})
	if !errors.Is(err, api.ErrConflict) {
		t.Fatalf("err = %v, want api.ErrConflict", err)
	}
}

func TestSyncWorktreesPreservesExistingOptedOutWorktreeEntry(t *testing.T) {
	cfg := config.Default()
	siteDir := t.TempDir()
	existingWT := filepath.Join(t.TempDir(), "wt-existing")
	if err := os.MkdirAll(existingWT, 0o755); err != nil {
		t.Fatal(err)
	}
	goneWT := filepath.Join(t.TempDir(), "wt-gone")

	if err := cfg.Upsert(config.Site{Name: "app", Path: siteDir, NoWorktrees: true}); err != nil {
		t.Fatal(err)
	}
	cfg.Worktrees = []config.WorktreeEntry{
		{Path: existingWT, Site: "app", Slug: "existing", SetUp: true, Database: "app_existing"},
		{Path: goneWT, Site: "app", Slug: "gone", SetUp: true},
	}

	root := t.TempDir()
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}
	d := &daemon{
		root:      root,
		cfg:       cfg,
		worktrees: worktree.NewManager(root),
		gone:      map[string]bool{filepath.Clean(goneWT): true},
	}
	// Keep the missing worktree from starting a cleanup goroutine during this test.
	d.syncWorktrees(cfg)

	d.pendingMu.Lock()
	forgettingExisting := d.gone[filepath.Clean(existingWT)]
	d.pendingMu.Unlock()
	if forgettingExisting {
		t.Fatalf("syncWorktrees tried to forget existing opted-out worktree %s", existingWT)
	}
}

func TestProjectFilesNoticeAKeptWorktreeBeingDeleted(t *testing.T) {
	kept := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	d := daemon{cfg: &config.Config{
		Sites:     []config.Site{{Name: "app", Path: t.TempDir(), NoWorktrees: true}},
		Worktrees: []config.WorktreeEntry{{Path: kept, Site: "app", Slug: "wt", SetUp: true, Database: "app_wt"}},
	}}
	before := d.projectFiles()

	// The worktree isn't served, so nothing else in the fingerprint follows its folder.
	if err := os.RemoveAll(kept); err != nil {
		t.Fatal(err)
	}
	if d.projectFiles() == before {
		t.Fatal("deleting a kept worktree did not change the project fingerprint")
	}
}
