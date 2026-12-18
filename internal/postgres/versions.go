package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"flock/internal/binaries"
	"flock/internal/config"
	"flock/internal/ports"
)

// Errors of Manager operations; the API maps them to HTTP status codes.
var (
	ErrInvalidMajor = errors.New("invalid PostgreSQL version")
	ErrNotInstalled = errors.New("not installed")
	ErrBusy         = errors.New("another PostgreSQL operation is in progress")
	ErrPortTaken    = errors.New("PostgreSQL's port is taken")
	ErrInvalidPort  = errors.New("invalid port")
)

// Service is how the Manager changes and observes the PostgreSQL service: the daemon (through
// config.json and a reload) or, without a daemon, the CLI (config.json only).
type Service interface {
	// Active returns the configured server (an install ID, "" when none) and whether it should run.
	Active() (id string, enabled bool)
	// Apply makes id the configured server ("" for none), switches the service on when enable is
	// set, and applies the change (stopping the old process, starting the new one).
	Apply(id string, enable bool) error
	// Running reports whether Flock's postgres process is up.
	Running() bool
	// Port is the PostgreSQL port.
	Port() int
	// Live reports whether Apply starts processes (a daemon), so the Manager waits for them.
	Live() bool
	// Reload applies the current configuration again: the server restarts when its command line
	// changed, e.g. a preloaded extension was installed.
	Reload() error
}

// MultiService extends Service with multi-version support: running non-active majors alongside
// the active one, each on its own port. The daemon applies the change at once; without a daemon,
// the CLI only records it in config.json. EnableMajor picks a port for 0 and rejects an invalid
// or taken one (see ExtraPort).
type MultiService interface {
	Service
	EnableMajor(id string, port int) error
	// ReplaceMajor points an enabled non-active major at the build id on port, without switching
	// PostgreSQL on: an update keeps a stopped service stopped. It reports whether PostgreSQL is
	// switched on in the configuration it saved, so the caller knows whether the major starts.
	ReplaceMajor(id string, port int) (running bool, err error)
	DisableMajor(major string) error
	ExtraMajors() map[string]config.PGLineRun
}

// ExtraPort returns the port for major to run on next to the active one: port when it is valid
// and no other Flock service is configured on it, or, for 0, the first free port after PostgreSQL's.
// Call it in the same config change that stores the port.
func ExtraPort(cfg *config.Config, major string, port int) (int, error) {
	used := cfg.UsedPorts("postgres-" + major)
	if port == 0 {
		for p := cfg.Ports.Postgres + 1; p < cfg.Ports.Postgres+100 && p <= 65535; p++ {
			if _, taken := used[p]; !taken && ports.Free("127.0.0.1", p) {
				return p, nil
			}
		}
		return 0, fmt.Errorf("%w: no free port near %d", ErrPortTaken, cfg.Ports.Postgres)
	}
	if port < 1024 || port > 65535 {
		return 0, fmt.Errorf("%w: port must be between 1024 and 65535", ErrInvalidPort)
	}
	if other, taken := used[port]; taken {
		return 0, fmt.Errorf("%w: port %d is used by Flock's %s service", ErrPortTaken, port, other)
	}
	return port, nil
}

// Versions is the state of every offered or installed major (GET /v1/postgres/versions).
type Versions struct {
	Active     string         `json:"active"`
	Running    bool           `json:"running"`
	Enabled    bool           `json:"enabled"`
	Port       int            `json:"port"`
	CheckedAt  *time.Time     `json:"checked_at"`
	CheckError string         `json:"check_error"`
	Majors     []MajorVersion `json:"majors"`
}

// MajorVersion is one major line with what is installed of it.
type MajorVersion struct {
	Major      string   `json:"major"`
	Installed  string   `json:"installed"` // version, e.g. "18.6"
	Latest     string   `json:"latest"`    // newest version in the channel
	Update     bool     `json:"update"`    // Latest (or a newer build of it) can be installed
	Size       int64    `json:"size"`      // download size of Latest
	Prerelease bool     `json:"prerelease"`
	Yanked     string   `json:"yanked"` // why the installed build was withdrawn, "" when it wasn't
	Active     bool     `json:"active"`
	Running    bool     `json:"running"`            // this major is configured to run (active or enabled)
	RunPort    int      `json:"run_port,omitempty"` // the port this major runs on, when running
	HasData    bool     `json:"has_data"`
	DataSize   int64    `json:"data_size"`
	EOL        string   `json:"eol"`
	Busy       string   `json:"busy"`       // "" | "installing" | "updating" | "switching" | "uninstalling" | "enabling"
	Extensions []string `json:"extensions"` // names of the extensions installed for it
}

// Find returns the state of major.
func (v Versions) Find(major string) (MajorVersion, bool) {
	for _, m := range v.Majors {
		if m.Major == major {
			return m, true
		}
	}
	return MajorVersion{}, false
}

// ReadyTimeout is how long an operation waits for a (re)started postgres to accept connections.
var ReadyTimeout = 45 * time.Second

// Manager installs, updates, switches and removes PostgreSQL majors from the binaries manifest.
// One operation runs at a time: they all touch the single running server.
type Manager struct {
	Installer *Installer
	Catalog   *binaries.Catalog
	Service   Service
	platform  string

	op    chan struct{} // holds a token for the duration of an operation
	mu    sync.Mutex
	busy  map[string]string
	sizes map[string]sizeEntry
}

type sizeEntry struct {
	size int64
	at   time.Time
}

// NewManager creates a manager for the PostgreSQL installs under root. A withdrawn (yanked) build
// is replaced by the next good one as soon as the manifest has it.
func NewManager(root string, catalog *binaries.Catalog, service Service) *Manager {
	m := &Manager{Installer: NewInstaller(root), Catalog: catalog, Service: service, platform: binaries.Platform(), op: make(chan struct{}, 1)}
	if catalog != nil {
		catalog.OnChange(m.replaceYanked)
		catalog.OnChange(m.replaceYankedExtensions)
	}
	return m
}

func (m *Manager) root() string { return m.Installer.Root }

// InstalledIDs lists the installed builds ("18.6-build1"), newest first.
func InstalledIDs(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "services", "postgres"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if _, _, ok := ParseID(e.Name()); ok && Installed(root, e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Slice(ids, func(i, j int) bool { return Newer(ids[i], ids[j]) })
	return ids, nil
}

// installedByMajor maps each installed major to its build: the active one, else the newest.
func (m *Manager) installedByMajor(active string) map[string]string {
	ids, _ := InstalledIDs(m.root())
	out := map[string]string{}
	for _, id := range ids {
		if major := MajorOf(id); out[major] == "" {
			out[major] = id
		}
	}
	if active != "" && m.Installer.Installed(active) {
		out[MajorOf(active)] = active
	}
	return out
}

func (m *Manager) manifest() *binaries.Manifest {
	if m.Catalog == nil {
		return nil
	}
	return m.Catalog.Manifest()
}

// Check fetches the manifest now.
func (m *Manager) Check(ctx context.Context) error {
	if m.Catalog == nil {
		return errors.New("PostgreSQL isn't published for this platform")
	}
	_, err := m.Catalog.Check(ctx)
	return err
}

// Versions returns the state of every major the channel offers or that is installed or has
// data. It never waits on the network.
func (m *Manager) Versions() Versions {
	manifest := m.manifest()
	available := offers(manifest, m.platform)
	active, enabled := m.Service.Active()
	installed := m.installedByMajor(active)

	out := Versions{
		Active:  MajorOf(active),
		Running: m.Service.Running(),
		Enabled: enabled,
		Port:    m.Service.Port(),
		Majors:  []MajorVersion{},
	}
	if active != "" && !m.Installer.Installed(active) {
		out.Active = ""
	}
	if m.Catalog != nil {
		cs := m.Catalog.Status()
		out.CheckedAt, out.CheckError = cs.CheckedAt, cs.CheckError
	}

	majors := map[string]bool{}
	for major := range available {
		majors[major] = true
	}
	for major := range installed {
		majors[major] = true
	}
	if entries, err := os.ReadDir(DataRoot(m.root())); err == nil {
		for _, e := range entries {
			if majorPattern.MatchString(e.Name()) && HasCluster(DataDir(m.root(), e.Name())) {
				majors[e.Name()] = true
			}
		}
	}
	list := make([]string, 0, len(majors))
	for major := range majors {
		list = append(list, major)
	}
	sortMajors(list)

	var extras map[string]config.PGLineRun
	if ms, ok := m.Service.(MultiService); ok {
		extras = ms.ExtraMajors()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, major := range list {
		dir := DataDir(m.root(), major)
		v := MajorVersion{
			Major:      major,
			Installed:  VersionOf(installed[major]),
			Active:     major == out.Active,
			HasData:    HasCluster(dir),
			EOL:        EndOfLife[major],
			Busy:       m.busy[major],
			Extensions: InstalledExtensions(m.root(), major),
		}
		if v.Active {
			v.Running = true
			v.RunPort = out.Port
		} else if r, ok := extras[major]; ok {
			v.Running = true
			v.RunPort = r.Port
		}
		offer, ok := available[major]
		if ok {
			v.Latest, v.Size, v.Prerelease = offer.Version, offer.Size, offer.Prerelease
		}
		if id := installed[major]; id != "" {
			v.Yanked = m.yanked(manifest, id)
			v.Update = ok && offer.Installable() && Newer(ID(offer.Version, offer.Build), id)
		}
		if v.HasData {
			v.DataSize = m.dataSize(major, dir)
		}
		out.Majors = append(out.Majors, v)
	}
	return out
}

// yanked is why an installed build was withdrawn, or "".
func (m *Manager) yanked(manifest *binaries.Manifest, id string) string {
	version, build, _ := ParseID(id)
	for _, v := range manifest.Versions(Package, m.platform) {
		if v.Version == version {
			return v.YankReason(build)
		}
	}
	return ""
}

// replaceYanked updates every installed major whose build was withdrawn, when a good one exists.
func (m *Manager) replaceYanked() {
	for _, v := range m.Versions().Majors {
		if v.Yanked != "" && v.Update && v.Busy == "" {
			go func(major string) { _ = m.Update(context.Background(), major) }(v.Major)
		}
	}
}

// dataSize caches directory sizes for a while: UIs poll, and a big cluster has many files.
// Must be called with m.mu held.
func (m *Manager) dataSize(major, dir string) int64 {
	if m.sizes == nil {
		m.sizes = map[string]sizeEntry{}
	}
	if e, ok := m.sizes[major]; ok && time.Since(e.at) < 30*time.Second {
		return e.size
	}
	size := DirSize(dir)
	m.sizes[major] = sizeEntry{size: size, at: time.Now()}
	return size
}

// begin claims the operation lock for major, or fails with ErrBusy.
func (m *Manager) begin(major, what string) (func(), error) {
	if !majorPattern.MatchString(major) {
		return nil, fmt.Errorf("%w %q: give a major version like %s", ErrInvalidMajor, major, DefaultMajor)
	}
	return m.claim(context.Background(), major, what, false)
}

// claim takes the operation lock and marks key (a major, or "<major>/<extension>") busy. With
// wait, it waits for the operation that runs to end (key is "waiting" meanwhile); without, it
// fails with ErrBusy.
func (m *Manager) claim(ctx context.Context, key, what string, wait bool) (func(), error) {
	select {
	case m.op <- struct{}{}:
	default:
		if !wait {
			return nil, ErrBusy
		}
		m.setBusy(key, "waiting")
		select {
		case m.op <- struct{}{}:
		case <-ctx.Done():
			m.clearBusy(key)
			return nil, ctx.Err()
		}
	}
	m.setBusy(key, what)
	return func() {
		m.clearBusy(key)
		<-m.op
	}, nil
}

// latest returns the channel's newest build of major, fetching the manifest first.
func (m *Manager) latest(ctx context.Context, major string) (binaries.Version, error) {
	if m.Catalog == nil {
		return binaries.Version{}, errors.New("PostgreSQL isn't published for this platform")
	}
	manifest, err := m.Catalog.Check(ctx)
	if err != nil {
		return binaries.Version{}, fmt.Errorf("look up PostgreSQL versions: %w", err)
	}
	v, ok := offers(manifest, m.platform)[major]
	if !ok {
		return binaries.Version{}, fmt.Errorf("%w %s: no build of it is published for this platform", ErrInvalidMajor, major)
	}
	if !v.Installable() {
		return binaries.Version{}, fmt.Errorf("PostgreSQL %s build %d was withdrawn: %s", v.Version, v.Build, v.YankReason(v.Build))
	}
	return v, nil
}

// Install installs the newest build of major and, when no major is active yet, makes it the
// active one and starts it. Installing a major that is installed already updates it when the
// channel has a newer build, and does nothing otherwise. extensions are installed for it too,
// skipping those that have no build for major.
func (m *Manager) Install(ctx context.Context, major string, extensions ...string) error {
	done, err := m.begin(major, "installing")
	if err != nil {
		return err
	}
	defer done()

	latest, err := m.latest(ctx, major)
	if err != nil {
		return err
	}

	active, _ := m.Service.Active()
	if current := m.installedByMajor(active)[major]; current != "" {
		extErr := m.installExtensions(ctx, major, extensions)
		if !Newer(ID(latest.Version, latest.Build), current) {
			if extErr == nil {
				_, _, extErr = Link(m.root(), current)
			}
			return extErr
		}
		m.setBusy(major, "updating")
		return errors.Join(m.update(ctx, major, current, latest), extErr)
	}

	// The first major starts right away: say who holds the port before downloading.
	activate := active == "" || !m.Installer.Installed(active)
	if activate {
		if taken := ports.Taken(m.Service.Port(), m.root()); taken != "" {
			return fmt.Errorf("%w: %s", ErrPortTaken, taken)
		}
	}

	id, err := m.Installer.Install(ctx, latest)
	if err != nil {
		return err
	}
	// Before the server first starts, so a preloaded extension is in its command line.
	extErr := m.installExtensions(ctx, major, extensions)
	if activate {
		return errors.Join(m.activate(ctx, id, ""), extErr)
	}
	_, _, err = Link(m.root(), id)
	return errors.Join(err, extErr)
}

// Update installs the newest build of an installed major, restarts it when it is the active one,
// and then removes the older builds of that major. The data is kept.
func (m *Manager) Update(ctx context.Context, major string) error {
	done, err := m.begin(major, "updating")
	if err != nil {
		return err
	}
	defer done()

	active, _ := m.Service.Active()
	current := m.installedByMajor(active)[major]
	if current == "" {
		return fmt.Errorf("PostgreSQL %s is %w", major, ErrNotInstalled)
	}
	latest, err := m.latest(ctx, major)
	if err != nil {
		return err
	}
	if !Newer(ID(latest.Version, latest.Build), current) {
		return nil
	}
	return m.update(ctx, major, current, latest)
}

func (m *Manager) update(ctx context.Context, major, current string, latest binaries.Version) error {
	id, err := m.Installer.Install(ctx, latest)
	if err != nil {
		return err
	}

	active, enabled := m.Service.Active()
	if active == current {
		if err := m.prepare(id); err != nil {
			return err
		}
		if err := m.Service.Apply(id, false); err != nil {
			return err
		}
		if enabled {
			if err := m.waitReady(ctx); err != nil {
				// Go back to the build that worked; the new one is not kept.
				_ = m.Service.Apply(current, false)
				_ = os.RemoveAll(m.Installer.Dir(id))
				return fmt.Errorf("PostgreSQL %s did not start, so Flock kept %s: %w", VersionOf(id), VersionOf(current), err)
			}
		}
	} else if ms, ok := m.Service.(MultiService); ok {
		// A major enabled next to the active one moves to the new build on its port.
		if r, ok := ms.ExtraMajors()[major]; ok {
			if err := m.updateExtra(ctx, ms, id, r); err != nil {
				return err
			}
		}
	}
	m.removeOthers(major, id)
	return nil
}

// updateExtra switches the enabled non-active major of id from the build r runs to id, on r's
// port. When the new build doesn't come up, it goes back to r's and removes id. It waits for the
// new build only when PostgreSQL is still switched on as the replacement is saved: a stop that
// comes in meanwhile is kept, and the update finishes without starting the major.
func (m *Manager) updateExtra(ctx context.Context, ms MultiService, id string, r config.PGLineRun) error {
	undo := func(err error) error {
		// The new build stays while the configuration may still name it.
		if _, rerr := ms.ReplaceMajor(r.ID, r.Port); rerr != nil {
			return fmt.Errorf("PostgreSQL %s did not start, and Flock could not go back to %s: %w", VersionOf(id), VersionOf(r.ID), errors.Join(err, rerr))
		}
		_ = os.RemoveAll(m.Installer.Dir(id))
		return fmt.Errorf("PostgreSQL %s did not start, so Flock kept %s: %w", VersionOf(id), VersionOf(r.ID), err)
	}
	if err := m.prepare(id); err != nil {
		return err
	}
	running, err := ms.ReplaceMajor(id, r.Port)
	if err != nil {
		return undo(err)
	}
	if running {
		if err := m.waitPort(ctx, r.Port, nil); err != nil {
			return undo(err)
		}
	}
	return nil
}

func (m *Manager) setBusy(key, what string) {
	m.mu.Lock()
	if m.busy == nil {
		m.busy = map[string]string{}
	}
	m.busy[key] = what
	delete(m.sizes, key)
	m.mu.Unlock()
}

func (m *Manager) clearBusy(key string) {
	m.mu.Lock()
	delete(m.busy, key)
	delete(m.sizes, key)
	m.mu.Unlock()
}

// removeOthers deletes every installed build of major except keep.
func (m *Manager) removeOthers(major, keep string) {
	ids, _ := InstalledIDs(m.root())
	for _, id := range ids {
		if MajorOf(id) == major && id != keep {
			_ = os.RemoveAll(m.Installer.Dir(id))
		}
	}
}

// Activate makes an installed major the one that runs: it stops the current server, creates the
// major's cluster when it has none, starts it, and switches the service on.
func (m *Manager) Activate(ctx context.Context, major string) error {
	done, err := m.begin(major, "switching")
	if err != nil {
		return err
	}
	defer done()

	active, _ := m.Service.Active()
	id := m.installedByMajor(active)[major]
	if id == "" {
		return fmt.Errorf("PostgreSQL %s is %w", major, ErrNotInstalled)
	}
	previous := ""
	if active != id && m.Installer.Installed(active) {
		previous = active
	}
	return m.activate(ctx, id, previous)
}

// activate starts id; when it doesn't come up, previous (if any) is started again.
func (m *Manager) activate(ctx context.Context, id, previous string) error {
	if err := m.prepare(id); err != nil {
		return err
	}
	// A major enabled next to the active one stops before its cluster is started as the active one.
	if ms, ok := m.Service.(MultiService); ok {
		if err := ms.DisableMajor(MajorOf(id)); err != nil {
			return err
		}
	}
	if err := m.Service.Apply(id, true); err != nil {
		return err
	}
	if err := m.waitReady(ctx); err != nil {
		if previous != "" {
			_ = m.Service.Apply(previous, true)
			return fmt.Errorf("PostgreSQL %s did not start, so Flock switched back to %s: %w", MajorOf(id), MajorOf(previous), err)
		}
		return fmt.Errorf("PostgreSQL %s did not start: %w", MajorOf(id), err)
	}
	// A preloaded extension updated while another major ran: its databases still name the old version.
	return m.updateExtensionInDatabases(ctx, MajorOf(id))
}

// Uninstall removes the binaries of major, and its cluster when deleteData is set. When it was the
// active major, the newest other installed major takes over and is started.
func (m *Manager) Uninstall(ctx context.Context, major string, deleteData bool) error {
	done, err := m.begin(major, "uninstalling")
	if err != nil {
		return err
	}
	defer done()

	active, _ := m.Service.Active()
	installed := m.installedByMajor(active)
	if installed[major] == "" && !(deleteData && HasCluster(DataDir(m.root(), major))) {
		return fmt.Errorf("PostgreSQL %s is %w", major, ErrNotInstalled)
	}

	// Stop it first when it runs next to the active major (Windows locks the files of a running
	// server). This always applies the configuration, so a retry after a removal that was saved
	// but not applied still stops the process.
	ms, multi := m.Service.(MultiService)
	if multi {
		if err := ms.DisableMajor(major); err != nil {
			return err
		}
	}

	if active != "" && MajorOf(active) == major {
		var others []string
		for other := range installed {
			if other != major {
				others = append(others, other)
			}
		}
		sortMajors(others)
		next := ""
		if len(others) > 0 {
			next = installed[others[0]]
			if err := m.prepare(next); err != nil {
				return err
			}
			// When it ran next to this one, it stops there before it takes over its cluster.
			if multi {
				if err := ms.DisableMajor(others[0]); err != nil {
					return err
				}
			}
		}
		// The newest other major takes over and is started (switched on when it was off).
		if err := m.Service.Apply(next, next != ""); err != nil {
			return err
		}
		if next != "" {
			// The uninstall goes ahead either way; a server that doesn't start shows in the status.
			_ = m.waitReady(ctx)
		}
	}

	m.removeOthers(major, "")
	// Its extensions go with it; the custom folder stays, like its data.
	for _, e := range Extensions {
		_ = os.RemoveAll(filepath.Join(ExtensionsRoot(m.root()), e.Name, major))
	}
	if deleteData {
		if err := os.RemoveAll(DataDir(m.root(), major)); err != nil {
			return fmt.Errorf("delete the PostgreSQL %s data: %w", major, err)
		}
	}
	return nil
}

// EnableMajor makes an installed non-active major run on its own port alongside the active one.
// The daemon starts it on the next reload.
func (m *Manager) EnableMajor(ctx context.Context, major string, port int) error {
	done, err := m.begin(major, "enabling")
	if err != nil {
		return err
	}
	defer done()

	active, _ := m.Service.Active()
	id := m.installedByMajor(active)[major]
	if id == "" {
		return fmt.Errorf("PostgreSQL %s is %w", major, ErrNotInstalled)
	}
	if MajorOf(active) == major {
		return nil // already the active major
	}
	ms, ok := m.Service.(MultiService)
	if !ok {
		return errors.New("running several PostgreSQL versions is not supported here")
	}
	if err := m.prepare(id); err != nil {
		return err
	}
	if err := ms.EnableMajor(id, port); err != nil {
		return err
	}
	// Like activate: a preloaded extension updated while the major didn't run leaves its databases
	// naming the old version. They are updated on the major's own port once it answers.
	r, ok := ms.ExtraMajors()[major]
	if !ok || !m.Service.Live() || len(PreloadLibraries(m.root(), major)) == 0 {
		return nil
	}
	if err := m.waitPort(ctx, r.Port, nil); err != nil {
		return fmt.Errorf("PostgreSQL %s is enabled on port %d but did not start: %w", major, r.Port, err)
	}
	// A port asked for is only checked against Flock's configuration: another PostgreSQL may
	// answer on it. Its databases are not the major's to change.
	if err := servesCluster(ctx, r.Port, DataDir(m.root(), major)); err != nil {
		return fmt.Errorf("PostgreSQL %s is enabled on port %d, but %w", major, r.Port, err)
	}
	return m.updateExtensionInDatabasesOn(ctx, major, r.Port)
}

// servesCluster checks that the server on port runs the cluster in dataDir.
func servesCluster(ctx context.Context, port int, dataDir string) error {
	rows, err := query(ctx, port, "postgres", "SHOW data_directory")
	if err != nil {
		return fmt.Errorf("the server there could not be identified: %w", err)
	}
	if len(rows) != 1 || !sameDir(rows[0], dataDir) {
		return fmt.Errorf("the server there is not Flock's (its data directory is %q)", strings.Join(rows, ", "))
	}
	return nil
}

func sameDir(a, b string) bool {
	clean := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		p = filepath.Clean(p)
		if runtime.GOOS == "windows" {
			p = strings.ToLower(p)
		}
		return p
	}
	return clean(a) == clean(b)
}

// DisableMajor stops a running non-active major. Its install and data stay.
func (m *Manager) DisableMajor(ctx context.Context, major string) error {
	// Like the other operations, so an update can't bring back a major disabled while it runs.
	done, err := m.begin(major, "disabling")
	if err != nil {
		return err
	}
	defer done()

	ms, ok := m.Service.(MultiService)
	if !ok {
		return errors.New("running several PostgreSQL versions is not supported here")
	}
	return ms.DisableMajor(major)
}

// prepare makes sure id's major has a cluster, so a failing initdb is reported to the caller
// instead of only as a daemon warning, and that its extensions are linked into it.
func (m *Manager) prepare(id string) error {
	if err := InitDB(m.Installer.BinDir(id), DataDir(m.root(), MajorOf(id))); err != nil {
		return err
	}
	_, _, err := Link(m.root(), id)
	return err
}

// waitReady waits until the service's postgres runs and accepts connections.
func (m *Manager) waitReady(ctx context.Context) error {
	return m.waitPort(ctx, m.Service.Port(), m.Service.Running)
}

// waitPort waits until a server answers on port; up, when set, reports whether its process runs.
func (m *Manager) waitPort(ctx context.Context, port int, up func() bool) error {
	if !m.Service.Live() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, ReadyTimeout)
	defer cancel()
	var lastErr error = errors.New("not running")
	for {
		if up == nil || up() {
			pingCtx, pingCancel := context.WithTimeout(ctx, 3*time.Second)
			lastErr = Exec(pingCtx, port, "postgres", "SELECT 1")
			pingCancel()
			if lastErr == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%v (see `flock logs postgres`)", lastErr)
		case <-time.After(250 * time.Millisecond):
		}
	}
}
