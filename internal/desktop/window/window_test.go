package window

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// ico builds an .ico file holding one image per width, each image's bytes
// being its width repeated, so a test can tell which one came back.
func ico(widths ...int) []byte {
	head := make([]byte, 6+16*len(widths))
	binary.LittleEndian.PutUint16(head[2:], 1)
	binary.LittleEndian.PutUint16(head[4:], uint16(len(widths)))
	var body []byte
	for i, w := range widths {
		e := head[6+16*i:]
		b := byte(w)
		if w == 256 {
			b = 0
		}
		e[0], e[1] = b, b
		img := []byte{byte(w), byte(w), byte(w)}
		binary.LittleEndian.PutUint32(e[8:], uint32(len(img)))
		binary.LittleEndian.PutUint32(e[12:], uint32(len(head)+len(body)))
		body = append(body, img...)
	}
	return append(head, body...)
}

func TestPickIconChoosesTheBestFit(t *testing.T) {
	file := ico(16, 32, 48, 256)
	for _, c := range []struct{ size, want int }{
		{16, 16}, {32, 32}, {48, 48},
		{24, 32},   // the smallest larger one scales down best
		{40, 48},   //
		{64, 256},  // 256 is stored as 0
		{512, 256}, // nothing larger: the largest
		{8, 16},
	} {
		img, err := PickIcon(file, c.size)
		if err != nil {
			t.Fatalf("PickIcon(%d): %v", c.size, err)
		}
		if img.Width != c.want || img.Height != c.want || int(img.Data[0]) != c.want%256 {
			t.Errorf("PickIcon(%d) = %dx%d, want %d", c.size, img.Width, img.Height, c.want)
		}
	}
	if img, _ := PickIcon(ico(48, 16), 4); img.Width != 16 {
		t.Errorf("below every size, PickIcon = %d, want the smallest, 16", img.Width)
	}
}

func TestPickIconRefusesMalformedFiles(t *testing.T) {
	good := ico(32)
	pastEnd := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(pastEnd[6+12:], uint32(len(good)))
	huge := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(huge[6+8:], 0xFFFFFFFF)
	for name, data := range map[string][]byte{
		"empty":          nil,
		"png signature":  []byte("\x89PNG\r\n\x1a\n"),
		"cursor type":    {0, 0, 2, 0, 1, 0},
		"no images":      {0, 0, 1, 0, 0, 0},
		"truncated dir":  good[:10],
		"offset at end":  pastEnd,
		"size overflows": huge,
	} {
		if _, err := PickIcon(data, 32); err == nil {
			t.Errorf("%s: PickIcon accepted it", name)
		}
	}
}
