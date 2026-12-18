package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// util-linux's flock(1) is the file-locking command scripts use, and macOS has none of its own. Flock's
// command has the same name and comes first on PATH, so a script that looks for the command finds
// Flock's: Flutter's launcher, for one, locks with `flock --nonblock --exclusive 7` when `hash flock`
// works, and with "unknown command" for an answer waits forever for a lock nobody holds. So where the
// system has no flock to hand the call to (PassThrough), Flock's does flock(1)'s work itself.

// ownArgs are first arguments that are Flock's besides its commands: help and shell completion.
var ownArgs = []string{"-h", "--help", "help", "completion", "__complete", "__completeNoDesc"}

// flockCommand reports whether arg is one of Flock's: a command or one of its aliases, its help or its
// shell completion. Called with anything else, `flock` may stand for the file-locking command.
func flockCommand(arg string) bool {
	if slices.Contains(ownArgs, arg) {
		return true
	}
	for _, c := range NewRootCommand().Commands() {
		if c.Name() == arg || slices.Contains(c.Aliases, arg) {
			return true
		}
	}
	return false
}

// fileLockCall reports whether args (os.Args) is a call to the file-locking flock(1) rather than to
// Flock: the program was called as `flock`, and what follows is one of flock(1)'s options, a descriptor
// number (`flock 9`), a path, or a lock file followed by the command to hold it for, `-c` and a command
// for the shell included. A word Flock doesn't know on its own is left to Flock, which names the
// command it may be a typo of. Called as `flk`, it is always Flock.
func fileLockCall(args []string) bool {
	if len(args) < 2 || filepath.Base(args[0]) != "flock" || flockCommand(args[1]) {
		return false
	}
	terminated := args[1] == "--"
	if terminated {
		// `flock -- ./lock make`: the options end there, and what follows names the lock.
		args = args[1:]
		if len(args) < 2 {
			return false
		}
	}
	first := args[1]
	if !terminated {
		if strings.HasPrefix(first, "-") {
			return fileLockOption(first)
		}
	}
	if _, err := strconv.Atoi(first); err == nil {
		return true
	}
	if strings.Contains(first, "/") {
		return true
	}
	if _, err := os.Stat(first); err == nil {
		return true
	}
	if len(args) < 3 {
		return false
	}
	// `flock job.lock -c 'exit 7'` runs its command through the shell, as flock(1)'s second form does.
	if args[2] == "-c" || args[2] == "--command" {
		return true
	}
	if strings.HasPrefix(args[2], "-") {
		return false
	}
	// `flock notes.lock make` makes the lock file, as util-linux's flock does; the command has to be
	// one that can run, or this is a Flock command mistyped.
	_, err := exec.LookPath(args[2])
	return err == nil
}

// fileLockOption is whether arg starts a call to flock(1): one of its long options, or a cluster of its
// short ones (`-en`).
func fileLockOption(arg string) bool {
	if !strings.HasPrefix(arg, "--") {
		return len(arg) > 1 && strings.ContainsRune(fileLockShort, rune(arg[1]))
	}
	long, _, _ := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
	_, ok := fileLockLongOption(long)
	return ok
}

// fileLockShort and fileLockLong are the options of flock(1); --fcntl, --start and --length are
// among the long ones so that a call using them is flock(1)'s, and gets told why it can't be run.
var (
	fileLockShort = "sexnuoFwEcVh"
	fileLockLong  = []string{"shared", "exclusive", "unlock", "nonblocking", "nb", "timeout", "wait", "conflict-exit-code", "close", "no-fork", "verbose", "command", "fd", "help", "version", "fcntl", "start", "length"}
)

// fileLockLongOption is the long option name stands for: itself, or the only one it is the beginning
// of. util-linux's flock reads its options with getopt(3), which takes such an abbreviation, and scripts
// rely on that: Flutter's launcher writes `flock --nonblock --exclusive 7`.
func fileLockLongOption(name string) (string, bool) {
	if slices.Contains(fileLockLong, name) {
		return name, true
	}
	var beginnings []string
	for _, long := range fileLockLong {
		if strings.HasPrefix(long, name) {
			beginnings = append(beginnings, long)
		}
	}
	if len(beginnings) != 1 {
		return "", false
	}
	return beginnings[0], true
}
