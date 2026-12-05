package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"flock/internal/api"
	"flock/internal/golang"
	"flock/internal/node"
	"flock/internal/php"
)

// The shims only offer an install for these typed errors, so they must survive resolveTool.
func TestMissingVersionsAreTypedErrors(t *testing.T) {
	s := &state{root: t.TempDir(), cfg: withDefaults()}

	_, _, _, err := resolveTool(s, t.TempDir(), "composer", nil)
	var phpErr *phpMissingError
	if !errors.As(err, &phpErr) || phpErr.minor != s.cfg.DefaultPHP {
		t.Fatalf("missing PHP: got %v", err)
	}
	if !strings.Contains(err.Error(), "flock php install "+s.cfg.DefaultPHP) {
		t.Fatalf("the error must say how to install it: %v", err)
	}

	_, _, _, err = resolveTool(s, t.TempDir(), "npm", nil)
	var nodeErr *node.NotInstalledError
	if !errors.As(err, &nodeErr) || nodeErr.Spec != s.cfg.DefaultNode {
		t.Fatalf("missing Node: got %v", err)
	}
}

func TestPHPQuestionSaysWhatInstallingTakes(t *testing.T) {
	ask := func(v api.PHPRelease) string {
		t.Helper()
		v.Minor = "8.5"
		q, err := phpQuestion(v)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}

	available := api.PHPRelease{Release: php.Release{Latest: "8.5.11", Size: 64 << 20}}
	if q := ask(available); !strings.Contains(q, "Download PHP 8.5.11 (64 MB)") {
		t.Errorf("available: %q", q)
	}
	running := available
	running.Job = &php.Job{State: "running"}
	if q := ask(running); !strings.Contains(q, "already downloading") {
		t.Errorf("running install: %q", q)
	}

	if _, err := phpQuestion(api.PHPRelease{Release: php.Release{Minor: "9.0"}}); err == nil || !strings.Contains(err.Error(), "no build of it is published") {
		t.Errorf("a version without a build must not prompt but explain: %v", err)
	}
}

func TestWildcardNoteMentionsTheHostsFileOnlyOnWindows(t *testing.T) {
	var out strings.Builder
	wildcardNote(&out, api.DNSStatus{TLD: "test", WildcardProblem: "something is off"})
	hosts := strings.Contains(out.String(), "hosts file")
	if hosts != (runtime.GOOS == "windows") || !strings.Contains(out.String(), "something is off") {
		t.Fatalf("on %s: %q", runtime.GOOS, out.String())
	}
}

func TestTheGoShimRunsTheUsersGoOrFlocks(t *testing.T) {
	root, own := t.TempDir(), t.TempDir()
	s := &state{root: root, cfg: withDefaults()}
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Without the Go the tests are run with.
	before := golang.UsualDirs
	t.Cleanup(func() { golang.UsualDirs = before })
	golang.UsualDirs = nil
	t.Setenv("GOROOT", "")
	t.Setenv("PATH", filepath.Join(root, "bin")+string(os.PathListSeparator)+own)

	// Go is only installed without asking for the Laravel CLI.
	var missing *goMissingError
	t.Setenv(laravelCLIEnv, "")
	if _, _, _, err := resolveTool(s, t.TempDir(), "go", []string{"version"}); !errors.As(err, &missing) {
		t.Fatalf("go without Go: %v", err)
	} else if installed, installErr := installMissingRust(context.Background(), s, err); installed || installErr != nil {
		t.Fatalf("Go was installed for a plain go: %v, %v", installed, installErr)
	}

	flocks := filepath.Join(root, "go", "1.27.3", "bin", "go"+exe)
	write(flocks)
	if path, argv, _, err := resolveTool(s, t.TempDir(), "go", []string{"version"}); err != nil || path != flocks || len(argv) != 2 {
		t.Fatalf("Flock's go: %q %v %v", path, argv, err)
	}
	// Their own comes first.
	write(filepath.Join(own, "gofmt"+exe))
	if path, _, _, err := resolveTool(s, t.TempDir(), "gofmt", nil); err != nil || path != filepath.Join(own, "gofmt"+exe) {
		t.Fatalf("their gofmt: %q %v", path, err)
	}
}

func TestTheLaravelShimRunsOnlyFlocksLaravelCLI(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	s := &state{root: root, cfg: withDefaults()}
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Another laravel on PATH (Composer's installer) isn't run in its place: it knows no Rust apps.
	write(filepath.Join(other, "laravel"+exe))
	t.Setenv("PATH", filepath.Join(root, "bin")+string(os.PathListSeparator)+other)
	t.Setenv("CARGO_HOME", t.TempDir())

	var missing *rustMissingError
	if _, _, _, err := resolveTool(s, t.TempDir(), "laravel", []string{"new"}); !errors.As(err, &missing) || missing.tool != "laravel" {
		t.Fatalf("laravel without Flock's Laravel CLI: %v", err)
	}
	// Rust is only installed without asking for the Laravel CLI.
	t.Setenv(laravelCLIEnv, "")
	if _, _, _, err := resolveTool(s, t.TempDir(), "cargo", nil); !errors.As(err, &missing) {
		t.Fatalf("cargo without Rust: %v", err)
	} else if installed, installErr := installMissingRust(context.Background(), s, err); installed || installErr != nil {
		t.Fatalf("Rust was installed for a plain cargo: %v, %v", installed, installErr)
	}

	cli := filepath.Join(root, "laravel-cli", "0.3.0", "laravel"+exe)
	write(cli)
	path, argv, env, err := resolveTool(s, t.TempDir(), "laravel", []string{"new", "app", "--rust"})
	if err != nil || path != cli || len(argv) != 4 || !slices.Contains(env, laravelCLIEnv+"=1") {
		t.Fatalf("laravel: %q %v %v %v", path, argv, env, err)
	}
}
