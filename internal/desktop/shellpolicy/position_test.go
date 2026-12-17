package shellpolicy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMiniWindowIsWidgetSized(t *testing.T) {
	if w, h := Size(true); w != 340 || h != 240 {
		t.Errorf("Size(mini) = %dx%d, want 340x240", w, h)
	}
	fw, fh := Size(false)
	if mw, mh := Size(true); fw <= mw || fh <= mh {
		t.Errorf("the full window %dx%d is not larger than the mini one %dx%d", fw, fh, mw, mh)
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

func TestRestorable(t *testing.T) {
	work := []Rect{{0, 0, 1920, 1080}, {1920, 0, 3200, 1024}}
	for _, c := range []struct {
		p    Position
		want bool
	}{
		{Position{100, 100}, true},
		{Position{2500, 900}, true},             // on the second monitor
		{Position{1920 - 340, 1080 - 48}, true}, // bottom-right corner, still grabbable
		{Position{4000, 100}, false},            // right of everything: monitor unplugged
		{Position{100, 1080}, false},            // below the first monitor, nothing under it there
		{Position{-340 + 47, 100}, false},       // less than a grab of it left on screen
		{Position{100, -10}, false},             // top edge above the work area hides the grab strip
	} {
		if got := Restorable(c.p, 340, 240, work); got != c.want {
			t.Errorf("Restorable(%+v) = %v, want %v", c.p, got, c.want)
		}
	}
	// A monitor left of the primary has negative coordinates.
	if !Restorable(Position{-1000, 40}, 340, 240, []Rect{{-1280, 0, 0, 1000}}) {
		t.Error("a window on a monitor left of the primary is not restorable")
	}
	if Restorable(Position{0, 0}, 340, 240, nil) {
		t.Error("Restorable with no monitors known must say no")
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

func TestSavingNeverOverwritesAStateFileItCouldNotRead(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file this user cannot read")
	}
	dir := t.TempDir()
	if err := SavePosition(dir, true, Position{X: 5, Y: 6}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, StateFile)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if err := SavePosition(dir, false, Position{X: 1, Y: 2}); err == nil {
		t.Error("saving over a state file it could not read succeeded")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok := LoadPosition(dir, true); !ok || p != (Position{X: 5, Y: 6}) {
		t.Errorf("the mini position is %+v, %v after the failed save; want {5 6}, true", p, ok)
	}
}

func TestLegacyMiniPath(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	root := t.TempDir() // absolute on every platform
	xdg := filepath.Join(root, "x", "state")
	home := filepath.Join(root, "home", "u")
	if got, want := LegacyMiniPath(env(map[string]string{"XDG_STATE_HOME": xdg}), home), filepath.Join(xdg, "ccdad", "desktop-mini.json"); got != want {
		t.Errorf("LegacyMiniPath = %q, want %q", got, want)
	}
	if got, want := LegacyMiniPath(env(nil), home), filepath.Join(home, ".local", "state", "ccdad", "desktop-mini.json"); got != want {
		t.Errorf("LegacyMiniPath without XDG_STATE_HOME = %q, want %q", got, want)
	}
	if got, want := LegacyMiniPath(env(map[string]string{"XDG_STATE_HOME": "rel"}), home), filepath.Join(home, ".local", "state", "ccdad", "desktop-mini.json"); got != want {
		t.Errorf("LegacyMiniPath with a relative XDG_STATE_HOME = %q, want %q", got, want)
	}
	if got := LegacyMiniPath(env(nil), ""); got != "" {
		t.Errorf("LegacyMiniPath with no home = %q, want nothing", got)
	}
}

func writeLegacy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "ccdad", "desktop-mini.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func gone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

func TestMigrateLegacyMiniMovesThePositionIntoTheStore(t *testing.T) {
	legacy := writeLegacy(t, `{"x":1200,"y":-40}`+"\n")
	dir := filepath.Join(t.TempDir(), "store")
	if err := SavePosition(dir, false, Position{X: 5, Y: 6}); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyMini(dir, legacy); err != nil {
		t.Fatal(err)
	}
	if p, ok := LoadPosition(dir, true); !ok || p != (Position{X: 1200, Y: -40}) {
		t.Errorf("mini position after migration = %+v, %v; want {1200 -40}, true", p, ok)
	}
	if p, ok := LoadPosition(dir, false); !ok || p != (Position{X: 5, Y: 6}) {
		t.Errorf("the full position was lost: %+v, %v", p, ok)
	}
	if !gone(t, legacy) {
		t.Error("the legacy file is still there: the migration would run again")
	}
	// Once is once: a second run with no legacy file changes nothing.
	if err := SavePosition(dir, true, Position{X: 7, Y: 8}); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyMini(dir, legacy); err != nil {
		t.Fatal(err)
	}
	if p, _ := LoadPosition(dir, true); p != (Position{X: 7, Y: 8}) {
		t.Errorf("a second migration moved the window to %+v", p)
	}
}

func TestMigrateLegacyMiniKeepsANewerStorePosition(t *testing.T) {
	legacy := writeLegacy(t, `{"x":1,"y":2}`)
	dir := t.TempDir()
	if err := SavePosition(dir, true, Position{X: 30, Y: 40}); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyMini(dir, legacy); err != nil {
		t.Fatal(err)
	}
	if p, _ := LoadPosition(dir, true); p != (Position{X: 30, Y: 40}) {
		t.Errorf("the legacy file overwrote the store's position: %+v", p)
	}
	if !gone(t, legacy) {
		t.Error("the legacy file was kept")
	}
}

func TestMigrateLegacyMiniDropsGarbage(t *testing.T) {
	legacy := writeLegacy(t, "{not json")
	dir := t.TempDir()
	if err := MigrateLegacyMini(dir, legacy); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadPosition(dir, true); ok {
		t.Error("a corrupt legacy file produced a position")
	}
	if !gone(t, legacy) {
		t.Error("the corrupt legacy file was kept")
	}
	if err := MigrateLegacyMini(dir, ""); err != nil {
		t.Errorf("no legacy path: %v", err)
	}
}

func TestMigrateLegacyMiniKeepsTheFileWhenTheStoreCannotBeWritten(t *testing.T) {
	legacy := writeLegacy(t, `{"x":1,"y":2}`)
	// A store path under a regular file cannot be created.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyMini(filepath.Join(blocker, "store"), legacy); err == nil {
		t.Fatal("a store that cannot be written migrated anyway")
	}
	if gone(t, legacy) {
		t.Error("the legacy file was removed although its position went nowhere")
	}
}
