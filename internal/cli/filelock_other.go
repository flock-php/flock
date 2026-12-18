//go:build !unix

package cli

import "io"

// FileLock: Windows has no flock(1) for scripts to call.
func FileLock(_ []string, _, _ io.Writer) (status int, ok bool) { return 0, false }
