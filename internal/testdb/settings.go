package testdb

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"flock/internal/dbserver"
	"flock/internal/worktree"
)

// Settings are the database settings a project's tests run with.
type Settings struct {
	Connection string // DB_CONNECTION: "pgsql", "mysql", "mariadb", "sqlite", ...
	Host       string
	Port       int
	Database   string
	// ServerDatabase is set when phpunit.xml sets DB_DATABASE in <server>, which Laravel reads
	// before the environment: the run's database can't be handed to the tests.
	ServerDatabase bool
}

// ReadSettings finds the settings the tests of the project in dir run with, the way Laravel does.
// Laravel reads $_SERVER, then $_ENV. PHPUnit sets phpunit.xml's <server> in $_SERVER, and its
// <env> only in $_ENV and putenv (force="true" included), while PHP fills $_SERVER from the
// environment. So the order is: <server>, the environment (lookup), <env>, then .env.testing,
// else .env. phpunit.xml.dist counts when there is no phpunit.xml.
func ReadSettings(dir string, lookup func(string) (string, bool)) (Settings, error) {
	phpunit, err := readPHPUnit(dir)
	if err != nil {
		return Settings{}, err
	}
	dotenv, err := worktree.ReadDotenv(filepath.Join(dir, ".env.testing"))
	if errors.Is(err, os.ErrNotExist) {
		dotenv, err = worktree.ReadDotenv(filepath.Join(dir, ".env"))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Settings{}, err
	}

	get := func(key string) string {
		if v, ok := phpunit[key]; ok && v.server {
			return v.value
		}
		if v, ok := lookup(key); ok {
			return v
		}
		if v, ok := phpunit[key]; ok {
			return v.value
		}
		if dotenv != nil {
			return dotenv.Get(key)
		}
		return ""
	}

	s := Settings{
		Connection:     get("DB_CONNECTION"),
		Host:           get("DB_HOST"),
		Database:       get("DB_DATABASE"),
		ServerDatabase: phpunit["DB_DATABASE"].server,
	}
	s.Port, _ = strconv.Atoi(get("DB_PORT"))
	if s.Port == 0 {
		s.Port = dbserver.DefaultPort(s.Connection)
	}
	return s, nil
}

// Local reports whether the settings reach a server on this machine.
func (s Settings) Local() bool { return dbserver.IsLocal(s.Host) }

type phpunitVar struct {
	value  string
	server bool // set in <server>, which wins over the environment
}

// readPHPUnit reads the variables phpunit.xml (or phpunit.xml.dist) sets in <php>.
func readPHPUnit(dir string) (map[string]phpunitVar, error) {
	var data []byte
	var err error
	for _, name := range []string{"phpunit.xml", "phpunit.xml.dist"} {
		data, err = os.ReadFile(filepath.Join(dir, name))
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	type entry struct {
		Name  string `xml:"name,attr"`
		Value string `xml:"value,attr"`
	}
	var doc struct {
		PHP struct {
			Env    []entry `xml:"env"`
			Server []entry `xml:"server"`
		} `xml:"php"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	vars := map[string]phpunitVar{}
	for _, e := range doc.PHP.Env {
		vars[e.Name] = phpunitVar{value: e.Value}
	}
	for _, e := range doc.PHP.Server {
		vars[e.Name] = phpunitVar{value: e.Value, server: true}
	}
	return vars, nil
}
