//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"flock/internal/api"
	"flock/internal/paths"
	"flock/internal/testdb"
)

// runDatabase is the database the test daemon gives a run of acme, and keptDatabase what it
// gives one that asks to keep it.
const (
	runDatabase  = "acme_testing_00000007_0badf00d"
	keptDatabase = "acme_testing_keep_00000007_0badf00d"
)

// testCall is a request `flock test` made of its daemon.
type testCall struct {
	method string
	path   string // with its query
	body   api.TestDatabaseRequest
}

// testDaemon is Flock's daemon as far as `flock test` is concerned. It answers the three requests
// of a run as its fields say, and keeps what it was asked in calls.
type testDaemon struct {
	mu    sync.Mutex
	srv   *http.Server
	calls []testCall
	// create, sweep and drop are the status codes it answers with; why is the reason it gives
	// for a create it refuses; swept names what its sweep says it dropped.
	create, sweep, drop int
	why                 string
	swept               []string
	// holdSweep and holdDrop, when set, are what those requests wait for before they are answered.
	holdSweep, holdDrop chan struct{}
}

// hold makes the daemon answer its sweep, or its drop, only once hold closes.
func (d *testDaemon) hold(sweep, drop chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holdSweep, d.holdDrop = sweep, drop
}

// testDaemonFor makes a daemon for a Flock home, which it returns with the daemon.
func testDaemonFor(t *testing.T) (*testDaemon, string) {
	t.Helper()
	root, err := os.MkdirTemp("", "flk") // short: a Unix socket address is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	ln, err := net.Listen("unix", paths.Socket(root))
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	d := &testDaemon{create: http.StatusOK, sweep: http.StatusOK, drop: http.StatusOK, swept: []string{runDatabase}}
	d.srv = &http.Server{Handler: http.HandlerFunc(d.serve)}
	go func() { _ = d.srv.Serve(ln) }()
	t.Cleanup(func() { _ = d.srv.Close() })
	return d, root
}

// close ends the daemon, as a crash or a `flock stop` does.
func (d *testDaemon) close() { _ = d.srv.Close() }

func (d *testDaemon) serve(w http.ResponseWriter, r *http.Request) {
	var req testdb.Request
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	d.mu.Lock()
	d.calls = append(d.calls, testCall{r.Method, r.URL.RequestURI(), req})
	var status int
	var answer any
	hold := func() {
		d.mu.Lock()
		sweep, drop := d.holdSweep, d.holdDrop
		d.mu.Unlock()
		if r.Method == http.MethodDelete && drop != nil {
			<-drop
		}
		if r.URL.Path == "/v1/test-databases/sweep" && sweep != nil {
			<-sweep
		}
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/test-databases":
		status, answer = d.create, testdb.Database{Name: runDatabase, Prefix: "acme_testing_"}
		if req.Keep {
			answer = testdb.Database{Name: keptDatabase, Prefix: "acme_testing_"}
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/test-databases/sweep":
		status, answer = d.sweep, api.TestDatabasesDropped{Dropped: d.swept}
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/test-databases/"):
		status, answer = d.drop, api.TestDatabasesDropped{Dropped: []string{strings.TrimPrefix(r.URL.Path, "/v1/test-databases/")}}
	default:
		status = http.StatusNotFound
	}
	d.mu.Unlock()
	hold()
	if status != http.StatusOK {
		answer = map[string]string{"error": d.why}
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

// asked is what `flock test` asked of the daemon, in order.
func (d *testDaemon) asked() []testCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// fakeFlock is Flock's binary as far as `flock test` is concerned, in Flock's bin: a shell script
// with body.
func fakeFlock(t *testing.T, root, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(root, "bin", "flock")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return self
}

// runnerBody is the fake Flock that runs tests: it keeps its arguments and the tests' DB_DATABASE
// in the file FLOCK_TEST_LOG names, and ends the tests as FLOCK_TEST_EXIT says.
const runnerBody = `printf '%s\n' "$@" >> "$FLOCK_TEST_LOG"
printf 'DB_DATABASE=%s\n' "$DB_DATABASE" >> "$FLOCK_TEST_LOG"
printf 'DB_URL=%s\n' "$DB_URL" >> "$FLOCK_TEST_LOG"
if [ "$1" = exec ]; then exit "${FLOCK_TEST_EXIT:-0}"; fi
exit 0
`

// stubbornTests is the fake Flock whose tests ignore Ctrl+C, as ones in a long query do.
const stubbornTests = `trap '' INT
printf 'running\n' >> "$FLOCK_TEST_LOG"
exec sleep 60
`

// testRun is what one `flock test` has: its daemon, Flock's binary, what it said and where the
// tests' run is kept.
type testRun struct {
	daemon *testDaemon
	root   string
	self   string
	out    bytes.Buffer
	log    string
}

func newTestRun(t *testing.T) *testRun {
	t.Helper()
	unset(t, "APP_ENV", "DB_CONNECTION", "DB_HOST", "DB_PORT", "DB_DATABASE", "DB_URL")
	d, root := testDaemonFor(t)
	r := &testRun{daemon: d, root: root, self: fakeFlock(t, root, runnerBody), log: filepath.Join(t.TempDir(), "ran")}
	t.Setenv("FLOCK_TEST_LOG", r.log)
	t.Setenv("FLOCK_TEST_EXIT", "0")
	return r
}

// run is `flock test args...` in a project with files: the tests' exit code.
func (r *testRun) run(t *testing.T, files map[string]string, args ...string) (int, error) {
	t.Helper()
	cmd := newTestCommand()
	cmd.SetOut(&r.out)
	cmd.SetErr(&r.out)
	cmd.SetContext(context.Background())
	return testCommand(cmd, &state{root: r.root, cfg: withDefaults()}, laravelProject(t, files), args, r.self)
}

// ran is what the fake Flock was given, a line an argument, ending with the tests' DB_DATABASE;
// nil when the tests never ran.
func (r *testRun) ran(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(r.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// ranWithTheShellDatabase fails unless the tests ran and got the shell's DB_DATABASE and DB_URL, as
// they do when Flock gives the run no database of its own.
func (r *testRun) ranWithTheShellDatabase(t *testing.T) {
	t.Helper()
	if ran := r.ran(t); len(ran) < 2 || strings.Join(ran[len(ran)-2:], " ") != "DB_DATABASE= DB_URL=" {
		t.Fatalf("the tests ran with %q: DB_DATABASE and DB_URL must be the shell's", ran)
	}
}

// said is what Flock printed.
func (r *testRun) said() string { return r.out.String() }

// The requests of a run whose database the test daemon gave: made for the process pid, and swept.
func askedCalls(pid int) []testCall {
	return []testCall{createCall(pid, false), sweepCall()}
}

// createCall is the request of a run of the process pid for a database, kept when keep.
func createCall(pid int, keep bool) testCall {
	return testCall{http.MethodPost, "/v1/test-databases", api.TestDatabaseRequest{Engine: testdb.PgSQL, Port: 5432, Database: "Acme", PID: pid, Keep: keep}}
}

func sweepCall() testCall {
	return testCall{http.MethodPost, "/v1/test-databases/sweep", api.TestDatabaseRequest{Engine: testdb.PgSQL, Port: 5432, Prefix: "acme_testing_"}}
}

// dropCall is the request to drop the run database name.
func dropCall(name string) testCall {
	return testCall{http.MethodDelete, "/v1/test-databases/" + name + "?engine=pgsql&port=5432", api.TestDatabaseRequest{}}
}

func TestTestRunsInADatabaseOfTheRunsOwnAndDropsItAfterwards(t *testing.T) {
	r := newTestRun(t)
	t.Setenv("FLOCK_TEST_EXIT", "3")

	code, err := r.run(t, pestProject(""), "--filter=Unit", "-v")
	if err != nil || code != 3 {
		t.Fatalf("Flock ended with %d %v, want the tests' 3", code, err)
	}
	// Made for this process, swept of what killed runs left, and dropped once the tests ended.
	want := append(askedCalls(os.Getpid()), dropCall(runDatabase))
	if got := r.daemon.asked(); !slices.Equal(got, want) {
		t.Fatalf("the daemon was asked %+v, want %+v", got, want)
	}
	// The tests get their arguments, and Flock's php: they ran through `flock exec`.
	if ran := r.ran(t); !slices.Equal(ran, []string{"exec", "php", "vendor/bin/pest", "--filter=Unit", "-v", "DB_DATABASE=" + runDatabase, "DB_URL="}) {
		t.Fatalf("the tests ran with %q", ran)
	}
	if said := r.said(); said != "database "+runDatabase+"\ndropped the databases of runs that were killed: "+runDatabase+"\n" {
		t.Fatalf("Flock said %q", said)
	}
}

func TestTestKeepsTheRunsDatabaseWhenAsked(t *testing.T) {
	r := newTestRun(t)
	r.daemon.swept = nil // no killed run left a database behind

	if code, err := r.run(t, pestProject(""), "--keep", "--filter=Unit"); err != nil || code != 0 {
		t.Fatalf("Flock ended with %d %v", code, err)
	}
	// The daemon is asked for one to keep, under the project's prefix, and then only to sweep.
	if got := r.daemon.asked(); !slices.Equal(got, []testCall{createCall(os.Getpid(), true), sweepCall()}) {
		t.Fatalf("the daemon was asked %+v: the database must be kept", got)
	}
	if ran := r.ran(t); !slices.Equal(ran, []string{"exec", "php", "vendor/bin/pest", "--filter=Unit", "DB_DATABASE=" + keptDatabase, "DB_URL="}) {
		t.Fatalf("the tests ran with %q: --keep is Flock's, not theirs", ran)
	}
	if said := r.said(); said != "database "+keptDatabase+"\nkept "+keptDatabase+" — `flock test --drop "+keptDatabase+"` drops it\n" {
		t.Fatalf("Flock said %q", said)
	}
}

// --drop drops a database of a run by its name: one kept, or one a killed run left behind.
func TestTestDropsADatabaseOfARunByName(t *testing.T) {
	r := newTestRun(t)
	if code, err := r.run(t, pestProject(""), "--drop", keptDatabase); err != nil || code != 0 {
		t.Fatalf("Flock ended with %d %v", code, err)
	}
	if got := r.daemon.asked(); !slices.Equal(got, []testCall{dropCall(keptDatabase)}) {
		t.Fatalf("the daemon was asked %+v: only the drop", got)
	}
	if ran := r.ran(t); ran != nil {
		t.Fatalf("the tests ran: %q", ran)
	}
	if said := r.said(); said != "dropped "+keptDatabase+"\n" {
		t.Fatalf("Flock said %q", said)
	}

	// Where Flock runs no server for the tests, it can't.
	r = newTestRun(t)
	remote := map[string]string{"vendor/bin/pest": "", ".env": strings.ReplaceAll(pgsqlEnv, "127.0.0.1", "db.example.com")}
	if code, err := r.run(t, remote, "--drop", keptDatabase); err == nil || code != 1 || !strings.Contains(err.Error(), "Flock runs no server for this project's tests") {
		t.Fatalf("Flock ended with %d %v", code, err)
	}
	if asked := r.daemon.asked(); len(asked) != 0 {
		t.Fatalf("the daemon was asked %+v", asked)
	}
}

func TestTestPassesWhatFollowsDashDashToTheTests(t *testing.T) {
	r := newTestRun(t)
	if _, err := r.run(t, pestProject(""), "--keep", "--", "--keep", "-v"); err != nil {
		t.Fatal(err)
	}
	if ran := r.ran(t); !slices.Equal(ran, []string{"exec", "php", "vendor/bin/pest", "--", "--keep", "-v", "DB_DATABASE=" + keptDatabase, "DB_URL="}) {
		t.Fatalf("the tests ran with %q", ran)
	}
}

func TestTestRunsAsTheyAreWhenFlockGivesNoDatabase(t *testing.T) {
	const says = "Flock gives this run no database of its own: "
	for _, tc := range []struct {
		name  string
		files map[string]string
		args  []string
		said  string
	}{
		{"phpunit.xml forces DB_DATABASE", pestProject(forcedDatabase), nil, says + sharesForced + ".\n"},
		{"asked to keep a database there is none of", pestProject(forcedDatabase), []string{"--keep"}, says + sharesForced + ".\n"},
		{"the tests use SQLite", pestProject(laravelPhpunit), nil, ""},
		{"the tests name a port that isn't one", map[string]string{
			"vendor/bin/pest": "", ".env": "DB_CONNECTION=pgsql\nDB_DATABASE=acme\nDB_PORT=later\n",
		}, nil, says + `DB_PORT is "later", which is no port.` + "\n"},
		{"the tests use a server on another machine", map[string]string{
			"vendor/bin/pest": "", ".env": strings.ReplaceAll(pgsqlEnv, "127.0.0.1", "db.example.com"),
		}, nil, says + "the tests use the pgsql server at db.example.com, which Flock doesn't run.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRun(t)
			if code, err := r.run(t, tc.files, tc.args...); err != nil || code != 0 {
				t.Fatalf("Flock ended with %d %v", code, err)
			}
			if asked := r.daemon.asked(); len(asked) != 0 {
				t.Fatalf("the daemon was asked %+v", asked)
			}
			r.ranWithTheShellDatabase(t)
			if said := r.said(); said != tc.said {
				t.Fatalf("Flock said %q, want %q", said, tc.said)
			}
		})
	}
}

// A server Flock runs none of is no reason not to run the tests.
func TestTestRunsAsTheyAreWhenFlockRunsNoServer(t *testing.T) {
	r := newTestRun(t)
	r.daemon.create, r.daemon.why = http.StatusConflict, "PostgreSQL is switched off — start it in the Flock app"

	if code, err := r.run(t, pestProject(""), "-v"); err != nil || code != 0 {
		t.Fatalf("Flock ended with %d %v", code, err)
	}
	if asked := r.daemon.asked(); !slices.Equal(asked, askedCalls(os.Getpid())[:1]) {
		t.Fatalf("the daemon was asked %+v: only for the database", asked)
	}
	r.ranWithTheShellDatabase(t)
	if said := r.said(); said != "Flock gives this run no database of its own: PostgreSQL is switched off — start it in the Flock app.\n" {
		t.Fatalf("Flock said %q", said)
	}
}

// A failed request is no silent fallback to the project's database: the tests don't run.
func TestTestStopsWhenTheDaemonsAnswerFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed func(d *testDaemon)
		check  func(err error) bool
	}{
		{"the daemon is down", func(d *testDaemon) { d.close() }, func(err error) bool { return errors.Is(err, api.ErrDaemonNotRunning) }},
		{"making the database failed", func(d *testDaemon) { d.create, d.why = http.StatusInternalServerError, "could not connect" }, func(err error) bool {
			var remote *api.RemoteError
			return errors.As(err, &remote) && remote.Status == http.StatusInternalServerError && remote.Message == "could not connect"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRun(t)
			tc.failed(r.daemon)
			if code, err := r.run(t, pestProject(""), "-v"); err == nil || code != 1 || !tc.check(err) {
				t.Fatalf("Flock ended with %d %v", code, err)
			}
			if ran := r.ran(t); ran != nil {
				t.Fatalf("the tests ran without a database of the run's own: %q", ran)
			}
		})
	}
}

// A database that can't be dropped is no reason to fail the tests: the next run drops it, as no
// process owns it.
func TestTestEndsWithTheTestsWhenTheDropFails(t *testing.T) {
	r := newTestRun(t)
	t.Setenv("FLOCK_TEST_EXIT", "3")
	r.daemon.drop, r.daemon.why = http.StatusInternalServerError, "the server is going away"

	code, err := r.run(t, pestProject(""))
	if err != nil || code != 3 {
		t.Fatalf("Flock ended with %d %v, want the tests' 3", code, err)
	}
	if said := r.said(); !strings.Contains(said, "could not drop "+runDatabase+": the server is going away — the next run drops it, as no process owns it\n") {
		t.Fatalf("Flock said %q", said)
	}
}

func TestTestSaysWhenTheSweepFails(t *testing.T) {
	r := newTestRun(t)
	r.daemon.sweep, r.daemon.why = http.StatusInternalServerError, "the server is going away"

	if _, err := r.run(t, pestProject("")); err != nil {
		t.Fatal(err)
	}
	if said := r.said(); !strings.Contains(said, "could not drop the databases of runs that were killed: the server is going away — the next run tries again\n") {
		t.Fatalf("Flock said %q", said)
	}
}

// A killed run ends with the signal, as a shell reports it.
func TestExitCodeIsASignalsWhenTheTestsAreKilled(t *testing.T) {
	for signal, want := range map[string]int{"TERM": 143, "KILL": 137} {
		if got := exitCode(exec.Command("sh", "-c", "kill -"+signal+" $$").Run()); got != want {
			t.Errorf("tests killed with SIG%s: Flock ends with %d, want %d", signal, got, want)
		}
	}
}

// Tests that can't start leave no database behind either.
func TestTestDropsTheDatabaseWhenTheTestsCantStart(t *testing.T) {
	r := newTestRun(t)
	r.self = filepath.Join(r.root, "bin", "gone") // Flock's binary isn't there any more

	if code, err := r.run(t, pestProject(""), "-v"); err == nil || code != 1 {
		t.Fatalf("Flock ended with %d %v, want an error", code, err)
	}
	if got := r.daemon.asked(); !slices.Equal(got, append(askedCalls(os.Getpid()), dropCall(runDatabase))) {
		t.Fatalf("the daemon was asked %+v: the database must be dropped", got)
	}
}

// Ctrl+C is the tests', as without Flock: Flock waits for them to end, to drop the database, and
// a second one ends the wait. The run is a process of its own, as it is for a user at a terminal.
func TestTestDropsTheDatabaseWhenInterrupted(t *testing.T) {
	if os.Getenv("FLOCK_TEST_RUN") != "" {
		os.Exit(interruptedRun(t))
		return
	}
	r := newTestRun(t)
	r.self = fakeFlock(t, r.root, stubbornTests)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(self, "-test.run=^TestTestDropsTheDatabaseWhenInterrupted$")
	run.Env = append(os.Environ(), "FLOCK_TEST_RUN=1", "FLOCK_TEST_ROOT="+r.root,
		"FLOCK_TEST_PROJECT="+laravelProject(t, pestProject("")), "FLOCK_TEST_SELF="+r.self)
	var out bytes.Buffer
	run.Stdout, run.Stderr = &out, &out
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- run.Wait() }()

	// The first Ctrl+C is the tests': Flock waits for them.
	for start := time.Now(); !slices.Contains(r.ran(t), "running"); {
		select {
		case err := <-exited:
			t.Fatalf("Flock ended with %v before its tests ran:\n%s", err, out.String())
		case <-time.After(20 * time.Millisecond):
		}
		if time.Since(start) > 15*time.Second {
			t.Fatalf("the tests never ran:\n%s", out.String())
		}
	}
	if err := run.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Fatalf("one Ctrl+C ended Flock's wait for its tests with %v:\n%s", err, out.String())
	case <-time.After(300 * time.Millisecond):
	}

	// The second ends the wait, and the database is dropped all the same.
	if err := run.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err == nil || run.ProcessState.ExitCode() != 137 {
		t.Errorf("Flock ended with %v %d, want the tests killed (137):\n%s", err, run.ProcessState.ExitCode(), out.String())
	}
	if asked := r.daemon.asked(); !slices.Equal(asked, append(askedCalls(run.Process.Pid), dropCall(runDatabase))) {
		t.Errorf("the daemon was asked %+v: the database must be dropped", asked)
	}
	if said := out.String(); !strings.Contains(said, "database "+runDatabase+"\n") || strings.Contains(said, "could not drop") {
		t.Errorf("Flock said %q", said)
	}
}

// interruptedRun is `flock test` in the process its test started, with tests that ignore Ctrl+C.
func interruptedRun(t *testing.T) int {
	cmd := newTestCommand()
	cmd.SetOut(os.Stderr)
	cmd.SetErr(os.Stderr)
	cmd.SetContext(context.Background())
	code, err := testCommand(cmd, &state{root: os.Getenv("FLOCK_TEST_ROOT"), cfg: withDefaults()},
		os.Getenv("FLOCK_TEST_PROJECT"), nil, os.Getenv("FLOCK_TEST_SELF"))
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// The run's database goes where the tests take it from: DB_URL too, when the project has one, as
// Laravel takes the database from the URL over DB_DATABASE.
func TestTestPointsDBURLAtTheRunsDatabase(t *testing.T) {
	r := newTestRun(t)
	files := pestProject("")
	files[".env"] = pgsqlEnv + "DB_URL=postgres://postgres:secret@127.0.0.1:5432/acme_url\n"
	if code, err := r.run(t, files); err != nil || code != 0 {
		t.Fatalf("Flock ended with %d %v", code, err)
	}
	if ran := r.ran(t); strings.Join(ran[len(ran)-2:], " ") != "DB_DATABASE="+runDatabase+" DB_URL=postgres://postgres:secret@127.0.0.1:5432/"+runDatabase {
		t.Fatalf("the tests ran with %q", ran)
	}
}

// Ctrl+C while Flock makes the database ends the run as a shell does, and the database is dropped
// all the same. Ctrl+C while Flock drops it doesn't end Flock before the server got that.
func TestTestTakesCtrlCOutsideTheTestsToo(t *testing.T) {
	if os.Getenv("FLOCK_TEST_RUN") != "" {
		os.Exit(interruptedRun(t))
		return
	}
	for _, tc := range []struct {
		name       string
		during     string // the request Flock is held in
		testsEnded int    // their exit code
		want       int
	}{
		{"making the database", "sweep", 0, 130},
		{"dropping the database", "drop", 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRun(t)
			t.Setenv("FLOCK_TEST_EXIT", strconv.Itoa(tc.testsEnded))
			hold, requests := make(chan struct{}), 2
			if tc.during == "drop" {
				r.daemon.hold(nil, hold)
				requests = 3
			} else {
				r.daemon.hold(hold, nil)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			run := exec.Command(self, "-test.run=^TestTestTakesCtrlCOutsideTheTestsToo$")
			run.Env = append(os.Environ(), "FLOCK_TEST_RUN=1", "FLOCK_TEST_ROOT="+r.root,
				"FLOCK_TEST_PROJECT="+laravelProject(t, pestProject("")), "FLOCK_TEST_SELF="+r.self)
			var out bytes.Buffer
			run.Stdout, run.Stderr = &out, &out
			if err := run.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- run.Wait() }()

			// Flock is in the request, where the daemon holds it.
			for start := time.Now(); len(r.daemon.asked()) < requests; {
				select {
				case err := <-exited:
					t.Fatalf("Flock ended with %v before it was there:\n%s", err, out.String())
				case <-time.After(20 * time.Millisecond):
				}
				if time.Since(start) > 15*time.Second {
					t.Fatalf("Flock never asked: %v\n%s", r.daemon.asked(), out.String())
				}
			}
			if err := run.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-exited:
				t.Fatalf("one Ctrl+C ended Flock with %v while it was %s:\n%s", err, tc.name, out.String())
			case <-time.After(300 * time.Millisecond):
			}
			close(hold)
			if err := <-exited; err == nil || run.ProcessState.ExitCode() != tc.want {
				t.Errorf("Flock ended with %v %d, want %d:\n%s", err, run.ProcessState.ExitCode(), tc.want, out.String())
			}
			if got := r.daemon.asked(); !slices.Equal(got, append(askedCalls(run.Process.Pid), dropCall(runDatabase))) {
				t.Errorf("the daemon was asked %+v: the database must be dropped", got)
			}
			if ran := r.ran(t); (len(ran) > 0) != (tc.during == "drop") {
				t.Errorf("the tests ran with %q", ran)
			}
		})
	}
}
