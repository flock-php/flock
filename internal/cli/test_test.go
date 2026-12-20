package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestTestFlags(t *testing.T) {
	tests := []struct {
		args       []string
		keep, help bool
		rest       []string
	}{
		{nil, false, false, nil},
		{[]string{"--keep"}, true, false, nil},
		{[]string{"--keep", "--parallel"}, true, false, []string{"--parallel"}},
		{[]string{"--filter", "--keep"}, false, false, []string{"--filter", "--keep"}},
		{[]string{"--", "--keep"}, false, false, []string{"--keep"}},
		{[]string{"--keep", "--", "--help"}, true, false, []string{"--help"}},
		{[]string{"--help"}, false, true, nil},
		{[]string{"tests/Unit", "-h"}, false, false, []string{"tests/Unit", "-h"}},
	}
	for _, tt := range tests {
		keep, rest, help := testFlags(tt.args)
		if keep != tt.keep || help != tt.help || !slices.Equal(rest, tt.rest) {
			t.Errorf("testFlags(%q) = %v, %q, %v; want %v, %q, %v", tt.args, keep, rest, help, tt.keep, tt.rest, tt.help)
		}
	}
}

func TestTestRunner(t *testing.T) {
	dir := t.TempDir()
	touch := func(name string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := testRunner(dir); err == nil {
		t.Fatal("a folder without vendor/bin has no runner")
	}

	touch("vendor/bin/phpunit")
	if got, _ := testRunner(dir); !slices.Equal(got, []string{filepath.Join(dir, "vendor", "bin", "phpunit")}) {
		t.Errorf("PHPUnit alone: %q", got)
	}
	// Laravel's artisan test, which runs --parallel with ParaTest.
	touch("artisan")
	if got, _ := testRunner(dir); !slices.Equal(got, []string{filepath.Join(dir, "artisan"), "test"}) {
		t.Errorf("artisan: %q", got)
	}
	touch("vendor/bin/pest")
	if got, _ := testRunner(dir); !slices.Equal(got, []string{filepath.Join(dir, "vendor", "bin", "pest")}) {
		t.Errorf("Pest: %q", got)
	}
}

func TestStopRelayCancelsTheSetup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay := relayStops(cancel)
	defer relay.stop()

	relay.signals <- os.Interrupt
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a signal before the tests start must cancel the setup")
	}
}

func TestStopRelayIgnoresSignalsDuringCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay := relayStops(cancel)
	defer relay.stop()

	relay.mu.Lock()
	relay.started = true
	relay.mu.Unlock()
	relay.testsEnded()
	relay.signals <- os.Interrupt
	time.Sleep(100 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("a signal once the tests are over must not stop the cleanup")
	}
}

func TestStopRelayDoesNotStartCancelledTests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	relay := relayStops(cancel)
	defer relay.stop()
	cancel()

	cmd := exec.Command("this-command-must-not-run")
	started, err := relay.startTests(ctx, cmd)
	if started || err != nil {
		t.Fatalf("started=%v err=%v, want neither once a signal cancelled the run", started, err)
	}
}
