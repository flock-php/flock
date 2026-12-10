package config

import (
	"fmt"

	"flock/internal/sitetype"
)

// Site types (see Site.Type).
const (
	TypePHP  = sitetype.PHP  // served by PHP: FastCGI or FrankenPHP (see Site.Server)
	TypeNode = sitetype.Node // a Node.js app whose dev server Flock runs
	TypeRust = sitetype.Rust // a Laravel for Rust app whose dev processes (`laravel dev`) Flock runs
	TypeGo   = sitetype.Go   // a Laravel for Go app, run the same way
)

// Types are the site types, as they are named in messages: "php, node, rust or go".
var Types = sitetype.List()

// DevServer reports whether the site is served by a dev server Flock runs (a Node.js, Rust or Go
// app), rather than by PHP.
func (s Site) DevServer() bool {
	_, ok := sitetype.Dev(s.Kind())
	return ok
}

// Kind is the site's type, TypePHP for sites stored before types existed.
func (s Site) Kind() string {
	if s.Type == "" {
		return TypePHP
	}
	return s.Type
}

// TypeName is how a site type is shown: "PHP", "Node.js", "Rust", "Go".
func TypeName(t string) string { return sitetype.Of(t).Name() }

// SetType makes site a site of type t. The site becomes linked so the setting can be stored; the
// caller saves it with Upsert. A PHP site's settings (server, document root) are kept for
// switching back.
func (c *Config) SetType(site *Site, t string) error {
	if !sitetype.Valid(t) {
		return fmt.Errorf("unknown site type %q (%s)", t, Types)
	}
	if site.IsWorktree() {
		return fmt.Errorf("%s is a git worktree of %s and uses its type — change it on %s", site.Name, site.Parent, site.Parent)
	}
	site.Type, site.Parked = t, false
	return nil
}

// DetectType tells what the project in dir is: TypeRust for a Laravel for Rust app and TypeGo for
// a Laravel for Go app, TypeNode for a Node.js app (a package.json with a dev script, and nothing
// of PHP's), else TypePHP (see sitetype.Detect).
func DetectType(dir string) string { return sitetype.Detect(dir).Key() }
