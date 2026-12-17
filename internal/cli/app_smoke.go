package cli

import (
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	desktopassets "github.com/team-mintc/ccdaddy/assets/desktop"
	appwindow "github.com/team-mintc/ccdaddy/internal/desktop/window"
)

// smokeFlag is `ccdad app --smoke`: open the Windows window on a stub page,
// wait for the page's load event, print the page's title, and exit. It is
// what CI runs on a Windows runner, where no account and no daemon exist, so
// it never asks `ccdad app-url` and never writes to the store. What it opens
// is the real window: the WebView2 runtime, the window and its mode, the mini
// window's drag script, the navigation policy. It differs from a real launch
// only where the smoke has to: the page reports its load through SmokeScript
// and a message handler every smoke window carries, the console is kept and
// no message box is shown (CI reads the output, and nobody can dismiss a
// box), and a link out of the page opens nothing.
// scripts/smoke-desktop-linux.sh is the same check for the Linux window.
const smokeFlag = "smoke"

// smokePageTitle is the title the stub page carries for a mode, so a mini
// window that loaded the full page (or the reverse) fails the check.
func smokePageTitle(mini bool) string {
	if mini {
		return "ccdad smoke page mini"
	}
	return "ccdad smoke page main"
}

// smokeHandler serves the stub page. The mode comes from the query, the way
// the real screen reads it from the URL `ccdad app-url --mini` prints.
func smokeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title := smokePageTitle(r.URL.Query().Get("mode") == "mini")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><meta charset=utf-8><title>%s</title></head><body>smoke</body></html>",
			html.EscapeString(title))
	})
}

// smokePageURL is the stub page's address for a mode, shaped like the one
// `ccdad app-url` prints: the app path, the mode in the query, a fragment.
func smokePageURL(addr string, mini bool) string {
	u := "http://" + addr + "/app/"
	if mini {
		u += "?mode=mini"
	}
	return u + "#t=smoke"
}

// runAppSmoke is a smoke run of the window run opens. The stub page is
// served on a loopback port the kernel picks, and the window's state (its
// remembered position, its WebView2 profile) goes to a throwaway directory.
func runAppSmoke(cmd *cobra.Command, mini bool, run func(appwindow.Options) error) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("smoke: the stub page cannot listen: %w", err)
	}
	srv := &http.Server{Handler: smokeHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	dir, err := os.MkdirTemp("", "ccdad-app-smoke-")
	if err != nil {
		return err
	}
	// The WebView2 processes can hold the profile for a moment after the
	// window has gone; a leftover temp directory is not a failed smoke.
	defer func() { _ = os.RemoveAll(dir) }()

	want := smokePageTitle(mini)
	var got *string
	err = run(appwindow.Options{
		URL:      func() (string, error) { return smokePageURL(ln.Addr().String(), mini), nil },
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
