// Package testdb gives a test run a database of its own, so test runs in other worktrees or
// sessions never share one, and drops it when the run ends.
//
// A run registers its database in a directory of Flock's (one per database server) with a file
// it keeps locked while it runs; the tests inherit the lock, so it lasts as long as they do. A
// database whose file nobody holds belongs to a run that ended without cleaning up (killed, or the
// machine stopped): the next run drops it. Databases without such a file are never touched, so
// the ones Flock didn't make are safe.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"flock/internal/dbserver"
)

// Server is the database server a run gets its database in.
type Server interface {
	// Create makes an empty database; an error wrapping dbserver.ErrExists when there is one.
	Create(ctx context.Context, name string) error
	// Drop drops the database; one that doesn't exist is not an error.
	Drop(ctx context.Context, name string) error
	// Databases lists the server's databases.
	Databases(ctx context.Context) ([]string, error)
}

// maxName keeps a run's database name short enough for PostgreSQL's 63 bytes with the suffix
// Laravel adds for each parallel process ("_test_999").
const maxName = 63 - len("_test_999")

// setupGrace is how long a registration file may stay empty: the run that created it is still
// about to lock it and write its database's name.
const setupGrace = time.Minute

// attempts is how many names a run tries when the one it picks is taken.
const attempts = 3

// Name is the database of the run of process pid, for a test database named base (phpunit.xml's
// DB_DATABASE): <base>_testing_p<pid>, then _<tag> when tag isn't "", in the characters every
// engine takes unquoted.
func Name(base string, pid int, tag string) string {
	clean := strings.Trim(dbserver.Identifier(base, len(base), ""), "_")
	if clean == "" {
		clean = "flock"
	}
	if !strings.HasSuffix(clean, "_testing") {
		clean += "_testing"
	}
	suffix := "_p" + strconv.Itoa(pid)
	if tag != "" {
		suffix += "_" + tag
	}
	return dbserver.Identifier(clean, maxName-len(suffix), clean) + suffix
}

// Belongs reports whether database db is the run's (run) or one Laravel made for one of its
// parallel processes (<run>_test_<n>).
func Belongs(run, db string) bool {
	if db == run {
		return true
	}
	n, ok := strings.CutPrefix(db, run+"_test_")
	if !ok || n == "" {
		return false
	}
	for _, r := range n {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Run is a test run's database, registered while the run lasts.
type Run struct {
	Name   string
	server Server
	file   *os.File // the registration, locked
	path   string
}

// Start drops the databases of earlier runs that ended without cleaning up, then creates the
// database of this run (process pid) for a test database named base. dir is where the server's
// runs register (one directory per server). Problems dropping old databases are written to log;
// they don't stop the run.
func Start(ctx context.Context, dir string, srv Server, base string, pid int, log io.Writer) (*Run, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := Sweep(ctx, dir, srv); err != nil {
		fmt.Fprintf(log, "flock test: %v\n", err)
	}

	// The name with the process number is taken when a database by that name was kept (--keep),
	// or couldn't be dropped yet: another name then.
	var err error
	for i := range attempts {
		tag := ""
		if i > 0 {
			tag = randomTag()
		}
		var r *Run
		r, err = start(ctx, dir, srv, Name(base, pid, tag))
		if !errors.Is(err, dbserver.ErrExists) {
			return r, err
		}
	}
	return nil, err
}

func start(ctx context.Context, dir string, srv Server, name string) (*Run, error) {
	path := filepath.Join(dir, name+".lock")
	f, err := register(path)
	if err != nil {
		return nil, fmt.Errorf("register the test database %s: %w", name, err)
	}
	r := &Run{Name: name, server: srv, file: f, path: path}
	if _, err := f.WriteString(name); err != nil {
		r.release(true)
		return nil, fmt.Errorf("register the test database %s: %w", name, err)
	}

	// Databases of parallel processes by this name, left by a run that wasn't registered: they
	// aren't this run's, and Close would drop them.
	dbs, err := srv.Databases(ctx)
	if err != nil {
		r.release(true)
		return nil, fmt.Errorf("list the databases: %w", err)
	}
	for _, db := range dbs {
		if Belongs(name, db) {
			r.release(true)
			return nil, fmt.Errorf("create the test database %s: %w", name, dbserver.ErrExists)
		}
	}

	if err := srv.Create(ctx, name); err != nil {
		// Unless the name was taken, the database may exist even so (the connection broke after
		// the server made it): the registration then stays, for the next run to drop it.
		r.release(errors.Is(err, dbserver.ErrExists))
		return nil, fmt.Errorf("create the test database %s: %w", name, err)
	}
	return r, nil
}

// register creates the registration at path and locks it; an error wrapping dbserver.ErrExists
// when there is one already.
func register(path string) (*os.File, error) {
	for range attempts {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			return nil, dbserver.ErrExists
		}
		if err != nil {
			return nil, err
		}
		// Blocks while a sweep holds the new, still empty file; it leaves an empty file alone.
		if err := lock(f, true); err != nil {
			f.Close()
			_ = os.Remove(path)
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		// When this run paused for longer than setupGrace before locking it, a sweep may have
		// removed the empty file meanwhile: then make it again.
		created, err := f.Stat()
		if err == nil {
			if current, statErr := os.Stat(path); statErr == nil && os.SameFile(created, current) {
				return f, nil
			}
		}
		_ = unlock(f)
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%s keeps being removed", path)
}

func randomTag() string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Lock is the locked registration. Handing it to the tests keeps the run's databases from being
// swept while they still run, even when flock itself is killed.
func (r *Run) Lock() *os.File { return r.file }

// Close ends the run, once the tests are over. Unless keep, it drops the run's databases; when
// that fails, the registration stays for the next run to drop them. With keep, the databases stay
// and are no longer Flock's: no run drops them.
func (r *Run) Close(ctx context.Context, keep bool) error {
	if keep {
		// Emptied before it is unlocked: a sweep that opened it already then finds no database
		// to drop.
		if err := r.file.Truncate(0); err != nil {
			r.release(false)
			return fmt.Errorf("keep the test database %s: %w", r.Name, err)
		}
		r.release(true)
		return nil
	}
	err := dropAll(ctx, r.server, r.Name)
	r.release(err == nil)
	return err
}

// release unlocks the registration, and removes it when remove is set.
func (r *Run) release(remove bool) {
	_ = unlock(r.file)
	_ = r.file.Close()
	if remove {
		_ = os.Remove(r.path)
	}
}

// Sweep drops the databases of the runs registered in dir that ended without cleaning up: those
// whose registration no process holds.
func Sweep(ctx context.Context, dir string, srv Server) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lock") {
			continue
		}
		if err := sweepOne(ctx, srv, filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func sweepOne(ctx context.Context, srv Server, path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil // another sweep removed it
	}
	if err != nil {
		return err
	}
	return sweepOpened(ctx, srv, path, f)
}

// sweepOpened is sweepOne once the file at path is open (f); it closes f.
func sweepOpened(ctx context.Context, srv Server, path string, f *os.File) error {
	if lock(f, false) != nil {
		f.Close()
		return nil // its run is still going
	}
	// Unlocked and closed before removing it, which Windows needs. On Windows the removal fails
	// while another sweep has the file open; that sweep, or a later one, removes it.
	done := func(remove bool) {
		_ = unlock(f)
		f.Close()
		if remove {
			_ = os.Remove(path)
		}
	}

	// Between opening and locking it, another sweep may have dropped its databases and removed
	// it, and a new run made a file by that name: then this one isn't that run's.
	opened, err := f.Stat()
	if err != nil {
		done(false)
		return err
	}
	if current, err := os.Stat(path); err != nil || !os.SameFile(opened, current) {
		done(false)
		return nil
	}

	data, err := io.ReadAll(f)
	if err != nil {
		done(false)
		return err
	}
	name := strings.TrimSpace(string(data))
	if name == "" {
		// A run that is starting (it locks the file next), or one that died while doing so,
		// which never got to create its database.
		done(time.Since(opened.ModTime()) > setupGrace)
		return nil
	}
	if name+".lock" != filepath.Base(path) {
		done(false)
		return fmt.Errorf("%s doesn't name its database: left alone", path)
	}
	if err := dropAll(ctx, srv, name); err != nil {
		done(false)
		return fmt.Errorf("drop the test database %s of a run that ended: %w", name, err)
	}
	done(true)
	return nil
}

// dropAll drops the run's database and the ones Laravel made for its parallel processes.
func dropAll(ctx context.Context, srv Server, run string) error {
	dbs, err := srv.Databases(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, db := range dbs {
		if Belongs(run, db) {
			if err := srv.Drop(ctx, db); err != nil {
				errs = append(errs, fmt.Errorf("drop %s: %w", db, err))
			}
		}
	}
	return errors.Join(errs...)
}
