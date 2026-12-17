// Package window is the native window `ccdad app` opens on Windows: a plain
// Win32 window hosting a WebView2 control pointed at the dashboard URL `ccdad
// app-url` prints.
//
// Everything a test can reach lives in this file and builds on every
// platform: the window's geometry and names, which URL it will load and where
// a navigation may go, the remembered position, and the icon chosen out of an
// .ico file. window_windows.go and webview2_windows.go are the only code that
// talks to the operating system, and nothing in them runs before Run is
// called -- no package init, no COM apartment, no locked thread -- so linking
// this package into the headless binary changes nothing about it.
package window

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
)

// Options is one window.
type Options struct {
	// URL asks for the address the window loads, which CheckURL must
	// accept. It is called only once this launch is known to be the one
	// that opens a window: a launch that focuses a running window never
	// asks.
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

// Size is the window's client size in pixels at 96 DPI.
func Size(mini bool) (width, height int) {
	if mini {
		return 340, 240
	}
	return 1100, 760
}

// miniMargin is the gap, at 96 DPI, between a mini window placed for the first
// time and the corner of the screen's work area.
const miniMargin = 16

// Rect is a screen rectangle in pixels; Right and Bottom are exclusive.
type Rect struct{ Left, Top, Right, Bottom int }

// Corner places a w x h window margin pixels inside the bottom-right corner of
// work, the screen area the taskbar leaves -- where a desktop widget sits. A
// work area too small for it pins the window to the top-left instead of
// pushing it off the screen.
func Corner(work Rect, w, h, margin int) Position {
	x := max(work.Right-margin-w, work.Left)
	y := max(work.Bottom-margin-h, work.Top)
	return Position{X: x, Y: y}
}

// Scale converts a 96-DPI length to dpi.
func Scale(v int, dpi uint32) int {
	if dpi == 0 {
		return v
	}
	return v * int(dpi) / 96
}

// CheckURL accepts the URL the window may load: plain http to a loopback
// address with an explicit port, which is what the local API serves. Anything
// else is refused before a window opens -- the window is a trusted shell, and
// the URL it is handed carries the API's session token.
func CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("the app URL %q does not parse: %v", raw, err)
	}
	if u.Scheme != "http" {
		return nil, fmt.Errorf("the app URL %q is not http", raw)
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("the app URL %q does not point at a loopback address", raw)
	}
	if u.Port() == "" {
		return nil, fmt.Errorf("the app URL %q names no port", raw)
	}
	return u, nil
}

// Nav is what the window does with a navigation.
type Nav int

const (
	// NavAllow lets the window navigate: the target is the app's own origin.
	NavAllow Nav = iota
	// NavExternal cancels it and opens the target in the user's browser.
	NavExternal
	// NavDrop cancels it and does nothing else.
	NavDrop
)

// Navigation decides where a navigation the page asked for may go. Only the
// app's own origin stays in the window; a web link goes to the browser, where
// the page it names has none of the window's trust; anything else (file:,
// javascript:, a custom scheme) is dropped.
func Navigation(app *url.URL, target string) Nav {
	t, err := url.Parse(target)
	if err != nil {
		return NavDrop
	}
	switch strings.ToLower(t.Scheme) {
	case "http", "https":
	case "about":
		// about:blank is what WebView2 loads before the first navigation.
		if t.Opaque == "blank" {
			return NavAllow
		}
		return NavDrop
	default:
		return NavDrop
	}
	if strings.EqualFold(t.Scheme, app.Scheme) && strings.EqualFold(t.Host, app.Host) {
		return NavAllow
	}
	return NavExternal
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

// StateFile is the remembered window state, in the store.
const StateFile = "app-window.json"

// Position is a window's top-left corner in screen pixels.
type Position struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type state struct {
	Full *Position `json:"full,omitempty"`
	Mini *Position `json:"mini,omitempty"`
}

func (s *state) slot(mini bool) **Position {
	if mini {
		return &s.Mini
	}
	return &s.Full
}

func readState(path string) state {
	var s state
	data, err := atomicfile.ReadFile(path)
	if err != nil {
		return state{}
	}
	if json.Unmarshal(data, &s) != nil {
		return state{}
	}
	return s
}

// LoadPosition returns the position last saved for a mode. A missing or
// unreadable file is no position: the window opens where the system puts it,
// and the next move writes a good file.
func LoadPosition(dir string, mini bool) (Position, bool) {
	s := readState(filepath.Join(dir, StateFile))
	p := *s.slot(mini)
	if p == nil {
		return Position{}, false
	}
	return *p, true
}

// SavePosition records a mode's position and keeps the other mode's.
func SavePosition(dir string, mini bool, p Position) error {
	path := filepath.Join(dir, StateFile)
	s := readState(path)
	*s.slot(mini) = &p
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(data, '\n'), 0o600)
}

// IconImage is one image inside an .ico file.
type IconImage struct {
	Width, Height int
	// Data is the image resource itself: a PNG stream or a BMP without its
	// file header, which is what CreateIconFromResourceEx takes.
	Data []byte
}

// PickIcon chooses the image in an .ico file that best fits a square of size
// pixels: an exact match, else the smallest larger one (scaled down), else the
// largest. A malformed file is an error, never a panic.
func PickIcon(ico []byte, size int) (IconImage, error) {
	const header, entry = 6, 16
	if len(ico) < header || binary.LittleEndian.Uint16(ico[0:]) != 0 || binary.LittleEndian.Uint16(ico[2:]) != 1 {
		return IconImage{}, errors.New("not an .ico file")
	}
	count := int(binary.LittleEndian.Uint16(ico[4:]))
	if count == 0 || len(ico) < header+count*entry {
		return IconImage{}, errors.New("the .ico directory is truncated")
	}
	// rank orders candidates: an exact fit, then larger ones nearest first,
	// then smaller ones nearest first. Lower wins.
	rank := func(w int) [2]int {
		switch {
		case w == size:
			return [2]int{0, 0}
		case w > size:
			return [2]int{1, w - size}
		}
		return [2]int{2, size - w}
	}
	var best IconImage
	found := false
	for i := 0; i < count; i++ {
		e := ico[header+i*entry:]
		w, h := int(e[0]), int(e[1])
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		n := int(binary.LittleEndian.Uint32(e[8:]))
		off := int(binary.LittleEndian.Uint32(e[12:]))
		if n <= 0 || off < 0 || off > len(ico) || n > len(ico)-off {
			return IconImage{}, fmt.Errorf("the .ico image %d lies outside the file", i)
		}
		c := IconImage{Width: w, Height: h, Data: ico[off : off+n]}
		if r, b := rank(c.Width), rank(best.Width); !found || r[0] < b[0] || (r[0] == b[0] && r[1] < b[1]) {
			best, found = c, true
		}
	}
	return best, nil
}
