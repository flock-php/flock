package testdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
)

// made is the file in which Flock keeps the names of the databases it made for test runs. It drops
// one again only when it is in there: a database that merely looks like a run's, as a worktree's
// can (a branch "testing/20260118/deadbeef" makes <site>_testing_20260118_deadbeef), is left
// alone, whoever made it.
type made struct {
	mu    sync.Mutex
	path  string
	names map[string]struct{}
	read  bool
}

// has says whether Flock made the database name for a run.
func (l *made) has(name string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.load(); err != nil {
		return false, err
	}
	_, ok := l.names[name]
	return ok, nil
}

// add remembers the databases names as ones Flock made for runs.
func (l *made) add(names ...string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.load(); err != nil {
		return err
	}
	for _, name := range names {
		l.names[name] = struct{}{}
	}
	return l.save()
}

// remove forgets names; the file is written when one of them was in it.
func (l *made) remove(names ...string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.load(); err != nil {
		return err
	}
	changed := false
	for _, name := range names {
		if _, ok := l.names[name]; ok {
			delete(l.names, name)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return l.save()
}

// of is the remembered names that start with prefix, in order.
func (l *made) of(prefix string) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.load(); err != nil {
		return nil, err
	}
	var names []string
	for name := range l.names {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	return slices.Sorted(slices.Values(names)), nil
}

// load reads the file, once; a missing one is an empty list.
func (l *made) load() error {
	if l.read {
		return nil
	}
	data, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		l.names, l.read = map[string]struct{}{}, true
		return nil
	}
	if err != nil {
		return l.cantRead(err)
	}
	var file struct {
		Databases []string `json:"databases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return l.cantRead(err)
	}
	l.names, l.read = map[string]struct{}{}, true
	for _, name := range file.Databases {
		l.names[name] = struct{}{}
	}
	return nil
}

// save writes the names back, in order, in place of the file.
func (l *made) save() error {
	data, err := json.MarshalIndent(struct {
		Databases []string `json:"databases"`
	}{slices.Sorted(maps.Keys(l.names))}, "", "  ")
	if err != nil {
		return l.cantWrite(err)
	}
	if err := os.WriteFile(l.path+".tmp", append(data, '\n'), 0o644); err != nil {
		return l.cantWrite(err)
	}
	if err := os.Rename(l.path+".tmp", l.path); err != nil {
		return l.cantWrite(err)
	}
	return nil
}

// cantRead and cantWrite say what Flock couldn't do with the file, and what to do about it.
func (l *made) cantRead(err error) error {
	return fmt.Errorf("the databases Flock made for test runs (%s) can't be read: %w — move the file away to start an empty list", l.path, err)
}

func (l *made) cantWrite(err error) error {
	return fmt.Errorf("the databases Flock made for test runs (%s) can't be written: %w", l.path, err)
}
