package window

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModesAreSeparateInstances(t *testing.T) {
	if Title(true) == Title(false) {
		t.Errorf("both modes are titled %q: a second launch could focus the other mode's window", Title(true))
	}
	if MutexName(true) == MutexName(false) {
		t.Errorf("both modes lock %q: the mini window could never open beside the full one", MutexName(true))
	}
	for _, mini := range []bool{false, true} {
		if !strings.HasPrefix(MutexName(mini), `Local\`) {
			t.Errorf("MutexName(%v) = %q, want the per-session Local\\ namespace", mini, MutexName(mini))
		}
	}
}

func TestMiniWindowIsWidgetSized(t *testing.T) {
	if w, h := Size(true); w != 340 || h != 240 {
		t.Errorf("Size(mini) = %dx%d, want 340x240", w, h)
	}
	fw, fh := Size(false)
	if mw, mh := Size(true); fw <= mw || fh <= mh {
		t.Errorf("the full window %dx%d is not larger than the mini one %dx%d", fw, fh, mw, mh)
	}
}

func TestScale(t *testing.T) {
	for _, c := range []struct {
		v    int
		dpi  uint32
		want int
	}{{340, 96, 340}, {340, 144, 510}, {240, 192, 480}, {340, 0, 340}} {
		if got := Scale(c.v, c.dpi); got != c.want {
			t.Errorf("Scale(%d, %d) = %d, want %d", c.v, c.dpi, got, c.want)
		}
	}
}

func TestCornerSitsInsideTheWorkArea(t *testing.T) {
	work := Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1040}
	if got := Corner(work, 340, 240, 16); got != (Position{X: 1564, Y: 784}) {
		t.Errorf("Corner = %+v, want {1564 784}", got)
	}
	// A secondary monitor left of the primary has negative coordinates.
	left := Rect{Left: -1280, Top: 0, Right: 0, Bottom: 1000}
	if got := Corner(left, 340, 240, 16); got != (Position{X: -356, Y: 744}) {
		t.Errorf("Corner on a left monitor = %+v, want {-356 744}", got)
	}
	tiny := Rect{Left: 10, Top: 20, Right: 200, Bottom: 100}
	if got := Corner(tiny, 340, 240, 16); got != (Position{X: 10, Y: 20}) {
		t.Errorf("Corner in a too-small area = %+v, want its top-left {10 20}", got)
	}
}

func TestCheckURL(t *testing.T) {
	for _, c := range []struct {
		raw string
		ok  bool
	}{
		{"http://127.0.0.1:41234/app/#t=abc", true},
		{"  http://127.0.0.1:41234/app/?mode=mini#t=abc\n", true},
		{"http://[::1]:41234/app/", true},
		{"https://127.0.0.1:41234/app/", false},
		{"http://localhost:41234/app/", false},
		{"http://example.com:41234/app/", false},
		{"http://10.0.0.5:41234/app/", false},
		{"http://127.0.0.1/app/", false},
		{"file:///C:/app.html", false},
		{"", false},
		{"::", false},
	} {
		_, err := CheckURL(c.raw)
		if (err == nil) != c.ok {
			t.Errorf("CheckURL(%q) error = %v, want ok=%v", c.raw, err, c.ok)
		}
	}
}

func TestNavigationKeepsOnlyTheAppOrigin(t *testing.T) {
	app, err := CheckURL("http://127.0.0.1:41234/app/#t=abc")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		target string
		want   Nav
	}{
		{"http://127.0.0.1:41234/app/?mode=full", NavAllow},
		{"http://127.0.0.1:41234/v1/view", NavAllow},
		{"about:blank", NavAllow},
		{"http://127.0.0.1:9999/app/", NavExternal},
		{"https://127.0.0.1:41234/app/", NavExternal},
		{"https://github.com/team-mintc/ccdaddy", NavExternal},
		{"http://example.com/", NavExternal},
		{"file:///C:/Windows/win.ini", NavDrop},
		{"javascript:alert(1)", NavDrop},
		{"about:config", NavDrop},
		{"ms-settings:", NavDrop},
		{"%zz", NavDrop},
	} {
		if got := Navigation(app, c.target); got != c.want {
			t.Errorf("Navigation(%q) = %d, want %d", c.target, got, c.want)
		}
	}
}

func TestDragScriptPostsTheMessageTheWindowHandles(t *testing.T) {
	if !strings.Contains(DragScript, "postMessage('"+MessageDrag+"')") {
		t.Errorf("DragScript does not post %q", MessageDrag)
	}
}

func TestPositionIsRememberedPerMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	if _, ok := LoadPosition(dir, true); ok {
		t.Fatal("a position was loaded before any was saved")
	}
	if err := SavePosition(dir, true, Position{X: -300, Y: 40}); err != nil {
		t.Fatal(err)
	}
	if err := SavePosition(dir, false, Position{X: 100, Y: 200}); err != nil {
		t.Fatal(err)
	}
	if p, ok := LoadPosition(dir, true); !ok || p != (Position{X: -300, Y: 40}) {
		t.Errorf("mini position = %+v, %v; want {-300 40}, true", p, ok)
	}
	if p, ok := LoadPosition(dir, false); !ok || p != (Position{X: 100, Y: 200}) {
		t.Errorf("full position = %+v, %v; want {100 200}, true", p, ok)
	}
	info, err := os.Stat(filepath.Join(dir, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("%s is mode %v, want no group or other access", StateFile, perm)
	}
}

func TestAnUnreadableStateFileIsNoPosition(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, StateFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadPosition(dir, true); ok {
		t.Error("a corrupt state file produced a position")
	}
	if err := SavePosition(dir, true, Position{X: 1, Y: 2}); err != nil {
		t.Fatalf("saving over a corrupt file: %v", err)
	}
	if p, ok := LoadPosition(dir, true); !ok || p != (Position{X: 1, Y: 2}) {
		t.Errorf("after saving over it, position = %+v, %v", p, ok)
	}
}

func TestRectSizeIsRightMinusLeft(t *testing.T) {
	for _, c := range []struct {
		r    Rect
		w, h int
	}{
		{Rect{Left: 100, Top: 50, Right: 1750, Bottom: 1240}, 1650, 1190},
		// WM_DPICHANGED's suggestion on a monitor left of the primary.
		{Rect{Left: -1700, Top: -20, Right: -50, Bottom: 1170}, 1650, 1190},
		{Rect{}, 0, 0},
	} {
		if w, h := c.r.Size(); w != c.w || h != c.h {
			t.Errorf("%+v.Size() = %dx%d, want %dx%d", c.r, w, h, c.w, c.h)
		}
	}
}

func TestFailureKindMapsWebView2Kinds(t *testing.T) {
	for kind, want := range map[int32]ProcessFailure{
		0:  FailureBrowser, // BROWSER_PROCESS_EXITED
		1:  FailureRender,  // RENDER_PROCESS_EXITED
		2:  FailureRender,  // RENDER_PROCESS_UNRESPONSIVE
		3:  FailureOther,   // FRAME_RENDER_PROCESS_EXITED
		4:  FailureOther,   // UTILITY_PROCESS_EXITED
		6:  FailureOther,   // GPU_PROCESS_EXITED
		9:  FailureOther,   // UNKNOWN_PROCESS_EXITED
		99: FailureOther,
	} {
		if got := FailureKind(kind); got != want {
			t.Errorf("FailureKind(%d) = %v, want %v", kind, got, want)
		}
	}
}

func TestFailurePolicyRecoversOnceThenGivesUp(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	type step struct {
		at   time.Duration
		f    ProcessFailure
		want Recovery
	}
	for name, steps := range map[string][]step{
		"a renderer is reloaded, then given up on": {
			{0, FailureRender, RecoverReload},
			{10 * time.Second, FailureRender, RecoverGiveUp},
		},
		"the browser is restarted, then given up on": {
			{0, FailureBrowser, RecoverRestart},
			{RecoveryWindow - time.Second, FailureBrowser, RecoverGiveUp},
		},
		"a renderer failing after a browser restart still counts": {
			{0, FailureBrowser, RecoverRestart},
			{5 * time.Second, FailureRender, RecoverGiveUp},
		},
		"a failure after the window is a new incident": {
			{0, FailureRender, RecoverReload},
			{RecoveryWindow, FailureRender, RecoverReload},
			{RecoveryWindow + 30*time.Second, FailureBrowser, RecoverGiveUp},
		},
		"helper processes are left to WebView2 and do not count": {
			{0, FailureOther, RecoverNone},
			{time.Second, FailureRender, RecoverReload},
			{2 * time.Second, FailureOther, RecoverNone},
			{RecoveryWindow + 2*time.Second, FailureRender, RecoverReload},
		},
		"nothing more after giving up": {
			{0, FailureRender, RecoverReload},
			{time.Second, FailureRender, RecoverGiveUp},
			{2 * time.Second, FailureRender, RecoverNone},
			{time.Hour, FailureBrowser, RecoverNone},
		},
	} {
		var p FailurePolicy
		for i, s := range steps {
			if got := p.Decide(s.f, t0.Add(s.at)); got != s.want {
				t.Errorf("%s: step %d (%v at %v) = %v, want %v", name, i, s.f, s.at, got, s.want)
			}
		}
	}
}

func TestGaveUpErrorNamesTheProcessAndTheWayBack(t *testing.T) {
	msg := GaveUpError(FailureRender).Error()
	for _, want := range []string{"renderer", "ccdad app"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q does not mention %q", msg, want)
		}
	}
}
