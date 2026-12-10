package config

import (
	"os"
	"path/filepath"
	"runtime"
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

// samePath is the folder-identity predicate: spellings that resolve to one
// directory match, and a path that cannot be statted never matches.
func TestSamePath(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	if err := os.Mkdir(a, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(b, 0o755); err != nil {
		t.Fatal(err)
	}
	if !samePath(a, a) {
		t.Error("a path is the same folder as itself")
	}
	if !samePath(a, filepath.Join(root, "a", "..", "a")) {
		t.Error("a spelling with . and .. still names the same folder")
	}
	if samePath(a, b) {
		t.Error("two different folders must not be the same")
	}
	if samePath(a, filepath.Join(root, "missing")) {
		t.Error("a missing path must not match an existing folder")
	}
	if samePath(filepath.Join(root, "missing"), a) {
		t.Error("a missing path must not match an existing folder")
	}
}

// symlinkDotDotLayout builds a pair of spellings that clean to the same
// string but name different folders. `tmp-link` points at data/real,
// while `tmp-link` under data/ points at data/other — so
// <root>/tmp-link/../tmp-link/sub cleans to <root>/tmp-link/sub, but the
// kernel resolves the `..` from the symlink's target (data/), not from
// the spelling, and lands in data/other/sub instead of data/real/sub.
// It returns the stored spelling, the tricky spelling, and a plain
// spelling of the stored folder.
func symlinkDotDotLayout(t *testing.T, root string) (stored, tricky, same string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// Windows removes `..` before following the symlink, so the
		// tricky spelling names the stored folder there and the layout
		// cannot tell the two folders apart.
		t.Skip("windows resolves .. before following symlinks")
	}
	real := filepath.Join(root, "data", "real", "sub")
	other := filepath.Join(root, "data", "other", "sub")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "data", "other"), filepath.Join(root, "data", "tmp-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "data", "real"), filepath.Join(root, "tmp-link")); err != nil {
		t.Fatal(err)
	}
	// NOTE: the tricky spelling is built by string concatenation, not
	// filepath.Join — Join Cleans the `..` away, and the `..` is exactly
	// the spelling this layout is about.
	return filepath.Join(root, "tmp-link", "sub"),
		filepath.Join(root, "tmp-link") + "/../tmp-link/sub",
		real
}

// A spelling that cleans to the same string can still name a different
// folder when a symlink sits before the `..`: the kernel resolves `..`
// from the symlink's target, not from the spelling, so the `link/..`
// pair does not cancel. samePath must compare filesystem identity, not
// the cleaned spelling.
func TestSamePathSymlinkDotDot(t *testing.T) {
	root := t.TempDir()
	stored, tricky, same := symlinkDotDotLayout(t, root)
	if got, want := filepath.Clean(tricky), filepath.Clean(stored); got != want {
		t.Fatalf("test setup: Clean(tricky) = %q, want %q", got, want)
	}
	if samePath(stored, tricky) {
		t.Error("a symlink/.. spelling that cleans equal must not match a different folder")
	}
	if !samePath(stored, same) {
		t.Error("a different spelling of the same folder must still match")
	}
}

// CleanPath keeps the cleaned spelling when it names the same folder,
// and resolves through symlinks when Clean's lexical `..` rewrite would
// name a different one.
func TestCleanPathSymlinkDotDot(t *testing.T) {
	root := t.TempDir()
	stored, tricky, same := symlinkDotDotLayout(t, root)
	if got := CleanPath(stored); got != stored {
		t.Errorf("CleanPath(stored) = %q, want the spelling kept %q", got, stored)
	}
	if got := CleanPath(same + "/"); got != same {
		t.Errorf("CleanPath(same + /) = %q, want %q", got, same)
	}
	got := CleanPath(tricky)
	if samePath(got, stored) {
		t.Errorf("CleanPath(tricky) = %q, which names the stored folder, not the requested one", got)
	}
	if !samePath(got, tricky) {
		t.Errorf("CleanPath(tricky) = %q, want the folder the tricky spelling opens", got)
	}
	missing := filepath.Join(root, "nope", "..", "gone")
	if got, want := CleanPath(missing), filepath.Clean(missing); got != want {
		t.Errorf("CleanPath(missing) = %q, want cleaned fallback %q", got, want)
	}
}
