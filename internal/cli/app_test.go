package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"flock/internal/api"
	"flock/internal/apps"
	"flock/internal/catalog"
	"flock/internal/config"
	"flock/internal/paths"
	"flock/internal/rust"
)

// appTestEnv is a Flock home and a working folder for a test. The home is short, as the daemon's
// socket is in it and a socket's path may not be long.
func appTestEnv(t *testing.T) (root, dir string) {
	t.Helper()
	root, err := os.MkdirTemp("", "flock-app-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	// The test's own path, as the daemon's would be: a symlinked temporary folder resolved.
	if dir, err = filepath.EvalSymlinks(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOCK_HOME", root)
	t.Chdir(dir)
	return root, dir
}

func runAppCommand(args ...string) (string, error) {
	cmd := NewRootCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"app", "create"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func tarGzArchive(t *testing.T, prefix string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: prefix + name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// startFakeAppDaemon serves what `flock app create` asks the daemon, with the daemon's own job
// runner: the creation's endpoints, over services as the running ones. A site is saved to the
// config in root, as the daemon's backend does. It returns how often a site was saved, and the file
// the fake database client writes its arguments to (it fails when dbFail).
func startFakeAppDaemon(t *testing.T, root string, services []api.Service, dbFail bool) (*atomic.Int32, string) {
	t.Helper()
	var saves atomic.Int32
	jobs := apps.NewJobs()
	reply := func(w http.ResponseWriter, code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/apps", func(w http.ResponseWriter, r *http.Request) {
		var body api.AppCreate
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			reply(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		job, err := jobs.Start(apps.CreateRequest{
			Root: root, Name: body.Name, ParentDir: body.ParentDir, Template: body.Template,
			DBService: body.DBService, PHP: body.PHP, Secured: body.Secured,
			Services: func(context.Context) ([]apps.Database, error) { return api.AppsDatabases(services), nil },
			SaveSite: func(site config.Site) error {
				cfg, err := config.Load(root)
				if err != nil {
					return err
				}
				if err := cfg.Upsert(site); err != nil {
					return err
				}
				if err := cfg.Save(root); err != nil {
					return fmt.Errorf("applying site settings failed: %w", err)
				}
				saves.Add(1)
				return nil
			},
		})
		if err != nil {
			reply(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		reply(w, http.StatusOK, job)
	})
	mux.HandleFunc("GET /v1/apps/{name}", func(w http.ResponseWriter, r *http.Request) {
		job, ok := jobs.Status(r.PathValue("name"))
		if !ok {
			reply(w, http.StatusNotFound, map[string]string{"error": "no such creation"})
			return
		}
		reply(w, http.StatusOK, job)
	})
	server := httptest.NewUnstartedServer(mux)
	server.Listener.Close()
	listener, err := net.Listen("unix", paths.Socket(root))
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	argsFile := filepath.Join(root, "db.args")
	t.Setenv("FLOCK_TEST_DB_ARGS", argsFile)
	for _, svc := range services {
		client := filepath.Join(catalog.Dir(root, svc.ID, svc.Version), "bin", svc.ID)
		if err := os.MkdirAll(filepath.Dir(client), 0o755); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FLOCK_TEST_DB_ARGS\"\n"
		if dbFail {
			script += "echo 'database denied' >&2\nexit 1\n"
		}
		if err := os.WriteFile(client, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &saves, argsFile
}

// noConfig fails the test when a config was written to root.
func noConfig(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("a config was written: %v", err)
	}
}

// serveWordPress serves an archive shaped like WordPress's as apps.WordPressURL for the test, and
// nothing but an error when broken.
func serveWordPress(t *testing.T, broken bool) {
	t.Helper()
	archiveBytes := tarGzArchive(t, "wordpress/", map[string]string{
		"index.php":            "<?php // wp",
		"wp-config-sample.php": "<?php\ndefine( 'DB_NAME', 'database_name_here' );\ndefine( 'DB_USER', 'username_here' );\ndefine( 'DB_PASSWORD', 'password_here' );\ndefine( 'DB_HOST', 'localhost' );\n",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if broken {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		_, _ = w.Write(archiveBytes)
	}))
	t.Cleanup(srv.Close)
	old := apps.WordPressURL
	apps.WordPressURL = srv.URL + "/latest.tar.gz"
	t.Cleanup(func() { apps.WordPressURL = old })
}

func TestAppCreate(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "empty", args: []string{"My App", "--template", "empty"}, want: "http://my-app.local"},
		{name: "explicit-php", args: []string{"My App", "--template", "empty", "--php", "8.3", "--secure"}, want: "https://my-app.local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := appTestEnv(t)
			if tc.name == "explicit-php" {
				fakePHP(t, root, "8.3")
			}
			cfg := config.Default()
			cfg.TLD, cfg.DefaultPHP = "local", "8.4"
			if err := cfg.Save(root); err != nil {
				t.Fatal(err)
			}
			startFakeAppDaemon(t, root, nil, false)
			out, err := runAppCommand(tc.args...)
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			path, err := filepath.Abs("My App")
			if err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
				t.Fatalf("expected empty directory: %v, %v", entries, err)
			}
			saved, err := config.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			site, ok := saved.FindSite("my-app")
			if !ok || site.Parked || site.Path != path {
				t.Fatalf("unexpected site: %+v", site)
			}
			if tc.name == "explicit-php" && (site.PHP != "8.3" || !site.Secured) {
				t.Fatalf("expected isolated PHP 8.3 and secured=true, got %+v", site)
			}
			if !strings.Contains(out, "created "+path) || !strings.Contains(out, tc.want) ||
				!strings.Contains(out, "has no index.php or index.html") {
				t.Fatalf("unexpected output: %s", out)
			}
		})
	}
}

// The default template is Laravel, which Flock's Laravel CLI makes: the site is of the type the
// project it left is. The CLI takes a moment, as the real one does, so its step is seen.
func TestAppCreateLaravel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the Laravel CLI")
	}
	for _, tc := range []struct {
		args     []string
		siteType string
	}{
		{args: []string{"My App"}, siteType: "php"},
		{args: []string{"My App", "--template", "laravel-go"}, siteType: "go"},
	} {
		t.Run(tc.siteType, func(t *testing.T) {
			root, dir := appTestEnv(t)
			cli := filepath.Join(rust.Dir(root, rust.CLI), "1.0.0", rust.CLITool)
			if err := os.MkdirAll(filepath.Dir(cli), 0o755); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nsleep 0.6\nmkdir \"$2\" || exit 1\ncase \"$3\" in\n" +
				"--php) echo '{}' > \"$2/composer.json\" ;;\n" +
				"--go) printf 'module app\\n\\nrequire go.laravel.com v1.0.0\\n' > \"$2/go.mod\" ;;\nesac\n" +
				"echo 'APP_URL=http://localhost:8000' > \"$2/.env\"\n"
			if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			startFakeAppDaemon(t, root, nil, false)
			out, err := runAppCommand(tc.args...)
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			// Its first step: creating the app, or the download of a toolchain that is missing.
			if !strings.Contains(out, apps.StepLaravel+"…") && !strings.Contains(out, "downloading Go…") {
				t.Fatalf("expected the step to be named: %s", out)
			}
			saved, err := config.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			site, ok := saved.FindSite("my-app")
			if !ok || site.Kind() != tc.siteType || site.Path != filepath.Join(dir, "My App") {
				t.Fatalf("unexpected site: %+v", site)
			}
			if env, err := os.ReadFile(filepath.Join(dir, "My App", ".env")); err != nil || string(env) != "APP_URL=http://my-app.test\n" {
				t.Fatalf("expected the site's address as APP_URL: %q, %v", env, err)
			}
		})
	}
}

func TestAppCreateNeedsTheDaemon(t *testing.T) {
	root, dir := appTestEnv(t)
	_, err := runAppCommand("demo", "--template", "empty")
	if err == nil || !strings.Contains(err.Error(), "the daemon isn't running") {
		t.Fatalf("expected the stopped daemon to be named, got %v", err)
	}
	noConfig(t, root)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("nothing should be made without the daemon: %v, %v", entries, err)
	}
}

func TestAppCreateRejectsInvalidInput(t *testing.T) {
	for _, args := range [][]string{
		{}, {"one", "two"}, {""}, {"."}, {".."}, {"../escape"}, {"nested/app"},
		{`nested\app`}, {"C:app"}, {" app"}, {"app."}, {"---"}, {strings.Repeat("a", 64)},
		{"demo", "--template", "php"}, {"demo", "--template", "empty", "--db-service", "mysql"},
		{"demo", "--template", "wordpress", "--db-service", "postgres"}, {"demo", "--template", "laravel-rust", "--php", "8.4"},
		{"demo"}, // the default, Laravel, without the Laravel CLI
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			root, dir := appTestEnv(t)
			startFakeAppDaemon(t, root, nil, false)
			if _, err := runAppCommand(args...); err == nil {
				t.Fatal("expected invalid input to fail")
			}
			noConfig(t, root)
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("invalid input modified %s: %v, %v", dir, entries, err)
			}
		})
	}
}

func TestAppCreatePreservesExistingDestination(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "directory"}[directory], func(t *testing.T) {
			root, _ := appTestEnv(t)
			target := "demo"
			if directory {
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
				target = filepath.Join(target, "index.php")
			}
			if err := os.WriteFile(target, []byte("keep me"), 0o644); err != nil {
				t.Fatal(err)
			}
			startFakeAppDaemon(t, root, nil, false)
			if _, err := runAppCommand("demo"); err == nil {
				t.Fatal("expected existing destination to fail")
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != "keep me" {
				t.Fatalf("existing content changed: %q, %v", data, err)
			}
			noConfig(t, root)
		})
	}
}

func TestAppCreatePreservesNameConflicts(t *testing.T) {
	for _, kind := range []string{"linked", "parked", "proxy"} {
		t.Run(kind, func(t *testing.T) {
			root, _ := appTestEnv(t)
			existing := t.TempDir()
			cfg := config.Default()
			switch kind {
			case "linked":
				cfg.Sites = []config.Site{{Name: "my-app", Path: existing}}
			case "parked":
				cfg.Parked = []string{existing}
				if err := os.Mkdir(filepath.Join(existing, "my-app"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "proxy":
				cfg.Proxies = []config.Proxy{{Name: "my-app", Upstream: "http://localhost:3000"}}
			}
			if err := cfg.Save(root); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(root, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			startFakeAppDaemon(t, root, nil, false)
			if _, err := runAppCommand("My App"); err == nil {
				t.Fatal("expected name conflict to fail")
			}
			if _, err := os.Stat("My App"); !os.IsNotExist(err) {
				t.Fatalf("destination should not be created: %v", err)
			}
			if after, err := os.ReadFile(filepath.Join(root, "config.json")); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("existing config changed: %v", err)
			}
		})
	}
}

func TestAppCreateReportsSaveFailureAndKeepsProject(t *testing.T) {
	root, dir := appTestEnv(t)
	if err := os.Mkdir(filepath.Join(root, "config.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	startFakeAppDaemon(t, root, nil, false)
	out, err := runAppCommand("demo", "--template", "empty")
	if err == nil || !strings.Contains(err.Error(), "applying site settings failed") || !strings.Contains(err.Error(), "project created at "+filepath.Join(dir, "demo")) {
		t.Fatalf("expected save failure, got %v", err)
	}
	if strings.Contains(out, "created "+filepath.Join(dir, "demo")+" →") {
		t.Fatalf("reported success after save failure: %s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "demo")); err != nil {
		t.Fatalf("generated project was not kept: %v", err)
	}
}

func TestAppCreateWithDatabase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the MySQL client")
	}
	mysqlRunning := api.Service{ID: "mysql", Name: "MySQL", Installed: true, Running: true, Version: "8.4.11", Port: 3307}
	mysqlStopped := api.Service{ID: "mysql", Name: "MySQL", Installed: true, Running: false, Version: "8.4.11", Port: 3306}
	mariadbRunning := api.Service{ID: "mariadb", Name: "MariaDB", Installed: true, Running: true, Version: "11.4.2", Port: 3308}
	postgresRunning := api.Service{ID: "postgres", Name: "PostgreSQL", Installed: true, Running: true, Version: "17", Port: 5432}
	wordpress := []string{"My Blog", "--template", "wordpress"}

	for _, tc := range []struct {
		name     string
		args     []string
		noDaemon bool
		services []api.Service
		dbFail   bool
		broken   bool // the download fails
		// what is expected: "no-db" (made without a database), "mysql", "mariadb", "refused" (nothing
		// is made), "db-error" or "download-error"
		want string
	}{
		{name: "empty-takes-no-db", args: []string{"My Blog", "--template", "empty"}, services: []api.Service{mysqlRunning}, want: "no-db"},
		{name: "wordpress-creates-mysql", args: wordpress, services: []api.Service{mysqlRunning, mariadbRunning}, want: "mysql"},
		{name: "wordpress-falls-back-to-mariadb", args: wordpress, services: []api.Service{mysqlStopped, mariadbRunning}, want: "mariadb"},
		{name: "wordpress-db-service", args: append(wordpress[:3:3], "--db-service", "mariadb"), services: []api.Service{mysqlRunning, mariadbRunning}, want: "mariadb"},
		{name: "wordpress-none-running", args: wordpress, services: []api.Service{mysqlStopped}, want: "refused"},
		{name: "wordpress-ignores-postgres", args: wordpress, services: []api.Service{postgresRunning}, want: "refused"},
		{name: "wordpress-no-daemon", args: wordpress, noDaemon: true, want: "refused"},
		{name: "wordpress-db-service-stopped", args: append(wordpress[:3:3], "--db-service", "mysql"), services: []api.Service{mysqlStopped, mariadbRunning}, want: "refused"},
		{name: "wordpress-db-error", args: wordpress, services: []api.Service{mysqlRunning}, dbFail: true, want: "db-error"},
		{name: "wordpress-download-fails", args: wordpress, services: []api.Service{mysqlRunning}, broken: true, want: "download-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := appTestEnv(t)

			if err := config.Default().Save(root); err != nil {
				t.Fatal(err)
			}
			serveWordPress(t, tc.broken)

			var reloads *atomic.Int32
			var argsFile string
			if !tc.noDaemon {
				reloads, argsFile = startFakeAppDaemon(t, root, tc.services, tc.dbFail)
			}
			project := filepath.Join(dir, "My Blog")

			out, err := runAppCommand(tc.args...)
			switch tc.want {
			case "refused", "db-error", "download-error":
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.want == "db-error" && !strings.Contains(err.Error(), "database denied") {
					t.Fatalf("expected DB creation error, got %v", err)
				}
				if reloads != nil && reloads.Load() != 0 {
					t.Fatalf("expected no site to be saved, got %d", reloads.Load())
				}
				if entries, readErr := os.ReadDir(dir); readErr != nil || len(entries) != 0 {
					t.Fatalf("a failure should leave nothing behind: %v, %v", entries, readErr)
				}
				if tc.want != "db-error" && argsFile != "" {
					if _, statErr := os.Stat(argsFile); !os.IsNotExist(statErr) {
						t.Fatalf("database client should not have run: %v", statErr)
					}
				}
			case "no-db":
				if err != nil || reloads.Load() != 1 || strings.Contains(out, "database my-blog ready") {
					t.Fatalf("expected no database creation (%v, %d): %s", err, reloads.Load(), out)
				}
				if _, statErr := os.Stat(argsFile); !os.IsNotExist(statErr) {
					t.Fatalf("database client should not have run: %v", statErr)
				}
			default:
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				port, service := "3307", "MySQL"
				if tc.want == "mariadb" {
					port, service = "3308", "MariaDB"
				}
				if argsData, err := os.ReadFile(argsFile); err != nil || !strings.Contains(string(argsData), "-P"+port) || !strings.Contains(string(argsData), "CREATE DATABASE IF NOT EXISTS `my-blog`") {
					t.Fatalf("unexpected database client args (%v): %s", err, argsData)
				}
				if reloads.Load() != 1 || !strings.Contains(out, "database my-blog ready in "+service) || !strings.Contains(out, "configured wp-config.php") {
					t.Fatalf("unexpected output/reloads (%d): %s", reloads.Load(), out)
				}
				if data, err := os.ReadFile(filepath.Join(project, "index.php")); err != nil || string(data) != "<?php // wp" {
					t.Fatalf("expected WordPress without its top-level folder: %q, %v", data, err)
				}
				if data, err := os.ReadFile(filepath.Join(project, "wp-config.php")); err != nil || !strings.Contains(string(data), "'127.0.0.1:"+port+"'") {
					t.Fatalf("unexpected wp-config.php: %q, %v", data, err)
				}
			}
		})
	}
}
