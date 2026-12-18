package sitetype

import (
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// The lines goShell prints into the dev server's log besides BuildMarker and StartMarker:
// where a run begins, counting the packages the app is made of, and that its build failed.
const (
	goCountMarker  = "Flock: counting the packages"
	goFailedMarker = "Flock: the build failed"
)

// goShell is what Flock runs for a Go app's laravelDev: the app is built first, by a go of its
// own that names every package it compiles (laravel dev's `go run` builds without a word), after
// the packages the app is made of are counted, to measure the build against. The linked program
// is thrown away: the compiled packages are in Go's build cache, where laravel dev's builds find
// them. The lines Flock prints mark the steps in the log (see goBuild). A failed build goes on to
// laravel dev all the same: it rebuilds when the code changes.
func goShell() string {
	if runtime.GOOS == "windows" {
		// Windows' own find, not another one on PATH (Git's).
		return "echo " + goCountMarker + `& go list -deps . | "%SystemRoot%\System32\find.exe" /c /v ""` +
			"& echo " + BuildMarker + "& go build -v -o NUL . || echo " + goFailedMarker +
			"& echo " + StartMarker + "& " + laravelDev
	}
	return "echo '" + goCountMarker + "'; go list -deps . | wc -l" +
		"; echo '" + BuildMarker + "'; go build -v -o /dev/null . || echo '" + goFailedMarker + "'" +
		"; echo '" + StartMarker + "'; " + laravelDev
}

var (
	// A package as `go build -v` names it: its import path, alone on the line.
	goPackage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~/+-]*$`)
	// What go says when a build fails: a package's header, an error at a position in a file, or
	// that the program it ran ended badly.
	goErrorLine = regexp.MustCompile(`^(# \S|\S+\.go:\d+(:\d+)?: |exit status \d+$)`)
	// What go says of its own doing, which is no error.
	goNote = regexp.MustCompile(`^go: (downloading|finding|found|added|upgraded|extracting|switching|toolchain) `)
	digits = regexp.MustCompile(`^\d+$`)
)

// goError reports whether a line of go's output says that a build or a run failed.
func goError(line string) bool {
	return goErrorLine.MatchString(line) || (strings.HasPrefix(line, "go: ") && !goNote.MatchString(line))
}

// goBuild reads what a Go site's build is doing from the end of its dev server's log (see
// goShell): the phase (PhaseCompiling, PhaseBuildFailed, or "" when the build is done and
// the server is coming up), the package being compiled, how many were compiled, how many the app
// is made of (0 when that isn't known; with a warm build cache few of them are compiled), and the
// output's last lines.
//
// Flock's own build comes first. Then laravel dev's, each line with the process it is from: the
// server's are the ones that count. Its rebuild after a change to the code says nothing until it
// fails or the server runs, so a failed build stays the last word until then.
func goBuild(log []byte) (phase, detail string, count, total int, output string) {
	lines := strings.Split(ansiEscape.ReplaceAllString(strings.ReplaceAll(string(log), "\r", ""), ""), "\n")
	counting, begin, start := -1, -1, -1
	for i, line := range lines {
		switch strings.TrimSpace(line) {
		case goCountMarker:
			counting, begin, start = i, -1, -1
		case BuildMarker:
			begin, start = i, -1
		case StartMarker:
			start = i
		}
	}

	// The count: the number between its marker and the build's.
	if counting >= 0 {
		end := len(lines)
		if begin >= 0 {
			end = begin
		}
		for _, line := range lines[counting+1 : end] {
			if line = strings.TrimSpace(line); digits.MatchString(line) {
				total, _ = strconv.Atoi(line)
			} else if strings.HasPrefix(line, "go: downloading") {
				detail = "Downloading modules"
			}
		}
		if begin < 0 {
			return PhaseCompiling, detail, 0, 0, lastLines(lines[counting+1:], 12)
		}
	}

	// Flock's build: from its marker to laravel dev's, or to the end while it runs.
	failed := false
	var said []string // what the build said besides the packages' names
	if begin >= 0 {
		end := len(lines)
		if start >= 0 {
			end = start
		}
		detail = ""
		for _, line := range lines[begin+1 : end] {
			switch trimmed := strings.TrimSpace(line); {
			case trimmed == goFailedMarker:
				failed = true
			case strings.HasPrefix(trimmed, "go: downloading"):
				detail = "Downloading modules"
			case goPackage.MatchString(line):
				count, detail = count+1, line
			default:
				said = append(said, line)
			}
		}
		if start < 0 {
			return PhaseCompiling, detail, count, total, lastLines(lines[begin+1:], 12)
		}
	}

	// laravel dev: what its server last said decides. Without Flock's markers in the tail (a
	// server that has run for long), all of it is laravel dev's.
	if !failed {
		said = nil
	}
	for _, line := range lines[start+1:] {
		line, ok := strings.CutPrefix(strings.TrimLeft(line, " \t"), "[server]")
		if !ok {
			continue
		}
		line = strings.TrimPrefix(line, " ")
		switch {
		case strings.HasPrefix(line, "npm notice"):
			continue
		case strings.Contains(line, "Server running"):
			failed, said = false, nil
			continue
		case goError(line):
			// A build's errors begin with their package: what the server said before is of a run
			// that is over. A program that ended badly said why just before.
			if !failed && strings.HasPrefix(line, "# ") {
				said = nil
			}
			failed = true
		}
		said = append(said, line)
	}
	if failed {
		return PhaseBuildFailed, "", 0, 0, lastLines(said, 60)
	}
	return "", "", 0, 0, ""
}
