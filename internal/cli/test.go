package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"flock/internal/dbserver"
	"flock/internal/envutil"
	"flock/internal/testdb"
)

// cleanupTimeout bounds dropping a run's databases once the tests are over.
const cleanupTimeout = time.Minute

func newTestCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "test [--keep] [--] [test arguments...]",
		Short: "Run the project's tests on a database of their own, dropped afterwards",
		Long: `Runs the project's tests in the current directory, with the PHP version the project uses:
vendor/bin/pest, else php artisan test, else vendor/bin/phpunit. They run on a new database that
only this run uses: <database>_testing_p<pid> in the PostgreSQL, MySQL or MariaDB the tests would
use otherwise. Test runs in other worktrees or sessions never share it, --parallel included: the
databases Laravel makes for the parallel processes (<name>_test_<n>) are this run's too.

Afterwards, failed or interrupted, the databases are dropped. Those of a run that was killed are
dropped by the next run. Tests that use SQLite, or a database server Flock doesn't run, run as
they are.

Every argument except Flock's own, which come first, goes to the tests. Flock's own:
  --keep   keep the run's databases, e.g. to look into a failure; drop them yourself
Exits with the tests' exit code.`,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			keep, args, help := testFlags(args)
			if help {
				return cmd.Help()
			}
			return runTests(cmd, keep, args)
		},
	}
}

// testFlags takes flock test's own flags from the front of args: --keep, -h/--help, and -- to
// end them.
func testFlags(args []string) (keep bool, rest []string, help bool) {
	for i, arg := range args {
		switch arg {
		case "--keep":
			keep = true
		case "-h", "--help":
			return keep, nil, true
		case "--":
			return keep, args[i+1:], false
		default:
			return keep, args[i:], false
		}
	}
	return keep, nil, false
}

func runTests(cmd *cobra.Command, keep bool, args []string) error {
	code, err := testOnOwnDatabase(cmd, keep, args)
	if err != nil {
		return err
	}
	if code != 0 {
		os.Exit(code)
	}
	return nil
}

// testOnOwnDatabase runs the tests on a database of their own and returns their exit code. The
// databases are dropped however it ends. From before the database exists until it is dropped, the
// signals that would stop flock are relayed instead (see stopRelay).
func testOnOwnDatabase(cmd *cobra.Command, keep bool, args []string) (int, error) {
	s, err := load()
	if err != nil {
		return 0, err
	}
	dir, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	runner, err := testRunner(dir)
	if err != nil {
		return 0, err
	}
	path, argv, env, err := resolveTool(s, dir, "php", append(runner, args...))
	if err != nil {
		return 0, err
	}

	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	relay := relayStops(cancel)
	defer relay.stop()

	stderr := cmd.ErrOrStderr()
	run, settings, err := startTestDatabase(ctx, s, dir, testdb.Configuration(args), stderr)
	if err != nil {
		if ctx.Err() != nil {
			return exitInterrupted, nil
		}
		return 0, err
	}
	var lock *os.File
	if run != nil {
		defer closeTestDatabase(ctx, run, keep, stderr)
		env = append(env, "DB_DATABASE="+run.Name)
		for _, v := range settings.URLs {
			u, err := v.WithDatabase(run.Name)
			if err != nil {
				return 0, fmt.Errorf("%s: %w", v.Key, err)
			}
			env = append(env, v.Key+"="+u)
		}
		lock = run.Lock()
	}
	return runTestProcess(ctx, relay, path, argv, envutil.Merge(os.Environ(), env), lock)
}

// exitInterrupted is the exit code of a run stopped before its tests started, as a shell gives
// one Ctrl+C stopped.
const exitInterrupted = 130

// closeTestDatabase drops the run's databases, or keeps them; a failure doesn't change the tests'
// result, since the next run drops what is left.
func closeTestDatabase(ctx context.Context, run *testdb.Run, keep bool, log io.Writer) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	switch err := run.Close(cleanup, keep); {
	case err != nil:
		fmt.Fprintf(log, "flock test: %v (the next run drops it)\n", err)
	case keep:
		fmt.Fprintf(log, "flock test: kept %s and the databases of its parallel processes\n", run.Name)
	}
}

// testRunner is how PHP runs the tests of the project in dir: Pest, else Laravel's artisan test
// (which runs PHPUnit, and with --parallel ParaTest), else PHPUnit.
func testRunner(dir string) ([]string, error) {
	pest := filepath.Join(dir, "vendor", "bin", "pest")
	phpunit := filepath.Join(dir, "vendor", "bin", "phpunit")
	artisan := filepath.Join(dir, "artisan")
	switch {
	case fileExists(pest):
		return []string{pest}, nil
	case fileExists(artisan) && fileExists(phpunit):
		return []string{artisan, "test"}, nil
	case fileExists(phpunit):
		return []string{phpunit}, nil
	}
	return nil, errors.New("no vendor/bin/pest or vendor/bin/phpunit here: run flock test in the project's folder, after `composer install`")
}

// startTestDatabase gives the run a database of its own in the Flock server the tests use, or
// returns nil when they use none of Flock's (SQLite, another host, a socket), after saying so.
// configuration is the PHPUnit configuration the arguments select (see testdb.Configuration).
func startTestDatabase(ctx context.Context, s *state, dir, configuration string, log io.Writer) (*testdb.Run, testdb.Settings, error) {
	settings, err := testdb.ReadSettings(dir, configuration, os.LookupEnv)
	if err != nil {
		return nil, settings, fmt.Errorf("read the project's test settings: %w", err)
	}
	asTheyAre := func(why string, args ...any) (*testdb.Run, testdb.Settings, error) {
		fmt.Fprintf(log, "flock test: "+why+": the tests run as they are\n", args...)
		return nil, settings, nil
	}
	// Checked first: the cached configuration may name a server the settings don't.
	if settings.CachedConfig != "" {
		return nil, settings, fmt.Errorf("Laravel's configuration is cached (%s), so the tests would ignore the database flock test gives them: run `php artisan config:clear` first", settings.CachedConfig)
	}
	// A URL that leads elsewhere than the other settings, to a server of Flock's, may be one the
	// app doesn't read: running the tests as they are could then use the shared database.
	if without := settings.WithoutURLs; without != nil && !flocks(s, settings) && flocks(s, *without) {
		return nil, settings, fmt.Errorf("%s points to %s, not to Flock's %s on port %d that DB_CONNECTION, DB_HOST and DB_PORT name, so flock test can't tell which one the tests use: unset the URL if config/database.php doesn't read it", settings.URLs[0].Key, describeServer(settings), without.Connection, without.Port)
	}
	if !slices.Contains([]string{"pgsql", "mysql", "mariadb"}, settings.Connection) || !settings.Local() {
		what := settings.Connection
		if what == "" {
			what = "no database connection"
		}
		return asTheyAre("the tests use %s, not a database server Flock runs", what)
	}
	if settings.Socket != "" && settings.Connection != "pgsql" {
		return asTheyAre("the tests connect through DB_SOCKET (%s), not to a port of Flock's", settings.Socket)
	}

	srv, id := dbserver.Lookup(s.root, s.cfg, settings.Connection, settings.Port)
	switch {
	case id == "":
		return asTheyAre("no database server of Flock's listens on port %d", settings.Port)
	case srv == nil:
		return nil, settings, fmt.Errorf("%s is stopped: start it (`flock services`, or the Flock app), then run the tests again", id)
	case settings.Fixed != "":
		return nil, settings, fmt.Errorf(`phpunit.xml sets %[1]s in <server>, which wins over the database flock test gives the run: use <env name="%[1]s" .../> instead`, settings.Fixed)
	}
	registry := filepath.Join(s.root, "tests", id+"-"+strconv.Itoa(settings.Port))
	run, err := testdb.Start(ctx, registry, srv, settings.Database, os.Getpid(), log)
	if err != nil && ctx.Err() == nil && !errors.Is(err, dbserver.ErrExists) {
		err = fmt.Errorf("%w (is Flock running? `flock status`)", err)
	}
	return run, settings, err
}

// flocks reports whether settings reach a database server Flock runs, through its port.
func flocks(s *state, settings testdb.Settings) bool {
	if !slices.Contains([]string{"pgsql", "mysql", "mariadb"}, settings.Connection) || !settings.Local() {
		return false
	}
	if settings.Socket != "" && settings.Connection != "pgsql" {
		return false
	}
	_, id := dbserver.Lookup(s.root, s.cfg, settings.Connection, settings.Port)
	return id != ""
}

// describeServer names the server settings reach, for a message.
func describeServer(settings testdb.Settings) string {
	switch {
	case settings.Connection == "sqlite":
		return "SQLite"
	case settings.Socket != "":
		return settings.Connection + " through " + settings.Socket
	}
	return fmt.Sprintf("%s on %s:%d", settings.Connection, settings.Host, settings.Port)
}

// stopRelay takes the signals that would stop flock test, so it always gets to drop the run's
// databases: before the tests start they cancel the run's setup, while the tests run they go to
// them (see forwardSignal), and once the tests are over they are ignored while flock cleans up.
type stopRelay struct {
	signals chan os.Signal
	cancel  context.CancelFunc

	mu      sync.Mutex
	tests   *os.Process
	started bool
}

func relayStops(cancel context.CancelFunc) *stopRelay {
	r := &stopRelay{signals: make(chan os.Signal, 1), cancel: cancel}
	signal.Notify(r.signals, stopSignals...)
	go func() {
		for sig := range r.signals {
			// Under the lock, so startTests can't start the tests between this check and
			// the cancellation. forwardSignal only sends the signal: it doesn't wait.
			r.mu.Lock()
			switch {
			case r.tests != nil:
				forwardSignal(r.tests, sig)
			case !r.started:
				r.cancel()
			}
			r.mu.Unlock()
		}
	}()
	return r
}

// startTests starts the tests unless a signal has cancelled ctx already, and sends the signals to
// them from then on, until testsEnded. It holds the relay meanwhile, so a signal is either handled
// before (cancelling ctx: started is false) or sent to the tests.
func (r *stopRelay) startTests(ctx context.Context, cmd *exec.Cmd) (started bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return false, nil
	}
	if err := cmd.Start(); err != nil {
		return false, err
	}
	r.tests, r.started = cmd.Process, true
	return true, nil
}

func (r *stopRelay) testsEnded() {
	r.mu.Lock()
	r.tests = nil
	r.mu.Unlock()
}

func (r *stopRelay) stop() {
	signal.Stop(r.signals)
	close(r.signals)
}

// runTestProcess runs the tests and returns their exit code, or exitInterrupted when a signal
// stopped the run before they started. They get lock, when there is one, so the run's
// registration stays locked while they run, whatever happens to flock.
func runTestProcess(ctx context.Context, relay *stopRelay, path string, argv, env []string, lock *os.File) (int, error) {
	cmd := exec.Command(path, argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if lock != nil {
		inheritLock(cmd, lock)
	}
	restore := foregroundTests(cmd)
	defer restore()
	started, err := relay.startTests(ctx, cmd)
	if err != nil {
		return 0, err
	}
	if !started {
		return exitInterrupted, nil
	}
	err = cmd.Wait()
	relay.testsEnded()
	restore()

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitCode(exitErr), nil
	}
	return 0, err
}
