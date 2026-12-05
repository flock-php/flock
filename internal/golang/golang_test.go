package golang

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

func TestTheNewestInstalledGoIsUsed(t *testing.T) {
	root := t.TempDir()
	if BinDir(root) != "" || Binary(root, "go") != "" {
		t.Fatal("nothing is installed yet")
	}
	touch(t, filepath.Join(root, "go", "1.27.3", "bin", exe("go")))
	touch(t, filepath.Join(root, "go", "1.27.10", "bin", exe("go")))
	touch(t, filepath.Join(root, "go", ".tmp-1.28.0-x", "go", "bin", exe("go")))

	if got, want := Binary(root, "gofmt"), filepath.Join(root, "go", "1.27.10", "bin", exe("gofmt")); got != want {
		t.Fatalf("gofmt: %q, want %q", got, want)
	}
}

func TestTheUsersOwnGoIsFoundPastFlocksShims(t *testing.T) {
	shims, own, goroot, usual := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	touch(t, filepath.Join(shims, exe("go")))
	path := shims + string(os.PathListSeparator) + own

	before := UsualDirs
	t.Cleanup(func() { UsualDirs = before })
	UsualDirs = []string{usual}
	t.Setenv("GOROOT", "")
	if got := UserTool(path, shims, "go"); got != "" {
		t.Fatalf("only Flock's shim is there, found %q", got)
	}

	// Where Go's installer puts it, which a background process's PATH doesn't have.
	touch(t, filepath.Join(usual, exe("go")))
	if got, want := UserTool(path, shims, "go"), filepath.Join(usual, exe("go")); got != want {
		t.Fatalf("the installer's go: %q, want %q", got, want)
	}

	// GOROOT's comes before it, and one on PATH first.
	t.Setenv("GOROOT", goroot)
	touch(t, filepath.Join(goroot, "bin", exe("go")))
	if got, want := UserTool(path, shims, "go"), filepath.Join(goroot, "bin", exe("go")); got != want {
		t.Fatalf("GOROOT's go: %q, want %q", got, want)
	}
	touch(t, filepath.Join(own, exe("go")))
	if got, want := UserTool(path, shims, "go"), filepath.Join(own, exe("go")); got != want {
		t.Fatalf("go on PATH: %q, want %q", got, want)
	}
}
