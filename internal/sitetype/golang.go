package sitetype

import (
	"os"
	"path/filepath"
	"strings"

	"flock/internal/golang"
)

// goType is a Laravel for Go app.
type goType struct{ laravelApp }

func (goType) Key() string  { return Go }
func (goType) Name() string { return "Go" }

// laravelGoModule is the module a Laravel for Go app requires.
const laravelGoModule = "go.laravel.com"

// Detect reports whether the project in dir is a Laravel for Go app: its go.mod requires
// go.laravel.com itself, in a require line or block. An indirect requirement (another module's)
// and the name in a replace or exclude don't count.
func (goType) Detect(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	block := false
	for _, line := range strings.Split(string(data), "\n") {
		line, comment, _ := strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
			continue
		case block && fields[0] == ")":
			block = false
			continue
		case block:
		case fields[0] == "require(" || (fields[0] == "require" && len(fields) > 1 && fields[1] == "("):
			block = true
			continue
		case fields[0] == "require":
			fields = fields[1:]
		default:
			continue
		}
		if len(fields) > 0 && strings.Trim(fields[0], "\"`") == laravelGoModule && !strings.Contains(comment, "indirect") {
			return true
		}
	}
	return false
}

func (goType) App() string { return "Laravel for Go app" }

// Requires is Go, the user's own or Flock's, and the Laravel CLI.
func (goType) Requires() []Requirement {
	return []Requirement{{Name: "Go", Package: golang.Toolchain, Has: func(root, path string) bool {
		return golang.BinDir(root) != "" || golang.UserTool(path, filepath.Join(root, "bin"), "go") != ""
	}}, laravelCLI}
}

func (t goType) Command(run Run) Command { return t.command(goShell(), run) }

// Problem is nothing: Go builds by itself.
func (goType) Problem(Run) string { return "" }

// BuildProgress is what go is doing (see goBuild).
func (goType) BuildProgress(log []byte, _ string) Progress {
	phase, detail, count, total, output := goBuild(log)
	return Progress{Phase: phase, Detail: detail, Count: count, Total: total, Output: output}
}
