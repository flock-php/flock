package daemon

import (
	"flock/internal/config"
	"flock/internal/dbserver"
	"flock/internal/worktree"
)

// dbServers finds the database server Flock runs for an engine of a .env ("pgsql", "mysql",
// "mariadb") on port, while it runs.
func (d *daemon) dbServers(cfg *config.Config) func(engine string, port int) worktree.Server {
	return func(engine string, port int) worktree.Server {
		srv, _ := dbserver.Lookup(d.root, cfg, engine, port)
		return srv
	}
}

// dbServices finds the database server of a Flock service ("postgres", "mysql", "mariadb"):
// whether it's installed, and the server, on its port, while it runs.
func (d *daemon) dbServices(cfg *config.Config) func(id string) (worktree.Server, bool) {
	return func(id string) (worktree.Server, bool) {
		return dbserver.Of(d.root, cfg, id)
	}
}
