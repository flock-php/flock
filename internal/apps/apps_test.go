package apps

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"flock/internal/config"
	"flock/internal/golang"
	"flock/internal/php"
	"flock/internal/rust"
)

func TestFind(t *testing.T) {
	if got := Keys(); strings.Join(got, ",") != "laravel,laravel-rust,laravel-go,wordpress,empty" {
		t.Fatalf("unexpected templates: %v", got)
	}
	for key, siteType := range map[string]string{"": "php", " Laravel ": "php", "laravel-rust": "rust", "laravel-go": "go", "wordpress": "php", "empty": "php"} {
		tmpl, err := Find(key)
		if err != nil || tmpl.SiteType() != siteType {
			t.Fatalf("Find(%q) = %v, %v; want a %s site", key, tmpl, err, siteType)
		}
	}
	if _, err := Find("php"); err == nil || !strings.Contains(err.Error(), "laravel, laravel-rust") {
		t.Fatalf("expected an unknown template to be refused with the list, got %v", err)
	}
	if _, ok := any(wordpress{}).(Databased); !ok {
		t.Fatal("wordpress takes a database")
	}
	if _, ok := any(empty{}).(Databased); ok {
		t.Fatal("empty takes no database")
	}
}

func TestConfigureWPConfig(t *testing.T) {
	sample := strings.Join([]string{
		"<?php",
		"define( 'DB_NAME', 'database_name_here' );",
		"define( 'DB_USER', 'username_here' );",
		"define( 'DB_PASSWORD', 'password_here' );",
		"define( 'DB_HOST', 'localhost' );",
		"define( 'AUTH_KEY', 'put your unique phrase here' );",
		"define( 'SECURE_AUTH_KEY', 'put your unique phrase here' );",
		"define( 'LOGGED_IN_KEY', 'put your unique phrase here' );",
		"define( 'NONCE_KEY', 'put your unique phrase here' );",
		"define( 'AUTH_SALT', 'put your unique phrase here' );",
		"define( 'SECURE_AUTH_SALT', 'put your unique phrase here' );",
		"define( 'LOGGED_IN_SALT', 'put your unique phrase here' );",
		"define( 'NONCE_SALT', 'put your unique phrase here' );",
	}, "\n")

	t.Run("writes-wp-config", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "wp-config-sample.php"), []byte(sample), 0o644); err != nil {
			t.Fatal(err)
		}
		ok, err := ConfigureWPConfig(dir, "my-blog", 3307)
		if err != nil || !ok {
			t.Fatalf("expected wp-config.php to be configured, got ok=%v err=%v", ok, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "wp-config.php"))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"define( 'DB_NAME', 'my-blog' );",
			"define( 'DB_USER', 'root' );",
			"define( 'DB_PASSWORD', '' );",
			"define( 'DB_HOST', '127.0.0.1:3307' );",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in wp-config.php:\n%s", want, got)
			}
		}
		if strings.Contains(got, "put your unique phrase here") {
			t.Fatalf("unreplaced salt placeholder in wp-config.php")
		}
	})

	t.Run("no-sample-skips", func(t *testing.T) {
		ok, err := ConfigureWPConfig(t.TempDir(), "my-blog", 3306)
		if err != nil || ok {
			t.Fatalf("expected (false, nil), got (%v, %v)", ok, err)
		}
	})

	t.Run("preserves-existing-wp-config", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "wp-config-sample.php"), []byte(sample), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wp-config.php"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		ok, err := ConfigureWPConfig(dir, "my-blog", 3306)
		if err != nil || ok {
			t.Fatalf("expected (false, nil), got (%v, %v)", ok, err)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "wp-config.php"))
		if string(data) != "keep" {
			t.Fatalf("existing wp-config.php was overwritten: %q", data)
		}
	})

	t.Run("custom-sample-skips-gracefully", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "wp-config-sample.php"), []byte("<?php // custom"), 0o644); err != nil {
			t.Fatal(err)
		}
		ok, err := ConfigureWPConfig(dir, "my-blog", 3306)
		if err != nil || ok {
			t.Fatalf("expected (false, nil), got (%v, %v)", ok, err)
		}
	})

	t.Run("handles-placeholder-named-database", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "wp-config-sample.php"), []byte(sample), 0o644); err != nil {
			t.Fatal(err)
		}
		ok, err := ConfigureWPConfig(dir, "localhost", 3307)
		if err != nil || !ok {
			t.Fatalf("expected wp-config.php to be configured for localhost, got ok=%v err=%v", ok, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "wp-config.php"))
		if err != nil {
			t.Fatal(err)
		}
		got := string(data)
		for _, want := range []string{
			"define( 'DB_NAME', 'localhost' );",
			"define( 'DB_USER', 'root' );",
			"define( 'DB_PASSWORD', '' );",
			"define( 'DB_HOST', '127.0.0.1:3307' );",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in wp-config.php:\n%s", want, got)
			}
		}
	})
}

func TestValidateNameRejectsWindowsInvalidCharacters(t *testing.T) {
	for _, bad := range []string{"foo*", "foo?", "foo<bar", "foo>bar", `foo"bar`, "foo|bar", "foo:bar", "CON", "prn", "aux", "nul", "com1", "lpt9"} {
		if _, err := ValidateName(bad); err == nil {
			t.Fatalf("expected ValidateName(%q) to fail", bad)
		}
	}
	if got, err := ValidateName("my_app_2"); err != nil || got != "my-app-2" {
		t.Fatalf("ValidateName(my_app_2) = (%q, %v)", got, err)
	}
}

func TestSamePathComparesIdentities(t *testing.T) {
	dir := t.TempDir()
	if !SamePath(dir, dir) {
		t.Fatal("expected identical paths to match")
	}
	if !SamePath(filepath.Join(dir, "A"), filepath.Join(dir, "a")) {
		// on Windows it should match
		if os.PathSeparator == '\\' {
			t.Fatal("expected case-insensitive match on Windows")
		}
	}
}

func TestCreateRejectsUninstalledPHP(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()

	_, err := Create(context.Background(), CreateRequest{
		Root:      root,
		Name:      "bad-php",
		ParentDir: parent,
		Template:  "empty",
		PHP:       "9.9",
	})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "PHP 9.9 is not installed") {
		t.Fatalf("expected ErrInvalid for uninstalled PHP, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(parent, "bad-php")); !os.IsNotExist(statErr) {
		t.Fatalf("expected destination not to be created: %v", statErr)
	}

	bin := php.Binary(root, "8.4")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Create(context.Background(), CreateRequest{
		Root:      root,
		Name:      "ok-php",
		ParentDir: parent,
		Template:  "empty",
		PHP:       "8.4",
	})
	if err != nil || res.Site.PHP != "8.4" {
		t.Fatalf("expected installed PHP 8.4 to succeed, got %+v, err=%v", res, err)
	}
}

func TestCreateSaveSiteErrorIncludesProjectPath(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	sentinel := errors.New("save conflict")
	target := filepath.Join(parent, "my-app")

	_, err := Create(context.Background(), CreateRequest{
		Root:      root,
		Name:      "my-app",
		ParentDir: parent,
		Template:  "empty",
		SaveSite: func(config.Site) error {
			return sentinel
		},
	})
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "project created at "+target+", but save conflict") {
		t.Fatalf("expected created path and wrapped error, got %v", err)
	}
	if _, statErr := os.Stat(target); statErr != nil {
		t.Fatalf("expected created project directory to remain on disk: %v", statErr)
	}
}

func TestCreateCleansUpPublishedDirWhenDatabaseSetupFails(t *testing.T) {
	serveWordPress(t)
	root, parent := t.TempDir(), t.TempDir()
	target := filepath.Join(parent, "my-blog")

	_, err := Create(context.Background(), CreateRequest{
		Root:      root,
		Name:      "my-blog",
		ParentDir: parent,
		Template:  "wordpress",
		Services: func(context.Context) ([]Database, error) {
			return []Database{{ID: "mysql", Name: "MySQL", Version: "8.4.11", Port: 3307, Installed: true, Running: true}}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "creating database my-blog failed") {
		t.Fatalf("expected database setup error, got %v", err)
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("expected published directory to be removed on database failure, got %v", statErr)
	}
}

// serveWordPress serves an archive shaped like WordPress's (one top-level folder, the sample
// config) as WordPressURL for the test.
func serveWordPress(t *testing.T) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{
		"wordpress/index.php":            "<?php\n",
		"wordpress/wp-config-sample.php": "<?php\ndefine( 'DB_NAME', 'database_name_here' );\ndefine( 'DB_USER', 'username_here' );\ndefine( 'DB_PASSWORD', 'password_here' );\ndefine( 'DB_HOST', 'localhost' );\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(buf.Bytes()) }))
	t.Cleanup(srv.Close)
	old := WordPressURL
	WordPressURL = srv.URL + "/latest.tar.gz"
	t.Cleanup(func() { WordPressURL = old })
}

func TestWordPressTemplate(t *testing.T) {
	serveWordPress(t)
	dir := filepath.Join(t.TempDir(), "blog")
	if err := (wordpress{}).Create(context.Background(), Job{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "index.php")); err != nil {
		t.Fatalf("expected WordPress without its top-level folder: %v", err)
	}
	file, err := (wordpress{}).UseDatabase(dir, "blog", 3307)
	if err != nil || file != "wp-config.php" {
		t.Fatalf("UseDatabase = %q, %v", file, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "wp-config.php"))
	if err != nil || !strings.Contains(string(data), "'DB_NAME', 'blog'") || !strings.Contains(string(data), "'127.0.0.1:3307'") {
		t.Fatalf("unexpected wp-config.php: %s, %v", data, err)
	}

	// A folder that appeared meanwhile is never replaced.
	if err := (wordpress{}).Create(context.Background(), Job{Dir: dir}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected an existing destination to be refused, got %v", err)
	}
}

// fakeLaravelCLI installs a script as Flock's Laravel CLI under root.
func fakeLaravelCLI(t *testing.T, root, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake Laravel CLI is a shell script")
	}
	dir := filepath.Join(rust.Dir(root, rust.CLI), "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rust.CLITool), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestLaravelTemplates(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	// Like the CLI: `new <name> <flag>` makes the folder where it runs, with a .env naming its own URL.
	fakeLaravelCLI(t, root, `[ "$1" = new ] || exit 2
mkdir "$2" && printf 'APP_NAME=Laravel\nAPP_URL=http://localhost:8000\n' > "$2/.env" && echo "$3 $(command -v flock-probe)" > "$2/made-with"
`)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "flock-probe"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	for key, flag := range map[string]string{"laravel": "--php", "laravel-rust": "--rust", "laravel-go": "--go"} {
		var saved config.Site
		var log bytes.Buffer
		res, err := Create(context.Background(), CreateRequest{
			Root: root, Name: "My " + key, ParentDir: parent, Template: key, Secured: true, BinDirs: []string{bin}, Log: &log,
			SaveSite: func(site config.Site) error { saved = site; return nil },
		})
		if err != nil {
			t.Fatalf("%s: %v\n%s", key, err, log.String())
		}
		dir := filepath.Join(parent, "My "+key)
		if res.Site.Path != dir || saved.Name != "my-"+key || res.Database.ID != "" {
			t.Fatalf("%s: unexpected result %+v, saved %+v", key, res, saved)
		}
		made, _ := os.ReadFile(filepath.Join(dir, "made-with"))
		if want := flag + " " + filepath.Join(bin, "flock-probe"); strings.TrimSpace(string(made)) != want {
			t.Fatalf("%s: the CLI ran with %q, want %q (its flag, and BinDirs first on PATH)", key, made, want)
		}
		env, _ := os.ReadFile(filepath.Join(dir, ".env"))
		if !strings.Contains(string(env), "APP_URL=https://my-"+key+".test\n") || !strings.Contains(string(env), "APP_NAME=Laravel") {
			t.Fatalf("%s: expected the site's address as APP_URL, got:\n%s", key, env)
		}
	}

	// Only a PHP site takes a PHP version, and only a template with a database a service.
	for _, req := range []CreateRequest{{Template: "laravel-go", PHP: "8.4"}, {Template: "laravel", DBService: "mysql"}} {
		req.Root, req.Name, req.ParentDir = root, "refused", parent
		if _, err := Create(context.Background(), req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected %+v to be refused, got %v", req, err)
		}
	}
}

func TestLaravelTemplateFailure(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	if _, err := Create(context.Background(), CreateRequest{Root: root, Name: "app", ParentDir: parent}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Laravel CLI isn't installed") {
		t.Fatalf("expected a missing Laravel CLI to be named, got %v", err)
	}

	fakeLaravelCLI(t, root, `mkdir "$2" && touch "$2/half" && echo "composer could not resolve" >&2 && exit 1
`)
	_, err := Create(context.Background(), CreateRequest{Root: root, Name: "app", ParentDir: parent})
	if err == nil || !strings.Contains(err.Error(), "laravel new failed") || !strings.Contains(err.Error(), "composer could not resolve") {
		t.Fatalf("expected the CLI's failure and what it printed, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(parent, "app")); !os.IsNotExist(statErr) {
		t.Fatalf("expected what a failed template left behind to be removed: %v", statErr)
	}
}

// waitFor polls a creation until it is no longer running.
func waitFor(t *testing.T, jobs *Jobs, name string) Status {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if st, ok := jobs.Status(name); ok && st.State != StateRunning {
			return st
		}
	}
	t.Fatalf("the creation of %s didn't finish", name)
	return Status{}
}

func TestJobs(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	jobs := NewJobs()

	// What is wrong with a request is said right away, and nothing runs.
	if _, err := jobs.Start(CreateRequest{Root: root, Name: "bad/name", ParentDir: parent, Template: "empty"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected an invalid request to be refused, got %v", err)
	}
	if _, ok := jobs.Status("bad-name"); ok {
		t.Fatal("a refused request left a creation behind")
	}

	var saved config.Site
	st, err := jobs.Start(CreateRequest{Root: root, Name: "My App", ParentDir: parent, Template: "empty",
		SaveSite: func(site config.Site) error { saved = site; return nil }})
	if err != nil || st.State != StateRunning || st.Name != "my-app" || st.Path != filepath.Join(parent, "My App") || st.Template != "empty" {
		t.Fatalf("Start = %+v, %v", st, err)
	}
	if st = waitFor(t, jobs, "my-app"); st.State != StateDone || st.Error != "" || st.Step != "" || saved.Name != "my-app" {
		t.Fatalf("expected a finished creation, got %+v (saved %+v)", st, saved)
	}
	if _, ok := jobs.Status("other"); ok {
		t.Fatal("a site nobody created has a creation")
	}
}

func TestJobsRunOnePerSiteAndCancel(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	started := filepath.Join(t.TempDir(), "started")
	// A CLI that makes the folder and then hangs, as a long download would.
	fakeLaravelCLI(t, root, `mkdir "$2" && touch "`+started+`" && exec sleep 60
`)
	jobs := NewJobs()
	req := CreateRequest{Root: root, Name: "slow", ParentDir: parent}
	if _, err := jobs.Start(req); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the creation didn't start")
		}
	}
	if st, _ := jobs.Status("slow"); st.State != StateRunning || (st.Step != StepLaravel && st.Step != StepProject) {
		t.Fatalf("expected a running creation at its step, got %+v", st)
	}
	if _, err := jobs.Start(req); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected a second creation of the same site to be refused, got %v", err)
	}

	if !jobs.Cancel("slow") {
		t.Fatal("expected the running creation to be cancelled")
	}
	st := waitFor(t, jobs, "slow")
	if st.State != StateFailed || st.Error != "cancelled" {
		t.Fatalf("expected a cancelled creation, got %+v", st)
	}
	if _, err := os.Stat(filepath.Join(parent, "slow")); !os.IsNotExist(err) {
		t.Fatalf("expected what the cancelled creation made to be removed: %v", err)
	}
	if jobs.Cancel("slow") {
		t.Fatal("a finished creation can't be cancelled")
	}
	// The name is free again.
	fakeLaravelCLI(t, root, `mkdir "$2"
`)
	if _, err := jobs.Start(req); err != nil {
		t.Fatal(err)
	}
	if st := waitFor(t, jobs, "slow"); st.State != StateDone {
		t.Fatalf("expected the second creation to finish, got %+v", st)
	}
}

func TestJobReportsFailureWithOutput(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	fakeLaravelCLI(t, root, `echo "composer could not resolve" >&2; exit 1
`)
	jobs := NewJobs()
	if _, err := jobs.Start(CreateRequest{Root: root, Name: "broken", ParentDir: parent}); err != nil {
		t.Fatal(err)
	}
	st := waitFor(t, jobs, "broken")
	if st.State != StateFailed || !strings.Contains(st.Error, "laravel new failed") || !strings.Contains(st.Output, "composer could not resolve") {
		t.Fatalf("expected the failure and what the CLI printed, got %+v", st)
	}
}

// The CLI says nothing while it works, so its steps are read from what it leaves in the project.
func TestLaravelStepsFollowTheProject(t *testing.T) {
	root, parent := t.TempDir(), t.TempDir()
	pause := "sleep 0.7\n"
	fakeLaravelCLI(t, root, pause+`mkdir "$2"`+"\n"+pause+`mkdir "$2/vendor"`+"\n"+pause+`mkdir "$2/node_modules"`+"\n"+pause+`mkdir -p "$2/public/build"`+"\n"+pause)
	var mu sync.Mutex
	var steps []string
	_, err := Create(context.Background(), CreateRequest{Root: root, Name: "app", ParentDir: parent, Step: func(step string) {
		mu.Lock()
		steps = append(steps, step)
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{StepLaravel, StepProject, StepComposer, StepJS, StepAssets}; !slices.Equal(steps, want) {
		t.Fatalf("steps = %q, want %q", steps, want)
	}
}

func TestDownloadsNamesAMissingToolchain(t *testing.T) {
	root := t.TempDir()
	find := func(key string) Template {
		tmpl, err := Find(key)
		if err != nil {
			t.Fatal(err)
		}
		return tmpl
	}
	// No toolchain of Flock's in root, and none of the user's: an empty PATH, and none of the
	// places a toolchain of their own is looked for besides (a CI runner has both installed).
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("GOROOT", "")
	usual := golang.UsualDirs
	t.Cleanup(func() { golang.UsualDirs = usual })
	golang.UsualDirs = nil
	for key, want := range map[string]string{"laravel": "", "wordpress": "", "empty": "", "laravel-rust": "Rust", "laravel-go": "Go"} {
		if got := strings.Join(Downloads(find(key), root, ""), ","); got != want {
			t.Fatalf("Downloads(%s) = %q, want %q", key, got, want)
		}
	}
	// Once Flock has the toolchain, nothing is left to download.
	if err := os.MkdirAll(filepath.Join(rust.Dir(root, rust.Toolchain), "1.90.0", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Downloads(find("laravel-rust"), root, ""); len(got) != 0 {
		t.Fatalf("expected nothing to download once Rust is installed, got %q", got)
	}
}
