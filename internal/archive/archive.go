// Package archive unpacks the .zip and .tar.gz files the installers download.
package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// IsArchive reports whether file is a .zip, .tar.gz or .tgz, by name.
func IsArchive(file string) bool {
	base := strings.ToLower(filepath.Base(file))
	return strings.HasSuffix(base, ".zip") || strings.HasSuffix(base, ".tar.gz") || strings.HasSuffix(base, ".tgz")
}

// Extract unpacks a .zip, .tar.gz or .tgz into dir and drops the archive's single top-level
// directory when it has one. Entries that would leave dir are refused.
func Extract(file, dir string) error {
	base := strings.ToLower(filepath.Base(file))
	var err error
	switch {
	case strings.HasSuffix(base, ".zip"):
		err = unzip(file, dir)
	case strings.HasSuffix(base, ".tar.gz"), strings.HasSuffix(base, ".tgz"):
		err = untar(file, dir)
	default:
		return fmt.Errorf("%s is not a .zip or .tar.gz", filepath.Base(file))
	}
	if err != nil {
		return fmt.Errorf("unpack %s: %w", filepath.Base(file), err)
	}
	return Flatten(dir)
}

// Flatten moves the contents of dir's only entry up when that is a directory.
func Flatten(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return err
	}
	inner := filepath.Join(dir, entries[0].Name())
	tmp := dir + ".flatten"
	if err := os.Rename(inner, tmp); err != nil {
		return err
	}
	if err := os.Remove(dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// safeJoin joins an archive entry's name to dir, refusing names that leave it.
func safeJoin(dir, name string) (string, error) {
	target := filepath.Join(dir, filepath.FromSlash(name))
	if target != dir && !strings.HasPrefix(target, dir+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q leaves the target directory", name)
	}
	return target, nil
}

// throughLink refuses a target below dir that is reached through a link an earlier entry made, or
// that is such a link itself: what is written there would land wherever the link points, which
// safeJoin, reading names only, can't tell. name is the entry's, for the message.
func throughLink(dir, target, name string) error {
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return err
	}
	at := dir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive entry %q is written through a link", name)
		}
	}
	return nil
}

// linkTarget refuses a link whose target leaves the archive. The link's own folder is no link (see
// throughLink), so leading ".." are read as they are written; a ".." after a name could step out
// of a linked folder to anywhere, so there is none.
func linkTarget(dir, name, linkname string) error {
	if filepath.IsAbs(linkname) || path.IsAbs(linkname) {
		return fmt.Errorf("archive entry %q links outside the archive", name)
	}
	named := false
	for _, part := range strings.Split(linkname, "/") {
		switch {
		case part == "..":
			if named {
				return fmt.Errorf("archive entry %q links outside the archive", name)
			}
		case part != "" && part != ".":
			named = true
		}
	}
	if _, err := safeJoin(dir, path.Join(path.Dir(name), linkname)); err != nil {
		return fmt.Errorf("archive entry %q links outside the archive", name)
	}
	return nil
}

func untar(file, dir string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target, err := safeJoin(dir, h.Name)
		if err != nil {
			return err
		}
		if err := throughLink(dir, target, h.Name); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			err = writeFile(target, tr, os.FileMode(h.Mode).Perm()|0o600)
		case tar.TypeSymlink:
			if err = linkTarget(dir, h.Name, h.Linkname); err != nil {
				return err
			}
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = os.Symlink(h.Linkname, target)
			}
		case tar.TypeLink:
			var src string
			if src, err = safeJoin(dir, h.Linkname); err == nil {
				if err = throughLink(dir, src, h.Name); err == nil {
					if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
						err = os.Link(src, target)
					}
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

func unzip(file, dir string) error {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, f := range zr.File {
		target, err := safeJoin(dir, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm() | 0o600
		if mode&0o111 == 0 && strings.HasSuffix(strings.ToLower(f.Name), ".exe") {
			mode |= 0o755
		}
		err = writeFile(target, rc, mode)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeFile(target string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
