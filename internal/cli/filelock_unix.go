//go:build unix

package cli

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The exit statuses of sysexits.h, in which util-linux's flock reports what went wrong. A lock it
// can't get is -E's status: 1 unless given.
const (
	exUsage       = 64 // a call flock(1) can't make sense of
	exDataErr     = 65 // a descriptor that can't be locked
	exNoInput     = 66 // a lock file that can't be opened
	exUnavailable = 69 // a command that can't be run
	exOSErr       = 71 // out of memory
	exCantCreat   = 73 // out of space, or a read-only filesystem
)

// FileLock does util-linux's flock(1)'s work when args (os.Args) is a call to it rather than to Flock
// (fileLockCall), and reports whether it was. Its messages go to stderr and its status is flock(1)'s:
// the command's own, -E's when the lock isn't got, 64 for a call it can't make sense of. Linux hands
// such calls to the system's flock instead (PassThrough); this is for where there is none.
func FileLock(args []string, stdout, stderr io.Writer) (status int, ok bool) {
	if !fileLockCall(args) {
		return 0, false
	}
	return runFileLock(args[1:], stdout, stderr), true
}

// fileLockUsage is what `flock -h` says once the call is flock(1)'s.
const fileLockUsage = "Usage:\n" +
	"  flock [options] <file|directory> <command> [argument...]\n" +
	"  flock [options] <file|directory> -c <command>\n" +
	"  flock [options] <file descriptor number>\n" +
	"  flock [options] --fd <number> <command> [argument...]\n" +
	"Options: -s (shared), -x (exclusive, the default), -u (unlock), -n (don't wait), -w <seconds>,\n" +
	"         -E <status>, -o (close), -c <command>, -F (no fork), --fd <number>, --verbose.\n" +
	"This is Flock's command, standing in for util-linux's flock(1); `flock --help` lists Flock's own.\n"

// What a call asks for: the last of -s, -x and -u given, exclusive unless one of them is.
const (
	fileLockExclusive = iota
	fileLockShared
	fileLockUnlock
)

// fileLock is what a call to flock(1) asks for.
type fileLock struct {
	mode                             int
	nonblock, close, noFork, verbose bool
	timed                            bool // -w was given; zero waits not at all
	timeout                          time.Duration
	conflict                         int    // the status of a lock not got
	command                          string // -c: run this through the shell
	viaShell                         bool   // -c was given, for an empty command too
	fd                               int    // --fd; -1 when the lock is named otherwise
	version, help                    bool
}

// fileLockFlag is one option as it was written: its long name or its one letter, the argument it was,
// and the value that came attached (`-w5`) or as the next argument.
type fileLockFlag struct {
	name, given, value string
	hasValue           bool
}

// fileLockTakesValue says which of flock(1)'s options take one.
func fileLockTakesValue(name string) bool {
	switch name {
	case "w", "E", "c", "timeout", "wait", "conflict-exit-code", "command", "fd", "start", "length":
		return true
	}
	return false
}

// fileLockNames are flock(1)'s long options that are one of its short ones by another name.
var fileLockNames = map[string]string{
	"shared": "s", "exclusive": "x", "unlock": "u", "nonblocking": "n", "nb": "n", "timeout": "w", "wait": "w",
	"conflict-exit-code": "E", "close": "o", "no-fork": "F", "command": "c", "version": "V", "help": "h",
}

// parseFileLock reads flock(1)'s options off the front of args and returns what follows them: the
// operands, which name the lock and the command (runFileLock). The options end at the first operand,
// as in util-linux, except that `-c` may follow the lock.
func parseFileLock(args []string) (o fileLock, operands []string, err error) {
	o.conflict, o.fd = 1, -1
	var opts []fileLockFlag
	var bad error
scan:
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var cluster string
		switch {
		case arg == "--":
			operands = args[i+1:]
			break scan
		case strings.HasPrefix(arg, "--"):
			written, value, hasValue := strings.Cut(arg[2:], "=")
			name, known := fileLockLongOption(written)
			if hasValue && known && !fileLockTakesValue(name) && bad == nil {
				bad = fmt.Errorf("option '--%s' doesn't allow an argument", written)
			}
			if !hasValue && fileLockTakesValue(name) && i+1 < len(args) {
				value, hasValue, i = args[i+1], true, i+1
			}
			opts = append(opts, fileLockFlag{name: name, given: arg, value: value, hasValue: hasValue})
		case len(arg) > 1 && arg[0] == '-':
			cluster = arg[1:]
		default:
			operands = args[i:]
			break scan
		}
		// Short options come in clusters (-en), and -w and -E take their value attached or apart.
		for ; cluster != ""; cluster = cluster[1:] {
			name := cluster[:1]
			if !fileLockTakesValue(name) {
				opts = append(opts, fileLockFlag{name: name, given: arg})
				continue
			}
			opt := fileLockFlag{name: name, given: arg, value: cluster[1:], hasValue: len(cluster) > 1}
			if !opt.hasValue && i+1 < len(args) {
				opt.value, opt.hasValue, i = args[i+1], true, i+1
			}
			opts = append(opts, opt)
			break
		}
	}
	for _, opt := range opts {
		if bad != nil {
			return o, nil, bad
		}
		if err := o.set(opt); err != nil {
			return o, nil, err
		}
	}
	return o, operands, nil
}

// set applies an option of flock(1).
func (o *fileLock) set(opt fileLockFlag) error {
	name := opt.name
	if short, ok := fileLockNames[name]; ok {
		name = short
	}
	switch name {
	case "s":
		o.mode = fileLockShared
	case "e", "x":
		o.mode = fileLockExclusive
	case "u":
		o.mode = fileLockUnlock
	case "n":
		o.nonblock = true
	case "o":
		o.close = true
	case "F":
		o.noFork = true
	case "verbose":
		o.verbose = true
	case "fcntl", "start", "length":
		return fmt.Errorf("option '--%s' needs the fcntl(F_OFD_SETLK) locks of Linux, which Flock's flock doesn't offer", name)
	case "V":
		o.version = true
	case "h":
		o.help = true
	case "w", "E", "c", "fd":
		if !opt.hasValue {
			return fmt.Errorf("option '%s' requires an argument", opt.given)
		}
		switch name {
		case "c":
			o.command, o.viaShell = opt.value, true
		case "w":
			secs, err := strconv.ParseFloat(opt.value, 64)
			if err != nil || secs < 0 || math.IsNaN(secs) || secs*float64(time.Second) >= math.MaxInt64 {
				return errors.New("invalid timeout")
			}
			o.timeout, o.timed = time.Duration(secs*float64(time.Second)), true
		default:
			n, err := strconv.Atoi(opt.value)
			if err != nil || n < 0 || (name == "E" && n > 255) || (name == "fd" && n > math.MaxInt32) {
				if name == "E" {
					return errors.New("invalid exit code (allowed values: 0-255)")
				}
				return errors.New("invalid file descriptor")
			}
			if name == "E" {
				o.conflict = n
			} else {
				o.fd = n
			}
		}
	default:
		if strings.HasPrefix(opt.given, "--") {
			return fmt.Errorf("unrecognized option '%s'", opt.given)
		}
		return fmt.Errorf("invalid option -- '%s'", opt.name)
	}
	return nil
}

// runFileLock does util-linux's flock(1)'s work for args (os.Args[1:]) and returns its status. The
// options are util-linux's, except --fcntl, --start and --length, which need Linux's F_OFD locks.
func runFileLock(args []string, stdout, stderr io.Writer) int {
	o, operands, err := parseFileLock(args)
	usage := func(reason any) int {
		fmt.Fprintf(stderr, "flock: %v\n%s", reason, fileLockUsage)
		return exUsage
	}
	if err != nil {
		return usage(err)
	}
	if o.version {
		fmt.Fprintf(stdout, "flock from Flock %s, standing in for util-linux's flock(1)\n", Version)
		return 0
	}
	if o.help {
		fmt.Fprint(stdout, fileLockUsage)
		return 0
	}
	if o.close && o.noFork {
		return usage(errors.New("the --no-fork and --close options are incompatible"))
	}

	var (
		name string   // the file or directory to lock, when the call names one
		file *os.File // it, open
		fd   = o.fd   // the descriptor to lock
		argv []string // the command to run under the lock
	)
	switch {
	case len(operands) == 0:
		switch {
		case o.viaShell && o.fd >= 0:
			// `--fd N -c command`: the one form util-linux has for -c before the lock.
		case o.fd < 0:
			return usage(errors.New("missing file descriptor, file or directory"))
		default:
			return usage(errors.New("missing command"))
		}
	case o.fd >= 0:
		// --fd names the descriptor; the operands are the command.
		argv = operands
	case o.viaShell:
		// `-c` before the lock is for `--fd N -c command` alone, as in util-linux, which refuses it with
		// anything else after the command, a lock file included.
		return usage(errors.New("-c requires exactly one command argument"))
	case len(operands) == 1:
		// `flock 9` locks a descriptor the caller opened: the lock then lasts as long as the caller keeps
		// it open. A name alone is neither that nor a lock Flock is told what to hold for.
		n, err := strconv.Atoi(operands[0])
		if err != nil || n < 0 || n > math.MaxInt32 {
			return usage(fmt.Errorf("%s is neither a file descriptor number nor a lock given with a command", operands[0]))
		}
		fd = n
	default:
		name, argv = operands[0], operands[1:]
		if argv[0] == "-c" || argv[0] == "--command" {
			if len(argv) != 2 {
				return usage(fmt.Errorf("%s requires exactly one command argument", argv[0]))
			}
			o.command, o.viaShell = argv[1], true
		}
	}
	if o.viaShell {
		argv = []string{fileLockShell(), "-c", o.command}
	}

	if name != "" {
		if file, err = openFileLock(name); err != nil {
			fmt.Fprintf(stderr, "flock: cannot open lock file %s: %s\n", name, fileLockError(err))
			switch {
			case errors.Is(err, syscall.ENOMEM), errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
				return exOSErr
			case errors.Is(err, syscall.EROFS), errors.Is(err, syscall.ENOSPC):
				return exCantCreat
			}
			return exNoInput
		}
		defer file.Close()
		fd = int(file.Fd())
	}

	target := strconv.Itoa(fd)
	if file != nil {
		target = name
	}
	if got, status := o.lock(fd, target, stdout, stderr); !got {
		return status
	}
	if len(argv) == 0 {
		return 0
	}

	if o.verbose {
		fmt.Fprintf(stdout, "flock: executing %s\n", argv[0])
	}
	if o.noFork {
		return execFileLock(fd, argv, stderr)
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if o.close {
		// A descriptor the caller opened, as a shell's `exec 9>lock` does, isn't close-on-exec: this
		// process's copy of it is made so, which touches no other process's.
		syscall.CloseOnExec(fd)
		// A standard stream that is the lock (`flock -o --fd 0 … < lock`) isn't given to the command
		// either, though the other streams are.
		switch fd {
		case 0:
			c.Stdin = nil
		case 1:
			c.Stdout = nil
		case 2:
			c.Stderr = nil
		}
	} else if file != nil {
		// The command gets a descriptor of the lock, at a number of its own, so that nothing the caller
		// left to the command (`exec 3>log`) is replaced: a lock lasts while any copy of the descriptor
		// is open, so the command, and what it starts, hold it too. What Go opens is close-on-exec;
		// this copy isn't. A descriptor the caller opened is the caller's, and is inherited as it is.
		kept, err := syscall.Dup(fd)
		if err != nil {
			fmt.Fprintf(stderr, "flock: %s: %s\n", target, fileLockError(err))
			return exDataErr
		}
		defer syscall.Close(kept)
	}
	err = c.Run()
	return fileLockCommandStatus(argv[0], err, stderr)
}

// openFileLock opens the file or directory to lock, making the file when it doesn't exist yet, as
// util-linux's flock does. Reading it is enough to lock it.
func openFileLock(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|os.O_CREATE|syscall.O_NOCTTY, 0o666)
	if errors.Is(err, syscall.EISDIR) {
		f, err = os.OpenFile(name, os.O_RDONLY|syscall.O_NOCTTY, 0)
	}
	return f, err
}

// fileLockShell is the shell `-c` runs its command through: the user's, or /bin/sh.
func fileLockShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

var errFileLockTimedOut = errors.New("timed out")

// lock takes the lock on fd as the options say. It reports whether the lock is held, and with what
// to exit when it isn't: -E's status, which may be 0, or a sysexits.h one when the descriptor can't
// be locked at all.
func (o fileLock) lock(fd int, target string, stdout, stderr io.Writer) (got bool, status int) {
	op := syscall.LOCK_EX
	if o.mode == fileLockShared {
		op = syscall.LOCK_SH
	}
	if o.mode == fileLockUnlock {
		op = syscall.LOCK_UN
	}
	if o.timed && o.timeout <= 0 {
		o.nonblock = true // -w 0 is -n
	}

	start := time.Now()
	var err error
	switch {
	case o.nonblock:
		err = fileLockWithoutInterrupts(fd, op|syscall.LOCK_NB)
	case o.timed:
		err = fileLockBefore(fd, op, o.timeout)
	default:
		err = fileLockWithoutInterrupts(fd, op)
	}
	switch {
	case err == nil:
	case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, errFileLockTimedOut):
		if o.verbose {
			if errors.Is(err, errFileLockTimedOut) {
				fmt.Fprintln(stderr, "flock: timeout while waiting to get lock")
			} else {
				fmt.Fprintln(stderr, "flock: failed to get lock")
			}
		}
		return false, o.conflict
	default:
		fmt.Fprintf(stderr, "flock: %s: %s\n", target, fileLockError(err))
		if errors.Is(err, syscall.ENOLCK) || errors.Is(err, syscall.ENOMEM) {
			return false, exOSErr
		}
		return false, exDataErr
	}
	if o.verbose {
		took := time.Since(start)
		fmt.Fprintf(stdout, "flock: getting lock took %d.%06d seconds\n", took/time.Second, took%time.Second/time.Microsecond)
	}
	return true, 0
}

// fileLockWithoutInterrupts locks fd, trying again when a signal (Go's own, for pre-emption, too) is
// what interrupted the call.
func fileLockWithoutInterrupts(fd, op int) error {
	for {
		err := syscall.Flock(fd, op)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

const (
	fileLockPoll  = 50 * time.Millisecond // how often a -w wait asks for the lock
	fileLockPolls = 8                     // and how many times at least within its seconds
	fileLockLead  = 2 * time.Millisecond  // how long before its seconds are over it asks for the last time
)

// fileLockBefore locks fd within d, and only within d: the lock's own error when it is got, and
// errFileLockTimedOut when it isn't. It asks without blocking, again and again, rather than leave a call
// waiting in the kernel once d is over: on macOS, closing a descriptor that another thread is still
// blocked in flock(2) on waits for that to end, which is the very wait -w was told to give up on. The
// first ask is made whatever the clock says; no later one starts once d is over, so a lock let go of
// after that isn't taken; and the last one is made just before, so that a lock let go of before it is.
// fileLockNow and fileLockSleep are the clock a -w wait goes by. Tests move them.
var (
	fileLockNow   = time.Now
	fileLockSleep = time.Sleep
)

func fileLockBefore(fd, op int, d time.Duration) error {
	every := min(fileLockPoll, max(d/fileLockPolls, time.Millisecond))
	deadline := fileLockNow().Add(d)
	for ask := 0; ; ask++ {
		// The first ask is made whatever the clock says: -w is one try at the least, however short.
		if ask > 0 && !fileLockNow().Before(deadline) {
			return errFileLockTimedOut
		}
		err := syscall.Flock(fd, op|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		if remaining := deadline.Sub(fileLockNow()); remaining > 0 {
			fileLockSleep(min(every, max(remaining-fileLockLead, 200*time.Microsecond)))
		}
	}
}

// execFileLock runs argv in place of this process, under the lock: what Go opens is close-on-exec, so
// the command keeps a copy of the descriptor that isn't.
func execFileLock(fd int, argv []string, stderr io.Writer) int {
	_, err := syscall.Dup(fd)
	if err == nil {
		var path string
		if path, err = exec.LookPath(argv[0]); err == nil {
			err = syscall.Exec(path, argv, os.Environ())
		}
	}
	return fileLockCommandStatus(argv[0], err, stderr)
}

// fileLockCommandStatus is flock(1)'s status for the command it ran: the command's own, 128 and its
// signal when it was killed, or 69 with the reason it couldn't be run.
func fileLockCommandStatus(name string, err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	var ran *exec.ExitError
	if errors.As(err, &ran) {
		ws, _ := ran.Sys().(syscall.WaitStatus)
		if ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if code := ran.ExitCode(); code >= 0 {
			return code
		}
		return exOSErr
	}
	fmt.Fprintf(stderr, "flock: failed to execute %s: %s\n", name, fileLockError(err))
	if errors.Is(err, syscall.ENOMEM) {
		return exOSErr
	}
	return exUnavailable
}

// fileLockError says what went wrong the way util-linux's flock prints it: C's message for an error
// from a system call, starting with a capital.
func fileLockError(err error) string {
	if errors.Is(err, exec.ErrNotFound) {
		return "No such file or directory"
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return err.Error()
	}
	s := errno.Error()
	return strings.ToUpper(s[:1]) + s[1:]
}
