package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
)

// The mini window is undecorated and kept above, so it is the one window a
// user places deliberately; it comes back where it was left.

type point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type rect struct {
	X, Y, W, H int
}

// statePath is $XDG_STATE_HOME/ccdad/desktop-mini.json, with the spec's
// fallback of ~/.local/state. A relative XDG_STATE_HOME is invalid by the
// spec and is ignored rather than resolved against whatever the working
// directory happens to be.
func statePath(getenv func(string) string, home string) string {
	base := getenv("XDG_STATE_HOME")
	if base == "" || !filepath.IsAbs(base) {
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "ccdad", "desktop-mini.json")
}

func loadPosition(path string) (point, bool) {
	if path == "" {
		return point{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return point{}, false
	}
	var p point
	if json.Unmarshal(raw, &p) != nil {
		return point{}, false
	}
	return p, true
}

func savePosition(path string, p point) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(raw, '\n'), 0o600)
}

// restorable reports whether a window of size w×h placed at p would still be
// reachable: at least a grab-sized corner of it on some monitor. A monitor
// unplugged since the last run must not strand an undecorated window where
// nobody can reach it.
func restorable(p point, w, h int, monitors []rect) bool {
	const grab = 48
	for _, m := range monitors {
		if p.X+grab <= m.X+m.W && p.X+w-grab >= m.X &&
			p.Y >= m.Y && p.Y+grab <= m.Y+m.H {
			return true
		}
	}
	return false
}
