package daemon

import (
	"context"
	"sync"
	"time"

	"flock/internal/rust"
)

// laravelCLI is the daemon keeping the Laravel CLI installed and current: it comes with Flock, as
// Composer does, so `laravel new` works before there is a site, and follows the manifest's newest.
type laravelCLI struct {
	mu      sync.Mutex
	running bool
	// failures counts the installs that failed in a row, and retry is the timer of the next try:
	// a download that fails (no network at start) is tried again, at longer and longer intervals.
	failures int
	retry    *time.Timer
}

// laravelRetry is how long after its n-th failure in a row the install is tried again: a minute,
// doubling up to an hour.
func laravelRetry(n int) time.Duration {
	return min(time.Minute<<min(n-1, 6), time.Hour)
}

// ensureLaravelCLI installs the newest Laravel CLI the channel has, unless it is installed. It
// doesn't block on the download. It runs at start, after every manifest fetch that changed
// something, and again a while after an install that failed. The Rust toolchain isn't installed here: it is big, and comes when it is first needed.
func (d *daemon) ensureLaravelCLI() {
	if d.binaries == nil {
		return
	}
	latest, ok := rust.Latest(d.binaries.Manifest(), rust.CLI)
	if !ok || latest.Version == rust.Installed(d.root, rust.CLI) {
		return
	}
	l := &d.laravel
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running {
		return
	}
	if l.retry != nil {
		l.retry.Stop()
		l.retry = nil
	}
	l.running = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		installed, err := (&rust.Installer{Root: d.root, Catalog: d.binaries}).Install(ctx, rust.CLI)
		l.mu.Lock()
		l.running = false
		if err != nil {
			l.failures++
			l.retry = time.AfterFunc(laravelRetry(l.failures), d.ensureLaravelCLI)
		} else {
			l.failures = 0
		}
		l.mu.Unlock()
		if err == nil {
			// A Rust site waiting for it loses its problem.
			_ = d.reload()
			// A manifest that changed meanwhile was passed over while this install ran. Only then:
			// an older version that couldn't be removed would otherwise be installed over and over.
			if latest, ok := rust.Latest(d.binaries.Manifest(), rust.CLI); ok && latest.Version != installed {
				d.ensureLaravelCLI()
			}
		}
	}()
}
