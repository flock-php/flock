//go:build !windows

package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func countLines(path, needle string) int {
	data, _ := os.ReadFile(path)
	return strings.Count(string(data), needle)
}

func TestRestartsCrashedProcessAndStopsIt(t *testing.T) {
	log := filepath.Join(t.TempDir(), "p.log")
	s := New()
	s.Ensure(Spec{Name: "crashy", Path: "/bin/sh", Args: []string{"-c", "echo hello; exit 1"}, LogFile: log})

	waitFor(t, func() bool { return countLines(log, "hello") >= 2 })

	st := s.Status()
	if len(st) != 1 || st[0].Restarts < 1 || !strings.Contains(st[0].LastErr, "exit status 1: hello") {
		t.Fatalf("crash not reported: %+v", st)
	}
	s.StopAll()

	if len(s.Running()) != 0 {
		t.Fatal("expected nothing running")
	}
}

func TestEnsureIsIdempotentAndRestartsOnSpecChange(t *testing.T) {
	log := filepath.Join(t.TempDir(), "p.log")
	s := New()
	defer s.StopAll()

	spec := Spec{Name: "sleeper", Path: "/bin/sh", Args: []string{"-c", "echo up; sleep 60"}, LogFile: log}
	s.Ensure(spec)
	s.Ensure(spec)
	waitFor(t, func() bool { return countLines(log, "up") == 1 })

	spec.Env = []string{"X=1"}
	s.Ensure(spec)
	waitFor(t, func() bool { return countLines(log, "up") == 2 && countLines(log, "stopped") == 1 })
}

func TestRetainStopsUnlistedProcesses(t *testing.T) {
	s := New()
	defer s.StopAll()

	s.Ensure(Spec{Name: "a", Path: "/bin/sleep", Args: []string{"60"}})
	s.Ensure(Spec{Name: "b", Path: "/bin/sleep", Args: []string{"60"}})
	s.Retain(map[string]bool{"a": true})

	if got := s.Running(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("want [a], got %v", got)
	}
}

func TestStopFuncReplacesTheSignalAndDoesNotCauseRestarts(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "p.log")
	flag := filepath.Join(dir, "stop")
	// The process ignores SIGTERM and only exits when the flag file appears.
	script := "trap '' TERM; echo up; while [ ! -e " + flag + " ]; do sleep 0.05; done; echo graceful"
	stops := 0
	spec := Spec{Name: "svc", Path: "/bin/sh", Args: []string{"-c", script}, LogFile: log,
		Stop: func() error { stops++; return os.WriteFile(flag, nil, 0o600) }}

	s := New()
	s.Ensure(spec)
	waitFor(t, func() bool { return countLines(log, "up") == 1 })

	// A new closure for the same command is the same process.
	spec.Stop = func() error { stops++; return os.WriteFile(flag, nil, 0o600) }
	if s.Ensure(spec) {
		t.Fatal("Ensure restarted a process whose spec only differs in Stop")
	}

	start := time.Now()
	s.StopAll()
	if stops != 1 || countLines(log, "graceful") != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("Stop not used: %d calls, log:\n%s", stops, readFile(log))
	}
}

func TestFailingStopFuncFallsBackToTheSignal(t *testing.T) {
	log := filepath.Join(t.TempDir(), "p.log")
	s := New()
	s.Ensure(Spec{Name: "svc", Path: "/bin/sh", Args: []string{"-c", "echo up; sleep 60"}, LogFile: log,
		Stop: func() error { return errors.New("no pipe") }})
	waitFor(t, func() bool { return countLines(log, "up") == 1 })

	start := time.Now()
	s.StopAll()
	if time.Since(start) > 5*time.Second || countLines(log, "graceful stop of svc failed: no pipe") != 1 {
		t.Fatalf("no fallback to SIGTERM, log:\n%s", readFile(log))
	}
}

func readFile(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// blockingStop returns a Stop func that reports when it's called and then waits for release,
// so a test can look at the supervisor while a halt is in progress.
func blockingStop(entered chan<- string, name string, release <-chan struct{}) func() error {
	return func() error {
		entered <- name
		<-release
		return errors.New("released")
	}
}

// newRelease returns the channel blockingStop waits on and a func that closes it once. The test's
// cleanup closes it too, so a failing test doesn't leave a halt waiting forever.
func newRelease(t *testing.T) (chan struct{}, func()) {
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

func within(t *testing.T, what string, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s blocked while a process was stopping", what)
	}
}

func TestStatusDoesNotWaitForAStoppingProcess(t *testing.T) {
	entered := make(chan string, 1)
	release, unblock := newRelease(t)
	s := New()
	s.Ensure(Spec{Name: "svc", Path: "/bin/sleep", Args: []string{"60"}, Stop: blockingStop(entered, "svc", release)})
	waitFor(t, func() bool { st := s.Status(); return len(st) == 1 && st[0].Up })

	retained := make(chan struct{})
	go func() { s.Retain(nil); close(retained) }()
	<-entered

	within(t, "Status", 2*time.Second, func() { s.Status() })
	within(t, "Running", 2*time.Second, func() { s.Running() })
	within(t, "Paths", 2*time.Second, func() { s.Paths() })

	unblock()
	<-retained
	if len(s.Running()) != 0 {
		t.Fatal("expected nothing running")
	}
}

func TestRetainStopsProcessesConcurrently(t *testing.T) {
	entered := make(chan string, 2)
	release, unblock := newRelease(t)
	s := New()
	for _, n := range []string{"a", "b"} {
		s.Ensure(Spec{Name: n, Path: "/bin/sleep", Args: []string{"60"}, Stop: blockingStop(entered, n, release)})
	}
	waitFor(t, func() bool { st := s.Status(); return len(st) == 2 && st[0].Up && st[1].Up })

	retained := make(chan struct{})
	go func() { s.Retain(nil); close(retained) }()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("Retain stops one process at a time")
		}
	}
	unblock()
	<-retained
}

func TestReplacementStartsOnlyAfterItsPredecessorStopped(t *testing.T) {
	log := filepath.Join(t.TempDir(), "p.log")
	entered := make(chan string, 1)
	s := New()
	t.Cleanup(s.StopAll)
	release, unblock := newRelease(t)

	s.Ensure(Spec{Name: "svc", Path: "/bin/sh", Args: []string{"-c", "echo old; sleep 60"}, LogFile: log,
		Stop: blockingStop(entered, "svc", release)})
	waitFor(t, func() bool { return countLines(log, "old") == 1 })

	go s.Retain(nil)
	<-entered

	// Ensured while the old process is still stopping: it must wait for it, without blocking the rest.
	ensured := make(chan bool, 1)
	go func() {
		ensured <- s.Ensure(Spec{Name: "svc", Path: "/bin/sh", Args: []string{"-c", "echo new; sleep 60"}, LogFile: log})
	}()
	within(t, "Status", 2*time.Second, func() { s.Status() })
	time.Sleep(200 * time.Millisecond)
	if countLines(log, "new") != 0 {
		t.Fatal("replacement started before its predecessor stopped")
	}

	unblock()
	if !<-ensured {
		t.Fatal("Ensure reported no start")
	}
	waitFor(t, func() bool { return countLines(log, "new") == 1 })
	if got := s.Running(); len(got) != 1 || got[0] != "svc" {
		t.Fatalf("want [svc], got %v", got)
	}
	if i, j := strings.Index(readFile(log), "svc stopped"), strings.Index(readFile(log), "new"); i < 0 || i > j {
		t.Fatalf("replacement started before its predecessor stopped, log:\n%s", readFile(log))
	}
}

func TestReplacementDoesNotWaitForTheRestOfItsBatch(t *testing.T) {
	entered := make(chan string, 1)
	s := New()
	t.Cleanup(s.StopAll)
	release, unblock := newRelease(t)
	s.Ensure(Spec{Name: "a", Path: "/bin/sleep", Args: []string{"60"}})
	s.Ensure(Spec{Name: "b", Path: "/bin/sleep", Args: []string{"60"}, Stop: blockingStop(entered, "b", release)})
	waitFor(t, func() bool { st := s.Status(); return len(st) == 2 && st[0].Up && st[1].Up })

	s.mu.Lock()
	a := s.procs["a"]
	s.mu.Unlock()
	retained := make(chan struct{})
	go func() { s.Retain(nil); close(retained) }()
	<-entered
	<-a.done

	// a has stopped while b is still stopping: a's replacement starts without waiting for b.
	within(t, "Ensure", 2*time.Second, func() {
		if !s.Ensure(Spec{Name: "a", Path: "/bin/sleep", Args: []string{"60"}}) {
			t.Error("Ensure reported no start")
		}
	})

	unblock()
	<-retained
	if got := s.Running(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("want [a], got %v", got)
	}
}
