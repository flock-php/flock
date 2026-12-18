package sitetype

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

// nodeCommand runs the project's dev script; npm passes what follows -- to it.
const nodeCommand = "npm run dev -- --port "

// nextDev matches a dev script that runs Next.js's dev server.
var nextDev = regexp.MustCompile(`(^|[\s;&|(])next\s+dev\b`)

func (nodeType) App() string  { return "Node.js app" }
func (nodeType) Runs() string { return "npm run dev" }

// Requires is nothing: the Node.js version a site uses is the daemon's to pick and install.
func (nodeType) Requires() []Requirement { return nil }

// Command is the project's dev script, told its port. Its Node.js version is the one the shims
// on PATH pick.
func (nodeType) Command(run Run) Command {
	shell := nodeCommand + strconv.Itoa(run.Port)
	// next dev listens on every interface unless told otherwise: past the web server's local-only
	// guard and a share's protections, to the whole network.
	if nextDev.MatchString(DevScript(run.Dir)) {
		shell += " --hostname 127.0.0.1"
	}
	return Command{Shell: shell, PortEnv: true}
}

// Problem is a package.json without a dev script.
func (nodeType) Problem(run Run) string {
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
