package sitetype

import (
	"strings"
	"testing"
)

func TestRustBuildReadsWhatTheBuildIsDoing(t *testing.T) {
	building := "Flock: building the app\n"
	started := building + "   Compiling serde v1.0.228\n    Finished `dev` profile [unoptimized + debuginfo] target(s) in 41.20s\nFlock: starting the dev server\n"

	for _, tc := range []struct {
		name, log     string
		phase, detail string
		count         int
		first         bool
		output        string // a line it has to show
	}{
		{name: "nothing built yet", log: building, phase: PhaseCompiling, first: true},
		{name: "fetching the crates", log: building + "    Updating crates.io index\n  Downloaded tokio v1.48.0\n",
			phase: PhaseCompiling, detail: "Downloading crates", first: true, output: "Downloaded tokio v1.48.0"},
		{name: "the first build", log: "an older run\n" + started + "[server] Server running at `http://127.0.0.1:22001`.\n" +
			building + "   Compiling proc-macro2 v1.0.103\n   Compiling serde v1.0.228\r\n   Compiling laravel-rust v0.1.3\n",
			phase: PhaseCompiling, detail: "laravel-rust v0.1.3", count: 3, first: true, output: "Compiling serde v1.0.228"},
		{name: "built, the server is coming up", log: started + "[server] \x1b[32m[nodemon] starting `cargo run`\x1b[39m\n" +
			"[queue] Processing jobs from `database:default`.\n[server]     Finished `dev` profile [unoptimized + debuginfo] target(s) in 0.38s\n[server]      Running `target/debug/my-app`\n"},
		{name: "running", log: started + "[server] Server running at `http://127.0.0.1:22001`. Press Ctrl+C to stop.\n[server] GET     200  /  9.1ms\n"},
		{name: "rebuilding after a change", log: started + "[server] Server running at `http://127.0.0.1:22001`.\n" +
			"[server] \x1b[32m[nodemon] restarting due to changes...\x1b[39m\n[server]    Compiling my-app v0.1.0 (/code/my-app)\n",
			phase: PhaseCompiling, detail: "my-app v0.1.0", count: 1, output: "Compiling my-app v0.1.0"},
		{name: "a build that fails", log: building + "   Compiling my-app v0.1.0 (/code/my-app)\nerror[E0425]: cannot find value `x` in this scope\n --> src/routes/web.rs:7:5\n" +
			"error: could not compile `my-app` (lib) due to 1 previous error\nFlock: starting the dev server\n[vite]   VITE+ v1.8.0  ready in 322 ms\n",
			phase: PhaseBuildFailed, output: "error[E0425]: cannot find value `x` in this scope"},
		{name: "laravel dev's build fails too", log: started + "[server]    Compiling my-app v0.1.0 (/code/my-app)\n[server] error: could not compile `my-app` (lib) due to 1 previous error\n" +
			"[server] \x1b[31m[nodemon] app crashed - waiting for file changes before starting...\x1b[39m\n",
			phase: PhaseBuildFailed, output: "error: could not compile `my-app` (lib) due to 1 previous error"},
		{name: "the failed build's own output", log: started + "[vite]   LARAVEL   plugin v3.2.0\n[server] GET     200  /  9.1ms\n[server] [nodemon] restarting due to changes...\n" +
			"[queue] error[E0425]: the queue worker's copy\n[server]    Compiling my-app v0.1.0 (/code/my-app)\n[server] error[E0425]: cannot find value `x` in this scope\n" +
			"[server]  --> src/routes/web.rs:7:5\n[server] [nodemon] app crashed - waiting for file changes before starting...\n",
			phase: PhaseBuildFailed, output: "error[E0425]: cannot find value `x` in this scope\n --> src/routes/web.rs:7:5"},
		{name: "fixed after a failed build", log: building + "error: could not compile `my-app` (lib) due to 1 previous error\nFlock: starting the dev server\n" +
			"[server] [nodemon] app crashed - waiting for file changes before starting...\n[server] [nodemon] restarting due to changes...\n" +
			"[server]    Compiling my-app v0.1.0 (/code/my-app)\n[server]     Finished `dev` profile [unoptimized + debuginfo] target(s) in 4.02s\n"},
		{name: "a long-running server, past Flock's lines", log: "[server] GET     200  /  9.1ms\n[server] [nodemon] restarting due to changes...\n[server] error[E0308]: mismatched types\n",
			phase: PhaseBuildFailed, output: "error[E0308]: mismatched types"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			phase, detail, count, output, first := rustBuild([]byte(tc.log))
			if phase != tc.phase || detail != tc.detail || count != tc.count || first != tc.first {
				t.Fatalf("got %q %q %d first=%v, want %q %q %d first=%v\noutput:\n%s", phase, detail, count, first, tc.phase, tc.detail, tc.count, tc.first, output)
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
