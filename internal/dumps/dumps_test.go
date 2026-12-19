package dumps

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"flock/internal/supervisor"
)

func TestExtractIsIdempotent(t *testing.T) {
	root := t.TempDir()
	dir, err := Extract(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "vendor", "autoload.php")); err != nil {
		t.Fatal("vendor not extracted")
	}

	marker := filepath.Join(dir, "server.php")
	before, _ := os.Stat(marker)
	if _, err := Extract(root); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(marker)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged server must not be rewritten")
	}
}

func TestListTrimsAndOrdersNewestFirst(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(File(root)), 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < MaxEntries+5; i++ {
		fmt.Fprintf(&b, `{"id":"%d","time":"2026-10-13T12:00:00.000+00:00","text":"t%d","html":""}`+"\n", i, i)
	}
	if err := os.WriteFile(File(root), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := List(root)
	if err != nil || len(entries) != MaxEntries || entries[0].ID != fmt.Sprint(MaxEntries+4) {
		t.Fatalf("got %d entries, first %+v, err %v", len(entries), entries[0], err)
	}
	if Count(root) != MaxEntries {
		t.Fatalf("count %d", Count(root))
	}

	if err := Clear(root); err != nil || Count(root) != 0 {
		t.Fatal("clear failed")
	}
}

// TestServerReceivesDumps needs a native PHP binary given in FLOCK_TEST_PHP.
func TestServerReceivesDumps(t *testing.T) {
	// PATH's php may be a wrapper around a container that cannot see this machine's
	// temp dirs or ports, so the test only runs against an explicitly given native PHP.
	php := os.Getenv("FLOCK_TEST_PHP")
	if php == "" {
		t.Skip("set FLOCK_TEST_PHP to a native PHP >= 8.4 binary")
	}

	root := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	spec, err := Spec(root, php, port)
	if err != nil {
		t.Fatal(err)
	}
	sup := supervisor.New()
	sup.Ensure(spec)
	defer sup.StopAll()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dump server did not start")
		}
	}

	// A client using the bundled VarDumper, exactly like an app with VAR_DUMPER_FORMAT=server.
	dir := filepath.Join(root, "tools", "dump-server")
	client := exec.Command(php, "-n", "-r", `require $argv[1]."/vendor/autoload.php"; dump(["flock" => true]);`, dir)
	client.Env = append(os.Environ(), Env(port)...)
	if out, err := client.CombinedOutput(); err != nil {
		t.Fatalf("client: %v %s", err, out)
	}

	for deadline := time.Now().Add(5 * time.Second); Count(root) == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("dump not received")
		}
	}
	entries, _ := List(root)
	if !strings.Contains(entries[0].Text, `"flock" => true`) || entries[0].Source == nil || !strings.Contains(entries[0].HTML, "sf-dump") || entries[0].Group == "" {
		t.Fatalf("unexpected entry: %+v", entries[0])
	}
	if strings.Contains(entries[0].HTML, "<style") {
		t.Fatal("entries must not repeat the dumper header")
	}
	if header, err := Header(root); err != nil || !strings.Contains(header, "Sfdump") {
		t.Fatalf("header missing: %v", err)
	}
}

func TestTrimFileKeepsAppendsThatLandedAfterTheSnapshot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(File(root)), 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < MaxEntries+5; i++ {
		fmt.Fprintf(&b, `{"id":"%d","time":"2026-10-13T12:00:00.000+00:00","text":"t%d","html":""}`+"\n", i, i)
	}
	if err := os.WriteFile(File(root), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	// The snapshot List would have read, before another writer appends.
	snapshot, err := os.ReadFile(File(root))
	if err != nil {
		t.Fatal(err)
	}
	// A dump lands after the snapshot was taken, as the PHP dump server or
	// the daemon's agent path can do while List is trimming.
	if err := Append(root, Entry{ID: "late-1", Text: "appended during trim"}); err != nil {
		t.Fatal(err)
	}

	lines, err := trimFile(root, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != MaxEntries {
		t.Fatalf("trimmed to %d lines, want %d", len(lines), MaxEntries)
	}
	data, err := os.ReadFile(File(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"id":"late-1"`) {
		t.Fatal("dump appended after the snapshot was lost by the trim")
	}
	if n := strings.Count(string(data), "\n"); n != MaxEntries {
		t.Fatalf("file holds %d lines, want %d", n, MaxEntries)
	}
}

func TestListKeepsConcurrentAppends(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(File(root)), 0o700); err != nil {
		t.Fatal(err)
	}
	fat := strings.Repeat("x", 8192)
	var b strings.Builder
	for i := 0; i < MaxEntries+50; i++ {
		fmt.Fprintf(&b, `{"id":"seed-%d","time":"2026-10-13T12:00:00.000+00:00","text":"%s","html":""}`+"\n", i, fat)
	}
	if err := os.WriteFile(File(root), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	const appends = 100
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < appends; i++ {
			_ = Append(root, Entry{ID: fmt.Sprintf("late-%d", i), Text: fat})
		}
	}()
	for i := 0; i < 10; i++ {
		if _, err := List(root); err != nil {
			t.Fatal(err)
		}
	}
	<-done
	if _, err := List(root); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(File(root))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < appends; i++ {
		if !strings.Contains(string(data), fmt.Sprintf(`"id":"late-%d"`, i)) {
			t.Fatalf("dump late-%d was lost", i)
		}
	}
}
