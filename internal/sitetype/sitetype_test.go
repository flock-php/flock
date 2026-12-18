package sitetype

import (
	"slices"
	"testing"
)

// Every type is asked for a project, and none shares its key or name with another.
func TestTheRegistryIsWhole(t *testing.T) {
	keys, names := map[string]bool{}, map[string]bool{}
	for _, typ := range All() {
		if typ.Key() == "" || typ.Name() == "" || keys[typ.Key()] || names[typ.Name()] {
			t.Fatalf("type %q (%q) has no key or name of its own", typ.Key(), typ.Name())
		}
		keys[typ.Key()], names[typ.Name()] = true, true
		if !Valid(typ.Key()) || Of(typ.Key()) != typ {
			t.Fatalf("%s isn't found by its key", typ.Key())
		}
		if !slices.Contains(detectOrder, typ) {
			t.Fatalf("%s is never asked for a project", typ.Key())
		}
	}
	if len(detectOrder) != len(All()) {
		t.Fatalf("detectOrder has %d types, All %d", len(detectOrder), len(All()))
	}
	if Of("").Key() != PHP || Of("dotnet").Key() != PHP || Valid("") || Valid("dotnet") {
		t.Fatal("an unknown key isn't PHP's, or is valid")
	}
	if List() != "php, node, rust or go" {
		t.Fatalf("List = %q", List())
	}
	if Detect(t.TempDir()).Key() != PHP {
		t.Fatal("an empty folder isn't a PHP site")
	}
}
