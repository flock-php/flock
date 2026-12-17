package sitetype

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBunProjectUsesBunForItsDevScript(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"next dev"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bun.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	run := Run{Name: "web", Dir: dir, Port: 22001}
	dev := nodeType{}
	if got, want := dev.Runs(dir), "bun run --bun dev"; got != want {
		t.Errorf("Runs = %q, want %q", got, want)
	}
	if got, want := dev.Command(run).Shell, "bun run --bun dev --port 22001 --hostname 127.0.0.1"; got != want {
		t.Errorf("Command = %q, want %q", got, want)
	}
}

func TestBunProjectNeedsBunOnPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"vite"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bun.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := (nodeType{}).Problem(Run{Dir: dir}), "Bun isn't installed: run `flock services install bun` or put `bun` on PATH"; got != want {
		t.Fatalf("Problem without Bun = %q, want %q", got, want)
	}

	bin := t.TempDir()
	name := "bun"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := (nodeType{}).Problem(Run{Dir: dir, SearchPath: bin}); got != "" {
		t.Errorf("Problem with Bun on PATH = %q, want empty", got)
	}
}

func TestNextJSIsBoundToLoopback(t *testing.T) {
	for script, next := range map[string]bool{
		"next dev": true, "next dev --turbopack": true, "prisma generate && next dev": true,
		"vite": false, "nuxt dev": false, "nextra dev": false, "astro dev": false,
	} {
		if nextDev.MatchString(script) != next {
			t.Errorf("%q: next dev %v", script, !next)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts": {"dev": "`+script+`"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		command := nodeType{}.Command(Run{Name: "web", Dir: dir, Port: 22001})
		if strings.HasSuffix(command.Shell, "--port 22001 --hostname 127.0.0.1") != next || !command.PortEnv || command.Shown() != command.Shell {
			t.Errorf("%q: %+v", script, command)
		}
	}
}
