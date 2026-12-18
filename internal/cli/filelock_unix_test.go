//go:build unix

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// flock(1)'s options are read as util-linux's flock reads them: short ones in clusters, a value
// attached or apart, a long one by what only it begins with, and the options ending at the first
// operand.
func TestParseFileLock(t *testing.T) {
	none := fileLock{conflict: 1, fd: -1}
	for _, c := range []struct {
		name     string
		args     []string
		want     fileLock
		operands []string
		err      string
	}{
		{name: "nothing", args: nil, want: none},
		{name: "Flutter's call", args: []string{"--nonblock", "--exclusive", "7"}, want: fileLock{nonblock: true, conflict: 1, fd: -1}, operands: []string{"7"}},
		{name: "nonblocking", args: []string{"-n"}, want: fileLock{nonblock: true, conflict: 1, fd: -1}},
		{name: "cluster", args: []string{"-en", "lock", "make"}, want: fileLock{nonblock: true, conflict: 1, fd: -1}, operands: []string{"lock", "make"}},
		{name: "shared, close, unlock, no fork, verbose", args: []string{"-s", "-o", "-u", "-F", "--verbose"}, want: fileLock{mode: fileLockUnlock, close: true, noFork: true, verbose: true, conflict: 1, fd: -1}},
		{name: "the last of shared and exclusive wins", args: []string{"-s", "--exclusive"}, want: none},
		{name: "unlock, then exclusive", args: []string{"-u", "-x"}, want: none},
		{name: "exclusive, then unlock", args: []string{"-x", "-u"}, want: fileLock{mode: fileLockUnlock, conflict: 1, fd: -1}},
		{name: "abbreviated long options", args: []string{"--non", "--exc"}, want: fileLock{nonblock: true, conflict: 1, fd: -1}},
		{name: "timeout attached", args: []string{"-w5"}, want: fileLock{timed: true, timeout: 5_000_000_000, conflict: 1, fd: -1}},
		{name: "timeout apart", args: []string{"-w", "0.5"}, want: fileLock{timed: true, timeout: 500_000_000, conflict: 1, fd: -1}},
		{name: "zero timeout", args: []string{"-w", "0"}, want: fileLock{timed: true, conflict: 1, fd: -1}},
		{name: "long timeout with =", args: []string{"--timeout=.25"}, want: fileLock{timed: true, timeout: 250_000_000, conflict: 1, fd: -1}},
		{name: "wait", args: []string{"--wait", "1"}, want: fileLock{timed: true, timeout: 1_000_000_000, conflict: 1, fd: -1}},
		{name: "conflict status attached", args: []string{"-E99"}, want: fileLock{conflict: 99, fd: -1}},
		{name: "conflict status apart", args: []string{"-E", "0"}, want: fileLock{conflict: 0, fd: -1}},
		{name: "conflict status, long", args: []string{"--conflict-exit-code=255"}, want: fileLock{conflict: 255, fd: -1}},
		{name: "descriptor", args: []string{"--fd", "4"}, want: fileLock{conflict: 1, fd: 4}},
		{name: "descriptor, long with =", args: []string{"--fd=4"}, want: fileLock{conflict: 1, fd: 4}},
		{name: "command", args: []string{"-c", "echo hi"}, want: fileLock{command: "echo hi", viaShell: true, conflict: 1, fd: -1}},
		{name: "an empty command", args: []string{"-c", ""}, want: fileLock{viaShell: true, conflict: 1, fd: -1}},
		{name: "an empty command, long with =", args: []string{"--command="}, want: fileLock{viaShell: true, conflict: 1, fd: -1}},
		{name: "options end at the first operand", args: []string{"-n", "lock", "-c", "true"}, want: fileLock{nonblock: true, conflict: 1, fd: -1}, operands: []string{"lock", "-c", "true"}},
		{name: "-- ends the options", args: []string{"--", "-n"}, want: none, operands: []string{"-n"}},

		{name: "unknown short option", args: []string{"-nz"}, err: "invalid option -- 'z'"},
		{name: "unknown long option", args: []string{"--foo"}, err: "unrecognized option '--foo'"},
		{name: "ambiguous abbreviation", args: []string{"--n"}, err: "unrecognized option '--n'"},
		{name: "timeout missing", args: []string{"-w"}, err: "option '-w' requires an argument"},
		{name: "long timeout missing", args: []string{"--timeout"}, err: "option '--timeout' requires an argument"},
		{name: "timeout not a number", args: []string{"-w", "x"}, err: "invalid timeout"},
		{name: "timeout negative", args: []string{"-w", "-1"}, err: "invalid timeout"},
		{name: "conflict status too large", args: []string{"-E", "256"}, err: "invalid exit code (allowed values: 0-255)"},
		{name: "conflict status negative", args: []string{"-E", "-1"}, err: "invalid exit code (allowed values: 0-255)"},
		{name: "conflict status not a number", args: []string{"-E", "x"}, err: "invalid exit code (allowed values: 0-255)"},
		{name: "conflict status missing", args: []string{"-E"}, err: "option '-E' requires an argument"},
		{name: "descriptor not a number", args: []string{"--fd", "x"}, err: "invalid file descriptor"},
		{name: "descriptor negative", args: []string{"--fd", "-1"}, err: "invalid file descriptor"},
		{name: "command missing", args: []string{"-c"}, err: "option '-c' requires an argument"},
		{name: "needs Linux's locks", args: []string{"--fcntl"}, err: "option '--fcntl' needs the fcntl(F_OFD_SETLK) locks of Linux, which Flock's flock doesn't offer"},
		{name: "a value for an option that takes none", args: []string{"--nonblocking=false"}, err: "option '--nonblocking' doesn't allow an argument"},
		{name: "the same, abbreviated", args: []string{"--nonb=1"}, err: "option '--nonb' doesn't allow an argument"},
		{name: "an unknown long option with a value", args: []string{"--unknown=1"}, err: "unrecognized option '--unknown=1'"},
		{name: "an empty conflict status", args: []string{"--conflict-exit-code="}, err: "invalid exit code (allowed values: 0-255)"},
		{name: "an empty timeout", args: []string{"--timeout="}, err: "invalid timeout"},
		{name: "a timeout no duration holds", args: []string{"-w", "1e10"}, err: "invalid timeout"},
		{name: "the first timeout no duration holds", args: []string{"-w", "9223372036.854776"}, err: "invalid timeout"},
		{name: "the last timeout a duration holds", args: []string{"-w", "9223372036"}, want: fileLock{timed: true, timeout: 9223372036 * time.Second, conflict: 1, fd: -1}},
		{name: "a descriptor no process has", args: []string{"--fd", "4294967296"}, err: "invalid file descriptor"},
	} {
		got, operands, err := parseFileLock(c.args)
		if c.err != "" {
			if err == nil || err.Error() != c.err {
				t.Errorf("%s: %v, %v; want the error %q", c.name, err, operands, c.err)
			}
			continue
		}
		if err != nil || got != c.want || !slices.Equal(operands, c.operands) {
			t.Errorf("%s: %+v, %v, %v; want %+v, %v", c.name, got, operands, err, c.want, c.operands)
		}
	}
}

// runFileLockIn is what runFileLock does for args: its status, and what it said on stdout and stderr.
func runFileLockIn(t *testing.T, args ...string) (status int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	status = runFileLock(args, &out, &errs)
	return status, out.String(), errs.String()
}

func openLockFile(t *testing.T, path string, flags int) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY|flags, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// holdLock takes an exclusive lock on path for d, from a goroutine: the lock is let go of once d is
// over, and always before the test's cleanup closes the descriptor, which the goroutine never touches.
func holdLock(t *testing.T, path string, d time.Duration) {
	t.Helper()
	holder := openLockFile(t, path, os.O_CREATE)
	fd := int(holder.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	stop, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-time.After(d):
		case <-stop:
		}
		syscall.Flock(fd, syscall.LOCK_UN)
	}()
	t.Cleanup(func() {
		close(stop)
		<-exited
	})
}

// fileLockHelperCommand is the test binary run as TestFileLockHelperProcess with what follows `--`.
func fileLockHelperCommand(t *testing.T, args ...string) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{exe, "-test.run=^TestFileLockHelperProcess$", "--"}, args...)
}

// fileLockHelper is that command, with what it says on stderr kept out of the test's own output.
func fileLockHelper(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	argv := fileLockHelperCommand(t, args...)
	c := exec.Command(argv[0], argv[1:]...)
	var errs bytes.Buffer
	c.Stderr = &errs
	return c
}

// fileLockOnPath puts Flock's `flock` first on PATH, for the scripts written to find the command there.
func fileLockOnPath(t *testing.T) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec \"$FLOCK_FILE_LOCK_BINARY\" -test.run '^TestFileLockHelperProcess$' -- lock \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "flock"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOCK_FILE_LOCK_BINARY", exe)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// runSh runs a script with sh and the arguments, and returns what it printed and its status.
func runSh(t *testing.T, script string, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	return runShIn(t, "", script, args...)
}

// runShIn is runSh in dir, the directory the script's relative names are in.
func runShIn(t *testing.T, dir, script string, args ...string) (stdout, stderr string, status int) {
	t.Helper()
	c := exec.Command("sh", append([]string{script}, args...)...)
	c.Dir = dir
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	status = exitStatusOf(t, c.Run())
	return out.String(), errs.String(), status
}

// exitStatusOf is the status of a command that has been run: its own, or 0 when it succeeded.
func exitStatusOf(t *testing.T, err error) int {
	t.Helper()
	var ran *exec.ExitError
	if errors.As(err, &ran) {
		return ran.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}

// TestFileLockHelperProcess is the test binary as the other tests run it. After `--`:
//
//	lock <flock arguments>  what Flock's `flock` does with them, as the `flock` on PATH runs it
//	holds <lock>            0 when the lock it was started under is a descriptor it has (a standard
//	                        stream included), 3 when not
//	pid-holds <lock>        the same, after printing its process ID
//
// A plain run of the tests has nothing after `--`, and this does nothing.
func TestFileLockHelperProcess(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if i < 0 || i+1 >= len(os.Args) {
		return
	}
	args := os.Args[i+1:]
	switch args[0] {
	case "lock":
		status, ok := FileLock(append([]string{"flock"}, args[1:]...), os.Stdout, os.Stderr)
		if !ok {
			fmt.Fprintln(os.Stderr, "not a call to flock(1):", args[1:])
			os.Exit(97)
		}
		os.Exit(status)
	case "holds", "pid-holds":
		if args[0] == "pid-holds" {
			fmt.Println(os.Getpid())
		}
		st, err := os.Stat(args[1])
		if err != nil {
			os.Exit(98)
		}
		lock := st.Sys().(*syscall.Stat_t)
		for fd := 0; fd < 64; fd++ {
			var opened syscall.Stat_t
			// A descriptor of the lock is one of the same open file, and locking it again is no conflict;
			// the same file opened again would conflict.
			if syscall.Fstat(fd, &opened) == nil && opened.Dev == lock.Dev && opened.Ino == lock.Ino &&
				syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) == nil {
				os.Exit(0)
			}
		}
		os.Exit(3)
	}
	os.Exit(99)
}

// `flock 9` locks a descriptor the caller opened, and the lock lasts as long as the caller keeps it
// open: another descriptor of the file conflicts, with -E's status.
func TestFileLockDescriptor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	a, b, c := openLockFile(t, path, os.O_CREATE), openLockFile(t, path, 0), openLockFile(t, path, 0)
	fa, fb, fc := strconv.Itoa(int(a.Fd())), strconv.Itoa(int(b.Fd())), strconv.Itoa(int(c.Fd()))

	for _, step := range []struct {
		what   string
		args   []string
		status int
	}{
		{"taken", []string{"-n", fa}, 0},
		{"another descriptor of the file conflicts", []string{"-n", fb}, 1},
		{"with the status -E gives", []string{"-E", "99", "-n", fb}, 99},
		{"dropped", []string{"-u", fa}, 0},
		{"shared", []string{"-s", "-n", fa}, 0},
		{"shared twice", []string{"-s", "-n", fb}, 0},
		{"but not with an exclusive lock", []string{"-n", fc}, 1},
		{"dropped", []string{"-u", fa}, 0},
		{"dropped", []string{"-u", fb}, 0},
		{"free again", []string{"-n", fc}, 0},
	} {
		if status, _, _ := runFileLockIn(t, step.args...); status != step.status {
			t.Errorf("%s: flock %s: %d, want %d", step.what, strings.Join(step.args, " "), status, step.status)
		}
	}

	if status, _, errs := runFileLockIn(t, "-n", "1000"); status != exDataErr || !strings.Contains(errs, "flock: 1000: Bad file descriptor") {
		t.Errorf("a closed descriptor: %d, %q; want %d and the reason", status, errs, exDataErr)
	}
	for _, not := range []string{"x", "4294967299"} {
		if status, _, errs := runFileLockIn(t, "-n", not); status != exUsage || !strings.Contains(errs, "flock: "+not+" is neither a file descriptor number") {
			t.Errorf("not a descriptor number: flock -n %s: %d, %q; want %d and the reason", not, status, errs, exUsage)
		}
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	// --fd: the descriptor is the lock, and what follows is the command under it.
	if status, _, _ := runFileLockIn(t, "--fd", fc, sh, "-c", "exit 5"); status != 5 {
		t.Errorf("--fd with a command: %d, want the command's status 5", status)
	}
	if status, _, errs := runFileLockIn(t, "--fd", fc); status != exUsage || !strings.Contains(errs, "missing command") {
		t.Errorf("--fd without a command: %d, %q; want %d and the reason", status, errs, exUsage)
	}
	// `--fd N -c command` is the one form util-linux has for -c before the lock.
	for _, c := range []struct {
		args   []string
		status int
		what   string
	}{
		{[]string{"--fd", fc, "-c", "exit 7"}, 7, "-c"},
		{[]string{"--fd", fc, "--command", "exit 8"}, 8, "--command"},
		{[]string{"--fd", fc, "-c", ""}, 0, "an empty command"},
	} {
		if status, _, errs := runFileLockIn(t, c.args...); status != c.status {
			t.Errorf("--fd with %s: %d, %q; want %d", c.what, status, errs, c.status)
		}
	}
}

// A lock that isn't free is waited for as the options say: not at all with -n or -w 0, until -w's
// seconds are over, and for as long as it takes without either.
func TestFileLockWaits(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	timed := filepath.Join(t.TempDir(), "timed")
	holdLock(t, timed, 5*time.Second)
	start := time.Now()
	if status, _, _ := runFileLockIn(t, "-w", "0.3", timed, sh, "-c", "exit 0"); status != 1 {
		t.Errorf("-w under a held lock: %d, want 1", status)
	}
	// It gives up once its seconds are over, not once the holder lets go (held for 5 s here): what
	// waits in the kernel after a timeout is what makes closing the lock file wait on macOS.
	if took := time.Since(start); took < 300*time.Millisecond || took > 1500*time.Millisecond {
		t.Errorf("-w 0.3 gave up after %v; want its 0.3 s, and long before the holder's 5 s", took)
	}
	start = time.Now()
	if status, _, _ := runFileLockIn(t, "-E", "77", "-w0", timed, sh, "-c", "exit 0"); status != 77 {
		t.Errorf("-w 0 under a held lock: %d, want -E's 77", status)
	}
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Errorf("-w 0 waited %v; it waits not at all", took)
	}

	// A lock let go of once -w's seconds are over isn't taken, and what was to run under it doesn't.
	late, lateRan := filepath.Join(t.TempDir(), "late"), filepath.Join(t.TempDir(), "ran")
	start = time.Now()
	holdLock(t, late, 600*time.Millisecond)
	if status, _, errs := runFileLockIn(t, "-w", "0.2", late, sh, "-c", "echo ran > '"+lateRan+"'"); status != 1 {
		t.Errorf("-w 0.2 under a lock let go of 0.6 s in: %d, %q; want the conflict's 1", status, errs)
	}
	if _, err := os.Stat(lateRan); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("-w 0.2 under a lock let go of 0.6 s in: the command ran (%v)", err)
	}

	// A lock that is free before -w's seconds are over is taken then, not given up on.
	inTime := filepath.Join(t.TempDir(), "in-time")
	start = time.Now()
	holdLock(t, inTime, 200*time.Millisecond)
	if status, _, errs := runFileLockIn(t, "-w", "10", inTime, sh, "-c", "exit 0"); status != 0 {
		t.Errorf("-w under a lock let go of in time: %d, %q; want 0", status, errs)
	}
	if took := time.Since(start); took < 150*time.Millisecond {
		t.Errorf("the lock was taken after %v, while it was held for 0.2 s", took)
	}

	// Without -n or -w the wait is for as long as it takes, and ends as soon as the lock is free.
	untimed := filepath.Join(t.TempDir(), "untimed")
	start = time.Now()
	holdLock(t, untimed, 600*time.Millisecond)
	if status, _, errs := runFileLockIn(t, untimed, sh, "-c", "exit 0"); status != 0 {
		t.Errorf("waiting for a lock held for 0.6 s: %d, %q; want 0", status, errs)
	}
	if took := time.Since(start); took < 500*time.Millisecond {
		t.Errorf("the lock was taken after %v, while it was held for 0.6 s", took)
	}
}

// A -w wait asks for the lock for the last time just before its seconds are over, and never once they
// are: a lock let go of in between isn't taken, however late the wait wakes up. The clock is the
// test's, so that the moment can be placed exactly.
func TestFileLockDeadline(t *testing.T) {
	for _, c := range []struct {
		what  string
		letGo time.Duration // after the wait began, the moment the holder lets go
		got   bool
		want  string
	}{
		{"let go of a moment before the seconds are over", 199 * time.Millisecond, true, "got"},
		{"let go of the moment they are over", 200 * time.Millisecond, false, "not got"},
		{"let go of well after they are over", 260 * time.Millisecond, false, "not got"},
	} {
		t.Run(c.what, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "lock")
			holder, waiter := openLockFile(t, path, os.O_CREATE), openLockFile(t, path, 0)
			held := int(holder.Fd())
			if err := syscall.Flock(held, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { syscall.Flock(held, syscall.LOCK_UN) })

			start := time.Unix(0, 0)
			now, letGo := start, false
			oldNow, oldSleep := fileLockNow, fileLockSleep
			t.Cleanup(func() { fileLockNow, fileLockSleep = oldNow, oldSleep })
			fileLockNow = func() time.Time { return now }
			fileLockSleep = func(d time.Duration) {
				now = now.Add(d)
				if !letGo && !now.Before(start.Add(c.letGo)) {
					letGo = true
					if err := syscall.Flock(held, syscall.LOCK_UN); err != nil {
						t.Error(err)
					}
				}
			}

			err := fileLockBefore(int(waiter.Fd()), syscall.LOCK_EX, 200*time.Millisecond)
			if got := err == nil; got != c.got {
				t.Errorf("%s: the lock %s, %v; want it %s", c.what, map[bool]string{true: "was got", false: "wasn't got"}[got], err, c.want)
			}
		})
	}
}

// -w is one try at the least: however short its seconds, a free lock is taken, and a held one isn't
// waited for. The clock moves a millisecond between its reads here, as a real one moves by more than
// a nanosecond.
func TestFileLockShortestWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	free, held, waiter := openLockFile(t, path, os.O_CREATE), openLockFile(t, path, 0), openLockFile(t, path, 0)
	heldFD := int(held.Fd())
	t.Cleanup(func() { syscall.Flock(heldFD, syscall.LOCK_UN) })

	now := time.Unix(0, 0)
	oldNow, oldSleep := fileLockNow, fileLockSleep
	t.Cleanup(func() { fileLockNow, fileLockSleep = oldNow, oldSleep })
	fileLockNow = func() time.Time {
		now = now.Add(time.Millisecond)
		return now
	}
	fileLockSleep = func(time.Duration) { t.Error("a wait of a nanosecond slept") }

	if err := fileLockBefore(int(free.Fd()), syscall.LOCK_EX, 1); err != nil {
		t.Errorf("-w 0.000000001 on a free lock: %v; want the lock", err)
	}
	if err := syscall.Flock(int(free.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(heldFD, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err := fileLockBefore(int(waiter.Fd()), syscall.LOCK_EX, 1); err != errFileLockTimedOut {
		t.Errorf("-w 0.000000001 on a held lock: %v; want %v", err, errFileLockTimedOut)
	}
}

// A command given with a lock runs under it, and flock's status is its own. The lock file is made
// where it doesn't exist, the lock is held while the command runs, and the command gets a descriptor
// of it unless -o says not to.
func TestFileLockCommand(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")

	if status, _, errs := runFileLockIn(t, lock, sh, "-c", "exit 3"); status != 3 {
		t.Errorf("the command's status: %d, %q; want 3", status, errs)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock file wasn't made: %v", err)
	}
	if status, _, _ := runFileLockIn(t, lock, sh, "-c", "kill -TERM $$"); status != 143 {
		t.Errorf("a command killed by SIGTERM: %d, want 128 + 15", status)
	}
	if status, _, errs := runFileLockIn(t, dir, sh, "-c", "exit 0"); status != 0 {
		t.Errorf("a directory as the lock: %d, %q; want 0", status, errs)
	}

	// -c after the lock runs its command through the user's shell, given it as `-c <command>`; or
	// through /bin/sh when there is none.
	userShell, record := filepath.Join(dir, "my-shell"), filepath.Join(dir, "my-shell-ran")
	shellScript := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + record + "\"\nexit 9\n"
	if err := os.WriteFile(userShell, []byte(shellScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", userShell)
	if status, _, errs := runFileLockIn(t, lock, "-c", "exit 4"); status != 9 {
		t.Errorf("-c after the lock, with SHELL: %d, %q; want the user's shell's 9", status, errs)
	}
	if ran, err := os.ReadFile(record); err != nil || string(ran) != "-c\nexit 4\n" {
		t.Errorf("the user's shell was given %q, %v; want \"-c\" and the command", ran, err)
	}
	t.Setenv("SHELL", "")
	if status, _, errs := runFileLockIn(t, lock, "-c", ""); status != 0 {
		t.Errorf("-c with an empty command: %d, %q; want the shell's 0, not an attempt to run a command called -c", status, errs)
	}
	if _, err := os.Stat("/bin/sh"); err == nil {
		if status, _, errs := runFileLockIn(t, lock, "-c", "exit 6"); status != 6 {
			t.Errorf("-c without SHELL: %d, %q; want 6", status, errs)
		}
	}

	// The lock is held while the command runs, and the command has a descriptor of it.
	under := func(args ...string) []string {
		return append([]string{lock}, fileLockHelperCommand(t, args...)...)
	}
	if status, _, errs := runFileLockIn(t, under("lock", "-n", lock, sh, "-c", "exit 0")...); status != 1 {
		t.Errorf("another flock under the lock: %d, %q; want the conflict's 1", status, errs)
	}
	if status, _, errs := runFileLockIn(t, under("holds", lock)...); status != 0 {
		t.Errorf("the command's descriptor of the lock: %d, %q; want 0", status, errs)
	}
	// A descriptor the caller opened isn't close-on-exec, as a file Flock opens is: with -o the command
	// doesn't get it all the same, and without -o it does. The lock taken on such a descriptor stays
	// with it, as long as the caller keeps it open, so it has a file of its own here.
	callers := filepath.Join(dir, "callers")
	caller, err := syscall.Dup(int(openLockFile(t, callers, os.O_CREATE).Fd()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(caller) })
	fdc := strconv.Itoa(caller)
	withCaller := func(args ...string) []string {
		return append([]string{"--fd", fdc}, append(args, fileLockHelperCommand(t, "holds", callers)...)...)
	}
	if status, _, errs := runFileLockIn(t, withCaller()...); status != 0 {
		t.Errorf("--fd with the caller's descriptor: %d, %q; want 0", status, errs)
	}
	if status, _, errs := runFileLockIn(t, withCaller("-o")...); status != 3 {
		t.Errorf("-o --fd: the command's descriptor of the lock: %d, %q; want 3", status, errs)
	}

	// A standard stream can be the lock (`flock -o --fd 0 … < lock`): without -o the command has it as
	// that stream, and with -o it doesn't, while the lock is held for as long as the command runs.
	stream := filepath.Join(dir, "stream")
	stdin := openLockFile(t, stream, os.O_CREATE)
	for _, c := range []struct {
		args   []string
		status int
		what   string
	}{
		{[]string{"--fd", "0"}, 0, "--fd 0"},
		{[]string{"-o", "--fd", "0"}, 3, "-o --fd 0"},
	} {
		run := fileLockHelper(t, append([]string{"lock"}, append(c.args, fileLockHelperCommand(t, "holds", stream)...)...)...)
		run.Stdin = stdin
		_, err := run.Output()
		if status := exitStatusOf(t, err); status != c.status {
			t.Errorf("%s with the lock as stdin: %d, %q; want %d", c.what, status, run.Stderr, c.status)
		}
	}

	// The command's own descriptor 3 (`exec 3>log`) is not replaced by the lock's.
	log := filepath.Join(dir, "log")
	logFile, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logFile.Close() })
	under3 := fileLockHelper(t, append([]string{"lock", lock}, append([]string{sh}, "-c", "printf protected >&3")...)...)
	under3.ExtraFiles = []*os.File{logFile}
	if _, err := under3.Output(); exitStatusOf(t, err) != 0 {
		t.Errorf("a command writing to its own descriptor 3 under the lock: %v", err)
	}
	if written, err := os.ReadFile(log); err != nil || string(written) != "protected" {
		t.Errorf("a command writing to its own descriptor 3 under the lock wrote %q, %v; want %q", written, err, "protected")
	}

	// -o keeps the descriptor from the command; the lock is Flock's to hold while the command runs.
	if status, _, errs := runFileLockIn(t, append([]string{"-o"}, under("holds", lock)...)...); status != 3 {
		t.Errorf("-o: the command's descriptor of the lock: %d, %q; want 3", status, errs)
	}
	if status, _, errs := runFileLockIn(t, append([]string{"-o"}, under("lock", "-n", lock, sh, "-c", "exit 0")...)...); status != 1 {
		t.Errorf("-o: another flock under the lock: %d, %q; want the conflict's 1", status, errs)
	}

	// A conflict is the lock not got, whatever status -E gives it: with -E 0 the status is 0 and the
	// command still doesn't run. And -u followed by -x asks for the exclusive lock, as the last of them
	// says, where it used to unlock.
	held := filepath.Join(dir, "held")
	holdLock(t, held, 3*time.Second)
	ran := filepath.Join(dir, "ran")
	underHeld := func(args ...string) []string {
		return append(append([]string{}, args...), held, sh, "-c", "echo ran > '"+ran+"'")
	}
	for _, c := range []struct {
		args    []string
		status  int
		message string
	}{
		{[]string{"-n", "-E", "0"}, 0, "-E 0, without the lock"},
		{[]string{"-w", "0.1", "-E", "0"}, 0, "-E 0, once -w is over"},
		{[]string{"-n", "-u", "-x"}, 1, "-n -u -x"},
	} {
		if status, _, errs := runFileLockIn(t, underHeld(c.args...)...); status != c.status {
			t.Errorf("%s under a held lock: %d, %q; want %d", c.message, status, errs, c.status)
		}
		if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s under a held lock: the command ran (%v)", c.message, err)
		}
	}

	// What can't be done is said, with sysexits.h's statuses.
	for _, c := range []struct {
		args    []string
		status  int
		message string
	}{
		{[]string{lock, "no-such-command-xyz"}, exUnavailable, "flock: failed to execute no-such-command-xyz: No such file or directory"},
		{[]string{filepath.Join(dir, "missing", "lock"), sh, "-c", "true"}, exNoInput, "flock: cannot open lock file"},
		{nil, exUsage, "missing file descriptor, file or directory"},
		{[]string{"-n"}, exUsage, "missing file descriptor, file or directory"},
		{[]string{lock}, exUsage, lock + " is neither a file descriptor number nor a lock given with a command"},
		{[]string{"-c", "true", lock, "sh"}, exUsage, "-c requires exactly one command argument"},
		{[]string{"-c", "true", lock}, exUsage, "-c requires exactly one command argument"},
		{[]string{"--fd", "5"}, exUsage, "missing command"},
		{[]string{lock, "-c", sh, "-c"}, exUsage, "-c requires exactly one command argument"},
		{[]string{"-o", "-F", lock, sh}, exUsage, "the --no-fork and --close options are incompatible"},
	} {
		if status, _, errs := runFileLockIn(t, c.args...); status != c.status || !strings.Contains(errs, c.message) {
			t.Errorf("flock %s: %d, %q; want %d and %q", strings.Join(c.args, " "), status, errs, c.status, c.message)
		}
	}

	if _, out, errs := runFileLockIn(t, "--verbose", lock, sh, "-c", "exit 0"); !strings.Contains(out, "flock: getting lock took ") || !strings.Contains(out, "flock: executing "+sh+"\n") || errs != "" {
		t.Errorf("--verbose: %q, %q", out, errs)
	}
	if status, out, _ := runFileLockIn(t, "--version"); status != 0 || !strings.Contains(out, "flock from Flock "+Version) {
		t.Errorf("--version: %d, %q", status, out)
	}
	if status, out, _ := runFileLockIn(t, "-h"); status != 0 || !strings.Contains(out, "flock [options] <file|directory> <command>") {
		t.Errorf("-h: %d, %q", status, out)
	}
}

// -F runs the command in place of flock itself, with the lock: the caller's child is the command, and
// the command has the lock.
func TestFileLockNoFork(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The test binary stands in for flock, and is replaced by the command, which tells whether it holds
	// the lock and which process it is in.
	run := fileLockHelper(t, append([]string{"lock", "-F", lock}, fileLockHelperCommand(t, "pid-holds", lock)...)...)
	out, err := run.Output()
	status := exitStatusOf(t, err)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	if status != 0 || pid != run.Process.Pid {
		t.Errorf("-F: status %d, the command's pid %d, flock's pid %d, output %q; want status 0 and the command in flock's place", status, pid, run.Process.Pid, out)
	}
}

// The lock functions of Flutter's bin/internal/shared.sh (3.47.7), with the lock directory, the exit
// trap and the clearing of the message left out, and with giving up after a while instead of waiting
// forever. The launcher runs _wait_for_lock with the script's source as descriptor 7, and _lock is
// util-linux's flock whenever `hash flock` finds the command. On macOS the command it finds is Flock's
// (#95), which until it stood in for the other made every flutter command wait forever for a lock
// nobody held.
const flutterLock = `exec 7< "$0"
_lock () {
  if hash flock 2>/dev/null; then
    flock --nonblock --exclusive 7 2>/dev/null
  elif hash shlock 2>/dev/null; then
    shlock -f "$1" -p $$
  else
    mkdir "$1" 2>/dev/null
  fi
}
_wait_for_lock () {
  tries=0
  while ! _lock "$1"; do
    if [ "$tries" = 0 ]; then
      printf "Waiting for another flutter command to release the startup lock...\r" >&2
    fi
    tries=$((tries + 1))
    [ "$tries" -lt 50 ] || return 1
    sleep .1
  done
  echo "locked after $tries"
}
_wait_for_lock "$1"
`

// Flutter's launcher takes its lock at once when it's free, and waits, for as long as another flutter
// command holds it, as it means to.
func TestFileLockFluttersLauncher(t *testing.T) {
	fileLockOnPath(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "shared.sh")
	if err := os.WriteFile(script, []byte(flutterLock), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".upgrade_lock")

	if out, errs, status := runSh(t, script, lock); status != 0 || out != "locked after 0\n" || errs != "" {
		t.Errorf("nobody holds the lock: status %d, %q, %q; want 0, %q and nothing on stderr", status, out, errs, "locked after 0\n")
	}

	// Another flutter command holds the lock until the launcher says it is waiting for it, and lets go
	// then: the launcher takes it the moment it is free, as it means to. Held until the launcher is seen
	// waiting rather than for a time, so that a slow moment on the machine running the test is nothing.
	holder := openLockFile(t, script, 0)
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	launcher := exec.CommandContext(ctx, "sh", script, lock)
	var out bytes.Buffer
	launcher.Stdout = &out
	stderr, err := launcher.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan bool, 1)
	go func() { waiting <- says(stderr, "Waiting for another flutter command to release the startup lock") }()
	sawWaiting := <-waiting
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	err = launcher.Wait()
	if err != nil || !sawWaiting || !strings.HasPrefix(out.String(), "locked after ") || out.String() == "locked after 0\n" {
		t.Errorf("another command holds the lock: %v, the launcher seen waiting %v, %q; want the wait and then the lock", err, sawWaiting, out.String())
	}
}

// says reports whether what r carries says text before it ends; it reads r up to there.
func says(r io.Reader, text string) bool {
	var seen bytes.Buffer
	buf := make([]byte, 512)
	for {
		n, err := r.Read(buf)
		seen.Write(buf[:n])
		if bytes.Contains(seen.Bytes(), []byte(text)) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// The idioms flock(1)'s manual gives for scripts: locking a descriptor the shell opened, and a script
// that puts itself under its own lock before it runs.
func TestFileLockScriptIdioms(t *testing.T) {
	fileLockOnPath(t)
	dir := t.TempDir()
	lock := filepath.Join(dir, "lockfile")
	under := filepath.Join(dir, "under.sh")
	if err := os.WriteFile(under, []byte(`( flock -n 9 || exit 1; echo held ) 9>"$1"`), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, errs, status := runSh(t, under, lock); status != 0 || out != "held\n" || errs != "" {
		t.Errorf("a free lock: status %d, %q, %q; want 0 and %q", status, out, errs, "held\n")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock file wasn't made by the shell's redirect: %v", err)
	}
	holder := openLockFile(t, lock, 0)
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if out, errs, status := runSh(t, under, lock); status != 1 || out != "" {
		t.Errorf("a held lock: status %d, %q, %q; want 1 and nothing run under the lock", status, out, errs)
	}

	// A bare name, so that finding the call is up to the `-c` that follows it.
	made := filepath.Join(dir, "made.lock")
	if out, errs, status := runShIn(t, dir, "-c", `flock "$1" -c 'echo through the shell'`, "sh", "made.lock"); status != 0 || out != "through the shell\n" || errs != "" {
		t.Errorf("the shell form after a lock file to be made: status %d, %q, %q; want 0 and %q", status, out, errs, "through the shell\n")
	}
	if _, err := os.Stat(made); err != nil {
		t.Errorf("the lock file wasn't made: %v", err)
	}
	if out, errs, status := runSh(t, "-c", `flock -- "$1" echo after the terminator`, "sh", filepath.Join(dir, "terminated.lock")); status != 0 || out != "after the terminator\n" || errs != "" {
		t.Errorf("the option terminator: status %d, %q, %q; want 0 and %q", status, out, errs, "after the terminator\n")
	}

	job := filepath.Join(dir, "job.sh")
	body := `#!/bin/sh
[ "${FLOCKER}" != "$0" ] && exec env FLOCKER="$0" flock -en "$0" "$0" "$@" || :
echo "running under lock: $*"
`
	if err := os.WriteFile(job, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, errs, status := runSh(t, job, "one", "two"); status != 0 || out != "running under lock: one two\n" || errs != "" {
		t.Errorf("a script locking itself: status %d, %q, %q; want 0 and %q", status, out, errs, "running under lock: one two\n")
	}
	holder = openLockFile(t, job, 0)
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if out, errs, status := runSh(t, job, "one"); status != 1 || out != "" {
		t.Errorf("a script locking itself while its lock is held: status %d, %q, %q; want 1 and nothing run", status, out, errs)
	}
}

// The binary as a script meets it: the `flock` on PATH is Flock's command, which takes Flutter's
// launcher lock, and is still Flock's for its own commands and for one mistyped.
func TestFlockBinaryStandsInForFileLock(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the flock binary")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go on PATH")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "flock"), "./cmd/flock")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the binary: %v\n%s", err, out)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	script := filepath.Join(dir, "shared.sh")
	if err := os.WriteFile(script, []byte(flutterLock), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errs, status := runSh(t, script, filepath.Join(dir, ".upgrade_lock")); status != 0 || out != "locked after 0\n" || errs != "" {
		t.Errorf("Flutter's launcher lock: status %d, %q, %q; want 0 and %q", status, out, errs, "locked after 0\n")
	}

	for _, c := range []struct {
		args    []string
		status  int
		message string
	}{
		{[]string{"version"}, 0, "flock " + Version + "\n"},
		{[]string{"--help"}, 0, "Usage:"},
	} {
		out, err := exec.Command("flock", c.args...).CombinedOutput()
		if status := exitStatusOf(t, err); status != c.status || !strings.Contains(string(out), c.message) {
			t.Errorf("flock %s: status %d, %q; want %d and %q", strings.Join(c.args, " "), status, out, c.status, c.message)
		}
	}
	// A word Flock doesn't know is Flock's to answer. On Linux the binary hands it to the system's
	// flock instead, where there is one, as it did before.
	if runtime.GOOS != "linux" {
		out, err := exec.Command("flock", "sttaus").CombinedOutput()
		if status := exitStatusOf(t, err); status != 1 || !strings.Contains(string(out), `unknown command "sttaus"`) {
			t.Errorf("flock sttaus: status %d, %q; want 1 and Flock's answer", status, out)
		}
	}
}
