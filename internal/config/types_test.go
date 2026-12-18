package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDetectType(t *testing.T) {
	devScript := `{"scripts": {"dev": "next dev"}}`
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"empty folder", nil, TypePHP},
		{"Next.js app", map[string]string{"package.json": devScript}, TypeNode},
		{"package.json without a dev script", map[string]string{"package.json": `{"scripts": {"build": "tsc"}}`}, TypePHP},
		{"broken package.json", map[string]string{"package.json": `{`}, TypePHP},
		{"Laravel with Vite", map[string]string{"package.json": `{"scripts": {"dev": "vite"}}`, "composer.json": "{}", "artisan": ""}, TypePHP},
		{"Laravel for Rust", map[string]string{"package.json": devScript, "Cargo.toml": "[dependencies]\nlaravel-rust = { version = \"0.1\", features = [\"database-postgres\"] }\n"}, TypeRust},
		{"Laravel for Rust, as a table", map[string]string{"Cargo.toml": "[dependencies.laravel-rust]\nversion = \"0.1\"\n"}, TypeRust},
		{"Laravel for Rust, from the workspace", map[string]string{"Cargo.toml": "[dependencies]\nserde = \"1\"\nlaravel-rust.workspace = true\n"}, TypeRust},
		{"Laravel for Rust, quoted", map[string]string{"Cargo.toml": "[dependencies]\n\"laravel-rust\" = \"0.1\"\n"}, TypeRust},
		{"Laravel for Rust, in a workspace's dependencies", map[string]string{"Cargo.toml": "[workspace.dependencies]\nlaravel-rust = \"0.1\"\n"}, TypeRust},
		{"the name outside the dependencies", map[string]string{"Cargo.toml": "[dependencies]\naxum = \"0.8\"\n\n[package.metadata]\nlaravel-rust = false\n", "composer.json": "{}"}, TypePHP},
		{"a metadata table named dependencies", map[string]string{"Cargo.toml": "[package.metadata.dependencies]\nlaravel-rust = \"0.1\"\n", "composer.json": "{}"}, TypePHP},
		{"a metadata table named for the crate", map[string]string{"Cargo.toml": "[package.metadata.dependencies.laravel-rust]\nversion = \"0.1\"\n", "composer.json": "{}"}, TypePHP},
		{"a build dependency isn't the app's", map[string]string{"Cargo.toml": "[features]\nlaravel-rust = []\n"}, TypePHP},
		{"a dev dependency", map[string]string{"package.json": devScript, "Cargo.toml": "[dev-dependencies]\nlaravel-rust = \"0.1\"\n"}, TypeNode},
		{"a dev dependency, as a table", map[string]string{"package.json": devScript, "Cargo.toml": "[dev-dependencies.laravel-rust]\nversion = \"0.1\"\n"}, TypeNode},
		{"a build dependency, as a table", map[string]string{"package.json": devScript, "Cargo.toml": "[build-dependencies.laravel-rust]\nversion = \"0.1\"\n"}, TypeNode},
		{"a target's build dependency, as a table", map[string]string{"Cargo.toml": "[target.'cfg(unix)'.build-dependencies.laravel-rust]\nversion = \"0.1\"\n"}, TypePHP},
		{"Laravel for Rust, as a target's table", map[string]string{"Cargo.toml": "[target.'cfg(unix)'.dependencies.laravel-rust]\nversion = \"0.1\"\n"}, TypeRust},
		{"Laravel for Go", map[string]string{"package.json": devScript, "go.mod": "module app\n\ngo 1.27\n\nrequire go.laravel.com v0.1.0\n\nrequire (\n\tgithub.com/google/uuid v1.6.0 // indirect\n)\n"}, TypeGo},
		{"Laravel for Go, in a block", map[string]string{"go.mod": "module app\n\nrequire (\n\tgithub.com/google/uuid v1.6.0\n\tgo.laravel.com v0.1.0\n)\n"}, TypeGo},
		{"Laravel for Go, only indirectly", map[string]string{"package.json": devScript, "go.mod": "module tool\n\nrequire (\n\tgo.laravel.com v0.1.0 // indirect\n)\n"}, TypeNode},
		{"Laravel for Go, only replaced", map[string]string{"go.mod": "module tool\n\nreplace go.laravel.com => ../fork\n\nreplace (\n\tgo.laravel.com v0.1.0 => ../fork\n)\n"}, TypePHP},
		{"a module of a similar name", map[string]string{"package.json": devScript, "go.mod": "module tool\n\nrequire go.laravel.com.example/x v1.0.0\n"}, TypeNode},
		{"another Go project", map[string]string{"go.mod": "module tool\n\ngo 1.27\n\nrequire github.com/spf13/cobra v1.9.0\n"}, TypePHP},
		{"another Rust project", map[string]string{"Cargo.toml": "[dependencies]\naxum = \"0.8\"\n"}, TypePHP},
		{"plain PHP with a dev script", map[string]string{"package.json": devScript, "public/index.php": ""}, TypePHP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			if got := DetectType(dir); got != tc.want {
				t.Fatalf("DetectType = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSitesWithoutATypeLoadAsPHP(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"config.json": `{"tld": "test", "sites": [{"name": "old", "path": "/code/old"}, {"name": "app", "path": "/code/app", "type": "node"}]}`})

	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sites[0].Type != TypePHP || cfg.Sites[1].Type != TypeNode {
		t.Fatalf("types: %q, %q", cfg.Sites[0].Type, cfg.Sites[1].Type)
	}

	// Saved, the old site has its type written out.
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(root, "config.json"))
	if strings.Count(string(data), `"type": "php"`) != 1 {
		t.Fatalf("the old site isn't saved as php:\n%s", data)
	}

	if (Site{}).Kind() != TypePHP {
		t.Fatal("a site without a type isn't PHP")
	}
}

func TestParkedAndNewSitesGetTheTypeTheirFolderSuggests(t *testing.T) {
	parked := t.TempDir()
	writeFiles(t, parked, map[string]string{
		"shop/composer.json":   "{}",
		"web-app/package.json": `{"scripts": {"dev": "vite"}}`,
	})
	cfg := Default()
	cfg.Parked = []string{parked}

	for name, want := range map[string]string{"shop": TypePHP, "web-app": TypeNode} {
		if s, ok := cfg.FindSite(name); !ok || s.Type != want {
			t.Fatalf("%s: type %q, want %q", name, s.Type, want)
		}
	}

	// A new site without a type gets its folder's; a type that is set stays.
	if err := cfg.Upsert(Site{Name: "linked", Path: filepath.Join(parked, "web-app")}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Upsert(Site{Name: "forced", Path: filepath.Join(parked, "web-app"), Type: TypePHP}); err != nil {
		t.Fatal(err)
	}
	if s, _ := cfg.FindSite("linked"); s.Type != TypeNode {
		t.Fatalf("linked: %q", s.Type)
	}
	if s, _ := cfg.FindSite("forced"); s.Type != TypePHP {
		t.Fatalf("forced: %q", s.Type)
	}
	if err := cfg.Upsert(Site{Name: "odd", Path: parked, Type: "dotnet"}); err == nil {
		t.Fatal("an unknown type was stored")
	}
}

func TestSetTypeLinksTheSiteAndOnlyPHPSitesHaveAServer(t *testing.T) {
	cfg := Default()
	site := Site{Name: "app", Path: "/code/app", Parked: true, Server: ServerFrankenPHP, Port: FirstSitePort}
	if !site.FrankenPHP() {
		t.Fatal("a PHP site on FrankenPHP isn't")
	}

	if err := cfg.SetType(&site, TypeNode); err != nil || site.Parked || site.Type != TypeNode {
		t.Fatalf("SetType: %v, %+v", err, site)
	}
	// The PHP settings are kept for switching back, but don't apply to a Node.js site.
	if site.FrankenPHP() || site.Server != ServerFrankenPHP {
		t.Fatalf("server: %+v", site)
	}
	if err := cfg.SetServer(&site, ServerFrankenPHP, ""); err == nil || !strings.Contains(err.Error(), "Node.js site") {
		t.Fatalf("SetServer on a Node.js site: %v", err)
	}

	if err := cfg.SetType(&site, "python"); err == nil {
		t.Fatal("an unknown type was set")
	}
	if wt := (Site{Name: "feature.app", Parent: "app"}); cfg.SetType(&wt, TypeNode) == nil {
		t.Fatal("a worktree got a type of its own")
	}
}
