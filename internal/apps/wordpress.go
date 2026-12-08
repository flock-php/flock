package apps

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"flock/internal/archive"
	"flock/internal/download"
	"flock/internal/sitetype"
)

// WordPressURL is where the newest WordPress is downloaded from. It is a variable for the tests,
// which serve an archive of their own.
var WordPressURL = "https://wordpress.org/latest.tar.gz"

const downloadTimeout = 120 * time.Second

// wordpress is the newest WordPress, with a database of its own and wp-config.php written, so the
// web installer only asks for the site's details.
type wordpress struct{}

func (wordpress) Key() string       { return "wordpress" }
func (wordpress) Name() string      { return "WordPress" }
func (wordpress) SiteType() string  { return sitetype.PHP }
func (wordpress) Engines() []string { return []string{"mysql", "mariadb"} }

func (wordpress) Create(ctx context.Context, job Job) error {
	job.step(StepWordPress)
	return createFromArchive(ctx, nil, WordPressURL, job.Dir)
}

func (wordpress) UseDatabase(dir, database string, port int) (string, error) {
	if ok, err := ConfigureWPConfig(dir, database, port); err != nil || !ok {
		return "", err
	}
	return "wp-config.php", nil
}

// createFromArchive downloads the .zip, .tar.gz or .tgz at url and unpacks it in a temporary
// folder beside dir, then publishes it as dir without replacing a folder that appeared meanwhile.
func createFromArchive(ctx context.Context, client *http.Client, url, dir string) error {
	tmpDir, err := os.MkdirTemp(filepath.Dir(dir), ".flock-app-*")
	if err != nil {
		return fmt.Errorf("create project directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if err := downloadAndExtract(ctx, client, url, tmpDir); err != nil {
		return err
	}

	if err := os.Mkdir(dir, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: destination %s already exists", ErrInvalid, dir)
		}
		return fmt.Errorf("create project directory: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(dir)
		}
	}()

	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return fmt.Errorf("create project directory: %w", err)
	}
	for _, entry := range entries {
		if err := os.Rename(filepath.Join(tmpDir, entry.Name()), filepath.Join(dir, entry.Name())); err != nil {
			return fmt.Errorf("create project directory: %w", err)
		}
	}
	published = true
	return nil
}

func downloadAndExtract(ctx context.Context, client *http.Client, url, dir string) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, downloadTimeout)
		defer cancel()
	}

	f, err := os.CreateTemp("", "flock-app-*"+archiveSuffix(url))
	if err != nil {
		return err
	}
	file := f.Name()
	defer os.Remove(file)
	if err := f.Close(); err != nil {
		return err
	}

	if err := download.File(ctx, client, url, file, "", nil); err != nil {
		return fmt.Errorf("%w: download template: %w", ErrDownload, err)
	}
	if err := archive.Extract(file, dir); err != nil {
		return fmt.Errorf("%w: %w", ErrDownload, err)
	}
	return nil
}

func archiveSuffix(name string) string {
	lower := strings.ToLower(name)
	for _, ext := range []string{".tar.gz", ".tgz", ".zip"} {
		if strings.HasSuffix(lower, ext) {
			return ext
		}
	}
	return ""
}

// ConfigureWPConfig writes wp-config.php from wp-config-sample.php when present, filling the local
// MySQL/MariaDB database, credentials and random keys so the web installer only asks for site details.
func ConfigureWPConfig(dir, database string, port int) (bool, error) {
	dest := filepath.Join(dir, "wp-config.php")
	if _, err := os.Stat(dest); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}

	data, err := os.ReadFile(filepath.Join(dir, "wp-config-sample.php"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	content := string(data)
	replacements := [][2]string{
		{"'database_name_here'", "'" + database + "'"},
		{"'username_here'", "'root'"},
		{"'password_here'", "''"},
		{"'localhost'", fmt.Sprintf("'127.0.0.1:%d'", port)},
	}
	pairs := make([]string, 0, len(replacements)*2)
	for _, r := range replacements {
		if strings.Count(content, r[0]) != 1 {
			return false, nil
		}
		pairs = append(pairs, r[0], r[1])
	}
	content = strings.NewReplacer(pairs...).Replace(content)

	const saltPlaceholder = "put your unique phrase here"
	for strings.Contains(content, saltPlaceholder) {
		var key [32]byte
		if _, err := rand.Read(key[:]); err != nil {
			return false, err
		}
		content = strings.Replace(content, saltPlaceholder, hex.EncodeToString(key[:]), 1)
	}

	if err := os.WriteFile(dest, []byte(content), 0o600); err != nil {
		return false, err
	}
	return true, nil
}
