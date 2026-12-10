//go:build !windows

package fsutil

import "os"

func symlinkDir(target, link string) error { return os.Symlink(target, link) }
