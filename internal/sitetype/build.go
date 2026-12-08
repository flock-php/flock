package sitetype

import (
	"regexp"
	"strings"
)

// What a starting dev server waits for, when it isn't just the server coming up (see Progress).
const (
	PhaseInstalling  = "installing"   // Flock installs what the app needs
	PhaseCompiling   = "compiling"    // the app is being compiled
	PhaseBuildFailed = "build-failed" // a build failed and waits for the code to change
)

// Progress is what the build of a starting dev server is doing (see Builder).
type Progress struct {
	Phase  string // PhaseCompiling, PhaseBuildFailed, or "" when the build is done and the server is coming up
	Detail string // what is being compiled
	Count  int    // how many crates or packages were compiled
	Total  int    // how many the app is made of, 0 when that isn't known
	Output string // the output's last lines
}

// The lines a compiled app's shell prints into the dev server's log: where a run's build begins,
// and where its laravel dev does. goShell has more (see goBuild).
const (
	BuildMarker = "Flock: building the app"
	StartMarker = "Flock: starting the dev server"
)

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// lastLines is the last n lines that say something, none longer than fits the page.
func lastLines(lines []string, n int) string {
	var out []string
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		line := strings.TrimRight(lines[i], " \t")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "Flock: ") {
			continue
		}
		if len(line) > 240 {
			line = line[:240] + "…"
		}
		out = append(out, line)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return strings.Join(out, "\n")
}
