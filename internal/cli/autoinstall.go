package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"flock/internal/api"
	"flock/internal/golang"
	"flock/internal/node"
	"flock/internal/php"
	"flock/internal/postgres"
	"flock/internal/rust"
)

// rustMissingError reports that a Rust shim (cargo, rustc, ...) or the laravel one found neither
// Flock's toolchain and Laravel CLI nor another on PATH.
type rustMissingError struct{ tool string }

func (e *rustMissingError) Error() string {
	if e.tool == rust.CLITool {
		return "the Laravel CLI is not installed (install it with `flock rust install`)"
	}
	return "Rust is not installed (install it with `flock rust install`)"
}

// goMissingError reports that a Go shim (go, gofmt) found neither Flock's toolchain nor another.
type goMissingError struct{}

func (e *goMissingError) Error() string {
	return "Go is not installed (install it with `flock go install`)"
}

// laravelCLIEnv is set for what Flock's laravel shim runs: a Rust or Go shim under it (the cargo
// or go that `laravel new` or an app's command runs) installs its toolchain without asking, with
// or without a terminal, as the person asked for a Rust or a Go app.
const laravelCLIEnv = "FLOCK_LARAVEL_CLI"

// installMissingRust installs, without asking, what a shim found missing (err) when that is the
// Laravel CLI (small, and Flock's to keep: the daemon installs it too, see ensureLaravelCLI) or
// Rust or Go for the Laravel CLI. It reports whether it installed something.
func installMissingRust(ctx context.Context, s *state, err error) (bool, error) {
	var rustErr *rustMissingError
	var goErr *goMissingError
	if errors.As(err, &goErr) {
		if os.Getenv(laravelCLIEnv) == "" {
			return false, nil
		}
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
		defer stop()
		return true, installRustPackages(ctx, s, os.Stderr, golang.Toolchain)
	}
	if !errors.As(err, &rustErr) {
		return false, nil
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	if rustErr.tool == rust.CLITool {
		return true, installRustPackages(ctx, s, os.Stderr, rust.CLI)
	}
	if os.Getenv(laravelCLIEnv) == "" {
		return false, nil
	}
	return true, installRustPackages(ctx, s, os.Stderr, rust.Toolchain)
}

// installRust installs the Rust toolchain and the Laravel CLI, whichever is missing: an app made
// with `laravel new` is compiled right away, so one comes with the other.
func installRust(ctx context.Context, s *state, out io.Writer) error {
	return installRustPackages(ctx, s, out, rust.Toolchain, rust.CLI)
}

// installGo installs the Go toolchain and the Laravel CLI, whichever is missing.
func installGo(ctx context.Context, s *state, out io.Writer) error {
	return installRustPackages(ctx, s, out, golang.Toolchain, rust.CLI)
}

// installRustPackages installs or updates the given ones of rust.Toolchain, golang.Toolchain and
// rust.CLI.
func installRustPackages(ctx context.Context, s *state, out io.Writer, packages ...string) error {
	installer := &rust.Installer{Root: s.root, Catalog: s.binaries()}
	shims := filepath.Join(s.root, "bin")
	for _, pkg := range []struct{ name, label string }{{rust.Toolchain, "Rust"}, {golang.Toolchain, "Go"}, {rust.CLI, "the Laravel CLI"}} {
		if !slices.Contains(packages, pkg.name) {
			continue
		}
		// Someone's own Rust (rustup) or Go is used as it is.
		own := ""
		switch pkg.name {
		case rust.Toolchain:
			own = rust.UserTool(os.Getenv("PATH"), shims, "cargo")
		case golang.Toolchain:
			own = golang.UserTool(os.Getenv("PATH"), shims, "go")
		}
		if own != "" {
			fmt.Fprintf(out, "using the %s that is installed already (%s)\n", pkg.label, own)
			continue
		}
		before := rust.Installed(s.root, pkg.name)
		if before == "" {
			fmt.Fprintf(out, "downloading %s…\n", pkg.label)
		}
		v, err := installer.Install(ctx, pkg.name)
		if ctx.Err() != nil {
			return fmt.Errorf("canceled — %s was not installed", pkg.label)
		}
		if err != nil {
			return err
		}
		if v != before {
			fmt.Fprintf(out, "installed %s %s\n", pkg.label, v)
		}
	}
	if slices.Contains(packages, rust.Toolchain) && !rust.HasCompiler() {
		fmt.Fprintf(out, "Rust builds with the system's C compiler, which isn't installed: %s.\n", rust.CompilerHint())
	}
	return nil
}

// phpMissingError reports that the PHP version a project (or the default) needs isn't installed.
type phpMissingError struct{ minor string }

func (e *phpMissingError) Error() string {
	return fmt.Sprintf("PHP %s is not installed (install it with `flock php install %s`)", e.minor, e.minor)
}

// errNoDefaultPHP and errNoDefaultNode: nothing pins a version and there is no default yet, which
// the daemon sets once it has installed the newest PHP and Node.js on its first run.
var (
	errNoDefaultPHP  = errors.New("no PHP is installed yet — Flock installs the newest one when it first starts (see Settings → PHP), or run `flock php install <version>`")
	errNoDefaultNode = errors.New("no Node.js is installed yet — Flock installs the newest LTS when it first starts (see Settings → Node), or run `flock node install <version>`")
)

// interactive reports whether a person is at the terminal. Shims run by IDEs, Composer scripts or
// pipes never prompt: a question nobody sees would hang them.
func interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

// confirm asks a yes/no question on stderr (keeping stdout clean); Enter picks the default.
func confirm(question string, defaultYes bool) bool {
	choices := "[y/N]"
	if defaultYes {
		choices = "[Y/n]"
	}
	fmt.Fprintf(os.Stderr, "%s %s ", question, choices)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr)
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	case "":
		return defaultYes
	}
	return false
}

// errRedisMissing, errPostgresMissing and errMySQLMissing: a redis-cli, psql/pg_dump/... or
// mysql/mysqldump shim found nothing installed.
var (
	errRedisMissing    = errors.New("neither Redis nor Valkey is installed — run `flock services install valkey`")
	errPostgresMissing = errors.New("PostgreSQL is not installed — run `flock services install postgres` (psql, pg_dump and the other client tools come with it)")
	errMySQLMissing    = errors.New("neither MySQL nor MariaDB is installed — run `flock services install mysql` (mysql and mysqldump come with it)")
)

// offerInstall asks whether to install the version a shim found missing (err) and installs it.
// It reports whether the version (or service) is installed now; when err is about something else, the user
// declines or nothing can be installed, it returns false and the shim reports err as before.
func offerInstall(ctx context.Context, s *state, err error) (bool, error) {
	var phpErr *phpMissingError
	var nodeErr *node.NotInstalledError
	var rustErr *rustMissingError
	var goErr *goMissingError
	var question string
	var install func(ctx context.Context) error

	switch {
	case errors.As(err, &phpErr):
		minor := phpErr.minor
		v, err := phpRelease(ctx, s.client(), minor)
		if errors.Is(err, api.ErrDaemonNotRunning) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if question, err = phpQuestion(v); err != nil {
			return false, err
		}
		install = func(ctx context.Context) error { return installPHP(ctx, s, minor, os.Stderr) }

	case errors.As(err, &nodeErr):
		question = fmt.Sprintf("Node.js %s isn't installed. Download and install it now?", nodeErr.Spec)
		install = func(ctx context.Context) error { return installNode(ctx, s, nodeErr.Spec, os.Stderr) }

	case errors.As(err, &rustErr):
		question = "Rust isn't installed. Download and install it now?"
		if v, ok := rust.Latest(s.binaries().Manifest(), rust.Toolchain); ok && v.Size > 0 {
			question = fmt.Sprintf("Rust isn't installed. Download Rust %s (%d MB) and install it now?", v.Version, v.Size>>20)
		}
		install = func(ctx context.Context) error { return installRust(ctx, s, os.Stderr) }

	case errors.As(err, &goErr):
		question = "Go isn't installed. Download and install it now?"
		if v, ok := rust.Latest(s.binaries().Manifest(), golang.Toolchain); ok && v.Size > 0 {
			question = fmt.Sprintf("Go isn't installed. Download Go %s (%d MB) and install it now?", v.Version, v.Size>>20)
		}
		install = func(ctx context.Context) error { return installGo(ctx, s, os.Stderr) }

	// Valkey speaks Redis' protocol, and its valkey-cli is the same as redis-cli.
	case errors.Is(err, errRedisMissing):
		question = "Neither Redis nor Valkey is installed. Install Valkey (the open-source Redis) and start it?"
		install = func(ctx context.Context) error {
			return installCatalogService(ctx, s, "valkey", "", 0, os.Stderr, os.Stderr)
		}

	// The client tools come with PostgreSQL itself; installing it starts the server like any install.
	case errors.Is(err, errPostgresMissing):
		question = fmt.Sprintf("PostgreSQL isn't installed. Install PostgreSQL %s (with psql, pg_dump and the other client tools) and start it on 127.0.0.1:%d?",
			postgres.DefaultMajor, s.cfg.Ports.Postgres)
		install = func(ctx context.Context) error {
			return runPostgres(ctx, s, os.Stderr, os.Stderr, postgres.DefaultMajor, "installing", func(ctx context.Context, ops pgOps) error {
				return ops.Install(ctx, postgres.DefaultMajor)
			})
		}

	// The clients come with MySQL itself; installing it starts the server like any install.
	case errors.Is(err, errMySQLMissing):
		question = "Neither MySQL nor MariaDB is installed. Install MySQL and start it?"
		install = func(ctx context.Context) error {
			return installCatalogService(ctx, s, "mysql", "", 0, os.Stderr, os.Stderr)
		}

	default:
		return false, nil
	}

	if !confirm(question, true) {
		return false, nil
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	return true, install(ctx)
}

// phpQuestion is the prompt for a missing PHP version.
func phpQuestion(v api.PHPRelease) (string, error) {
	switch {
	case v.Job != nil && v.Job.State == "running":
		return fmt.Sprintf("PHP %s isn't installed, but Flock is already downloading it. Wait for it?", v.Minor), nil
	case v.Latest == "":
		return "", fmt.Errorf("PHP %s is not installed, and no build of it is published for this platform", v.Minor)
	case v.Size > 0:
		return fmt.Sprintf("PHP %s isn't installed. Download PHP %s (%d MB) and install it now?", v.Minor, v.Latest, v.Size>>20), nil
	default:
		return fmt.Sprintf("PHP %s isn't installed. Download PHP %s and install it now?", v.Minor, v.Latest), nil
	}
}

// phpRelease returns the daemon's view of minor, fetching the manifest first when it doesn't
// know it yet (right after the daemon started, or for a brand-new PHP version).
func phpRelease(ctx context.Context, c *api.Client, minor string) (api.PHPRelease, error) {
	versions, err := c.PHPVersions(ctx)
	if err != nil {
		return api.PHPRelease{}, err
	}
	if v, ok := versions.Find(minor); ok {
		return v, nil
	}

	if versions, err = c.CheckPHP(ctx); err != nil {
		return api.PHPRelease{}, err
	}
	if v, ok := versions.Find(minor); ok {
		return v, nil
	}
	if versions.CheckError != "" {
		return api.PHPRelease{}, fmt.Errorf("could not look up PHP versions: %s", versions.CheckError)
	}
	return api.PHPRelease{}, fmt.Errorf("no PHP %s build is published for this platform", minor)
}

// installPHP has the daemon install the newest release of minor and waits until it is installed,
// showing the download's progress on out. When ctx ends (Ctrl+C) the install is canceled.
func installPHP(ctx context.Context, s *state, minor string, out io.Writer) error {
	c := s.client()
	if _, err := c.InstallPHP(ctx, minor); err != nil && !strings.Contains(err.Error(), php.ErrBusy.Error()) {
		return err
	}

	p := newProgress(out)
	defer p.clear()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()

	for {
		versions, err := c.PHPVersions(ctx)
		if ctx.Err() != nil {
			p.clear()
			if err := c.CancelPHPInstall(context.Background(), minor); err != nil {
				return fmt.Errorf("could not cancel the PHP %s install: %w", minor, err)
			}
			return fmt.Errorf("canceled — PHP %s was not installed", minor)
		}
		if err != nil {
			return err
		}

		v, _ := versions.Find(minor)
		switch {
		case v.Job == nil && v.Installed != "":
			p.clear()
			fmt.Fprintf(out, "installed PHP %s\n", v.Installed)
			return nil
		case v.Job == nil:
			return fmt.Errorf("the PHP %s install was canceled", minor)
		case v.Job.State == "failed":
			p.clear()
			return fmt.Errorf("installing PHP %s failed: %s (log: %s)", minor, v.Job.Error, php.LogPath(s.root, minor))
		default:
			p.set(v.Job.Text(minor))
		}

		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// installNode downloads the newest Node.js of spec's major. When ctx ends (Ctrl+C) nothing is
// installed.
func installNode(ctx context.Context, s *state, spec string, out io.Writer) error {
	fmt.Fprintf(out, "downloading Node.js %s…\n", spec)
	v, err := (&node.Installer{Root: s.root, Catalog: s.binaries()}).Install(ctx, spec)
	if ctx.Err() != nil {
		return fmt.Errorf("canceled — Node.js %s was not installed", spec)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "installed Node.js %s\n", v)
	// Flock publishes one release per major, so a pinned patch gets the newest of its major.
	if spec != node.MajorOf(spec) && !strings.HasPrefix(v+".", spec+".") {
		fmt.Fprintf(out, "%s is pinned, but Flock has only the newest Node.js %s, %s — it is used instead.\n", spec, node.MajorOf(spec), v)
	}
	return nil
}

// progress shows a changing status line: rewritten in place on a terminal, one line per change
// otherwise (e.g. in a log). It avoids escape sequences, which older Windows consoles print as is.
type progress struct {
	out   io.Writer
	fd    int
	tty   bool
	raw   string // the last line as set
	shown string // what is on screen (shortened to the terminal width)
}

func newProgress(out io.Writer) *progress {
	p := &progress{out: out}
	if f, ok := out.(*os.File); ok {
		p.fd = int(f.Fd())
		p.tty = term.IsTerminal(p.fd)
	}
	return p
}

func (p *progress) set(line string) {
	if line == "" || line == p.raw {
		return
	}
	p.raw = line
	if !p.tty {
		fmt.Fprintln(p.out, line)
		return
	}

	// A line wider than the terminal would wrap, and \r only returns to the last row.
	runes := []rune(line)
	if width, _, err := term.GetSize(p.fd); err == nil && width > 1 && len(runes) >= width {
		line = string(runes[:width-2]) + "…"
	}
	pad := max(0, len([]rune(p.shown))-len([]rune(line)))
	fmt.Fprintf(p.out, "\r%s%s", line, strings.Repeat(" ", pad))
	p.shown = line
}

// clear removes the status line from the terminal.
func (p *progress) clear() {
	if p.tty && p.shown != "" {
		fmt.Fprintf(p.out, "\r%s\r", strings.Repeat(" ", len([]rune(p.shown))))
	}
	p.raw, p.shown = "", ""
}
