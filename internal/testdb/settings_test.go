package testdb

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	if !reflect.DeepEqual(s, want) {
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
	if s.Connection != "pgsql" || s.Host != "localhost" || s.Port != 5433 || s.Database != "acme_dev" || len(s.URLs) != 1 || s.URLs[0].Key != "DB_URL" {
		t.Fatalf("got %+v", s)
	}
	u, err := s.URLs[0].WithDatabase("acme_dev_testing_p7")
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
	u, _ = s.URLs[0].WithDatabase("run")
	if u != "pgsql://127.0.0.1/run?database=run&sslmode=disable" {
		t.Fatalf("WithDatabase with a query database: %q", u)
	}

	// Laravel 10's DATABASE_URL, without a database or port: those come from the other settings.
	dir = t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=acme\nDATABASE_URL=postgres://127.0.0.1\n")
	s, _ = ReadSettings(dir, "", env(nil))
	if len(s.URLs) != 1 || s.URLs[0].Key != "DATABASE_URL" || s.Database != "acme" || s.Port != 5432 {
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

func TestReadSettingsCommentWithoutSpace(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql#prod\nDB_DATABASE=\"acme#1\"\n")
	if s, _ := ReadSettings(dir, "", env(nil)); s.Connection != "pgsql" || s.Database != "acme#1" {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsBothURLs(t *testing.T) {
	dir := t.TempDir()
	// Both on the same server: each gets the run's database, whichever the app reads.
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_URL=pgsql://localhost/acme\nDATABASE_URL=postgres://127.0.0.1:5432/legacy\n")
	s, err := ReadSettings(dir, "", env(nil))
	if err != nil || len(s.URLs) != 2 || s.URLs[0].Key != "DB_URL" || s.URLs[1].Key != "DATABASE_URL" || s.Database != "acme" {
		t.Fatalf("same server: %+v, %v", s, err)
	}

	// An empty one doesn't count.
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=shared\nDATABASE_URL=\n")
	if s, err = ReadSettings(dir, "", env(nil)); err != nil || len(s.URLs) != 0 || s.Database != "shared" {
		t.Fatalf("empty: %+v, %v", s, err)
	}

	// MySQL and MariaDB on one port are one server of Flock's.
	write(t, dir, ".env", "DB_URL=mysql://127.0.0.1:3306/acme\nDATABASE_URL=mariadb://localhost:3306/legacy\n")
	if s, err = ReadSettings(dir, "", env(nil)); err != nil || len(s.URLs) != 2 {
		t.Fatalf("mysql and mariadb: %+v, %v", s, err)
	}

	// The settings without the URLs are kept, for an app that reads none.
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_HOST=127.0.0.1\nDATABASE_URL=sqlite:///unused.db\n")
	if s, err = ReadSettings(dir, "", env(nil)); err != nil || s.Connection != "sqlite" || s.WithoutURLs == nil || s.WithoutURLs.Connection != "pgsql" || s.WithoutURLs.Port != 5432 {
		t.Fatalf("without the URLs: %+v, %v", s, err)
	}

	// An invalid URL's error leaves its password out.
	write(t, dir, ".env", "DB_URL=pgsql://user:s3cret@127.0.0.1:bad/acme\n")
	if _, err = ReadSettings(dir, "", env(nil)); err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "DB_URL") {
		t.Fatalf("invalid URL: %v", err)
	}

	// On different servers, which one the tests use can't be told.
	for _, other := range []string{"sqlite:///unused.db", "pgsql://127.0.0.1:5433/acme", "pgsql://db.example/acme"} {
		write(t, dir, ".env", "DB_URL=pgsql://127.0.0.1/acme\nDATABASE_URL="+other+"\n")
		if _, err := ReadSettings(dir, "", env(nil)); err == nil || !strings.Contains(err.Error(), "different database servers") {
			t.Errorf("DATABASE_URL=%s: %v", other, err)
		}
	}
}
