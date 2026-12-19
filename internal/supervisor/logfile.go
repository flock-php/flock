package supervisor

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The bounds of a Flock-managed log file (the maintainer's spec on issue #285): a log is
// rotated when it reaches maxLogSize, and rotated files are deleted once they are older than
// logRetention. They are variables so tests can shrink them.
var (
	maxLogSize = int64(100 << 20) // 100 MB
	// logRetention is how long rotated log files are kept.
	logRetention = 30 * 24 * time.Hour
	// logCheckInterval is how often a running process's log is checked against maxLogSize.
	logCheckInterval = time.Minute
)

func openLog(path string) (io.WriteCloser, error) {
	if path == "" {
		return nopCloser{io.Discard}, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// watchLog keeps the log at path bounded while a process writes to it: every
// logCheckInterval the file is rotated (copied aside and truncated in place, the logrotate
// copytruncate the process writing through an append-mode handle tolerates) once it reaches
// maxLogSize, and rotated files older than logRetention are deleted. A process that manages
// its own logs (managed, the catalog's managed_logs) is left alone. The returned function
// stops the watcher; call it when the process exits.
//
// The writer itself stays a plain *os.File on purpose: exec.Cmd treats any other writer as a
// pipe, and Wait then hangs on grandchildren that inherited the pipe.
func watchLog(path string, managed bool) (stop func()) {
	if path == "" || managed {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		deleteOutdatedLogs(path)
		tick := time.NewTicker(logCheckInterval)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if info, err := os.Stat(path); err == nil && info.Size() >= maxLogSize {
					_ = rotateLogFile(path)
				}
			}
		}
	}()
	return func() { close(done) }
}

// rotateLogFile copies the log at path to a timestamped rotated file and truncates the log in
// place, so the process holding it open in append mode keeps writing to the same file, now
// empty. A few bytes written between the copy and the truncate can be lost; that is the usual
// copytruncate trade-off, and the alternative (renaming) would leave the process writing to
// the renamed file forever.
func rotateLogFile(path string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	rotated := path + "." + time.Now().Format("20060102-150405.000000000")
	out, err := os.OpenFile(rotated, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(rotated)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(rotated)
		return closeErr
	}
	if err := os.Truncate(path, 0); err != nil {
		return err
	}
	deleteOutdatedLogs(path)
	return nil
}

// deleteOutdatedLogs removes the rotated copies of the log at path (path.<timestamp>) whose
// modification time is older than logRetention. The log file itself is never removed.
func deleteOutdatedLogs(path string) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return
	}
	prefix := filepath.Base(path) + "."
	cutoff := time.Now().Add(-logRetention)
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(filepath.Dir(path), e.Name()))
		}
	}
}
