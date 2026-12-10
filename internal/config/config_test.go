package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadReturnsDefaultsWhenMissingAndRoundTrips(t *testing.T) {
	root := t.TempDir()

	cfg, err := Load(root)
	if err != nil || cfg.TLD != "test" || cfg.Ports.HTTPS != 443 {
		t.Fatalf("unexpected defaults: %+v, %v", cfg, err)
	}

	cfg.Upsert(Site{Name: "app", Path: "/srv/app", Secured: true})
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}

	again, err := Load(root)
	if err != nil || len(again.Sites) != 1 || !again.Sites[0].Secured {
		t.Fatalf("round trip failed: %+v, %v", again, err)
	}
}

func TestAllSitesMergesParkedAndLinkedSites(t *testing.T) {
	parked := t.TempDir()
	for _, d := range []string{"Blog", "shop", ".hidden"} {
		if err := os.Mkdir(filepath.Join(parked, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := Default()
	cfg.DefaultPHP = "8.5"
	cfg.Parked = []string{parked}
	cfg.Upsert(Site{Name: "shop", Path: "/elsewhere/shop", PHP: "8.4"})

	sites := cfg.AllSites()
	if len(sites) != 2 || sites[0].Name != "blog" || !sites[0].Parked || sites[1].Path != "/elsewhere/shop" {
		t.Fatalf("unexpected sites: %+v", sites)
	}
	if cfg.PHPFor(sites[0]) != "8.5" || cfg.PHPFor(sites[1]) != "8.4" {
		t.Fatal("wrong PHP resolution")
	}
}

func TestSiteForDirPicksDeepestMatch(t *testing.T) {
	cfg := Default()
	cfg.Upsert(Site{Name: "outer", Path: "/code"})
	cfg.Upsert(Site{Name: "inner", Path: "/code/inner"})

	if s, ok := cfg.SiteForDir("/code/inner/app/Models"); !ok || s.Name != "inner" {
		t.Fatalf("want inner, got %+v", s)
	}
	if _, ok := cfg.SiteForDir("/codex"); ok {
		t.Fatal("/codex must not match /code")
	}
}

func TestSiteNameSanitisesDirectoryNames(t *testing.T) {
	if got := SiteName("My_App.v2"); got != "my-app-v2" {
		t.Fatalf("got %q", got)
	}
}

// Two folders with the same name must not silently overwrite each other: the
// second link used to replace the first site, so only one of them was served.
func TestUpsertRefusesSameNameForAnotherPath(t *testing.T) {
	cfg := Default()
	if err := cfg.Upsert(Site{Name: "platform", Path: "/projects/a/platform"}); err != nil {
		t.Fatal(err)
	}
	// Re-linking the same folder with new settings stays allowed.
	if err := cfg.Upsert(Site{Name: "platform", Path: "/projects/a/platform", Secured: true}); err != nil {
		t.Fatalf("re-linking the same folder must stay allowed: %v", err)
	}
	if err := cfg.Upsert(Site{Name: "platform", Path: "/projects/b/platform"}); err == nil {
		t.Fatal("linking a second folder under an existing site name must fail")
	} else if !strings.Contains(err.Error(), "/projects/a/platform") {
		t.Fatalf("error should name the site it would overwrite: %v", err)
	}
	if got := len(cfg.Sites); got != 1 {
		t.Fatalf("want 1 site, got %d: %+v", got, cfg.Sites)
	}
	if got := cfg.Sites[0].Path; got != "/projects/a/platform" {
		t.Fatalf("first site overwritten: %+v", cfg.Sites[0])
	}
}

// On a case-insensitive filesystem, re-linking the same folder under a
// differently cased spelling is a re-link, not a collision: the two
// spellings name one directory, so refusing would strand the site.
func TestUpsertSameFolderDifferentCaseStaysAllowed(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Platform")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Probe whether this filesystem folds case: on Linux the lowercase
	// spelling is a different (missing) directory, so the test cannot run.
	if _, err := os.Stat(filepath.Join(root, "platform")); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	cfg := Default()
	if err := cfg.Upsert(Site{Name: "platform", Path: dir}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(Site{Name: "platform", Path: filepath.Join(root, "platform"), Secured: true}); err != nil {
		t.Fatalf("differently cased spelling of the same folder must stay allowed: %v", err)
	}
	if got := len(cfg.Sites); got != 1 {
		t.Fatalf("want 1 site, got %d: %+v", got, cfg.Sites)
	}
	if !cfg.Sites[0].Secured {
		t.Fatalf("re-link must update the site: %+v", cfg.Sites[0])
	}
}

// A relink through a symlink/`..` spelling that cleans to the stored
// spelling but names a different folder is a collision, not a re-link:
// accepting it would silently replace the first site with another folder.
func TestUpsertSymlinkDotDotRelinkIsCollision(t *testing.T) {
	root := t.TempDir()
	stored, tricky, _ := symlinkDotDotLayout(t, root)
	cfg := Default()
	if err := cfg.Upsert(Site{Name: "app", Path: stored}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(Site{Name: "app", Path: tricky}); err == nil {
		t.Fatal("a relink through a symlink/.. spelling of a different folder must be refused")
	}
	if got := len(cfg.Sites); got != 1 {
		t.Fatalf("want 1 site, got %d: %+v", got, cfg.Sites)
	}
	if cfg.Sites[0].Path != stored {
		t.Fatalf("the first site must survive: %+v", cfg.Sites[0])
	}
}

func TestXdebugDetectionIsOnForOlderConfigs(t *testing.T) {
	root := t.TempDir()
	// "xdebug" loaded Xdebug for every request and was off by default; detection replaces it.
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"tld":"test","xdebug":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Xdebug || !cfg.XdebugBreakpoints {
		t.Fatalf("got xdebug %v, breakpoints %v", cfg.Xdebug, cfg.XdebugBreakpoints)
	}
}

func TestSetServerAssignsStablePortsAndValidates(t *testing.T) {
	cfg := Default()
	cfg.Services.SetExtra("mysql", Extra{Version: "8.4", Port: FirstSitePort})

	a := Site{Name: "a", Path: "/srv/a", Parked: true}
	if err := cfg.SetServer(&a, ServerFrankenPHP, WorkerOctane); err != nil {
		t.Fatal(err)
	}
	if a.Parked || !a.FrankenPHP() || a.Worker != WorkerOctane || a.Port != FirstSitePort+1 {
		t.Fatalf("a: %+v (the first port is MySQL's)", a)
	}
	cfg.Upsert(a)

	b := Site{Name: "b", Path: "/srv/b"}
	if err := cfg.SetServer(&b, ServerFrankenPHP, ""); err != nil || b.Port != FirstSitePort+2 {
		t.Fatalf("b: %+v, %v", b, err)
	}
	cfg.Upsert(b)

	// Switching back keeps the port and the worker mode; switching again reuses them.
	if err := cfg.SetServer(&a, ServerFastCGI, WorkerOctane); err != nil || a.Server != "" || a.Port != FirstSitePort+1 {
		t.Fatalf("back to FastCGI: %+v, %v", a, err)
	}
	cfg.Upsert(a)
	if err := cfg.SetServer(&a, ServerFrankenPHP, WorkerOctane); err != nil || a.Port != FirstSitePort+1 {
		t.Fatalf("again: %+v, %v", a, err)
	}
	if got := cfg.UsedPorts("")[FirstSitePort+2]; got != "frankenphp-b" {
		t.Errorf("UsedPorts names b's port %q", got)
	}

	// Reverb gets a port of its own, past b's, and keeps it while off.
	cfg.SetReverb(&a, true)
	if !a.Reverb || a.ReverbPort != FirstSitePort+3 {
		t.Fatalf("reverb: %+v", a)
	}
	cfg.Upsert(a)
	if got := cfg.UsedPorts("")[FirstSitePort+3]; got != "reverb-a" {
		t.Errorf("UsedPorts names a's Reverb port %q", got)
	}
	cfg.SetReverb(&a, false)
	cfg.Upsert(a)
	if _, used := cfg.UsedPorts("")[FirstSitePort+3]; used || a.ReverbPort != FirstSitePort+3 {
		t.Errorf("Reverb off: %+v", a)
	}
	cfg.SetReverb(&a, true)
	if a.ReverbPort != FirstSitePort+3 {
		t.Errorf("Reverb on again: %+v", a)
	}
	cfg.Upsert(a)

	// Both switched on before either is saved: the ports still differ.
	c := Site{Name: "c", Path: "/srv/c"}
	cfg.SetReverb(&c, true)
	if err := cfg.SetServer(&c, ServerFrankenPHP, ""); err != nil || c.ReverbPort != FirstSitePort+4 || c.Port != FirstSitePort+5 {
		t.Fatalf("c: %+v, %v", c, err)
	}

	if err := cfg.SetServer(&a, "swoole", ""); err == nil {
		t.Error("unknown server accepted")
	}
	if err := cfg.SetServer(&a, ServerFrankenPHP, "roadrunner"); err == nil {
		t.Error("unknown worker mode accepted")
	}
}
