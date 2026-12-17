package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The window never builds its own URL. `ccdad app-url` is the one place that
// knows where the local API listens and how a shell authenticates to it, and
// every desktop shell asks it, so a change to that contract is a change in the
// core alone.

// resolveCcdad names the ccdad binary to ask. The sibling of this executable
// comes first: a package installs the two side by side and they are built
// from the same commit, so the sibling is the one whose app-url contract this
// window was built against. PATH is the fallback for a window installed on its
// own.
func resolveCcdad(exe string, isExecutable func(string) bool, lookPath func(string) (string, error)) (string, error) {
	if exe != "" {
		sibling := filepath.Join(filepath.Dir(exe), "ccdad")
		if isExecutable(sibling) {
			return sibling, nil
		}
	}
	p, err := lookPath("ccdad")
	if err != nil {
		return "", fmt.Errorf("ccdad is neither next to this program nor on PATH: %w", err)
	}
	return p, nil
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// appURLArgs is the argv after the ccdad binary.
func appURLArgs(mini bool) []string {
	if mini {
		return []string{"app-url", "--mini"}
	}
	return []string{"app-url"}
}

// fetchAppURL runs `ccdad app-url` and returns the URL it printed. ccdad's own
// stderr is passed through untouched, because when there is no URL to give
// (no daemon, desktop mode off) that is where it says why.
func fetchAppURL(ctx context.Context, ccdad string, mini bool) (string, error) {
	cmd := exec.CommandContext(ctx, ccdad, appURLArgs(mini)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", ccdad, strings.Join(appURLArgs(mini), " "), err)
	}
	return parseAppURL(out)
}

var errNotAppURL = errors.New("ccdad app-url did not print one loopback http(s) URL")

// parseAppURL accepts exactly one absolute http(s) URL on a loopback host.
// The URL carries a session token in its fragment, so no error here quotes
// the output it rejected.
func parseAppURL(out []byte) (string, error) {
	s := strings.TrimSpace(string(out))
	if s == "" || strings.ContainsAny(s, "\r\n\t ") {
		return "", errNotAppURL
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackHost(u.Hostname()) {
		return "", errNotAppURL
	}
	return s, nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// navigation says what the window does with a request to load target.
type navigation int

const (
	navAllow    navigation = iota // load it in this window
	navExternal                   // hand it to the desktop's browser
	navBlock                      // drop it
)

// decideNavigation keeps the window on the origin ccdad gave it. The window
// holds a session for the local API, so a page from anywhere else never loads
// inside it. A web link the user followed goes to the user's browser; one a
// script, a redirect or an iframe followed on its own is dropped, so a page
// cannot open browser tabs by itself. A request for a new window is loaded in
// this one when it is the app's own page, because there is one window and the
// browser would not hold its session; a blank new window would only replace
// the app, so it is dropped.
func decideNavigation(appURL, target string, newWindow, userInitiated bool) navigation {
	a, err := url.Parse(appURL)
	if err != nil {
		return navBlock
	}
	t, err := url.Parse(target)
	if err != nil {
		return navBlock
	}
	switch {
	case sameOrigin(a, t):
		return navAllow
	case t.Scheme == "about" && t.Opaque == "blank" && !newWindow:
		return navAllow
	case (t.Scheme == "http" || t.Scheme == "https") && userInitiated:
		return navExternal
	}
	return navBlock
}

// isAppPage reports whether target is a page of the origin ccdad gave this
// window, which about:blank, error pages and everything else are not.
func isAppPage(appURL, target string) bool {
	a, err := url.Parse(appURL)
	if err != nil {
		return false
	}
	t, err := url.Parse(target)
	return err == nil && sameOrigin(a, t)
}

func sameOrigin(a, t *url.URL) bool {
	return a.Scheme != "" && t.Scheme == a.Scheme && t.Host == a.Host
}
