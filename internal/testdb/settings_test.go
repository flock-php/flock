package testdb

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func env(vars map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := vars[key]
		return v, ok
	}
}

const phpunitXML = `<?xml version="1.0" encoding="UTF-8"?>
<phpunit>
    <php>
        <env name="APP_ENV" value="testing"/>
        <env name="DB_DATABASE" value="acme_testing" force="true"/>
    </php>
</phpunit>`

func TestReadSettings(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_HOST=127.0.0.1\nDB_PORT=5433\nDB_DATABASE=acme\n")
	write(t, dir, "phpunit.xml", phpunitXML)

	s, err := ReadSettings(dir, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{Connection: "pgsql", Host: "127.0.0.1", Port: 5433, Database: "acme_testing"}
	if s != want {
		t.Fatalf("got %+v, want %+v", s, want)
	}
	if !s.Local() {
		t.Fatal("127.0.0.1 is local")
	}

	// The environment wins over <env>, force="true" included: Laravel reads $_SERVER first.
	s, _ = ReadSettings(dir, "", env(map[string]string{"DB_DATABASE": "other"}))
	if s.Database != "other" {
		t.Fatalf("environment: %q", s.Database)
	}
}

func TestReadSettingsServerWins(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\n")
	write(t, dir, "phpunit.xml.dist", `<phpunit><php><server name="DB_DATABASE" value="fixed"/></php></phpunit>`)

	s, err := ReadSettings(dir, "", env(map[string]string{"DB_DATABASE": "other"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Database != "fixed" || s.Fixed != "DB_DATABASE" {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsSQLiteAndDefaults(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=acme\n")
	write(t, dir, ".env.testing", "DB_CONNECTION=mysql\nDB_HOST=db.internal\n")
	write(t, dir, "phpunit.xml", `<phpunit><php><env name="DB_CONNECTION" value="sqlite"/></php></phpunit>`)

	s, err := ReadSettings(dir, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.Connection != "sqlite" {
		t.Fatalf("phpunit.xml's connection: %q", s.Connection)
	}

	// Without APP_ENV, Laravel reads .env.
	_ = os.Remove(filepath.Join(dir, "phpunit.xml"))
	s, _ = ReadSettings(dir, "", env(nil))
	if s.Connection != "pgsql" || s.Database != "acme" {
		t.Fatalf("without APP_ENV: %+v", s)
	}

	// With APP_ENV=testing, .env.testing replaces .env; the port defaults to the engine's.
	s, _ = ReadSettings(dir, "", env(map[string]string{"APP_ENV": "testing"}))
	if s.Connection != "mysql" || s.Port != 3306 || s.Database != "" || s.Local() {
		t.Fatalf("got %+v", s)
	}

	// APP_ENV from phpunit.xml picks the file; one that doesn't exist falls back to .env.
	write(t, dir, ".env.ci", "DB_CONNECTION=mariadb\n")
	write(t, dir, "phpunit.xml", `<phpunit><php><env name="APP_ENV" value="ci"/></php></phpunit>`)
	if s, _ = ReadSettings(dir, "", env(nil)); s.Connection != "mariadb" {
		t.Fatalf(".env.ci: %+v", s)
	}
	if s, _ = ReadSettings(dir, "", env(map[string]string{"APP_ENV": "staging"})); s.Connection != "pgsql" {
		t.Fatalf("no .env.staging: %+v", s)
	}
}

func TestReadSettingsWithoutFiles(t *testing.T) {
	s, err := ReadSettings(t.TempDir(), "", env(map[string]string{"DB_CONNECTION": "pgsql"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Connection != "pgsql" || s.Port != 5432 {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsURL(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=mysql\nDB_DATABASE=acme\nDB_URL=postgresql://postgres@localhost:5433/acme%5Fdev?sslmode=disable\n")

	s, err := ReadSettings(dir, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	// The URL's driver, host, port and database win, as in Laravel.
	if s.Connection != "pgsql" || s.Host != "localhost" || s.Port != 5433 || s.Database != "acme_dev" || s.URLKey != "DB_URL" {
		t.Fatalf("got %+v", s)
	}
	u, err := s.WithDatabase("acme_dev_testing_p7")
	if err != nil || u != "postgresql://postgres@localhost:5433/acme_dev_testing_p7?sslmode=disable" {
		t.Fatalf("WithDatabase: %q, %v", u, err)
	}

	// The query's options come after the path, as in Laravel, and the run's database replaces
	// both.
	write(t, dir, ".env", "DB_URL=pgsql://127.0.0.1/acme?database=shared&sslmode=disable\n")
	s, _ = ReadSettings(dir, "", env(nil))
	if s.Database != "shared" {
		t.Fatalf("query database: %+v", s)
	}
	u, _ = s.WithDatabase("run")
	if u != "pgsql://127.0.0.1/run?database=run&sslmode=disable" {
		t.Fatalf("WithDatabase with a query database: %q", u)
	}

	// Laravel 10's DATABASE_URL, without a database or port: those come from the other settings.
	dir = t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=acme\nDATABASE_URL=postgres://127.0.0.1\n")
	s, _ = ReadSettings(dir, "", env(nil))
	if s.URLKey != "DATABASE_URL" || s.Database != "acme" || s.Port != 5432 {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsFixedURL(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "phpunit.xml", `<phpunit><php><server name="DB_URL" value="pgsql://127.0.0.1/fixed"/></php></phpunit>`)
	s, err := ReadSettings(dir, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.Fixed != "DB_URL" || s.Database != "fixed" {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsSocketAndCache(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=mysql\nDB_SOCKET=/tmp/mysql.sock\n")
	s, _ := ReadSettings(dir, "", env(nil))
	if s.Socket != "/tmp/mysql.sock" || s.CachedConfig != "" {
		t.Fatalf("got %+v", s)
	}

	if err := os.MkdirAll(filepath.Join(dir, "bootstrap", "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "bootstrap/cache/config.php", "<?php return [];")
	s, _ = ReadSettings(dir, "", env(nil))
	if s.CachedConfig != filepath.Join(dir, "bootstrap", "cache", "config.php") {
		t.Fatalf("cached config: %q", s.CachedConfig)
	}

	// APP_CONFIG_CACHE moves it, relative to the project.
	s, _ = ReadSettings(dir, "", env(map[string]string{"APP_CONFIG_CACHE": "storage/config.php"}))
	if s.CachedConfig != "" {
		t.Fatalf("APP_CONFIG_CACHE: %q", s.CachedConfig)
	}
}

func TestReadSettingsConfiguration(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "phpunit.xml", `<phpunit><php><env name="DB_CONNECTION" value="sqlite"/></php></phpunit>`)
	write(t, dir, "phpunit.pgsql.xml", `<phpunit><php><env name="DB_CONNECTION" value="pgsql"/></php></phpunit>`)
	if err := os.MkdirAll(filepath.Join(dir, "ci"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "ci/phpunit.xml.dist", `<phpunit><php><env name="DB_CONNECTION" value="mysql"/></php></phpunit>`)
	write(t, dir, ".env", "DB_CONNECTION=mariadb\n")

	for config, want := range map[string]string{"": "sqlite", "phpunit.pgsql.xml": "pgsql", "ci": "mysql", NoConfiguration: "mariadb"} {
		s, err := ReadSettings(dir, config, env(nil))
		if err != nil {
			t.Fatalf("%q: %v", config, err)
		}
		if s.Connection != want {
			t.Errorf("configuration %q: %q, want %q", config, s.Connection, want)
		}
	}
	if _, err := ReadSettings(dir, "missing.xml", env(nil)); err == nil {
		t.Error("a configuration that doesn't exist is an error")
	}
}

func TestConfiguration(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"--filter", "x"}, ""},
		{[]string{"-c", "phpunit.pgsql.xml"}, "phpunit.pgsql.xml"},
		{[]string{"-cphpunit.pgsql.xml"}, "phpunit.pgsql.xml"},
		{[]string{"--configuration", "ci"}, "ci"},
		{[]string{"--configuration=ci/phpunit.xml", "--parallel"}, "ci/phpunit.xml"},
		{[]string{"--no-configuration"}, NoConfiguration},
		{[]string{"--", "-c", "x"}, ""},
	}
	for _, tt := range tests {
		if got := Configuration(tt.args); got != tt.want {
			t.Errorf("Configuration(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}

func TestReadSettingsURLQuery(t *testing.T) {
	dir := t.TempDir()
	// PHP keeps the last of repeated options.
	write(t, dir, ".env", "DB_URL=pgsql://127.0.0.1/shared?host=remote.example&host=127.0.0.1\n")
	if s, _ := ReadSettings(dir, "", env(nil)); s.Host != "127.0.0.1" || !s.Local() {
		t.Fatalf("repeated host: %+v", s)
	}

	// An empty unix_socket replaces DB_SOCKET: the connection goes through TCP.
	write(t, dir, ".env", "DB_SOCKET=/tmp/mysql.sock\nDB_URL=mysql://127.0.0.1/shared?unix_socket=\n")
	if s, _ := ReadSettings(dir, "", env(nil)); s.Socket != "" {
		t.Fatalf("empty unix_socket: %+v", s)
	}
	write(t, dir, ".env", "DB_URL=mysql://127.0.0.1/shared?unix_socket=/tmp/mysql.sock\n")
	if s, _ := ReadSettings(dir, "", env(nil)); s.Socket != "/tmp/mysql.sock" {
		t.Fatalf("unix_socket: %+v", s)
	}
}

func TestReadSettingsDotenvReferences(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "TEST_DRIVER=pgsql\nDB_CONNECTION=\"${TEST_DRIVER}\"\nDB_DATABASE='${LITERAL}'\nDB_HOST=${UNSET}\n")
	s, err := ReadSettings(dir, "", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.Connection != "pgsql" || s.Database != "${LITERAL}" || s.Host != "${UNSET}" {
		t.Fatalf("got %+v", s)
	}
	// The environment wins over the file's own assignment.
	if s, _ = ReadSettings(dir, "", env(map[string]string{"TEST_DRIVER": "mysql"})); s.Connection != "mysql" {
		t.Fatalf("from the environment: %+v", s)
	}
}

func TestReadSettingsURLKeyTheConfigReads(t *testing.T) {
	dir := t.TempDir()
	// A DATABASE_URL left from before Laravel 11, which reads DB_URL only.
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=shared\nDATABASE_URL=sqlite:///unused.db\n")
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "config/database.php", `<?php return ['connections' => ['pgsql' => ['url' => env('DB_URL')]]];`)
	s, _ := ReadSettings(dir, "", env(nil))
	if s.Connection != "pgsql" || s.Database != "shared" || s.URLKey != "" {
		t.Fatalf("Laravel 11: %+v", s)
	}

	// Laravel 10's config reads DATABASE_URL.
	write(t, dir, "config/database.php", `<?php return ['connections' => ['pgsql' => ['url' => env("DATABASE_URL")]]];`)
	if s, _ = ReadSettings(dir, "", env(nil)); s.URLKey != "DATABASE_URL" || s.Connection != "sqlite" {
		t.Fatalf("Laravel 10: %+v", s)
	}
}

func TestReadSettingsCommentWithoutSpace(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql#prod\nDB_DATABASE=\"acme#1\"\n")
	if s, _ := ReadSettings(dir, "", env(nil)); s.Connection != "pgsql" || s.Database != "acme#1" {
		t.Fatalf("got %+v", s)
	}
}

func TestURLKeys(t *testing.T) {
	config := `<?php
// 'url' => env('DATABASE_URL'), in a comment
return [
    'default' => env('DB_CONNECTION', 'sqlite'),
    'connections' => [
        'mysql' => ['driver' => 'mysql', 'url' => env('DB_URL')],
        'mariadb' => ['driver' => 'mariadb', 'url' => env('DATABASE_URL', env('DB_URL'))],
        'pgsql' => array(
            'driver' => 'pgsql',
            /* 'url' => env('DB_URL'), */
            'url' => env ( "DATABASE_URL" ),
            'search_path' => 'public', # [not a bracket
            'note' => "set env('DB_URL') to override",
            'options' => [env('DB_URL')],
        ),
        'global' => ['url' => \env('DATABASE_URL'), 'other' => Foo\env('DB_URL')],
        'partial' => ['url' => env('DB_URL' . '_PRIMARY', env('DATABASE_URL'))],
    ],
];`
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "config/database.php", config)
	for connection, want := range map[string][]string{
		"pgsql":   {"DATABASE_URL"},
		"mysql":   {"DB_URL"},
		"mariadb": {"DATABASE_URL", "DB_URL"}, // the outer call first, as Laravel tries them
		"global":  {"DATABASE_URL"},           // \env() is env(), Foo\env() isn't
		"partial": {"DATABASE_URL"},           // env('DB_URL' . '_PRIMARY') doesn't read DB_URL
		"unknown": {"DB_URL", "DATABASE_URL"}, // no entry: the whole file, comments aside, in order
	} {
		if got, _ := urlKeys(dir, connection); !slices.Equal(varKeys(got), want) {
			t.Errorf("urlKeys(%s) = %v, want %v", connection, got, want)
		}
	}
	if got, fromConfig := urlKeys(t.TempDir(), "pgsql"); !slices.Equal(varKeys(got), []string{"DB_URL", "DATABASE_URL"}) || fromConfig {
		t.Errorf("without config/database.php: %v", got)
	}
}

// varKeys are the variables of vars, each once, in order.
func varKeys(vars []urlVar) []string {
	var keys []string
	for _, v := range vars {
		if !slices.Contains(keys, v.Key) {
			keys = append(keys, v.Key)
		}
	}
	return keys
}

func TestReadSettingsEmptyURLOrElse(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDATABASE_URL=\nDB_URL=pgsql://127.0.0.1/shared\n")
	for config, want := range map[string]string{
		// ?: goes on when DATABASE_URL is empty.
		`env('DATABASE_URL') ?: env('DB_URL')`: "DB_URL",
		// Also past the defaults of the call it follows: DATABASE_URL set, empty, is its value.
		`env('DATABASE_URL', env('LEGACY_URL')) ?: env('DB_URL')`: "DB_URL",
		`env('DATABASE_URL', env('DB_URL')) ?: env('X')`:          "",
		// ?? only goes on when it is unset.
		`env('DATABASE_URL') ?? env('DB_URL')`: "",
		// Spaced, and around parentheses, it is still ?:; a full ternary isn't.
		`env('DATABASE_URL') ? : env('DB_URL')`:          "DB_URL",
		`(env('DATABASE_URL')) ?: env('DB_URL')`:         "DB_URL",
		`env('DATABASE_URL') ? env('X') : env('DB_URL')`: "",
		// A repeated call stops at its empty value, before its own default.
		`env('DATABASE_URL') ?: env('DATABASE_URL', env('DB_URL'))`: "",
	} {
		write(t, dir, "config/database.php", `<?php return ['connections' => ['pgsql' => ['url' => `+config+`]]];`)
		if s, err := ReadSettings(dir, "", env(nil)); err != nil || s.URLKey != want {
			t.Errorf("%s: %+v, %v, want the URL from %q", config, s, err, want)
		}
	}

	// Unset, the repeated call's default is DB_URL.
	write(t, dir, "config/database.php", `<?php return ['connections' => ['pgsql' => ['url' => env('DATABASE_URL') ?: env('DATABASE_URL', env('DB_URL'))]]];`)
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_URL=pgsql://127.0.0.1/shared\n")
	if s, err := ReadSettings(dir, "", env(nil)); err != nil || s.URLKey != "DB_URL" {
		t.Errorf("unset DATABASE_URL, repeated: %+v, %v", s, err)
	}
}

func TestReadSettingsEmptyOuterURL(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "config/database.php", `<?php return ['connections' => ['pgsql' => ['url' => env('DATABASE_URL', env('DB_URL'))]]];`)
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=shared\nDATABASE_URL=\nDB_URL=sqlite:///unused.db\n")

	// DATABASE_URL is set, empty: Laravel takes it, so no URL, not DB_URL.
	s, _ := ReadSettings(dir, "", env(nil))
	if s.Connection != "pgsql" || s.Database != "shared" || s.URLKey != "" {
		t.Fatalf("empty DATABASE_URL: %+v", s)
	}

	// Unset, the default is DB_URL.
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_URL=sqlite:///unused.db\n")
	if s, _ = ReadSettings(dir, "", env(nil)); s.URLKey != "DB_URL" || s.Connection != "sqlite" {
		t.Fatalf("unset DATABASE_URL: %+v", s)
	}
}
