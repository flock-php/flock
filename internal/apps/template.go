package apps

import (
	"context"
	"fmt"
	"io"
	"strings"

	"flock/internal/rust"
	"flock/internal/sitetype"
)

// Template is something New App makes a project from. A template is described here once; the
// daemon, the CLI and the apps ask it rather than name it, so a new template is a new file here.
type Template interface {
	// Key is what the API and `flock app create --template` take: "laravel-rust".
	Key() string
	// Name is how the template is shown: "Laravel for Rust".
	Name() string
	// SiteType is the key of the type of site it makes (see package sitetype): what is asked for
	// it, a PHP version say, follows from that.
	SiteType() string
	// Create makes the project in job.Dir, which doesn't exist yet. What it leaves behind when it
	// fails is removed.
	Create(ctx context.Context, job Job) error
}

// Databased is a template whose app keeps its data in a database Flock creates for it.
type Databased interface {
	Template
	// Engines are the services it can use, the preferred first: "mysql", "mariadb".
	Engines() []string
	// UseDatabase points the project in dir at its database on the service's port, and names the
	// file it wrote, "" when the project has none to write.
	UseDatabase(dir, database string, port int) (string, error)
}

// Job is one project a template is asked to make.
type Job struct {
	Root   string // Flock's data folder
	Dir    string // the project's folder, which doesn't exist yet
	Origin string // the URL the site will be served at
	// BinDirs go first on PATH for the commands a template runs (Flock's shims).
	BinDirs []string
	// Log is told what the template does, nil for nowhere; Step the step it starts.
	Log  io.Writer
	Step func(string)
}

func (j Job) log() io.Writer {
	if j.Log == nil {
		return io.Discard
	}
	return j.Log
}

func (j Job) step(name string) {
	if j.Step != nil {
		j.Step(name)
	}
	fmt.Fprintln(j.log(), name)
}

// Downloads names what the first app of a template has Flock download before it is made, a
// toolchain that isn't installed yet ("Rust"): none for a template whose apps need nothing more.
// path is the PATH a toolchain of the user's own is looked for on.
func Downloads(t Template, root, path string) []string {
	dev, ok := sitetype.Dev(t.SiteType())
	if !ok {
		return nil
	}
	var names []string
	for _, req := range dev.Requires() {
		// The Laravel CLI comes with Flock, and is small.
		if req.Package != rust.CLI && !req.Has(root, path) {
			names = append(names, req.Name)
		}
	}
	return names
}

// all are the templates, in the order they are offered. A new template is added here.
var all = []Template{
	laravel{key: "laravel", name: "Laravel", flag: "--php"},
	laravel{key: "laravel-rust", name: "Laravel for Rust", flag: "--rust"},
	laravel{key: "laravel-go", name: "Laravel for Go", flag: "--go"},
	wordpress{},
	empty{},
}

// Default is the template made when none is named.
const Default = "laravel"

// All are the templates, in the order they are offered.
func All() []Template { return all }

// Keys are the templates' keys, in the order they are offered.
func Keys() []string {
	keys := make([]string, len(all))
	for i, t := range all {
		keys[i] = t.Key()
	}
	return keys
}

// Find is the template with a key, Default's for "".
func Find(key string) (Template, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	if key == "" {
		key = Default
	}
	for _, t := range all {
		if t.Key() == key {
			return t, nil
		}
	}
	return nil, fmt.Errorf("unknown template %q: the templates are %s", key, strings.Join(Keys(), ", "))
}
