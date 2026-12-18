package catalog

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestFailedReinstallKeepsPreviousBuildAndLines(t *testing.T) {
	k := testKind()
	m, srv, root := newTestManager(t, k)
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

	// Another service claims the port while the new build downloads, so the reinstall can't commit.
	prepare := k.Prepare
	k.Prepare = func(dir string) error {
		cfg, err := config.Load(root)
		if err != nil {
			return err
		}
		cfg.Services.SetExtra("other", config.Extra{Version: "1.0.0", Port: port})
		if err := cfg.Save(root); err != nil {
			return err
		}
		return prepare(dir)
	}
	srv.Publish("mysql", "9.7.2", 2, mysqlPackage(t, "9.7.2 build 2"), nil)
	_ = m.Check(context.Background())
	if err := m.Start("mysql", "9.7", 0); err != nil {
		t.Fatal(err)
	}
	m.Wait()

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	x, ok := cfg.Services.Extra("mysql")
	if !ok || x.Version != "9.7.2" || x.Build != 1 || x.Port != port || x.Lines["8.4"].Port != linePort {
		t.Fatalf("configuration after the failed reinstall: %+v (installed %v)", x, ok)
	}
	b, err := os.ReadFile(filepath.Join(Dir(root, "mysql", "9.7.2"), buildFile))
	if err != nil || string(b) != "1" {
		t.Fatalf("previous build not kept: %q %v", b, err)
	}
}

func TestDisableLineWaitsForInstall(t *testing.T) {
	m, _, _ := newTestManager(t, testKind())
	m.mu.Lock()
	m.jobs["mysql"] = &job{State: "running"}
	m.mu.Unlock()
	if err := m.DisableLine("mysql", "8.4"); !errors.Is(err, ErrBusy) {
		t.Fatalf("disable during an install: %v", err)
	}
}

func TestEnabledSQLLineHasItsOwnSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	root := t.TempDir()
	checked := 0
	for _, k := range Kinds("darwin") {
		if k.ID != "mysql" && k.ID != "mariadb" {
			continue
		}
		active, line := "9.7.2", "8.4.11"
		if k.ID == "mariadb" {
			active, line = "11.8.3", "10.11.14"
		}
		socket := func(spec []string) string {
			for _, a := range spec {
				if s, ok := strings.CutPrefix(a, "--socket="); ok {
					return s
				}
			}
			return ""
		}
		for _, v := range []string{active, line} {
			// Existing data: nothing is initialised.
			data := DataDir(root, k.ID, k.LineOf(v))
			if err := os.MkdirAll(Dir(root, k.ID, v), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(data, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "ibdata1"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		a, err := Spec(root, k, config.Extra{Version: active, Port: 3306})
		if err != nil {
			t.Fatal(err)
		}
		l, err := LineSpec(root, k, config.LineRun{Version: line, Port: 3307})
		if err != nil {
			t.Fatal(err)
		}
		as, ls := socket(a.Args), socket(l.Args)
		if as == "" || ls != strings.TrimSuffix(as, ".sock")+"-"+k.LineOf(line)+".sock" {
			t.Fatalf("%s sockets: active %q, line %q", k.ID, as, ls)
		}
		checked++
	}
	if checked != 2 {
		t.Fatalf("checked %d kinds", checked)
	}
}

func TestInstallWaitsForEnableAndDisable(t *testing.T) {
	m, srv, _ := newTestManager(t, testKind())
	srv.Publish("mysql", "9.7.2", 1, mysqlPackage(t, "9.7.2"), nil)
	srv.Publish("mysql", "8.4.11", 1, mysqlPackage(t, "8.4.11"), nil)
	if err := m.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	for _, line := range []string{"9.7", "8.4"} {
		if err := m.Start("mysql", line, map[string]int{"9.7": port}[line]); err != nil {
			t.Fatal(err)
		}
		m.Wait()
	}
	// An update asked for while the configuration changes must wait for it.
	mutate := m.mutate
	var during error
	m.mutate = func(f func(*config.Config) error) error {
		during = m.Start("mysql", "8.4", 0)
		return mutate(f)
	}
	if err := m.EnableLine("mysql", "8.4", freePort(t)); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(during, ErrBusy) {
		t.Fatalf("install during enable: %v", during)
	}
	during = nil
	if err := m.DisableLine("mysql", "8.4"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(during, ErrBusy) {
		t.Fatalf("install during disable: %v", during)
	}
	m.Wait()
	m.mutate = mutate
	if err := m.Start("mysql", "8.4", 0); err != nil {
		t.Fatalf("install after: %v", err)
	}
	m.Wait()
}

func TestEnableLineChecksTypesensePeeringPort(t *testing.T) {
	var k *Kind
	for _, kind := range Kinds("darwin") {
		if kind.ID == "typesense" {
			k = kind
		}
	}
	m, _, root := newTestManager(t, k)
	// The active major runs its API on base and peers on base-1.
	base := freePort(t)
	k.DefaultPort = base
	for _, v := range []string{"30.0", "29.0"} {
		if err := os.MkdirAll(Dir(root, "typesense", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Services.SetExtra("typesense", config.Extra{Version: "30.0", Port: base})
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}

	// Its API port would be base+1, peering on base: the active API.
	if err := m.EnableLine("typesense", "29", base+1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("peering on the active API port: %v", err)
	}
	// Its API port would be the active one's peering port.
	if err := m.EnableLine("typesense", "29", base-1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("API on the active peering port: %v", err)
	}
	if err := m.EnableLine("typesense", "29", 0); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := cfg.Services.Extra("typesense")
	if p := x.Lines["29"].Port; p-1 == base || p == base || p == base-1 {
		t.Fatalf("suggested port %d collides with the active major on %d", p, base)
	}
}

func TestActiveReinstallKeepsLinePortsTaken(t *testing.T) {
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

	// Every configuration the reinstall saves still has the enabled line's port taken.
	mutate := m.mutate
	freed := 0
	m.mutate = func(f func(*config.Config) error) error {
		err := mutate(f)
		cfg, lerr := config.Load(root)
		if lerr != nil {
			t.Error(lerr)
			return err
		}
		if _, taken := cfg.UsedPorts("other")[linePort]; !taken {
			freed++
		}
		return err
	}
	srv.Publish("mysql", "9.7.2", 2, mysqlPackage(t, "9.7.2 build 2"), nil)
	_ = m.Check(context.Background())
	if err := m.Start("mysql", "9.7", 0); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	m.mutate = mutate
	if freed > 0 {
		t.Fatalf("the enabled line's port was free during the reinstall (%d times)", freed)
	}
	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if x, _ := cfg.Services.Extra("mysql"); x.Build != 2 || x.Lines["8.4"].Port != linePort {
		t.Fatalf("after the reinstall: %+v", x)
	}
}

func TestEnableLineChecksOtherServicesExtraPorts(t *testing.T) {
	kinds := map[string]*Kind{}
	for _, k := range Kinds("darwin") {
		if k.ID == "typesense" || k.ID == "rustfs" {
			kinds[k.ID] = k
		}
	}
	m, _, root := newTestManager(t, kinds["typesense"], kinds["rustfs"])
	for _, v := range []string{"30.0", "29.0"} {
		if err := os.MkdirAll(Dir(root, "typesense", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// RustFS serves its console on base+1.
	base := freePort(t)
	cfg := config.Default()
	cfg.Services.SetExtra("rustfs", config.Extra{Version: "1.0.0", Port: base})
	cfg.Services.SetExtra("typesense", config.Extra{Version: "30.0", Port: freePort(t)})
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}

	// A Typesense line on base+2 would peer on base+1.
	if err := m.EnableLine("typesense", "29", base+2); !errors.Is(err, ErrInvalid) {
		t.Fatalf("peering on the RustFS console port: %v", err)
	}
	// One on base+1 would serve its API there.
	if err := m.EnableLine("typesense", "29", base+1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("API on the RustFS console port: %v", err)
	}
}

func TestEnableLineFailsWithoutAFreePort(t *testing.T) {
	k := testKind()
	m, _, root := newTestManager(t, k)
	for _, v := range []string{"9.7.2", "8.4.11"} {
		if err := os.MkdirAll(Dir(root, "mysql", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The only port it would try is held by something else.
	ln, err := net.Listen("tcp", "127.0.0.1:65535")
	if err != nil {
		t.Skipf("port 65535: %v", err)
	}
	defer ln.Close()
	k.DefaultPort = 65535
	cfg := config.Default()
	cfg.Services.SetExtra("mysql", config.Extra{Version: "9.7.2", Port: freePort(t)})
	if err := cfg.Save(root); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableLine("mysql", "8.4", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("enable without a free port: %v", err)
	}
	cfg, err = config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if x, _ := cfg.Services.Extra("mysql"); len(x.Lines) != 0 {
		t.Fatalf("line stored: %+v", x.Lines)
	}
}
