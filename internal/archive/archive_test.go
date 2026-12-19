package archive

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type entry struct {
	name, link string
	kind       byte
}

// tarball writes a .tar.gz of entries: a link for one with a link, else a file holding "data".
func tarball(t *testing.T, entries []entry) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "a.tar.gz")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 4}
		if e.link != "" {
			h.Typeflag, h.Linkname, h.Size = e.kind, e.link, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.link == "" {
			if _, err := tw.Write([]byte("data")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []interface{ Close() error }{tw, gz, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

func TestExtractKeepsLinksInside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("making a symlink needs a privilege on Windows")
	}
	sym, hard := byte(tar.TypeSymlink), byte(tar.TypeLink)
	for name, entries := range map[string][]entry{
		// A link to the folder itself, a second through it that climbs out, and a file through that.
		"chained links":        {{"s", ".", sym}, {"s/t", "../victim", sym}, {name: "t/evil"}},
		"file through a link":  {{"d", "../victim", sym}, {name: "d/evil"}},
		"link out by ..":       {{"d", "../victim", sym}},
		"link out after name":  {{"a/s", ".", sym}, {"x", "a/s/../../victim", sym}},
		"absolute link":        {{"d", "/etc", sym}},
		"file over a link":     {{"keep", "sub/keep", sym}, {name: "keep"}},
		"hard link via a link": {{"s", ".", sym}, {"h", "s/t", hard}},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			victim, dir := filepath.Join(base, "victim"), filepath.Join(base, "out")
			for _, d := range []string{victim, dir} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			err := Extract(tarball(t, entries), dir)
			if err == nil || !strings.Contains(err.Error(), "link") {
				t.Fatalf("expected the archive to be refused for its link, got %v", err)
			}
			if left, _ := os.ReadDir(victim); len(left) != 0 {
				t.Fatalf("the archive wrote outside its folder: %v", left)
			}
		})
	}
}

func TestUnpackedEntryLimit(t *testing.T) {
	u := new(unpacked)
	for range maxEntries {
		if err := u.entry(); err != nil {
			t.Fatalf("entry %d of %d refused: %v", u.entries, maxEntries, err)
		}
	}
	if err := u.entry(); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Fatalf("expected the entry past the limit to be refused, got %v", err)
	}
}

func TestWriteFileStopsAtTheTotalLimit(t *testing.T) {
	target := filepath.Join(t.TempDir(), "f")
	// Two bytes left of the total: a two-byte file fits exactly, a longer one does not,
	// and the count carries across files.
	u := &unpacked{bytes: maxBytes - 2}
	if err := writeFile(target, strings.NewReader("ab"), 0o644, u); err != nil {
		t.Fatalf("a file landing exactly on the limit was refused: %v", err)
	}
	if u.bytes != maxBytes {
		t.Fatalf("counted %d bytes, want %d", u.bytes, maxBytes)
	}
	if err := writeFile(target, strings.NewReader("c"), 0o644, u); err == nil ||
		!strings.Contains(err.Error(), "unpacks to more than") {
		t.Fatalf("expected the file past the total to be refused, got %v", err)
	}
}

func TestWriteFileCountsAcrossFiles(t *testing.T) {
	dir := t.TempDir()
	u := new(unpacked)
	for _, name := range []string{"a", "b"} {
		if err := writeFile(filepath.Join(dir, name), strings.NewReader("data"), 0o644, u); err != nil {
			t.Fatal(err)
		}
	}
	if u.bytes != 8 {
		t.Fatalf("counted %d bytes, want 8", u.bytes)
	}
}

func TestExtractLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("making a symlink needs a privilege on Windows")
	}
	// What a toolchain's archive has: a command linked to a file in another folder, a link to a
	// folder beside it, and a hard link.
	dir := filepath.Join(t.TempDir(), "out")
	err := Extract(tarball(t, []entry{
		{name: "pkg/lib/tool/cli.js"},
		{"pkg/bin/tool", "../lib/tool/cli.js", tar.TypeSymlink},
		{"pkg/lib/current", "tool", tar.TypeSymlink},
		{"pkg/lib/copy.js", "pkg/lib/tool/cli.js", tar.TypeLink},
	}), dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"bin/tool", "lib/current/cli.js", "lib/copy.js"} {
		if data, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(data) != "data" {
			t.Fatalf("%s: %q, %v (the top-level folder is dropped, the links kept)", file, data, err)
		}
	}
}
