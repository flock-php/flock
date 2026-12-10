package fsutil

import (
	"errors"
	"os"
	"path/filepath"
)

// LinkDir makes link point at the folder target, replacing what it pointed at before: a symbolic
// link, on Windows a directory junction. It does nothing when link is there already.
func LinkDir(target, link string) error {
	if dest, err := os.Readlink(link); err == nil && filepath.Clean(dest) == filepath.Clean(target) {
		return nil
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return symlinkDir(target, link)
}
