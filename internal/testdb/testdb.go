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
	"math"
	"regexp"
	"slices"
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
	// made is the file of the databases Flock made for runs (see type made).
	made *made
}

// New is a Manager of Flock's servers (see Manager.servers) that tells a run that goes on from
// one that was killed with alive, and that remembers the databases it makes in the file.
func New(servers func(engine string, port int) (Server, error), alive func(pid int) bool, file string) *Manager {
	return &Manager{servers: servers, alive: alive, made: &made{path: file}}
}

// maxPID is the greatest process ID a run's database is named with: no system numbers its
// processes higher, and a wider one would be cut down to another's by the system calls.
const maxPID = math.MaxInt32

// tagLength is the length of the longest tag a run's database's name ends with (see tag). Every
// run of a project gets its name cut for it, kept or not, so that they share one prefix.
const tagLength = len("_keep_0000000000_00000000")

// workerRoom is the room a run's database's name leaves for what Laravel's parallel testing adds
// for a worker's (_test_1, ...). The engines cut a name over 63 characters (MySQL: 64) off, which
// would put a worker's database beyond Flock's reach.
const workerRoom = len("_test_00000")

// Name is the name of the database of a run of the project's database parent: <parent>_testing_<tag>
// (see tag). prefix is what the run databases of parent start with. A long parent is cut, so that
// the name, with what parallel testing adds for a worker, stays within PostgreSQL's 63 characters.
func Name(parent, tag string) (name, prefix string) {
	base := worktree.DatabaseChars(parent) + "_testing"
	if len(base)+tagLength+workerRoom > 63 {
		sum := sha1.Sum([]byte(parent))
		base = base[:63-tagLength-workerRoom-6] + "_" + hex.EncodeToString(sum[:])[:5]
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

// Create makes the database of a run of the project's database on the server for req, and
// remembers it as one Flock made.
func (m *Manager) Create(ctx context.Context, req Request) (Database, error) {
	switch {
	case req.Engine != PgSQL && req.Engine != MySQL && req.Engine != MariaDB:
		return Database{}, fmt.Errorf("%w: %q is neither pgsql, mysql nor mariadb", ErrInvalid, req.Engine)
	case req.Port < 1 || req.Port > 65535:
		return Database{}, fmt.Errorf("%w: port %d", ErrInvalid, req.Port)
	case strings.TrimSpace(req.Database) == "":
		return Database{}, fmt.Errorf("%w: the project's database is %q", ErrInvalid, req.Database)
	case req.PID <= 0 || req.PID > maxPID:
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
	if err := m.made.add(name); err != nil {
		// Forgotten, Flock would never sweep it: it must not stay.
		_ = server.Drop(context.WithoutCancel(ctx), name)
		return Database{}, err
	}
	return Database{Name: name, Prefix: prefix}, nil
}

// Drop drops the run's database req.Name, kept or not, and the ones Laravel's parallel testing
// made of it, and names what it dropped. A database that is gone already is not an error; one
// Flock didn't make for a run is refused, as a worktree's that looks like it is one.
func (m *Manager) Drop(ctx context.Context, req Request) ([]string, error) {
	if r, ok := runOf(req.Name); !ok || r.worker {
		return nil, fmt.Errorf("%w: %q is not the database of a test run", ErrInvalid, req.Name)
	}
	if made, err := m.made.has(req.Name); err != nil {
		return nil, err
	} else if !made {
		return nil, fmt.Errorf("%w: Flock didn't make %q for a test run, so it leaves it alone", ErrInvalid, req.Name)
	}
	server, err := m.servers(req.Engine, req.Port)
	if err != nil {
		return nil, err
	}
	databases, err := server.Databases(ctx)
	if err != nil {
		return nil, err
	}
	// The name stays remembered, so that asking again is not an error; a sweep forgets it once
	// the server hasn't the database any more.
	return dropWorkersFirst(ctx, server, databases, func(name string) bool {
		// A worker's has the run's whole name in front of its own; every other name is left alone,
		// however it starts.
		_, ok := runOf(name)
		return ok && (name == req.Name || strings.HasPrefix(name, req.Name+"_test_"))
	})
}

// Sweep drops the databases of the project that Flock made for runs whose process is gone, as a
// run that was killed leaves its database behind, with the ones parallel testing made of them. It
// names what it dropped. One a run keeps is left alone, whoever asks.
func (m *Manager) Sweep(ctx context.Context, req Request) ([]string, error) {
	base, prefixed := strings.CutSuffix(req.Prefix, "_")
	if !prefixed || base == "" || worktree.DatabaseChars(base) != base {
		return nil, fmt.Errorf("%w: prefix %q", ErrInvalid, req.Prefix)
	}
	names, err := m.made.of(req.Prefix)
	if err != nil {
		return nil, err
	}
	server, err := m.servers(req.Engine, req.Port)
	if err != nil {
		return nil, err
	}
	databases, err := server.Databases(ctx)
	if err != nil {
		return nil, err
	}
	var dropped, gone []string
	for _, name := range names {
		r, ok := runOf(name)
		pid, valid := pidOf(r)
		if !ok || r.kept || !valid {
			continue // kept, or not a name Flock gives: left alone
		}
		if !slices.Contains(databases, name) {
			gone = append(gone, name) // not on the server any more: nothing to remember
			continue
		}
		if m.alive(pid) {
			continue // the run goes on
		}
		d, err := dropWorkersFirst(ctx, server, databases, func(n string) bool {
			// A worker's has the run's whole name in front of its own; every other name is left
			// alone, however it starts.
			_, ok := runOf(n)
			return ok && (n == name || strings.HasPrefix(n, name+"_test_"))
		})
		dropped = append(dropped, d...)
		if err != nil {
			return dropped, m.made.remove(gone...)
		}
		gone = append(gone, name)
	}
	return dropped, m.made.remove(gone...)
}

// pidOf is the process of the run r, as runOf read it from its database's name; false for what
// no run's database is named with.
func pidOf(r run) (int, bool) {
	n, err := strconv.Atoi(r.pid)
	return n, err == nil && n > 0 && n <= maxPID
}

// dropWorkersFirst drops, of the server's databases, those match says to drop: the ones parallel
// testing made first, so that each goes with the run's own and not half-way. It names what it
// dropped, in order.
func dropWorkersFirst(ctx context.Context, server Server, databases []string, match func(string) bool) ([]string, error) {
	var own, workers []string
	for _, name := range databases {
		if !match(name) {
			continue
		}
		if r, _ := runOf(name); r.worker {
			workers = append(workers, name)
		} else {
			own = append(own, name)
		}
	}
	var dropped []string
	for _, name := range slices.Concat(workers, own) {
		if err := server.Drop(ctx, name); err != nil {
			return dropped, err
		}
		dropped = append(dropped, name)
	}
	return dropped, nil
}
