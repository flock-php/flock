package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"flock/internal/paths"
)

func TestStoppedIsRememberedUntilCleared(t *testing.T) {
	root := t.TempDir()

	if isStopped(root) {
		t.Fatal("a new data dir must not be stopped")
	}
	if err := clearStopped(root); err != nil {
		t.Fatalf("clearing when not stopped: %v", err)
	}
	if err := markStopped(root); err != nil {
		t.Fatal(err)
	}
	if !isStopped(root) {
		t.Fatal("want stopped after markStopped")
	}
	if err := clearStopped(root); err != nil {
		t.Fatal(err)
	}
	if isStopped(root) {
		t.Fatal("want not stopped after clearStopped")
	}
}

// The system starts the daemon at login; while Flock is stopped, it must not run (and so not
// take the socket or the ports).
func TestDaemonDoesNotRunWhileFlockIsStopped(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLOCK_HOME", root)
	// As run by hand: nothing to tell the service manager.
	t.Setenv("XPC_SERVICE_NAME", "")
	t.Setenv("INVOCATION_ID", "")
	if err := markStopped(root); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cmd := NewRootCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"daemon"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("daemon: %v", err)
	}

	if !strings.Contains(out.String(), "Flock is stopped") {
		t.Fatalf("want the reason printed, got %q", out.String())
	}
	if _, err := os.Stat(paths.Socket(root)); err == nil {
		t.Fatal("the daemon ran: its socket exists")
	}
}
