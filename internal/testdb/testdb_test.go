package testdb

import (
	"context"
	"errors"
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

// manager is one of server for pgsql on 5432, and of no other: alive tells the processes that run.
func manager(server Server, alive func(int) bool) *Manager {
	return New(func(engine string, port int) (Server, error) {
		if engine == PgSQL && port == 5432 {
			return server, nil
		}
		return nil, &NotRunError{Why: "Flock runs no " + engine + " server on port " + strconv.Itoa(port)}
	}, alive)
}

func never(int) bool { return false }

func TestNameKeepsRunsApartAndWithinPostgresLimit(t *testing.T) {
	name, prefix := Name("Acme-Shop", "_00012345_ab12cd34")
	if name != "acme_shop_testing_00012345_ab12cd34" || prefix != "acme_shop_testing_" {
		t.Fatalf("got %q, %q", name, prefix)
	}
	if !strings.HasPrefix(name, prefix) {
		t.Fatalf("%s doesn't start with its prefix %s", name, prefix)
	}

	// A long project database is cut: the name stays within 63, kept or not, under one prefix,
	// and projects stay apart.
	long := strings.Repeat("acme", 20)
	const keptTag = "_keep_00012345_ffffffff"
	name, prefix = Name(long, keptTag)
	other, _ := Name(long+"x", keptTag)
	plain, plainPrefix := Name(long, "_00012345_ffffffff")
	if len(name) != 63 || len(plain) > 63 || !strings.HasPrefix(name, prefix) || plainPrefix != prefix || prefix == other[:len(prefix)] {
		t.Fatalf("long names: got %q (prefix %q) and %q (prefix %q), other %q", name, prefix, plain, plainPrefix, other)
	}
	for _, name := range []string{name, plain} {
		if r, ok := runOf(name); !ok || r.prefix != prefix || r.kept != strings.Contains(name, "_keep_") {
			t.Fatalf("%s: got %+v %v, want the prefix %q", name, r, ok, prefix)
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
		"myapp_testing_keep_12345_ab12cd34":                {},
		"myapp_testing_keep_00012345_ab12cd341":            {},
		"myapp_testing_keep_00012345":                      {},
		"myapp_testing_keep":                               {},
	} {
		got, ok := runOf(name)
		if ok == (want == run{}) || got != want {
			t.Errorf("%q: got %+v %v, want %+v %v", name, got, ok, want, want != run{})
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
	m := manager(server, never)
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

func TestCreateRefusesWhatItCanActOn(t *testing.T) {
	server := &fakeServer{}
	m := manager(server, never)
	for _, req := range []Request{
		{Engine: "sqlite", Port: 5432, Database: "app", PID: 1},
		{Engine: "", Port: 5432, Database: "app", PID: 1},
		{Engine: PgSQL, Port: 0, Database: "app", PID: 1},
		{Engine: PgSQL, Port: 65536, Database: "app", PID: 1},
		{Engine: PgSQL, Port: 5432, Database: " ", PID: 1},
		{Engine: PgSQL, Port: 5432, Database: "app", PID: 0},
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

func TestDropDropsTheRunsDatabaseAndItsParallelWorkersOnly(t *testing.T) {
	const kept = "myapp_testing_keep_00012345_ab12cd34"
	server := &fakeServer{databases: []string{
		"myapp", "other_testing_00012345_ab12cd34", kept, kept + "_test_1",
		"myapp_testing_00012345_ab12cd34", "myapp_testing_00012345_ab12cd34_test_1", "myapp_testing_00012345_ab12cd34_test_12",
		"myapp_testing_00012345_ab12cd341", "myapp_testing_00012345_ab12cd34_test_backup",
	}}
	m := manager(server, never)
	dropped, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: "myapp_testing_00012345_ab12cd34"})
	if err != nil || strings.Join(dropped, " ") != "myapp_testing_00012345_ab12cd34 myapp_testing_00012345_ab12cd34_test_1 myapp_testing_00012345_ab12cd34_test_12" {
		t.Fatalf("got %v %v", dropped, err)
	}
	if want := []string{"myapp", "other_testing_00012345_ab12cd34", kept, kept + "_test_1", "myapp_testing_00012345_ab12cd341", "myapp_testing_00012345_ab12cd34_test_backup"}; !slices.Equal(server.databases, want) {
		t.Fatalf("the server has %v, want %v", server.databases, want)
	}

	// A kept database goes when it is dropped by name, with its workers'.
	if dropped, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: kept}); err != nil || strings.Join(dropped, " ") != kept+" "+kept+"_test_1" {
		t.Fatalf("a kept run's: got %v %v", dropped, err)
	}
	if slices.Contains(server.databases, kept) {
		t.Fatalf("%s is still on the server: %v", kept, server.databases)
	}

	// Again: what is gone is not an error.
	if dropped, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: "myapp_testing_00012345_ab12cd34"}); err != nil || len(dropped) != 0 {
		t.Fatalf("again: got %v %v", dropped, err)
	}

	// Only a run's own database names what to drop.
	for _, name := range []string{"mysql", "myapp", "myapp_testing_00012345_ab12cd34_test_1", "myapp_testing_00012345_ab12cd341", ""} {
		if _, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5432, Name: name}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: got %v, want an invalid request", name, err)
		}
	}
	var notRun *NotRunError
	if _, err := m.Drop(context.Background(), Request{Engine: PgSQL, Port: 5433, Name: "myapp_testing_00012345_ab12cd34"}); !errors.As(err, &notRun) {
		t.Fatalf("pgsql on 5433: got %v", err)
	}
	if len(server.databases) != 4 {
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
		"myapp_testing_backup", // not a run's database, whatever it starts with
		"other_testing_22222222_cccccccc",
		"myapp_testing_x22222222_dddddddd",
	}}
	m := manager(server, func(pid int) bool { return pid == 11111111 })
	dropped, err := m.Sweep(context.Background(), Request{Engine: PgSQL, Port: 5432, Prefix: "myapp_testing_"})
	if err != nil || strings.Join(dropped, " ") != "myapp_testing_22222222_bbbbbbbb myapp_testing_22222222_bbbbbbbb_test_1 myapp_testing_22222222_bbbbbbbb_test_3" {
		t.Fatalf("got %v %v", dropped, err)
	}
	want := []string{
		"myapp_testing_11111111_aaaaaaaa", "myapp_testing_keep_33333333_cccccccc", "myapp_testing_keep_33333333_cccccccc_test_1",
		"myapp_testing_backup", "other_testing_22222222_cccccccc", "myapp_testing_x22222222_dddddddd",
	}
	if !slices.Equal(server.databases, want) {
		t.Fatalf("the server has %v, want %v", server.databases, want)
	}

	// Another project's prefix takes its own dead run, and leaves the first project's databases.
	if dropped, err := m.Sweep(context.Background(), Request{Engine: PgSQL, Port: 5432, Prefix: "other_testing_"}); err != nil || strings.Join(dropped, " ") != "other_testing_22222222_cccccccc" {
		t.Fatalf("other project: got %v %v", dropped, err)
	}
	if want := []string{
		"myapp_testing_11111111_aaaaaaaa", "myapp_testing_keep_33333333_cccccccc", "myapp_testing_keep_33333333_cccccccc_test_1",
		"myapp_testing_backup", "myapp_testing_x22222222_dddddddd",
	}; !slices.Equal(server.databases, want) {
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
