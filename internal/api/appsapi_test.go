package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"flock/internal/apps"
	"flock/internal/config"
	"flock/internal/php"
	"flock/internal/rust"
)

func fakeInstalledPHP(t *testing.T, root, minor string) {
	t.Helper()
	bin := php.Binary(root, minor)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestAppsTemplatesEndpoint(t *testing.T) {
	handler := NewHandler(&fakeBackend{root: t.TempDir()}, "")
	req := httptest.NewRequest(http.MethodGet, "/v1/apps/templates", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/apps/templates = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Templates []AppTemplate `json:"templates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]AppTemplate{}
	for _, tmpl := range out.Templates {
		byKey[tmpl.Key] = tmpl
	}
	if len(out.Templates) != len(apps.All()) || out.Templates[0].Key != apps.Default ||
		byKey["laravel-rust"].Name != "Laravel for Rust" || byKey["laravel-rust"].SiteType != "rust" ||
		byKey["laravel-go"].SiteType != "go" || byKey["laravel"].Downloads != "" ||
		byKey["wordpress"] != (AppTemplate{Key: "wordpress", Name: "WordPress", SiteType: "php", RequiresDB: true}) {
		t.Fatalf("unexpected templates: %+v", out.Templates)
	}
}

// finishApp reads the creation a POST /v1/apps answered with, which runs, and follows it at
// GET /v1/apps/{name} until it no longer does.
func finishApp(t *testing.T, handler http.Handler, started *httptest.ResponseRecorder) AppJob {
	t.Helper()
	var job AppJob
	if err := json.Unmarshal(started.Body.Bytes(), &job); err != nil || job.State != apps.StateRunning || job.Name == "" {
		t.Fatalf("expected a running creation, got %s (%v)", started.Body.String(), err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/apps/"+job.Name, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/apps/%s = %d: %s", job.Name, rec.Code, rec.Body.String())
		}
		var now AppJob
		if err := json.Unmarshal(rec.Body.Bytes(), &now); err != nil {
			t.Fatal(err)
		}
		if now.State != apps.StateRunning {
			return now
		}
	}
	t.Fatalf("the creation of %s didn't finish", job.Name)
	return job
}

func TestAppJobEndpoints(t *testing.T) {
	handler := NewHandler(&fakeBackend{root: t.TempDir()}, "")
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/v1/apps/nobody", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s /v1/apps/nobody = %d, want 404: %s", method, rec.Code, rec.Body.String())
		}
	}
}

func TestCreateAppEndpoint(t *testing.T) {
	t.Run("creates-php-app", func(t *testing.T) {
		root, parent := t.TempDir(), t.TempDir()
		fakeInstalledPHP(t, root, "8.4")
		handler := NewHandler(&fakeBackend{root: root}, "")
		body, _ := json.Marshal(map[string]any{
			"name":       "My App",
			"parent_dir": parent,
			"template":   "empty",
			"php":        "8.4",
			"secured":    true,
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/apps", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/apps = %d: %s", rec.Code, rec.Body.String())
		}
		if job := finishApp(t, handler, rec); job.State != apps.StateDone {
			t.Fatalf("expected the creation to finish, got %+v", job)
		}
		target := filepath.Join(parent, "My App")
		if info, err := os.Stat(target); err != nil || !info.IsDir() {
			t.Fatalf("expected the project folder: %v", err)
		}
		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		site, ok := cfg.FindSite("my-app")
		if !ok || site.Path != target || site.PHP != "8.4" || !site.Secured {
			t.Fatalf("unexpected saved site: %+v", site)
		}
	})

	t.Run("rejects-missing-db-for-wordpress", func(t *testing.T) {
		root, parent := t.TempDir(), t.TempDir()
		handler := NewHandler(&fakeBackend{root: root}, "")
		body, _ := json.Marshal(map[string]any{
			"name":       "my-blog",
			"parent_dir": parent,
			"template":   "wordpress",
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/apps", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no running database service found") {
			t.Fatalf("expected 400 missing DB error, got %d: %s", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(parent, "my-blog")); !os.IsNotExist(err) {
			t.Fatalf("expected destination not to be created: %v", err)
		}
	})

	t.Run("rejects-existing-site-before-creating-dir", func(t *testing.T) {
		root, parent := t.TempDir(), t.TempDir()
		cfg := config.Default()
		cfg.Sites = []config.Site{{Name: "demo", Path: parent}}
		if err := cfg.Save(root); err != nil {
			t.Fatal(err)
		}
		handler := NewHandler(&fakeBackend{root: root}, "")
		body, _ := json.Marshal(map[string]any{
			"name":       "demo",
			"parent_dir": parent,
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/apps", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 conflict, got %d: %s", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(parent, "demo")); !os.IsNotExist(err) {
			t.Fatalf("expected destination not to be created: %v", err)
		}
	})

	t.Run("creates-app-inside-parked-parent", func(t *testing.T) {
		root, parent := t.TempDir(), t.TempDir()
		fakeInstalledPHP(t, root, "8.4")
		cfg := config.Default()
		cfg.Parked = []string{parent}
		if err := cfg.Save(root); err != nil {
			t.Fatal(err)
		}
		handler := NewHandler(&fakeBackend{root: root}, "")
		body, _ := json.Marshal(map[string]any{
			"name":       "parked-app",
			"parent_dir": parent,
			"template":   "empty",
			"php":        "8.4",
			"secured":    true,
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/apps", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/apps = %d: %s", rec.Code, rec.Body.String())
		}
		if job := finishApp(t, handler, rec); job.State != apps.StateDone {
			t.Fatalf("expected the creation to finish, got %+v", job)
		}
		updated, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		site, ok := updated.FindSite("parked-app")
		if !ok || site.Parked || site.Path != filepath.Join(parent, "parked-app") || site.PHP != "8.4" || !site.Secured {
			t.Fatalf("unexpected saved site: %+v", site)
		}
	})

	t.Run("rejects-uninstalled-php", func(t *testing.T) {
		root, parent := t.TempDir(), t.TempDir()
		handler := NewHandler(&fakeBackend{root: root}, "")
		body, _ := json.Marshal(map[string]any{
			"name":       "bad-php",
			"parent_dir": parent,
			"template":   "empty",
			"php":        "9.9",
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/apps", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "PHP 9.9 is not installed") {
			t.Fatalf("expected 400 uninstalled PHP error, got %d: %s", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(parent, "bad-php")); !os.IsNotExist(err) {
			t.Fatalf("expected destination not to be created: %v", err)
		}
	})

	t.Run("includes-created-path-on-save-failure", func(t *testing.T) {
		root, parent := t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "config.json.tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
		handler := NewHandler(&fakeBackend{root: root}, "")
		body, _ := json.Marshal(map[string]any{
			"name":       "save-fail",
			"parent_dir": parent,
			"template":   "empty",
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/apps", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		target := filepath.Join(parent, "save-fail")
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/apps = %d: %s", rec.Code, rec.Body.String())
		}
		if job := finishApp(t, handler, rec); job.State != apps.StateFailed || !strings.Contains(job.Error, "project created at "+target) {
			t.Fatalf("expected a failed creation naming %s, got %+v", target, job)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("expected created project directory to remain on disk: %v", err)
		}
	})
}

// A creation is cancelled through the client, as the CLI does on Ctrl+C: the cancellation is no
// failure, and the creation ends as cancelled with nothing left of the project.
func TestCancelAppThroughTheClient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Laravel CLI is a shell script")
	}
	root, parent := t.TempDir(), t.TempDir()
	cli := filepath.Join(rust.Dir(root, rust.CLI), "1.0.0")
	if err := os.MkdirAll(cli, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cli, rust.CLITool), []byte("#!/bin/sh\nmkdir \"$2\" && exec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A socket's path is short.
	dir, err := os.MkdirTemp("", "flk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(NewHandler(&fakeBackend{root: root}, ""))
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	client, ctx := NewClient(socket, root), context.Background()
	job, err := client.CreateApp(ctx, AppCreate{Name: "gone", ParentDir: parent})
	if err != nil || job.State != apps.StateRunning {
		t.Fatalf("CreateApp = %+v, %v", job, err)
	}
	if err := client.CancelApp(ctx, job.Name); err != nil {
		t.Fatalf("CancelApp: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); job.State == apps.StateRunning; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the cancelled creation didn't end")
		}
		if job, err = client.AppJob(ctx, job.Name); err != nil {
			t.Fatal(err)
		}
	}
	if job.State != apps.StateFailed || job.Error != "cancelled" {
		t.Fatalf("expected a cancelled creation, got %+v", job)
	}
	if _, err := os.Stat(filepath.Join(parent, "gone")); !os.IsNotExist(err) {
		t.Fatalf("expected the project to be removed, got %v", err)
	}
	if err := client.CancelApp(ctx, job.Name); err == nil {
		t.Fatal("expected cancelling a creation that ended to be refused")
	}
}
