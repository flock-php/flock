package rust

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func TestTheNewestInstalledVersionIsUsed(t *testing.T) {
	root := t.TempDir()
	if Installed(root, Toolchain) != "" || BinDir(root) != "" || Binary(root, "cargo") != "" || Binary(root, CLITool) != "" {
		t.Fatal("nothing is installed yet")
	}
	touch(t, filepath.Join(root, "rust", "1.99.0", "bin", exe("cargo")))
	touch(t, filepath.Join(root, "rust", "1.100.1", "bin", exe("cargo")))
	touch(t, filepath.Join(root, "rust", ".tmp-1.101.0-x", "rust", "bin", exe("cargo")))
	touch(t, filepath.Join(root, "laravel-cli", "0.3.0", exe("laravel")))

	if v := Installed(root, Toolchain); v != "1.100.1" {
		t.Fatalf("installed Rust: %q", v)
	}
	if got, want := Binary(root, "cargo"), filepath.Join(root, "rust", "1.100.1", "bin", exe("cargo")); got != want {
		t.Fatalf("cargo: %q, want %q", got, want)
	}
	if got, want := Binary(root, CLITool), filepath.Join(root, "laravel-cli", "0.3.0", exe("laravel")); got != want {
		t.Fatalf("laravel: %q, want %q", got, want)
	}
}

func TestTheUsersOwnToolIsFoundPastFlocksShims(t *testing.T) {
	shims, own, cargoHome := t.TempDir(), t.TempDir(), t.TempDir()
	touch(t, filepath.Join(shims, exe("cargo")))
	path := shims + string(os.PathListSeparator) + own

	t.Setenv("CARGO_HOME", cargoHome)
	if got := UserTool(path, shims, "cargo"); got != "" {
		t.Fatalf("only Flock's shim is there, found %q", got)
	}

	// rustup's cargo, which a background process's PATH doesn't have.
	touch(t, filepath.Join(cargoHome, "bin", exe("cargo")))
	if got, want := UserTool(path, shims, "cargo"), filepath.Join(cargoHome, "bin", exe("cargo")); got != want {
		t.Fatalf("rustup's cargo: %q, want %q", got, want)
	}

	// One on PATH comes first.
	touch(t, filepath.Join(own, exe("cargo")))
	if got, want := UserTool(path, shims, "cargo"), filepath.Join(own, exe("cargo")); got != want {
		t.Fatalf("cargo on PATH: %q, want %q", got, want)
	}
	if got := Other(path, shims, "laravel"); got != "" {
		t.Fatalf("no laravel anywhere, found %q", got)
	}
}

func TestTheCurrentLinkFollowsTheInstalledVersion(t *testing.T) {
	root := t.TempDir()
	if err := LinkCurrent(root, "go"); err != nil {
		t.Fatalf("nothing installed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "go", Current)); err == nil {
		t.Fatal("a link without an installed version")
	}

	for _, version := range []string{"1.27.3", "1.27.4", "1.27.4"} {
		touch(t, filepath.Join(root, "go", version, "bin", exe("go")))
		touch(t, filepath.Join(root, "go", version, "is-"+version))
		if err := LinkCurrent(root, "go"); err != nil {
			t.Fatal(err)
		}
		// The link isn't taken for a version.
		if v := Installed(root, "go"); v != version {
			t.Fatalf("installed Go: %q, want %q", v, version)
		}
		// Read through the link, which is a junction on Windows: only this version has the file.
		if _, err := os.Stat(filepath.Join(root, "go", Current, "is-"+version)); err != nil {
			t.Fatalf("current doesn't point at %s: %v", version, err)
		}
	}
}
