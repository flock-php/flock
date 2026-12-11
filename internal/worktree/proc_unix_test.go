//go:build !windows

package worktree

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A setup that is cancelled (its worktree went) stops what its commands started too: npm run build
// runs Vite, which runs its plugins' own commands, and those wrote into the removed worktree.
func TestCancellingASetupStopsWhatItsCommandsStarted(t *testing.T) {
	// The descendant holds the FIFO alive open (as does its sleep), then writes a file 3 seconds
	// later. The FIFO's reader gets EOF once all of them have exited, reaped or not.
	const line = `sh -c 'exec 3>alive; sleep 3; touch late' & wait`
	for name, run := range map[string]func(context.Context, Job, io.Writer) error{
		"command": func(ctx context.Context, j Job, log io.Writer) error {
			return j.run(ctx, log, "/bin/sh", "-c", line)
		},
		"hook": func(ctx context.Context, j Job, log io.Writer) error {
			return j.RunHooks(ctx, log, "after_create", []string{line})
		},
	} {
		t.Run(name, func(t *testing.T) {
			wt := t.TempDir()
			alive := filepath.Join(wt, "alive")
			if err := syscall.Mkfifo(alive, 0o600); err != nil {
				t.Fatal(err)
			}
			opened, exited := make(chan struct{}), make(chan struct{})
			go func() {
				f, err := os.Open(alive) // blocks until the descendant opens it
				close(opened)
				if err == nil {
					_, _ = io.Copy(io.Discard, f) // until every process holding it has exited
					f.Close()
				}
				close(exited)
			}()

			log, err := os.Create(filepath.Join(t.TempDir(), "setup.log")) // as the manager logs
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- run(ctx, Job{Path: wt}, log) }()

			select {
			case <-opened:
			case <-time.After(5 * time.Second):
				t.Fatal("the descendant never started")
			}
			cancel()
			if err := <-done; err == nil {
				t.Fatal("a cancelled command succeeded")
			}
			select {
			case <-exited:
			case <-time.After(time.Second):
				t.Fatal("a process the cancelled command started is still running")
			}
			if _, err := os.Stat(filepath.Join(wt, "late")); err == nil {
				t.Error("a process the cancelled command started wrote into the worktree")
			}
		})
	}
}
