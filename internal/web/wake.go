package web

import (
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"flock/internal/sitetype"
)

// WakeFunc is told of every request to a Node.js, Rust or Go site (see Site.Dev) before it passes to
// the site's dev server, which it starts when it isn't running. It returns what the server is
// doing, for the page shown while it doesn't answer, and done, called when the request is over:
// for a WebSocket (hot reload), once the connection closes.
type WakeFunc func(site string) (Waking, func())

// Waking is what a site's dev server is doing while it doesn't answer yet.
type Waking struct {
	State   string // the server's state: sleeping, starting, running, failed
	Problem string // why it failed
	// Kind is the site's type (node, rust, go): the page names what is installed and compiled.
	Kind string

	// Phase is what a starting server waits for, when it isn't just the server coming up: Flock
	// installing what the app needs (PhaseInstalling), the app being compiled (PhaseCompiling), or
	// a build that failed and waits for the code to change (PhaseBuildFailed).
	Phase   string
	Detail  string // what is compiled right now, e.g. "laravel-rust v0.1.3"
	Count   int    // crates (a Go app's packages) compiled so far
	Total   int    // about how many there are; 0 when that isn't known
	Elapsed int    // seconds since the server was started
	Output  string // the last lines of the build's output
}

// What a starting dev server waits for (see Waking.Phase).
const (
	PhaseInstalling  = sitetype.PhaseInstalling
	PhaseCompiling   = sitetype.PhaseCompiling
	PhaseBuildFailed = sitetype.PhaseBuildFailed
)

// currentWake is Config.Wake of the config Caddy runs.
var currentWake atomic.Pointer[WakeFunc]

func init() {
	caddy.RegisterModule(wakeHandler{})
	httpcaddyfile.RegisterHandlerDirective("flock_wake", parseWakeHandler)
	httpcaddyfile.RegisterDirectiveOrder("flock_wake", httpcaddyfile.Before, "reverse_proxy")
}

// wakeHandler tells the daemon of a request to a Node.js, Rust or Go site, and sets
// {http.vars.flock_dev_state}, {http.vars.flock_dev_problem} and what Waking has besides
// (flock_dev_kind, flock_dev_phase, _detail, _count, _total, _percent, _elapsed, _output) for the page shown while
// its dev server doesn't answer.
type wakeHandler struct {
	Site string `json:"site"`
}

func (wakeHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.flock_wake",
		New: func() caddy.Module { return new(wakeHandler) },
	}
}

func parseWakeHandler(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var s wakeHandler
	err := s.UnmarshalCaddyfile(h.Dispenser)
	return &s, err
}

var _ caddyfile.Unmarshaler = (*wakeHandler)(nil)

// UnmarshalCaddyfile reads `flock_wake <site>`.
func (s *wakeHandler) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next()
	if !d.NextArg() {
		return d.ArgErr()
	}
	s.Site = d.Val()
	if d.NextArg() {
		return d.ArgErr()
	}
	return nil
}

func (s wakeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if wake := currentWake.Load(); wake != nil {
		waking, done := (*wake)(s.Site)
		if done != nil {
			// reverse_proxy returns once an upgraded connection is closed.
			defer done()
		}
		ctx := r.Context()
		caddyhttp.SetVar(ctx, "flock_dev_state", waking.State)
		caddyhttp.SetVar(ctx, "flock_dev_problem", waking.Problem)
		caddyhttp.SetVar(ctx, "flock_dev_kind", waking.Kind)
		caddyhttp.SetVar(ctx, "flock_dev_phase", waking.Phase)
		caddyhttp.SetVar(ctx, "flock_dev_detail", waking.Detail)
		caddyhttp.SetVar(ctx, "flock_dev_output", waking.Output)
		caddyhttp.SetVar(ctx, "flock_dev_elapsed", elapsed(waking.Elapsed))
		count, total, percent := "", "", ""
		if waking.Count > 0 {
			count = strconv.Itoa(waking.Count)
		}
		if waking.Total > 0 {
			// Never full: the total is an estimate, and the app still has to start.
			total, percent = strconv.Itoa(max(waking.Total, waking.Count)), strconv.Itoa(min(97, 3+waking.Count*94/waking.Total))
		}
		caddyhttp.SetVar(ctx, "flock_dev_count", count)
		caddyhttp.SetVar(ctx, "flock_dev_total", total)
		caddyhttp.SetVar(ctx, "flock_dev_percent", percent)
	}
	return next.ServeHTTP(w, r)
}

// elapsed is seconds as the waiting page shows them: "42s", "3m 05s"; "" for none.
func elapsed(seconds int) string {
	switch {
	case seconds <= 0:
		return ""
	case seconds < 60:
		return strconv.Itoa(seconds) + "s"
	}
	s := strconv.Itoa(seconds % 60)
	if len(s) == 1 {
		s = "0" + s
	}
	return strconv.Itoa(seconds/60) + "m " + s + "s"
}
