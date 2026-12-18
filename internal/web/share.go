package web

import (
	"bufio"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// Share is a site served to a tunnel (`flock share`) on a loopback port of its own: the tunnel
// can only ever reach this one site, whatever Host header a request has, and never Flock's own
// pages, other sites or the dev server.
type Share struct {
	Port   int    // loopback port the tunnel connects to
	Root   string // document root
	Public string // <project>/public, where public/hot and public/build are
	// FPM are the upstreams of the version's normal pool: never Xdebug's, which a visitor could
	// otherwise start a debugging session in, and never FrankenPHP's, which can't take the
	// per-request settings below.
	FPM []string
	// Debug turns the app's debug mode on for visitors (APP_DEBUG=true), whatever .env says.
	Debug bool

	// Proxy is set for a Node.js app's share: its dev server ("localhost:<port>"), which gets the
	// site's own Host (Domain) and Origin (Origin, e.g. "https://app.test"), so the dev server's
	// host checks take the tunnel's requests. Root, Public and FPM are unused then.
	Proxy  string
	Domain string
	Origin string
	// Node is the Node.js site's name: its visitors start its dev server like the site's own do
	// (see Site.Dev), e.g. after it was stopped while the share ran.
	Dev string
	// A Laravel for Rust or for Go app's share has both Proxy (its server, which `laravel dev` runs) and
	// Public: it is guarded like a PHP share (see shareBlock) rather than like a Node.js app's. The
	// app's own server answers, and Vite's dev server is never reached. The server is one process
	// for the developer and the visitors, so debug mode can't be switched off for a request as PHP's
	// is: unless Debug is set, a failure's page (which shows the source in debug mode) is replaced
	// (see maskWriter).
}

// devShareBlock serves a Node.js app's share from its dev server, with the same forwarded headers
// as a PHP share's. flock_share blocks dotfiles but the dev servers' own folders (see
// blockedNodeSharePath). A Rust or Go app's share (see Share.Public) is guarded as a PHP share is.
func devShareBlock(s Share) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nhttp://:%d {\n\tbind 127.0.0.1\n\timport flock_site\n", s.Port)
	b.WriteString("\theader {\n\t\tX-Robots-Tag \"noindex, nofollow\"\n\t\tReferrer-Policy same-origin\n\t}\n")
	for _, h := range []string{"X-Forwarded-Port", "X-Forwarded-Prefix", "Forwarded", "X-Original-URL", "X-Rewrite-URL"} {
		fmt.Fprintf(&b, "\trequest_header -%s\n", h)
	}
	switch {
	case s.Public == "":
		b.WriteString("\tflock_share * \"\"\n")
	case s.Debug:
		fmt.Fprintf(&b, "\tflock_share * %s\n", quote(s.Public))
	default:
		fmt.Fprintf(&b, "\tflock_share * %s %s\n", quote(s.Public), maskErrors)
	}
	if s.Dev != "" {
		fmt.Fprintf(&b, "\tflock_wake %s\n", quote(s.Dev))
	}
	fmt.Fprintf(&b, "\treverse_proxy %s {\n", quote(s.Proxy))
	for _, h := range [][2]string{
		{"Host", s.Domain},
		{"X-Forwarded-Proto", "https"},
		{"X-Forwarded-Host", "{host}"},
		{"X-Forwarded-For", "{http.request.header.CF-Connecting-IP}"},
	} {
		fmt.Fprintf(&b, "\t\theader_up %s %s\n", h[0], quote(h[1]))
	}
	// Only a request that has an Origin gets the site's (a WebSocket's, a form's).
	fmt.Fprintf(&b, "\t\theader_up Origin %s %s\n", quote(".+"), quote(s.Origin))
	if s.Public != "" {
		// A compressed page can't be rewritten; encode compresses what the visitor gets.
		b.WriteString("\t\theader_up Accept-Encoding identity\n")
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

// shareBlock serves a share. Requests come from cloudflared on loopback, so:
//   - forwarded headers a visitor sent are dropped and set from what Cloudflare's edge vouches for
//     (CF-Connecting-IP), so an app that trusts proxies can't be fed another host or scheme;
//   - PHP sees HTTPS, the visitor's address and APP_DEBUG=false (FastCGI params win over .env),
//     so errors don't show stack traces or environment details; a share that asks for debug mode
//     gets APP_DEBUG=true instead. Debugbar stays off either way (its routes are blocked below);
//   - flock_share blocks dotfiles, public/hot and the dev tools' routes, and swaps the Vite dev
//     server's tags for the build (see sharerewrite.go);
//   - search engines are asked not to index it, and links out don't send the tunnel's URL along.
func shareBlock(s Share) string {
	if s.Proxy != "" {
		return devShareBlock(s)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nhttp://:%d {\n\tbind 127.0.0.1\n\timport flock_site\n", s.Port)
	b.WriteString("\theader {\n\t\tX-Robots-Tag \"noindex, nofollow\"\n\t\tReferrer-Policy same-origin\n\t}\n")
	for _, h := range []string{"X-Forwarded-Port", "X-Forwarded-Prefix", "Forwarded", "X-Original-URL", "X-Rewrite-URL"} {
		fmt.Fprintf(&b, "\trequest_header -%s\n", h)
	}
	// The * matcher keeps a public path starting with / from being read as a path matcher.
	fmt.Fprintf(&b, "\tflock_share * %s\n", quote(s.Public))
	fmt.Fprintf(&b, "\troot * %s\n", quote(s.Root))

	quoted := make([]string, len(s.FPM))
	for i, u := range s.FPM {
		quoted[i] = quote(u)
	}
	b.WriteString("\tphp_fastcgi " + strings.Join(quoted, " ") + " {\n")
	envs := [][2]string{
		{"HTTPS", "on"},
		{"REQUEST_SCHEME", "https"},
		{"SERVER_PORT", "443"},
		{"REMOTE_ADDR", "{http.request.header.CF-Connecting-IP}"},
		{"REMOTE_HOST", "{http.request.header.CF-Connecting-IP}"},
		{"APP_DEBUG", strconv.FormatBool(s.Debug)},
		{"DEBUGBAR_ENABLED", "false"},
		{"FLOCK_SHARED", "1"},
	}
	for _, env := range envs {
		fmt.Fprintf(&b, "\t\tenv %s %s\n", env[0], quote(env[1]))
	}
	// The proxy sets X-Forwarded-* from its own connection (cloudflared's, over plain HTTP);
	// header_up runs after that, so these are what an app that trusts proxies sees.
	for _, h := range [][2]string{
		{"X-Forwarded-Proto", "https"},
		{"X-Forwarded-Host", "{host}"},
		{"X-Forwarded-For", "{http.request.header.CF-Connecting-IP}"},
	} {
		fmt.Fprintf(&b, "\t\theader_up %s %s\n", h[0], quote(h[1]))
	}
	if len(s.FPM) > 1 {
		b.WriteString("\t\tlb_policy least_conn\n\t\tlb_try_duration 30s\n")
	}
	b.WriteString("\t}\n\tfile_server {\n\t\thide .*\n\t}\n}\n")
	return b.String()
}

func init() {
	caddy.RegisterModule(shareHandler{})
	httpcaddyfile.RegisterHandlerDirective("flock_share", parseShareHandler)
	// After encode, so the rewritten page is what gets compressed.
	httpcaddyfile.RegisterDirectiveOrder("flock_share", httpcaddyfile.After, "encode")
}

// maskErrors is flock_share's option that replaces failures' pages (see maskWriter).
const maskErrors = "mask_errors"

// shareHandler guards a share and rewrites its pages' Vite tags.
type shareHandler struct {
	Public string `json:"public"`
	// MaskErrors replaces every 5xx response's body (see maskWriter).
	MaskErrors bool `json:"mask_errors,omitempty"`
}

func (shareHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.flock_share",
		New: func() caddy.Module { return new(shareHandler) },
	}
}

func parseShareHandler(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var s shareHandler
	err := s.UnmarshalCaddyfile(h.Dispenser)
	return &s, err
}

var _ caddyfile.Unmarshaler = (*shareHandler)(nil)

// UnmarshalCaddyfile is required of handler modules; parseShareHandler does the work.
func (s *shareHandler) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next()
	if !d.NextArg() {
		return d.ArgErr()
	}
	s.Public = d.Val()
	if d.NextArg() {
		if d.Val() != maskErrors || d.NextArg() {
			return d.ArgErr()
		}
		s.MaskErrors = true
	}
	return nil
}

func (s shareHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if s.Public == "" {
		// A Node.js app's share (see devShareBlock).
		if blockedNodeSharePath(r.URL.Path) {
			return caddyhttp.Error(http.StatusNotFound, nil)
		}
		return next.ServeHTTP(w, r)
	}
	if blockedSharePath(r.URL.Path) {
		return caddyhttp.Error(http.StatusNotFound, nil)
	}
	finish := func() {}
	if assets := loadViteAssets(s.Public); assets != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		rw := &rewriteWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, assets: assets, head: r.Method == http.MethodHead}
		w, finish = rw, rw.finish
	}
	if s.MaskErrors {
		w = &maskWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, head: r.Method == http.MethodHead}
	}
	err := next.ServeHTTP(w, r)
	finish()
	return err
}

// maskWriter replaces the body of a failure (any 5xx) with a plain "Server Error", as JSON when the
// app answered in JSON. A Laravel for Rust or for Go app in debug mode answers a failure with the error, its
// source and the request; a share's visitors get what the app shows with debug mode off. Other
// responses pass through.
type maskWriter struct {
	*caddyhttp.ResponseWriterWrapper
	head        bool
	wroteHeader bool
	masked      bool
}

const (
	maskedPage = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Server Error</title></head><body><h1>Server Error</h1></body></html>`
	maskedJSON = `{"message":"Server Error"}`
)

func (w *maskWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	if informational(status) {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.wroteHeader = true
	if status < 500 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.masked = true
	h := w.Header()
	body, contentType := maskedPage, "text/html; charset=utf-8"
	if mt, _, err := mime.ParseMediaType(h.Get("Content-Type")); err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json")) {
		body, contentType = maskedJSON, "application/json"
	}
	for _, name := range []string{"Content-Encoding", "Content-Range", "ETag", "Last-Modified", "Trailer"} {
		h.Del(name)
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
	if !w.head {
		_, _ = io.WriteString(w.ResponseWriter, body)
	}
}

func (w *maskWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.masked {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom keeps io.Copy from writing past the mask.
func (w *maskWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.masked {
		return io.Copy(io.Discard, r)
	}
	return io.Copy(w.ResponseWriter, r)
}

func (w *maskWriter) Flush() {
	if w.wroteHeader {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

// devTools are the first path segments of routes that show more than the app itself: other
// requests and sessions (Telescope, Debugbar, Clockwork, Pulse), queues (Horizon), logs, or code
// execution (old Ignition). In the local environment their gates let everyone in.
var devTools = []string{"telescope", "horizon", "pulse", "_debugbar", "_ignition", "clockwork", "__clockwork", "log-viewer", "_boost"}

// shortName matches a Windows 8.3 name (HTACCE~1), which reaches a dotfile under another name.
var shortName = regexp.MustCompile(`~[0-9]`)

// blockedSharePath reports whether a share answers 404 for a request path (already decoded):
//   - a segment starting with a dot (.env, .git, .htaccess, .well-known) or containing an 8.3 name;
//   - backslashes, colons (NTFS streams) and NUL, and segments ending in a dot or space (Windows
//     ignores them, so "hot." opens hot);
//   - public/hot, which names the dev server;
//   - the dev tools' routes (devTools).
//
// Paths compare case-insensitively: macOS and Windows file systems do.
func blockedSharePath(p string) bool {
	if strings.ContainsAny(p, "\\:\x00") {
		return true
	}
	lower := strings.ToLower(p)
	var segs []string
	for _, seg := range strings.Split(lower, "/") {
		if seg == "" {
			continue
		}
		if strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || shortName.MatchString(seg) {
			return true
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return false
	}
	if len(segs) == 1 && segs[0] == "hot" {
		return true
	}
	for _, tool := range devTools {
		if segs[0] == tool {
			return true
		}
	}
	return false
}

// nodeDotFolders are the folders starting with a dot that Node.js dev servers serve from: Vite's
// pre-bundled dependencies (node_modules/.vite), SvelteKit's, Nuxt's and Astro's generated code.
var nodeDotFolders = []string{".vite", ".svelte-kit", ".nuxt", ".astro", ".well-known"}

// blockedNodeSharePath reports whether a Node.js app's share answers 404 for a request path: any
// other segment starting with a dot (.env, .env.local, .git, .npmrc), backslashes and NUL. The dev
// server is what serves the files, so the rest of blockedSharePath's Windows file name tricks don't
// apply; its module paths have colons (/@id/virtual:..., /@fs/C:/...).
func blockedNodeSharePath(p string) bool {
	if strings.ContainsAny(p, "\\\x00") {
		return true
	}
	for _, seg := range strings.Split(strings.ToLower(p), "/") {
		if strings.HasPrefix(seg, ".") && !slices.Contains(nodeDotFolders, seg) {
			return true
		}
	}
	return false
}

// rewriteWriter passes a response through, except a page while the dev server runs: that goes
// through viteAssets.rewriteHTML on its way out, streamed (not buffered) so streamed pages still
// stream.
type rewriteWriter struct {
	*caddyhttp.ResponseWriterWrapper
	assets *viteAssets
	head   bool

	wroteHeader bool
	chunks      chan []byte // to the rewriting goroutine, when rewriting
	done        chan struct{}
	// header is the handler's copy of the headers while rewriting: the response's own are the
	// rewriting goroutine's, since encode sends them with the first write.
	header http.Header
}

func (w *rewriteWriter) Header() http.Header {
	if w.header != nil {
		return w.header
	}
	return w.ResponseWriter.Header()
}

// rewrites reports whether a response is a page to rewrite: a complete, uncompressed HTML 200.
func rewrites(status int, h http.Header) bool {
	if status != http.StatusOK || h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && mt == "text/html"
}

// informational reports whether a status is one a server sends before its response (103 Early
// Hints, which reverse_proxy passes on): the response's own status and headers still follow.
func informational(status int) bool {
	return status >= 100 && status < 200 && status != http.StatusSwitchingProtocols
}

func (w *rewriteWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	if informational(status) {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.wroteHeader = true
	if !w.head && rewrites(status, w.Header()) {
		w.Header().Del("Content-Length")
		w.Header().Del("ETag")
		w.header = w.Header().Clone()
		w.chunks, w.done = make(chan []byte, 16), make(chan struct{})
		w.ResponseWriter.WriteHeader(status)
		go w.rewrite()
		return
	}
	if rewrites(status, w.Header()) {
		w.Header().Del("Content-Length")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *rewriteWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.chunks == nil {
		return w.ResponseWriter.Write(p)
	}
	w.chunks <- append([]byte(nil), p...)
	return len(p), nil
}

// ReadFrom keeps io.Copy (which the FastCGI proxy uses) from writing past the rewrite.
func (w *rewriteWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.chunks == nil {
		return io.Copy(w.ResponseWriter, r)
	}
	return io.Copy(writerOnly{w}, r)
}

// writerOnly hides ReadFrom, so io.Copy goes through Write.
type writerOnly struct{ io.Writer }

// Flush is left to the rewriting goroutine while it runs: it flushes whenever it has caught up.
func (w *rewriteWriter) Flush() {
	if w.chunks == nil {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
	}
}

func (w *rewriteWriter) finish() {
	if w.chunks != nil {
		close(w.chunks)
		<-w.done
		// Trailers the handler set (reverse_proxy passes the upstream's) still go out: those with
		// http.TrailerPrefix, and those it declared in Trailer before the headers went out.
		h := w.ResponseWriter.Header()
		for k, v := range w.header {
			if strings.HasPrefix(k, http.TrailerPrefix) {
				h[k] = v
			}
		}
		for _, names := range w.header.Values("Trailer") {
			for name := range strings.SplitSeq(names, ",") {
				k := http.CanonicalHeaderKey(strings.TrimSpace(name))
				if v, ok := w.header[k]; ok {
					h[k] = v
				}
			}
		}
	}
}

func (w *rewriteWriter) rewrite() {
	defer close(w.done)
	// Tokens are small; buffered, the first write is big enough for encode to compress the page.
	out := bufio.NewWriterSize(w.ResponseWriter, 32<<10)
	flush := func() {
		if out.Flush() == nil {
			_ = http.NewResponseController(w.ResponseWriter).Flush()
		}
	}
	r := &chunkReader{chunks: w.chunks, idle: flush}
	defer func() {
		// Whatever happens, drain the handler's writes so it never blocks.
		for range w.chunks {
		}
	}()
	_ = w.assets.rewriteHTML(out, r)
	_ = out.Flush()
}

// chunkReader reads the chunks a handler writes, calling idle before it waits for more.
type chunkReader struct {
	chunks <-chan []byte
	idle   func()
	cur    []byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	for len(r.cur) == 0 {
		select {
		case c, ok := <-r.chunks:
			if !ok {
				return 0, io.EOF
			}
			r.cur = c
			continue
		default:
		}
		r.idle()
		c, ok := <-r.chunks
		if !ok {
			return 0, io.EOF
		}
		r.cur = c
	}
	n := copy(p, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

var (
	_ caddyhttp.MiddlewareHandler = (*shareHandler)(nil)
	_ http.Flusher                = (*rewriteWriter)(nil)
)
