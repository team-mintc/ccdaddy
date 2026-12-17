package cli

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	desktopassets "github.com/team-mintc/ccdaddy/assets/desktop"
	appwindow "github.com/team-mintc/ccdaddy/internal/desktop/window"
	"github.com/team-mintc/ccdaddy/internal/webui"
)

// smokeFlag is `ccdad app --smoke`: open the Windows window on a stub page,
// wait for the page's load event, print the page's title, and exit. It is
// what CI runs on a Windows runner, where no account and no daemon exist, so
// it never asks `ccdad app-url` and never writes to the store. What it opens
// is the real window: the WebView2 runtime, the window and its mode, the mini
// window's drag script, the navigation policy, the reopen policy. It differs
// from a real launch only where the smoke has to: the page reports its load
// through SmokeScript and a message handler every smoke window carries, the
// console is kept and no message box is shown (CI reads the output, and
// nobody can dismiss a box), and a link out of the page opens nothing.
//
// The flag's value is the case to run (see smokeCase); a bare --smoke is
// smokePage.
const smokeFlag = "smoke"

// smokeServeFlag is `ccdad app --smoke-serve`: serve a case's stub daemon,
// print the address that hands out its URLs (smokeAppURLPath), and serve
// until stopped. It opens no window and needs no desktop session.
// scripts/smoke-desktop-linux.sh runs it for the Linux window, which is a
// program of its own and asks for its URL through `ccdad app-url`: a stub
// `ccdad` beside it fetches the URL from that address. So the Linux and the
// Windows smoke serve the same pages, from this file.
const smokeServeFlag = "smoke-serve"

// smokeAppURLPath is where a served stub daemon hands out its next URL, the
// one `ccdad app-url` would print; ?mode=mini asks for the mini window's,
// and a mode the daemon was not started for is refused.
const smokeAppURLPath = "/smoke/app-url"

// smokeCase is what a smoke run opens.
type smokeCase string

const (
	// smokePage is the stub page for the window's mode.
	smokePage smokeCase = "page"
	// smokeMoved is a page whose session ended on a daemon that moved: the
	// window's first fresh URL names a port nothing listens on, so the
	// window must retry a fresh URL that failed to load, and the next one
	// names the fresh page.
	smokeMoved smokeCase = "moved"
	// smokeFragment is a page whose session ended on a daemon that kept
	// running: the window's fresh URL differs from the page's address only in
	// its fragment, which a web view takes as a jump within the document, so
	// the fresh page loads only if the web UI's own app.js reloads itself on
	// the new token.
	smokeFragment smokeCase = "fragment"
	// smokeErrorPage is smokeFragment with the daemon away when the window
	// loads its first fresh URL: the window is left on the web view's error
	// page at that address, and the daemon, back on the same port, hands out
	// a URL that differs from it only in its fragment. Nothing on an error
	// page reloads itself, so the fresh page loads only if the web view takes
	// that URL as a new document.
	smokeErrorPage smokeCase = "errorpage"
)

// parseSmokeCase reads --smoke's value.
func parseSmokeCase(s string) (smokeCase, error) {
	switch c := smokeCase(s); c {
	case smokePage, smokeMoved, smokeFragment, smokeErrorPage:
		return c, nil
	}
	return "", UsageError("--%s and --%s take %s, %s, %s or %s, not %q", smokeFlag, smokeServeFlag,
		smokePage, smokeMoved, smokeFragment, smokeErrorPage, s)
}

// smokeReopenedTitle is the title a reopen case's fresh page carries.
const smokeReopenedTitle = "ccdad smoke page reopened"

// The tokens a reopen case's stub daemon hands out. They match the web UI's
// token pattern, so app.js takes them; the stub's session exchange accepts
// only smokeNewToken.
const (
	smokeOldToken  = "0123456789abcdef"
	smokeGoneToken = "00112233445566ff"
	smokeNewToken  = "fedcba9876543210"
)

// smokePageTitle is the title the stub page carries for a mode, so a mini
// window that loaded the full page (or the reverse) fails the check.
func smokePageTitle(mini bool) string {
	if mini {
		return "ccdad smoke page mini"
	}
	return "ccdad smoke page main"
}

// smokeWant is the title a case's run must end on.
func smokeWant(c smokeCase, mini bool) string {
	if c == smokePage {
		return smokePageTitle(mini)
	}
	return smokeReopenedTitle
}

// smokeDaemon is the stub a smoke run talks to in place of the daemon: it
// hands out the URLs `ccdad app-url` would, and serves the pages they name.
type smokeDaemon struct {
	addr string
	dead string // a loopback address nothing listens on (smokeMoved)
	kind smokeCase
	mini bool
	app  fs.FS // the web UI's own files: a reopen case runs its app.js

	mu    sync.Mutex
	calls int // URLs handed out so far
}

// appURL is the case's next URL, shaped like the one `ccdad app-url` prints:
// the app path, the mode in the query, a token in the fragment.
//
// A reopen case's first URL names a page asking to be reopened (for
// smokeMoved by its title, for the others by a token the stub refuses);
// every later one names the fresh page (with a token the stub takes).
// smokeMoved and smokeErrorPage hand out a URL in between whose page does
// not load: on smokeMoved's dead port, or one the stub does not answer.
func (d *smokeDaemon) appURL() (string, error) {
	d.mu.Lock()
	n := d.calls
	d.calls++
	d.mu.Unlock()
	u := "http://" + d.addr + "/app/"
	if d.kind == smokePage {
		if d.mini {
			u += "?mode=mini"
		}
		return u + "#t=smoke", nil
	}
	u += "?"
	if d.mini {
		u += "mode=mini&"
	}
	if d.kind == smokeMoved {
		switch n {
		case 0:
			return u + "gen=old#t=" + smokeOldToken, nil
		case 1:
			return strings.Replace(u, d.addr, d.dead, 1) + "gen=new#t=" + smokeGoneToken, nil
		}
		return u + "gen=new#t=" + smokeNewToken, nil
	}
	switch {
	case n == 0:
		return u + "gen=frag#t=" + smokeOldToken, nil
	case d.kind == smokeErrorPage && n == 1:
		return u + "gen=err#t=" + smokeGoneToken, nil
	case d.kind == smokeErrorPage:
		return u + "gen=err#t=" + smokeNewToken, nil
	}
	return u + "gen=frag#t=" + smokeNewToken, nil
}

// away is whether the stub drops the request for a gen=err page: until it
// has handed out the URL after the one naming it, the daemon is gone. Every
// request until then is dropped, not only the first, because a web view
// retries a request whose connection closed without an answer.
func (d *smokeDaemon) away() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls <= 2
}

// smokeReopenPage is the page a reopen case's URLs name: the web UI's
// script, answered by the stub's session exchange as the daemon would answer
// it. The server never sees the fragment, so the page's title is decided in
// the page from the token it was opened with: noted before app.js takes it
// from the address, and set by smoke.js, deferred after app.js, as the real
// page asks to be reopened only once its script is running.
const smokeReopenPage = `<!doctype html><html><head><meta charset=utf-8>` +
	`<script>var smokeHash = location.hash;</script>` +
	`<script src="app.js" defer></script>` +
	`<script src="smoke.js" defer></script></head>` +
	`<body><main id="app"></main></body></html>`

func (d *smokeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == smokeAppURLPath:
		if mini := r.URL.Query().Get("mode") == "mini"; mini != d.mini {
			http.Error(w, fmt.Sprintf("this stub serves mini=%v, asked for mini=%v", d.mini, mini), http.StatusConflict)
			return
		}
		u, _ := d.appURL()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintln(w, u)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/session":
		if r.Header.Get("Authorization") != "Bearer "+smokeNewToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"session":"smoke"}`))
	case strings.HasPrefix(r.URL.Path, "/v1/"):
		http.NotFound(w, r)
	case r.URL.Path == "/app/app.js":
		js, err := fs.ReadFile(d.app, "app.js")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(js)
	case r.URL.Path == "/app/smoke.js":
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprintf(w, "document.title = smokeHash.indexOf(%q) >= 0 ? %q : %q;",
			"t="+smokeNewToken, smokeReopenedTitle, webui.ReopenTitle)
	case r.URL.Query().Get("gen") == "err" && d.away():
		// Closes the connection with no answer, as a daemon that is not
		// there would leave the web view.
		panic(http.ErrAbortHandler)
	case r.URL.Query().Get("gen") == "frag" || r.URL.Query().Get("gen") == "err":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(smokeReopenPage))
	default:
		// A page whose title is the whole check: smokeMoved's page asking
		// to be reopened and its fresh one, or the stub page for the mode.
		title := smokePageTitle(r.URL.Query().Get("mode") == "mini")
		switch r.URL.Query().Get("gen") {
		case "old":
			title = webui.ReopenTitle
		case "new":
			title = smokeReopenedTitle
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><meta charset=utf-8><title>%s</title></head><body>smoke</body></html>",
			html.EscapeString(title))
	}
}

// startSmokeDaemon serves a case's stub daemon on a loopback port the kernel
// picks, until stop is called.
func startSmokeDaemon(kind smokeCase, mini bool) (d *smokeDaemon, stop func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, fmt.Errorf("smoke: the stub daemon cannot listen: %w", err)
	}
	// A port nothing listens on: bound and released, so a load there is
	// refused. It is bound while the stub's own port is held, so the two
	// cannot be the same port.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = ln.Close()
		return nil, nil, fmt.Errorf("smoke: the stub daemon cannot listen: %w", err)
	}
	deadAddr := dead.Addr().String()
	_ = dead.Close()
	d = &smokeDaemon{addr: ln.Addr().String(), dead: deadAddr, kind: kind, mini: mini, app: webui.FS()}
	srv := &http.Server{Handler: d, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return d, func() { _ = srv.Close() }, nil
}

// serveAppSmoke is `ccdad app --smoke-serve`: it serves a case's stub daemon
// and prints the address its URLs are handed out at, until ctx is done.
func serveAppSmoke(ctx context.Context, w io.Writer, kind smokeCase, mini bool) error {
	d, stop, err := startSmokeDaemon(kind, mini)
	if err != nil {
		return err
	}
	defer stop()
	if _, err := fmt.Fprintf(w, "http://%s%s\n", d.addr, smokeAppURLPath); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

// runAppSmoke is a smoke run of the window run opens, against the case's
// stub daemon, which the window asks for its URLs in this process. The
// window's state (its remembered position, its WebView2 profile) goes to a
// throwaway directory.
func runAppSmoke(cmd *cobra.Command, kind smokeCase, mini bool, run func(appwindow.Options) error) error {
	d, stop, err := startSmokeDaemon(kind, mini)
	if err != nil {
		return err
	}
	defer stop()

	dir, err := os.MkdirTemp("", "ccdad-app-smoke-")
	if err != nil {
		return err
	}
	// The WebView2 processes can hold the profile for a moment after the
	// window has gone; a leftover temp directory is not a failed smoke.
	defer func() { _ = os.RemoveAll(dir) }()

	want := smokeWant(kind, mini)
	var got *string
	err = run(appwindow.Options{
		URL:      d.appURL,
		Mini:     mini,
		StateDir: dir,
		Icon:     desktopassets.AppICO,
		// A smoke run follows no link out of the page.
		OpenExternal: func(string) error { return nil },
		Smoke:        func(title string) { got = &title },
	})
	if err != nil {
		return fmt.Errorf("smoke: FAIL: %w", err)
	}
	if got == nil {
		return errors.New("smoke: FAIL: the window closed without reporting the page")
	}
	if *got != want {
		return fmt.Errorf("smoke: FAIL: loaded %q, want %q", *got, want)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "ccdad app: smoke: ok: loaded %q\n", strings.TrimSpace(*got))
	return err
}
