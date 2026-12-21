// Package apps makes new projects from templates (see Template) and registers them as Flock sites.
package apps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"flock/internal/catalog"
	"flock/internal/config"
	"flock/internal/php"
	"flock/internal/sitetype"
)

var (
	// ErrInvalid marks a bad project name, unknown template, destination conflict, or missing DB prerequisite.
	ErrInvalid = errors.New("invalid app request")
	// ErrDownload marks a template download or archive extraction failure.
	ErrDownload = errors.New("template download failed")
)

// Database describes a background database service available for app creation.
type Database struct {
	ID        string
	Name      string
	Version   string
	Port      int
	Installed bool
	Running   bool
}

// CreateRequest describes an application to create and register as a Flock site.
type CreateRequest struct {
	Root      string
	Name      string
	ParentDir string
	// Template is a template's key, "" for Default.
	Template string
	// DBService picks the service of a template that takes a database, "" for the first that runs.
	DBService string
	// PHP is the site's PHP version, for a template that makes a PHP site.
	PHP     string
	Secured bool
	// BinDirs go first on PATH for the commands the template runs; Log is told what it does, and
	// Step each step as it starts (see the Step constants).
	BinDirs  []string
	Log      io.Writer
	Step     func(string)
	Services func(context.Context) ([]Database, error)
	SaveSite func(config.Site) error
}

// CreateResult reports the site and optional database set up by Create.
type CreateResult struct {
	Site     config.Site
	Database Database
	// Configured is the file the template wrote the database's settings to, "" for none.
	Configured string
}

// Steps of a creation, as CreateRequest.Step is told them. A template names its own.
const (
	StepLaravel   = "creating the Laravel app"
	StepProject   = "setting up the project"
	StepComposer  = "installing PHP packages"
	StepJS        = "installing JS packages"
	StepCompile   = "compiling the app"
	StepAssets    = "building the assets"
	StepWordPress = "downloading WordPress"
	StepDatabase  = "creating the database"
	StepSite      = "adding the site"
)

// Plan is a creation that was checked and can run: what it makes hasn't been touched yet.
type Plan struct {
	Site     config.Site
	Template Template
	req      CreateRequest
	job      Job
	database Database
}

// Create checks the request and runs it (see Prepare and Plan.Run).
func Create(ctx context.Context, req CreateRequest) (CreateResult, error) {
	plan, err := Prepare(ctx, req)
	if err != nil {
		return CreateResult{}, err
	}
	return plan.Run(ctx)
}

// Prepare checks the request without making anything: the name, the destination, the template and
// what it takes (a PHP version that is installed, a database service that runs). What is wrong
// with it is an ErrInvalid.
func Prepare(ctx context.Context, req CreateRequest) (*Plan, error) {
	plan, err := prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	return &plan, nil
}

func prepare(ctx context.Context, req CreateRequest) (Plan, error) {
	type CreateResult = Plan // what is wrong is returned with an empty plan
	name, err := ValidateName(req.Name)
	if err != nil {
		return CreateResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	parentDir := strings.TrimSpace(req.ParentDir)
	if !filepath.IsAbs(parentDir) {
		return CreateResult{}, fmt.Errorf("%w: parent directory must be absolute", ErrInvalid)
	}
	parentDir = filepath.Clean(parentDir)
	if info, err := os.Stat(parentDir); err != nil || !info.IsDir() {
		return CreateResult{}, fmt.Errorf("%w: %s is not a directory", ErrInvalid, parentDir)
	}

	tmpl, err := Find(req.Template)
	if err != nil {
		return CreateResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	databased, takesDB := tmpl.(Databased)
	if req.DBService != "" && !takesDB {
		return CreateResult{}, fmt.Errorf("%w: the %s template doesn't take a database", ErrInvalid, tmpl.Key())
	}

	path := filepath.Join(parentDir, req.Name)
	if _, err := os.Lstat(path); err == nil {
		return CreateResult{}, fmt.Errorf("%w: destination %s already exists", ErrInvalid, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return CreateResult{}, err
	}

	if req.PHP != "" {
		if tmpl.SiteType() != sitetype.PHP {
			return CreateResult{}, fmt.Errorf("%w: the %s template doesn't make a PHP site, so it takes no PHP version", ErrInvalid, tmpl.Key())
		}
		installed, err := php.Installed(req.Root)
		if err != nil {
			return CreateResult{}, err
		}
		if !slices.Contains(installed, req.PHP) {
			return CreateResult{}, fmt.Errorf("%w: PHP %s is not installed", ErrInvalid, req.PHP)
		}
	}

	site := config.Site{Name: name, Path: path, PHP: req.PHP, Secured: req.Secured}
	cfg, err := config.Load(req.Root)
	if err != nil {
		return CreateResult{}, err
	}
	if _, ok := cfg.FindSite(name); ok {
		return CreateResult{}, fmt.Errorf("%w: a site named %q already exists; choose another project name", ErrInvalid, name)
	}
	if err := cfg.Upsert(site); err != nil {
		return CreateResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	scheme := "http"
	if site.Secured {
		scheme = "https"
	}

	var dbSvc Database
	if takesDB {
		if req.Services == nil {
			return CreateResult{}, noDatabase(databased.Engines())
		}
		services, err := req.Services(ctx)
		if err != nil {
			return CreateResult{}, err
		}
		dbSvc, err = SelectDatabase(services, databased.Engines(), req.DBService)
		if err != nil {
			return CreateResult{}, err
		}
	}

	step := req.Step
	if step == nil {
		step = func(string) {}
	}
	job := Job{Root: req.Root, Dir: path, Origin: scheme + "://" + cfg.Domain(site), BinDirs: req.BinDirs, Log: req.Log, Step: step}
	return Plan{Site: site, Template: tmpl, req: req, job: job, database: dbSvc}, nil
}

// Run has the template make the project folder, creates the database of a template that takes
// one, and persists the site through SaveSite. A project that isn't finished is removed; one whose
// site couldn't be saved is kept, and the error names it.
func (p *Plan) Run(ctx context.Context) (CreateResult, error) {
	path, name := p.Site.Path, p.Site.Name
	if err := p.Template.Create(ctx, p.job); err != nil {
		_ = os.RemoveAll(path)
		return CreateResult{}, err
	}

	var configured string
	if databased, ok := p.Template.(Databased); ok {
		p.job.step(StepDatabase)
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := catalog.CreateDatabase(dbCtx, p.req.Root, p.database.ID, p.database.Version, p.database.Port, name); err != nil {
			_ = os.RemoveAll(path)
			return CreateResult{}, fmt.Errorf("creating database %s failed: %w", name, err)
		}
		var err error
		if configured, err = databased.UseDatabase(path, name, p.database.Port); err != nil {
			_ = os.RemoveAll(path)
			return CreateResult{}, fmt.Errorf("configuring the database failed: %w", err)
		}
	}

	if p.req.SaveSite != nil {
		p.job.step(StepSite)
		if err := p.req.SaveSite(p.Site); err != nil {
			return CreateResult{}, fmt.Errorf("project created at %s, but %w", path, err)
		}
	}
	return CreateResult{Site: p.Site, Database: p.database, Configured: configured}, nil
}

// ValidateName checks a project folder name and returns its normalized site hostname.
func ValidateName(folder string) (string, error) {
	name := config.SiteName(folder)
	if folder == "" || folder == "." || folder == ".." ||
		strings.ContainsAny(folder, `/\:*?"<>|`) || strings.TrimSpace(folder) != folder ||
		strings.HasSuffix(folder, ".") || isReservedName(folder) || name == "" || len(name) > 63 {
		return "", fmt.Errorf("%q is not a valid project name: use a single folder name that produces a hostname of 1-63 characters", folder)
	}
	return name, nil
}

func isReservedName(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	switch strings.ToUpper(stem) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// SamePath reports whether paths a and b refer to the same directory path.
func SamePath(a, b string) bool {
	cleanA, cleanB := filepath.Clean(a), filepath.Clean(b)
	if cleanA == cleanB || (runtime.GOOS == "windows" && strings.EqualFold(cleanA, cleanB)) {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// SelectDatabase chooses a running service of engines (the preferred first): the one asked for,
// or the first that runs.
func SelectDatabase(services []Database, engines []string, dbService string) (Database, error) {
	if dbService != "" {
		dbID := strings.ToLower(strings.TrimSpace(dbService))
		if !slices.Contains(engines, dbID) {
			return Database{}, fmt.Errorf("%w: unsupported database service %q: use %s", ErrInvalid, dbService, strings.Join(engines, " or "))
		}
		i := slices.IndexFunc(services, func(x Database) bool { return x.ID == dbID })
		switch {
		case i < 0 || !services[i].Installed:
			return Database{}, fmt.Errorf("%w: %s isn't installed: install it with `flock services install %s`", ErrInvalid, dbID, dbID)
		case !services[i].Running:
			return Database{}, fmt.Errorf("%w: %s isn't running: start it in the Flock app", ErrInvalid, services[i].Name)
		}
		return services[i], nil
	}
	for _, id := range engines {
		i := slices.IndexFunc(services, func(x Database) bool { return x.ID == id })
		if i >= 0 && services[i].Installed && services[i].Running {
			return services[i], nil
		}
	}
	return Database{}, noDatabase(engines)
}

func noDatabase(engines []string) error {
	return fmt.Errorf("%w: no running database service found: install or start %s", ErrInvalid, strings.Join(engines, " or "))
}
