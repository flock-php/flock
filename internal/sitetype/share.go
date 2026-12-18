package sitetype

// ShareTarget is what the visitors of a shared site reach.
type ShareTarget int

const (
	// ShareApp is the app itself, with its built assets: a PHP site, and a Rust or Go app's own
	// server. Vite's dev server is never reached, so the assets are built first.
	ShareApp ShareTarget = iota
	// ShareDevServer is the dev server, as the developer's own browser reaches it: a Node.js app.
	ShareDevServer
)

// SharePlan is how a site of a type is shared.
type SharePlan struct {
	Target ShareTarget
	// Public is the folder of a dev server's project that holds its built assets ("public"), which
	// the share serves and guards as a PHP site's; "" for a PHP site, whose document root is known
	// already, and for ShareDevServer.
	Public string
	// Warning is what the one sharing is told of every share of the type.
	Warning string
	// ConfigCache is whether the app may have a cached config (`php artisan config:cache`) that
	// fixes its debug setting, which the one sharing is warned of.
	ConfigCache bool
}
