package cli

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"flock/internal/api"
	"flock/internal/testdb"
	"flock/internal/worktree"
)

func newTestCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "test [args...]",
		Short: "Run the project's tests in a database of this run's own, dropped afterwards",
		Long: `Runs Pest, PHPUnit or artisan test of the project you're in, with its arguments, in a
database of this run's own: an empty one named after the project's database, which the tests
migrate (RefreshDatabase does), and which is dropped afterwards with the databases parallel
testing made. So runs that overlap, in two worktrees or by two agents, never share one.

When the tests need no database of a server Flock runs (SQLite), Flock only runs them. When
Flock can't give them one (phpunit.xml forces DB_DATABASE, or the server is another program's),
it says so and runs them as they are.

` + "`--keep`" + ` keeps the database of the run, to look at it: Flock says its name, later runs leave it
alone, and ` + "`flock test --drop <name>`" + ` drops it.`,
		Args:               cobra.ArbitraryArgs,
		DisableFlagParsing: true, // the arguments are the tests'; --keep and --drop are Flock's
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
				return cmd.Help()
			}
			s, err := load()
			if err != nil {
				return err
			}
			dir, err := os.Getwd()
			if err != nil {
				return err
			}
			self, err := os.Executable()
			if err != nil {
				return err
			}
			code, err := testCommand(cmd, s, dir, args, self)
			if err != nil {
				return err
			}
			os.Exit(code)
			return nil
		},
	}
	flags := cmd.Flags()
	flags.Bool("keep", false, "keep the database of the run, to look at it (Flock says its name)")
	flags.String("drop", "", "drop the database of a run by its name instead: one kept with --keep, or one a killed run left behind")
	return cmd
}

// testCommand is `flock test` in dir, the project's folder, through Flock's binary (self). It
// returns the tests' exit code, or 0 after dropping a database.
func testCommand(cmd *cobra.Command, s *state, dir string, args []string, self string) (int, error) {
	opts, err := takeOptions(args)
	if err != nil {
		return 1, err
	}
	plan, err := testPlanFor(dir, opts.args, os.LookupEnv)
	if err != nil {
		return 1, err
	}
	if opts.drop != "" {
		return dropTestDatabase(cmd, s, plan, opts.drop)
	}
	keep, args := opts.keep, opts.args

	// Ctrl+C is the tests' while they run. Before and after, it is Flock's to wait out, so that
	// the database is made and dropped however often it is pressed; one before the tests ends the
	// run as a shell does.
	interrupted := make(chan os.Signal, 2)
	signal.Notify(interrupted, os.Interrupt)
	defer signal.Stop(interrupted)
	pressed := func() bool {
		select {
		case <-interrupted:
			return true
		default:
			return false
		}
	}

	// The database of this run, unless the tests need none or Flock can't give them one.
	name := ""
	if plan.own() {
		req := api.TestDatabaseRequest{Engine: plan.engine, Port: plan.port, Database: plan.database, PID: os.Getpid(), Keep: keep}
		db, err := s.client().CreateTestDatabase(cmd.Context(), req)
		var notRun *testdb.NotRunError
		switch {
		case errors.As(err, &notRun):
			plan.off(notRun.Why)
		case err != nil:
			return 1, err
		default:
			name = db.Name
			cmd.PrintErrf("database %s\n", name)
			// A run that was killed leaves its database behind: this project's are dropped now.
			req.Database, req.PID, req.Prefix, req.Keep = "", 0, db.Prefix, false
			dropped, err := s.client().SweepTestDatabases(cmd.Context(), req)
			switch {
			case err != nil:
				cmd.PrintErrf("could not drop the databases of runs that were killed: %v — the next run tries again\n", err)
			case len(dropped) > 0:
				cmd.PrintErrf("dropped the databases of runs that were killed: %s\n", strings.Join(dropped, ", "))
			}
		}
	}
	if plan.shared != "" {
		cmd.PrintErrf("Flock gives this run no database of its own: %s.\n", plan.shared)
	}

	// The database is dropped however the tests end, unless asked to keep it.
	code, runErr := 0, error(nil)
	if pressed() {
		for pressed() { // they were for Flock, not for the tests
		}
		code = 128 + 2 // SIGINT, as a shell reports a command interrupted
	} else if code, runErr = runTests(self, s, dir, plan, args, name, interrupted); runErr != nil {
		code = 1 // they never ran
	}
	if name == "" {
		return code, runErr
	}
	if keep {
		cmd.PrintErrf("kept %s — `flock test --drop %s` drops it\n", name, name)
		return code, runErr
	}
	// With a context of its own: the command's may have ended.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := s.client().DropTestDatabase(ctx, api.TestDatabaseRequest{Engine: plan.engine, Port: plan.port, Name: name}); err != nil {
		cmd.PrintErrf("could not drop %s: %v — the next run drops it, as no process owns it\n", name, err)
	}
	return code, runErr
}

// testOptions are Flock's own arguments of `flock test`: keep (--keep) and drop (--drop with the
// name of a run's database), and args, what the tests get: everything else, from a -- on
// untouched.
type testOptions struct {
	keep bool
	drop string
	args []string
}

// takeOptions takes Flock's arguments out of args.
func takeOptions(args []string) (testOptions, error) {
	var o testOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			o.args = append(o.args, args[i:]...)
			return o, nil
		case arg == "--keep":
			o.keep = true
		case arg == "--drop" || strings.HasPrefix(arg, "--drop="):
			name := strings.TrimPrefix(strings.TrimPrefix(arg, "--drop"), "=")
			if name == "" {
				if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
					return o, errors.New("--drop needs the name of a run's database, as Flock said it")
				}
				i++
				name = args[i]
			}
			o.drop = name
		default:
			o.args = append(o.args, arg)
		}
	}
	if o.keep && o.drop != "" {
		return o, errors.New("--drop drops a database instead of running the tests: it has no use for --keep")
	}
	return o, nil
}

// dropTestDatabase drops the database of a run of the project, kept with --keep or left behind by
// a killed run, on the server its tests use.
func dropTestDatabase(cmd *cobra.Command, s *state, plan testPlan, name string) (int, error) {
	if !plan.server {
		why := plan.shared
		if why == "" {
			why = "they use a driver Flock gives no database, like SQLite"
		}
		return 1, fmt.Errorf("Flock runs no server for this project's tests (%s), so it can't drop %s", why, name)
	}
	dropped, err := s.client().DropTestDatabase(cmd.Context(), api.TestDatabaseRequest{Engine: plan.engine, Port: plan.port, Name: name})
	if err != nil {
		return 1, err
	}
	if len(dropped) == 0 {
		cmd.Printf("no database of a run is named %s\n", name)
		return 0, nil
	}
	cmd.Printf("dropped %s\n", strings.Join(dropped, ", "))
	return 0, nil
}

// testPlan is how `flock test` runs the tests of a project: what it runs, and the server the
// tests use a database on when Flock runs one (see testPlanFor).
type testPlan struct {
	// argv is what runs the tests, through Flock's php: "php", "vendor/bin/pest".
	argv []string
	// engine ("pgsql", "mysql" or "mariadb"), host and port are the server's, as the project's
	// tests see it; database is what the run's database is named after: the project's database.
	// engine is "" when the tests use a driver Flock gives no database.
	engine, host string
	port         int
	database     string
	// url is the project's DB_URL, "" when it names none: the tests take their database from it.
	url string
	// server says whether Flock runs the server the tests use.
	server bool
	// shared says why the run gets no database of its own; "" when it gets one.
	shared string
}

// own says whether the run gets a database of its own: when Flock runs the server the tests use,
// and nothing holds the tests to a database.
func (p testPlan) own() bool { return p.server && p.shared == "" }

// off says Flock runs no server for the tests, for the reason why, which the run is told.
func (p *testPlan) off(why string) { p.server, p.shared = false, why }

// testPlanFor is the plan for the project in dir, whose tests run with args: the runner's own,
// which may name the configuration file the tests get their variables from. getenv is the
// environment of the tests' shell.
func testPlanFor(dir string, args []string, getenv func(string) (string, bool)) (testPlan, error) {
	plan := testPlan{argv: testRunner(dir)}
	if plan.argv == nil {
		return plan, fmt.Errorf("%s has no Pest, PHPUnit or artisan: run `flock test` in a Laravel project's folder", dir)
	}
	file, none := phpunitSelected(args)
	settings, err := readTestSettings(dir, file, none, getenv)
	if err != nil {
		return plan, err
	}
	plan.engine = settings.get("DB_CONNECTION")
	switch plan.engine {
	case testdb.PgSQL, testdb.MySQL, testdb.MariaDB:
	default:
		plan.engine = "" // SQLite or another driver: nothing for Flock to give the run
		return plan, nil
	}
	plan.server = true

	// A cached configuration is the one the tests get, with no variable of the shell in it.
	if fileExists(filepath.Join(dir, "bootstrap", "cache", "config.php")) {
		plan.off("this project's configuration is cached (bootstrap/cache/config.php), so no variable points the tests at another database — `php artisan config:clear`")
		return plan, nil
	}
	// Laravel reaches a MySQL or MariaDB server through DB_SOCKET when it names one, whichever
	// server holds it: Flock can't tell that one from its own.
	if socket := settings.get("DB_SOCKET"); socket != "" && plan.engine != testdb.PgSQL {
		plan.off(fmt.Sprintf("the tests reach the %s server through the socket %s, which Flock can't tell from its own", plan.engine, socket))
		return plan, nil
	}

	// Laravel lets DB_URL say the server, the port and the database over the three of them, and
	// takes its database over DB_DATABASE: Flock has to write the run's into the URL too.
	var u *url.URL
	if raw := settings.get("DB_URL"); raw != "" {
		parsed, err := url.Parse(raw)
		if err != nil {
			plan.off("DB_URL is one Flock can't read")
			return plan, nil
		}
		plan.url, u = raw, parsed
	}
	plan.host, plan.database = settings.get("DB_HOST"), settings.get("DB_DATABASE")
	if u != nil {
		plan.host, plan.database = u.Hostname(), strings.TrimPrefix(u.Path, "/")
	}
	port, ok := portOf(settings.get("DB_PORT"), plan.engine)
	if u != nil {
		if p, err := strconv.Atoi(u.Port()); err == nil && p >= 1 && p <= 65535 {
			port, ok = p, true
		}
	}
	if !ok {
		plan.off(fmt.Sprintf("DB_PORT is %q, which is no port", settings.get("DB_PORT")))
		return plan, nil
	}
	plan.port = port

	// The run's database is named after the project's, as its .env names it: phpunit.xml often
	// names a testing database there instead (Laravel's own: <project>_testing), which would
	// name the run's <project>_testing_testing_…
	if u == nil {
		if project := settings.inFile("DB_DATABASE"); project != "" {
			plan.database = project
		}
	}

	switch {
	case settings.forced("DB_DATABASE"):
		plan.shared = fmt.Sprintf("%s forces DB_DATABASE, so the tests share %s", settings.config, settings.get("DB_DATABASE"))
	case settings.forced("DB_URL"):
		plan.shared = fmt.Sprintf("%s forces DB_URL, so the tests share %s", settings.config, plan.database)
	case plan.database == "":
		plan.shared = fmt.Sprintf("%s names no DB_DATABASE", settings.file)
	case !localHost(plan.host):
		plan.off(fmt.Sprintf("the tests use the %s server at %s, which Flock doesn't run", plan.engine, plan.host))
	}
	return plan, nil
}

// portOf is the port the project names for its server, or where one of engine listens by default;
// false when the project names something that is no port.
func portOf(given, engine string) (int, bool) {
	if given == "" {
		return map[string]int{testdb.PgSQL: 5432, testdb.MySQL: 3306, testdb.MariaDB: 3306}[engine], true
	}
	port, err := strconv.Atoi(given)
	return port, err == nil && port >= 1 && port <= 65535
}

// testRunner is what runs the tests of the project in dir, through Flock's php: Pest, else
// PHPUnit, else artisan test; nil when the project has none of them.
func testRunner(dir string) []string {
	for _, runner := range []struct {
		file string
		argv []string
	}{
		{"vendor/bin/pest", []string{"php", "vendor/bin/pest"}},
		{"vendor/bin/phpunit", []string{"php", "vendor/bin/phpunit"}},
		{"artisan", []string{"php", "artisan", "test"}},
	} {
		if fileExists(filepath.Join(dir, runner.file)) {
			return runner.argv
		}
	}
	return nil
}

// localHost says whether host is this machine, where Flock's servers listen.
func localHost(host string) bool {
	switch host {
	case "", "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// testSettings are the variables the tests of a project see: what phpunit.xml sets for them, over
// the project's .env for tests (file), with the shell's over both.
type testSettings struct {
	file    string // the .env file the tests get
	config  string // the configuration file the tests get their variables from, "" when none
	env     *worktree.Dotenv
	phpunit map[string]phpunitVar
	getenv  func(string) (string, bool)
}

// phpunitVar is a variable phpunit.xml sets for the tests. Laravel's Dotenv and PHPUnit both
// leave one of the shell alone unless it is forced.
type phpunitVar struct {
	value  string
	forced bool
}

// phpunitConfig is what Flock reads of phpunit.xml: the variables it sets for the tests.
type phpunitConfig struct {
	XMLName xml.Name `xml:"phpunit"`
	PHP     struct {
		Env []struct {
			Name  string `xml:"name,attr"`
			Value string `xml:"value,attr"`
			Force bool   `xml:"force,attr"`
		} `xml:"env"`
	} `xml:"php"`
}

// phpunitSelected is the configuration file the runner is told to use with the tests' arguments:
// what -c or --configuration names, or none at all with --no-configuration. With neither, the
// project's own is the one (see readTestSettings).
func phpunitSelected(args []string) (file string, none bool) {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--no-configuration":
			file, none = "", true
		case arg == "-c" || arg == "--configuration":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				file, none = args[i], false
			}
		case strings.HasPrefix(arg, "--configuration="):
			file, none = strings.TrimPrefix(arg, "--configuration="), false
		}
	}
	return file, none
}

// readTestSettings reads what the tests of the project in dir see. The variables PHP's
// configuration sets for them come from file when the runner is told to use it, from none when
// it is told to use none, and else from the project's phpunit.xml, or phpunit.xml.dist. getenv is
// the environment of the tests' shell.
func readTestSettings(dir, file string, none bool, getenv func(string) (string, bool)) (testSettings, error) {
	s := testSettings{file: ".env", phpunit: map[string]phpunitVar{}, getenv: getenv}
	names := []string{file}
	if file == "" && !none {
		names = []string{"phpunit.xml", "phpunit.xml.dist"}
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			if file != "" {
				return s, fmt.Errorf("%s has no %s for the tests", dir, file)
			}
			continue
		}
		if err != nil {
			return s, err
		}
		var config phpunitConfig
		if err := xml.Unmarshal(data, &config); err != nil {
			return s, fmt.Errorf("parse %s: %w", name, err)
		}
		s.config = name
		for _, v := range config.PHP.Env {
			s.phpunit[v.Name] = phpunitVar{value: v.Value, forced: v.Force}
		}
		break
	}
	// Laravel loads .env.<APP_ENV> when there is one, .env.testing for APP_ENV=testing.
	if environment := s.get("APP_ENV"); environment != "" && fileExists(filepath.Join(dir, ".env."+environment)) {
		s.file = ".env." + environment
	}
	if env, err := worktree.ReadDotenv(filepath.Join(dir, s.file)); err == nil {
		s.env = env
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	return s, nil
}

// get is key's value for the tests: the shell's, else phpunit.xml's, else the .env file's.
func (s testSettings) get(key string) string {
	if v, ok := s.getenv(key); ok && !s.forced(key) {
		return v
	}
	if v, ok := s.phpunit[key]; ok {
		return v.value
	}
	if s.env != nil {
		return s.env.Get(key)
	}
	return ""
}

func (s testSettings) forced(key string) bool { return s.phpunit[key].forced }

// inFile is key's value in the project's .env file for tests, "" when it names none.
func (s testSettings) inFile(key string) string {
	if s.env == nil {
		return ""
	}
	return s.env.Get(key)
}

// runTests runs the tests through Flock's binary (self) and returns their exit code. The database
// of the run is database, "" when the tests have none of their own; interrupted receives Ctrl+C
// (see testCommand).
func runTests(self string, s *state, dir string, plan testPlan, args []string, database string, interrupted chan os.Signal) (int, error) {
	tests := exec.Command(self, append(append([]string{"exec"}, plan.argv...), args...)...) // Flock's php
	tests.Dir, tests.Env = dir, testEnv(s.root, database, plan.url)
	tests.Stdin, tests.Stdout, tests.Stderr = os.Stdin, os.Stdout, os.Stderr

	// The terminal's Ctrl+C reaches the tests as it does without Flock. Flock waits for them to
	// end, to drop the database: the first is theirs, a second ends the wait.
	if err := tests.Start(); err != nil {
		return 1, err
	}
	done := make(chan error, 1)
	go func() { done <- tests.Wait() }()
	ended := func() error {
		select {
		case err := <-done:
			return err
		case <-interrupted: // the tests got this one too: they end when they end, unless asked again
			select {
			case err := <-done:
				return err
			case <-interrupted:
				_ = tests.Process.Kill()
				return <-done
			}
		}
	}()
	return exitCode(ended), nil
}

// testEnv is the environment of the tests: the shell's, with Flock's bin first on PATH, so that
// the tests and what they run find Flock's php, and, when the run has a database ("" when not),
// with it for DB_DATABASE. When the project's connection is url (DB_URL, "" when it names none),
// Laravel takes the database from the URL, so it is written there too.
func testEnv(root, database, url string) []string {
	env := os.Environ()
	path := filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	set, urlSet := database == "", url == ""
	for i, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.EqualFold(name, "PATH"):
			env[i] = name + "=" + path
		case !set && name == "DB_DATABASE":
			env[i], set = name+"="+database, true
		case !urlSet && name == "DB_URL":
			env[i], urlSet = name+"="+withDatabase(url, database), true
		}
	}
	if !set {
		env = append(env, "DB_DATABASE="+database)
	}
	if !urlSet {
		env = append(env, "DB_URL="+withDatabase(url, database))
	}
	return env
}

// withDatabase is the connection URL raw with database where it names its own.
func withDatabase(raw, database string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Path, u.RawPath = "/"+database, ""
	return u.String()
}
