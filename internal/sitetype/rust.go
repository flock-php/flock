package sitetype

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"flock/internal/rust"
)

// rustType is a Laravel for Rust app.
type rustType struct{ laravelApp }

func (rustType) Key() string  { return Rust }
func (rustType) Name() string { return "Rust" }

// Cargo.toml as far as Detect reads it: a table's header, and the key a line sets
// (`laravel-rust = ...`, `"laravel-rust" = ...`, `laravel-rust.workspace = true`).
var (
	cargoTable = regexp.MustCompile(`^\s*\[+\s*([^\]]+?)\s*\]+`)
	cargoKey   = regexp.MustCompile(`^\s*["']?([A-Za-z0-9_-]+)["']?\s*[.=]`)
)

// laravelRustCrate is the crate a Laravel for Rust app depends on.
const laravelRustCrate = "laravel-rust"

// Detect reports whether the project in dir is a Laravel for Rust app: its Cargo.toml depends on
// laravel-rust, as a key of a dependencies table ([dependencies], a target's, or a workspace's) or
// as a table of its own ([dependencies.laravel-rust]). The name elsewhere, in [package.metadata]
// say, or as a dev or build dependency, doesn't count.
func (rustType) Detect(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
	if err != nil {
		return false
	}
	dependencies := false
	for _, line := range strings.Split(string(data), "\n") {
		if m := cargoTable.FindStringSubmatch(line); m != nil {
			table := strings.NewReplacer(`"`, "", "'", "", " ", "").Replace(m[1])
			if deps, ok := strings.CutSuffix(table, "."+laravelRustCrate); ok && cargoDependencies(deps) {
				return true
			}
			dependencies = cargoDependencies(table)
			continue
		}
		if m := cargoKey.FindStringSubmatch(line); dependencies && m != nil && m[1] == laravelRustCrate {
			return true
		}
	}
	return false
}

// cargoDependencies reports whether a Cargo.toml table lists dependencies: the package's, the
// workspace's or a target's. A table that only ends the same way ([package.metadata.dependencies])
// doesn't.
func cargoDependencies(table string) bool {
	return table == "dependencies" || table == "workspace.dependencies" ||
		strings.HasPrefix(table, "target.") && strings.HasSuffix(table, ".dependencies")
}

func (rustType) App() string { return "Laravel for Rust app" }

// Requires is Rust, the user's own (rustup) or Flock's, and the Laravel CLI.
func (rustType) Requires() []Requirement {
	return []Requirement{{Name: "Rust", Package: rust.Toolchain, Has: func(root, path string) bool {
		return rust.BinDir(root) != "" || rust.UserTool(path, filepath.Join(root, "bin"), "cargo") != ""
	}}, laravelCLI}
}

func (t rustType) Command(run Run) Command { return t.command(rustShell(), run) }

// Problem is a missing C compiler: Rust links with the system's.
func (rustType) Problem(Run) string {
	if !rust.HasCompiler() {
		return "Rust builds with the system's C compiler, which isn't installed: " + rust.CompilerHint()
	}
	return ""
}

// BuildProgress is what cargo is doing (see rustBuild). A run's first build is measured against
// the crates the project has.
func (rustType) BuildProgress(log []byte, dir string) Progress {
	phase, detail, count, output, first := rustBuild(log)
	p := Progress{Phase: phase, Detail: detail, Count: count, Output: output}
	if first {
		p.Total = lockedCrates(dir)
	}
	return p
}
