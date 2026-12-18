package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// laravelProject is a Laravel project's folder with the given files.
func laravelProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// unset takes the variables of the project's tests out of the shell, for this test.
func unset(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if v, ok := os.LookupEnv(name); ok {
			t.Setenv(name, v) // put back when the test ends
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// pgsqlEnv is a project whose tests use PostgreSQL on 127.0.0.1:5432, database Acme.
const pgsqlEnv = "APP_ENV=local\nDB_CONNECTION=pgsql\nDB_HOST=127.0.0.1\nDB_PORT=5432\nDB_DATABASE=Acme\n"

// laravelPhpunit is what a new Laravel project's phpunit.xml sets for its tests.
const laravelPhpunit = `<?xml version="1.0" encoding="UTF-8"?>
<phpunit xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:noNamespaceSchemaLocation="vendor/phpunit/phpunit.xsd" bootstrap="vendor/autoload.php">
    <php>
        <env name="APP_ENV" value="testing"/>
        <env name="APP_MAINTENANCE_DRIVER" value="file"/>
        <env name="DB_CONNECTION" value="sqlite"/>
        <env name="DB_DATABASE" value=":memory:"/>
        <env name="CACHE_STORE" value="array"/>
        <env name="MAIL_MAILER" value="array"/>
    </php>
    <testsuites>
        <testsuite name="Unit">
            <directory>tests/Unit</directory>
        </testsuite>
    </testsuites>
</phpunit>`

// forcedDatabase is a phpunit.xml that holds DB_DATABASE down, as many have.
const forcedDatabase = `<phpunit><php><env name="DB_DATABASE" value="acme_test" force="true"/></php></phpunit>`

// sharesForced is why `flock test` gives a project with forcedDatabase no database of a run's own.
const sharesForced = "phpunit.xml forces DB_DATABASE, so the tests share acme_test"

// pestProject is a project with Pest whose tests use PostgreSQL, database Acme, with the given
// phpunit.xml when there is one.
func pestProject(phpunit string) map[string]string {
	files := map[string]string{"vendor/bin/pest": "", ".env": pgsqlEnv}
	if phpunit != "" {
		files["phpunit.xml"] = phpunit
	}
	return files
}

func TestTestPlanFollowsWhatTheTestsSee(t *testing.T) {
	unset(t, "APP_ENV", "DB_CONNECTION", "DB_HOST", "DB_PORT", "DB_DATABASE", "DB_URL")
	const testingOnlyAppEnv = `<phpunit><php><env name="APP_ENV" value="testing"/></php></phpunit>`
	pest, phpunit, artisan := "vendor/bin/pest", "vendor/bin/phpunit", "artisan"

	for _, tc := range []struct {
		name     string
		files    map[string]string
		shell    map[string]string
		args     []string // the runner's own
		want     testPlan
		off      bool // Flock runs no server for these tests
		wantFail string
	}{
		{
			name:  "Pest on PostgreSQL, the project's database",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": testingOnlyAppEnv},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 5432, database: "Acme"},
		},
		{
			name:  "Pest when there is PHPUnit too",
			files: map[string]string{pest: "", phpunit: "", ".env": pgsqlEnv},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 5432, database: "Acme"},
		},
		{
			name:  "localhost is this machine",
			files: map[string]string{pest: "", ".env": strings.ReplaceAll(pgsqlEnv, "127.0.0.1", "localhost")},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "localhost", port: 5432, database: "Acme"},
		},
		{
			name:  "PHPUnit when there is no Pest",
			files: map[string]string{phpunit: "", ".env": pgsqlEnv},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "pgsql", host: "127.0.0.1", port: 5432, database: "Acme"},
		},
		{
			name:  "artisan test when there is neither",
			files: map[string]string{artisan: "", ".env": strings.ReplaceAll(pgsqlEnv, "pgsql", "mariadb")},
			want:  testPlan{argv: []string{"php", "artisan", "test"}, engine: "mariadb", host: "127.0.0.1", port: 5432, database: "Acme"},
		},
		{
			name:  "MySQL listens on 3306 when the project names no port",
			files: map[string]string{phpunit: "", ".env": "DB_CONNECTION=mysql\nDB_DATABASE=acme\n"},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "mysql", port: 3306, database: "acme"},
		},
		{
			name:  "MariaDB listens on 3306 too",
			files: map[string]string{phpunit: "", ".env": "DB_CONNECTION=mariadb\nDB_DATABASE=acme\n"},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "mariadb", port: 3306, database: "acme"},
		},
		{
			name:  "Laravel's own phpunit.xml tests on SQLite: nothing for Flock to give",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": laravelPhpunit},
			want:  testPlan{argv: []string{"php", pest}},
		},
		{
			// As Laravel's own phpunit.xml does: the run is named after the project's database.
			name:  "phpunit.xml's port wins over .env; its testing database doesn't name the run",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": `<phpunit><php><env name="DB_PORT" value="6543"/><env name="DB_DATABASE" value="acme_test"/></php></phpunit>`},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6543, database: "Acme"},
		},
		{
			name:  "when .env names no database, the tests' one names the run",
			files: map[string]string{pest: "", ".env": "DB_CONNECTION=mysql\n", "phpunit.xml": `<phpunit><php><env name="DB_DATABASE" value="acme_test"/></php></phpunit>`},
			want:  testPlan{argv: []string{"php", pest}, engine: "mysql", port: 3306, database: "acme_test"},
		},
		{
			name:  "a forced DB_DATABASE can't be pointed at a database of the run's own",
			files: pestProject(forcedDatabase),
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 5432, database: "Acme", shared: sharesForced},
		},
		{
			// Laravel reads .env.testing instead of .env, so it says the whole connection.
			name:  ".env.testing is the project's when APP_ENV is testing and there is one",
			files: map[string]string{pest: "", ".env": pgsqlEnv, ".env.testing": "DB_CONNECTION=pgsql\nDB_DATABASE=acme_local\n", "phpunit.xml": testingOnlyAppEnv},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", port: 5432, database: "acme_local"},
		},
		{
			name:  "without one, APP_ENV=testing changes nothing",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": testingOnlyAppEnv, ".env.staging": "DB_DATABASE=other\n"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 5432, database: "Acme"},
		},
		{
			name:  "the shell's variable wins, unless phpunit.xml forces its",
			files: pestProject(forcedDatabase),
			shell: map[string]string{"DB_PORT": "6544", "DB_DATABASE": "acme_shell"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6544, database: "Acme", shared: sharesForced},
		},
		{
			name:  "DB_URL says the server, the port and the database",
			files: map[string]string{pest: "", ".env": pgsqlEnv + "DB_URL=postgres://postgres:secret@127.0.0.1:6545/acme_url\n"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6545, database: "acme_url", url: "postgres://postgres:secret@127.0.0.1:6545/acme_url"},
		},
		{
			name:  "DB_URL's port stands over a DB_PORT that is no port",
			files: map[string]string{pest: "", ".env": "DB_CONNECTION=pgsql\nDB_DATABASE=acme\nDB_PORT=later\nDB_URL=postgres://postgres@127.0.0.1:6545/acme_url\n"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6545, database: "acme_url", url: "postgres://postgres@127.0.0.1:6545/acme_url"},
		},
		{
			// As `flock test -c phpunit.pgsql.xml`: the file the runner is told to use is the one
			// Flock reads, not the project's own phpunit.xml, which tests on SQLite here.
			name:  "the configuration file the runner is told to use is the one Flock reads",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": laravelPhpunit, "phpunit.pgsql.xml": `<phpunit><php><env name="DB_PORT" value="6543"/></php></phpunit>`},
			args:  []string{"-c", "phpunit.pgsql.xml"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6543, database: "Acme"},
		},
		{
			name:  "--configuration=<file> says it too",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": laravelPhpunit, "phpunit.pgsql.xml": `<phpunit><php><env name="DB_PORT" value="6543"/></php></phpunit>`},
			args:  []string{"--configuration=phpunit.pgsql.xml"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6543, database: "Acme"},
		},
		{
			name:  "--no-configuration reads none",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": laravelPhpunit},
			args:  []string{"--no-configuration"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 5432, database: "Acme"},
		},
		{
			name:  "the last word is the runner's: --configuration over --no-configuration",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": laravelPhpunit, "phpunit.pgsql.xml": `<phpunit><php><env name="DB_PORT" value="6543"/></php></phpunit>`},
			args:  []string{"--no-configuration", "--configuration", "phpunit.pgsql.xml"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6543, database: "Acme"},
		},
		{
			name:  "phpunit.xml forces DB_URL",
			files: map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": `<phpunit><php><env name="DB_URL" value="postgres://127.0.0.1:6545/acme_test" force="true"/></php></phpunit>`},
			want: testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "127.0.0.1", port: 6545, database: "acme_test", url: "postgres://127.0.0.1:6545/acme_test",
				shared: "phpunit.xml forces DB_URL, so the tests share acme_test"},
		},
		{
			name:  "a DB_URL Flock can't read",
			files: map[string]string{pest: "", ".env": "DB_CONNECTION=pgsql\nDB_DATABASE=acme\nDB_URL=postgres://[::1:6545/acme\n"},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", shared: "DB_URL is one Flock can't read"},
			off:   true,
		},
		{
			name:  "the tests reach MySQL through a socket",
			files: map[string]string{phpunit: "", ".env": "DB_CONNECTION=mysql\nDB_DATABASE=acme\nDB_SOCKET=/tmp/mysql.sock\n"},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "mysql", shared: "the tests reach the mysql server through the socket /tmp/mysql.sock, which Flock can't tell from its own"},
			off:   true,
		},
		{
			name: "a cached configuration can't be pointed at another database",
			files: map[string]string{
				pest: "", ".env": pgsqlEnv, "bootstrap/cache/config.php": "<?php return [];",
			},
			want: testPlan{argv: []string{"php", pest}, engine: "pgsql", shared: "this project's configuration is cached (bootstrap/cache/config.php), so no variable points the tests at another database — `php artisan config:clear`"},
			off:  true,
		},
		{
			name:     "a configuration file that isn't there",
			files:    map[string]string{pest: "", ".env": pgsqlEnv, "phpunit.xml": laravelPhpunit},
			args:     []string{"-c", "phpunit.gone.xml"},
			wantFail: "has no phpunit.gone.xml for the tests",
		},
		{
			name:  "a server on another machine is not Flock's",
			files: map[string]string{pest: "", ".env": strings.ReplaceAll(pgsqlEnv, "127.0.0.1", "db.example.com")},
			want:  testPlan{argv: []string{"php", pest}, engine: "pgsql", host: "db.example.com", port: 5432, database: "Acme", shared: "the tests use the pgsql server at db.example.com, which Flock doesn't run"},
			off:   true,
		},
		{
			name:  "no DB_DATABASE anywhere",
			files: map[string]string{phpunit: "", ".env": "DB_CONNECTION=mysql\n"},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "mysql", port: 3306, shared: ".env names no DB_DATABASE"},
		},
		{
			name:     "no runner",
			files:    map[string]string{".env": pgsqlEnv},
			wantFail: "has no Pest, PHPUnit or artisan",
		},
		{
			name:  "a port that isn't one",
			files: map[string]string{phpunit: "", ".env": "DB_CONNECTION=pgsql\nDB_DATABASE=acme\nDB_PORT=later\n"},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "pgsql", database: "acme", shared: `DB_PORT is "later", which is no port`},
			off:   true,
		},
		{
			name:  "a port out of range",
			shell: map[string]string{"DB_PORT": "70000"},
			files: map[string]string{phpunit: "", ".env": pgsqlEnv},
			want:  testPlan{argv: []string{"php", phpunit}, engine: "pgsql", host: "127.0.0.1", database: "Acme", shared: `DB_PORT is "70000", which is no port`},
			off:   true,
		},
		{
			name:     "a phpunit.xml that isn't XML",
			files:    map[string]string{phpunit: "", ".env": pgsqlEnv, "phpunit.xml": "<phpunit><php>"},
			wantFail: "parse phpunit.xml",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := testPlanFor(laravelProject(t, tc.files), tc.args, func(key string) (string, bool) {
				v, ok := tc.shell[key]
				return v, ok
			})
			if tc.wantFail != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantFail) {
					t.Fatalf("got %v, want an error saying %q", err, tc.wantFail)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.argv, tc.want.argv) || plan.engine != tc.want.engine || plan.host != tc.want.host || plan.port != tc.want.port ||
				plan.database != tc.want.database || plan.url != tc.want.url || plan.shared != tc.want.shared || plan.server != (tc.want.engine != "" && !tc.off) {
				t.Fatalf("got %+v, want %+v (Flock's server: %v)", plan, tc.want, tc.want.engine != "" && !tc.off)
			}
		})
	}
}

func TestTakeOptionsLeavesTheTestsTheirArguments(t *testing.T) {
	const kept = "acme_testing_keep_00000001_ab12cd34"
	for _, tc := range []struct {
		args string
		want testOptions
	}{
		{"--filter=Unit -v", testOptions{args: []string{"--filter=Unit", "-v"}}},
		{"--keep", testOptions{keep: true}},
		{"--keep --filter=Unit", testOptions{keep: true, args: []string{"--filter=Unit"}}},
		{"--filter=Unit --keep -v", testOptions{keep: true, args: []string{"--filter=Unit", "-v"}}},
		{"--keep-all", testOptions{args: []string{"--keep-all"}}}, // the tests' own option, not Flock's
		{"--drop " + kept, testOptions{drop: kept}},
		{"--drop=" + kept + " -v", testOptions{drop: kept, args: []string{"-v"}}},
		{"-- --keep", testOptions{args: []string{"--", "--keep"}}},
		{"--keep -- --keep", testOptions{keep: true, args: []string{"--", "--keep"}}},
	} {
		got, err := takeOptions(strings.Fields(tc.args))
		if err != nil || got.keep != tc.want.keep || got.drop != tc.want.drop || !slices.Equal(got.args, tc.want.args) {
			t.Errorf("%s: got %+v %v, want %+v", tc.args, got, err, tc.want)
		}
	}
	// --drop needs a name, and drops instead of running the tests.
	for _, args := range []string{"--drop", "--drop --", "--drop --keep", "--keep --drop x", "--drop x --keep"} {
		if _, err := takeOptions(strings.Fields(args)); err == nil {
			t.Errorf("%s: got no error", args)
		}
	}
}

func TestTestEnvPointsTheTestsAtTheRunsDatabaseAndFlocksBin(t *testing.T) {
	unset(t, "DB_DATABASE", "DB_URL")
	t.Setenv("PATH", "/usr/bin")
	root := t.TempDir()
	const runs = "acme_testing_00000001_00000002"

	// value is the one the environment gives key.
	value := func(env []string, key string) (string, bool) {
		t.Helper()
		v, seen := "", false
		for _, kv := range env {
			if k, x, _ := strings.Cut(kv, "="); k == key {
				if seen {
					t.Fatalf("%s is set twice: %v", key, env)
				}
				v, seen = x, true
			}
		}
		return v, seen
	}

	// Flock's bin comes first, so that the tests find Flock's php.
	path, _ := value(testEnv(root, runs, ""), "PATH")
	if first, _, _ := strings.Cut(path, string(os.PathListSeparator)); first != filepath.Join(root, "bin") {
		t.Fatalf("PATH starts with %s, want Flock's bin", first)
	}
	// A run with a database of its own gets it for DB_DATABASE, set or not in the shell.
	if v, ok := value(testEnv(root, runs, ""), "DB_DATABASE"); !ok || v != runs {
		t.Fatalf("DB_DATABASE is %q (set: %v)", v, ok)
	}
	t.Setenv("DB_DATABASE", "acme")
	if v, ok := value(testEnv(root, runs, ""), "DB_DATABASE"); !ok || v != runs {
		t.Fatalf("with the shell's acme: DB_DATABASE is %q (set: %v)", v, ok)
	}
	// Without one, the shell's DB_DATABASE stays as it is.
	if v, ok := value(testEnv(root, "", ""), "DB_DATABASE"); !ok || v != "acme" {
		t.Fatalf("DB_DATABASE is %q (set: %v), want the shell's acme", v, ok)
	}

	// Laravel takes the database from DB_URL over DB_DATABASE: the run's goes there too, with
	// the rest of the URL as it is.
	const url = "postgres://postgres:secret@127.0.0.1:6545/acme?sslmode=disable"
	if v, ok := value(testEnv(root, runs, url), "DB_URL"); !ok || v != "postgres://postgres:secret@127.0.0.1:6545/"+runs+"?sslmode=disable" {
		t.Fatalf("DB_URL is %q (set: %v)", v, ok)
	}
	t.Setenv("DB_URL", url)
	if v, _ := value(testEnv(root, runs, url), "DB_URL"); v != "postgres://postgres:secret@127.0.0.1:6545/"+runs+"?sslmode=disable" {
		t.Fatalf("with the shell's URL: DB_URL is %q", v)
	}
}

func TestPhpunitSelectedFollowsTheRunner(t *testing.T) {
	for _, tc := range []struct {
		args string
		file string
		none bool
	}{
		{"", "", false},
		{"--filter=Unit -v", "", false},
		{"-c phpunit.xml --filter=Unit", "phpunit.xml", false},
		{"--configuration phpunit.pgsql.xml", "phpunit.pgsql.xml", false},
		{"--configuration=phpunit.pgsql.xml -c x", "x", false},
		{"-c --no-configuration", "", true}, // -c names no file: the runner's problem, not Flock's
		{"--no-configuration", "", true},
		{"--no-configuration -c a.xml", "a.xml", false},
		{"-c --filter=Unit", "", false}, // no file is named: not Flock's to read
	} {
		if file, none := phpunitSelected(strings.Fields(tc.args)); file != tc.file || none != tc.none {
			t.Errorf("%s: got %q %v, want %q %v", tc.args, file, none, tc.file, tc.none)
		}
	}
}

// endedAs is the error of a process that ended with code, as the tests' does.
func endedAs(t *testing.T, code int) error {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "FLOCK_TEST_EXIT="+strconv.Itoa(code))
	return cmd.Run()
}

// TestHelperProcess is no test: it is the process TestExitCodeIsTheTests ends as asked.
func TestHelperProcess(t *testing.T) {
	if code, _ := strconv.Atoi(os.Getenv("FLOCK_TEST_EXIT")); os.Getenv("FLOCK_TEST_EXIT") != "" {
		os.Exit(code)
	}
}

// exitCode is how the tests ended, as a shell reports it.
func TestExitCodeIsTheTests(t *testing.T) {
	for _, code := range []int{0, 1, 3} {
		if got := exitCode(endedAs(t, code)); got != code {
			t.Errorf("tests ending with %d: Flock ends with %d", code, got)
		}
	}
	if exitCode(errors.New("could not start")) != 1 {
		t.Fatal("a command that couldn't run ends with 1")
	}
	if exitCode(nil) != 0 {
		t.Fatal("no error ends with 0")
	}
}

func TestTestHelpMentionsKeep(t *testing.T) {
	var out strings.Builder
	cmd := newTestCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "--keep") || !strings.Contains(out.String(), "--drop") || !strings.Contains(out.String(), "Usage:") {
		t.Fatalf("the help says: %s", out.String())
	}
}
