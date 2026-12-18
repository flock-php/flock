// Package sitetype describes the types of site Flock serves: PHP sites, and the Node.js, Rust and
// Go apps whose dev server Flock runs. A type is described here once; the daemon, the CLI and the
// MCP server ask it rather than name it, so a new type is a new file here.
//
// The package holds no state and knows nothing of the config or the daemon: the config asks it
// too, so it can't import either.
package sitetype

import "strings"

// The types' keys, as the config stores them (see Type.Key).
const (
	PHP  = "php"  // served by PHP: FastCGI or FrankenPHP
	Node = "node" // a Node.js app whose dev server Flock runs
	Rust = "rust" // a Laravel for Rust app whose dev processes (`laravel dev`) Flock runs
	Go   = "go"   // a Laravel for Go app, run the same way
)

// Type is a type of site.
type Type interface {
	// Key is what the config stores for a site of the type: "go".
	Key() string
	// Name is how the type is shown: "Go".
	Name() string
	// Detect reports whether the project in dir is of the type (see Detect for the order the types
	// are asked in).
	Detect(dir string) bool
	// Share is how a site of the type is shared.
	Share() SharePlan
}

// all are the types, in the order they are named in messages. A new type is added here and in
// detectOrder.
var all = []Type{phpType{}, nodeType{}, rustType{}, goType{}}

// detectOrder is the order the types are asked in for a project. A Laravel for Rust or Go app has
// a package.json with a dev script too, so those are asked first; a PHP app's package.json (Vite's,
// in Laravel) doesn't make it a Node.js app, so PHP is asked before Node.js.
var detectOrder = []Type{rustType{}, goType{}, phpType{}, nodeType{}}

// All are the types, in the order they are named in messages.
func All() []Type { return all }

// Keys are the types' keys, in the order they are named in messages.
func Keys() []string {
	keys := make([]string, len(all))
	for i, t := range all {
		keys[i] = t.Key()
	}
	return keys
}

// List names the types in a message: "php, node, rust or go".
func List() string {
	keys := Keys()
	return strings.Join(keys[:len(keys)-1], ", ") + " or " + keys[len(keys)-1]
}

// Valid reports whether key is a type's.
func Valid(key string) bool {
	for _, t := range all {
		if t.Key() == key {
			return true
		}
	}
	return false
}

// Of is the type with a key: PHP for "" (a site stored before types existed) and for a key that
// is none's.
func Of(key string) Type {
	for _, t := range all {
		if t.Key() == key {
			return t
		}
	}
	return phpType{}
}

// Detect tells what the project in dir is: the first type that says it is its own (see
// detectOrder), and PHP when none does.
func Detect(dir string) Type {
	for _, t := range detectOrder {
		if t.Detect(dir) {
			return t
		}
	}
	return phpType{}
}
