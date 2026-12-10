// Package rust installs what a Laravel for Rust app is built and run with, from the binaries
// manifest: the Rust toolchain (rustc, cargo, clippy, rustfmt) into <root>/rust/<version>/ and the
// Laravel CLI (`laravel new`, `laravel dev`) into <root>/laravel-cli/<version>/. Flock has one
// version of each: the newest the channel publishes. A Laravel for Go app runs with the same
// Laravel CLI, and its toolchain is installed the same way (see package golang).
//
// Someone who has Rust already (rustup) keeps it: Flock's shims run theirs, and Flock installs its
// own toolchain only when there is none (see UserTool). The Laravel CLI is always Flock's once it
// is installed: another `laravel` on PATH may be the older installer, which can't run an app.
package rust

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"flock/internal/binaries"
	"flock/internal/fsutil"
)

// The packages' names in the binaries manifest.
const (
	Toolchain = "rust"
	CLI       = "laravel-cli"
)

// Tools are the toolchain's commands Flock puts on PATH; cargo finds its subcommands (cargo-clippy,
// cargo-fmt) in the toolchain's bin folder, which the shims put on PATH for it.
var Tools = []string{"cargo", "rustc", "rustdoc", "rustfmt"}

// CLITool is the Laravel CLI's command.
const CLITool = "laravel"

// name is how a package is called in messages. The installer installs Go as well (see package
// golang, which builds on this one).
func name(pkg string) string {
	switch pkg {
	case CLI:
		return "the Laravel CLI"
	case "go":
		return "Go"
	}
	return "Rust"
}

// Dir is where a package's versions are installed.
func Dir(root, pkg string) string { return filepath.Join(root, pkg) }

// Current is the name of the link beside a package's version that points at it: <root>/go/current
// is the installed Go whatever its version, a path an editor's settings can keep (its GOROOT).
const Current = "current"

// LinkCurrent points <root>/<pkg>/current at the installed version of a package, and does nothing
// when there is none. An install by another process (a shim's beside the daemon's) can replace
// that version meanwhile: the link is made again when what it points at is gone.
func LinkCurrent(root, pkg string) error {
	dir := Dir(root, pkg)
	for range 3 {
		version := Installed(root, pkg)
		if version == "" {
			return nil
		}
		target := filepath.Join(dir, version)
		if err := fsutil.LinkDir(target, filepath.Join(dir, Current)); err != nil {
			return err
		}
		if _, err := os.Stat(target); err == nil {
			return nil
		}
	}
	return nil
}

// Installed is the newest installed version of a package, "" when there is none.
func Installed(root, pkg string) string {
	entries, err := os.ReadDir(Dir(root, pkg))
	if err != nil {
		return ""
	}
	newest := ""
	for _, e := range entries {
		if !e.IsDir() || e.Name() == Current || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if newest == "" || binaries.CompareVersions(e.Name(), newest) > 0 {
			newest = e.Name()
		}
	}
	return newest
}

// BinDir is where the installed toolchain's commands are, "" when it isn't installed.
func BinDir(root string) string {
	version := Installed(root, Toolchain)
	if version == "" {
		return ""
	}
	return filepath.Join(Dir(root, Toolchain), version, "bin")
}

// Path is what the installed toolchain's commands need first on PATH: its bin folder, where cargo
// looks its subcommands (clippy, fmt) and rustc up, and on Windows the LLVM-MinGW that comes with
// it, which Rust links and compiles C code with. It is "" when the toolchain isn't installed.
func Path(root string) string {
	bin := BinDir(root)
	if bin == "" {
		return ""
	}
	if mingw := filepath.Join(filepath.Dir(bin), "llvm-mingw", "bin"); runtime.GOOS == "windows" {
		return bin + string(os.PathListSeparator) + mingw
	}
	return bin
}

// Binary is a command of the installed toolchain (see Tools), or the Laravel CLI (CLITool); "" when
// what it belongs to isn't installed.
func Binary(root, tool string) string {
	if runtime.GOOS == "windows" {
		tool += ".exe"
	}
	if strings.TrimSuffix(tool, ".exe") == CLITool {
		version := Installed(root, CLI)
		if version == "" {
			return ""
		}
		return filepath.Join(Dir(root, CLI), version, tool)
	}
	bin := BinDir(root)
	if bin == "" {
		return ""
	}
	return filepath.Join(bin, tool)
}

// Latest is the newest release of a package the manifest has for this platform.
func Latest(manifest *binaries.Manifest, pkg string) (binaries.Version, bool) {
	for _, v := range manifest.Versions(pkg, binaries.Platform()) { // newest first
		if v.Installable() && !v.Prerelease {
			return v, true
		}
	}
	return binaries.Version{}, false
}

// Installer installs a toolchain (Rust, or Go: golang.Toolchain) and the Laravel CLI from the manifest.
type Installer struct {
	Root    string            // Flock data directory
	Catalog *binaries.Catalog // the manifest of the configured channel
	HTTP    *http.Client      // defaults to http.DefaultClient
}

// Install installs the newest published release of a package (Toolchain, CLI or golang.Toolchain),
// keeping only it.
// It returns the version and is a no-op when that one is installed.
func (i *Installer) Install(ctx context.Context, pkg string) (string, error) {
	if i.Catalog == nil {
		return "", errors.New("no package manifest")
	}
	manifest, err := i.Catalog.Check(ctx)
	if err != nil {
		return "", err
	}
	release, ok := Latest(manifest, pkg)
	if !ok {
		return "", fmt.Errorf("no build of %s is published for this platform", name(pkg))
	}
	dir := Dir(i.Root, pkg)
	dest := filepath.Join(dir, release.Version)
	if _, err := os.Stat(dest); err == nil {
		_ = LinkCurrent(i.Root, pkg)
		return release.Version, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".tmp-"+release.Version+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	client := i.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	unpacked := filepath.Join(tmp, pkg)
	if err := binaries.Install(ctx, client, release.Entry, unpacked, nil); err != nil {
		return "", fmt.Errorf("%s %s: %w", name(pkg), release.Version, err)
	}
	if err := os.Rename(unpacked, dest); err != nil {
		// Another install of this release (the daemon's and a shim's at once) put it there first.
		if _, statErr := os.Stat(dest); statErr == nil {
			_ = LinkCurrent(i.Root, pkg)
			return release.Version, nil
		}
		return "", err
	}
	// The link moves to the new version before the old one goes. A link that can't be made doesn't
	// fail the install: nothing of Flock's goes through it.
	_ = fsutil.LinkDir(dest, filepath.Join(dir, Current))
	// One version of each: the older ones go.
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() && e.Name() != release.Version && e.Name() != Current && !strings.HasPrefix(e.Name(), ".") {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
	return release.Version, nil
}

// Other finds a command (cargo, laravel) that isn't Flock's own: on path, leaving out Flock's
// shims in shimDir. It is how someone's own Rust (rustup) is found, and used rather than replaced.
func Other(path, shimDir, command string) string {
	var dirs []string
	for _, dir := range filepath.SplitList(path) {
		if dir != "" && !sameDir(dir, shimDir) {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		return ""
	}
	// exec.LookPath goes by the process's PATH: look in each folder ourselves.
	names := []string{command}
	if runtime.GOOS == "windows" {
		names = []string{command + ".exe", command + ".cmd", command + ".bat"}
	}
	for _, dir := range dirs {
		for _, n := range names {
			candidate := filepath.Join(dir, n)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				if runtime.GOOS == "windows" || info.Mode()&0o111 != 0 {
					return candidate
				}
			}
		}
	}
	return ""
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// UserTool finds the user's own copy of a toolchain command (see Tools): on path past Flock's
// shims, or in Cargo's bin folder (rustup's), which a background process's PATH often lacks.
func UserTool(path, shimDir, tool string) string {
	home := os.Getenv("CARGO_HOME")
	if home == "" {
		if dir, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(dir, ".cargo")
		}
	}
	if home != "" {
		path += string(os.PathListSeparator) + filepath.Join(home, "bin")
	}
	return Other(path, shimDir, tool)
}

// HasCompiler reports whether the C compiler a Rust build links with is there: cc (Xcode's
// Command Line Tools on macOS, gcc or clang on Linux). On Windows the toolchain links by itself.
func HasCompiler() bool {
	if runtime.GOOS == "windows" {
		return true
	}
	if _, err := exec.LookPath("cc"); err != nil {
		return false
	}
	if runtime.GOOS == "darwin" {
		// /usr/bin/cc is there without the tools too: a stub that asks to install them.
		return exec.Command("xcode-select", "-p").Run() == nil
	}
	return true
}

// CompilerHint is how to get the C compiler on this system.
func CompilerHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "run `xcode-select --install` to get Apple's Command Line Tools"
	case "linux":
		return "install your distribution's compiler package (build-essential, base-devel, gcc)"
	}
	return ""
}
