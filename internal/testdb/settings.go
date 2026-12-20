package testdb

import (
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"flock/internal/dbserver"
	"flock/internal/worktree"
)

// NoConfiguration is the configuration ReadSettings takes for PHPUnit's --no-configuration.
const NoConfiguration = "\x00none"

// Settings are the database settings a project's tests run with.
type Settings struct {
	Connection string // the driver: "pgsql", "mysql", "mariadb", "sqlite", ...
	Host       string
	Port       int
	Database   string
	// Socket is DB_SOCKET, which MySQL and MariaDB connect through instead of the host and port.
	Socket string
	// URLs are the connection URLs that are set, DB_URL and DATABASE_URL (Laravel 11's and the one
	// before), in that order. Laravel takes a URL's driver, host, port and database over the
	// other settings, so the run's database goes in each: one the app doesn't read changes nothing.
	URLs []URL
	// WithoutURLs are the settings without the URLs, those of an app that reads none of them;
	// nil when no URL is set.
	WithoutURLs *Settings
	// Fixed names a setting phpunit.xml sets in <server>, which Laravel reads before the
	// environment: then the run's database can't be handed to the tests.
	Fixed string
	// CachedConfig is Laravel's cached configuration when there is one: the tests then read the
	// database from it, not from the environment.
	CachedConfig string
}

// ReadSettings finds the settings the tests of the project in dir run with, the way Laravel does.
// Laravel reads $_SERVER, then $_ENV. PHPUnit sets phpunit.xml's <server> in $_SERVER, and its
// <env> only in $_ENV and putenv (force="true" included), while PHP fills $_SERVER from the
// environment. So the order is: <server>, the environment (lookup), <env>, then the dotenv file:
// .env.<APP_ENV> when APP_ENV is set and that file exists, else .env.
//
// configuration is the file (or directory) PHPUnit is given with --configuration, relative to
// dir; "" for phpunit.xml, else phpunit.xml.dist; NoConfiguration for none.
func ReadSettings(dir, configuration string, lookup func(string) (string, bool)) (Settings, error) {
	phpunit, err := readPHPUnit(dir, configuration)
	if err != nil {
		return Settings{}, err
	}
	// Set before any dotenv file is read, as Laravel's LoadEnvironmentVariables reads it.
	beforeDotenv := func(key string) (string, bool) {
		if v, ok := phpunit[key]; ok && v.server {
			return v.value, true
		}
		if v, ok := lookup(key); ok {
			return v, true
		}
		if v, ok := phpunit[key]; ok {
			return v.value, true
		}
		return "", false
	}
	dotenv, err := readDotenv(dir, beforeDotenv)
	if err != nil {
		return Settings{}, err
	}
	get := func(key string) (string, bool) {
		if v, ok := beforeDotenv(key); ok {
			return v, true
		}
		if dotenv != nil && dotenv.Has(key) {
			return dotenv.Resolve(key, beforeDotenv), true
		}
		return "", false
	}
	value := func(key string) string {
		v, _ := get(key)
		return v
	}

	s := Settings{
		Connection: value("DB_CONNECTION"),
		Host:       value("DB_HOST"),
		Database:   value("DB_DATABASE"),
		Socket:     value("DB_SOCKET"),
	}
	s.Port, _ = strconv.Atoi(value("DB_PORT"))
	discrete := s
	for _, key := range urlKeys {
		v := value(key)
		if v == "" {
			continue
		}
		u := URL{Key: key, Value: v}
		with := discrete
		if err := with.applyURL(u); err != nil {
			return Settings{}, err
		}
		if len(s.URLs) == 0 {
			with.URLs = s.URLs
			s = with
		} else if !with.sameServer(s) {
			return Settings{}, fmt.Errorf("%s and %s point to different database servers, so flock test can't tell which one the tests use: unset the one config/database.php doesn't read", s.URLs[0].Key, key)
		}
		s.URLs = append(s.URLs, u)
	}
	if s.Port == 0 {
		s.Port = dbserver.DefaultPort(s.Connection)
	}
	if len(s.URLs) > 0 {
		if discrete.Port == 0 {
			discrete.Port = dbserver.DefaultPort(discrete.Connection)
		}
		s.WithoutURLs = &discrete
	}
	fixed := []string{"DB_DATABASE"}
	for _, u := range s.URLs {
		fixed = append(fixed, u.Key)
	}
	for _, key := range fixed {
		if phpunit[key].server {
			s.Fixed = key
		}
	}

	cache := filepath.Join(dir, "bootstrap", "cache", "config.php")
	if v, ok := get("APP_CONFIG_CACHE"); ok && v != "" {
		cache = v
		if !filepath.IsAbs(v) {
			cache = filepath.Join(dir, v)
		}
	}
	if info, err := os.Stat(cache); err == nil && info.Mode().IsRegular() {
		s.CachedConfig = cache
	}
	return s, nil
}

// urlKeys are the variables a Laravel project reads its database URL from: DB_URL since Laravel
// 11, DATABASE_URL before.
var urlKeys = []string{"DB_URL", "DATABASE_URL"}

// A URL is a database URL variable and its value.
type URL struct{ Key, Value string }

// sameServer reports whether s and o reach the same database server.
func (s Settings) sameServer(o Settings) bool {
	port := func(x Settings) int {
		if x.Port == 0 {
			return dbserver.DefaultPort(x.Connection)
		}
		return x.Port
	}
	// Flock runs MySQL and MariaDB as one server per port: either driver reaches it.
	family := func(x Settings) string {
		if x.Connection == "mariadb" {
			return "mysql"
		}
		return x.Connection
	}
	sameHost := s.Host == o.Host || (dbserver.IsLocal(s.Host) && dbserver.IsLocal(o.Host))
	return family(s) == family(o) && sameHost && port(s) == port(o) && s.Socket == o.Socket
}

// readDotenv reads the dotenv file Laravel loads: .env.<APP_ENV> when APP_ENV is set and that
// file exists, else .env; nil when there is none.
func readDotenv(dir string, get func(string) (string, bool)) (*worktree.Dotenv, error) {
	if env, _ := get("APP_ENV"); env != "" {
		dotenv, err := worktree.ReadDotenv(filepath.Join(dir, ".env."+env))
		if !errors.Is(err, os.ErrNotExist) {
			return dotenv, err
		}
	}
	dotenv, err := worktree.ReadDotenv(filepath.Join(dir, ".env"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return dotenv, err
}

// pdoDrivers are the drivers Laravel reads from a URL's scheme, other than the scheme itself.
var pdoDrivers = map[string]string{"mysql2": "mysql", "postgres": "pgsql", "postgresql": "pgsql", "sqlite3": "sqlite", "mssql": "sqlsrv"}

// applyURL takes the URL's driver, host, port and database over the other settings, then its
// query's, as Laravel's ConfigurationUrlParser does.
func (s *Settings) applyURL(v URL) error {
	u, err := parseURL(v.Value)
	if err != nil {
		return fmt.Errorf("%s: %w", v.Key, err)
	}
	if driver := u.Scheme; driver != "" {
		if alias, ok := pdoDrivers[driver]; ok {
			driver = alias
		}
		s.Connection = driver
	}
	if host := u.Hostname(); host != "" {
		s.Host = host
	}
	if port, _ := strconv.Atoi(u.Port()); port != 0 {
		s.Port = port
	}
	if db := strings.TrimPrefix(u.Path, "/"); db != "" {
		if decoded, err := url.PathUnescape(db); err == nil {
			db = decoded
		}
		s.Database = db
	}
	// PHP's parse_str keeps the last of repeated options.
	q := u.Query()
	last := func(key string) (string, bool) {
		vs, ok := q[key]
		if !ok || len(vs) == 0 {
			return "", false
		}
		return vs[len(vs)-1], true
	}
	if v, _ := last("driver"); v != "" {
		s.Connection = v
	}
	if v, _ := last("host"); v != "" {
		s.Host = v
	}
	if v, _ := last("port"); v != "" {
		if port, _ := strconv.Atoi(v); port != 0 {
			s.Port = port
		}
	}
	if v, _ := last("database"); v != "" {
		s.Database = v
	}
	// Even empty: it replaces DB_SOCKET, and the connection then goes through the host and port.
	if v, ok := last("unix_socket"); ok {
		s.Socket = v
	}
	return nil
}

// parseURL parses a database URL, with an error that leaves the URL, and the password in it, out.
func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return nil, fmt.Errorf("invalid URL: %w", urlErr.Err)
	}
	return u, err
}

// WithDatabase is the URL with database name in it, in its path and in its query's database when
// it has one; the rest stays as it was.
func (v URL) WithDatabase(name string) (string, error) {
	u, err := parseURL(v.Value)
	if err != nil {
		return "", err
	}
	u.Path, u.RawPath = "/"+name, ""
	if q := u.Query(); q.Has("database") {
		q.Set("database", name) // every occurrence, so the last is the run's too
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

// Local reports whether the settings reach a server on this machine.
func (s Settings) Local() bool { return dbserver.IsLocal(s.Host) }

type phpunitVar struct {
	value  string
	server bool // set in <server>, which wins over the environment
}

// readPHPUnit reads the variables the PHPUnit configuration sets in <php>: phpunit.xml, else
// phpunit.xml.dist, in dir or in the directory configuration names; or the file it names.
func readPHPUnit(dir, configuration string) (map[string]phpunitVar, error) {
	if configuration == NoConfiguration {
		return nil, nil
	}
	candidates := []string{filepath.Join(dir, "phpunit.xml"), filepath.Join(dir, "phpunit.xml.dist")}
	if configuration != "" {
		path := configuration
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		candidates = []string{path}
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			candidates = []string{filepath.Join(path, "phpunit.xml"), filepath.Join(path, "phpunit.xml.dist")}
		}
	}

	var data []byte
	var err error
	for _, path := range candidates {
		data, err = os.ReadFile(path)
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	if errors.Is(err, os.ErrNotExist) && configuration == "" {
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

// Configuration is the PHPUnit configuration args select: the value of -c or --configuration,
// NoConfiguration for --no-configuration, "" for the default. Arguments after "--" don't count.
// The value may follow -c in the same argument (-cphpunit.xml), as PHPUnit takes it.
func Configuration(args []string) string {
	config := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return config
		case arg == "--no-configuration":
			config = NoConfiguration
		case (arg == "-c" || arg == "--configuration") && i+1 < len(args):
			config = args[i+1]
			i++
		case strings.HasPrefix(arg, "--configuration="):
			config = strings.TrimPrefix(arg, "--configuration=")
		case strings.HasPrefix(arg, "-c") && len(arg) > 2:
			config = strings.TrimPrefix(arg, "-c")
		}
	}
	return config
}
