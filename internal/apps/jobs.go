package apps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// States of a creation.
const (
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// ErrBusy is returned for a creation whose site is being created already.
var ErrBusy = errors.New("this app is being created already")

// Status is a creation, as the API reports it.
type Status struct {
	Name     string `json:"name"` // the site's
	Path     string `json:"path"` // the project's folder
	Template string `json:"template"`
	State    string `json:"state"`
	Step     string `json:"step,omitempty"`   // what a running creation does now (see the Step constants)
	Error    string `json:"error,omitempty"`  // why it failed
	Output   string `json:"output,omitempty"` // the end of what the template's commands printed
	// Database is the name of the service the app's database was created in, Configured the file
	// its settings were written to; both "" for an app without one.
	Database   string `json:"database,omitempty"`
	Configured string `json:"configured,omitempty"`
}

// Jobs runs creations in the background, one per site name, and keeps the finished ones (with
// their state) for a while, so whoever asked can still read how they ended.
type Jobs struct {
	mu   sync.Mutex
	jobs map[string]*running
}

type running struct {
	status   Status
	out      tail
	cancel   context.CancelFunc
	finished time.Time
}

// kept is how long a finished creation can still be asked about.
const kept = time.Hour

// NewJobs is an empty set of creations.
func NewJobs() *Jobs { return &Jobs{jobs: map[string]*running{}} }

// Start checks the request (see Prepare) and runs it in the background: the status it returns is
// of a creation that runs. What is wrong with the request is returned right away, and nothing runs.
// The request's Step and Log are the job's own.
func (j *Jobs) Start(req CreateRequest) (Status, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for name, job := range j.jobs {
		if job.status.State != StateRunning && time.Since(job.finished) > kept {
			delete(j.jobs, name)
		}
	}

	job := &running{}
	req.Log = &job.out
	req.Step = func(step string) {
		j.mu.Lock()
		job.status.Step = step
		j.mu.Unlock()
	}
	// A creation that runs for the name is found before Prepare, which would only say that the
	// folder exists once its template has made it.
	if name, err := ValidateName(req.Name); err == nil {
		if old, ok := j.jobs[name]; ok && old.status.State == StateRunning {
			return Status{}, fmt.Errorf("%w: %s", ErrBusy, old.status.Path)
		}
	}
	plan, err := Prepare(context.Background(), req)
	if err != nil {
		return Status{}, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	job.cancel = cancel
	job.status = Status{Name: plan.Site.Name, Path: plan.Site.Path, Template: plan.Template.Key(), State: StateRunning}
	j.jobs[plan.Site.Name] = job
	started := job.status

	go func() {
		defer cancel()
		res, err := plan.Run(ctx)
		j.mu.Lock()
		defer j.mu.Unlock()
		job.finished = time.Now()
		job.status.Step = ""
		switch {
		case err == nil:
			job.status.State = StateDone
			job.status.Database, job.status.Configured = res.Database.Name, res.Configured
		case ctx.Err() != nil:
			job.status.State, job.status.Error = StateFailed, "cancelled"
		default:
			job.status.State, job.status.Error = StateFailed, err.Error()
		}
	}()
	return started, nil
}

// Status is the creation of the site with a name, false when there is none to tell of.
func (j *Jobs) Status(name string) (Status, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.jobs[name]
	if !ok {
		return Status{}, false
	}
	st := job.status
	st.Output = job.out.String()
	return st, true
}

// Cancel stops the creation of the site with a name, which then fails as cancelled and removes
// what it made. It reports whether one was running.
func (j *Jobs) Cancel(name string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.jobs[name]
	if !ok || job.status.State != StateRunning {
		return false
	}
	job.cancel()
	return true
}

// tail keeps the end of what is written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

// tailSize is how much of a creation's output is kept.
const tailSize = 4 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailSize {
		t.buf = t.buf[len(t.buf)-tailSize:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
