package daemon

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"flock/internal/api"
	"flock/internal/config"
	"flock/internal/ports"
	"flock/internal/rust"
	"flock/internal/sitetype"
	"flock/internal/supervisor"
	"flock/internal/web"
)

// The dev server of a site whose type has one (see sitetype.DevServer: a Node.js app's
// `npm run dev`, a Laravel for Rust or for Go app's `laravel dev`) runs from the site's first
// request on: the web server tells the daemon of every request (see web.WakeFunc), which starts
// the server when it doesn't run. What to run, and what it takes, is the type's to say.

// These sites get a loopback port from this range: the one their name hashes to while it's
// free, so a site keeps its port across restarts without it being stored.
const (
	firstDevPort = 22000
	devPorts     = 1000
)

// A dev server goes back to sleep once nothing has used it for devIdle: no request and no open
// connection (a tab with the app open keeps its hot-reload WebSocket), and no share. It's checked
// every devSleepCheck. Tests shorten both.
var (
	devIdle       = 30 * time.Minute
	devSleepCheck = time.Minute
)

// devRuns are the sites' dev servers, by site name.
type devRuns struct {
	mu     sync.Mutex
	specs  map[string]supervisor.Spec // every site's dev server, as of the last reload
	awake  map[string]bool            // started by a request (or the apps) and kept running
	ports  map[string]int             // the port each site got
	open   map[string]int             // requests in progress, open WebSockets included
	active map[string]time.Time       // when a request last came or ended
	// idleAfter is how long a server may go unused before it sleeps (see sleepDevSites).
	idleAfter time.Duration
	// started is when each awake site's server was started; builds caches what its build is doing
	// (see buildWaking).
	started map[string]time.Time
	builds  map[string]buildSeen
	// types is each site's type, as of the last reload.
	types map[string]sitetype.DevServer
}

// wake marks a site's server as to run, and as used now. It reports whether it was asleep.
func (r *devRuns) wake(site string) bool {
	if r.awake == nil {
		r.awake, r.open, r.active = map[string]bool{}, map[string]int{}, map[string]time.Time{}
		r.started, r.builds = map[string]time.Time{}, map[string]buildSeen{}
	}
	asleep := !r.awake[site]
	if asleep {
		r.started[site] = time.Now()
	}
	r.awake[site], r.active[site] = true, time.Now()
	return asleep
}

// process is the name of the dev server of a site of the last reload (see sitetype.Process).
func (r *devRuns) process(site string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if spec, ok := r.specs[site]; ok {
		return spec.Name
	}
	return "node-" + site
}

// preferredDevPort is the port a site's name hashes to.
func preferredDevPort(site string) int {
	h := fnv.New32a()
	h.Write([]byte(site))
	return firstDevPort + int(h.Sum32()%devPorts)
}

// devPort gives a site its port: the one it has while its server runs or the port is free, else
// the first free one from the port its name hashes to. taken are the ports of Flock's services and
// of the sites handled before it in this reload. reloadMu is held.
func (d *daemon) devPort(site string, taken map[int]bool) int {
	r := &d.dev
	r.mu.Lock()
	current := r.ports[site]
	r.mu.Unlock()
	if current != 0 && !taken[current] && (d.procUp(r.process(site)) || ports.Free("127.0.0.1", current)) {
		return current
	}
	start := preferredDevPort(site)
	for i := range devPorts {
		port := firstDevPort + (start-firstDevPort+i)%devPorts
		if !taken[port] && ports.Free("127.0.0.1", port) {
			return port
		}
	}
	return start
}

// devSpec is a site's dev server, as its type says to run it (dev), and the command it is shown
// with. A Node.js site's runs on the Node.js version the site uses (node): the shims on PATH pick
// it. Its whole tree is stopped with it: npm's child holds the port. origin is the URL the site is
// served at.
func (d *daemon) devSpec(cfg *config.Config, site config.Site, dev sitetype.DevServer, port int, node, origin string) (supervisor.Spec, string) {
	d.mu.Lock()
	restart := d.restarts[site.Name]
	d.mu.Unlock()
	command := dev.Command(sitetype.Run{Name: site.Name, Dir: site.Path, Port: port, Origin: origin})
	upstream := ""
	if command.PortEnv {
		upstream = "http://localhost:" + strconv.Itoa(port)
	}
	// Only the site's own domain (and its subdomains) for Vite's allowed hosts: Vite before 8 takes
	// the variable as one name, so a list would match none. An alias needs server.allowedHosts.
	env := append(d.commandEnv(cfg, []string{cfg.Domain(site)}, upstream), command.Env...)
	// The version the shims pick, so a new one makes a new spec and restarts the server.
	env = append(env, "FLOCK_NODE="+node)
	if restart > 0 {
		env = append(env, "FLOCK_RESTART="+strconv.Itoa(restart)) // a new spec, so Ensure restarts it
	}
	process := sitetype.Process(dev, site.Name)
	return supervisor.Spec{
		Name: process, Shell: command.Shell, Dir: site.Path, Tree: true, Env: env,
		LogFile: filepath.Join(d.root, "log", process+".log"),
	}, command.Shown()
}

// shareable is a served site as a share can serve it: its document root and PHP version, or its
// dev server (node, "localhost:<port>") with the domain and the origin it's served at. public is
// set for an app whose share is guarded as a PHP site's is (see sitetype.SharePlan, web.Share).
type shareable struct{ root, version, node, domain, origin, public string }

// devReload is what a reload gathers of the sites' dev servers: each site's server, port and
// type, the ports taken (Flock's own and those given out), and the processes to keep running.
type devReload struct {
	specs map[string]supervisor.Spec
	ports map[string]int
	types map[string]sitetype.DevServer
	taken map[int]bool
	keep  map[string]bool
}

// devSite is a site served by its dev server, as a reload sets it up: the site gets a port, its
// server is kept running when it is awake, and status is filled in. It gives the site as the web
// server proxies it and as a share serves it. origin is the URL the site is served at; node the
// Node.js version it uses. reloadMu is held.
func (d *daemon) devSite(cfg *config.Config, site config.Site, dev sitetype.DevServer, node, origin string, devs *devReload, status *api.SiteStatus) (web.Site, shareable) {
	port := d.devPort(site.Name, devs.taken)
	devs.taken[port] = true
	spec, command := d.devSpec(cfg, site, dev, port, node, origin)
	run := sitetype.Run{Name: site.Name, Dir: site.Path, Port: port, Origin: origin}
	devs.specs[site.Name], devs.ports[site.Name], devs.types[site.Name] = spec, port, dev
	// A PHP site's settings don't apply.
	status.Server, status.Worker, status.OctaneAvailable, status.ReverbAvailable, status.PHP = "", "", false, false, ""
	_, builds := dev.(sitetype.Builder)
	status.DevServer = &api.SiteDevServer{State: api.DevSleeping, Port: port, Command: command, Log: spec.Name, Problem: d.devSiteProblem(dev, run, spec.Env), Builds: builds}
	status.URL = origin
	if d.dev.isAwake(site.Name) && !runningAsRoot() {
		d.procs.Ensure(spec)
		devs.keep[spec.Name] = true
	}
	ws := web.Site{Name: site.Name, Proxy: "localhost:" + strconv.Itoa(port), Dev: site.Name}
	sh := shareable{node: ws.Proxy, origin: origin}
	if public := dev.Share().Public; public != "" {
		sh.public = filepath.Join(site.Path, public)
	}
	return ws, sh
}

// keep records the reload's sites with a dev server, forgetting those that are gone.
func (r *devRuns) keep(specs map[string]supervisor.Spec, ports map[string]int, types map[string]sitetype.DevServer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name := range r.awake {
		if _, ok := specs[name]; !ok {
			delete(r.awake, name)
		}
	}
	r.specs, r.ports, r.types = specs, ports, types
}

// isAwake reports whether a site's dev server is to run.
func (r *devRuns) isAwake(site string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.awake[site]
}

// wakeDev implements web.WakeFunc: it starts a site's dev server when it doesn't run.
// The web server calls it for every request, so it only starts the server in the background.
func (d *daemon) wakeDev(site string) (web.Waking, func()) {
	if runningAsRoot() {
		return web.Waking{State: api.DevFailed, Problem: "Flock runs as root here, and doesn't run a project's dev server with root's rights"}, nil
	}
	r := &d.dev
	r.mu.Lock()
	spec, known := r.specs[site]
	dev := r.types[site]
	if !known || dev == nil {
		r.mu.Unlock()
		return web.Waking{}, nil
	}
	kind := dev.Key()
	// While Flock installs what the type requires (Rust or Go and the Laravel CLI), there is nothing
	// to start the app with yet.
	if seconds, installing := d.toolsInstalling(kind); installing {
		r.mu.Unlock()
		return web.Waking{State: api.DevStarting, Kind: kind, Phase: web.PhaseInstalling, Elapsed: seconds}, nil
	}
	asleep := r.wake(site)
	r.open[site]++
	r.mu.Unlock()

	var once sync.Once
	done := func() {
		once.Do(func() {
			r.mu.Lock()
			r.open[site]--
			r.active[site] = time.Now()
			r.mu.Unlock()
		})
	}
	if asleep {
		go d.startDev(site)
		return web.Waking{State: api.DevStarting}, done
	}
	state, problem := d.devState(site, false)
	waking := web.Waking{State: state, Problem: problem, Kind: kind}
	if builder, ok := dev.(sitetype.Builder); ok && state == api.DevStarting {
		d.buildWaking(site, spec, builder, &waking)
	}
	return waking, done
}

// sleepDevSites puts the dev servers nothing used for idleAfter back to sleep, checking every
// check, until ctx ends. The daemon passes devIdle and devSleepCheck as they were when it
// started: a test's daemon that is still stopping mustn't read the next test's.
func (d *daemon) sleepDevSites(ctx context.Context, idleAfter, check time.Duration) {
	d.dev.mu.Lock()
	d.dev.idleAfter = idleAfter
	d.dev.mu.Unlock()
	tick := time.NewTicker(check)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		r := &d.dev
		var idle []string
		r.mu.Lock()
		for site, awake := range r.awake {
			if awake && r.idle(site) && !d.shared(site) {
				idle = append(idle, site)
			}
		}
		r.mu.Unlock()
		for _, site := range idle {
			d.sleepDev(site, true)
		}
	}
}

// idle reports whether nothing has used a site's server for idleAfter. r.mu is held.
func (r *devRuns) idle(site string) bool {
	return r.idleAfter > 0 && r.open[site] == 0 && time.Since(r.active[site]) > r.idleAfter
}

// shared reports whether a site has a share running: its visitors come through the tunnel, which
// the dev server's activity doesn't see.
func (d *daemon) shared(site string) bool {
	return d.shares != nil && d.shares.Get(site) != nil
}

// sleepDev stops a site's dev server until its next request; whenIdle only while it's still
// idle (a request may have come since it was found idle).
func (d *daemon) sleepDev(site string, whenIdle bool) {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	r := &d.dev
	r.mu.Lock()
	if whenIdle && !r.idle(site) {
		r.mu.Unlock()
		return
	}
	delete(r.awake, site)
	r.mu.Unlock()
	process := r.process(site)
	keep := map[string]bool{}
	for _, name := range d.procs.Running() {
		keep[name] = name != process
	}
	d.procs.Retain(keep)
}

// StopSite implements api.Backend: it puts a site's dev server to sleep now, until the
// site's next request.
func (d *daemon) StopSite(name string) error {
	d.mu.Lock()
	cfg := d.cfg
	d.mu.Unlock()
	if cfg == nil {
		return fmt.Errorf("the daemon has no configuration yet")
	}
	site, ok := cfg.FindSite(name)
	switch {
	case !ok:
		return fmt.Errorf("%w: no site named %s", api.ErrInvalidRequest, name)
	case !site.DevServer():
		return fmt.Errorf("%w: %s has no dev server: its server runs while Flock does", api.ErrInvalidRequest, name)
	}
	d.sleepDev(name, false)
	return nil
}

// startDev starts an awake site's dev server, unless a reload did already.
func (d *daemon) startDev(site string) {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()
	r := &d.dev
	r.mu.Lock()
	spec, ok := r.specs[site]
	awake := r.awake[site]
	r.mu.Unlock()
	if ok && awake {
		d.procs.Ensure(spec)
	}
}

// devState is the state of a site's dev server; answering is whether its port answers (only
// asked for when that matters to the caller).
func (d *daemon) devState(site string, answering bool) (string, string) {
	if !d.dev.isAwake(site) {
		return api.DevSleeping, ""
	}
	process := d.dev.process(site)
	for _, p := range d.procs.Status() {
		if p.Name != process {
			continue
		}
		switch {
		case !p.Up && p.Restarts > 0:
			return api.DevFailed, devExitProblem(p.LastErr)
		case p.Up && answering:
			return api.DevRunning, ""
		}
		return api.DevStarting, ""
	}
	return api.DevStarting, ""
}

// devExitProblem says why a dev server exited, from its process's last error.
func devExitProblem(lastErr string) string {
	lastErr = strings.TrimPrefix(lastErr, "<nil>")
	lastErr = strings.TrimPrefix(lastErr, ": ")
	if lastErr == "" {
		return "the dev server exited"
	}
	return lastErr
}

// liveDevSites fills in the state of the sites' dev servers. The servers are copied:
// sites shares them with the last reload.
func (d *daemon) liveDevSites(sites []api.SiteStatus) {
	for i, s := range sites {
		if s.DevServer == nil {
			continue
		}
		n := *s.DevServer
		n.State, n.Problem = d.devState(s.Name, answers("http://localhost:"+strconv.Itoa(n.Port)))
		if dev, ok := sitetype.Dev(s.Type); ok && n.State == api.DevFailed {
			if hint := dev.ExitHint(s.Path); hint != "" {
				n.Problem = hint
			}
		}
		if n.Problem == "" {
			n.Problem = s.DevServer.Problem
		}
		sites[i].DevServer = &n
	}
}

// toolInstall is the install of a toolchain (Rust, Go) and the Laravel CLI that the first Laravel
// for Rust or for Go site starts. A failed one isn't retried by itself: `flock rust install` or
// `flock go install` tries again.
type toolInstall struct {
	mu      sync.Mutex
	running bool
	started time.Time
	err     string
}

// toolInstalls are the installs the dev server types' sites started, by the type's key.
type toolInstalls struct {
	mu     sync.Mutex
	byType map[string]*toolInstall
}

// of is the install of a type.
func (t *toolInstalls) of(key string) *toolInstall {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byType == nil {
		t.byType = map[string]*toolInstall{}
	}
	if t.byType[key] == nil {
		t.byType[key] = &toolInstall{}
	}
	return t.byType[key]
}

// toolsInstalling reports whether the install for a site type runs, and for how many seconds.
func (d *daemon) toolsInstalling(kind string) (seconds int, running bool) {
	r := d.installs.of(kind)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running {
		return 0, false
	}
	return int(time.Since(r.started).Seconds()), true
}

// devSiteProblem is what keeps a site's dev server from starting, found on reload. env is the
// environment the server runs with. What the type requires and isn't there is installed.
func (d *daemon) devSiteProblem(dev sitetype.DevServer, run sitetype.Run, env []string) string {
	if runningAsRoot() {
		return "Flock runs as root here, and doesn't run a project's dev server with root's rights"
	}
	path := ""
	for _, kv := range env {
		if p, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = p
		}
	}
	run.SearchPath = path
	var names, missing []string
	for _, r := range dev.Requires() {
		names = append(names, r.Name)
		if !r.Has(d.root, path) {
			missing = append(missing, r.Package)
		}
	}
	if len(missing) > 0 {
		all := strings.Join(names, " and ")
		running, failed := d.installTools(d.installs.of(dev.Key()), missing)
		switch {
		case running:
			return fmt.Sprintf("Flock is installing %s: %s starts once they are there", all, run.Name)
		case failed != "":
			return fmt.Sprintf("%s couldn't be installed (%s): run `flock %s install` to try again", all, failed, dev.Key())
		}
		return fmt.Sprintf("%s aren't installed: run `flock %s install`, %s needs them", all, dev.Key(), run.Name)
	}
	return dev.Problem(run)
}

// installTools starts installing the packages a Rust or Go site lacks, unless that install (r)
// runs or failed. It reports whether one runs now, and why the last one failed. A finished install
// reloads, so the sites lose their problem.
func (d *daemon) installTools(r *toolInstall, packages []string) (running bool, failed string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running || r.err != "" || d.binaries == nil {
		return r.running, r.err
	}
	r.running, r.started = true, time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		installer := &rust.Installer{Root: d.root, Catalog: d.binaries}
		var err error
		for _, pkg := range packages {
			if _, err = installer.Install(ctx, pkg); err != nil {
				break
			}
		}
		r.mu.Lock()
		r.running = false
		if err != nil {
			r.err = err.Error()
		}
		r.mu.Unlock()
		_ = d.reload()
	}()
	return true, ""
}

// buildSeen is what a Rust site's build was doing when its log was last read.
type buildSeen struct {
	at time.Time
	sitetype.Progress
}

// buildWaking fills in what a starting site whose app is compiled waits for: its build, read from
// the dev server's log. The web server asks with every request, so a reading is kept for a second.
func (d *daemon) buildWaking(site string, spec supervisor.Spec, builder sitetype.Builder, waking *web.Waking) {
	r := &d.dev
	r.mu.Lock()
	seen, started := r.builds[site], r.started[site]
	r.mu.Unlock()
	if time.Since(seen.at) > time.Second {
		seen = buildSeen{at: time.Now(), Progress: builder.BuildProgress(logTail(spec.LogFile, 256<<10), spec.Dir)}
		r.mu.Lock()
		r.builds[site] = seen
		r.mu.Unlock()
	}
	waking.Phase, waking.Detail, waking.Count, waking.Total, waking.Output = seen.Phase, seen.Detail, seen.Count, seen.Total, seen.Output
	if !started.IsZero() {
		waking.Elapsed = int(time.Since(started).Seconds())
	}
}

// logTail is the end of a log file, at most n bytes of it.
func logTail(path string, n int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > n {
		_, _ = f.Seek(-n, io.SeekEnd)
	}
	data, _ := io.ReadAll(f)
	return data
}

// siteTypes are the types a site can be, as the apps are told them.
func siteTypes() []api.SiteType {
	var types []api.SiteType
	for _, t := range sitetype.All() {
		_, dev := t.(sitetype.DevServer)
		types = append(types, api.SiteType{Key: t.Key(), Name: t.Name(), DevServer: dev})
	}
	return types
}
