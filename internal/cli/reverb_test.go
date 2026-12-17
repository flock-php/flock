package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"flock/internal/api"
	"flock/internal/config"
)

func TestReverbStatusSaysWhenTheDaemonIsNotRunning(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLOCK_HOME", root)
	cfg := config.Default()
	cfg.Upsert(config.Site{Name: "app", Path: t.TempDir(), Reverb: true, ReverbPort: 21000})
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}

	cmd := newReverbCommand()
	cmd.SetArgs([]string{"app"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	// It used to exit successfully without printing anything.
	if err := cmd.Execute(); !errors.Is(err, api.ErrDaemonNotRunning) {
		t.Fatalf("err = %v, want %v", err, api.ErrDaemonNotRunning)
	}
}

func TestReverbOnFindsLaravelInSubfolder(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLOCK_HOME", root)
	mono := t.TempDir()
	backend := filepath.Join(mono, "backend")
	for _, file := range []string{"artisan", filepath.Join("public", "index.php")} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(backend, file)), 0o755)
		if err := os.WriteFile(filepath.Join(backend, file), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Default()
	cfg.Upsert(config.Site{Name: "mono", Path: mono, Root: "backend/public"})
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}

	// Without Reverb installed, the error names the subfolder app.
	cmd := newReverbCommand()
	cmd.SetArgs([]string{"on", "mono"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), backend) {
		t.Fatalf("without Reverb: err = %v, want path %q", err, backend)
	}

	// With Reverb installed in backend/vendor, `flock reverb on` enables it.
	reverbPkg := filepath.Join(backend, "vendor", "laravel", "reverb", "composer.json")
	_ = os.MkdirAll(filepath.Dir(reverbPkg), 0o755)
	if err := os.WriteFile(reverbPkg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd = newReverbCommand()
	cmd.SetArgs([]string{"on", "mono"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("with Reverb in subfolder: %v", err)
	}
}
