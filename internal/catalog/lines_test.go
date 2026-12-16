package catalog

import (
	"context"
	"os"
	"testing"

	"flock/internal/config"
)

func TestUpdatesKeepEnabledLinesRunning(t *testing.T) {
	m, srv, root := newTestManager(t, testKind())
	srv.Publish("mysql", "9.7.2", 1, mysqlPackage(t, "9.7.2"), nil)
	srv.Publish("mysql", "8.4.11", 1, mysqlPackage(t, "8.4.11"), nil)
	if err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	port, linePort := freePort(t), freePort(t)
	for _, line := range []string{"9.7", "8.4"} {
		if err := m.Start("mysql", line, map[string]int{"9.7": port}[line]); err != nil {
			t.Fatal(err)
		}
		m.Wait()
	}
	if err := m.EnableLine("mysql", "8.4", linePort); err != nil {
		t.Fatal(err)
	}
	lineOf := func() (config.Extra, config.LineRun) {
		t.Helper()
		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		x, _ := cfg.Services.Extra("mysql")
		return x, x.Lines["8.4"]
	}

	// Updating the enabled line moves it to the new version on its port before the old one goes.
	srv.Withdraw("mysql", "8.4.11")
	srv.Publish("mysql", "8.4.12", 1, mysqlPackage(t, "8.4.12"), nil)
	_ = m.Check(context.Background())
	if err := m.Start("mysql", "8.4", 0); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if x, lr := lineOf(); x.Version != "9.7.2" || lr.Version != "8.4.12" || lr.Build != 1 || lr.Port != linePort {
		t.Fatalf("after the enabled line's update: %+v", x)
	}
	if _, err := os.Stat(Dir(root, "mysql", "8.4.11")); !os.IsNotExist(err) {
		t.Fatal("old version kept")
	}

	// A new build of the enabled version replaces it in place and keeps it enabled.
	srv.Publish("mysql", "8.4.12", 2, mysqlPackage(t, "8.4.12 build 2"), nil)
	_ = m.Check(context.Background())
	if err := m.Start("mysql", "8.4", 0); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if _, lr := lineOf(); lr.Version != "8.4.12" || lr.Build != 2 || lr.Port != linePort {
		t.Fatalf("after the enabled line's reinstall: %+v", lr)
	}

	// Updating or reinstalling the active line keeps the enabled one.
	srv.Withdraw("mysql", "9.7.2")
	srv.Publish("mysql", "9.7.3", 1, mysqlPackage(t, "9.7.3"), nil)
	_ = m.Check(context.Background())
	if err := m.Start("mysql", "9.7", 0); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if x, lr := lineOf(); x.Version != "9.7.3" || x.Port != port || lr.Port != linePort {
		t.Fatalf("after the active line's update: %+v", x)
	}
	srv.Publish("mysql", "9.7.3", 2, mysqlPackage(t, "9.7.3 build 2"), nil)
	_ = m.Check(context.Background())
	if err := m.Start("mysql", "9.7", 0); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if x, lr := lineOf(); x.Version != "9.7.3" || x.Build != 2 || lr.Port != linePort {
		t.Fatalf("after the active line's reinstall: %+v", x)
	}
}
