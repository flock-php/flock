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
// databases are dropped however it ends.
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

	ctx := cmd.Context()
	stderr := cmd.ErrOrStderr()
	run, err := startTestDatabase(ctx, s, dir, stderr)
	if err != nil {
		return 0, err
	}
	var lock *os.File
	if run != nil {
		env = append(env, "DB_DATABASE="+run.Name)
		lock = run.Lock()
		defer closeTestDatabase(ctx, run, keep, stderr)
	}

	return runTestProcess(path, argv, envutil.Merge(os.Environ(), env), lock)
}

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
// returns nil when they use none of Flock's (SQLite, another host), after saying so.
func startTestDatabase(ctx context.Context, s *state, dir string, log io.Writer) (*testdb.Run, error) {
	settings, err := testdb.ReadSettings(dir, os.LookupEnv)
	if err != nil {
		return nil, fmt.Errorf("read the project's test settings: %w", err)
	}
	if !slices.Contains([]string{"pgsql", "mysql", "mariadb"}, settings.Connection) || !settings.Local() {
		what := settings.Connection
		if what == "" {
			what = "no database connection"
		}
		fmt.Fprintf(log, "flock test: the tests use %s, not a database server Flock runs: they run as they are\n", what)
		return nil, nil
	}
	if settings.ServerDatabase {
		return nil, errors.New(`phpunit.xml sets DB_DATABASE in <server>, which wins over the database flock test gives the run: use <env name="DB_DATABASE" .../> instead`)
	}

	srv, id := dbserver.Lookup(s.root, s.cfg, settings.Connection, settings.Port)
	switch {
	case id == "":
		fmt.Fprintf(log, "flock test: no database server of Flock's listens on port %d: the tests run as they are\n", settings.Port)
		return nil, nil
	case srv == nil:
		return nil, fmt.Errorf("%s is stopped: start it (`flock services`, or the Flock app), then run the tests again", id)
	}
	registry := filepath.Join(s.root, "tests", id+"-"+strconv.Itoa(settings.Port))
	run, err := testdb.Start(ctx, registry, srv, settings.Database, os.Getpid(), log)
	if err != nil && !errors.Is(err, dbserver.ErrExists) {
		return nil, fmt.Errorf("%w (is Flock running? `flock status`)", err)
	}
	return run, err
}

// runTestProcess runs the tests and returns their exit code. They get lock, when there is one, so
// the run's registration stays locked while they run, whatever happens to flock. Until they end,
// flock stays to clean up: the signals that would stop it go to the tests instead (see
// forwardSignal).
func runTestProcess(path string, argv, env []string, lock *os.File) (int, error) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, stopSignals...)
	defer signal.Stop(signals)

	cmd := exec.Command(path, argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if lock != nil {
		inheritLock(cmd, lock)
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}

	done := make(chan struct{})
	go func() {
		fromTerminal := interactive()
		for {
			select {
			case sig := <-signals:
				forwardSignal(cmd.Process, sig, fromTerminal)
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(done)

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitCode(exitErr), nil
	}
	return 0, err
}
