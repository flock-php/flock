package jsproject

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestManagerUsesTheProjectLockfile(t *testing.T) {
	for _, tc := range []struct {
		lock, want string
	}{
		{"package-lock.json", NPM},
		{"pnpm-lock.yaml", PNPM},
		{"yarn.lock", Yarn},
		{"bun.lock", Bun},
		{"bun.lockb", Bun},
	} {
		t.Run(tc.lock, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.lock), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if got := Manager(dir); got != tc.want {
				t.Fatalf("Manager = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestManagerPrefersTheSameLockfileAsWorktreeSetup(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := Manager(dir); got != NPM {
		t.Fatalf("Manager with conflicting lockfiles = %q, want %q", got, NPM)
	}
}

func TestHasExecutableUsesTheProvidedPath(t *testing.T) {
	dir := t.TempDir()
	name := "bun"
	mode := os.FileMode(0o755)
	if runtime.GOOS == "windows" {
		name, mode = "bun.exe", 0o644
	}
	if err := os.WriteFile(filepath.Join(dir, name), nil, mode); err != nil {
		t.Fatal(err)
	}
	if !HasExecutable("bun", dir) {
		t.Fatal("Bun isn't found on the provided PATH")
	}
	if HasExecutable("bun", t.TempDir()) {
		t.Fatal("Bun was found on an unrelated PATH")
	}
}

func TestRunScriptUsesTheSelectedRuntime(t *testing.T) {
	for _, tc := range []struct {
		manager string
		want    string
	}{
		{NPM, "npm run dev -- --port 2000"},
		{Bun, "bun run --bun dev --port 2000"},
	} {
		t.Run(tc.manager, func(t *testing.T) {
			dir := t.TempDir()
			lock := map[string]string{NPM: "package-lock.json", Bun: "bun.lock"}[tc.manager]
			if err := os.WriteFile(filepath.Join(dir, lock), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if got := RunScript(dir, "dev", "--port", "2000"); got != tc.want {
				t.Fatalf("RunScript = %q, want %q", got, tc.want)
			}
		})
	}
}
