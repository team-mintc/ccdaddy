package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStatePath(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if got, want := statePath(env(map[string]string{"XDG_STATE_HOME": "/x/state"}), "/home/u"), "/x/state/ccdad/desktop-mini.json"; got != want {
		t.Errorf("statePath = %q, want %q", got, want)
	}
	if got, want := statePath(env(nil), "/home/u"), "/home/u/.local/state/ccdad/desktop-mini.json"; got != want {
		t.Errorf("statePath without XDG_STATE_HOME = %q, want %q", got, want)
	}
	if got, want := statePath(env(map[string]string{"XDG_STATE_HOME": "rel"}), "/home/u"), "/home/u/.local/state/ccdad/desktop-mini.json"; got != want {
		t.Errorf("statePath with a relative XDG_STATE_HOME = %q, want %q", got, want)
	}
	if got := statePath(env(nil), ""); got != "" {
		t.Errorf("statePath with no home = %q, want nothing", got)
	}
}

func TestPositionRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "ccdad", "desktop-mini.json")
	if _, ok := loadPosition(path); ok {
		t.Fatal("loaded a position that was never saved")
	}
	if err := savePosition(path, point{X: 1200, Y: -40}); err != nil {
		t.Fatal(err)
	}
	got, ok := loadPosition(path)
	if !ok || got != (point{X: 1200, Y: -40}) {
		t.Fatalf("loadPosition = %+v, %v", got, ok)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("position file mode = %v, want 0600", st.Mode().Perm())
	}
}

func TestLoadPositionIgnoresGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadPosition(path); ok {
		t.Fatal("a corrupt file produced a position")
	}
	if _, ok := loadPosition(""); ok {
		t.Fatal("no path produced a position")
	}
}

func TestRestorable(t *testing.T) {
	monitors := []rect{{0, 0, 1920, 1080}, {1920, 0, 1280, 1024}}
	cases := []struct {
		p    point
		want bool
	}{
		{point{100, 100}, true},
		{point{2500, 900}, true},             // on the second monitor
		{point{1920 - 340, 1080 - 48}, true}, // bottom-right corner, still grabbable
		{point{4000, 100}, false},            // right of everything: monitor unplugged
		{point{100, 1080}, false},            // below the first monitor, nothing under it there
		{point{-340 + 47, 100}, false},       // less than a grab of it left on screen
		{point{100, -10}, false},             // top edge above the work area hides the grab strip
	}
	for _, c := range cases {
		if got := restorable(c.p, 340, 240, monitors); got != c.want {
			t.Errorf("restorable(%+v) = %v, want %v", c.p, got, c.want)
		}
	}
	if restorable(point{0, 0}, 340, 240, nil) {
		t.Error("restorable with no monitors known must say no")
	}
}
