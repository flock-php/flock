package cli

import (
	"os"

	"flock/internal/paths"
)

// Flock is off while paths.Stopped exists: the user stopped it (`flock stop`, the apps' switch
// or Quit), and it stays stopped over a login or a restart of the computer until `flock start`.

// isStopped reports whether the user turned Flock off.
func isStopped(root string) bool {
	_, err := os.Stat(paths.Stopped(root))
	return err == nil
}

// markStopped records that the user turned Flock off.
func markStopped(root string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	return os.WriteFile(paths.Stopped(root), nil, 0o600)
}

// clearStopped records that Flock is on again.
func clearStopped(root string) error {
	if err := os.Remove(paths.Stopped(root)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
