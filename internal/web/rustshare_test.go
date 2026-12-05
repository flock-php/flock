package web

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rustShare runs the embedded Caddy with a Laravel for Rust app's share in front of a stand-in for
// the app's server, while Vite's dev server "runs" (public/hot) and a build exists. It returns a
// function that requests a path of the share.
func rustShare(t *testing.T, debug bool) (string, func(path string, header map[string]string) (int, http.Header, string)) {
	t.Helper()
	dir, err := os.MkdirTemp("", "flock-rust-share-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	public := filepath.Join(dir, "app", "public")
	for name, content := range map[string]string{
		"hot":                       "http://localhost:5173",
		"build/manifest.json":       `{"resources/js/app.tsx": {"file": "assets/app-1a2b.js", "css": ["assets/app-3c4d.css"]}}`,
		"build/assets/app-1a2b.js":  "",
		"build/assets/app-3c4d.css": "",
	} {
		path := filepath.Join(public, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				// What the framework's vite() and vite_react_refresh() render while Vite runs.
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<html><head><script type="module">
import RefreshRuntime from 'http://localhost:5173/@react-refresh'
RefreshRuntime.injectIntoGlobalHook(window)
</script>
<script type="module" src="http://localhost:5173/@vite/client"></script>
<script type="module" src="http://localhost:5173/resources/js/app.tsx"></script></head><body>host=%s encoding=%s</body></html>`, r.Host, r.Header.Get("Accept-Encoding"))
			case "/broken":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `<html><body class="laravel-error debug">src/http/controllers/home.rs:12 DB_PASSWORD</body></html>`)
			case "/hinted", "/hinted-page":
				// Early Hints come before the response, whose status is the one that counts.
				w.Header().Set("Link", "</build/assets/app-3c4d.css>; rel=preload; as=style")
				w.WriteHeader(http.StatusEarlyHints)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				if r.URL.Path == "/hinted" {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `<html><body>home.rs:12 DB_PASSWORD</body></html>`)
					return
				}
				fmt.Fprint(w, `<html><head><script type="module" src="http://localhost:5173/resources/js/app.tsx"></script></head></html>`)
			case "/api/broken":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"message": "relation \"users\" does not exist", "file": "src/models/user.rs", "line": 9}`)
			case "/missing":
				http.Error(w, "the app's own 404", http.StatusNotFound)
			default:
				fmt.Fprintf(w, "path=%s", r.URL.Path)
			}
		}))
	}()

	share := Share{Port: freePort(t), Proxy: ln.Addr().String(), Domain: "app.test", Origin: "https://app.test", Dev: "app", Public: public, Debug: debug}
	cfg := Config{
		StorageDir: filepath.Join(dir, "caddy"), LogFile: filepath.Join(dir, "web.log"),
		HTTPPort: freePort(t), HTTPSPort: freePort(t), Bind: "127.0.0.1", TLD: "test", Shares: []Share{share},
	}
	if err := Apply(cfg); err != nil {
		t.Fatalf("%v\n%s", err, Caddyfile(cfg))
	}
	t.Cleanup(func() { _ = Stop() })

	client := &http.Client{Timeout: 5 * time.Second}
	return public, func(path string, header map[string]string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", share.Port, path), nil)
		req.Host = "quiet-river-lamp.trycloudflare.com"
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(data)
	}
}

func TestServesARustAppsShareThroughCaddy(t *testing.T) {
	public, get := rustShare(t, false)

	// The page gets the build in place of the Vite dev server's tags, from the app's own server.
	code, _, body := get("/", nil)
	if code != http.StatusOK || strings.Contains(body, "localhost:5173") {
		t.Fatalf("the dev server's tags are left: %d\n%s", code, body)
	}
	for _, want := range []string{`<link rel="stylesheet" href="/build/assets/app-3c4d.css">`, `src="/build/assets/app-1a2b.js"`, "host=app.test", "encoding=identity"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in\n%s", want, body)
		}
	}

	// A failure's page and JSON say nothing of the app, with the status kept.
	code, header, body := get("/broken", nil)
	if code != http.StatusInternalServerError || !strings.Contains(body, "<h1>Server Error</h1>") || strings.Contains(body, "DB_PASSWORD") || !strings.HasPrefix(header.Get("Content-Type"), "text/html") {
		t.Errorf("/broken: %d %s %q", code, header.Get("Content-Type"), body)
	}
	code, header, body = get("/api/broken", nil)
	if code != http.StatusInternalServerError || body != maskedJSON || header.Get("Content-Type") != "application/json" {
		t.Errorf("/api/broken: %d %s %q", code, header.Get("Content-Type"), body)
	}
	// Also after Early Hints, with and without Vite's dev server running.
	for _, hot := range []bool{true, false} {
		if !hot {
			if err := os.Remove(filepath.Join(public, "hot")); err != nil {
				t.Fatal(err)
			}
		}
		if code, _, body := get("/hinted", nil); code != http.StatusInternalServerError || !strings.Contains(body, "<h1>Server Error</h1>") || strings.Contains(body, "DB_PASSWORD") {
			t.Errorf("/hinted (hot %v): %d %q", hot, code, body)
		}
		if code, _, body := get("/hinted-page", nil); code != http.StatusOK || hot == strings.Contains(body, "localhost:5173") {
			t.Errorf("/hinted-page (hot %v): %d %q", hot, code, body)
		}
	}
	if err := os.WriteFile(filepath.Join(public, "hot"), []byte("http://localhost:5173"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Anything else is the app's.
	if code, _, body := get("/missing", nil); code != http.StatusNotFound || !strings.Contains(body, "the app's own 404") {
		t.Errorf("/missing: %d %q", code, body)
	}
	if code, _, body := get("/build/assets/app-1a2b.js", nil); code != http.StatusOK || body != "path=/build/assets/app-1a2b.js" {
		t.Errorf("an asset: %d %q", code, body)
	}

	// Guarded as a PHP site's share is: no dotfiles, no hot file, none of Vite's paths' tricks.
	for _, path := range []string{"/.env", "/hot", "/HOT", "/.git/config", "/build/.vite/manifest.json", "/%2eenv", "/_boost/browser-logs"} {
		if code, _, body := get(path, nil); code != http.StatusNotFound || strings.Contains(body, "path=") {
			t.Errorf("%s: %d %q", path, code, body)
		}
	}
}

func TestARustAppsShareInDebugModeShowsItsErrors(t *testing.T) {
	_, get := rustShare(t, true)

	if code, _, body := get("/broken", nil); code != http.StatusInternalServerError || !strings.Contains(body, "home.rs:12") {
		t.Errorf("/broken: %d %q", code, body)
	}
	if _, _, body := get("/", nil); strings.Contains(body, "localhost:5173") || !strings.Contains(body, "/build/assets/app-1a2b.js") {
		t.Errorf("the page isn't rewritten:\n%s", body)
	}
}
