package sitetype

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"flock/internal/jsproject"
)

// nodeType is a Node.js app: its dev server is the project's dev script.
type nodeType struct{}

func (nodeType) Key() string  { return Node }
func (nodeType) Name() string { return "Node.js" }

// Detect reports whether the project has a package.json with a dev script.
func (nodeType) Detect(dir string) bool { return DevScript(dir) != "" }

// DevScript is the dev script of the project's package.json, "" when it has none.
func DevScript(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return ""
	}
	return pkg.Scripts["dev"]
}

// nextDev matches a dev script that runs Next.js's dev server.
var nextDev = regexp.MustCompile(`(^|[\s;&|(])next\s+dev\b`)

func (nodeType) App() string            { return "Node.js app" }
func (nodeType) Runs(dir string) string { return jsproject.RunScript(dir, "dev") }

// Requires is nothing: the Node.js version a site uses is the daemon's to pick and install.
func (nodeType) Requires() []Requirement { return nil }

// Command is the project's dev script, told its port. Node.js projects use Flock's Node shims;
// Bun projects use the catalog runtime or an existing Bun on PATH.
func (nodeType) Command(run Run) Command {
	shell := jsproject.RunScript(run.Dir, "dev", "--port", strconv.Itoa(run.Port))
	// next dev listens on every interface unless told otherwise: past the web server's local-only
	// guard and a share's protections, to the whole network.
	if nextDev.MatchString(DevScript(run.Dir)) {
		shell += " --hostname 127.0.0.1"
	}
	return Command{Shell: shell, PortEnv: true}
}

// Problem reports when a Bun project cannot start because Bun isn't installed on PATH.
func (nodeType) Problem(run Run) string {
	if jsproject.Manager(run.Dir) == jsproject.Bun && !jsproject.HasExecutable("bun", run.SearchPath) {
		return "Bun isn't installed: run `flock services install bun` or put `bun` on PATH"
	}
	if DevScript(run.Dir) == "" {
		return fmt.Sprintf("%s has no dev script in package.json for Flock to run", run.Name)
	}
	return ""
}

func (nodeType) ExitHint(dir string) string { return nodeModulesHint(dir) }

// Share is the dev server: a Node.js app has no other.
func (nodeType) Share() SharePlan {
	return SharePlan{Target: ShareDevServer,
		Warning: "Visitors reach the app's dev server, so they see its error overlay and source maps when something breaks."}
}
