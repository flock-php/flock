package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// addWorktree records a worktree of repo at path the way `git worktree add` does, with HEAD as given.
func addWorktree(t *testing.T, repo, path, id, head string) {
	t.Helper()
	admin := filepath.Join(repo, ".git", "worktrees", id)
	for _, dir := range []string{admin, path} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(admin, "gitdir"): filepath.Join(path, ".git") + "\n",
		filepath.Join(admin, "HEAD"):   head + "\n",
		filepath.Join(path, ".git"):    "gitdir: " + admin + "\n",
	}
	for file, content := range files {
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorktreesReadsWhatGitRecorded(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "acme")
	addWorktree(t, repo, filepath.Join(dir, "acme-auth"), "acme-auth", "ref: refs/heads/feature/auth")
	addWorktree(t, repo, filepath.Join(dir, "acme-bisect"), "acme-bisect", "4b825dc642cb6eb9a060e54bf8d69288fbee4904")
	// Still being created: git starts HEAD as the null id.
	addWorktree(t, repo, filepath.Join(dir, "acme-new"), "acme-new", strings.Repeat("0", 40))
	// Deleted without git: the folder is gone, git's record stays until `git worktree prune`.
	addWorktree(t, repo, filepath.Join(dir, "acme-gone"), "acme-gone", "ref: refs/heads/gone")
	if err := os.RemoveAll(filepath.Join(dir, "acme-gone")); err != nil {
		t.Fatal(err)
	}

	got := Worktrees(repo)
	if len(got) != 2 {
		t.Fatalf("want 2 worktrees, got %+v", got)
	}
	if got[0].Path != filepath.Join(dir, "acme-auth") || got[0].Branch != "feature/auth" {
		t.Errorf("unexpected first worktree: %+v", got[0])
	}
	if got[1].Branch != "" || got[1].ID != "acme-bisect" {
		t.Errorf("a detached worktree has no branch: %+v", got[1])
	}

	// A worktree has no worktrees of its own: its .git is a file.
	if wts := Worktrees(filepath.Join(dir, "acme-auth")); wts != nil {
		t.Errorf("a worktree listed worktrees: %+v", wts)
	}
}

func TestWorktreeSlug(t *testing.T) {
	for branch, want := range map[string]string{
		"feature/auth":          "feature-auth",
		"Fix_Invoices.v2":       "fix-invoices-v2",
		"user/üml@ut--x":        "user-mlut-x",
		"-/release/":            "release",
		strings.Repeat("a", 70): strings.Repeat("a", 63),
	} {
		if got := WorktreeSlug(branch); got != want {
			t.Errorf("WorktreeSlug(%q) = %q, want %q", branch, got, want)
		}
	}
}

func TestAllSitesServesWorktreesUnderTheirSite(t *testing.T) {
	parked := t.TempDir()
	repo := filepath.Join(parked, "acme")
	// Next to the site in the parked folder: served as the worktree, not as acme-auth.test too.
	addWorktree(t, repo, filepath.Join(parked, "acme-auth"), "acme-auth", "ref: refs/heads/feature/auth")
	// Another branch with the same slug gets a number.
	addWorktree(t, repo, filepath.Join(t.TempDir(), "acme-auth-2"), "acme-auth-2", "ref: refs/heads/feature_auth")
	addWorktree(t, repo, filepath.Join(t.TempDir(), "bisect"), "bisect", "4b825dc642cb6eb9a060e54bf8d69288fbee4904")
	// Linked as a site of its own: stays that site.
	linked := filepath.Join(t.TempDir(), "spike")
	addWorktree(t, repo, linked, "spike", "ref: refs/heads/spike")

	cfg := Default()
	cfg.Parked = []string{parked}
	if err := cfg.Upsert(Site{Name: "spike", Path: linked}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(Site{Name: "acme", Path: repo, Type: TypeNode, PHP: "8.4", Secured: true, Domains: []string{"tenant1"}}); err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, s := range cfg.AllSites() {
		names = append(names, s.Name)
	}
	if got, want := strings.Join(names, " "), "acme bisect.acme feature-auth-2.acme feature-auth.acme spike"; got != want {
		t.Fatalf("sites = %s, want %s", got, want)
	}

	wt, ok := cfg.FindSite("feature-auth.acme")
	if !ok || wt.Parent != "acme" || wt.Branch != "feature/auth" || wt.Path != filepath.Join(parked, "acme-auth") {
		t.Fatalf("unexpected worktree: %+v", wt)
	}
	if cfg.Domain(wt) != "feature-auth.acme.test" || wt.Type != TypeNode || wt.PHP != "8.4" || !wt.Secured || len(wt.Domains) != 0 {
		t.Errorf("a worktree is served under its site with the site's settings, not its domains: %+v", wt)
	}
	if s, ok := cfg.SiteForDir(filepath.Join(parked, "acme-auth", "app")); !ok || s.Name != "feature-auth.acme" {
		t.Errorf("SiteForDir in a worktree = %+v", s)
	}

	wt.PHP = "8.5"
	if err := cfg.Upsert(wt); err == nil || !strings.Contains(err.Error(), "worktree of acme") {
		t.Errorf("storing a worktree's settings must be refused, got %v", err)
	}
}

func TestAWorktreeIsServedUnderItsSitesOwnDomain(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "filament")
	addWorktree(t, repo, filepath.Join(t.TempDir(), "filament-auth"), "filament-auth", "ref: refs/heads/feature/auth")
	addWorktree(t, repo, filepath.Join(t.TempDir(), "filament-auth-2"), "filament-auth-2", "ref: refs/heads/feature_auth")

	cfg := Default()
	site := Site{Path: repo}
	if err := cfg.SetDomain(&site, "filament.ui-playground"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(site); err != nil {
		t.Fatal(err)
	}

	for name, domain := range map[string]string{
		"feature-auth.filament-ui-playground":   "feature-auth.filament.ui-playground.test",
		"feature-auth-2.filament-ui-playground": "feature-auth-2.filament.ui-playground.test",
	} {
		wt, ok := cfg.FindSite(name)
		if !ok || cfg.Domain(wt) != domain {
			t.Errorf("%s is served at %s, want %s (found: %v)", name, cfg.Domain(wt), domain, ok)
		}
	}
}

func TestAWorktreeLeavesAnotherSitesDomainAlone(t *testing.T) {
	for parent, want := range map[string]string{
		"app":      "feature-2.app.test",
		"app.team": "feature-2.app.team.test",
	} {
		repo := filepath.Join(t.TempDir(), "app")
		cfg := Default()
		// The other site is linked first: once the worktree is there, SetDomain refuses its domain.
		for path, domain := range map[string]string{repo: parent, filepath.Join(t.TempDir(), "other"): "feature." + parent} {
			site := Site{Path: path}
			if err := cfg.SetDomain(&site, domain); err != nil {
				t.Fatal(err)
			}
			if err := cfg.Upsert(site); err != nil {
				t.Fatal(err)
			}
		}
		addWorktree(t, repo, filepath.Join(t.TempDir(), "app-feature"), "app-feature", "ref: refs/heads/feature")

		served := map[string]string{} // domain → site
		for _, s := range cfg.AllSites() {
			if other, ok := served[cfg.Domain(s)]; ok {
				t.Errorf("%s: %s and %s are both served at %s", parent, other, s.Name, cfg.Domain(s))
			}
			served[cfg.Domain(s)] = s.Name
		}
		if len(served) != 3 || served[want] == "" {
			t.Errorf("%s: the worktree should be served at %s: %v", parent, want, served)
		}
	}
}

func TestAWorktreeWinsOverTheSameSubdomainOfItsSite(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "acme")
	addWorktree(t, repo, filepath.Join(dir, "acme-api"), "acme-api", "ref: refs/heads/api")

	cfg := Default()
	if err := cfg.Upsert(Site{Name: "acme", Path: repo, Domains: []string{"api", "tenant1"}}); err != nil {
		t.Fatal(err)
	}
	sites := cfg.AllSites()
	extras := cfg.DomainsBySite(sites)
	if e := extras["acme"]; len(e) != 2 || !strings.Contains(e[0].Problem, "api.acme") || e[1].Problem != "" {
		t.Errorf("api.acme.test belongs to the worktree: %+v", e)
	}

	acme, _ := cfg.FindSite("acme")
	if _, err := cfg.NormalizeDomain(acme, "api"); err == nil {
		t.Error("adding a worktree's domain as a subdomain must be refused")
	}
}

func TestAStoredWorktreeEntryMatchesThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "acme")
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links can't be made here: %v", err)
	}
	// git records the real path (macOS: /private/tmp/...), the entry the path it was given (/tmp/...).
	addWorktree(t, repo, filepath.Join(target, "auth"), "auth", "ref: refs/heads/feature/auth")
	addWorktree(t, repo, filepath.Join(link, "bisect"), "bisect", "4b825dc642cb6eb9a060e54bf8d69288fbee4904")

	cfg := Default()
	if err := cfg.Upsert(Site{Name: "acme", Path: repo}); err != nil {
		t.Fatal(err)
	}
	cfg.SetWorktreeEntry(WorktreeEntry{Path: filepath.Join(link, "auth"), Site: "acme", Slug: "login"})
	cfg.SetWorktreeEntry(WorktreeEntry{Path: filepath.Join(target, "bisect"), Site: "acme", Slug: "hunt"})

	var names []string
	for _, s := range cfg.AllSites() {
		names = append(names, s.Name)
	}

	if got, want := strings.Join(names, " "), "acme hunt.acme login.acme"; got != want {
		t.Fatalf("sites = %s, want %s", got, want)
	}
	if e, ok := cfg.WorktreeEntry(filepath.Join(target, "auth")); !ok || e.Slug != "login" {
		t.Errorf("WorktreeEntry through the real path = %+v, %t", e, ok)
	}
}

func TestTheFirstStoredWorktreeEntryOfAFolderWins(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "acme")
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links can't be made here: %v", err)
	}
	addWorktree(t, repo, filepath.Join(target, "auth"), "auth", "ref: refs/heads/feature/auth")

	cfg := Default()
	if err := cfg.Upsert(Site{Name: "acme", Path: repo}); err != nil {
		t.Fatal(err)
	}
	// Both are the worktree's folder: the first through the symlink, the second by its own path.
	cfg.Worktrees = []WorktreeEntry{
		{Path: filepath.Join(link, "auth"), Site: "acme", Slug: "first"},
		{Path: filepath.Join(target, "auth"), Site: "acme", Slug: "second"},
	}

	var names []string
	for _, s := range cfg.AllSites() {
		names = append(names, s.Name)
	}

	if got, want := strings.Join(names, " "), "acme first.acme"; got != want {
		t.Errorf("sites = %s, want %s", got, want)
	}
	if e, ok := cfg.WorktreeEntry(filepath.Join(target, "auth")); !ok || e.Slug != "first" {
		t.Errorf("WorktreeEntry = %+v, %t", e, ok)
	}
}

func TestNoWorktreesSkipsAutomaticDiscovery(t *testing.T) {
	dir := t.TempDir()
	muted := filepath.Join(dir, "muted")
	addWorktree(t, muted, filepath.Join(dir, "muted-feat"), "muted-feat", "ref: refs/heads/feat/one")
	addWorktree(t, muted, filepath.Join(dir, "muted-two"), "muted-two", "ref: refs/heads/feat/two")

	active := filepath.Join(dir, "active")
	addWorktree(t, active, filepath.Join(dir, "active-feat"), "active-feat", "ref: refs/heads/feat/one")

	cfg := Default()
	if err := cfg.Upsert(Site{Name: "muted", Path: muted, NoWorktrees: true}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(Site{Name: "active", Path: active}); err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, s := range cfg.AllSites() {
		names = append(names, s.Name)
	}
	if got, want := strings.Join(names, " "), "active feat-one.active muted"; got != want {
		t.Fatalf("sites = %q, want %q", got, want)
	}
	if _, ok := cfg.SiteForDir(filepath.Join(dir, "muted-feat")); ok {
		t.Error("worktree of NoWorktrees site should not be served")
	}
}

func TestNoWorktreesExcludesParkedWorktreesButKeepsLinkedAndUnrelated(t *testing.T) {
	parked := t.TempDir()
	muted := filepath.Join(parked, "muted")
	wtParked := filepath.Join(parked, "muted-wt")
	wtLinked := filepath.Join(parked, "muted-linked")
	unrelated := filepath.Join(parked, "other")
	if err := os.MkdirAll(unrelated, 0o755); err != nil {
		t.Fatal(err)
	}
	addWorktree(t, muted, wtParked, "muted-wt", "ref: refs/heads/feat/parked")
	addWorktree(t, muted, wtLinked, "muted-linked", "ref: refs/heads/feat/linked")

	cfg := Default()
	cfg.Parked = []string{parked}
	if err := cfg.Upsert(Site{Name: "muted", Path: muted, NoWorktrees: true}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(Site{Name: "explicit", Path: wtLinked}); err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, s := range cfg.AllSites() {
		names = append(names, s.Name)
	}
	if got, want := strings.Join(names, " "), "explicit muted other"; got != want {
		t.Fatalf("sites = %q, want %q", got, want)
	}
	if _, ok := cfg.SiteForDir(wtParked); ok {
		t.Error("parked worktree of NoWorktrees site should not be served")
	}
	if s, ok := cfg.SiteForDir(wtLinked); !ok || s.Name != "explicit" {
		t.Errorf("explicitly linked worktree = %+v (ok=%v), want explicit", s, ok)
	}
}
