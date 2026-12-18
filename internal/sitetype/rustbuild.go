package sitetype

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// rustShell is what Flock runs for a Rust app's laravelDev: the app is built first, by a cargo of its own
// whose output says how far the build is (laravel dev's two builds, the server's and the quiet
// queue worker's, wait for each other, so either may be the one that compiles, unseen). The lines
// Flock prints mark where a run and its laravel dev begin in the log (see rustBuild). A failed
// build goes on to laravel dev all the same: it rebuilds when the code changes.
func rustShell() string {
	if runtime.GOOS == "windows" {
		return "echo " + BuildMarker + "& cargo build& echo " + StartMarker + "& " + laravelDev
	}
	return "echo '" + BuildMarker + "'; cargo build; echo '" + StartMarker + "'; " + laravelDev
}

// lockedCrates is how many crates a project's Cargo.lock lists: about how many a first build
// compiles (some are for other platforms). 0 when there is no Cargo.lock.
func lockedCrates(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "Cargo.lock"))
	if err != nil {
		return 0
	}
	return bytes.Count(data, []byte("[[package]]"))
}

var (
	cargoCompiles = regexp.MustCompile(`^\s*Compiling (\S+(?: v\S+)?)`)
	cargoFetches  = regexp.MustCompile(`^\s*(Updating|Downloading|Downloaded|Locking|Adding)\b`)
	cargoError    = regexp.MustCompile(`^error(\[E\d+\])?:`)
	cargoDone     = regexp.MustCompile("^\\s*(Finished|Running) `")
)

// rustBuild reads what a Rust site's build is doing from the end of its dev server's log (see
// rustShell): the phase (PhaseCompiling, PhaseBuildFailed, or "" when the build is done
// and the server is coming up), what is being compiled, how many crates the run's first build
// compiled, the output's last lines, and whether it is that first build, which is measured
// against the crates the project has (a rebuild compiles only what changed).
//
// Flock's own build comes first, its lines as cargo prints them. Then laravel dev's, each line
// with the process it is from: the server's are the ones that count, also when it rebuilds after
// a change to the code.
func rustBuild(log []byte) (phase, detail string, count int, output string, first bool) {
	lines := strings.Split(ansiEscape.ReplaceAllString(strings.ReplaceAll(string(log), "\r", ""), ""), "\n")
	begin, start := -1, -1
	for i, line := range lines {
		switch strings.TrimSpace(line) {
		case BuildMarker:
			begin, start = i, -1
		case StartMarker:
			start = i
		}
	}

	// Flock's build: from its marker to laravel dev's, or to the end while it runs.
	failed := false
	if begin >= 0 {
		end := len(lines)
		if start >= 0 {
			end = start
		}
		for _, line := range lines[begin+1 : end] {
			switch m := cargoCompiles.FindStringSubmatch(line); {
			case m != nil:
				count, detail = count+1, m[1]
			case cargoFetches.MatchString(line):
				detail = "Downloading crates"
			case strings.Contains(line, "Blocking waiting for file lock"):
				detail = "Waiting for another build"
			case cargoError.MatchString(line):
				failed = true
			}
		}
		if start < 0 {
			return PhaseCompiling, detail, count, lastLines(lines[begin+1:], 12), true
		}
	}

	// laravel dev: what its server last said decides. Without Flock's markers in the tail (a
	// server that has run for long), all of it is laravel dev's.
	phase, detail = "", ""
	if failed {
		phase = PhaseBuildFailed
	}
	rebuilt := 0
	// What the server's cargo said in its last build: the output to show, without the lines of the
	// queue worker and Vite in between (the worker's build fails with the same errors).
	var said []string
	if begin >= 0 && start >= 0 {
		said = lines[begin+1 : start]
	}
	for _, line := range lines[start+1:] {
		line, ok := strings.CutPrefix(strings.TrimLeft(line, " \t"), "[server]")
		if !ok {
			continue
		}
		line = strings.TrimPrefix(line, " ")
		if !strings.Contains(line, "[nodemon]") && !strings.Contains(line, "Blocking waiting for file lock") {
			said = append(said, line)
		}
		switch m := cargoCompiles.FindStringSubmatch(line); {
		case m != nil:
			rebuilt++
			phase, detail = PhaseCompiling, m[1]
		case strings.Contains(line, "[nodemon] starting") || strings.Contains(line, "[nodemon] restarting"):
			rebuilt, said = 0, nil
			phase, detail = PhaseCompiling, ""
		case cargoError.MatchString(strings.TrimSpace(line)) || strings.Contains(line, "[nodemon] app crashed"):
			phase, detail = PhaseBuildFailed, ""
		case cargoDone.MatchString(line) || strings.Contains(line, "Server running"):
			phase, detail = "", ""
		}
	}
	switch phase {
	case PhaseBuildFailed:
		return phase, "", 0, lastLines(said, 60), false
	case PhaseCompiling:
		return phase, detail, rebuilt, lastLines(said, 12), false
	}
	return "", "", 0, "", false
}
