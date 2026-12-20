// Package dbserver is the database servers Flock runs, PostgreSQL and MySQL or MariaDB, as places
// to make, copy and drop databases: for a worktree's own database, or a test run's.
package dbserver

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"flock/internal/catalog"
	"flock/internal/config"
	"flock/internal/postgres"
)

// ErrExists is a database that exists already: Flock didn't make it, so it is never used or dropped.
var ErrExists = errors.New("exists already")

// Server is a database server Flock runs.
type Server interface {
	// Service is the Flock service that runs it: "postgres", "mysql" or "mariadb".
	Service() string
	// Create makes an empty database; ErrExists when there is one by that name.
	Create(ctx context.Context, name string) error
	// Copy makes database to as a copy of from; ErrExists when to exists.
	Copy(ctx context.Context, from, to string, log io.Writer) error
	// Drop drops the database; one that doesn't exist is not an error.
	Drop(ctx context.Context, name string) error
	// Databases lists the server's databases.
	Databases(ctx context.Context) ([]string, error)
}

// Lookup finds the server Flock runs for an engine of a .env ("pgsql", "mysql", "mariadb") on
// port: the active PostgreSQL, or MySQL or MariaDB, whichever has the port. id is its service, ""
// when Flock runs none there; srv is nil when there is none or the service is stopped.
func Lookup(root string, cfg *config.Config, engine string, port int) (srv Server, id string) {
	switch engine {
	case "pgsql":
		if cfg.Services.Postgres != "" && port == cfg.Ports.Postgres {
			srv, _ = Of(root, cfg, "postgres")
			return srv, "postgres"
		}
	case "mysql", "mariadb":
		for _, id := range []string{"mysql", "mariadb"} {
			if x, ok := cfg.Services.Extra(id); ok && x.Port == port {
				srv, _ = Of(root, cfg, id)
				return srv, id
			}
		}
	}
	return nil, ""
}

// Of is the server of a Flock service ("postgres", "mysql", "mariadb") while it runs: nil, with
// installed reporting whether the service is installed, when it doesn't.
func Of(root string, cfg *config.Config, id string) (srv Server, installed bool) {
	switch id {
	case "postgres":
		if cfg.Services.Postgres == "" {
			return nil, false
		}
		if !cfg.Services.Running(id) {
			return nil, true
		}
		return Postgres{Bin: postgres.BinDir(root, cfg.Services.Postgres), Port: cfg.Ports.Postgres}, true
	case "mysql", "mariadb":
		x, ok := cfg.Services.Extra(id)
		if !ok {
			return nil, false
		}
		if !cfg.Services.Running(id) {
			return nil, true
		}
		return MySQL{Root: root, ID: id, Version: x.Version, Port: x.Port}, true
	}
	return nil, false
}

// IsLocal reports whether a .env's DB_HOST is this machine, where Flock's servers run.
func IsLocal(host string) bool {
	switch host {
	case "", "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// DefaultPort is the port Laravel uses for a connection without DB_PORT, 0 when it has none.
func DefaultPort(connection string) int {
	return map[string]int{"pgsql": 5432, "mysql": 3306, "mariadb": 3306}[connection]
}

// Identifier is name in the characters every engine takes unquoted: lowercase letters, digits and
// _. A name longer than max ends in a hash of salt instead of its last characters.
func Identifier(name string, max int, salt string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	id := b.String()
	if len(id) > max {
		sum := sha1.Sum([]byte(salt))
		id = id[:max-7] + "_" + hex.EncodeToString(sum[:])[:6]
	}
	return id
}

// Postgres is Flock's PostgreSQL on Port, with its client tools in Bin.
type Postgres struct {
	Bin  string
	Port int
}

func (Postgres) Service() string { return "postgres" }

func (s Postgres) Create(ctx context.Context, name string) error {
	return pgError(postgres.NewDatabase(ctx, s.Port, name, ""))
}

// Copy uses the database as a template, which takes no time; a template must have no other
// connections, so while an app holds one it dumps and restores instead.
func (s Postgres) Copy(ctx context.Context, from, to string, log io.Writer) error {
	err := postgres.NewDatabase(ctx, s.Port, to, from)
	var pgErr *postgres.Error
	if !errors.As(err, &pgErr) || pgErr.Code != postgres.SQLStateTemplateInUse {
		return pgError(err)
	}
	fmt.Fprintf(log, "database: %s is in use, so it is dumped and restored instead\n", from)
	if err := s.Create(ctx, to); err != nil {
		return err
	}
	conn := []string{"-h", "127.0.0.1", "-p", strconv.Itoa(s.Port), "-U", "postgres"}
	dump := exec.CommandContext(ctx, filepath.Join(s.Bin, exe("pg_dump")), append(conn, "--no-owner", "--no-acl", from)...)
	restore := exec.CommandContext(ctx, filepath.Join(s.Bin, exe("psql")), append(conn, "-q", "-v", "ON_ERROR_STOP=1", "-d", to)...)
	if err := pipe(dump, restore, log); err != nil {
		_ = s.Drop(context.WithoutCancel(ctx), to)
		return err
	}
	return nil
}

// Drop closes the database's connections first.
func (s Postgres) Drop(ctx context.Context, name string) error {
	return postgres.DropDatabase(ctx, s.Port, name)
}

func (s Postgres) Databases(ctx context.Context) ([]string, error) {
	return postgres.Databases(ctx, s.Port)
}

func pgError(err error) error {
	var pgErr *postgres.Error
	if errors.As(err, &pgErr) && pgErr.Code == postgres.SQLStateDatabaseExists {
		return fmt.Errorf("%w: %w", ErrExists, err)
	}
	return err
}

// MySQL is Flock's MySQL or MariaDB (ID "mysql" or "mariadb", installed in Root) on Port. Its
// methods take names in the characters Identifier keeps, which need no quoting beyond backticks.
type MySQL struct {
	Root, ID, Version string
	Port              int
}

func (s MySQL) Service() string { return s.ID }

func (s MySQL) Create(ctx context.Context, name string) error {
	err := s.exec(ctx, "CREATE DATABASE `"+name+"`")
	if err != nil && strings.Contains(err.Error(), "database exists") { // ERROR 1007
		return fmt.Errorf("%w: %w", ErrExists, err)
	}
	return err
}

func (s MySQL) Copy(ctx context.Context, from, to string, log io.Writer) error {
	dumpTool, err := catalog.Tool(s.Root, s.ID, s.Version, "dump")
	if err != nil {
		return err
	}
	client, err := catalog.Tool(s.Root, s.ID, s.Version, "client")
	if err != nil {
		return err
	}
	if err := s.Create(ctx, to); err != nil {
		return err
	}
	conn := catalog.Connect(s.Port)
	dump := exec.CommandContext(ctx, dumpTool, append(conn, "--single-transaction", "--routines", "--triggers", "--events", from)...)
	restore := exec.CommandContext(ctx, client, append(conn, to)...)
	if err := pipe(dump, restore, log); err != nil {
		_ = s.Drop(context.WithoutCancel(ctx), to)
		return err
	}
	return nil
}

// Drop waits for the database's open transactions: MySQL doesn't end connections to drop it.
func (s MySQL) Drop(ctx context.Context, name string) error {
	return s.exec(ctx, "DROP DATABASE IF EXISTS `"+name+"`")
}

func (s MySQL) Databases(ctx context.Context) ([]string, error) {
	return catalog.QuerySQL(ctx, s.Root, s.ID, s.Version, s.Port, "SHOW DATABASES")
}

func (s MySQL) exec(ctx context.Context, sql string) error {
	return catalog.ExecSQL(ctx, s.Root, s.ID, s.Version, s.Port, sql)
}

// pipe runs from with its output going into to, both writing their messages to log.
func pipe(from, to *exec.Cmd, log io.Writer) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	from.Stdout, from.Stderr = w, log
	to.Stdin, to.Stdout, to.Stderr = r, log, log
	if err := from.Start(); err != nil {
		r.Close()
		w.Close()
		return err
	}
	err = to.Start()
	// The children have their ends; closing ours lets each see the other exit.
	r.Close()
	w.Close()
	if err != nil {
		_ = from.Process.Kill()
		_ = from.Wait()
		return err
	}
	errTo, errFrom := to.Wait(), from.Wait()
	if errFrom != nil {
		return fmt.Errorf("%s: %w", filepath.Base(from.Path), errFrom)
	}
	if errTo != nil {
		return fmt.Errorf("%s: %w", filepath.Base(to.Path), errTo)
	}
	return nil
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
