package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// shortDir is a temp dir with a short path: a socket's path is limited.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "flk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// serveTCP starts the handler on a loopback TCP listener, like the daemon's second
// API listener, and returns its URL.
func serveTCP(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	return "http://" + listener.Addr().String()
}

// serveUnix starts the handler on a unix socket and returns the socket path.
func serveUnix(t *testing.T, handler http.Handler) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	return socket
}

func TestReadInfoRoundTrip(t *testing.T) {
	root := t.TempDir()
	token, err := WriteInfo(root, "http://127.0.0.1:53531")
	if err != nil {
		t.Fatal(err)
	}
	info, err := ReadInfo(root)
	if err != nil {
		t.Fatal(err)
	}
	if info.URL != "http://127.0.0.1:53531" || info.Token != token {
		t.Fatalf("ReadInfo = %+v, want the URL and token WriteInfo wrote", info)
	}
	if _, err := ReadInfo(t.TempDir()); err == nil {
		t.Fatal("ReadInfo without api.json: want an error")
	}
}

// publishInfo writes api.json for root, as a starting daemon does.
func publishInfo(t *testing.T, root, url, token string) {
	t.Helper()
	data, err := json.Marshal(Info{URL: url, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(InfoFile(root), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// serveTCPRestartable is serveTCP with a stop function, for tests that restart
// the daemon.
func serveTCPRestartable(t *testing.T, handler http.Handler) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Close() })
	return "http://" + listener.Addr().String(), func() { server.Close() }
}

// A packaged (MSIX) process cannot dial the socket, so the client must reach the
// daemon over the loopback TCP listener api.json publishes, with its token.
func TestClientReachesTheDaemonOverTCP(t *testing.T) {
	root := t.TempDir()
	backend := &fakeBackend{root: root}

	const token = "test-token"
	url := serveTCP(t, NewHandler(backend, token))
	publishInfo(t, root, url, token)

	socket := filepath.Join(shortDir(t), "missing.sock")
	client := NewClient(socket, root)
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Status over the TCP fallback: %v", err)
	}
}

// While the socket answers it stays the route: the TCP address in api.json is only
// dialled after a socket dial error.
func TestClientPrefersTheSocket(t *testing.T) {
	root := t.TempDir()
	backend := &fakeBackend{root: root}
	socket := serveUnix(t, NewHandler(backend, ""))

	// api.json points at a port nothing serves: any TCP attempt would fail.
	if _, err := WriteInfo(root, "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	client := NewClient(socket, root)
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Status over the socket: %v", err)
	}
}

// Without api.json the client is a plain socket client, so a daemon that is not
// running still reports as not running.
func TestClientWithoutInfo(t *testing.T) {
	root := t.TempDir()
	socket := filepath.Join(shortDir(t), "missing.sock")
	client := NewClient(socket, root)
	if _, err := client.Status(context.Background()); !errors.Is(err, ErrDaemonNotRunning) {
		t.Fatalf("Status = %v, want ErrDaemonNotRunning", err)
	}
}

// A client created before the daemon first publishes api.json (the MCP server
// starts with the editor, the daemon later) picks the file up when it appears.
func TestClientPicksUpInfoPublishedAfterStart(t *testing.T) {
	root := t.TempDir()
	backend := &fakeBackend{root: root}
	socket := filepath.Join(shortDir(t), "missing.sock")
	client := NewClient(socket, root)
	if _, err := client.Status(context.Background()); !errors.Is(err, ErrDaemonNotRunning) {
		t.Fatalf("Status before api.json = %v, want ErrDaemonNotRunning", err)
	}

	url := serveTCP(t, NewHandler(backend, "token"))
	publishInfo(t, root, url, "token")
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Status after api.json appeared: %v", err)
	}
}

// A restart replaces api.json wholesale: new port, new token. A long-lived
// client fails the request that discovers the stale endpoint - it is not
// replayed - but that failure refreshes the snapshot, so the next request
// reaches the new daemon.
func TestClientRefreshesFallbackAfterRestart(t *testing.T) {
	root := t.TempDir()
	backend := &fakeBackend{root: root}

	url, stop := serveTCPRestartable(t, NewHandler(backend, "token-1"))
	publishInfo(t, root, url, "token-1")

	socket := filepath.Join(shortDir(t), "missing.sock")
	client := NewClient(socket, root)
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Status before the restart: %v", err)
	}

	stop()
	url = serveTCP(t, NewHandler(backend, "token-2"))
	publishInfo(t, root, url, "token-2")

	if _, err := client.Status(context.Background()); !errors.Is(err, ErrDaemonNotRunning) {
		t.Fatalf("first Status after the restart = %v, want ErrDaemonNotRunning (stale endpoint)", err)
	}
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("second Status after the restart: %v", err)
	}
}

// A restart on the same port still replaces the token: the daemon answers but
// rejects the stale one, and the client picks the new token up for the next
// request.
func TestClientRefreshesTokenAfterRestart(t *testing.T) {
	root := t.TempDir()
	backend := &fakeBackend{root: root}

	var token atomic.Value
	token.Store("token-1")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token.Load().(string) {
			writeError(w, http.StatusUnauthorized, errors.New("missing or invalid token"))
			return
		}
		NewHandler(backend, "").ServeHTTP(w, r)
	})
	url := serveTCP(t, handler)
	publishInfo(t, root, url, "token-1")

	socket := filepath.Join(shortDir(t), "missing.sock")
	client := NewClient(socket, root)
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Status before the restart: %v", err)
	}

	token.Store("token-2")
	publishInfo(t, root, url, "token-2")

	if _, err := client.Status(context.Background()); err == nil {
		t.Fatal("first Status after the restart: want an error (stale token)")
	}
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("second Status after the restart: %v", err)
	}
}

// A mutation that fails against a stale endpoint must not be replayed against
// the new endpoint once the snapshot refreshes: it may already have landed.
func TestClientDoesNotReplayMutationsAfterRestart(t *testing.T) {
	root := t.TempDir()
	backend := &fakeBackend{root: root}

	url, stop := serveTCPRestartable(t, NewHandler(backend, "token-1"))
	publishInfo(t, root, url, "token-1")

	socket := filepath.Join(shortDir(t), "missing.sock")
	client := NewClient(socket, root)

	var posts atomic.Int32
	counting := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		NewHandler(backend, "token-2").ServeHTTP(w, r)
	})
	url = serveTCP(t, counting)
	stop()
	publishInfo(t, root, url, "token-2")

	if _, err := client.UpdateSettings(context.Background(), Settings{}); err == nil {
		t.Fatal("UpdateSettings against the stale endpoint: want an error")
	}
	if n := posts.Load(); n != 0 {
		t.Fatalf("the new daemon received %d replayed mutations, want 0", n)
	}
	if _, err := client.Status(context.Background()); err != nil {
		t.Fatalf("Status after the refresh: %v", err)
	}
}
