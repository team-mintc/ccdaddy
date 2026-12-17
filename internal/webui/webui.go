// Package webui is the screen the desktop shells show: the macOS window and
// menu-bar popover, the Windows WebView2 window, the Linux WebKitGTK window.
// It is never offered to a user as a browser page.
//
// It is plain HTML, CSS and script, embedded in the binary and served by
// internal/localapi at /app/ on the daemon's own 127.0.0.1 origin. There is no
// build step, nothing is fetched from anywhere else, and no font is loaded:
// the shells are native windows, so the screen speaks in the platform's own
// system face.
//
// The page reads /v1/view and draws its `screen` document, the dashboard as
// package view words it for the terminal; it computes nothing of its own but
// layout. It is opened as /app/#t=<token> (see `ccdad app-url`) and trades the
// fragment for a session id it holds in memory; see
// internal/localapi/session.go.
//
// Two layouts share one page: ?mode=full, the window, and ?mode=mini, the
// popover and widget-sized window, which keeps only each lane's live account
// and two of its windows: the one its headroom is reported on, then the next
// with a reading.
//
// # The shell contract
//
// A shell opens the URL `ccdad app-url [--mini]` prints and watches the
// document title. The page sets it to "ccdad: reopen" when it cannot recover
// by itself -- its session expired, or the daemon stopped answering (a
// restarted daemon listens on a new port) -- and the shell then runs
// `ccdad app-url` again and loads the new URL.
package webui

import (
	"embed"
	"io/fs"
)

// ReopenTitle is the document title the page sets when its shell must open a
// fresh URL from `ccdad app-url`; see the shell contract above.
const ReopenTitle = "ccdad: reopen"

//go:embed static
var files embed.FS

// FS is the screen's files, rooted so that "index.html" is the page.
func FS() fs.FS {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		// "static" is embedded above; Sub fails only on an invalid name.
		panic(err)
	}
	return sub
}
