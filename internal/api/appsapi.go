package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"flock/internal/apps"
	"flock/internal/config"
)

// AppsDatabases maps daemon services into the database descriptors apps.Create expects.
func AppsDatabases(services []Service) []apps.Database {
	out := make([]apps.Database, len(services))
	for i, s := range services {
		out[i] = apps.Database{
			ID: s.ID, Name: s.Name, Version: s.Version, Port: s.Port,
			Installed: s.Installed, Running: s.Running,
		}
	}
	return out
}

// AppTemplate is a template New App offers (see apps.Template). SiteType is the key of the type of
// site it makes, RequiresDB whether it takes a running database service. Downloads names what its
// first app has Flock download before it is made, which takes a few minutes: a toolchain that isn't
// installed yet ("Rust"), "" when there is nothing.
type AppTemplate struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	SiteType   string `json:"site_type"`
	RequiresDB bool   `json:"requires_db"`
	Downloads  string `json:"downloads,omitempty"`
}

// AppTemplates are the templates, in the order they are offered, for the Flock in root.
func AppTemplates(root string) []AppTemplate {
	out := make([]AppTemplate, 0, len(apps.All()))
	for _, t := range apps.All() {
		_, db := t.(apps.Databased)
		out = append(out, AppTemplate{
			Key: t.Key(), Name: t.Name(), SiteType: t.SiteType(), RequiresDB: db,
			Downloads: strings.Join(apps.Downloads(t, root, os.Getenv("PATH")), ", "),
		})
	}
	return out
}

func registerApps(mux *http.ServeMux, b Backend) {
	mux.HandleFunc("GET /v1/apps/templates", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, struct {
			Templates []AppTemplate `json:"templates"`
		}{Templates: AppTemplates(b.Root())})
	})

	// Starts the creation and answers with it running: it is followed at GET /v1/apps/{name}. What
	// is wrong with the request is answered right away.
	jobs := apps.NewJobs()
	mux.HandleFunc("POST /v1/apps", func(w http.ResponseWriter, r *http.Request) {
		var body AppCreate
		if err := decodeBody(r, &body); err != nil {
			writeError(w, statusFor(err), err)
			return
		}

		job, err := jobs.Start(apps.CreateRequest{
			Root: b.Root(), Name: body.Name, ParentDir: body.ParentDir, Template: body.Template,
			DBService: body.DBService, PHP: body.PHP, Secured: body.Secured,
			BinDirs: []string{filepath.Join(b.Root(), "bin")},
			Services: func(context.Context) ([]apps.Database, error) {
				return AppsDatabases(b.Services()), nil
			},
			SaveSite: func(site config.Site) error {
				return b.Mutate(func(live *config.Config) error {
					if existing, ok := live.FindSite(site.Name); ok && (!existing.Parked || !apps.SamePath(existing.Path, site.Path)) {
						return invalid("a site named %q already exists; choose another project name", site.Name)
					}
					if err := live.Upsert(site); err != nil {
						return invalid("%v", err)
					}
					return nil
				})
			},
		})
		switch {
		case errors.Is(err, apps.ErrInvalid):
			writeError(w, http.StatusBadRequest, err)
		case errors.Is(err, apps.ErrBusy):
			writeError(w, http.StatusConflict, err)
		case err != nil:
			writeError(w, statusFor(err), err)
		default:
			writeJSON(w, http.StatusOK, job)
		}
	})
	mux.HandleFunc("GET /v1/apps/{name}", func(w http.ResponseWriter, r *http.Request) {
		job, ok := jobs.Status(r.PathValue("name"))
		if !ok {
			writeError(w, http.StatusNotFound, errors.New("Flock isn't creating an app of this name"))
			return
		}
		writeJSON(w, http.StatusOK, job)
	})
	// Cancels a creation that runs: it then fails as cancelled, and what it made is removed.
	mux.HandleFunc("DELETE /v1/apps/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !jobs.Cancel(name) {
			writeError(w, http.StatusNotFound, errors.New("Flock isn't creating an app of this name"))
			return
		}
		// The creation as it is now: it ends as cancelled once its template has stopped.
		job, _ := jobs.Status(name)
		writeJSON(w, http.StatusOK, job)
	})
}

// AppCreate asks for a new app: a folder Name in ParentDir made from Template ("" for the
// default), served as a site. PHP is the version of a PHP site, DBService the service of a
// template that takes a database; both "" for the default.
type AppCreate struct {
	Name      string `json:"name"`
	ParentDir string `json:"parent_dir"`
	Template  string `json:"template,omitempty"`
	DBService string `json:"db_service,omitempty"`
	PHP       string `json:"php,omitempty"`
	Secured   bool   `json:"secured,omitempty"`
}

// AppJob is the creation of an app (see apps.Status).
type AppJob = apps.Status

// AppTemplates are the templates the daemon offers.
func (c *Client) AppTemplates(ctx context.Context) ([]AppTemplate, error) {
	var out struct {
		Templates []AppTemplate `json:"templates"`
	}
	err := c.get(ctx, "/v1/apps/templates", &out)
	return out.Templates, err
}

// CreateApp starts the creation of an app, which is then followed with AppJob.
func (c *Client) CreateApp(ctx context.Context, req AppCreate) (AppJob, error) {
	var out AppJob
	err := c.send(ctx, http.MethodPost, "/v1/apps", req, &out)
	return out, err
}

// AppJob is the creation of the app whose site has a name.
func (c *Client) AppJob(ctx context.Context, name string) (AppJob, error) {
	var out AppJob
	err := c.get(ctx, "/v1/apps/"+url.PathEscape(name), &out)
	return out, err
}

// CancelApp cancels the creation of the app whose site has a name.
func (c *Client) CancelApp(ctx context.Context, name string) error {
	var job AppJob
	return c.send(ctx, http.MethodDelete, "/v1/apps/"+url.PathEscape(name), nil, &job)
}
