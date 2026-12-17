// Package shellpolicy is what every native desktop shell decides the same
// way: the Windows WebView2 window (internal/desktop/window) and the Linux
// WebKitGTK window (desktop/linux, a module of its own that imports this one
// through its replace directive).
//
// It holds which URL a shell may open, where a navigation may go, the window
// sizes, where a window is remembered and whether that place is still on a
// screen, and when a page that lost its session is reopened with a fresh URL.
// None of it touches a window system; the shells hand in what they measured
// and carry out what they are told. Position files are the one thing it
// reads and writes.
package shellpolicy

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// ErrNotAppURL is CheckAppURL's one error. The URL carries the local API's
// session token in its fragment, so the error never quotes what it rejected:
// it ends up in a message box or on stderr.
var ErrNotAppURL = errors.New("ccdad app-url did not print one plain-http loopback URL with a port")

// CheckAppURL accepts the URL a shell may load, as `ccdad app-url` prints it:
// one line, plain http, a loopback IP address and an explicit port, which is
// what the local API serves. Anything else is refused before a window opens
// -- the window is a trusted shell, and the URL it is handed carries the API's
// session token. "localhost" is refused too: it is a name a resolver answers,
// and the local API listens on an address.
func CheckAppURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\r\n\t ") {
		return nil, ErrNotAppURL
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.Port() == "" {
		return nil, ErrNotAppURL
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return nil, ErrNotAppURL
	}
	return u, nil
}

// Nav is what a shell does with a navigation.
type Nav int

const (
	// NavAllow loads the target in the window.
	NavAllow Nav = iota
	// NavExternal cancels it and opens the target in the user's browser.
	NavExternal
	// NavDrop cancels it and does nothing else.
	NavDrop
)

func (n Nav) String() string {
	switch n {
	case NavAllow:
		return "allow"
	case NavExternal:
		return "external"
	}
	return "drop"
}

// Navigation decides where a navigation may go. The window holds a session
// for the local API, so only the app's own origin loads inside it. A web link
// the user followed goes to the user's browser, where the page it names has
// none of the window's trust; one a script, a redirect or an iframe followed
// on its own is dropped, so a page cannot open browser tabs by itself.
// Anything that is not the web (file:, javascript:, data:, a custom scheme)
// is dropped.
//
// newWindow is a request for a second window (window.open, target=_blank).
// A shell never opens one: the app's own page is loaded in this window,
// because there is one window and the browser would not hold its session, and
// a blank new window is dropped, because it would only replace the app.
// about:blank as an ordinary navigation is allowed: it is what a web view
// loads before the first page.
func Navigation(app *url.URL, target string, newWindow, userGesture bool) Nav {
	t, err := url.Parse(target)
	if err != nil {
		return NavDrop
	}
	switch {
	case sameOrigin(app, t):
		return NavAllow
	case strings.EqualFold(t.Scheme, "about") && t.Opaque == "blank" && !newWindow:
		return NavAllow
	case (strings.EqualFold(t.Scheme, "http") || strings.EqualFold(t.Scheme, "https")) && userGesture:
		return NavExternal
	}
	return NavDrop
}

// IsAppPage reports whether target is a page of the app's origin, which
// about:blank, error pages and everything else are not.
func IsAppPage(app *url.URL, target string) bool {
	t, err := url.Parse(target)
	return err == nil && sameOrigin(app, t)
}

func sameOrigin(app, t *url.URL) bool {
	return app != nil && app.Scheme != "" &&
		strings.EqualFold(t.Scheme, app.Scheme) && strings.EqualFold(t.Host, app.Host)
}
