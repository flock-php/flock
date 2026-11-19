package postgres

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"flock/internal/supervisor"
)

// InitDB creates a cluster in dataDir unless one exists. The superuser is "postgres"
// with trust auth, matching Laravel's defaults (DB_USERNAME=postgres, empty password).
func InitDB(binDir, dataDir string) error {
	if _, err := os.Stat(filepath.Join(dataDir, "PG_VERSION")); err == nil {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(dataDir), 0o700); err != nil {
		return err
	}

	initdb := filepath.Join(binDir, exe("initdb"))
	version := exec.Command(initdb, "--version")
	hideWindow(version)
	out, err := version.Output()
	if err != nil {
		return fmt.Errorf("initdb --version: %w", err)
	}

	args := append([]string{"-D", dataDir, "-U", "postgres", "--auth=trust", "-E", "UTF8"}, localeArgs(string(out))...)
	cmd := exec.Command(initdb, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("initdb: %w\n%s", err, out)
	}

	return nil
}

var initdbVersion = regexp.MustCompile(`\(PostgreSQL\) (\d+)`)

// localeArgs are initdb's locale options for the version it reports ("initdb (PostgreSQL) 18.6").
// The builds have no ICU, and the libc locales differ by platform. 17 and later use the builtin
// provider's C.UTF-8, which sorts like C but maps case beyond ASCII (lower('É') is 'é'), like the
// UTF-8 locales of production servers. Older versions have only C.
func localeArgs(version string) []string {
	if m := initdbVersion.FindStringSubmatch(version); m != nil {
		if major, _ := strconv.Atoi(m[1]); major >= 17 {
			return []string{"--locale=C", "--locale-provider=builtin", "--builtin-locale=C.UTF-8"}
		}
	}
	return []string{"--locale=C"}
}

// Spec runs postgres on 127.0.0.1:port. On unix the socket goes to runDir/.s.PGSQL.<port>;
// AF_UNIX paths are limited to ~104 bytes on macOS, so keep runDir short. preload goes into
// shared_preload_libraries.
func Spec(binDir, dataDir, runDir, logFile string, port int, preload ...string) supervisor.Spec {
	args := []string{"-D", dataDir, "-p", strconv.Itoa(port), "-c", "listen_addresses=127.0.0.1"}
	if len(preload) > 0 {
		args = append(args, "-c", "shared_preload_libraries="+strings.Join(preload, ","))
	}
	if slices.Contains(preload, "timescaledb") {
		// It reports usage to Timescale by default.
		args = append(args, "-c", "timescaledb.telemetry_level=off")
	}

	return supervisor.Spec{
		Name:       "postgres",
		Path:       filepath.Join(binDir, exe("postgres")),
		Args:       append(args, socketArgs(runDir)...),
		LogFile:    logFile,
		StopSignal: stopSignal,
		Stop:       stopFunc(binDir, dataDir),
	}
}

// ReplacePort rewrites the -p flag in a postgres Spec's Args to port.
func ReplacePort(args []string, port int) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i, a := range out {
		if a == "-p" && i+1 < len(out) {
			out[i+1] = strconv.Itoa(port)
			return out
		}
	}
	return out
}

// StopFast requests postgres' "fast" shutdown (roll back open transactions, checkpoint, exit)
// through pg_ctl, which signals the postmaster of dataDir: with SIGINT on unix, over its named
// pipe on Windows, which has no signals. It does not wait (-W); the caller waits for the exit.
func StopFast(binDir, dataDir string) error {
	cmd := exec.Command(filepath.Join(binDir, exe("pg_ctl")), "stop", "-D", dataDir, "-m", "fast", "-W")
	hideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pg_ctl stop: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
