package apps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"flock/internal/rust"
	"flock/internal/sitetype"
	"flock/internal/worktree"
)

// laravel is a Laravel app, made by the Laravel CLI Flock brings (`laravel new`): Laravel for PHP,
// for Rust or for Go, by the flag the CLI is told which with.
type laravel struct {
	key, name string
	flag      string // --php, --rust or --go
}

func (l laravel) Key() string  { return l.key }
func (l laravel) Name() string { return l.name }

func (l laravel) SiteType() string {
	switch l.flag {
	case "--rust":
		return sitetype.Rust
	case "--go":
		return sitetype.Go
	}
	return sitetype.PHP
}

// Create runs `laravel new <folder>` in the parent folder. Without a terminal the CLI asks nothing
// and takes its defaults: no starter kit, SQLite, and the frontend installed and built. A Rust or
// Go toolchain that isn't installed yet is one of its steps, through Flock on PATH.
func (l laravel) Create(ctx context.Context, job Job) error {
	bin := rust.Binary(job.Root, rust.CLITool)
	if bin == "" {
		return fmt.Errorf("%w: the Laravel CLI isn't installed: run `flock rust install`", ErrInvalid)
	}
	// Until the CLI has something to show for it, it gets what the app needs: named when that is a
	// toolchain's download, which takes minutes.
	if missing := Downloads(l, job.Root, os.Getenv("PATH")); len(missing) > 0 {
		job.step("downloading " + strings.Join(missing, " and "))
	} else {
		job.step(StepLaravel)
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "new", filepath.Base(job.Dir), l.flag)
	cmd.Dir = filepath.Dir(job.Dir)
	cmd.Env = job.env()
	cmd.Stdout = io.MultiWriter(&out, job.log())
	cmd.Stderr = cmd.Stdout
	watched := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(watched)
		watchProject(job, stop)
	}()
	err := cmd.Run()
	close(stop)
	<-watched
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("laravel new failed: %w%s", err, lastLines(out.String(), 5))
	}
	if info, err := os.Stat(job.Dir); err != nil || !info.IsDir() {
		return fmt.Errorf("laravel new didn't make %s%s", job.Dir, lastLines(out.String(), 5))
	}
	return appURL(job)
}

// projectMarks are what `laravel new` leaves in the project as it goes, and the step each one's
// appearance starts. Without a terminal the CLI says nothing until it is done, so its steps are
// read from the project: whichever appeared last is the step it is at.
var projectMarks = []struct{ path, step string }{
	{"", StepProject},
	{"vendor", StepComposer},
	{"node_modules", StepJS},
	{"target", StepCompile},
	{filepath.Join("public", "build"), StepAssets},
}

// watchInterval is how often the project is looked at for the CLI's next step.
const watchInterval = 300 * time.Millisecond

// watchProject names the CLI's steps as their marks appear in the project (see projectMarks),
// until stop is closed.
func watchProject(job Job, stop <-chan struct{}) {
	seen := make([]bool, len(projectMarks))
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		// Several that appeared at once: the last of the list is the furthest.
		step := ""
		for i, mark := range projectMarks {
			if seen[i] {
				continue
			}
			if _, err := os.Stat(filepath.Join(job.Dir, mark.path)); err == nil {
				seen[i], step = true, mark.step
			}
		}
		if step != "" {
			job.step(step)
		}
	}
}

// appURL writes the site's address to the new app's .env, where the CLI put its own default
// (http://localhost:8000). A project without a .env is left without one.
func appURL(job Job) error {
	path := filepath.Join(job.Dir, ".env")
	env, err := worktree.ReadDotenv(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	env.Set("APP_URL", job.Origin)
	return env.Write(path)
}

// env is the environment with BinDirs first on PATH.
func (j Job) env() []string {
	path := strings.Join(append(append([]string{}, j.BinDirs...), os.Getenv("PATH")), string(os.PathListSeparator))
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !strings.EqualFold(name, "PATH") {
			env = append(env, kv)
		}
	}
	return append(env, "PATH="+path)
}

// lastLines are the last n lines a command printed, as the end of an error message: "" when it
// printed nothing.
func lastLines(out string, n int) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out, "\r\n", "\n")), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return ""
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return ":\n" + strings.Join(lines, "\n")
}
