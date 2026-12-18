package postgres

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"flock/internal/binaries/binariestest"
	"flock/internal/config"
)

// fakeMultiService also records the majors enabled next to the active one, like config.json would.
type fakeMultiService struct {
	fakeService
	extraMu    sync.Mutex
	extras     map[string]config.PGLineRun
	disableErr error
	// beforeReplace, when set, runs as ReplaceMajor starts, e.g. to stop PostgreSQL meanwhile.
	beforeReplace func()
	// replaceErr, when set, makes ReplaceMajor fail for the builds it returns an error for.
	replaceErr func(id string) error
}

func (f *fakeMultiService) EnableMajor(id string, port int) error {
	f.extraMu.Lock()
	defer f.extraMu.Unlock()
	if f.extras == nil {
		f.extras = map[string]config.PGLineRun{}
	}
	f.extras[MajorOf(id)] = config.PGLineRun{ID: id, Port: port}
	// Like the real services, enabling a major switches PostgreSQL on.
	f.mu.Lock()
	f.enabled = true
	f.mu.Unlock()
	return nil
}

func (f *fakeMultiService) ReplaceMajor(id string, port int) (bool, error) {
	if f.beforeReplace != nil {
		f.beforeReplace()
	}
	if f.replaceErr != nil {
		if err := f.replaceErr(id); err != nil {
			return false, err
		}
	}
	f.extraMu.Lock()
	defer f.extraMu.Unlock()
	f.extras[MajorOf(id)] = config.PGLineRun{ID: id, Port: port}
	_, enabled := f.Active()
	return enabled, nil
}

func (f *fakeMultiService) DisableMajor(major string) error {
	f.extraMu.Lock()
	defer f.extraMu.Unlock()
	if f.disableErr != nil {
		return f.disableErr
	}
	delete(f.extras, major)
	return nil
}

func (f *fakeMultiService) ExtraMajors() map[string]config.PGLineRun {
	f.extraMu.Lock()
	defer f.extraMu.Unlock()
	out := map[string]config.PGLineRun{}
	for k, v := range f.extras {
		out[k] = v
	}
	return out
}

func newMultiTestManager(t *testing.T) (*Manager, *fakeMultiService, *binariestest.Server) {
	t.Helper()
	m, _, srv := newTestManager(t)
	svc := &fakeMultiService{}
	m.Service = svc
	return m, svc, srv
}

func TestManagerKeepsEnabledMajorsConsistent(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	for _, major := range []string{"18", "17"} {
		if err := m.Install(ctx, major); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EnableMajor(ctx, "17", 5555); err != nil {
		t.Fatal(err)
	}
	if got := major(t, m.Versions(), "17"); !got.Running || got.RunPort != 5555 || got.Active {
		t.Fatalf("enabled: %+v", got)
	}

	// Updating the enabled major moves it to the new build on its port; the old build goes after.
	srv.Withdraw(Package, "17.6")
	srv.Publish(Package, "17.7", 1, pkg, nil)
	if err := m.Update(ctx, "17"); err != nil {
		t.Fatal(err)
	}
	if r := svc.ExtraMajors()["17"]; r.ID != "17.7-build1" || r.Port != 5555 {
		t.Fatalf("after update: %+v", r)
	}
	if m.Installer.Installed("17.6-build1") || !m.Installer.Installed("17.7-build1") {
		t.Fatal("the old build must go once the enabled major runs the new one")
	}

	// An uninstall stops nothing and removes nothing when the major can't be stopped.
	svc.disableErr = errors.New("reload failed")
	if err := m.Uninstall(ctx, "18", false); err == nil {
		t.Fatal("want the stop error")
	}
	if !m.Installer.Installed("18.6-build1") || svc.current() != "18.6-build1" {
		t.Fatalf("uninstall went ahead: %+v", svc.applied)
	}
	svc.disableErr = nil

	// When the active major goes, the enabled one takes over and no longer runs next to it.
	if err := m.Uninstall(ctx, "18", false); err != nil {
		t.Fatal(err)
	}
	if svc.current() != "17.7-build1" {
		t.Fatalf("active: %q", svc.current())
	}
	if _, ok := svc.ExtraMajors()["17"]; ok {
		t.Fatal("the new active major is still enabled next to itself")
	}
}

func TestManagerActivateFailsWhenEnabledMajorDoesNotStop(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	for _, major := range []string{"18", "17"} {
		if err := m.Install(ctx, major); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EnableMajor(ctx, "17", 5555); err != nil {
		t.Fatal(err)
	}
	svc.disableErr = errors.New("reload failed")
	if err := m.Activate(ctx, "17"); err == nil || svc.current() != "18.6-build1" {
		t.Fatalf("activate: %v, active %q", err, svc.current())
	}
}

func TestExtraPort(t *testing.T) {
	cfg := config.Default()
	cfg.Services.Postgres = "18.6-build1"
	cfg.Services.SetPGLine("16", config.PGLineRun{ID: "16.9-build1", Port: 5440})

	if p, err := ExtraPort(cfg, "17", 0); err != nil || p <= cfg.Ports.Postgres || p == 5440 {
		t.Fatalf("suggested: %d %v", p, err)
	}
	if _, err := ExtraPort(cfg, "17", 80); !errors.Is(err, ErrInvalidPort) {
		t.Fatalf("out of range: %v", err)
	}
	if _, err := ExtraPort(cfg, "17", cfg.Ports.Postgres); !errors.Is(err, ErrPortTaken) {
		t.Fatalf("the active major's port: %v", err)
	}
	if _, err := ExtraPort(cfg, "17", 5440); !errors.Is(err, ErrPortTaken) {
		t.Fatalf("another major's port: %v", err)
	}
	if p, err := ExtraPort(cfg, "16", 5440); err != nil || p != 5440 {
		t.Fatalf("its own port: %d %v", p, err)
	}
}

func TestManagerUpdateKeepsStoppedPostgresStopped(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	for _, major := range []string{"18", "17"} {
		if err := m.Install(ctx, major); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EnableMajor(ctx, "17", 5555); err != nil {
		t.Fatal(err)
	}
	// The user switches PostgreSQL off.
	svc.mu.Lock()
	svc.enabled = false
	svc.mu.Unlock()

	srv.Withdraw(Package, "17.6")
	srv.Publish(Package, "17.7", 1, pkg, nil)
	if err := m.Update(ctx, "17"); err != nil {
		t.Fatal(err)
	}
	if r := svc.ExtraMajors()["17"]; r.ID != "17.7-build1" || r.Port != 5555 {
		t.Fatalf("after update: %+v", r)
	}
	if _, enabled := svc.Active(); enabled {
		t.Fatal("updating an enabled major switched a stopped PostgreSQL on")
	}
}

func TestManagerUpdateFinishesWhenPostgresStopsMeanwhile(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	for _, major := range []string{"18", "17"} {
		if err := m.Install(ctx, major); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EnableMajor(ctx, "17", 5555); err != nil {
		t.Fatal(err)
	}
	// The service applies changes, but nothing answers on 5555: waiting for it would fail.
	svc.live = true
	old := ReadyTimeout
	ReadyTimeout = 300 * time.Millisecond
	defer func() { ReadyTimeout = old }()
	// PostgreSQL is switched off after the update read it was on, before the new build is saved.
	svc.beforeReplace = func() {
		svc.mu.Lock()
		svc.enabled = false
		svc.mu.Unlock()
	}

	srv.Withdraw(Package, "17.6")
	srv.Publish(Package, "17.7", 1, pkg, nil)
	if err := m.Update(ctx, "17"); err != nil {
		t.Fatalf("the update waited for a major that no longer starts: %v", err)
	}
	if r := svc.ExtraMajors()["17"]; r.ID != "17.7-build1" || r.Port != 5555 {
		t.Fatalf("after update: %+v", r)
	}
	if m.Installer.Installed("17.6-build1") || !m.Installer.Installed("17.7-build1") {
		t.Fatal("the update must keep the new build")
	}
	if _, enabled := svc.Active(); enabled {
		t.Fatal("the update switched the stopped PostgreSQL on")
	}
}

func TestManagerDisableMajorWaitsForOperation(t *testing.T) {
	m, _, _ := newMultiTestManager(t)
	done, err := m.begin("17", "updating")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DisableMajor(context.Background(), "17"); !errors.Is(err, ErrBusy) {
		t.Fatalf("disable during an update: %v", err)
	}
	done()
	if err := m.DisableMajor(context.Background(), "17"); err != nil {
		t.Fatal(err)
	}
}

func TestManagerUpdateKeepsNewBuildWhenRollbackFails(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	for _, major := range []string{"18", "17"} {
		if err := m.Install(ctx, major); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EnableMajor(ctx, "17", 5555); err != nil {
		t.Fatal(err)
	}
	// Nothing answers on 5555, so the new build doesn't come up; going back to the old one fails.
	svc.live = true
	old := ReadyTimeout
	ReadyTimeout = 300 * time.Millisecond
	defer func() { ReadyTimeout = old }()
	svc.replaceErr = func(id string) error {
		if id == "17.6-build1" {
			return errors.New("disk full")
		}
		return nil
	}

	srv.Withdraw(Package, "17.6")
	srv.Publish(Package, "17.7", 1, pkg, nil)
	err := m.Update(ctx, "17")
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("want the rollback error: %v", err)
	}
	if r := svc.ExtraMajors()["17"]; r.ID != "17.7-build1" {
		t.Fatalf("configured: %+v", r)
	}
	if !m.Installer.Installed("17.7-build1") || !m.Installer.Installed("17.6-build1") {
		t.Fatal("the build the configuration names was removed")
	}
}

func TestManagerEnableMajorUpdatesPreloadedExtensions(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	srv.Publish(ExtensionPackage("pgvector", "17"), "0.8.7", 1, extPackage(t, "vector"), nil)
	srv.Publish(ExtensionPackage("timescaledb", "17"), "2.30.2", 1, extPackage(t, "timescaledb"), nil)
	if err := m.Install(ctx, "18"); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(ctx, "17", "pgvector"); err != nil {
		t.Fatal(err)
	}
	// Nothing answers on the major's port.
	svc.live = true
	old := ReadyTimeout
	ReadyTimeout = 300 * time.Millisecond
	defer func() { ReadyTimeout = old }()
	port := 5555

	// Without a preloaded extension there is nothing to update, so it doesn't wait.
	if err := m.EnableMajor(ctx, "17", port); err != nil {
		t.Fatal(err)
	}
	// With one, the major's databases are updated on its port: that needs it to answer.
	if err := m.InstallExtension(ctx, "17", "timescaledb"); err != nil {
		t.Fatal(err)
	}
	err := m.EnableMajor(ctx, "17", port)
	if err == nil || !strings.Contains(err.Error(), "5555") {
		t.Fatalf("want the major's port to be waited for: %v", err)
	}
	if r := svc.ExtraMajors()["17"]; r.Port != port {
		t.Fatalf("enabled: %+v", r)
	}
}

// fakeServer answers the simple query protocol on a free port: SHOW data_directory with dataDir,
// the list of databases with "app", anything else with no rows. It records the queries it gets.
type fakeServer struct {
	port    int
	dataDir string
	mu      sync.Mutex
	queries []string
}

func newFakeServer(t *testing.T, dataDir string) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &fakeServer{port: ln.Addr().(*net.TCPAddr).Port, dataDir: dataDir}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *fakeServer) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	var size uint32
	if binary.Read(r, binary.BigEndian, &size) != nil || size < 4 {
		return
	}
	if _, err := io.ReadFull(r, make([]byte, size-4)); err != nil {
		return
	}
	ready := message('Z', []byte{'I'})
	_, _ = conn.Write(append(message('R', make([]byte, 4)), ready...))
	for {
		kind, err := r.ReadByte()
		if err != nil || binary.Read(r, binary.BigEndian, &size) != nil || size < 4 {
			return
		}
		body := make([]byte, size-4)
		if _, err := io.ReadFull(r, body); err != nil || kind != 'Q' {
			return
		}
		sql := strings.TrimSuffix(string(body), "\x00")
		s.mu.Lock()
		s.queries = append(s.queries, sql)
		s.mu.Unlock()
		var out []byte
		row := func(v string) {
			d := binary.BigEndian.AppendUint16(nil, 1)
			d = binary.BigEndian.AppendUint32(d, uint32(len(v)))
			out = append(out, message('D', append(d, v...))...)
		}
		switch {
		case strings.Contains(sql, "data_directory"):
			row(s.dataDir)
		case strings.Contains(sql, "pg_database"):
			row("app")
		}
		_, _ = conn.Write(append(out, ready...))
	}
}

func (s *fakeServer) updated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queries {
		if strings.HasPrefix(q, "ALTER EXTENSION") {
			return true
		}
	}
	return false
}

func TestManagerEnableMajorChecksTheServerOnItsPort(t *testing.T) {
	m, svc, srv := newMultiTestManager(t)
	ctx := context.Background()
	pkg := pgPackage(t)
	srv.Publish(Package, "17.6", 1, pkg, nil)
	srv.Publish(Package, "18.6", 1, pkg, nil)
	srv.Publish(ExtensionPackage("timescaledb", "17"), "2.30.2", 1, extPackage(t, "timescaledb"), nil)
	if err := m.Install(ctx, "18"); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(ctx, "17", "timescaledb"); err != nil {
		t.Fatal(err)
	}
	svc.live = true

	// Another PostgreSQL answers on the port asked for: its databases stay as they are.
	other := newFakeServer(t, t.TempDir())
	err := m.EnableMajor(ctx, "17", other.port)
	if err == nil || !strings.Contains(err.Error(), "not Flock's") {
		t.Fatalf("want the server to be rejected: %v", err)
	}
	if other.updated() {
		t.Fatal("extensions updated on another server")
	}

	// The major's own cluster is updated.
	own := newFakeServer(t, DataDir(m.root(), "17"))
	if err := m.EnableMajor(ctx, "17", own.port); err != nil {
		t.Fatal(err)
	}
	if !own.updated() {
		t.Fatal("extensions not updated on the major's server")
	}
}
