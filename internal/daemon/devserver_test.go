package daemon

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"flock/internal/api"
	"flock/internal/catalog"
	"flock/internal/config"
	"flock/internal/sitetype"
)

// fakeNpm puts an npm into Flock's bin folder (first on the dev server's PATH) that logs its
// arguments and runs the test binary in mode (see testCommand).
func fakeNpm(t *testing.T, root, mode string) {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		script := "@echo npm %*\r\n@\"" + os.Args[0] + "\" " + mode + "\r\n"
		if err := os.WriteFile(filepath.Join(bin, "npm.cmd"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return
	}
	script := "#!/bin/sh\necho npm \"$@\"\nexec \"" + os.Args[0] + "\" " + mode + "\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeBun stands in for the Bun executable on PATH, logging its command before starting the test server.
func fakeBun(t *testing.T, bin, mode string) {
	t.Helper()
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	name, script := "bun", "#!/bin/sh\necho bun \"$@\"\nexec \""+os.Args[0]+"\" "+mode+"\n"
	if runtime.GOOS == "windows" {
		name, script = "bun.cmd", "@echo bun %*\r\n@\""+os.Args[0]+"\" "+mode+"\r\n"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeLaravel installs a Laravel CLI and a Rust toolchain as Flock does, and puts the laravel shim
// into Flock's bin folder (first on the dev server's PATH): it logs its arguments and runs the
// test server on the port a Laravel for Rust app is told (SERVER_PORT).
func fakeLaravel(t *testing.T, root string) {
	t.Helper()
	exe := ""
	name, script := "laravel", "#!/bin/sh\necho laravel \"$@\" for $APP_URL\nPORT=$SERVER_PORT exec \""+os.Args[0]+"\" flock-test-server\n"
	if runtime.GOOS == "windows" {
		exe, name = ".exe", "laravel.cmd"
		script = "@echo laravel %* for %APP_URL%\r\n@set PORT=%SERVER_PORT%\r\n@\"" + os.Args[0] + "\" flock-test-server\r\n"
	}
	// The build Flock runs before laravel dev: a cargo that compiles one crate.
	cargo, build := "cargo", "#!/bin/sh\necho \"   Compiling app v0.1.0\"\n"
	if runtime.GOOS == "windows" {
		cargo, build = "cargo.cmd", "@echo    Compiling app v0.1.0\r\n"
	}
	for path, content := range map[string]string{
		filepath.Join(root, "bin", cargo):                          build,
		filepath.Join(root, "bin", name):                           script,
		filepath.Join(root, "laravel-cli", "0.3.0", "laravel"+exe): "",
		filepath.Join(root, "rust", "1.100.1", "bin", "cargo"+exe): "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// rustApp is a parked folder with a Laravel for Rust app in it.
func rustApp(t *testing.T, c *config.Config) {
	t.Helper()
	parked := t.TempDir()
	if err := os.Mkdir(filepath.Join(parked, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(parked, "app", "Cargo.toml"), "[dependencies]\nlaravel-rust = { version = \"0.1\" }\n")
	writeFile(t, filepath.Join(parked, "app", "package.json"), `{"scripts": {"dev": "concurrently"}}`)
	c.Parked = []string{parked}
}

// fakeGo installs a Go toolchain as Flock does, and puts a go into Flock's bin folder that lists
// three packages and compiles one, for the build Flock runs before laravel dev.
func fakeGo(t *testing.T, root string) {
	t.Helper()
	exe, name, script := "", "go", "#!/bin/sh\nif [ \"$1\" = list ]; then echo fmt; echo go.laravel.com; fi\necho app\n"
	if runtime.GOOS == "windows" {
		exe, name, script = ".exe", "go.cmd", "@if \"%1\"==\"list\" (echo fmt& echo go.laravel.com)\r\n@echo app\r\n"
	}
	for path, content := range map[string]string{
		filepath.Join(root, "bin", name):                     script,
		filepath.Join(root, "go", "1.27.3", "bin", "go"+exe): "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// goApp is a parked folder with a Laravel for Go app in it.
func goApp(t *testing.T, c *config.Config) {
	t.Helper()
	parked := t.TempDir()
	if err := os.Mkdir(filepath.Join(parked, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(parked, "app", "go.mod"), "module app\n\ngo 1.27\n\nrequire go.laravel.com v0.1.0\n")
	writeFile(t, filepath.Join(parked, "app", "package.json"), `{"scripts": {"dev": "concurrently"}}`)
	c.Parked = []string{parked}
}

// nodeApp is a parked folder with a Node.js app in it.
func nodeApp(t *testing.T, c *config.Config) {
	t.Helper()
	parked := t.TempDir()
	if err := os.Mkdir(filepath.Join(parked, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(parked, "app", "package.json"), `{"scripts": {"dev": "vite"}}`)
	c.Parked = []string{parked}
}

func siteStatus(t *testing.T, client *api.Client, name string) api.SiteStatus {
	t.Helper()
	st, err := client.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(st.SiteTypes) != len(sitetype.All()) || st.SiteTypes[0] != (api.SiteType{Key: "php", Name: "PHP"}) || !st.SiteTypes[1].DevServer {
		t.Fatalf("site types: %+v", st.SiteTypes)
	}
	for _, s := range st.Sites {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no site %s", name)
	return api.SiteStatus{}
}

func getPage(t *testing.T, cfg *config.Config, host string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(cfg.Ports.HTTP)+"/", nil)
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("X-Flock-Page"), string(body)
}

func TestARustSiteRunsLaravelDevOnItsFirstRequest(t *testing.T) {
	root, cfg := testRoot(t, func(c *config.Config) { rustApp(t, c) })
	client := startDaemon(t, root)

	// Without Rust and the Laravel CLI, Flock installs them (here there is nothing to install
	// from), and the site says so.
	if s := siteStatus(t, client, "app"); s.Type != config.TypeRust || s.DevServer == nil || !strings.Contains(s.DevServer.Problem, "Rust and the Laravel CLI") {
		t.Fatalf("without laravel: %+v %+v", s, s.DevServer)
	}
	fakeLaravel(t, root)
	if _, err := client.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := siteStatus(t, client, "app")
	if s.DevServer.Problem != "" || s.DevServer.State != api.DevSleeping || s.DevServer.Log != "rust-app" || s.DevServer.Command != "laravel dev" || s.PHP != "" {
		t.Fatalf("before the first request: %+v %+v", s, s.DevServer)
	}

	if code, page, _ := getPage(t, cfg, "app.test"); code != http.StatusServiceUnavailable || page != "node-starting" {
		t.Fatalf("first request: %d %q", code, page)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, _, body := getPage(t, cfg, "app.test")
		if code == http.StatusOK && body == "dev server for app.test" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the dev server didn't answer: %d\n%s\nlog:\n%s", code, body, readLog(t, root, "rust-app"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	// It is built first, then told its address and the URL it is served at.
	log := readLog(t, root, "rust-app")
	begin, built, start := strings.Index(log, sitetype.BuildMarker), strings.Index(log, "Compiling app v0.1.0"), strings.Index(log, sitetype.StartMarker)
	if !strings.Contains(log, "laravel dev for http://app.test") || begin < 0 || built < begin || start < built {
		t.Fatalf("log:\n%s", log)
	}
	if s := siteStatus(t, client, "app"); s.DevServer.State != api.DevRunning {
		t.Fatalf("after it answered: %+v", s.DevServer)
	}

	// Stopped, it sleeps until the next request.
	if _, err := client.StopSite(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	if s := siteStatus(t, client, "app"); s.DevServer.State != api.DevSleeping {
		t.Fatalf("after stopping: %+v", s.DevServer)
	}
}

func TestAGoSiteRunsLaravelDevOnItsFirstRequest(t *testing.T) {
	root, cfg := testRoot(t, func(c *config.Config) { goApp(t, c) })
	client := startDaemon(t, root)

	// Without the Laravel CLI, Flock installs it and Go (here there is nothing to install from),
	// and the site says so.
	if s := siteStatus(t, client, "app"); s.Type != config.TypeGo || s.TypeName != "Go" || s.DevServer == nil || !s.DevServer.Builds || !strings.Contains(s.DevServer.Problem, "Go and the Laravel CLI") ||
		!strings.Contains(s.DevServer.Problem, "flock go install") {
		t.Fatalf("without laravel: %+v %+v", s, s.DevServer)
	}
	fakeLaravel(t, root)
	fakeGo(t, root)
	if _, err := client.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := siteStatus(t, client, "app")
	if s.DevServer.Problem != "" || s.DevServer.State != api.DevSleeping || s.DevServer.Log != "go-app" || s.DevServer.Command != "laravel dev" || s.PHP != "" {
		t.Fatalf("before the first request: %+v %+v", s, s.DevServer)
	}

	if code, page, _ := getPage(t, cfg, "app.test"); code != http.StatusServiceUnavailable || page != "node-starting" {
		t.Fatalf("first request: %d %q", code, page)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, _, body := getPage(t, cfg, "app.test")
		if code == http.StatusOK && body == "dev server for app.test" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the dev server didn't answer: %d\n%s\nlog:\n%s", code, body, readLog(t, root, "go-app"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Its packages are counted and it is built, then told its address and the URL it is served at.
	log := readLog(t, root, "go-app")
	counting, begin, start := strings.Index(log, "Flock: counting the packages"), strings.Index(log, sitetype.BuildMarker), strings.Index(log, sitetype.StartMarker)
	if !strings.Contains(log, "laravel dev for http://app.test") || counting < 0 || begin < counting || start < begin || strings.Contains(log, "Flock: the build failed") {
		t.Fatalf("log:\n%s", log)
	}
	if p := sitetype.Of(config.TypeGo).(sitetype.Builder).BuildProgress([]byte(log[:start]), ""); p.Count != 1 || p.Total != 3 {
		t.Fatalf("the build compiled %d of %d packages\nlog:\n%s", p.Count, p.Total, log)
	}
	if s := siteStatus(t, client, "app"); s.DevServer.State != api.DevRunning {
		t.Fatalf("after it answered: %+v", s.DevServer)
	}
}

func TestANodeSiteStartsOnItsFirstRequest(t *testing.T) {
	root, cfg := testRoot(t, func(c *config.Config) { nodeApp(t, c) })
	fakeNpm(t, root, "flock-test-server")
	client := startDaemon(t, root)

	s := siteStatus(t, client, "app")
	if s.Type != config.TypeNode || s.TypeName != "Node.js" || s.DevServer == nil || s.DevServer.State != api.DevSleeping || s.DevServer.Log != "node-app" || s.DevServer.Builds {
		t.Fatalf("before the first request: %+v %+v", s, s.DevServer)
	}
	port := s.DevServer.Port
	if port < firstDevPort || port >= firstDevPort+devPorts || s.DevServer.Command != "npm run dev -- --port "+strconv.Itoa(port) {
		t.Fatalf("port %d, command %q", port, s.DevServer.Command)
	}

	// The first request starts the dev server and gets the page that waits for it.
	code, page, body := getPage(t, cfg, "app.test")
	if code != http.StatusServiceUnavailable || page != "node-starting" || !strings.Contains(body, "Starting the dev server") {
		t.Fatalf("first request: %d %q\n%s", code, page, body)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		code, _, body = getPage(t, cfg, "app.test")
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the dev server didn't answer: %d\n%s\nlog:\n%s", code, body, readLog(t, root, "node-app"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if body != "dev server for app.test" {
		t.Fatalf("got %q", body)
	}
	if s := siteStatus(t, client, "app"); s.DevServer.State != api.DevRunning || s.DevServer.Port != port {
		t.Fatalf("after it answered: %+v", s.DevServer)
	}
	if log := readLog(t, root, "node-app"); !strings.Contains(log, "npm run dev -- --port "+strconv.Itoa(port)) {
		t.Fatalf("npm didn't get the port:\n%s", log)
	}
}

func TestABunSiteStartsWithBunOnItsFirstRequest(t *testing.T) {
	root, cfg := testRoot(t, func(c *config.Config) {
		nodeApp(t, c)
		c.Services.SetExtra("bun", config.Extra{Version: "1.3.0"})
		writeFile(t, filepath.Join(c.Parked[0], "app", "bun.lock"), "")
	})
	fakeBun(t, catalog.Dir(root, "bun", "1.3.0"), "flock-test-server")
	client := startDaemon(t, root)

	s := siteStatus(t, client, "app")
	if s.DevServer == nil {
		t.Fatalf("Bun site has no dev server: %+v", s)
	}
	wantCommand := "bun run --bun dev --port " + strconv.Itoa(s.DevServer.Port)
	if s.Type != config.TypeNode || s.DevServer.Command != wantCommand || s.DevServer.Problem != "" {
		t.Fatalf("Bun site command: %+v", s.DevServer)
	}

	code, page, body := getPage(t, cfg, "app.test")
	if code != http.StatusServiceUnavailable || page != "node-starting" || !strings.Contains(body, "Starting the dev server") {
		t.Fatalf("first request: %d %q\n%s", code, page, body)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, _, body = getPage(t, cfg, "app.test")
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Bun dev server didn't answer: %d\n%s\nlog:\n%s", code, body, readLog(t, root, "node-app"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if body != "dev server for app.test" {
		t.Fatalf("got %q", body)
	}
	if log := readLog(t, root, "node-app"); !strings.Contains(log, wantCommand) {
		t.Fatalf("Bun didn't get the dev script and port:\n%s", log)
	}
}

func TestANodeSiteWhoseDevServerExitsSaysWhy(t *testing.T) {
	root, cfg := testRoot(t, func(c *config.Config) { nodeApp(t, c) })
	fakeNpm(t, root, "flock-test-exit")
	client := startDaemon(t, root)

	getPage(t, cfg, "app.test")
	deadline := time.Now().Add(20 * time.Second)
	for {
		s := siteStatus(t, client, "app")
		if s.DevServer.State == api.DevFailed {
			// No node_modules: that's what to fix first.
			if !strings.Contains(s.DevServer.Problem, "npm install") {
				t.Fatalf("problem: %q", s.DevServer.Problem)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not failed: %+v", s.DevServer)
		}
		time.Sleep(100 * time.Millisecond)
	}

	code, page, body := getPage(t, cfg, "app.test")
	if code != http.StatusServiceUnavailable || page != "node-failed" || !strings.Contains(body, "Cannot find module") || !strings.Contains(body, `data-page="node-failed"`) {
		t.Fatalf("the page doesn't say why: %d %q\n%s", code, page, body)
	}
}

func TestRestartWakesANodeSite(t *testing.T) {
	root, _ := testRoot(t, func(c *config.Config) { nodeApp(t, c) })
	fakeNpm(t, root, "flock-test-server")
	client := startDaemon(t, root)

	if _, err := client.RestartSite(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for siteStatus(t, client, "app").DevServer.State != api.DevRunning {
		if time.Now().After(deadline) {
			t.Fatalf("not running: %+v\n%s", siteStatus(t, client, "app").DevServer, readLog(t, root, "node-app"))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// quickSleep makes dev servers sleep after idle instead of 30 minutes, for the daemons started
// after it.
func quickSleep(t *testing.T, idle time.Duration) {
	t.Helper()
	oldIdle, oldCheck := devIdle, devSleepCheck
	devIdle, devSleepCheck = idle, 50*time.Millisecond
	t.Cleanup(func() { devIdle, devSleepCheck = oldIdle, oldCheck })
}

// waitNode waits until the site's dev server is in state.
func waitNode(t *testing.T, client *api.Client, root, state string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for siteStatus(t, client, "app").DevServer.State != state {
		if time.Now().After(deadline) {
			t.Fatalf("not %s: %+v\n%s", state, siteStatus(t, client, "app").DevServer, readLog(t, root, "node-app"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAnIdleNodeSiteGoesToSleepAndWakesAgain(t *testing.T) {
	quickSleep(t, 2*time.Second)
	root, cfg := testRoot(t, func(c *config.Config) { nodeApp(t, c) })
	fakeNpm(t, root, "flock-test-server")
	client := startDaemon(t, root)

	getPage(t, cfg, "app.test")
	waitNode(t, client, root, api.DevRunning)
	port := siteStatus(t, client, "app").DevServer.Port

	waitNode(t, client, root, api.DevSleeping)
	if answers("http://localhost:" + strconv.Itoa(port)) {
		t.Fatal("the sleeping dev server still holds its port")
	}

	// The next request wakes it.
	if code, page, _ := getPage(t, cfg, "app.test"); page != "node-starting" {
		t.Fatalf("waking: %d %q", code, page)
	}
	waitNode(t, client, root, api.DevRunning)
}

func TestAnOpenHotReloadConnectionKeepsANodeSiteAwake(t *testing.T) {
	quickSleep(t, 2*time.Second)
	root, cfg := testRoot(t, func(c *config.Config) { nodeApp(t, c) })
	fakeNpm(t, root, "flock-test-server")
	client := startDaemon(t, root)

	getPage(t, cfg, "app.test")
	waitNode(t, client, root, api.DevRunning)

	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(cfg.Ports.HTTP), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(conn, "GET /@vite/client HTTP/1.1\r\nHost: app.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if resp, err := http.ReadResponse(bufio.NewReader(conn), nil); err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %+v", err, resp)
	}

	// Several idle periods pass with the tab open.
	time.Sleep(5 * time.Second)
	if s := siteStatus(t, client, "app").DevServer.State; s != api.DevRunning {
		t.Fatalf("slept with a hot-reload connection open: %s", s)
	}

	conn.Close()
	waitNode(t, client, root, api.DevSleeping)
}

func TestStoppingANodeSitePutsItToSleep(t *testing.T) {
	root, cfg := testRoot(t, func(c *config.Config) { nodeApp(t, c) })
	fakeNpm(t, root, "flock-test-server")
	client := startDaemon(t, root)

	getPage(t, cfg, "app.test")
	waitNode(t, client, root, api.DevRunning)
	port := siteStatus(t, client, "app").DevServer.Port

	if _, err := client.StopSite(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	if s := siteStatus(t, client, "app").DevServer.State; s != api.DevSleeping || answers("http://localhost:"+strconv.Itoa(port)) {
		t.Fatalf("after the stop: %s", s)
	}
	if _, err := client.StopSite(context.Background(), "missing"); err == nil {
		t.Fatal("stopped a site that doesn't exist")
	}
}

func TestANodeSitesWorktreeRunsADevServerOfItsOwn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	parked := t.TempDir()
	repo := filepath.Join(parked, "app")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=Flock", "-c", "user.email=flock@example.test"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	writeFile(t, filepath.Join(repo, "package.json"), `{"scripts": {"dev": "vite"}}`)
	git("add", ".")
	git("commit", "-q", "-m", "init")
	// Made before Flock looked for worktrees: served, not set up (no npm install).
	git("worktree", "add", "-q", "-b", "feature", filepath.Join(parked, "app-feature"))

	root, cfg := testRoot(t, func(c *config.Config) { c.Parked = []string{parked} })
	fakeNpm(t, root, "flock-test-server")
	client := startDaemon(t, root)

	wt := siteStatus(t, client, "feature.app")
	parent := siteStatus(t, client, "app")
	if wt.Type != config.TypeNode || wt.DevServer == nil || wt.DevServer.Port == parent.DevServer.Port || wt.DevServer.Log != "node-feature.app" {
		t.Fatalf("worktree %+v %+v, site %+v", wt, wt.DevServer, parent.DevServer)
	}

	getPage(t, cfg, "feature.app.test")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if code, _, body := getPage(t, cfg, "feature.app.test"); code == http.StatusOK {
			if body != "dev server for feature.app.test" {
				t.Fatalf("got %q", body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the worktree's dev server didn't answer:\n%s", readLog(t, root, "node-feature.app"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Only the worktree's dev server runs: the site's own sleeps until it's visited.
	if s := siteStatus(t, client, "app").DevServer.State; s != api.DevSleeping {
		t.Fatalf("the site's dev server: %s", s)
	}
}

func TestNextJSListensOnLoopbackAndANewNodeVersionRestarts(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "package.json"), `{"scripts": {"dev": "next dev --turbopack"}}`)
	d := &daemon{root: t.TempDir(), restarts: map[string]int{}}
	cfg := config.Default()
	site := config.Site{Name: "web", Path: dir, Type: config.TypeNode}
	dev, _ := sitetype.Dev(site.Kind())
	spec, _ := d.devSpec(cfg, site, dev, 22001, "22", "http://web.test")
	if !strings.HasSuffix(spec.Shell, "--port 22001 --hostname 127.0.0.1") {
		t.Errorf("next dev isn't bound to loopback: %q", spec.Shell)
	}
	if other, _ := d.devSpec(cfg, site, dev, 22001, "24", "http://web.test"); reflect.DeepEqual(spec.Env, other.Env) {
		t.Error("another Node.js version gives the same spec, so the server wouldn't restart")
	}
	// Only the site's own domain: Vite before 8 takes the variable as one name.
	if !slices.Contains(spec.Env, "__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS=.web.test") {
		t.Errorf("env: %v", spec.Env)
	}
}

func TestPreferredNodePortsAreStableAndInRange(t *testing.T) {
	for _, name := range []string{"app", "shop", "feature-x.shop"} {
		p := preferredDevPort(name)
		if p != preferredDevPort(name) || p < firstDevPort || p >= firstDevPort+devPorts {
			t.Fatalf("%s: %d", name, p)
		}
	}
}
