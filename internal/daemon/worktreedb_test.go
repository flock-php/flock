package daemon

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"flock/internal/config"
	"flock/internal/postgres"
	"flock/internal/supervisor"
	"flock/internal/testdb"
	"flock/internal/worktree"
)

// TestPostgresWorktreeDatabases runs against installed binaries:
// FLOCK_PG_BIN=~/Library/Application\ Support/Flock/services/postgres/18.6-build1/bin go test ./internal/daemon -run PostgresWorktree -v
func TestPostgresWorktreeDatabases(t *testing.T) {
	bin := os.Getenv("FLOCK_PG_BIN")
	if bin == "" {
		t.Skip("set FLOCK_PG_BIN to a postgres bin directory to run")
	}
	root := shortTempDir(t)
	data := filepath.Join(root, "data")
	if err := postgres.InitDB(bin, data); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	sup := supervisor.New()
	sup.Ensure(postgres.Spec(bin, data, root, filepath.Join(root, "pg.log"), port))
	t.Cleanup(sup.StopAll)

	ctx := context.Background()
	deadline := time.Now().Add(30 * time.Second)
	for postgres.Exec(ctx, port, "postgres", "SELECT 1") != nil {
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(root, "pg.log"))
			t.Fatalf("postgres did not start:\n%s", log)
		}
		time.Sleep(200 * time.Millisecond)
	}
	psql := func(db, sql string) string {
		t.Helper()
		out, err := exec.Command(filepath.Join(bin, exe("psql")), "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", "postgres", "-tA", "-d", db, "-c", sql).CombinedOutput()
		if err != nil {
			t.Fatalf("psql %s: %v\n%s", sql, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := postgres.CreateDatabase(ctx, port, "acme"); err != nil {
		t.Fatal(err)
	}
	psql("acme", "CREATE TABLE users (name text); INSERT INTO users VALUES ('ada')")

	s := pgServer{bin: bin, port: port}
	var log bytes.Buffer
	if err := s.Copy(ctx, "acme", "acme_feature", &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if got := psql("acme_feature", "SELECT name FROM users"); got != "ada" {
		t.Errorf("the copy has %q", got)
	}
	if err := s.Copy(ctx, "acme", "acme_feature", &log); !errors.Is(err, worktree.ErrExists) {
		t.Errorf("copying onto a database that exists: %v", err)
	}
	if err := s.Drop(ctx, "acme_feature"); err != nil {
		t.Fatal(err)
	}

	// While the site's app is connected, the template can't be used: dumped and restored.
	busy := exec.Command(filepath.Join(bin, exe("psql")), "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", "postgres", "-d", "acme", "-c", "SELECT pg_sleep(20)")
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Process.Kill(); _ = busy.Wait() })
	for psql("postgres", "SELECT count(*) FROM pg_stat_activity WHERE datname = 'acme'") == "0" {
		time.Sleep(50 * time.Millisecond)
	}
	log.Reset()
	if err := s.Copy(ctx, "acme", "acme_busy", &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if !strings.Contains(log.String(), "dumped and restored") || psql("acme_busy", "SELECT name FROM users") != "ada" {
		t.Errorf("no dump and restore:\n%s", log.String())
	}
	if err := s.Create(ctx, "acme_busy"); !errors.Is(err, worktree.ErrExists) {
		t.Errorf("creating a database that exists: %v", err)
	}
	if databases, err := s.Databases(ctx); err != nil || !slices.Contains(databases, "acme") || !slices.Contains(databases, "acme_busy") {
		t.Errorf("the server's databases are %v (%v), want acme and acme_busy among them", databases, err)
	}
}

// A run's test database goes to Flock's server on the port the tests use, whichever of MySQL and
// MariaDB it is; when Flock runs none there, or its own is switched off, the reason says so.
func TestDBServerIsFlocksServerOnThePortOrSaysWhyThereIsNone(t *testing.T) {
	cfg := config.Default()
	cfg.Services.Postgres = "18.6-build1"
	cfg.Services.SetExtra("mariadb", config.Extra{Version: "11.8.2", Port: 3307})
	d := &daemon{root: t.TempDir(), cfg: cfg}

	for _, tc := range []struct {
		engine  string
		port    int
		service string
		why     string
	}{
		{"pgsql", cfg.Ports.Postgres, "postgres", ""},
		{"mysql", 3307, "mariadb", ""}, // the port says MariaDB, which the mysql driver talks to
		{"mariadb", 3307, "mariadb", ""},
		{"pgsql", cfg.Ports.Postgres + 1, "", "Flock runs no PostgreSQL server on 127.0.0.1:" + strconv.Itoa(cfg.Ports.Postgres+1)},
		{"mysql", 3306, "", "Flock runs no MySQL server on 127.0.0.1:3306"},
		{"mariadb", cfg.Ports.Postgres, "", "Flock runs no MariaDB server on 127.0.0.1:" + strconv.Itoa(cfg.Ports.Postgres)},
	} {
		server, err := d.dbServer(cfg, tc.engine, tc.port)
		var notRun *testdb.NotRunError
		switch {
		case tc.why != "":
			if !errors.As(err, &notRun) || notRun.Why != tc.why || server != nil {
				t.Errorf("%s on %d: got %v, %v, want the reason %q", tc.engine, tc.port, server, err, tc.why)
			}
		case err != nil || server == nil || server.Service() != tc.service:
			t.Errorf("%s on %d: got %v, %v, want the %s server", tc.engine, tc.port, server, err, tc.service)
		}
	}

	// A server switched off is Flock's still: the reason says to start it.
	cfg.Services.SetRunning("postgres", false)
	cfg.Services.SetRunning("mariadb", false)
	for engine, port := range map[string]int{"pgsql": cfg.Ports.Postgres, "mysql": 3307} {
		_, err := d.dbServer(cfg, engine, port)
		var notRun *testdb.NotRunError
		if !errors.As(err, &notRun) || !strings.HasSuffix(notRun.Why, " is switched off — start it in the Flock app") {
			t.Errorf("%s switched off: got %v, want the reason saying so", engine, err)
		}
	}
}

// Until the daemon has its config, no run gets a database.
func TestTestDatabasesWaitForFlocksConfig(t *testing.T) {
	_, err := (&daemon{}).TestDatabases().Create(context.Background(), testdb.Request{Engine: testdb.PgSQL, Port: 5432, Database: "acme", PID: 1})
	var notRun *testdb.NotRunError
	if !errors.As(err, &notRun) || notRun.Why != "Flock is starting" {
		t.Fatalf("got %v, want the reason", err)
	}
}
