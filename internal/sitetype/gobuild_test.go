package sitetype

import (
	"strings"
	"testing"
)

func TestGoBuildReadsWhatTheBuildIsDoing(t *testing.T) {
	counting := "Flock: counting the packages\n"
	building := counting + "     577\nFlock: building the app\n"
	started := building + "app/routes\napp\nFlock: starting the dev server\n"
	running := "[server] Server running at `http://127.0.0.1:22001`. Press Ctrl+C to stop.\n"

	for _, tc := range []struct {
		name, log     string
		phase, detail string
		count, total  int
		output        string // a line it has to show
	}{
		{name: "counting the packages", log: counting, phase: PhaseCompiling},
		{name: "fetching the modules", log: counting + "go: downloading go.laravel.com v0.1.0\n",
			phase: PhaseCompiling, detail: "Downloading modules", output: "go: downloading go.laravel.com v0.1.0"},
		{name: "nothing built yet", log: building, phase: PhaseCompiling, total: 577},
		{name: "the first build", log: "an older run\n" + started + running +
			building + "internal/goarch\r\ngithub.com/jackc/pgx/v5\ngo.laravel.com/web\n",
			phase: PhaseCompiling, detail: "go.laravel.com/web", count: 3, total: 577, output: "github.com/jackc/pgx/v5"},
		{name: "a count that failed", log: counting + "go: updates to go.mod needed\n0\nFlock: building the app\ninternal/goarch\n",
			phase: PhaseCompiling, detail: "internal/goarch", count: 1},
		{name: "built, the server is coming up", log: started + "[server] npm notice run dev:server\n[queue] Processing jobs from `database:default`.\n[vite]   VITE+ v1.8.0  ready in 421 ms\n"},
		{name: "running", log: started + running + "[server] GET     200  /  9.1ms\n"},
		{name: "a build that fails", log: building + "app/routes\n# app/routes\nroutes/api.go:17:18: cannot use \"nope\" (untyped string constant) as int value in variable declaration\n" +
			"Flock: the build failed\nFlock: starting the dev server\n[vite]   VITE+ v1.8.0  ready in 322 ms\n",
			phase: PhaseBuildFailed, output: "# app/routes\nroutes/api.go:17:18: cannot use"},
		{name: "laravel dev's build fails too", log: started + "\x1b[34m[server]\x1b[39m # app/routes\n[server] routes/api.go:17:18: cannot use \"nope\" (untyped string constant) as int value in variable declaration\n",
			phase: PhaseBuildFailed, output: "routes/api.go:17:18: cannot use"},
		{name: "the failed build's own output", log: started + running + "[vite]   LARAVEL   plugin v3.2.0\n[server] GET     200  /  9.1ms\n" +
			"[queue] # app/routes\n[queue] routes/api.go:17:18: the queue worker's copy\n[server] # app/routes\n[server] routes/api.go:17:18: undefined: x\n",
			phase: PhaseBuildFailed, output: "# app/routes\nroutes/api.go:17:18: undefined: x"},
		{name: "a server that ends badly", log: started + "[server] APP_KEY is not set\n[server] exit status 1\n",
			phase: PhaseBuildFailed, output: "APP_KEY is not set\nexit status 1"},
		{name: "a go.mod out of date", log: started + "[server] go: updates to go.mod needed; to update it:\n[server] \tgo mod tidy\n",
			phase: PhaseBuildFailed, output: "go: updates to go.mod needed"},
		{name: "modules fetched by laravel dev", log: started + "[server] go: downloading golang.org/x/text v0.44.0\n"},
		{name: "fixed after a failed build", log: building + "# app/routes\nroutes/api.go:17:18: undefined: x\nFlock: the build failed\nFlock: starting the dev server\n" +
			"[server] # app/routes\n[server] routes/api.go:17:18: undefined: x\n" + running},
		{name: "a long-running server, past Flock's lines", log: "[server] GET     200  /  9.1ms\n[server] # app/models\n[server] models/user.go:9:2: undefined: y\n",
			phase: PhaseBuildFailed, output: "models/user.go:9:2: undefined: y"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			phase, detail, count, total, output := goBuild([]byte(tc.log))
			if phase != tc.phase || detail != tc.detail || count != tc.count || total != tc.total {
				t.Fatalf("got %q %q %d of %d, want %q %q %d of %d\noutput:\n%s", phase, detail, count, total, tc.phase, tc.detail, tc.count, tc.total, output)
			}
			if tc.output != "" && !strings.Contains(output, tc.output) {
				t.Fatalf("output lacks %q:\n%s", tc.output, output)
			}
			if strings.Contains(output, "\x1b") || strings.Contains(output, "Flock: ") || strings.Contains(output, "[vite]") || strings.Contains(output, "queue worker") || strings.Contains(output, "GET ") {
				t.Fatalf("output has escape sequences or Flock's own lines:\n%s", output)
			}
		})
	}
}
