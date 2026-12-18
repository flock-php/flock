// Package catalog installs and runs the services Flock offers on request besides PostgreSQL:
// MySQL, MariaDB, MongoDB, Redis, Valkey, RabbitMQ, Meilisearch, Typesense and RustFS. Their builds come
// from the binaries manifest of the configured channel. Like PostgreSQL's majors, the lines of a
// service (MySQL 8.4, 9.7) install side by side, each with its own data; one of them, the active
// one, runs on the service's port. Installs run as background jobs the apps follow by polling.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"flock/internal/binaries"
	"flock/internal/config"
	"flock/internal/ports"
	"flock/internal/supervisor"
)

// Errors of Manager operations; the API maps them to HTTP status codes.
var (
	ErrUnknown     = errors.New("unknown service")
	ErrUnavailable = errors.New("not available on this platform")
	ErrBusy        = errors.New("a job is already running")
	ErrInvalid     = errors.New("invalid request")
)

// Mutate edits config.json and applies it (the daemon's Mutate, or a CLI equivalent).
type Mutate func(change func(*config.Config) error) error

// Job phases.
const (
	PhaseDownloading = "downloading"
	PhaseInstalling  = "installing"
)

// Paths are where an installed version lives.
type Paths struct {
	Root    string // Flock's root
	Dir     string // the installed version
	Data    string // the line's data directory
	Log     string // the service's log file
	Version string
	Line    string
	// Instance is "" for the active line, and the line for one that runs next to it: what the
	// server keeps outside its data directory (a socket) is named after it.
	Instance string
}

// Kind is one service of the catalog.
type Kind struct {
	ID          string
	Name        string
	Category    string
	Description string
	DefaultPort int
	// Package is the service's name in the manifest ("" for ID).
	Package string
	// Line is the release line a version belongs to: "8.4" for MySQL 8.4.11. Versions of a line
	// share its data; newer lines can't be downgraded, so each keeps its own.
	Line func(version string) string
	// Unavailable is why the service isn't offered where the manifest has no build of it.
	Unavailable string

	// Prepare fixes up an unpacked package (removing what Flock doesn't need) before it is used.
	Prepare func(dir string) error
	// Spec prepares the data directory (initialising it the first time) and describes the server.
	Spec func(p Paths, port int) (supervisor.Spec, error)
	// AlsoPorts, when set, are the ports the server listens on besides port (Typesense's peering
	// port, RustFS's console).
	AlsoPorts func(port int) []int
	// Env is the .env snippet that connects a Laravel app, URL a connection URL ("" for none).
	Env func(port int) string
	URL func(port int) string
}

func (k *Kind) pkg() string {
	if k.Package != "" {
		return k.Package
	}
	return k.ID
}

// LineOf returns the line a version belongs to, "" when none.
func (k *Kind) LineOf(version string) string { return k.Line(version) }

// majorMinor is the line of most services: "8.4" for "8.4.11".
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	if _, err := strconv.Atoi(parts[0]); err != nil {
		return ""
	}
	return parts[0] + "." + parts[1]
}

// major is the line of services that version by major: "30" for Typesense "30.2".
func major(v string) string {
	m, _, _ := strings.Cut(v, ".")
	if _, err := strconv.Atoi(m); err != nil {
		return ""
	}
	return m
}

// Dir is where version of service id is installed.
func Dir(root, id, version string) string { return filepath.Join(root, "services", id, version) }

// DataDir is the data of a line of service id.
func DataDir(root, id, line string) string { return filepath.Join(root, "services", id, "data", line) }

// LogFile is the log of service id.
func LogFile(root, id string) string { return filepath.Join(root, "log", id+".log") }

// PathsOf returns the paths of the installed version of k.
func PathsOf(root string, k *Kind, version string) Paths {
	line := k.LineOf(version)
	return Paths{Root: root, Dir: Dir(root, k.ID, version), Data: DataDir(root, k.ID, line), Log: LogFile(root, k.ID),
		Version: version, Line: line}
}

// Catalog is the state of every service (GET /v1/catalog).
type Catalog struct {
	CheckedAt  *time.Time `json:"checked_at"`
	CheckError string     `json:"check_error"`
	Services   []Entry    `json:"services"`
}

// Find returns the entry of id.
func (c Catalog) Find(id string) (Entry, bool) {
	for _, e := range c.Services {
		if e.ID == id {
			return e, true
		}
	}
	return Entry{}, false
}

// Entry is one service's state.
type Entry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
	Unavailable string `json:"unavailable"` // why it isn't available here
	Estimate    string `json:"estimate"`    // download size of the newest line, e.g. "about 170 MB download"
	Installed   string `json:"installed"`   // the active version, "" when none
	Line        string `json:"line"`        // of the active version
	Latest      string `json:"latest"`      // newest release of Line
	Update      bool   `json:"update"`      // Latest (or a newer build of it) can be installed
	Yanked      string `json:"yanked"`      // why the active build was withdrawn, "" when it wasn't
	// Port is the configured port, or for a service that isn't installed the one Flock suggests:
	// the default unless another service has it.
	Port        int         `json:"port"`
	DefaultPort int         `json:"default_port"`
	Lines       []LineState `json:"lines"`
	Job         *Job        `json:"job"`
}

// LineState is one line the channel offers (or that is installed or has data).
type LineState struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Latest     string `json:"latest"`
	Prerelease bool   `json:"prerelease"`
	Installed  bool   `json:"installed"`
	Version    string `json:"version"`            // the installed version, "" when not installed
	Active     bool   `json:"active"`             // the installed version is the one that runs
	Running    bool   `json:"running"`            // this line is configured to run (active or enabled)
	RunPort    int    `json:"run_port,omitempty"` // the port this line runs on, when running
	Update     bool   `json:"update"`             // Latest (or a newer build of it) can replace Version
	Yanked     string `json:"yanked"`             // why the installed build was withdrawn, "" when it wasn't
	HasData    bool   `json:"has_data"`
}

// Job is a running or failed install.
type Job struct {
	Action    string    `json:"action"` // install | update
	State     string    `json:"state"`  // running | failed
	Phase     string    `json:"phase"`  // downloading | installing
	Progress  float64   `json:"progress"`
	Error     string    `json:"error"`
	StartedAt time.Time `json:"started_at"`
	Version   string    `json:"version"`
	Line      string    `json:"line"`
}

// Manager runs one install job per service at a time.
type Manager struct {
	root     string
	kinds    []*Kind
	catalog  *binaries.Catalog
	platform string
	mutate   Mutate

	mu   sync.Mutex
	jobs map[string]*job
	// reserved holds the services whose lines are being enabled or disabled: no install starts
	// meanwhile, as it would write back the lines it read before.
	reserved map[string]bool
	base     context.Context
	wg       sync.WaitGroup
}

type job struct {
	Job
	cancel context.CancelFunc
}

// NewManager creates a manager for kinds installing from catalog under root. mutate edits
// config.json and applies it. A withdrawn (yanked) build is replaced by the next good one as soon
// as the manifest has it.
func NewManager(root string, kinds []*Kind, catalog *binaries.Catalog, mutate Mutate) *Manager {
	m := &Manager{root: root, kinds: kinds, catalog: catalog, platform: binaries.Platform(), mutate: mutate,
		jobs: map[string]*job{}, base: context.Background()}
	if catalog != nil {
		catalog.OnChange(m.replaceYanked)
	}
	return m
}

// Kinds returns the services of the catalog.
func (m *Manager) Kinds() []*Kind { return m.kinds }

// Kind returns the service id.
func (m *Manager) Kind(id string) (*Kind, error) {
	for _, k := range m.kinds {
		if k.ID == id {
			return k, nil
		}
	}
	return nil, fmt.Errorf("%w %q", ErrUnknown, id)
}

// LogPath is the output of a service's current or last install.
func (m *Manager) LogPath(id string) string {
	return filepath.Join(m.root, "log", id+"-install.log")
}

func (m *Manager) manifest() *binaries.Manifest {
	if m.catalog == nil {
		return nil
	}
	return m.catalog.Manifest()
}

// offers is the newest build of every line of k the manifest has for this platform.
func (m *Manager) offers(manifest *binaries.Manifest, k *Kind) map[string]binaries.Version {
	out := map[string]binaries.Version{}
	for _, v := range manifest.Versions(k.pkg(), m.platform) { // newest first
		if line := k.LineOf(v.Version); line != "" {
			if _, ok := out[line]; !ok {
				out[line] = v
			}
		}
	}
	return out
}

// Available reports whether the manifest offers k for this platform, and else why not.
func (m *Manager) Available(k *Kind) (bool, string) {
	if len(m.offers(m.manifest(), k)) > 0 {
		return true, ""
	}
	if k.Unavailable != "" {
		return false, k.Unavailable
	}
	return false, fmt.Sprintf("Flock publishes no %s build for this computer.", k.Name)
}

// Catalog returns every service's state without waiting on the network.
func (m *Manager) Catalog() Catalog {
	cfg, err := config.Load(m.root)
	if err != nil {
		cfg = config.Default()
	}
	manifest := m.manifest()
	out := Catalog{Services: []Entry{}}
	if m.catalog != nil {
		cs := m.catalog.Status()
		out.CheckedAt, out.CheckError = cs.CheckedAt, cs.CheckError
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.kinds {
		out.Services = append(out.Services, m.entry(manifest, k, cfg))
	}
	return out
}

// entry must be called with m.mu held.
func (m *Manager) entry(manifest *binaries.Manifest, k *Kind, cfg *config.Config) Entry {
	offers := m.offers(manifest, k)
	e := Entry{
		ID: k.ID, Name: k.Name, Category: k.Category, Description: k.Description,
		Available: len(offers) > 0, DefaultPort: k.DefaultPort, Lines: []LineState{},
	}
	if !e.Available {
		_, e.Unavailable = m.Available(k)
	}

	lines := map[string]bool{}
	for line := range offers {
		lines[line] = true
	}
	versions := installedLines(m.root, k)
	for line := range versions {
		lines[line] = true
	}
	if x, ok := cfg.Services.Extra(k.ID); ok && installed(m.root, k.ID, x.Version) {
		e.Installed, e.Line, e.Port = x.Version, k.LineOf(x.Version), x.Port
		versions[e.Line] = x.Version
		lines[e.Line] = true
		build := buildOf(m.root, k.ID, x.Version, cfg)
		if offer, ok := offers[e.Line]; ok {
			e.Latest = offer.Version
			e.Update = offer.Installable() && newer(offer.Version, offer.Build, x.Version, build)
		}
		e.Yanked = yankReason(manifest, m.platform, k, x.Version, build)
	} else {
		e.Port = SuggestPort(cfg, k.ID, k.DefaultPort)
	}
	if entries, err := os.ReadDir(filepath.Join(m.root, "services", k.ID, "data")); err == nil {
		for _, d := range entries {
			if d.IsDir() && hasData(filepath.Join(m.root, "services", k.ID, "data", d.Name())) {
				lines[d.Name()] = true
			}
		}
	}

	ids := make([]string, 0, len(lines))
	for line := range lines {
		ids = append(ids, line)
	}
	sort.Slice(ids, func(i, j int) bool { return binaries.CompareVersions(ids[i], ids[j]) > 0 })
	extraLines := map[string]config.LineRun{}
	if x, ok := cfg.Services.Extra(k.ID); ok {
		for l, lr := range x.Lines {
			extraLines[l] = lr
		}
	}
	for _, line := range ids {
		offer := offers[line]
		version := versions[line]
		state := LineState{
			ID: line, Label: line, Latest: offer.Version, Prerelease: offer.Prerelease, Installed: version != "", Version: version,
			Active: e.Installed != "" && e.Line == line, HasData: hasData(DataDir(m.root, k.ID, line)),
		}
		if state.Active {
			state.Running = true
			state.RunPort = e.Port
		} else if lr, ok := extraLines[line]; ok {
			state.Running = true
			state.RunPort = lr.Port
		}
		if version != "" {
			build := buildOf(m.root, k.ID, version, cfg)
			state.Update = offer.Version != "" && offer.Installable() && newer(offer.Version, offer.Build, version, build)
			state.Yanked = yankReason(manifest, m.platform, k, version, build)
		}
		e.Lines = append(e.Lines, state)
	}
	if newest, ok := offers[firstOffered(ids, offers)]; ok {
		e.Estimate = fmt.Sprintf("about %d MB download", max(1, newest.Size/1_000_000))
	}
	if j := m.jobs[k.ID]; j != nil {
		copied := j.Job
		e.Job = &copied
	}
	return e
}

// firstOffered is the newest line of ids the manifest offers.
func firstOffered(ids []string, offers map[string]binaries.Version) string {
	for _, id := range ids {
		if _, ok := offers[id]; ok {
			return id
		}
	}
	return ""
}

// newer reports whether version (build) is newer than the installed one: a later version, or a
// higher build of it. An install from before builds were recorded (build 0) counts as older.
func newer(version string, build int, installed string, installedBuild int) bool {
	if c := binaries.CompareVersions(version, installed); c != 0 {
		return c > 0
	}
	return build > installedBuild
}

// yankReason is why an installed build of k was withdrawn, or "".
func yankReason(manifest *binaries.Manifest, platform string, k *Kind, version string, build int) string {
	if build == 0 {
		return ""
	}
	for _, v := range manifest.Versions(k.pkg(), platform) {
		if v.Version == version {
			return v.YankReason(build)
		}
	}
	return ""
}

// installed reports whether version of service id is on disk.
func installed(root, id, version string) bool {
	_, err := os.Stat(Dir(root, id, version))
	return err == nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// installedLines returns the installed version of each line of k (the newest, should a line have
// more than one).
func installedLines(root string, k *Kind) map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(filepath.Join(root, "services", k.ID))
	for _, e := range entries {
		version := e.Name()
		if !e.IsDir() || version == "data" || strings.HasPrefix(version, ".") {
			continue
		}
		line := k.LineOf(version)
		if line == "" {
			continue
		}
		if current, ok := out[line]; !ok || binaries.CompareVersions(version, current) > 0 {
			out[line] = version
		}
	}
	return out
}

// buildFile records the manifest build of an installed version, in its directory.
const buildFile = ".flock-build"

// buildOf is the manifest build of an installed version of service id, 0 when unknown. Versions
// installed before builds were recorded there are known from the config when they are active.
func buildOf(root, id, version string, cfg *config.Config) int {
	if data, err := os.ReadFile(filepath.Join(Dir(root, id, version), buildFile)); err == nil {
		if build, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			return build
		}
	}
	if x, ok := cfg.Services.Extra(id); ok && x.Version == version {
		return x.Build
	}
	return 0
}

func hasData(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// SuggestPort returns port, or the next one up when another Flock service is configured for it
// or something else listens on it.
func SuggestPort(cfg *config.Config, id string, port int) int {
	used := cfg.UsedPorts(id)
	for p := port; p < port+100 && p <= 65535; p++ {
		if _, taken := used[p]; !taken && ports.Free("127.0.0.1", p) {
			return p
		}
	}
	return port
}

// Check fetches the manifest now.
func (m *Manager) Check(ctx context.Context) error {
	if m.catalog == nil {
		return errors.New("no package manifest")
	}
	_, err := m.catalog.Check(ctx)
	return err
}

// replaceYanked reinstalls every installed version whose build was withdrawn, when a good one
// exists (one per service at a time; the next manifest check takes the rest).
func (m *Manager) replaceYanked() {
	for _, e := range m.Catalog().Services {
		for _, l := range e.Lines {
			if l.Yanked != "" && l.Update && e.Job == nil {
				_ = m.Start(e.ID, l.ID, 0)
				break
			}
		}
	}
}

// Run cancels running jobs when ctx ends (the binaries catalog keeps the manifest fresh).
func (m *Manager) Run(ctx context.Context) {
	m.mu.Lock()
	m.base = ctx
	m.mu.Unlock()
	<-ctx.Done()
	m.mu.Lock()
	for _, j := range m.jobs {
		if j.cancel != nil {
			j.cancel()
		}
	}
	m.mu.Unlock()
}

// Start begins installing the newest build of line (the active line, else the newest, when "") in
// the background. It installs next to the other lines; the first one installed becomes the active
// one and runs on port (the suggested one when 0). Installing an installed line updates it (and
// restarts it when it is the active one). Each line keeps its own data.
func (m *Manager) Start(id, line string, port int) error {
	k, err := m.Kind(id)
	if err != nil {
		return err
	}
	offers := m.offers(m.manifest(), k)
	if len(offers) == 0 {
		why := k.Unavailable
		if why == "" {
			why = "the package manifest has no build of it for this computer"
		}
		return fmt.Errorf("%s is %w: %s", k.Name, ErrUnavailable, why)
	}
	cfg, err := config.Load(m.root)
	if err != nil {
		return err
	}
	current, isInstalled := cfg.Services.Extra(id)
	if line == "" {
		if isInstalled && offers[k.LineOf(current.Version)].Version != "" {
			line = k.LineOf(current.Version)
		} else {
			lines := make([]string, 0, len(offers))
			for l := range offers {
				lines = append(lines, l)
			}
			sort.Slice(lines, func(i, j int) bool { return binaries.CompareVersions(lines[i], lines[j]) > 0 })
			line = lines[0]
		}
	}
	offer, ok := offers[line]
	if !ok {
		return fmt.Errorf("%w: %s has no line %q", ErrInvalid, k.Name, line)
	}
	if !offer.Installable() {
		return fmt.Errorf("%s %s build %d was withdrawn: %s", k.Name, offer.Version, offer.Build, offer.YankReason(offer.Build))
	}
	// The port belongs to the service, not to a line: it is chosen with the first install.
	if isInstalled && current.Port != 0 {
		if port != 0 && port != current.Port {
			return fmt.Errorf("%w: %s runs on port %d; change the port of the service itself (Settings → Services)", ErrInvalid, k.Name, current.Port)
		}
		port = current.Port
	} else {
		if port == 0 {
			if port, err = suggestLinePort(cfg, m.kinds, k, id); err != nil {
				return err
			}
		}
		if err := CheckFree(m.root, port); err != nil {
			return err
		}
	}
	if err := checkLinePort(cfg, m.kinds, k, id, port); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[id]; (j != nil && j.State == "running") || m.reserved[id] {
		return fmt.Errorf("%w for %s", ErrBusy, k.Name)
	}
	action := "install"
	if installedLines(m.root, k)[line] != "" {
		action = "update"
	}
	ctx, cancel := context.WithCancel(m.base)
	j := &job{Job: Job{Action: action, State: "running", Phase: PhaseDownloading, Progress: -1,
		StartedAt: time.Now().UTC(), Version: offer.Version, Line: line}, cancel: cancel}
	m.jobs[id] = j

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		m.run(ctx, k, j, offer, port)
	}()
	return nil
}

// CheckFree fails when another program (not one of Flock's, which run from root) listens on port,
// saying how to free it.
func CheckFree(root string, port int) error {
	if taken := ports.Taken(port, root); taken != "" {
		return fmt.Errorf("%w: %s", ErrInvalid, taken)
	}
	return nil
}

// CheckPort fails when port is outside 1024–65535 or another Flock service is configured for it.
func CheckPort(cfg *config.Config, id string, port int) error {
	if port < 1024 || port > 65535 {
		return fmt.Errorf("%w: port must be between 1024 and 65535", ErrInvalid)
	}
	if other, taken := cfg.UsedPorts(id)[port]; taken {
		return fmt.Errorf("%w: port %d is used by Flock's %s service", ErrInvalid, port, other)
	}
	return nil
}

func (m *Manager) run(ctx context.Context, k *Kind, j *job, offer binaries.Version, port int) {
	_ = os.MkdirAll(filepath.Dir(m.LogPath(k.ID)), 0o700)
	var log io.Writer = io.Discard
	if f, err := os.Create(m.LogPath(k.ID)); err == nil {
		defer f.Close()
		log = f
	}
	set := func(phase string, progress float64) {
		m.mu.Lock()
		j.Phase, j.Progress = phase, progress
		m.mu.Unlock()
	}

	fmt.Fprintf(log, "[flock] %s %s %s, build %d, at %s\n", j.Action, k.Name, offer.Version, offer.Build, time.Now().Format(time.RFC3339))
	err := m.install(ctx, k, offer, port, log, set)

	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err != nil && ctx.Err() != nil && m.base.Err() == nil:
		fmt.Fprintln(log, "[flock] canceled")
		delete(m.jobs, k.ID)
	case err != nil:
		fmt.Fprintf(log, "[flock] failed: %v\n", err)
		j.State, j.Error = "failed", err.Error()
	default:
		fmt.Fprintf(log, "[flock] installed %s %s on port %d\n", k.Name, offer.Version, port)
		delete(m.jobs, k.ID)
	}
}

// install downloads a build next to the installed ones and removes the older builds of its line.
// It becomes the active version when there is none yet, or when it updates the active line.
func (m *Manager) install(ctx context.Context, k *Kind, offer binaries.Version, port int, log io.Writer, set func(string, float64)) error {
	parent := filepath.Join(m.root, "services", k.ID)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	fmt.Fprintf(log, "[flock] downloading %s\n", offer.URL)
	set(PhaseDownloading, 0)
	staged := filepath.Join(tmp, "out")
	err = binaries.Install(ctx, HTTPClient, offer.Entry, staged, func(done, total int64) {
		p := -1.0
		if total > 0 {
			p = float64(done) / float64(total)
		}
		set(PhaseDownloading, p)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "[flock] verified SHA-256 %s\n", offer.SHA256)
	set(PhaseInstalling, -1)
	if k.Prepare != nil {
		if err := k.Prepare(staged); err != nil {
			return err
		}
	}

	version, line := offer.Version, k.LineOf(offer.Version)
	cfg, err := config.Load(m.root)
	if err != nil {
		return err
	}
	active, hasActive := cfg.Services.Extra(k.ID)
	hasActive = hasActive && installed(m.root, k.ID, active.Version)
	activate := !hasActive || k.LineOf(active.Version) == line
	// The lines enabled next to the active one; the line installed here when it is one of them.
	lines := active.Lines
	enabled, isEnabled := lines[line]
	isEnabled = isEnabled && !activate

	// A reinstall (a new build of the same version) replaces it: when it is one that runs, stop
	// it first (Windows locks its files). The old build moves aside and comes back, with its
	// configuration, when the new one isn't installed after all.
	undo := func() {}
	dir := Dir(m.root, k.ID, version)
	if _, err := os.Stat(dir); err == nil {
		removeActive := hasActive && active.Version == version
		removeLine := isEnabled && enabled.Version == version
		wasRunning := cfg.Services.Running(k.ID)
		restore := func() {
			_ = m.mutate(func(cfg *config.Config) error {
				if removeActive {
					if _, ok := cfg.Services.Extra(k.ID); !ok {
						cfg.Services.SetExtra(k.ID, active)
						cfg.Services.SetRunning(k.ID, wasRunning)
					}
				}
				if removeLine {
					cfg.Services.SetLine(k.ID, line, enabled)
				}
				return nil
			})
		}
		if removeActive {
			err := m.mutate(func(cfg *config.Config) error {
				cfg.Services.RemoveExtra(k.ID)
				// Its enabled lines stop with it but keep their ports, so nothing else takes them
				// before it comes back.
				if len(active.Lines) > 0 {
					cfg.Services.SetExtra(k.ID, config.Extra{Lines: active.Lines})
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		if removeLine {
			if err := m.mutate(func(cfg *config.Config) error { cfg.Services.RemoveLine(k.ID, line); return nil }); err != nil {
				restore()
				return err
			}
		}
		previous := filepath.Join(tmp, "previous")
		if err := os.Rename(dir, previous); err != nil {
			restore()
			return err
		}
		undo = func() {
			_ = os.RemoveAll(dir)
			if os.Rename(previous, dir) == nil {
				restore()
			}
		}
	}
	if err := os.Rename(staged, dir); err != nil {
		undo()
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, buildFile), []byte(strconv.Itoa(offer.Build)), 0o644); err != nil {
		undo()
		return err
	}

	if activate {
		err = m.mutate(func(cfg *config.Config) error {
			if err := checkLinePort(cfg, m.kinds, k, k.ID, port); err != nil {
				return err
			}
			// The lines enabled next to it keep running. A reinstall removed the entry above, so
			// they come from the configuration read before it.
			keep := lines
			if x, ok := cfg.Services.Extra(k.ID); ok {
				keep = x.Lines
			}
			var runs map[string]config.LineRun
			for l, lr := range keep {
				if l == line {
					continue
				}
				if runs == nil {
					runs = map[string]config.LineRun{}
				}
				runs[l] = lr
			}
			cfg.Services.SetExtra(k.ID, config.Extra{Version: version, Build: offer.Build, Port: port, Lines: runs})
			cfg.Services.SetRunning(k.ID, true)
			return nil
		})
		if err != nil {
			undo()
			return err
		}
	} else if isEnabled {
		// An enabled line moves to the new version on its port before the old version goes.
		err = m.mutate(func(cfg *config.Config) error {
			cfg.Services.SetLine(k.ID, line, config.LineRun{Version: version, Build: offer.Build, Port: enabled.Port})
			return nil
		})
		if err != nil {
			undo()
			return err
		}
	}
	return removeVersions(m.root, k, func(v string) bool { return k.LineOf(v) == line && v != version })
}

// removeVersions deletes the installed versions of k that remove selects. Data and work
// directories stay.
func removeVersions(root string, k *Kind, remove func(version string) bool) error {
	entries, err := os.ReadDir(filepath.Join(root, "services", k.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "data" || strings.HasPrefix(e.Name(), ".") || k.LineOf(e.Name()) == "" || !remove(e.Name()) {
			continue
		}
		errs = append(errs, os.RemoveAll(filepath.Join(root, "services", k.ID, e.Name())))
	}
	return errors.Join(errs...)
}

// Cancel stops a running job; it disappears once the job has stopped.
func (m *Manager) Cancel(id string) error {
	if _, err := m.Kind(id); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[id]; j != nil && j.State == "running" {
		j.cancel()
	}
	return nil
}

// Dismiss forgets a failed job.
func (m *Manager) Dismiss(id string) error {
	if _, err := m.Kind(id); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[id]; j != nil && j.State != "running" {
		delete(m.jobs, id)
	}
	return nil
}

// idle returns k unless an install of it runs.
func (m *Manager) idle(id string) (*Kind, error) {
	k, err := m.Kind(id)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[id]; (j != nil && j.State == "running") || m.reserved[id] {
		return nil, fmt.Errorf("%w for %s", ErrBusy, k.Name)
	}
	return k, nil
}

// reserve is idle, and keeps installs of id from starting until release is called.
func (m *Manager) reserve(id string) (k *Kind, release func(), err error) {
	k, err = m.Kind(id)
	if err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[id]; (j != nil && j.State == "running") || m.reserved[id] {
		return nil, nil, fmt.Errorf("%w for %s", ErrBusy, k.Name)
	}
	if m.reserved == nil {
		m.reserved = map[string]bool{}
	}
	m.reserved[id] = true
	return k, func() {
		m.mu.Lock()
		delete(m.reserved, id)
		m.mu.Unlock()
	}, nil
}

// Activate makes an installed line the one that runs, on the service's port, and switches the
// service on. The other lines stay installed with their data.
func (m *Manager) Activate(id, line string) error {
	k, err := m.idle(id)
	if err != nil {
		return err
	}
	version := installedLines(m.root, k)[line]
	if version == "" {
		return fmt.Errorf("%w: %s %s is not installed", ErrInvalid, k.Name, line)
	}
	return m.mutate(func(cfg *config.Config) error {
		m.use(cfg, k, version)
		return nil
	})
}

// use makes version the active one of k (keeping the service's port) and switches it on.
func (m *Manager) use(cfg *config.Config, k *Kind, version string) {
	port := 0
	if x, ok := cfg.Services.Extra(k.ID); ok {
		port = x.Port
		// The config is all that knows the build of a version installed before builds were
		// recorded in its directory: record it before the config forgets.
		if x.Version != version && x.Build != 0 {
			if path := filepath.Join(Dir(m.root, k.ID, x.Version), buildFile); !exists(path) {
				_ = os.WriteFile(path, []byte(strconv.Itoa(x.Build)), 0o644)
			}
		}
	}
	if port == 0 {
		port = SuggestPort(cfg, k.ID, k.DefaultPort)
	}
	x, _ := cfg.Services.Extra(k.ID)
	lines := x.Lines
	newLine := k.LineOf(version)
	if lines != nil {
		delete(lines, newLine)
		if len(lines) == 0 {
			lines = nil
		}
	}
	cfg.Services.SetExtra(k.ID, config.Extra{Version: version, Build: buildOf(m.root, k.ID, version, cfg), Port: port, Lines: lines})
	cfg.Services.SetRunning(k.ID, true)
}

// Uninstall removes line of a service ("" for every line), and with deleteData its data too. When
// the active line goes, the newest other installed line takes over and is started.
func (m *Manager) Uninstall(id, line string, deleteData bool) error {
	k, err := m.idle(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.jobs, id)
	m.mu.Unlock()

	if line == "" {
		if err := m.mutate(func(cfg *config.Config) error { cfg.Services.RemoveExtra(id); return nil }); err != nil {
			return err
		}
		if deleteData {
			return os.RemoveAll(filepath.Join(m.root, "services", id))
		}
		return removeVersions(m.root, k, func(string) bool { return true })
	}

	versions := installedLines(m.root, k)
	if versions[line] == "" && !(deleteData && hasData(DataDir(m.root, id, line))) {
		return fmt.Errorf("%w: %s %s is not installed", ErrInvalid, k.Name, line)
	}
	// Stop it first (Windows locks the files of a running server).
	err = m.mutate(func(cfg *config.Config) error {
		cfg.Services.RemoveLine(id, line)
		x, ok := cfg.Services.Extra(id)
		if !ok || k.LineOf(x.Version) != line {
			return nil
		}
		next := ""
		for other, version := range versions {
			if other != line && (next == "" || binaries.CompareVersions(other, k.LineOf(next)) > 0) {
				next = version
			}
		}
		if next == "" {
			cfg.Services.RemoveExtra(id)
		} else {
			m.use(cfg, k, next)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := removeVersions(m.root, k, func(v string) bool { return k.LineOf(v) == line }); err != nil {
		return err
	}
	if deleteData {
		return os.RemoveAll(DataDir(m.root, id, line))
	}
	return nil
}

// Wait blocks until every job has finished (for tests and shutdown).
func (m *Manager) Wait() { m.wg.Wait() }

// Spec describes the server of installed service id on its configured port.
func Spec(root string, k *Kind, x config.Extra) (supervisor.Spec, error) {
	if !installed(root, k.ID, x.Version) {
		return supervisor.Spec{}, fmt.Errorf("version %s is not installed", x.Version)
	}
	p := PathsOf(root, k, x.Version)
	if p.Line == "" {
		return supervisor.Spec{}, fmt.Errorf("version %s is not one Flock offers", x.Version)
	}
	if err := os.MkdirAll(p.Data, 0o700); err != nil {
		return supervisor.Spec{}, err
	}
	spec, err := k.Spec(p, x.Port)
	if err != nil {
		return supervisor.Spec{}, err
	}
	spec.Name, spec.LogFile = k.ID, p.Log
	return spec, nil
}

// LineSpec describes the server of a non-active line of service k on its own port. The process
// name includes the line so the daemon can run it alongside the active one.
func LineSpec(root string, k *Kind, lr config.LineRun) (supervisor.Spec, error) {
	if !installed(root, k.ID, lr.Version) {
		return supervisor.Spec{}, fmt.Errorf("version %s is not installed", lr.Version)
	}
	p := PathsOf(root, k, lr.Version)
	if p.Line == "" {
		return supervisor.Spec{}, fmt.Errorf("version %s is not one Flock offers", lr.Version)
	}
	if err := os.MkdirAll(p.Data, 0o700); err != nil {
		return supervisor.Spec{}, err
	}
	p.Instance = p.Line
	spec, err := k.Spec(p, lr.Port)
	if err != nil {
		return supervisor.Spec{}, err
	}
	spec.Name = k.ID + "-" + p.Line
	spec.LogFile = LogFile(root, k.ID+"-"+p.Line)
	return spec, nil
}

// EnableLine makes an installed line run on its own port alongside the active line. The daemon
// starts it on the next config reload. This is the multi-version abstraction: any catalog service
// (MySQL, MariaDB, MongoDB, ...) can run several lines at once through this method.
func (m *Manager) EnableLine(id, line string, port int) error {
	k, release, err := m.reserve(id)
	if err != nil {
		return err
	}
	defer release()
	version := installedLines(m.root, k)[line]
	if version == "" {
		return fmt.Errorf("%w: %s %s is not installed", ErrInvalid, k.Name, line)
	}
	return m.mutate(func(cfg *config.Config) error {
		x, ok := cfg.Services.Extra(id)
		if !ok {
			return fmt.Errorf("%w: %s is not installed", ErrInvalid, k.Name)
		}
		if k.LineOf(x.Version) == line {
			return nil // already the active line
		}
		if port == 0 {
			if port, err = suggestLinePort(cfg, m.kinds, k, id+"-"+line); err != nil {
				return err
			}
		}
		if err := checkLinePort(cfg, m.kinds, k, id+"-"+line, port); err != nil {
			return err
		}
		build := buildOf(m.root, k.ID, version, cfg)
		cfg.Services.SetLine(id, line, config.LineRun{Version: version, Build: build, Port: port})
		cfg.Services.SetRunning(id, true)
		return nil
	})
}

// checkLinePort is CheckPort for lineID, k itself or a line of k, which also checks the ports the
// services of kinds listen on besides their own (AlsoPorts), and the other ports lineID listens on
// against every Flock service.
func checkLinePort(cfg *config.Config, kinds []*Kind, k *Kind, lineID string, port int) error {
	if err := CheckPort(cfg, lineID, port); err != nil {
		return err
	}
	used := cfg.UsedPorts(lineID)
	for _, o := range kinds {
		x, ok := cfg.Services.Extras[o.ID]
		if !ok || o.AlsoPorts == nil {
			continue
		}
		if x.Version != "" && o.ID != lineID {
			for _, q := range o.AlsoPorts(x.Port) {
				used[q] = o.ID
			}
		}
		for l, lr := range x.Lines {
			if o.ID+"-"+l != lineID {
				for _, q := range o.AlsoPorts(lr.Port) {
					used[q] = o.ID + "-" + l
				}
			}
		}
	}
	if other, taken := used[port]; taken {
		return fmt.Errorf("%w: port %d is used by Flock's %s service", ErrInvalid, port, other)
	}
	if k.AlsoPorts == nil {
		return nil
	}
	for _, q := range k.AlsoPorts(port) {
		if q < 1024 || q > 65535 {
			return fmt.Errorf("%w: %s on port %d also needs port %d, which must be between 1024 and 65535", ErrInvalid, k.Name, port, q)
		}
		if other, taken := used[q]; taken {
			return fmt.Errorf("%w: %s on port %d also needs port %d, which Flock's %s service uses", ErrInvalid, k.Name, port, q, other)
		}
	}
	return nil
}

// suggestLinePort is SuggestPort for lineID, k itself or a line of k, checking like checkLinePort
// and the ports in AlsoPorts too. It fails when none of the ports it tries is free.
func suggestLinePort(cfg *config.Config, kinds []*Kind, k *Kind, lineID string) (int, error) {
	for p := k.DefaultPort; p < k.DefaultPort+100 && p <= 65535; p++ {
		if checkLinePort(cfg, kinds, k, lineID, p) != nil || !ports.Free("127.0.0.1", p) {
			continue
		}
		free := true
		if k.AlsoPorts != nil {
			for _, q := range k.AlsoPorts(p) {
				free = free && ports.Free("127.0.0.1", q)
			}
		}
		if free {
			return p, nil
		}
	}
	return 0, fmt.Errorf("%w: no free port for %s near %d", ErrInvalid, k.Name, k.DefaultPort)
}

// DisableLine stops a running non-active line. Its install and data stay.
func (m *Manager) DisableLine(id, line string) error {
	// Like EnableLine: an install that runs would write the line back when it commits.
	_, release, err := m.reserve(id)
	if err != nil {
		return err
	}
	defer release()
	return m.mutate(func(cfg *config.Config) error {
		cfg.Services.RemoveLine(id, line)
		return nil
	})
}

// HTTPClient downloads the packages (tests replace it).
var HTTPClient = http.DefaultClient
