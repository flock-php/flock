package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// States of a setup.
const (
	Queued  = "queued"
	Running = "running"
	Ready   = "ready"
	Failed  = "failed"
)

// Status is a worktree's setup, as the API reports it.
type Status struct {
	State string `json:"state"`
	Step  string `json:"step,omitempty"`  // what a running setup does now (see the Step constants)
	Error string `json:"error,omitempty"` // why it failed
	Log   string `json:"log"`             // name for /v1/logs/services/{name}
	// DBMode is the database mode asked for ("": flock.yml's); Database the worktree's own
	// database, "" when it uses the site's.
	DBMode   string `json:"db_mode,omitempty"`
	Database string `json:"database,omitempty"`
}

// LogName is the log of a worktree's setup, for `flock logs`: by the name it is served under.
func LogName(site string) string { return "worktree-" + site }

// maxRunning is how many setups run at once: each may run composer and npm installs.
const maxRunning = 2

// Manager runs the worktrees' setups, one per worktree: a setup asked for again while one runs
// joins it. Finished ones are kept (with their state) until Forget.
type Manager struct {
	root  string
	slots chan struct{}

	mu   sync.Mutex
	jobs map[string]*job
}

type job struct {
	Status
	cancel context.CancelFunc
	done   chan struct{}
}

// NewManager creates a manager writing the setups' logs to <root>/log.
func NewManager(root string) *Manager {
	return &Manager{root: root, slots: make(chan struct{}, maxRunning), jobs: map[string]*job{}}
}

// LogPath is where a setup logs.
func (m *Manager) LogPath(site string) string {
	return filepath.Join(m.root, "log", LogName(site)+".log")
}

// RemoveLog removes the log of the worktree served as site, once it is gone: Forget it first, so
// its setup doesn't write to the log any more. A log that a setup (another worktree's, served under
// that name now) writes to is kept.
func (m *Manager) RemoveLog(site string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.removeLog(site)
}

// RemoveLogsExcept removes the logs of the worktrees not served under one of sites: those left
// by worktrees that went while Flock didn't forget them (before it removed logs, or while it was
// stopped). Like RemoveLog, it keeps the logs setups write to.
func (m *Manager) RemoveLogsExcept(sites map[string]bool) error {
	entries, err := os.ReadDir(filepath.Join(m.root, "log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".log")
		site, isWorktree := strings.CutPrefix(name, LogName(""))
		if !ok || !isWorktree || e.IsDir() || sites[site] {
			continue
		}
		if err := m.RemoveLog(site); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeLog removes the log of site unless a setup logs to it. The caller holds m.mu: a setup
// that starts later is added to m.jobs before it creates its log, so it creates it anew.
func (m *Manager) removeLog(site string) error {
	for _, j := range m.jobs {
		if j.Log == LogName(site) {
			return nil
		}
	}
	if err := os.Remove(m.LogPath(site)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Start runs setup for the worktree at path (served as site) unless it is queued or running
// already, and reports the setup's status. setup gets the log and reports each step; finished is
// called with its outcome once it ends (not when it was cancelled).
func (m *Manager) Start(path, site string, setup func(ctx context.Context, log io.Writer, step func(string)) error, finished func(error)) Status {
	path = filepath.Clean(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[path]; ok && (j.State == Queued || j.State == Running) {
		return j.Status
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{Status: Status{State: Queued, Log: LogName(site)}, cancel: cancel, done: make(chan struct{})}
	m.jobs[path] = j
	go m.run(ctx, j, site, setup, finished)
	return j.Status
}

func (m *Manager) run(ctx context.Context, j *job, site string, setup func(context.Context, io.Writer, func(string)) error, finished func(error)) {
	defer close(j.done)
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	case <-ctx.Done():
		return
	}
	// The log starts over before the setup counts as running, so a follower never reads the last one.
	err := os.MkdirAll(filepath.Join(m.root, "log"), 0o755)
	var log *os.File
	if err == nil {
		log, err = os.Create(m.LogPath(site))
	}
	m.update(j, func(j *job) { j.State = Running })
	if err == nil {
		defer log.Close()
		fmt.Fprintf(log, "[flock] %s setting up %s\n", time.Now().Format(time.RFC3339), site)
		err = setup(ctx, log, func(step string) { m.update(j, func(j *job) { j.Step = step }) })
		if err == nil {
			fmt.Fprintln(log, "[flock] ready")
		} else {
			fmt.Fprintf(log, "[flock] failed: %v\n", err)
		}
	}
	if ctx.Err() != nil {
		return
	}
	m.update(j, func(j *job) {
		j.Step = ""
		if err != nil {
			j.State, j.Error = Failed, err.Error()
		} else {
			j.State = Ready
		}
	})
	if finished != nil {
		finished(err)
	}
}

func (m *Manager) update(j *job, f func(*job)) {
	m.mu.Lock()
	f(j)
	m.mu.Unlock()
}

// Get returns the status of the worktree's setup, nil when none ran since the daemon started.
func (m *Manager) Get(path string) *Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[filepath.Clean(path)]; ok {
		st := j.Status
		return &st
	}
	return nil
}

// Forget cancels the worktree's setup, waits for it to stop and drops its status.
func (m *Manager) Forget(path string) {
	m.mu.Lock()
	j, ok := m.jobs[filepath.Clean(path)]
	delete(m.jobs, filepath.Clean(path))
	m.mu.Unlock()
	if ok {
		j.cancel()
		<-j.done
	}
}

// Paths are the worktrees with a setup status.
func (m *Manager) Paths() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	paths := make([]string, 0, len(m.jobs))
	for p := range m.jobs {
		paths = append(paths, p)
	}
	return paths
}

// StopAll cancels every setup, for the daemon's shutdown.
func (m *Manager) StopAll() {
	for _, p := range m.Paths() {
		m.Forget(p)
	}
}
