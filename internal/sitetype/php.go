package sitetype

import (
	"os"
	"path/filepath"
)

// phpType is a PHP site: served by PHP itself, over FastCGI or by FrankenPHP.
type phpType struct{}

func (phpType) Key() string  { return PHP }
func (phpType) Name() string { return "PHP" }

// phpMarkers are files only a PHP project has at its top.
var phpMarkers = []string{"composer.json", "artisan", "index.php", "public/index.php", "web/index.php", "wp-config.php"}

// Detect reports whether the project has a file only a PHP project has.
func (phpType) Detect(dir string) bool {
	for _, f := range phpMarkers {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return true
		}
	}
	return false
}

// Share is the app itself. Laravel's cached config fixes its debug setting.
func (phpType) Share() SharePlan { return SharePlan{Target: ShareApp, ConfigCache: true} }
