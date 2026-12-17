package sitetype

import "strings"

// DevServer is a type whose app Flock runs and proxies to: a Node.js, Rust or Go app. The daemon
// starts the dev server on the site's first request, on a port it picks, and puts it to sleep
// when nothing uses it; the type says what to run and what it takes.
type DevServer interface {
	Type
	// App is what an app of the type is called: "Node.js app", "Laravel for Go app".
	App() string
	// Runs names the dev server's command, without its arguments, for the project in dir.
	Runs(dir string) string
	// Requires is what has to be installed for the dev server to start, none for a type that
	// needs nothing of Flock's. The daemon installs what is missing (`flock <key> install` tries
	// again).
	Requires() []Requirement
	// Command is what runs the dev server.
	Command(run Run) Command
	// Problem is what keeps the dev server from starting though all it requires is installed, ""
	// when nothing does.
	Problem(run Run) string
	// ExitHint is the likely reason a dev server that exited did, read from the project, "" when
	// there is none to see.
	ExitHint(dir string) string
}

// Builder is a dev server whose app is compiled before it answers (Rust, Go): the page shown
// while it starts says how far the build is.
type Builder interface {
	// BuildProgress reads what the build is doing from the end of the dev server's log. dir is the
	// project's folder.
	BuildProgress(log []byte, dir string) Progress
}

// Run is a site's dev server as the daemon is about to run it.
type Run struct {
	Name       string // the site's
	Dir        string // the project's folder
	Port       int    // the loopback port the server is to listen on
	Origin     string // the URL the site is served at
	SearchPath string // PATH the daemon gives the project's commands
}

// Command is what runs a dev server.
type Command struct {
	// Shell is the command line the supervisor runs, in the project's folder.
	Shell string
	// Display is the command as the user is shown it, when that isn't Shell (a build Flock puts
	// before it is left out).
	Display string
	// Env is the type's own environment, added to what every dev server gets.
	Env []string
	// PortEnv is whether the server is told its port in PORT too.
	PortEnv bool
}

// Shown is the command as the user is shown it.
func (c Command) Shown() string {
	if c.Display != "" {
		return c.Display
	}
	return c.Shell
}

// Requirement is something a dev server needs installed: a toolchain, a CLI.
type Requirement struct {
	Name    string // as it is named in messages: "Rust", "the Laravel CLI"
	Package string // its package in the binaries manifest
	// Has reports whether it is there: Flock's (under root), or the user's own on path.
	Has func(root, path string) bool
}

// Dev is the type with a key as a dev server, false when its sites have none (PHP).
func Dev(key string) (DevServer, bool) {
	dev, ok := Of(key).(DevServer)
	return dev, ok
}

// Process is the name of the dev server of a site of a type, and of its log: node-<site>,
// rust-<site>, go-<site>.
func Process(t Type, site string) string { return t.Key() + "-" + site }

// SetsAppURL reports whether a site of the type with a key is given its address by Flock (APP_URL
// in its dev server's environment), whatever its .env says.
func SetsAppURL(key string) bool {
	dev, ok := Dev(key)
	if !ok {
		return false
	}
	for _, kv := range dev.Command(Run{}).Env {
		if strings.HasPrefix(kv, "APP_URL=") {
			return true
		}
	}
	return false
}
