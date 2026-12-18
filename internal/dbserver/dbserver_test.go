package dbserver

import (
	"strings"
	"testing"

	"flock/internal/config"
)

func TestIdentifier(t *testing.T) {
	if got := Identifier("Acme-Shop_feature/auth", 63, ""); got != "acme_shop_feature_auth" {
		t.Errorf("got %q", got)
	}
	long := Identifier(strings.Repeat("x", 80), 63, "salt")
	if len(long) != 63 || long == Identifier(strings.Repeat("x", 80), 63, "other") {
		t.Errorf("long names end in a hash of the salt: %q", long)
	}
}

func TestIsLocalAndDefaultPort(t *testing.T) {
	for host, want := range map[string]bool{"": true, "127.0.0.1": true, "localhost": true, "::1": true, "db": false, "10.0.0.2": false} {
		if IsLocal(host) != want {
			t.Errorf("IsLocal(%q) != %v", host, want)
		}
	}
	if DefaultPort("pgsql") != 5432 || DefaultPort("mariadb") != 3306 || DefaultPort("sqlite") != 0 {
		t.Error("default ports")
	}
}

func TestLookup(t *testing.T) {
	cfg := &config.Config{}
	cfg.Ports.Postgres = 5432
	cfg.Services.Postgres = "18.6-build1"
	cfg.Services.SetExtra("mariadb", config.Extra{Version: "11.8.10", Port: 3306})

	if srv, id := Lookup("/flock", cfg, "pgsql", 5432); id != "postgres" || srv == nil || srv.Service() != "postgres" {
		t.Errorf("postgres: %v %q", srv, id)
	}
	if _, id := Lookup("/flock", cfg, "pgsql", 5433); id != "" {
		t.Errorf("another port isn't Flock's: %q", id)
	}
	// A .env says mysql for a MariaDB server, and the other way around.
	if srv, id := Lookup("/flock", cfg, "mysql", 3306); id != "mariadb" || srv == nil || srv.Service() != "mariadb" {
		t.Errorf("mariadb: %v %q", srv, id)
	}

	cfg.Services.SetRunning("postgres", false)
	if srv, id := Lookup("/flock", cfg, "pgsql", 5432); id != "postgres" || srv != nil {
		t.Errorf("stopped: %v %q", srv, id)
	}
}
