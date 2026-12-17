package sitetype

import (
	"os"
	"path/filepath"
	"strconv"

	"flock/internal/jsproject"
	"flock/internal/rust"
)

// laravelDev runs a Laravel for Rust or for Go app's development processes: its web server (rebuilt
// and restarted when the code changes), a queue worker and Vite. The web server takes its address
// from SERVER_HOST and SERVER_PORT.
const laravelDev = "laravel dev"

// laravelApp is what the compiled Laravel apps (Laravel for Rust, for Go) share: `laravel dev` as
// their dev server, and the Laravel CLI it is.
type laravelApp struct{}

func (laravelApp) Runs(string) string { return laravelDev }

// laravelCLI is the Laravel CLI as a requirement. It is Flock's own (see package rust).
var laravelCLI = Requirement{Name: "the Laravel CLI", Package: rust.CLI, Has: func(root, _ string) bool {
	return rust.Binary(root, rust.CLITool) != ""
}}

// command is `laravel dev` after shell's build, told its address through the environment, which
// wins over the project's .env: the URL the site is served at is its APP_URL, so the app's URLs
// and Vite's allowed origins are the site's.
func (laravelApp) command(shell string, run Run) Command {
	return Command{Shell: shell, Display: laravelDev, Env: []string{
		"SERVER_HOST=127.0.0.1", "SERVER_PORT=" + strconv.Itoa(run.Port), "APP_URL=" + run.Origin,
	}}
}

// ExitHint is the same as a Node.js app's: Vite is one of laravel dev's processes.
func (laravelApp) ExitHint(dir string) string { return nodeModulesHint(dir) }

// nodeModulesHint says that the project's Node.js packages aren't installed, "" when they are.
func nodeModulesHint(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); err != nil {
		if jsproject.Manager(dir) == jsproject.Bun {
			return "node_modules is missing: run bun install in the project"
		}
		return "node_modules is missing: run npm install in the project"
	}
	return ""
}

// Share is the app's own server, never Vite's: like a PHP site's visitors, they get the build. The
// app has no config cache; what debug mode adds for it, a failure's page, is replaced.
func (laravelApp) Share() SharePlan { return SharePlan{Target: ShareApp, Public: "public"} }
