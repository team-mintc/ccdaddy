// Package window is the native window `ccdad app` opens on Windows: a plain
// Win32 window hosting a WebView2 control pointed at the dashboard URL `ccdad
// app-url` prints.
//
// Everything a test can reach lives in this file and builds on every
// platform: the window's names, its DPI scaling, and what to do when a
// WebView2 process fails. What every desktop shell decides the same way --
// which URL it loads, where a navigation may go, its size, the remembered
// position, when a page is reopened -- is package shellpolicy's.
// window_windows.go and webview2_windows.go are the only code that talks to
// the operating system, and nothing in them runs before Run is called -- no package init, no COM apartment, no locked thread -- so linking
// this package into the headless binary changes nothing about it.
package window

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
)

// Options is one window.
type Options struct {
	// URL asks for the address the window loads, which
	// shellpolicy.CheckAppURL must accept. It is called only once this
	// launch is known to be the one that opens a window -- a launch that
	// focuses a running window never asks -- and again, from another
	// goroutine, whenever the page asks to be reopened.
	URL func() (string, error)
	// Mini asks for the small, borderless, always-on-top window.
	Mini bool
	// StateDir is the store directory: the remembered position and the
	// WebView2 profile live under it.
	StateDir string
	// Icon is the contents of an .ico file, for the window and taskbar.
	Icon []byte
	// OpenExternal opens a URL the window will not navigate to itself in the
	// user's browser.
	OpenExternal func(string) error
	// Smoke, when set, makes this a smoke run: once the page's load event
	// fires the window hands Smoke the page's title and closes, and a page
	// that has not loaded within shellpolicy.SmokeTimeout is an error. A smoke run
	// shows no message box and keeps its console, because CI is reading it.
	Smoke func(title string)
}

// RuntimeDownloadURL is where Microsoft distributes the Evergreen WebView2
// runtime, named in the message shown when it is missing.
const RuntimeDownloadURL = "https://developer.microsoft.com/microsoft-edge/webview2/"

// ErrNoRuntime is returned by Run when the WebView2 runtime is not installed.
var ErrNoRuntime = errors.New("the Microsoft Edge WebView2 runtime is not installed; install the Evergreen runtime from " + RuntimeDownloadURL)

// ErrUnsupported is Run's answer on a platform with no native window here.
var ErrUnsupported = errors.New("the native app window is only built for Windows")

// ClassName is the window class every `ccdad app` window registers. A second
// launch finds the first by it, together with Title.
const ClassName = "ccdaddy.app"

// Title is the window title, which differs by mode so that the full window and
// the mini window are separate instances that do not focus each other.
func Title(mini bool) string {
	if mini {
		return "ccdad mini"
	}
	return "ccdad"
}

// MutexName is the named mutex that makes each mode a single instance. The
// Local\ namespace scopes it to the logon session, which is the scope a window
// lives in.
func MutexName(mini bool) string {
	if mini {
		return `Local\ccdaddy-app-mini`
	}
	return `Local\ccdaddy-app`
}

// miniMargin is the gap, at 96 DPI, between a mini window placed for the first
// time and the corner of the screen's work area.
const miniMargin = 16

// Scale converts a 96-DPI length to dpi.
func Scale(v int, dpi uint32) int {
	if dpi == 0 {
		return v
	}
	return v * int(dpi) / 96
}

// The messages the page posts through window.chrome.webview.postMessage.
const (
	// MessageDrag starts moving a borderless window from a mouse press.
	MessageDrag = "ccdad:drag"
)

// DragScript runs in every document a mini window loads. A borderless window
// has no title bar to drag by and WebView2 covers its whole client area, so
// the page asks to be moved: a primary-button press that does not land on
// something interactive posts MessageDrag, and the window hands the press to
// the system's own move loop. An element can opt out with data-no-drag.
const DragScript = `(() => {
  const interactive = 'a,button,input,select,textarea,label,summary,[role=button],[contenteditable],[data-no-drag]';
  addEventListener('mousedown', (e) => {
    if (e.button !== 0 || e.detail > 1) return;
    if (e.target instanceof Element && e.target.closest(interactive)) return;
    e.preventDefault();
    window.chrome.webview.postMessage('` + MessageDrag + `');
  }, true);
})();`

// MessageSmoke prefixes what SmokeScript posts: the page's address and title
// as a JSON array, after its load event.
const MessageSmoke = "ccdad:smoke:"

// SmokeScript runs in every document a smoke run loads. It reports from
// inside the page, on the page's own load event, as the Linux window's smoke
// does: the address matters as much as the title, because the control's
// initial about:blank document fires a load event of its own.
const SmokeScript = `addEventListener('load', () => {
  window.chrome.webview.postMessage('` + MessageSmoke + `' + JSON.stringify([location.href, document.title]));
});`

// SmokeLoaded reads a message SmokeScript posted. It answers the page's title
// when the message reports a load that ends the smoke run
// (shellpolicy.SmokeLoaded), and false for anything else: another message, a
// malformed one, a document from elsewhere (about:blank included), or a page
// asking to be reopened.
func SmokeLoaded(app *url.URL, message string) (title string, ok bool) {
	rest, found := strings.CutPrefix(message, MessageSmoke)
	if !found {
		return "", false
	}
	var fields []string
	if json.Unmarshal([]byte(rest), &fields) != nil || len(fields) != 2 {
		return "", false
	}
	if !shellpolicy.SmokeLoaded(app, fields[0], fields[1]) {
		return "", false
	}
	return fields[1], true
}

// ProcessFailure is which WebView2 process failed, as far as the window cares.
type ProcessFailure int

const (
	// FailureOther is a process WebView2 restarts by itself (GPU, utility,
	// a frame's renderer); the page carries on.
	FailureOther ProcessFailure = iota
	// FailureBrowser is the browser process: the control is gone and only a
	// new environment and controller bring the page back.
	FailureBrowser
	// FailureRender is the page's renderer exiting or hanging: the control
	// is blank until the page is reloaded.
	FailureRender
)

func (f ProcessFailure) String() string {
	switch f {
	case FailureBrowser:
		return "browser"
	case FailureRender:
		return "renderer"
	}
	return "helper"
}

// FailureKind maps COREWEBVIEW2_PROCESS_FAILED_KIND, the value a ProcessFailed
// event carries, to what the window does about it.
func FailureKind(kind int32) ProcessFailure {
	switch kind {
	case 0: // BROWSER_PROCESS_EXITED
		return FailureBrowser
	case 1, 2: // RENDER_PROCESS_EXITED, RENDER_PROCESS_UNRESPONSIVE
		return FailureRender
	}
	return FailureOther
}

// Recovery is what the window does about a failed process.
type Recovery int

const (
	// RecoverNone leaves it to WebView2.
	RecoverNone Recovery = iota
	// RecoverReload reloads the page in the same control.
	RecoverReload
	// RecoverRestart closes the control and creates it again.
	RecoverRestart
	// RecoverGiveUp closes the window and says why, rather than leave a
	// blank one on the screen.
	RecoverGiveUp
)

// RecoveryWindow is how soon after a recovery a second failure means the
// recovery did not work.
const RecoveryWindow = time.Minute

// FailurePolicy decides how the window answers WebView2's ProcessFailed: a
// failure that blanks the page is recovered from once, and a second one
// within RecoveryWindow of that recovery gives up. A failure after the window
// has passed is a new incident and is recovered from again. The zero value
// is ready to use.
type FailurePolicy struct {
	lastRecovery time.Time
	recovered    bool
	gaveUp       bool
}

// Decide is the answer to failure f at now.
func (p *FailurePolicy) Decide(f ProcessFailure, now time.Time) Recovery {
	if p.gaveUp || f == FailureOther {
		return RecoverNone
	}
	if p.recovered && now.Sub(p.lastRecovery) < RecoveryWindow {
		p.gaveUp = true
		return RecoverGiveUp
	}
	p.recovered, p.lastRecovery = true, now
	if f == FailureBrowser {
		return RecoverRestart
	}
	return RecoverReload
}

// GaveUpError is the error a window that gave up returns, and the text of the
// message it shows.
func GaveUpError(f ProcessFailure) error {
	return fmt.Errorf("the ccdad window stopped: its WebView2 %s process failed again soon after the window recovered from the last failure; run `ccdad app` to open it again", f)
}
