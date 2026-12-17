package autostart

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
)

// hiddenEntry is what a user writes to switch off a machine-wide autostart
// entry of the same name, which XDG has no other way to express: deleting a
// user file leaves the /etc/xdg one in force.
const hiddenEntry = "[Desktop Entry]\nType=Application\nName=ccdad tray\nHidden=true\n"

// XDG is the Linux login item. It is plain files, so it is built and tested
// on every platform; NewSystem hands it out only on Linux.
type XDG struct {
	// ConfigHome is $XDG_CONFIG_HOME, already defaulted to ~/.config.
	ConfigHome string
	// ConfigDirs is $XDG_CONFIG_DIRS, already defaulted to /etc/xdg: where a
	// package puts a machine-wide entry.
	ConfigDirs []string
}

// NewXDG resolves the XDG base directories from the environment, with the
// specification's defaults.
func NewXDG(getenv func(string) string, home string) XDG {
	configHome := getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(configHome) {
		configHome = filepath.Join(home, ".config")
	}
	var dirs []string
	for _, d := range filepath.SplitList(getenv("XDG_CONFIG_DIRS")) {
		if filepath.IsAbs(d) {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		dirs = []string{"/etc/xdg"}
	}
	return XDG{ConfigHome: configHome, ConfigDirs: dirs}
}

func (x XDG) path() string { return filepath.Join(x.ConfigHome, "autostart", XDGFileName) }

// Where is the user entry's path.
func (x XDG) Where() string { return x.path() }

// Registered is true when the user entry exists and is not hidden, or when
// there is none and a machine-wide entry is in force.
func (x XDG) Registered() (bool, error) {
	body, err := os.ReadFile(x.path())
	switch {
	case err == nil:
		return !hides(body), nil
	case errors.Is(err, fs.ErrNotExist):
		return x.machineWide()
	default:
		return false, err
	}
}

// Enable writes the user entry for exe, replacing a hidden one.
func (x XDG) Enable(exe string) (bool, error) {
	entry, err := XDGEntry(exe)
	if err != nil {
		return false, err
	}
	want := []byte(entry)
	if have, err := os.ReadFile(x.path()); err == nil && bytes.Equal(have, want) {
		return false, nil
	}
	return true, x.write(want)
}

// Disable removes the user entry, and where a machine-wide entry would then
// start ccdad anyway, writes a hidden one in its place.
func (x XDG) Disable() (bool, error) {
	machine, err := x.machineWide()
	if err != nil {
		return false, err
	}
	have, err := os.ReadFile(x.path())
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if machine {
		if exists && hides(have) {
			return false, nil
		}
		return true, x.write([]byte(hiddenEntry))
	}
	if !exists {
		return false, nil
	}
	if err := os.Remove(x.path()); err != nil {
		return false, err
	}
	return !hides(have), nil
}

// Owned is true when the user entry exists and is not hidden.
func (x XDG) Owned() (bool, error) {
	body, err := os.ReadFile(x.path())
	switch {
	case err == nil:
		return !hides(body), nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

// Remove deletes the user entry if it starts ccdad, and leaves a hidden one
// (the user's own choice) and any machine-wide one alone.
func (x XDG) Remove() (bool, error) {
	owned, err := x.Owned()
	if err != nil || !owned {
		return false, err
	}
	if err := os.Remove(x.path()); err != nil {
		return false, err
	}
	return true, nil
}

// machineWide reports an autostart entry of ours in any XDG config dir.
func (x XDG) machineWide() (bool, error) {
	for _, dir := range x.ConfigDirs {
		_, err := os.Stat(filepath.Join(dir, "autostart", XDGFileName))
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, fs.ErrNotExist):
		default:
			return false, err
		}
	}
	return false, nil
}

// write replaces the user entry through a rename, so a session that logs in
// mid-write never reads half an entry.
func (x XDG) write(body []byte) error {
	if err := os.MkdirAll(filepath.Dir(x.path()), 0o755); err != nil {
		return err
	}
	if err := atomicfile.WriteFile(x.path(), body, 0o644); err != nil {
		return fmt.Errorf("writing %s: %w", x.path(), err)
	}
	return nil
}

// hides reports Hidden=true in an entry, the XDG spelling of "deleted".
func hides(body []byte) bool {
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "Hidden=true" {
			return true
		}
	}
	return false
}
