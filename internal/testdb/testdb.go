// Package testdb gives the test runs of a project databases of their own on the servers Flock
// runs, so that runs which overlap (two worktrees, two agents) never share one.
package testdb

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"flock/internal/worktree"
)

// Engines, as a project's DB_CONNECTION names them.
const (
	PgSQL   = "pgsql"
	MySQL   = "mysql"
	MariaDB = "mariadb"
)

// ErrInvalid marks an error as the asker's: something in the request Flock can't act on.
var ErrInvalid = errors.New("invalid request")

// ErrExists is a database that exists already: Flock didn't make it, so it is never used.
var ErrExists = worktree.ErrExists

// NotRunError says Flock runs no server for a request: Why says what Flock found there instead.
type NotRunError struct{ Why string }

func (e *NotRunError) Error() string { return e.Why }

// Server is a database server Flock runs.
type Server interface {
	// Create makes an empty database; ErrExists when there is one by that name.
	Create(ctx context.Context, name string) error
	// Drop drops the database, closing its connections; one that is gone is not an error.
	Drop(ctx context.Context, name string) error
	// Databases lists the databases of the server.
	Databases(ctx context.Context) ([]string, error)
}

// Request is what a run asks of the server its project's tests use: Engine ("pgsql", "mysql" or
// "mariadb") on Port, as its .env names them. Create takes Database (the project's), PID (the
// process of the run) and Keep; Drop takes Name (the run's database); Sweep takes Prefix (see
// Database).
type Request struct {
	Engine   string `json:"engine"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	PID      int    `json:"pid"`
	// Keep asks that the run may keep its database, to look at it: sweeps leave it alone, and
	// only a Drop of it by name drops it.
	Keep   bool   `json:"keep,omitempty"`
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
}

// Database is what Create made: the run's database Name, and Prefix, which the databases of every
// run of the project start with, and so tells the ones a killed run left behind.
type Database struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
}

// Manager gives test runs databases on Flock's servers.
type Manager struct {
	// servers is the one Flock runs for an engine on a port, or a *NotRunError.
	servers func(engine string, port int) (Server, error)
	// alive reports whether a process runs, by the ID a run's database is named with.
	alive func(pid int) bool
}

// New is a Manager of Flock's servers (see Manager.servers) that tells a run that goes on from
// one that was killed with alive.
func New(servers func(engine string, port int) (Server, error), alive func(pid int) bool) *Manager {
	return &Manager{servers: servers, alive: alive}
}

// tagLength is the length of the longest tag a run's database's name ends with (see tag). Every
// run of a project gets its name cut for it, kept or not, so that they share one prefix.
const tagLength = len("_keep_00000000_00000000")

// Name is the name of the database of a run of the project's database parent: <parent>_testing_<tag>
// (see tag). prefix is what the run databases of parent start with. A long parent is cut, so that
// the name stays within PostgreSQL's 63 characters (MySQL: 64).
func Name(parent, tag string) (name, prefix string) {
	base := worktree.DatabaseChars(parent) + "_testing"
	if len(base)+tagLength > 63 {
		sum := sha1.Sum([]byte(parent))
		base = base[:63-tagLength-6] + "_" + hex.EncodeToString(sum[:])[:5]
	}
	return base + tag, base + "_"
}

// tag identifies a run in its database's name: the process of the run in at least eight digits,
// which tells a run that was killed from one that goes on, and a random tag, as a process ID is
// used again. A run that keeps its database (see Request.Keep) says so with keep.
func tag(pid int, keep bool) (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	marker := ""
	if keep {
		marker = "keep_"
	}
	return fmt.Sprintf("_%s%08d_%s", marker, pid, hex.EncodeToString(b)), nil
}

// run is what the name of a run's database says of the run.
type run struct {
	prefix string // what the databases of every run of its project start with
	pid    string // the process of the run
	kept   bool   // the run keeps it: sweeps leave it alone
	worker bool   // Laravel's parallel testing made it for a worker (_test_1, _test_2, ...)
}

// runDatabase matches the database of a run: its project's prefix, its tag (see tag) and, for a
// parallel worker's, what Laravel adds. The prefix is taken as short as the rest allows, so that
// one with keep_ or digits in it is still whole.
var runDatabase = regexp.MustCompile(`^([a-z0-9_]+?)_(keep_)?([0-9]{8,})_([0-9a-f]{8})(_test_[0-9]+)?$`)

// runOf is what name says when it is a run's database; ok is false for every other name.
func runOf(name string) (run, bool) {
	m := runDatabase.FindStringSubmatch(name)
	if m == nil {
		return run{}, false
	}
	return run{prefix: m[1] + "_", pid: m[3], kept: m[2] != "", worker: m[5] != ""}, true
}

// Create makes the database of a run of the project's database on the server for req.
func (m *Manager) Create(ctx context.Context, req Request) (Database, error) {
	switch {
	case req.Engine != PgSQL && req.Engine != MySQL && req.Engine != MariaDB:
		return Database{}, fmt.Errorf("%w: %q is neither pgsql, mysql nor mariadb", ErrInvalid, req.Engine)
	case req.Port < 1 || req.Port > 65535:
		return Database{}, fmt.Errorf("%w: port %d", ErrInvalid, req.Port)
	case strings.TrimSpace(req.Database) == "":
		return Database{}, fmt.Errorf("%w: the project's database", ErrInvalid)
	case req.PID <= 0:
		return Database{}, fmt.Errorf("%w: the process of the run", ErrInvalid)
	}
	server, err := m.servers(req.Engine, req.Port)
	if err != nil {
		return Database{}, err
	}
	tag, err := tag(req.PID, req.Keep)
	if err != nil {
		return Database{}, err
	}
	name, prefix := Name(req.Database, tag)
	if err := server.Create(ctx, name); err != nil {
		return Database{}, err
	}
	return Database{Name: name, Prefix: prefix}, nil
}

// Drop drops the run's database req.Name, kept or not, and the ones Laravel's parallel testing
// made of it, and names what it dropped. A database that is gone already is not an error; one
// Flock didn't name is refused.
func (m *Manager) Drop(ctx context.Context, req Request) ([]string, error) {
	r, ok := runOf(req.Name)
	if !ok || r.worker {
		return nil, fmt.Errorf("%w: %q is not the database of a test run", ErrInvalid, req.Name)
	}
	server, err := m.servers(req.Engine, req.Port)
	if err != nil {
		return nil, err
	}
	return m.dropLike(ctx, server, func(name string) bool {
		// A worker's has the run's whole name in front of its own; every other name is left alone,
		// however it starts.
		_, ok := runOf(name)
		return ok && (name == req.Name || strings.HasPrefix(name, req.Name+"_test_"))
	})
}

// Sweep drops the run databases of the project that start with req.Prefix whose run was killed,
// as its process is gone, and names what it dropped. One a run keeps is left alone, whoever asks.
func (m *Manager) Sweep(ctx context.Context, req Request) ([]string, error) {
	base, prefixed := strings.CutSuffix(req.Prefix, "_")
	if !prefixed || base == "" || worktree.DatabaseChars(base) != base {
		return nil, fmt.Errorf("%w: prefix %q", ErrInvalid, req.Prefix)
	}
	server, err := m.servers(req.Engine, req.Port)
	if err != nil {
		return nil, err
	}
	return m.dropLike(ctx, server, func(name string) bool {
		r, ok := runOf(name)
		if !ok || r.prefix != req.Prefix || r.kept {
			return false
		}
		n, err := strconv.Atoi(r.pid)
		return err == nil && !m.alive(n)
	})
}

// dropLike drops the databases of server that match says are the request's, in order, and names them.
func (m *Manager) dropLike(ctx context.Context, server Server, match func(string) bool) ([]string, error) {
	databases, err := server.Databases(ctx)
	if err != nil {
		return nil, err
	}
	var dropped []string
	for _, name := range databases {
		if match(name) {
			if err := server.Drop(ctx, name); err != nil {
				return dropped, err
			}
			dropped = append(dropped, name)
		}
	}
	return dropped, nil
}
