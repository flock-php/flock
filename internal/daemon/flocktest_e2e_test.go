//go:build unix

package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"flock/internal/api"
	"flock/internal/config"
	"flock/internal/paths"
	"flock/internal/testdb"
)

// TestFlockTestAgainstFlocksServers runs `flock test`, built from this checkout, in a project
// whose "tests" connect as Laravel's do, against the PostgreSQL, MySQL and MariaDB of a Flock
// home. The daemon is one of this package, on a socket and in a home of its own: the user's
// daemon and config are left alone, and so is every database but the ones Flock makes for the
// runs, which it drops.
//
//	FLOCK_E2E_HOME="$HOME/Library/Application Support/Flock" go test ./internal/daemon -run FlockTest -v
func TestFlockTestAgainstFlocksServers(t *testing.T) {
	home := os.Getenv("FLOCK_E2E_HOME")
	if home == "" {
		t.Skip("set FLOCK_E2E_HOME to a Flock home to run")
	}
	real, err := config.Load(home)
	if err != nil {
		t.Fatal(err)
	}

	// A Flock of its own: Flock's PHP, the clients of the home's MySQL and MariaDB, and a config
	// that says where its servers listen.
	root := shortTempDir(t)
	cfg := config.Default()
	cfg.DefaultPHP = real.DefaultPHP
	if real.DefaultPHP != "" {
		dir := filepath.Join(root, "php", real.DefaultPHP)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// A folder of its own, so that Flock sees the version; its entries are the home's.
		entries, err := os.ReadDir(filepath.Join(home, "php", real.DefaultPHP))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if err := os.Symlink(filepath.Join(home, "php", real.DefaultPHP, e.Name()), filepath.Join(dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	ports := map[string]int{}
	if real.Services.Postgres != "" {
		cfg.Services.Postgres, cfg.Ports.Postgres = real.Services.Postgres, real.Ports.Postgres
		ports[testdb.PgSQL] = real.Ports.Postgres
	}
	for _, id := range []string{"mysql", "mariadb"} {
		x, ok := real.Services.Extra(id)
		if !ok {
			continue
		}
		cfg.Services.SetExtra(id, x)
		ports[id] = x.Port
		dir := filepath.Join(root, "services", id, x.Version)
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "services", id, x.Version), dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}
	d := &daemon{root: root, cfg: cfg}
	ln, err := net.Listen("unix", paths.Socket(root))
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	srv := &http.Server{Handler: api.NewHandler(d, "")}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	bin := filepath.Join(root, "flock")
	if out, err := exec.Command("go", "build", "-o", bin, "flock/cmd/flock").CombinedOutput(); err != nil {
		t.Fatalf("build flock: %v\n%s", err, out)
	}

	for _, engine := range []string{testdb.PgSQL, testdb.MySQL, testdb.MariaDB} {
		port, ok := ports[engine]
		if !ok {
			t.Logf("%s: the home runs none", engine)
			continue
		}
		t.Run(engine, func(t *testing.T) {
			server, err := d.dbServer(cfg, engine, port)
			if err != nil {
				t.Fatal(err)
			}
			// The project's database is this test's own, named as no other is: whatever is named
			// after it on the server, this test made, and however it ends, drops.
			var id [4]byte
			if _, err := rand.Read(id[:]); err != nil {
				t.Fatal(err)
			}
			tag := hex.EncodeToString(id[:])
			parent, own := "AcmeE2E"+tag, "acmee2e"+tag+"_testing_"
			const shape = `(?:keep_)?[0-9]{8,}_[0-9a-f]{8}`
			runName := regexp.MustCompile(`^` + own + shape + `$`)
			saidName := regexp.MustCompile(`(?m)^database (` + own + shape + `)$`)

			ctx := context.Background()
			t.Cleanup(func() {
				names, _ := server.Databases(context.WithoutCancel(ctx))
				for _, name := range names {
					if strings.HasPrefix(name, own) {
						_ = server.Drop(context.WithoutCancel(ctx), name)
					}
				}
			})
			// has says whether the server has the database name.
			has := func(name string) bool {
				t.Helper()
				names, err := server.Databases(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return slices.Contains(names, name)
			}
			// theRunsDatabase is the database Flock gave a run on the server, "" while there is none.
			theRunsDatabase := func() string {
				t.Helper()
				names, err := server.Databases(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if i := slices.IndexFunc(names, runName.MatchString); i >= 0 {
					return names[i]
				}
				return ""
			}
			// awaitDatabase is theRunsDatabase once there is one; exited ends the wait when
			// the run does.
			awaitDatabase := func(exited <-chan error) string {
				t.Helper()
				for start := time.Now(); ; {
					if name := theRunsDatabase(); name != "" {
						return name
					}
					select {
					case err := <-exited:
						t.Fatalf("flock test ended with %v before its database was made", err)
					case <-time.After(50 * time.Millisecond):
					}
					if time.Since(start) > 15*time.Second {
						t.Fatal("the run never got its database")
					}
				}
			}

			// The project: its tests' database is the project's own on Flock's server.
			project := t.TempDir()
			for name, content := range map[string]string{
				".env":            fmt.Sprintf("APP_ENV=local\nDB_CONNECTION=%s\nDB_HOST=127.0.0.1\nDB_PORT=%d\nDB_DATABASE=%s\n", engine, port, parent),
				"vendor/bin/pest": pestStub,
			} {
				path := filepath.Join(project, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			// flockTest is `flock test args...` in the project, with its tests waiting wait. It
			// returns what the tests said, what Flock said, and how it ended.
			flockTest := func(wait time.Duration, args ...string) (ran, said string, err error) {
				cmd := flockTestCommand(bin, root, project, wait, args...)
				var out, log bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &log
				if err := cmd.Run(); err != nil {
					return "", "", fmt.Errorf("flock test: %w\nthe tests said:\n%sFlock said:\n%s", err, out.String(), log.String())
				}
				return out.String(), log.String(), nil
			}
			// run is flockTest's database: the one Flock said it gave, empty when the tests
			// came, with their row when they ended.
			runDatabase := func(ran, said string) (string, error) {
				m := saidName.FindStringSubmatch(said)
				if m == nil || ran != "database "+m[1]+" tables 0\nrows 1\n" {
					return "", fmt.Errorf("the tests said:\n%sFlock said:\n%s", ran, said)
				}
				return m[1], nil
			}
			run := func(wait time.Duration, args ...string) string {
				t.Helper()
				ran, said, err := flockTest(wait, args...)
				if err != nil {
					t.Fatal(err)
				}
				name, err := runDatabase(ran, said)
				if err != nil {
					t.Fatal(err)
				}
				return name
			}

			// A run gets an empty database of its own, which is gone when it ends.
			if name := run(0); has(name) {
				t.Errorf("%s is still on the server", name)
			}

			// Two runs at once get two, and neither's tests see the other's table.
			type over struct{ ran, said string }
			ended := make(chan over, 1)
			go func() {
				ran, said, _ := flockTest(4 * time.Second)
				ended <- over{ran, said}
			}()
			awaitDatabase(nil) // the first holds its table now
			second := run(0)
			firstRun := <-ended
			first, err := runDatabase(firstRun.ran, firstRun.said)
			if err != nil {
				t.Fatal(err)
			}
			if first == second || has(first) || has(second) {
				t.Errorf("the runs had %s and %s: each must get its own, dropped afterwards", first, second)
			}

			// The database of a run that was killed is dropped by the next run of the project.
			killed, err := d.TestDatabases().Create(ctx, testdb.Request{Engine: engine, Port: port, Database: parent, PID: 1 << 30})
			if err != nil || !has(killed.Name) {
				t.Fatalf("a killed run's database: %+v %v", killed, err)
			}
			if _, said, err := flockTest(0); err != nil {
				t.Fatal(err)
			} else if !strings.Contains(said, "dropped the databases of runs that were killed: "+killed.Name+"\n") || has(killed.Name) {
				t.Errorf("the next run left %s alone; it said:\n%s", killed.Name, said)
			}

			// --keep keeps the database: the next run leaves it alone, until it is dropped by name.
			kept := run(0, "--keep")
			if !has(kept) {
				t.Fatalf("%s was not kept", kept)
			}
			if _, said, err := flockTest(0); err != nil {
				t.Fatal(err)
			} else if strings.Contains(said, kept) || !has(kept) {
				t.Errorf("the next run didn't leave %s alone; it said:\n%s", kept, said)
			}
			drop := exec.Command(bin, "test", "--drop", kept)
			drop.Dir, drop.Env = project, flockTestCommand(bin, root, project, 0).Env
			if out, err := drop.CombinedOutput(); err != nil || !strings.Contains(string(out), "dropped "+kept+"\n") || has(kept) {
				t.Errorf("flock test --drop %s: %v\n%s (still on the server: %v)", kept, err, out, has(kept))
			}

			// Ctrl+C ends the tests and the run, and drops the database.
			cmd := flockTestCommand(bin, root, project, time.Minute)
			var said bytes.Buffer
			cmd.Stderr = &said
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			interrupted := awaitDatabase(exited)
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
			if err := <-exited; err == nil {
				t.Errorf("flock test ended well after Ctrl+C:\n%s", said.String())
			} else if code := cmd.ProcessState.ExitCode(); code != 130 {
				t.Errorf("flock test ended with %d after Ctrl+C, want 130:\n%s", code, said.String())
			}
			if has(interrupted) {
				t.Errorf("%s is still on the server after Ctrl+C", interrupted)
			}
		})
	}
}

// flockTestCommand is `flock test args...` in project, in a process group of its own as at a
// terminal, with its tests waiting wait seconds; FLOCK_HOME is root.
func flockTestCommand(bin, root, project string, wait time.Duration, args ...string) *exec.Cmd {
	cmd := exec.Command(bin, append([]string{"test"}, args...)...)
	cmd.Dir = project
	var env []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(name, "DB_") && name != "FLOCK_HOME" && name != "E2E_WAIT" {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "FLOCK_HOME="+root, "E2E_WAIT="+strconv.Itoa(int(wait/time.Second)))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// pestStub is the project's Pest: it says which database the tests were given and how many tables
// it has, makes one, waits as E2E_WAIT says, and says how many rows it has.
const pestStub = `<?php
foreach (file('.env') as $line) { // as Laravel does: what .env has and the shell hasn't
    if (preg_match('/^(DB_\w+)=(.*)$/', trim($line), $m) && getenv($m[1]) === false) {
        putenv($m[1] . '=' . $m[2]);
    }
}
$engine = getenv('DB_CONNECTION');
$host = "host=127.0.0.1;port=" . getenv('DB_PORT') . ";dbname=" . getenv('DB_DATABASE');
$pdo = new PDO($engine === 'pgsql' ? "pgsql:$host" : "mysql:$host", $engine === 'pgsql' ? 'postgres' : 'root');
$count = fn($sql) => (int) $pdo->query($sql)->fetchColumn();
$schema = $engine === 'pgsql' ? "'public'" : 'database()';
printf("database %s tables %d\n", getenv('DB_DATABASE'), $count("SELECT count(*) FROM information_schema.tables WHERE table_schema = $schema"));
$pdo->exec('CREATE TABLE e2e_runs (id int)');
$pdo->exec('INSERT INTO e2e_runs VALUES (1)');
sleep((int) getenv('E2E_WAIT'));
printf("rows %d\n", $count('SELECT count(*) FROM e2e_runs'));
`
