package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"flock/internal/catalog"
	"flock/internal/certs"
	"flock/internal/config"
	"flock/internal/dumps"
	"flock/internal/envutil"
	"flock/internal/golang"
	"flock/internal/node"
	"flock/internal/php"
	"flock/internal/postgres"
	"flock/internal/project"
	"flock/internal/rust"
)

// tools are the commands Flock puts on PATH as shims.
var tools = slices.Concat([]string{"php", "composer", "node", "npm", "npx", "redis-cli", "valkey-cli", rust.CLITool}, rust.Tools, golang.Tools, postgres.ClientTools)

// cliAliases are other names for the flock command, installed next to it. On Linux `flk` is also
// the one that never hands a call to util-linux's flock (see PassThrough).
var cliAliases = []string{"flk"}

// ShimTool returns the tool a shim executable stands for ("php" for ...\bin\php.exe), or "".
func ShimTool(argv0 string) string {
	name := strings.ToLower(filepath.Base(argv0))
	name = strings.TrimSuffix(name, ".exe")
	if slices.Contains(tools, name) {
		return name
	}
	return ""
}

func newExecCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "exec <tool> [args...]",
		Short:              "Run php/composer/node/npm/npx in the version the current project uses (what the shims call)",
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := load()
			if err != nil {
				return err
			}

			cwd, err := os.Getwd()
			if err != nil {
				return err
			}

			path, argv, env, err := resolveTool(s, cwd, args[0], args[1:])
			// The Laravel CLI comes with Flock, and Rust or Go with the Laravel CLI's first need of it.
			if installed, installErr := installMissingRust(cmd.Context(), s, err); installErr != nil {
				return installErr
			} else if installed {
				path, argv, env, err = resolveTool(s, cwd, args[0], args[1:])
			}
			// A missing PHP or Node version (on Windows also Redis or the PostgreSQL client tools): offer
			// to install it, then run the command after all.
			if err != nil && interactive() {
				installed, installErr := offerInstall(cmd.Context(), s, err)
				if installErr != nil {
					return installErr
				}
				if installed {
					path, argv, env, err = resolveTool(s, cwd, args[0], args[1:])
				}
			}
			if err != nil {
				return err
			}

			return execReplace(path, argv, envutil.Merge(os.Environ(), env))
		},
	}
}

// siteFor is the site dir belongs to, or nil.
func siteFor(s *state, dir string) *config.Site {
	if site, ok := s.cfg.SiteForDir(dir); ok {
		return &site
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// viteTLSEnv hands a secured site's certificate to laravel-vite-plugin, which reads
// VITE_DEV_SERVER_KEY/CERT from the environment, so `npm run dev` serves over HTTPS
// without any vite.config.js changes. The host comes from APP_URL in the project's .env.
func viteTLSEnv(s *state, site config.Site, inSite bool) []string {
	if !inSite || !site.Secured || os.Getenv("VITE_DEV_SERVER_KEY") != "" {
		return nil
	}

	certPath, keyPath := certs.SitePaths(filepath.Join(s.root, "certs"), s.cfg.Domain(site))
	for _, p := range []string{certPath, keyPath} {
		if _, err := os.Stat(p); err != nil {
			return nil
		}
	}

	return []string{"VITE_DEV_SERVER_KEY=" + keyPath, "VITE_DEV_SERVER_CERT=" + certPath}
}

// resolveTool decides which binary a shim runs, with which arguments and extra environment.
func resolveTool(s *state, cwd, tool string, args []string) (path string, argv, env []string, err error) {
	switch tool {
	case "php", "composer":
		// Isolated for the site, else pinned in the project (.flockrc), else the default.
		minor := project.PHPFor(s.cfg, siteFor(s, cwd), cwd).Version
		if minor == "" {
			return "", nil, nil, errNoDefaultPHP
		}

		installed, _ := php.Installed(s.root)
		if !slices.Contains(installed, minor) {
			return "", nil, nil, &phpMissingError{minor: minor}
		}

		// argv[0] must be the absolute binary path: PHP derives PHP_BINARY from it, and a bare
		// "php" would be looked up on PATH, so child processes (artisan test, queue workers) could
		// end up running another PHP installation.
		path = php.Binary(s.root, minor)
		env = php.CLIEnv(s.root, minor) // with pcov, for test coverage
		if s.cfg.Dumps {
			env = append(env, dumps.Env(s.cfg.Ports.Dumps)...)
		}
		if tool == "composer" {
			return path, append([]string{path, php.ComposerPhar(s.root)}, args...), env, nil
		}
		return path, append([]string{path}, args...), env, nil

	case "node", "npm", "npx":
		site, inSite := s.cfg.SiteForDir(cwd)

		// Isolated for the site, else pinned in the project (.flockrc, .nvmrc, .node-version),
		// else the default.
		spec := project.NodeFor(s.cfg, siteFor(s, cwd), cwd).Version
		if spec == "" {
			return "", nil, nil, errNoDefaultNode
		}

		binDir, version, err := node.Resolve(s.root, spec)
		if err != nil {
			return "", nil, nil, err
		}

		// npm and npx are scripts that look `node` up on PATH. Global packages, and an npm updated
		// with `npm install -g npm`, go to the major's global prefix (see node.GlobalDir).
		env = append(node.NpmEnv(s.root, version, binDir), "NODE_EXTRA_CA_CERTS="+filepath.Join(s.root, "certs", "ca.crt"))
		env = append(env, viteTLSEnv(s, site, inSite)...)

		name := tool
		if runtime.GOOS == "windows" && tool != "node" {
			// Run npm and npx through node instead of their generated .cmd files. The
			// wrappers do not reliably preserve paths containing spaces.
			cli := node.Npx(s.root, version)
			if tool == "npm" {
				_, cli = node.Npm(s.root, version)
			}
			if cli == "" {
				return "", nil, nil, fmt.Errorf("Node.js %s has no %s", version, tool)
			}
			path = filepath.Join(binDir, "node.exe")
			return path, append([]string{path, cli}, args...), env, nil
		} else if runtime.GOOS == "windows" {
			name += ".exe"
		}

		path = filepath.Join(binDir, name)
		if tool != "node" {
			if updated := filepath.Join(node.GlobalBin(node.GlobalDir(s.root, node.MajorOf(version))), name); fileExists(updated) {
				path = updated
			}
		}
		return path, append([]string{path}, args...), env, nil

	case "redis-cli", "valkey-cli":
		// redis-cli talks to Redis when it is installed, else to Valkey (whose CLI is the same);
		// valkey-cli always to Valkey.
		var port int
		if x, ok := s.cfg.Services.Extra("redis"); ok && tool == "redis-cli" && fileExists(catalog.CLI(s.root, "redis", x.Version)) {
			path, port = catalog.CLI(s.root, "redis", x.Version), x.Port
		} else if x, ok := s.cfg.Services.Extra("valkey"); ok && fileExists(catalog.CLI(s.root, "valkey", x.Version)) {
			path, port = catalog.CLI(s.root, "valkey", x.Version), x.Port
		} else {
			return "", nil, nil, errRedisMissing
		}
		if port != 6379 && !slices.Contains(args, "-p") {
			args = append([]string{"-p", strconv.Itoa(port)}, args...)
		}
		return path, append([]string{path}, args...), nil, nil
	}

	if tool == rust.CLITool || slices.Contains(rust.Tools, tool) {
		// The toolchain is the user's own when they have one (rustup), else Flock's. The Laravel CLI
		// is always Flock's, which it keeps current: another laravel on PATH (Composer's installer)
		// is an older tool that knows nothing of Rust apps. A missing one is installed (see
		// installMissingRust).
		shims := filepath.Join(s.root, "bin")
		if tool != rust.CLITool {
			if path = rust.UserTool(os.Getenv("PATH"), shims, tool); path != "" {
				return path, append([]string{path}, args...), nil, nil
			}
		}
		if path = rust.Binary(s.root, tool); path != "" && fileExists(path) {
			if dirs := rust.Path(s.root); dirs != "" && tool != rust.CLITool {
				env = []string{"PATH=" + dirs + string(os.PathListSeparator) + os.Getenv("PATH")}
			}
			if tool == rust.CLITool {
				// What it runs (cargo for a Rust app, go for a Go app) may install Rust or Go without asking.
				env = []string{laravelCLIEnv + "=1"}
			}
			return path, append([]string{path}, args...), env, nil
		}
		return "", nil, nil, &rustMissingError{tool: tool}
	}

	if slices.Contains(golang.Tools, tool) {
		// The user's own Go when they have one, else Flock's. A missing one is installed for the
		// Laravel CLI (see installMissingRust), and offered otherwise.
		if path = golang.UserTool(os.Getenv("PATH"), filepath.Join(s.root, "bin"), tool); path != "" {
			return path, append([]string{path}, args...), nil, nil
		}
		if path = golang.Binary(s.root, tool); path != "" && fileExists(path) {
			// The toolchain is found by where its go is: a GOROOT of another Go would mislead it.
			env = []string{"GOROOT=", "PATH=" + golang.BinDir(s.root) + string(os.PathListSeparator) + os.Getenv("PATH")}
			return path, append([]string{path}, args...), env, nil
		}
		return "", nil, nil, &goMissingError{}
	}

	if slices.Contains(postgres.ClientTools, tool) {
		var ok bool
		if path, ok = postgres.ClientTool(s.root, tool); !ok {
			return "", nil, nil, errPostgresMissing
		}

		// Default to Flock's server; explicit flags or PG* variables still win.
		for key, value := range map[string]string{"PGHOST": "127.0.0.1", "PGPORT": strconv.Itoa(s.cfg.Ports.Postgres), "PGUSER": "postgres"} {
			if os.Getenv(key) == "" {
				env = append(env, key+"="+value)
			}
		}
		return path, append([]string{path}, args...), env, nil
	}

	return "", nil, nil, fmt.Errorf("unknown tool %q (supported: %v)", tool, tools)
}
