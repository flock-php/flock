package testdb

import (
	"os"
	"path/filepath"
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

	s, err := ReadSettings(dir, env(nil))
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
	s, _ = ReadSettings(dir, env(map[string]string{"DB_DATABASE": "other"}))
	if s.Database != "other" {
		t.Fatalf("environment: %q", s.Database)
	}
}

func TestReadSettingsServerWins(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\n")
	write(t, dir, "phpunit.xml.dist", `<phpunit><php><server name="DB_DATABASE" value="fixed"/></php></phpunit>`)

	s, err := ReadSettings(dir, env(map[string]string{"DB_DATABASE": "other"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Database != "fixed" || !s.ServerDatabase {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsSQLiteAndDefaults(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "DB_CONNECTION=pgsql\nDB_DATABASE=acme\n")
	write(t, dir, ".env.testing", "DB_CONNECTION=mysql\nDB_HOST=db.internal\n")
	write(t, dir, "phpunit.xml", `<phpunit><php><env name="DB_CONNECTION" value="sqlite"/></php></phpunit>`)

	s, err := ReadSettings(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.Connection != "sqlite" {
		t.Fatalf("phpunit.xml's connection: %q", s.Connection)
	}

	// .env.testing replaces .env; the port defaults to the engine's.
	_ = os.Remove(filepath.Join(dir, "phpunit.xml"))
	s, _ = ReadSettings(dir, env(nil))
	if s.Connection != "mysql" || s.Port != 3306 || s.Database != "" || s.Local() {
		t.Fatalf("got %+v", s)
	}
}

func TestReadSettingsWithoutFiles(t *testing.T) {
	s, err := ReadSettings(t.TempDir(), env(map[string]string{"DB_CONNECTION": "pgsql"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Connection != "pgsql" || s.Port != 5432 {
		t.Fatalf("got %+v", s)
	}
}
