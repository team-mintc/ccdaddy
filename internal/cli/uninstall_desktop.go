package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/team-mintc/ccdaddy/internal/desktop/autostart"
)

// desktopResidue is what the installers add on a desktop and uninstall takes
// back: the tray's login item, and on Linux the window program with its menu
// entry and icons. Left behind, the login item starts a binary that no longer
// exists at every logon.
type desktopResidue struct {
	item autostart.Manager // nil where there is no login item
	// itemOn is a login item of this user's own. A package's machine-wide
	// entry is the package's to remove, as its binary is.
	itemOn bool
	// files are the window program and what install.sh unpacked with it.
	files []string
}

// findDesktopResidue reads, and changes nothing. A login item that cannot be
// read is reported and counted as absent: uninstall still runs.
func findDesktopResidue(out io.Writer, goos, exeDir string, getenv func(string) string, home string) desktopResidue {
	var r desktopResidue
	item, err := newLoginItem()
	switch {
	case errors.Is(err, autostart.ErrUnsupported):
	case err != nil:
		fmt.Fprintf(out, "ccdad's login item could not be found: %v\n", err)
	default:
		on, err := item.Owned()
		if err != nil {
			fmt.Fprintf(out, "ccdad's login item could not be read: %v\n", err)
		}
		r.item, r.itemOn = item, on
	}
	if goos == "linux" {
		r.files = linuxWindowFiles(exeDir, dataHome(getenv, home))
	}
	return r
}

// linuxWindowFiles is what install.sh's desktop branch installed. The window
// program beside ccdad is the evidence that it ran: without it, a menu entry
// named ccdad.desktop is somebody else's (a package's, or the user's own) and
// is left alone.
func linuxWindowFiles(exeDir, data string) []string {
	if exeDir == "" {
		return nil
	}
	window := filepath.Join(exeDir, linuxDesktopName)
	if _, err := os.Lstat(window); err != nil {
		return nil
	}
	files := []string{window}
	menu := filepath.Join(data, "applications", "ccdad.desktop")
	if _, err := os.Lstat(menu); err == nil {
		files = append(files, menu)
	}
	icons, _ := filepath.Glob(filepath.Join(data, "icons", "hicolor", "*", "apps", "ccdad.png"))
	return append(files, icons...)
}

// dataHome is $XDG_DATA_HOME, or ~/.local/share: where install.sh unpacks the
// window's menu entry and icons.
func dataHome(getenv func(string) string, home string) string {
	if d := getenv("XDG_DATA_HOME"); filepath.IsAbs(d) {
		return d
	}
	return filepath.Join(home, ".local", "share")
}

func (r desktopResidue) present() bool { return r.itemOn || len(r.files) > 0 }

func (r desktopResidue) enumerate(out io.Writer) {
	if r.itemOn {
		fmt.Fprintf(out, "It will also remove the login item that starts ccdad tray (%s).\n", r.item.Where())
	}
	if len(r.files) > 0 {
		fmt.Fprintf(out, "It will also remove %s, its menu entry and its icons.\n", r.files[0])
	}
}

// remove warns rather than returns, as the PATH cleanup does: the store is
// already gone, and a machine half tidied is better than one abandoned.
func (r desktopResidue) remove(out io.Writer) {
	if r.itemOn {
		if _, err := r.item.Remove(); err != nil {
			fmt.Fprintf(out, "The login item that starts ccdad tray could not be removed: %v\n", err)
		} else {
			fmt.Fprintf(out, "Removed the login item that starts ccdad tray (%s).\n", r.item.Where())
		}
	}
	for _, f := range r.files {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(out, "%s could not be removed: %v\n", f, err)
			continue
		}
		fmt.Fprintf(out, "Removed %s.\n", f)
	}
}
