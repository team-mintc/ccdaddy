package shellpolicy

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
)

// Size is a window's client size in pixels at 96 DPI (Windows scales it to the
// monitor; GTK works in its own scaled units).
func Size(mini bool) (width, height int) {
	if mini {
		return 340, 240
	}
	return 1100, 760
}

// Rect is a screen rectangle in pixels; Right and Bottom are exclusive.
type Rect struct{ Left, Top, Right, Bottom int }

// Size is the rectangle's width and height.
func (r Rect) Size() (width, height int) { return r.Right - r.Left, r.Bottom - r.Top }

// Position is a window's top-left corner in screen pixels.
type Position struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// Corner places a w x h window margin pixels inside the bottom-right corner of
// work, the screen area the taskbar leaves -- where a desktop widget sits. A
// work area too small for it pins the window to the top-left instead of
// pushing it off the screen.
func Corner(work Rect, w, h, margin int) Position {
	x := max(work.Right-margin-w, work.Left)
	y := max(work.Bottom-margin-h, work.Top)
	return Position{X: x, Y: y}
}

// Grab is how much of a window, in pixels, must be left on a work area for a
// remembered position to be used again: enough to take hold of it.
const Grab = 48

// Restorable reports whether a w x h window placed at p would still be
// reachable: a Grab-sized piece of its top edge on some monitor's work area.
// The top edge is the one that matters, because that is where a title bar --
// or the mini window's drag strip -- is. A monitor unplugged since the last
// run must not strand a window where nobody can reach it, and with no
// monitors known nothing is restorable.
func Restorable(p Position, w, h int, work []Rect) bool {
	for _, m := range work {
		if p.X+Grab <= m.Right && p.X+w-Grab >= m.Left &&
			p.Y >= m.Top && p.Y+Grab <= m.Bottom {
			return true
		}
	}
	return false
}

// StateFile is the remembered window state, in the store. Every shell keeps
// both modes' positions in this one file.
const StateFile = "app-window.json"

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

// readState reads the state file. A missing file, or one that does not
// parse, is an empty state: there is nothing in it to keep. Any other read
// error is returned, so that a save does not overwrite the other mode's
// position in a file it merely failed to read.
func readState(path string) (state, error) {
	var s state
	data, err := atomicfile.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state{}, nil
	}
	if err != nil {
		return state{}, err
	}
	if json.Unmarshal(data, &s) != nil {
		return state{}, nil
	}
	return s, nil
}

// LoadPosition returns the position last saved for a mode. A missing or
// unreadable file is no position: the window opens where the system puts it,
// and the next move writes a good file.
func LoadPosition(dir string, mini bool) (Position, bool) {
	s, err := readState(filepath.Join(dir, StateFile))
	p := *s.slot(mini)
	if err != nil || p == nil {
		return Position{}, false
	}
	return *p, true
}

// SavePosition records a mode's position and keeps the other mode's. A file
// that exists but cannot be read is left alone.
func SavePosition(dir string, mini bool, p Position) error {
	path := filepath.Join(dir, StateFile)
	s, err := readState(path)
	if err != nil {
		return err
	}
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

// LegacyMiniPath is where the Linux window kept its mini position before
// StateFile: $XDG_STATE_HOME/ccdad/desktop-mini.json, with the spec's fallback
// of ~/.local/state. A relative XDG_STATE_HOME is invalid by the spec and is
// ignored rather than resolved against whatever the working directory
// happens to be. With neither there is no path.
func LegacyMiniPath(getenv func(string) string, home string) string {
	base := getenv("XDG_STATE_HOME")
	if base == "" || !filepath.IsAbs(base) {
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "ccdad", "desktop-mini.json")
}

// MigrateLegacyMini moves the position in the legacy file at legacy, a bare
// {"x":..,"y":..}, into StateFile's mini slot under dir, and removes the
// legacy file. A mini position StateFile already holds is newer and wins. A
// legacy file that does not parse holds nothing to keep and is removed too.
// It is removed only once its position is safely in StateFile, so a failed
// write is retried at the next start; with no legacy file it does nothing.
func MigrateLegacyMini(dir, legacy string) error {
	if legacy == "" {
		return nil
	}
	raw, err := os.ReadFile(legacy)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var p Position
	if json.Unmarshal(raw, &p) == nil {
		if _, ok := LoadPosition(dir, true); !ok {
			if err := SavePosition(dir, true, p); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(legacy); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
