package catalog

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"flock/internal/paths"
	"flock/internal/supervisor"
)

// Kinds returns the catalog for goos. Every service is listed everywhere; where the manifest has
// no build of one, its Unavailable says why.
func Kinds(goos string) []*Kind {
	return []*Kind{
		mysql(goos),
		mariadb(goos),
		mongodb(goos),
		valkey(goos),
		redis(goos),
		rabbitmq(goos),
		meilisearch(goos),
		typesense(goos),
		rustfs(goos),
	}
}

func exe(goos, name string) string {
	if goos == "windows" {
		return name + ".exe"
	}
	return name
}

// ---------------------------------------------------------------------------------------------
// MySQL: Oracle's builds, as published.

func mysql(goos string) *Kind {
	return &Kind{
		ID: "mysql", Name: "MySQL", Category: "Database", DefaultPort: 3306, Line: majorMinor,
		Description: "The world's most popular open-source database. User root, no password.",
		Env: func(at At) string {
			return fmt.Sprintf("DB_CONNECTION=mysql\nDB_HOST=127.0.0.1\nDB_PORT=%d\nDB_DATABASE=laravel\nDB_USERNAME=root\nDB_PASSWORD=", at.Port)
		},
		URL: func(at At) string { return fmt.Sprintf("mysql://root@127.0.0.1:%d", at.Port) },
		Prepare: func(dir string) error {
			// The debug server, Japanese full-text dictionaries, static libraries and headers are
			// more than half of it.
			trim(dir, "docs", "man", "include", "mysql-test", "support-files", "lib/plugin/debug", "lib/mecab",
				"bin/mysqld-debug", "bin/mysqld-debug.exe")
			return errors.Join(removeMatching(dir, "*.a"), removeMatching(dir, "*.lib"), removeMatching(dir, "*.pdb"))
		},
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			return sqlSpec(goos, p, port, "mysqld", "mysqladmin", func() error {
				return run(filepath.Join(p.Dir, "bin", exe(goos, "mysqld")), "--no-defaults", "--initialize-insecure",
					"--basedir="+p.Dir, "--datadir="+p.Data)
			}, "--mysqlx=OFF")
		},
	}
}

// sqlSpec runs MySQL or MariaDB on 127.0.0.1:port, initialising the data directory the first
// time with initialise. On Windows it stops through the admin tool: there are no signals.
func sqlSpec(goos string, p Paths, port int, server, admin string, initialise func() error, extra ...string) (supervisor.Spec, error) {
	if !hasData(p.Data) {
		if err := os.Remove(p.Data); err != nil && !errors.Is(err, os.ErrNotExist) {
			return supervisor.Spec{}, err
		}
		if err := initialise(); err != nil {
			_ = os.RemoveAll(p.Data)
			return supervisor.Spec{}, fmt.Errorf("initialise the data directory: %w", err)
		}
	}
	options, err := ensureOptionFile(p.Data)
	if err != nil {
		return supervisor.Spec{}, err
	}
	if err := checkPersisted(p.Data); err != nil {
		return supervisor.Spec{}, err
	}
	// --defaults-file must come first. It reads only the data directory's option file, so a
	// my.cnf elsewhere (Homebrew's, /etc/my.cnf, ~/.my.cnf) still has no effect, and MySQL loads
	// SET PERSIST values from mysqld-auto.cnf. The flags after it win over my.cnf, though not
	// over mysqld-auto.cnf: checkPersisted keeps Flock's own settings out of that one.
	args := []string{"--defaults-file=" + options, "--basedir=" + p.Dir, "--datadir=" + p.Data,
		"--bind-address=127.0.0.1", fmt.Sprintf("--port=%d", port)}
	if goos != "windows" {
		run, err := paths.EnsureRun(p.Root)
		if err != nil {
			return supervisor.Spec{}, err
		}
		args = append(args, "--socket="+filepath.Join(run, server+".sock"))
	}
	spec := supervisor.Spec{
		Path:       filepath.Join(p.Dir, "bin", exe(goos, server)),
		Args:       append(args, extra...),
		Dir:        p.Dir,
		StopSignal: syscall.SIGTERM,
	}
	if goos == "windows" {
		tool := filepath.Join(p.Dir, "bin", exe(goos, admin))
		spec.Stop = func() error {
			return exec.Command(tool, "-uroot", "-h127.0.0.1", fmt.Sprintf("-P%d", port), "shutdown").Start()
		}
	}
	return spec, nil
}

// optionFileTemplate is the my.cnf Flock writes into a new MySQL or MariaDB data directory.
const optionFileTemplate = `# Server settings for this MySQL or MariaDB data directory. Flock reads this file when it
# starts the server and never overwrites it. Restart Flock (flock restart) after changing it.
#
# Flock sets the port, socket, bind address and directories itself, so those are ignored here.

[mysqld]
# sql_mode = STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO
# max_allowed_packet = 256M
`

// ensureOptionFile returns the data directory's my.cnf, creating it from the template when it
// doesn't exist. An existing one, edited or not, is left as it is.
func ensureOptionFile(data string) (string, error) {
	path := filepath.Join(data, "my.cnf")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("create %s: %w", path, err)
	}
	_, err = f.WriteString(optionFileTemplate)
	return path, errors.Join(err, f.Close())
}

// flockManaged are the server settings Flock passes as flags. MySQL refuses to SET PERSIST them,
// but one written into mysqld-auto.cnf by hand would still win over the flag on the next start.
var flockManaged = []string{"port", "bind_address", "socket", "datadir", "basedir"}

// checkPersisted returns an error when the data directory's mysqld-auto.cnf (MySQL's SET PERSIST
// file; MariaDB has none) holds a setting Flock manages, so the server doesn't start somewhere
// Flock doesn't expect. A file MySQL can't read either is left for mysqld to report.
func checkPersisted(data string) error {
	path := filepath.Join(data, "mysqld-auto.cnf")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var sections map[string]json.RawMessage
	if json.Unmarshal(raw, &sections) != nil {
		return nil
	}
	for _, section := range sections {
		var variables map[string]json.RawMessage
		if json.Unmarshal(section, &variables) != nil {
			continue // "Version" is a number
		}
		for name := range variables {
			if slices.Contains(flockManaged, strings.ReplaceAll(strings.ToLower(name), "-", "_")) {
				return fmt.Errorf("%s persists %s, which Flock sets itself: remove it from that file, then start the service again", path, name)
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------------------------
// MariaDB: built by Flock for macOS (MariaDB publishes none), MariaDB's own zip on Windows.

func mariadb(goos string) *Kind {
	return &Kind{
		ID: "mariadb", Name: "MariaDB", Category: "Database", DefaultPort: 3306, Line: majorMinor,
		Description: "The community fork of MySQL, compatible with its clients. User root, no password.",
		Env: func(at At) string {
			return fmt.Sprintf("DB_CONNECTION=mariadb\nDB_HOST=127.0.0.1\nDB_PORT=%d\nDB_DATABASE=laravel\nDB_USERNAME=root\nDB_PASSWORD=", at.Port)
		},
		URL: func(at At) string { return fmt.Sprintf("mysql://root@127.0.0.1:%d", at.Port) },
		Prepare: func(dir string) error {
			trim(dir, "include", "lib/debug", "share/doc")
			return nil
		},
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			return sqlSpec(goos, p, port, "mariadbd", "mariadb-admin", func() error {
				if goos == "windows" {
					return run(filepath.Join(p.Dir, "bin", "mariadb-install-db.exe"), "--datadir="+p.Data)
				}
				// The script splits an unquoted --basedir at spaces ("Application Support"), so it
				// runs from the package with a relative one.
				return runIn(p.Dir, filepath.Join(p.Dir, "scripts", "mariadb-install-db"), "--no-defaults", "--basedir=.",
					"--datadir="+p.Data, "--auth-root-authentication-method=normal", "--skip-test-db")
			})
		},
	}
}

// ---------------------------------------------------------------------------------------------
// MongoDB: MongoDB Inc.'s builds, as published.

func mongodb(goos string) *Kind {
	return &Kind{
		ID: "mongodb", Name: "MongoDB", Category: "Database", DefaultPort: 27017, Line: majorMinor,
		Description: "The document database. Laravel uses it through the mongodb/laravel-mongodb package and PHP's mongodb extension.",
		Env: func(at At) string {
			return fmt.Sprintf("DB_CONNECTION=mongodb\nMONGODB_URI=mongodb://127.0.0.1:%d\nMONGODB_DATABASE=laravel", at.Port)
		},
		URL: func(at At) string { return fmt.Sprintf("mongodb://127.0.0.1:%d", at.Port) },
		Prepare: func(dir string) error {
			// The Windows zip is mostly debug symbols; mongos (the sharding router) isn't needed.
			trim(dir, "bin/mongos", "bin/mongos.exe", "bin/install_compass", "bin/Install-Compass.ps1")
			return removeMatching(dir, "*.pdb")
		},
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			args := []string{"--dbpath", p.Data, "--bind_ip", "127.0.0.1", "--port", fmt.Sprint(port)}
			if goos != "windows" {
				args = append(args, "--nounixsocket")
			}
			return supervisor.Spec{Path: filepath.Join(p.Dir, "bin", exe(goos, "mongod")), Args: args, Dir: p.Data,
				StopSignal: syscall.SIGTERM}, nil
		},
	}
}

// ---------------------------------------------------------------------------------------------
// Valkey and Redis: the same protocol, built by Flock (Valkey for Windows with MSYS2, whose
// fork() it needs to save snapshots).

func valkey(goos string) *Kind {
	return &Kind{
		ID: "valkey", Name: "Valkey", Category: "Cache & Queue", DefaultPort: 6379, Line: majorMinor,
		Description: "The open-source Redis: an in-memory store for your cache, queues and sessions. Laravel's Redis settings work unchanged.",
		Env:         func(at At) string { return RedisEnv(at.Port) },
		URL:         func(at At) string { return fmt.Sprintf("redis://127.0.0.1:%d", at.Port) },
		Prepare:     needs(exe(goos, "valkey-server"), exe(goos, "valkey-cli")),
		Spec:        func(p Paths, port int) (supervisor.Spec, error) { return redisSpec(goos, p, port, "valkey-server") },
	}
}

func redis(goos string) *Kind {
	return &Kind{
		ID: "redis", Name: "Redis", Category: "Cache & Queue", DefaultPort: 6379, Line: majorMinor,
		Description: "The in-memory store for your cache, queues and sessions, from Redis Ltd.",
		Unavailable: "Flock offers Valkey here instead: the open-source Redis, which works with Laravel's Redis settings unchanged.",
		Env:         func(at At) string { return RedisEnv(at.Port) },
		URL:         func(at At) string { return fmt.Sprintf("redis://127.0.0.1:%d", at.Port) },
		Prepare:     needs(exe(goos, "redis-server"), exe(goos, "redis-cli")),
		Spec:        func(p Paths, port int) (supervisor.Spec, error) { return redisSpec(goos, p, port, "redis-server") },
	}
}

// redisSpec runs a Redis-protocol server on 127.0.0.1:port with its snapshots in the line's data.
func redisSpec(goos string, p Paths, port int, server string) (supervisor.Spec, error) {
	data := p.Data
	if goos == "windows" {
		data = filepath.ToSlash(data) // the MSYS2 runtime reads C:/… paths
	}
	spec := supervisor.Spec{
		Path: filepath.Join(p.Dir, exe(goos, server)),
		Args: []string{"--port", fmt.Sprint(port), "--bind", "127.0.0.1", "--dir", data, "--daemonize", "no",
			"--protected-mode", "yes", "--logfile", ""},
		StopSignal: syscall.SIGTERM, // saves a snapshot
	}
	if goos == "windows" {
		// No SIGTERM there; killing it would lose everything written since the last snapshot.
		spec.Stop = func() error { return Shutdown(port) }
	}
	return spec, nil
}

// Shutdown sends SHUTDOWN to the server on 127.0.0.1:port, which saves a snapshot and exits. It
// returns once the server has accepted the command: it closes the connection when it exits, so
// no answer (within a short wait for an error reply) means it is shutting down.
func Shutdown(port int) error {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte("*1\r\n$8\r\nSHUTDOWN\r\n")); err != nil {
		return err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	switch {
	case strings.HasPrefix(line, "-"):
		return fmt.Errorf("SHUTDOWN: %s", strings.TrimSpace(line[1:]))
	case err != nil:
		return nil // closed (or still saving): the server is going away
	}
	return fmt.Errorf("SHUTDOWN: unexpected reply %q", strings.TrimSpace(line))
}

// RedisEnv is the .env snippet for a Redis-protocol server (Valkey, Redis) on port. Flock's PHP
// has the phpredis extension on both platforms.
func RedisEnv(port int) string {
	return fmt.Sprintf("REDIS_CLIENT=phpredis\nREDIS_HOST=127.0.0.1\nREDIS_PASSWORD=null\nREDIS_PORT=%d", port)
}

// CLI is the command-line client (redis-cli, valkey-cli) of an installed Redis or Valkey version.
func CLI(root, id, version string) string {
	return filepath.Join(Dir(root, id, version), exe(runtime.GOOS, id+"-cli"))
}

// ---------------------------------------------------------------------------------------------
// RabbitMQ: RabbitMQ's own release with the Erlang it runs on, put together by Flock.

// RabbitMQ's user (its default, which may only log in from this machine).
const (
	RabbitMQUser     = "guest"
	RabbitMQPassword = "guest"
)

// RabbitMQ listens on more than its AMQP port: the management UI, the port its command-line tools
// reach the node on, and Erlang's port mapper (epmd), which gets a port of its own so it never
// meets another Erlang's on 4369. With the default port they are 15672, 25672 and 25673.
func rabbitmqManagementPort(port int) int { return port + 10000 }
func rabbitmqDistPort(port int) int       { return port + 20000 }
func rabbitmqEpmdPort(port int) int       { return port + 20001 }

func rabbitmq(goos string) *Kind {
	script := func(name string) string {
		if goos == "windows" {
			return filepath.Join("bin", name+".bat")
		}
		return filepath.Join("bin", name)
	}
	return &Kind{
		ID: "rabbitmq", Name: "RabbitMQ", Category: "Cache & Queue", DefaultPort: 5672, Line: majorMinor,
		Description: "The message broker for your queues, with a management UI in the browser. User \"" + RabbitMQUser + "\", password \"" + RabbitMQPassword + "\".",
		// The settings of vladimir-yuldashev/laravel-queue-rabbitmq, the usual RabbitMQ queue driver.
		Env: func(port int) string {
			return fmt.Sprintf("QUEUE_CONNECTION=rabbitmq\nRABBITMQ_HOST=127.0.0.1\nRABBITMQ_PORT=%d\nRABBITMQ_USER=%s\nRABBITMQ_PASSWORD=%s\nRABBITMQ_VHOST=/",
				port, RabbitMQUser, RabbitMQPassword)
		},
		URL:     func(port int) string { return fmt.Sprintf("http://127.0.0.1:%d", rabbitmqManagementPort(port)) },
		Prepare: needs(script("rabbitmq-server"), script("rabbitmqctl"), "erlang"),
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			if rabbitmqEpmdPort(port) > 65535 {
				return supervisor.Spec{}, fmt.Errorf("RabbitMQ also listens on the ports %d, %d and %d above its own: choose one up to %d",
					10000, 20000, 20001, 65535-20001)
			}
			env, err := rabbitmqEnv(goos, p, port)
			if err != nil {
				return supervisor.Spec{}, err
			}
			ctl := filepath.Join(p.Dir, script("rabbitmqctl"))
			return supervisor.Spec{
				Path: filepath.Join(p.Dir, script("rabbitmq-server")),
				Env:  env,
				Dir:  p.Data,
				// The launcher (sh, cmd) starts Erlang, which holds the ports.
				Tree:       true,
				StopSignal: syscall.SIGTERM,
				Stop:       func() error { return rabbitmqStop(goos, p, ctl, env) },
			}, nil
		},
	}
}

// rabbitmqConfTemplate is the rabbitmq.conf Flock writes into a new RabbitMQ data directory.
const rabbitmqConfTemplate = `# Settings for this RabbitMQ data directory (https://www.rabbitmq.com/docs/configure). Flock
# reads this file when it starts RabbitMQ and never overwrites it. Restart Flock (flock restart)
# after changing it.
#
# Flock sets the addresses, the ports and where the log goes itself (conf.d/90-flock.conf), so
# those are ignored here.

# vm_memory_high_watermark.relative = 0.4
`

// rabbitmqEnv prepares a line's data directory and returns the environment its node and its
// command-line tools run with. Everything the node writes stays in the data directory, and
// everything it listens on is on 127.0.0.1.
func rabbitmqEnv(goos string, p Paths, port int) ([]string, error) {
	confd := filepath.Join(p.Data, "conf.d")
	if err := os.MkdirAll(confd, 0o700); err != nil {
		return nil, err
	}
	conf := filepath.Join(p.Data, "rabbitmq.conf")
	if err := writeNew(conf, rabbitmqConfTemplate); err != nil {
		return nil, err
	}
	// Read after rabbitmq.conf, so Flock's settings win. The log goes to the output Flock keeps
	// as the service's log.
	managed := fmt.Sprintf("# Written by Flock every time it starts RabbitMQ. Your own settings go in ../rabbitmq.conf.\n"+
		"listeners.tcp.default = 127.0.0.1:%d\nmanagement.tcp.ip = 127.0.0.1\nmanagement.tcp.port = %d\n"+
		"log.console = true\nlog.console.use_colors = off\nlog.file = false\n", port, rabbitmqManagementPort(port))
	if err := os.WriteFile(filepath.Join(confd, "90-flock.conf"), []byte(managed), 0o600); err != nil {
		return nil, err
	}
	// The management UI is on from the start; rabbitmq-plugins adds to this file.
	plugins := filepath.Join(p.Data, "enabled_plugins")
	if err := writeNew(plugins, "[rabbitmq_management].\n"); err != nil {
		return nil, err
	}
	cookie, err := rabbitmqCookie(p.Data)
	if err != nil {
		return nil, err
	}
	// Erlang's own port (which the command-line tools talk to the node through) on 127.0.0.1
	// only, behind a secret of this data directory. These are split at spaces: no paths here.
	erl := "-setcookie " + cookie + " -kernel inet_dist_use_interface {127,0,0,1}"
	env := []string{
		"RABBITMQ_NODENAME=flock@localhost",
		fmt.Sprintf("RABBITMQ_DIST_PORT=%d", rabbitmqDistPort(port)),
		"RABBITMQ_MNESIA_BASE=" + filepath.Join(p.Data, "mnesia"),
		"RABBITMQ_LOG_BASE=" + filepath.Join(p.Data, "log"),
		"RABBITMQ_CONFIG_FILE=" + conf,
		"RABBITMQ_CONFIG_FILES=" + confd,
		"RABBITMQ_ENABLED_PLUGINS_FILE=" + plugins,
		"RABBITMQ_SERVER_ADDITIONAL_ERL_ARGS=" + erl,
		"RABBITMQ_CTL_ERL_ARGS=" + erl,
		"ERL_EPMD_ADDRESS=127.0.0.1",
		fmt.Sprintf("ERL_EPMD_PORT=%d", rabbitmqEpmdPort(port)),
	}
	if goos == "windows" {
		// Where anything not named above would go (instead of %APPDATA%\RabbitMQ).
		env = append(env, "RABBITMQ_BASE="+p.Data)
	} else {
		// Erlang writes a cookie of its own into the home folder when there is none.
		env = append(env, "HOME="+p.Data)
	}
	return env, nil
}

// rabbitmqCookie returns the secret a data directory's node and its command-line tools share,
// made up the first time.
func rabbitmqCookie(data string) (string, error) {
	path := filepath.Join(data, "cookie")
	if raw, err := os.ReadFile(path); err == nil {
		if cookie := strings.TrimSpace(string(raw)); cookie != "" {
			return cookie, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	random := make([]byte, 20)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	cookie := hex.EncodeToString(random)
	return cookie, os.WriteFile(path, []byte(cookie+"\n"), 0o600)
}

// rabbitmqStop asks the node to shut down and waits until it has. Erlang's port mapper outlives
// the node, so it is stopped after it (on Windows it goes with the node's process tree).
func rabbitmqStop(goos string, p Paths, ctl string, env []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ctl, "shutdown")
	cmd.Env, cmd.Dir = append(os.Environ(), env...), p.Data
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("rabbitmqctl shutdown: %v: %s", err, lastLine(string(out)))
	}
	if goos != "windows" {
		if epmd, _ := filepath.Glob(filepath.Join(p.Dir, "erlang", "erts-*", "bin", "epmd")); len(epmd) == 1 {
			kill := exec.CommandContext(ctx, epmd[0], "-kill")
			kill.Env = cmd.Env
			_ = kill.Run() // it refuses while a node is registered: then it is still needed
		}
	}
	return nil
}

// ---------------------------------------------------------------------------------------------
// Meilisearch: the single binary from its GitHub releases.

func meilisearch(goos string) *Kind {
	return &Kind{
		ID: "meilisearch", Name: "Meilisearch", Category: "Search", DefaultPort: 7700, Line: major,
		Description: "Fast full-text search for Laravel Scout, with a search preview in the browser. No API key needed locally.",
		Env: func(at At) string {
			return fmt.Sprintf("SCOUT_DRIVER=meilisearch\nMEILISEARCH_HOST=http://127.0.0.1:%d\nMEILISEARCH_KEY=", at.Port)
		},
		URL:     func(at At) string { return fmt.Sprintf("http://127.0.0.1:%d", at.Port) },
		Prepare: needs(exe(goos, "meilisearch")),
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			return supervisor.Spec{
				Path: filepath.Join(p.Dir, exe(goos, "meilisearch")),
				Args: []string{"--db-path", filepath.Join(p.Data, "data.ms"), "--http-addr", fmt.Sprintf("127.0.0.1:%d", port),
					"--env", "development", "--no-analytics", "--upgrade-db", // updates keep the indexes
					"--dump-dir", filepath.Join(p.Data, "dumps"), "--snapshot-dir", filepath.Join(p.Data, "snapshots")},
				Dir:        p.Data, // it reads ./config.toml
				StopSignal: syscall.SIGTERM,
			}, nil
		},
	}
}

// ---------------------------------------------------------------------------------------------
// Typesense: macOS (and Linux) only upstream.

// TypesenseKey is the API key of Flock's Typesense.
const TypesenseKey = "flock"

func typesense(goos string) *Kind {
	return &Kind{
		ID: "typesense", Name: "Typesense", Category: "Search", DefaultPort: 8108, Line: major,
		Description: "Typo-tolerant search for Laravel Scout. API key \"" + TypesenseKey + "\".",
		Unavailable: "Typesense has no Windows build — it runs only on macOS and Linux.",
		Env: func(at At) string {
			return fmt.Sprintf("SCOUT_DRIVER=typesense\nTYPESENSE_HOST=127.0.0.1\nTYPESENSE_PORT=%d\nTYPESENSE_PROTOCOL=http\nTYPESENSE_API_KEY=%s", at.Port, TypesenseKey)
		},
		URL:     func(at At) string { return fmt.Sprintf("http://127.0.0.1:%d", at.Port) },
		Prepare: needs("typesense-server"),
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			return supervisor.Spec{
				Path: filepath.Join(p.Dir, "typesense-server"),
				Args: []string{"--data-dir=" + p.Data, "--api-key=" + TypesenseKey, "--api-address=127.0.0.1", fmt.Sprintf("--api-port=%d", port),
					// It binds its peering port on the LAN address unless told otherwise.
					"--peering-address=127.0.0.1", fmt.Sprintf("--peering-port=%d", port-1), "--enable-cors"},
				StopSignal: syscall.SIGTERM,
			}, nil
		},
	}
}

// ---------------------------------------------------------------------------------------------
// RustFS: S3-compatible object storage, the single binary from its GitHub releases.

// RustFS credentials (its defaults).
const (
	RustFSAccessKey = "rustfsadmin"
	RustFSSecretKey = "rustfsadmin"
)

func rustfs(goos string) *Kind {
	return &Kind{
		ID: "rustfs", Name: "RustFS", Category: "Storage", DefaultPort: 9000, Line: major,
		Description: "S3-compatible object storage for your filesystem disks, with a web console on the next port. Create the bucket \"laravel\" in the console.",
		// The S3 API and the console over HTTPS: a page on https:// can upload to presigned URLs in
		// Safari too. Both pass the Host header unchanged, which signatures cover; the console calls
		// the API on its own origin.
		Hosts: []Host{{Name: "rustfs"}, {Name: "rustfs-console", Offset: 1}},
		Env: func(at At) string {
			return fmt.Sprintf("FILESYSTEM_DISK=s3\nAWS_ACCESS_KEY_ID=%s\nAWS_SECRET_ACCESS_KEY=%s\nAWS_DEFAULT_REGION=us-east-1\nAWS_BUCKET=laravel\n"+
				"AWS_ENDPOINT=%s\nAWS_URL=%[3]s/laravel\nAWS_USE_PATH_STYLE_ENDPOINT=true", RustFSAccessKey, RustFSSecretKey, at.Origin(0))
		},
		URL:     func(at At) string { return at.Origin(1) + "/rustfs/console/" },
		Prepare: needs(exe(goos, "rustfs")),
		Spec: func(p Paths, port int) (supervisor.Spec, error) {
			spec := supervisor.Spec{
				Path: filepath.Join(p.Dir, exe(goos, "rustfs")),
				Args: []string{"server", "--address", fmt.Sprintf("127.0.0.1:%d", port),
					"--console-enable", "--console-address", fmt.Sprintf("127.0.0.1:%d", port+1),
					"--access-key", RustFSAccessKey, "--secret-key", RustFSSecretKey, "."},
				Dir:        p.Data, // RustFS splits its volumes at spaces, as in ~/Library/Application Support
				StopSignal: syscall.SIGTERM,
			}
			if goos == "darwin" {
				// The macOS build links Homebrew's liblzma by its path; without Homebrew's xz, dyld
				// falls back to the one macOS has.
				spec.Env = []string{"DYLD_FALLBACK_LIBRARY_PATH=/usr/lib"}
			}
			return spec, nil
		},
	}
}

// ---------------------------------------------------------------------------------------------
// Helpers

// needs is a Prepare that checks the package has the given files at its top.
func needs(files ...string) func(dir string) error {
	return func(dir string) error {
		for _, f := range files {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				return fmt.Errorf("the package has no %s", f)
			}
		}
		return nil
	}
}

// writeNew writes a file that doesn't exist yet. An existing one, edited or not, is left as it is.
func writeNew(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}

// lastLine is the last line of a command's output, for an error message.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// trim removes parts of an install Flock doesn't need (tests, docs, headers).
func trim(dir string, parts ...string) {
	for _, p := range parts {
		_ = os.RemoveAll(filepath.Join(dir, filepath.FromSlash(p)))
	}
}

// removeMatching deletes the files under dir whose name matches pattern.
func removeMatching(dir, pattern string) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ok, _ := filepath.Match(pattern, d.Name()); ok && !d.IsDir() {
			return os.Remove(path)
		}
		return nil
	})
}

// run runs a setup command (initialising a database), returning its output on failure.
func run(path string, args ...string) error {
	return runIn("", path, args...)
}

// runIn is run from the working directory dir.
func runIn(dir, path string, args ...string) error {
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := strings.TrimSpace(string(out))
		if len(tail) > 2000 {
			tail = "…" + tail[len(tail)-2000:]
		}
		return fmt.Errorf("%s: %v\n%s", filepath.Base(path), err, tail)
	}
	return nil
}
