package testdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"flock/internal/worktree"
)

// fakeServer is a database server that keeps its databases' names, in order like the real ones.
type fakeServer struct {
	databases []string
	fail      error // what Create returns
}

func (s *fakeServer) Create(_ context.Context, name string) error {
	if s.fail != nil {
		return s.fail
	}
	if slices.Contains(s.databases, name) {
		return ErrExists
	}
	s.databases = append(s.databases, name)
	return nil
}

func (s *fakeServer) Drop(_ context.Context, name string) error {
	s.databases = slices.DeleteFunc(s.databases, func(d string) bool { return d == name })
	return nil
}

func (s *fakeServer) Databases(context.Context) ([]string, error) {
	return slices.Clone(s.databases), nil
}

// remembered is the file a Manager remembers the databases it makes in, a new one for a test.
func remembered(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test-databases.json")
}

// manager is a Manager of server for pgsql on 5432 and of no other, which tells with alive the
// processes that run, and remembers what it makes in file.
func manager(t *testing.T, server Server, alive func(int) bool, file string) *Manager {
	t.Helper()
	return New(func(engine string, port int) (Server, error) {
		if engine == PgSQL && port == 5432 {
			return server, nil
		}
		return nil, &NotRunError{Why: "Flock runs no " + engine + " server on port " + strconv.Itoa(port)}
	}, alive, file)
}

func never(int) bool { return false }

// remember makes Flock know the databases names as ones it made for runs.
func remember(t *testing.T, m *Manager, names ...string) {
	t.Helper()
	if err := m.made.add(names...); err != nil {
		t.Fatal(err)
	}
}

func TestNameKeepsRunsApartAndWithinPostgresLimit(t *testing.T) {
	name, prefix := Name("Acme-Shop", "_00012345_ab12cd34")
	if name != "acme_shop_testing_00012345_ab12cd34" || prefix != "acme_shop_testing_" {
		t.Fatalf("got %q, %q", name, prefix)
	}

	// Whatever a project's database is called, the name, with what parallel testing adds for a
	// worker, stays within PostgreSQL's 63 characters and is still told apart as a run's; kept or
	// not, the runs of a project share one prefix, and projects stay apart.
	const longestTag = "_keep_0000000000_ffffffff"
	for length := 1; length <= 120; length++ {
		parent := strings.Repeat("a", length)
		kept, keptPrefix := Name(parent, longestTag)
		plain, plainPrefix := Name(parent, "_00012345_ffffffff")
		other, _ := Name(parent+"x", longestTag)
		for _, name := range []string{kept, plain} {
			if len(name)+len("_test_99999") > 63 {
				t.Fatalf("a project database of %d characters: %s and a worker's don't fit", length, name)
			}
			for _, of := range []string{name, name + "_test_99999"} {
				r, ok := runOf(of)
				if !ok || r.prefix != keptPrefix || r.kept != strings.Contains(name, "_keep_") {
					t.Fatalf("%s: got %+v %v, want the prefix %q", of, r, ok, keptPrefix)
				}
			}
		}
		if plainPrefix != keptPrefix || strings.HasPrefix(other, keptPrefix) {
			t.Fatalf("a project database of %d characters: prefixes %q, %q and %q", length, plainPrefix, keptPrefix, other)
		}
	}
}

func TestRunOfTellsRunDatabasesFromEveryOtherName(t *testing.T) {
	for name, want := range map[string]run{
		"myapp_testing_00012345_ab12cd34":                  {prefix: "myapp_testing_", pid: "00012345"},
		"myapp_testing_00012345_ab12cd34_test_1":           {prefix: "myapp_testing_", pid: "00012345", worker: true},
		"myapp_testing_999999999999_ab12cd34":              {prefix: "myapp_testing_", pid: "999999999999"},
		"myapp_testing_keep_00012345_ab12cd34":             {prefix: "myapp_testing_", pid: "00012345", kept: true},
		"myapp_testing_keep_00012345_ab12cd34_test_2":      {prefix: "myapp_testing_", pid: "00012345", kept: true, worker: true},
		"myapp_keep_testing_00012345_ab12cd34":             {prefix: "myapp_keep_testing_", pid: "00012345"},
		"myapp_keep_testing_keep_00012345_ab12cd34":        {prefix: "myapp_keep_testing_", pid: "00012345", kept: true},
		"acme_20260118_deadbeef_testing_00012345_ab12cd34": {prefix: "acme_20260118_deadbeef_testing_", pid: "00012345"},
	} {
		got, ok := runOf(name)
		if !ok || got != want {
			t.Errorf("%q: got %+v %v, want %+v", name, got, ok, want)
		}
	}
	// Names that are no run's database.
	for _, name := range []string{
		"myapp_testing_00012345_ab12cd34_test_x", "myapp_testing_00012345_ab12cd34_test_", "myapp_testing_00012345_ab12cd341",
		"myapp_testing_00012345_AB12CD34", "myapp_testing_00012345_keep_ab12cd34", "myapp_testing_12345_ab12cd34",
		"myapp_testing_ab12cd34", "myapp_testing_00012345", "myapp_testing_00012345_ab12cd34_extra",
		"myapp_testing_00012345_ab12cd34_test_1_x", "myapp_testing_keep_", "mysql", "",
	} {
		if got, ok := runOf(name); ok {
			t.Errorf("%q: got %+v, want no run's database", name, got)
		}
	}
}

func TestCreateNamesTheDatabaseAfterTheProjectAndTheRun(t *testing.T) {
	server := &fakeServer{}
	m := manager(t, server, never, remembered(t))
	db, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5432, Database: "Acme Shop", PID: 12345})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^acme_shop_testing_00012345_[0-9a-f]{8}$`).MatchString(db.Name) || db.Prefix != "acme_shop_testing_" {
		t.Fatalf("got %+v", db)
	}
	if !slices.Contains(server.databases, db.Name) {
		t.Fatalf("the server has %v, not %s", server.databases, db.Name)
	}

	// A process ID is used again: the tag keeps the runs apart.
	again, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5432, Database: "Acme Shop", PID: 12345})
	if err != nil || again.Name == db.Name || again.Prefix != db.Prefix {
		t.Fatalf("second run of one process: %+v %v", again, err)
	}

	// A run that keeps its database says so in its name, under the project's prefix all the same.
	kept, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5432, Database: "Acme Shop", PID: 12345, Keep: true})
	if err != nil || !regexp.MustCompile(`^acme_shop_testing_keep_00012345_[0-9a-f]{8}$`).MatchString(kept.Name) || kept.Prefix != db.Prefix {
		t.Fatalf("a kept run: %+v %v", kept, err)
	}
}

// What Flock makes it remembers, in a file: a daemon that starts again still knows, and so
// still drops, what an earlier one made for a run that was killed.
func TestFlockRemembersTheDatabasesItMakes(t *testing.T) {
	server := &fakeServer{}
	file := remembered(t)
	m := manager(t, server, func(int) bool { return true }, file)
	ctx := context.Background()
	db, err := m.Create(ctx, Request{Engine: PgSQL, Port: 5432, Database: "acme", PID: 12345})
	if err != nil {
		t.Fatal(err)
	}
	// While the run goes on, nothing drops its database.
	if dropped, err := m.Sweep(ctx, Request{Engine: PgSQL, Port: 5432, Prefix: db.Prefix}); err != nil || len(dropped) != 0 {
		t.Fatalf("a run that goes on: dropped %v %v", dropped, err)
	}

	// Flock starts again: it still knows the database, and drops it once the run is gone.
	restarted := manager(t, server, never, file)
	if made, err := restarted.made.has(db.Name); err != nil || !made {
		t.Fatalf("after a restart: known %v %v", made, err)
	}
	server.databases = append(server.databases, db.Name+"_test_1", "acme")
	if dropped, err := restarted.Sweep(ctx, Request{Engine: PgSQL, Port: 5432, Prefix: db.Prefix}); err != nil ||
		strings.Join(dropped, " ") != db.Name+"_test_1 "+db.Name {
		t.Fatalf("a killed run: dropped %v %v", dropped, err)
	}
	if !slices.Equal(server.databases, []string{"acme"}) {
		t.Fatalf("the server has %v", server.databases)
	}
	// That it is forgotten is written down too.
	again := manager(t, server, never, file)
	if known, err := again.made.of(""); err != nil || len(known) != 0 {
		t.Fatalf("Flock still remembers %v %v", known, err)
	}
}

func TestCreateRefusesWhatItCanActOn(t *testing.T) {
	server := &fakeServer{}
	m := manager(t, server, never, remembered(t))
	for _, req := range []Request{
		{Engine: "sqlite", Port: 5432, Database: "app", PID: 1},
		{Engine: "", Port: 5432, Database: "app", PID: 1},
		{Engine: PgSQL, Port: 0, Database: "app", PID: 1},
		{Engine: PgSQL, Port: 65536, Database: "app", PID: 1},
		{Engine: PgSQL, Port: 5432, Database: " ", PID: 1},
		{Engine: PgSQL, Port: 5432, Database: "app", PID: 0},
		{Engine: PgSQL, Port: 5432, Database: "app", PID: maxPID + 1},
	} {
		if _, err := m.Create(context.Background(), req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: got %v, want an invalid request", req, err)
		}
	}
	if len(server.databases) != 0 {
		t.Fatalf("nothing must have been made: %v", server.databases)
	}

	// Another program's server on that port, or a stopped one.
	var notRun *NotRunError
	if _, err := m.Create(context.Background(), Request{Engine: MySQL, Port: 3306, Database: "app", PID: 1}); !errors.As(err, &notRun) {
		t.Fatalf("mysql on 3306: got %v", err)
	}
	if _, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5433, Database: "app", PID: 1}); !errors.As(err, &notRun) {
		t.Fatalf("pgsql on 5433: got %v", err)
	}

	// A database Flock didn't make is never used.
	server.fail = ErrExists
	if _, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5432, Database: "app", PID: 1}); !errors.Is(err, ErrExists) {
		t.Fatalf("existing: got %v", err)
	}
}

// A database Flock can't remember must not stay: nothing would ever sweep it.
func TestCreateLeavesNothingItCantRemember(t *testing.T) {
	server := &fakeServer{}
	m := New(func(string, int) (Server, error) { return server, nil }, never, filepath.Join(t.TempDir(), "gone", "test-databases.json"))
	_, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5432, Database: "app", PID: 1})
	if err == nil || !strings.Contains(err.Error(), "can't be written") {
		t.Fatalf("got %v, want the file's error", err)
	}
	if len(server.databases) != 0 {
		t.Fatalf("the server has %v", server.databases)
	}
}

func TestDropDropsTheRunsDatabaseAndItsParallelWorkersOnly(t *testing.T) {
	const kept = "myapp_testing_keep_00012345_ab12cd34"
	const own = "myapp_testing_00012345_ab12cd34"
	server := &fakeServer{databases: []string{
		"myapp", "other_testing_00012345_ab12cd34", kept, kept + "_test_1",
		own, own + "_test_1", own + "_test_12",
		"myapp_testing_00012345_ab12cd341", "myapp_testing_00012345_ab12cd34_test_backup",
	}}
	m := manager(t, server, never, remembered(t))
	remember(t, m, kept, own)
	dropped, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: own})
	if err != nil || strings.Join(dropped, " ") != own+"_test_1 "+own+"_test_12 "+own {
		t.Fatalf("got %v %v", dropped, err)
	}
	if want := []string{"myapp", "other_testing_00012345_ab12cd34", kept, kept + "_test_1", "myapp_testing_00012345_ab12cd341", "myapp_testing_00012345_ab12cd34_test_backup"}; !slices.Equal(server.databases, want) {
		t.Fatalf("the server has %v, want %v", server.databases, want)
	}

	// Again: what is gone is not an error.
	if dropped, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: own}); err != nil || len(dropped) != 0 {
		t.Fatalf("again: got %v %v", dropped, err)
	}

	// A kept database goes when it is dropped by name, with its workers'.
	if dropped, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: kept}); err != nil || strings.Join(dropped, " ") != kept+"_test_1 "+kept {
		t.Fatalf("a kept run's: got %v %v", dropped, err)
	}
	if slices.Contains(server.databases, kept) {
		t.Fatalf("%s is still on the server: %v", kept, server.databases)
	}

	// Only the database of a run Flock made names what to drop.
	for _, name := range []string{"mysql", "myapp", "myapp_testing_00012345_ab12cd34_test_1", "myapp_testing_00012345_ab12cd341", ""} {
		if _, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: name}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: got %v, want an invalid request", name, err)
		}
	}
	if _, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: "other_testing_00012345_ab12cd34"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "didn't make") {
		t.Errorf("a database Flock didn't make: got %v, want it left alone", err)
	}
	var notRun *NotRunError
	if _, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5433, Name: own}); !errors.As(err, &notRun) {
		t.Fatalf("pgsql on 5433: got %v", err)
	}
	if want := []string{"myapp", "other_testing_00012345_ab12cd34", "myapp_testing_00012345_ab12cd341", "myapp_testing_00012345_ab12cd34_test_backup"}; !slices.Equal(server.databases, want) {
		t.Fatalf("nothing else must have been dropped: %v", server.databases)
	}
}

func TestSweepDropsTheDatabasesOfKilledRuns(t *testing.T) {
	server := &fakeServer{databases: []string{
		"myapp_testing_11111111_aaaaaaaa", // its run goes on
		"myapp_testing_22222222_bbbbbbbb", // its run was killed
		"myapp_testing_22222222_bbbbbbbb_test_1",
		"myapp_testing_22222222_bbbbbbbb_test_3",
		"myapp_testing_keep_33333333_cccccccc", // a killed run asked to keep its database
		"myapp_testing_keep_33333333_cccccccc_test_1",
		"myapp_testing_44444444_dddddddd", // shaped like a run's, but not one Flock made
		"myapp_testing_20260118_deadbeef", // a worktree's: branch testing/20260118/deadbeef
		"myapp_testing_backup",            // not a run's database, whatever it starts with
		"other_testing_22222222_eeeeeeee",
		"myapp_testing_x22222222_dddddddd",
	}}
	m := manager(t, server, func(pid int) bool { return pid == 11111111 }, remembered(t))
	remember(t, m,
		"myapp_testing_11111111_aaaaaaaa", "myapp_testing_22222222_bbbbbbbb", "myapp_testing_keep_33333333_cccccccc",
		"other_testing_22222222_eeeeeeee", "myapp_testing_55555555_ffffffff", // the last is gone from the server already
	)
	dropped, err := m.Sweep(context.Background(), Request{Engine: PgSQL, Port: 5432, Prefix: "myapp_testing_"})
	if err != nil || strings.Join(dropped, " ") != "myapp_testing_22222222_bbbbbbbb_test_1 myapp_testing_22222222_bbbbbbbb_test_3 myapp_testing_22222222_bbbbbbbb" {
		t.Fatalf("got %v %v", dropped, err)
	}
	// A worktree's and a database Flock never made stay, whatever they look like.
	want := []string{
		"myapp_testing_11111111_aaaaaaaa", "myapp_testing_keep_33333333_cccccccc", "myapp_testing_keep_33333333_cccccccc_test_1",
		"myapp_testing_44444444_dddddddd", "myapp_testing_20260118_deadbeef", "myapp_testing_backup",
		"other_testing_22222222_eeeeeeee", "myapp_testing_x22222222_dddddddd",
	}
	if !slices.Equal(server.databases, want) {
		t.Fatalf("the server has %v, want %v", server.databases, want)
	}
	// What is gone is forgotten; what stays is remembered.
	if known, err := m.made.of("myapp_testing_"); err != nil || strings.Join(known, " ") != "myapp_testing_11111111_aaaaaaaa myapp_testing_keep_33333333_cccccccc" {
		t.Fatalf("Flock remembers %v %v", known, err)
	}

	// Another project's prefix takes its own dead run, and leaves the first project's databases.
	if dropped, err := m.Sweep(context.Background(), Request{Engine: PgSQL, Port: 5432, Prefix: "other_testing_"}); err != nil || strings.Join(dropped, " ") != "other_testing_22222222_eeeeeeee" {
		t.Fatalf("other project: got %v %v", dropped, err)
	}
	want = slices.DeleteFunc(want, func(name string) bool { return name == "other_testing_22222222_eeeeeeee" })
	if !slices.Equal(server.databases, want) {
		t.Fatalf("the server has %v, want %v", server.databases, want)
	}
	for _, prefix := range []string{"", "myapp_testing", "_", "Myapp_testing_", "myapp_testing_%", "my app_"} {
		if _, err := m.Sweep(context.Background(), Request{Engine: PgSQL, Port: 5432, Prefix: prefix}); !errors.Is(err, ErrInvalid) {
			t.Errorf("prefix %q: got %v, want an invalid request", prefix, err)
		}
	}
	var notRun *NotRunError
	if _, err := m.Sweep(context.Background(), Request{Engine: MariaDB, Port: 3306, Prefix: "myapp_testing_"}); !errors.As(err, &notRun) {
		t.Fatalf("mariadb on 3306: got %v", err)
	}
}

// A file of remembered databases Flock can't read stops it: it would go on not knowing what is
// its own to drop.
func TestAFlockThatCantReadWhatItMadeDropsNothing(t *testing.T) {
	server := &fakeServer{databases: []string{"myapp_testing_22222222_bbbbbbbb"}}
	m := manager(t, server, never, remembered(t))
	if err := os.WriteFile(m.made.path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, ask := range map[string]func() error{
		"sweep": func() error {
			_, err := m.Sweep(context.Background(), Request{Engine: PgSQL, Port: 5432, Prefix: "myapp_testing_"})
			return err
		},
		"drop": func() error {
			_, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: "myapp_testing_22222222_bbbbbbbb"})
			return err
		},
		"make": func() error {
			_, err := m.Create(context.Background(), Request{Engine: PgSQL, Port: 5432, Database: "myapp", PID: 1})
			return err
		},
	} {
		if err := ask(); err == nil || !strings.Contains(err.Error(), "can't be read") {
			t.Errorf("%s: got %v, want the file's error", name, err)
		}
	}
	if !slices.Equal(server.databases, []string{"myapp_testing_22222222_bbbbbbbb"}) {
		t.Fatalf("the server has %v", server.databases)
	}
}

// The names Flock gives are the only ones the servers see: a name with a quote or a space can't
// reach an engine through a request.
func TestEveryNameFlockGivesIsOneEnginesTakeUnquoted(t *testing.T) {
	if worktree.DatabaseChars("Acme Shop'; DROP DATABASE postgres; --") != "acme_shop___drop_database_postgres____" {
		t.Fatal("a project's database is named with characters engines take unquoted")
	}
	name, prefix := Name("Acme Shop'; --", "_00012345_ab12cd34")
	if strings.ContainsAny(name, "' ;") || strings.ContainsAny(prefix, "' ;") {
		t.Fatalf("got %q %q", name, prefix)
	}
}

func TestProcessAliveTellsThisRunAndNoImpossibleOne(t *testing.T) {
	if !ProcessAlive(os.Getpid()) {
		t.Fatal("this process runs")
	}
	for _, pid := range []int{-1, 0, maxPID + 1} {
		if ProcessAlive(pid) {
			t.Errorf("process %d: no process is numbered so", pid)
		}
	}
}
