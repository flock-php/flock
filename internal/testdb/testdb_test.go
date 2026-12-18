package testdb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"flock/internal/dbserver"
)

func TestName(t *testing.T) {
	tests := []struct{ base, want string }{
		{"myapp_testing", "myapp_testing_p42"},
		{"myapp", "myapp_testing_p42"},
		{"My-App.Testing", "my_app_testing_p42"},
		{"", "flock_testing_p42"},
		{"__", "flock_testing_p42"},
	}
	for _, tt := range tests {
		if got := Name(tt.base, 42, ""); got != tt.want {
			t.Errorf("Name(%q) = %q, want %q", tt.base, got, tt.want)
		}
	}

	long := Name(strings.Repeat("a", 80), 4194304, "")
	if len(long) > maxName || !strings.HasSuffix(long, "_p4194304") {
		t.Errorf("long name %q (%d bytes)", long, len(long))
	}
	if len(long+"_test_999") > 63 {
		t.Errorf("%q leaves no room for Laravel's parallel suffix", long)
	}
	if other := Name(strings.Repeat("a", 79)+"b", 4194304, ""); other == long {
		t.Error("long names that differ must stay different")
	}
	tagged := Name(strings.Repeat("a", 80), 4194304, "beef")
	if len(tagged) > maxName || !strings.HasSuffix(tagged, "_p4194304_beef") {
		t.Errorf("tagged name %q (%d bytes)", tagged, len(tagged))
	}
	if got := Name("app", 7, "beef"); got != "app_testing_p7_beef" {
		t.Errorf("tagged: %q", got)
	}
}

func TestBelongs(t *testing.T) {
	run := "app_testing_p42"
	for db, want := range map[string]bool{
		"app_testing_p42":          true,
		"app_testing_p42_test_1":   true,
		"app_testing_p42_test_14":  true,
		"app_testing_p42_test_":    false,
		"app_testing_p42_test_1a":  false,
		"app_testing_p420":         false,
		"app_testing_p4":           false,
		"app_testing_p42_other":    false,
		"app_testing_p42_test_1_x": false,
		"app_testing":              false,
	} {
		if got := Belongs(run, db); got != want {
			t.Errorf("Belongs(%q, %q) = %v, want %v", run, db, got, want)
		}
	}
}

// fakeServer is a database server in memory.
type fakeServer struct {
	mu        sync.Mutex
	dbs       []string
	dropErr   error
	createErr error // returned after creating the database, as when the connection breaks
}

func (s *fakeServer) Create(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Contains(s.dbs, name) {
		return fmt.Errorf("%w: %s", dbserver.ErrExists, name)
	}
	s.dbs = append(s.dbs, name)
	return s.createErr
}

func (s *fakeServer) Drop(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dropErr != nil {
		return s.dropErr
	}
	s.dbs = slices.DeleteFunc(s.dbs, func(db string) bool { return db == name })
	return nil
}

func (s *fakeServer) Databases(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dbs), nil
}

func (s *fakeServer) has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.dbs, name)
}

func TestRunDropsItsDatabases(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{dbs: []string{"app", "app_testing_p1_other"}}

	run, err := Start(ctx, dir, srv, "app", 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !srv.has("app_testing_p1") {
		t.Fatal("the run's database wasn't created")
	}
	// Laravel's databases for --parallel.
	_ = srv.Create(ctx, "app_testing_p1_test_1")
	_ = srv.Create(ctx, "app_testing_p1_test_2")

	if err := run.Close(ctx, false); err != nil {
		t.Fatal(err)
	}
	want := []string{"app", "app_testing_p1_other"}
	if got, _ := srv.Databases(ctx); !slices.Equal(got, want) {
		t.Fatalf("databases %v, want %v", got, want)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the registration stays: %v", entries)
	}
}

func TestRunKeep(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{}

	run, err := Start(ctx, dir, srv, "app", 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := run.Close(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(ctx, dir, srv); err != nil {
		t.Fatal(err)
	}
	if !srv.has("app_testing_p1") {
		t.Fatal("a kept database must never be swept")
	}
}

func TestSweepDropsOnlyEndedRuns(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{dbs: []string{"ended_testing_p1", "ended_testing_p1_test_1", "mine_testing_p9"}}

	// A run that ended without cleaning up: its registration is there, nobody holds it.
	if err := os.WriteFile(filepath.Join(dir, "ended_testing_p1.lock"), []byte("ended_testing_p1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A run that still goes.
	live, err := Start(ctx, dir, srv, "live", 2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close(ctx, false)

	if err := Sweep(ctx, dir, srv); err != nil {
		t.Fatal(err)
	}
	if srv.has("ended_testing_p1") || srv.has("ended_testing_p1_test_1") {
		t.Error("the ended run's databases stay")
	}
	if !srv.has("live_testing_p2") {
		t.Error("a running run's database was dropped")
	}
	if !srv.has("mine_testing_p9") {
		t.Error("a database Flock didn't register was dropped")
	}
	if _, err := os.Stat(filepath.Join(dir, "ended_testing_p1.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the ended run's registration stays")
	}
}

func TestSweepLeavesARunThatStarts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{dbs: []string{"new_testing_p3"}}

	// Created, not yet locked and named: a run that is starting.
	path := filepath.Join(dir, "new_testing_p3.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Sweep(ctx, dir, srv); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("a run that is starting lost its registration")
	}

	// Still empty long after: its run died before creating a database.
	old := time.Now().Add(-2 * setupGrace)
	_ = os.Chtimes(path, old, old)
	if err := Sweep(ctx, dir, srv); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an abandoned empty registration stays")
	}
	if !srv.has("new_testing_p3") {
		t.Fatal("an empty registration names no database to drop")
	}
}

func TestFailedDropIsRetried(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{}

	run, err := Start(ctx, dir, srv, "app", 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	srv.dropErr = errors.New("server gone")
	if err := run.Close(ctx, false); err == nil {
		t.Fatal("a failed drop must be reported")
	}
	if _, err := os.Stat(filepath.Join(dir, "app_testing_p1.lock")); err != nil {
		t.Fatal("the registration must stay for the next run")
	}

	srv.dropErr = nil
	if err := Sweep(ctx, dir, srv); err != nil {
		t.Fatal(err)
	}
	if srv.has("app_testing_p1") {
		t.Fatal("the next sweep must drop it")
	}
}

func TestStartPicksAnotherNameWhenTaken(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// Kept with --keep by an earlier run of the same process number: not Flock's any more.
	srv := &fakeServer{dbs: []string{"app_testing_p1"}}

	run, err := Start(ctx, dir, srv, "app", 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(run.Name, "app_testing_p1_") || !srv.has(run.Name) {
		t.Fatalf("the run got %q", run.Name)
	}
	if err := run.Close(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !srv.has("app_testing_p1") {
		t.Fatal("the kept database was dropped")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a taken name leaves a registration: %v", entries)
	}
}

func TestSweepSkipsARegistrationReplacedMeanwhile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{dbs: []string{"app_testing_p1"}}
	path := filepath.Join(dir, "app_testing_p1.lock")

	// A sweep opens an ended run's file...
	if err := os.WriteFile(path, []byte("app_testing_p1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// ...meanwhile another sweep drops its database and removes it, and a new run of the same
	// process number registers the same name and holds it.
	if runtime.GOOS == "windows" {
		t.Skip("Windows doesn't remove a file another handle has open")
	}
	stale, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	live, err := Start(ctx, dir, srv, "app", 2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close(ctx, false)
	if err := os.Rename(live.path, path); err != nil {
		t.Fatal(err)
	}
	live.path = path

	if err := sweepOpened(ctx, srv, path, stale); err != nil {
		t.Fatal(err)
	}
	if !srv.has("app_testing_p1") {
		t.Fatal("the sweep dropped a database through a file it opened before it was replaced")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("the sweep removed the new run's registration")
	}
}

func TestStartLeavesParallelDatabasesItDidntMake(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	orphan := Name("app", 1, "") + "_test_1"
	srv := &fakeServer{dbs: []string{orphan}}

	run, err := Start(ctx, dir, srv, "app", 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if run.Name == Name("app", 1, "") {
		t.Fatalf("took %s although %s exists", run.Name, orphan)
	}
	if err := run.Close(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !srv.has(orphan) {
		t.Fatalf("%s was dropped", orphan)
	}
}

func TestUncertainCreateStaysRegistered(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srv := &fakeServer{createErr: errors.New("connection reset")}

	if _, err := Start(ctx, dir, srv, "app", 1, io.Discard); err == nil {
		t.Fatal("want the create error")
	}
	name := Name("app", 1, "")
	if !srv.has(name) {
		t.Fatalf("the fake server should have made %s", name)
	}

	// The next run drops it.
	srv.createErr = nil
	run, err := Start(ctx, dir, srv, "app", 2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close(ctx, false)
	if srv.has(name) {
		t.Fatalf("%s is left after the next run", name)
	}
}
