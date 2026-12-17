package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"flock/internal/api"
	"flock/internal/config"
	"flock/internal/share"
)

func TestShareLineNamesEveryState(t *testing.T) {
	ends := time.Date(2026, 10, 19, 18, 42, 0, 0, time.Local)
	for _, tc := range []struct {
		st   api.ShareStatus
		want string
	}{
		{api.ShareStatus{Site: "acme", State: share.Building}, "acme: building the assets"},
		{api.ShareStatus{Site: "acme", State: share.Starting}, "acme: starting the tunnel"},
		{api.ShareStatus{Site: "acme", State: share.Failed, Error: "cloudflared exited"}, "acme: failed: cloudflared exited"},
		{api.ShareStatus{Site: "acme", State: share.Running, URL: "https://a-b.trycloudflare.com", ExpiresAt: &ends},
			"acme → https://a-b.trycloudflare.com (ends 6:42PM)"},
		{api.ShareStatus{Site: "acme", State: share.Running, URL: "https://a-b.trycloudflare.com", ExpiresAt: &ends, Allow: []string{"bob@acme.com", "*@client.com"}},
			"acme → https://a-b.trycloudflare.com (ends 6:42PM, only bob@acme.com, *@client.com)"},
	} {
		if got := shareLine(tc.st); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

// With the daemon down, `flock sites` lists what the config says.
func TestSitesLinkedListsOnlyLinkedSites(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	t.Setenv("FLOCK_HOME", root)

	// A linked site with a git worktree, two parked sites and a proxy.
	shop, parked := filepath.Join(dir, "shop"), filepath.Join(dir, "parked")
	admin := filepath.Join(shop, ".git", "worktrees", "wip")
	for _, d := range []string{admin, filepath.Join(dir, "shop-wip"), filepath.Join(parked, "blog"), filepath.Join(parked, "notes")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for file, content := range map[string]string{
		filepath.Join(admin, "gitdir"):         filepath.Join(dir, "shop-wip", ".git") + "\n",
		filepath.Join(admin, "HEAD"):           "ref: refs/heads/wip\n",
		filepath.Join(dir, "shop-wip", ".git"): "gitdir: " + admin + "\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Parked = []string{parked}
	if err := cfg.Upsert(config.Site{Name: "shop", Path: shop}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.UpsertProxy(config.Proxy{Name: "admin", Upstream: "http://127.0.0.1:9000"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"sites"}, []string{"blog", "notes", "shop", "wip.shop", "admin"}},
		{[]string{"sites", "--linked"}, []string{"shop"}},
		{[]string{"links"}, []string{"shop"}},
	} {
		var out bytes.Buffer
		cmd := NewRootCommand()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(tc.args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("flock %v: %v", tc.args, err)
		}

		// The first column of every row after the header.
		var got []string
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
			got = append(got, strings.Fields(line)[0])
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("flock %v listed %v, want %v", tc.args, got, tc.want)
		}
	}
}
