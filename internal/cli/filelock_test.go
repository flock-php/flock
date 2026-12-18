package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Calls meant for the file-locking flock(1) are recognised as such, and nothing of Flock's is taken
// for one: a word Flock doesn't know on its own stays with Flock, which names the command it may be
// a typo of.
func TestFileLockCall(t *testing.T) {
	notes := filepath.Join(t.TempDir(), "notes.lock")
	if err := os.WriteFile(notes, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}

	for _, c := range []struct {
		args []string
		want bool
	}{
		// Flutter's launcher, when `hash flock` finds Flock's command
		{[]string{"/Users/a/Library/Application Support/Flock/bin/flock", "--nonblock", "--exclusive", "7"}, true},
		{[]string{"flock", "-n", "/tmp/lock", "make"}, true},
		{[]string{"flock", "-en", "/tmp/lock", "make"}, true},
		{[]string{"flock", "-w", "5", "/tmp/lock", "make"}, true},
		{[]string{"flock", "--timeout=5", "/tmp/lock", "make"}, true},
		{[]string{"flock", "9"}, true},
		{[]string{"flock", "/var/lock/backup", "-c", "rsync"}, true},
		{[]string{"flock", "./notes.lock", "make"}, true},
		{[]string{"flock", notes, "sh"}, true},
		{[]string{"flock", "notes.lock", sh}, true}, // made as the lock file, as util-linux's flock makes it
		{[]string{"flock", "job.lock", "-c", "exit 7"}, true},
		{[]string{"flock", "job.lock", "--command", "exit 7"}, true},
		{[]string{"flock", "--", "./notes.lock", "make"}, true},
		{[]string{"flock", "--", notes, "sh"}, true},
		{[]string{"flock", "--", "9"}, true},

		{[]string{"flock", "--"}, false},
		{[]string{"flock", "--", "-n"}, false},

		{nil, false},
		{[]string{"flock"}, false},
		{[]string{"flock", "link"}, false},
		{[]string{"flock", "app", "create", "demo"}, false},
		{[]string{"flock", "status", "--json"}, false},
		{[]string{"flock", "version"}, false},
		{[]string{"flock", "--help"}, false},
		{[]string{"flock", "__complete", "li"}, false},
		{[]string{"flock", "sttaus"}, false},
		{[]string{"flock", "sttaus", "--json"}, false},
		{[]string{"flock", "notes.lock", "no-such-command-xyz"}, false},
		{[]string{"flock", "-v"}, false},
		{[]string{"flock", "--nonexistent-option"}, false},
		{[]string{"flk", "-n", "/tmp/lock"}, false},
		{[]string{"/usr/local/bin/php", "9"}, false},
	} {
		if got := fileLockCall(c.args); got != c.want {
			t.Errorf("%q: %v, want %v", c.args, got, c.want)
		}
	}
}
