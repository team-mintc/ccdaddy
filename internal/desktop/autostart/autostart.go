// Package autostart registers `ccdad tray` to start when the user logs in to a
// desktop, and takes that registration back.
//
// There is one login item per platform and it is the user's own, never the
// machine's:
//
//   - Linux: an XDG autostart entry, $XDG_CONFIG_HOME/autostart/ccdad-tray.desktop.
//     The Debian package installs the same entry machine-wide under
//     /etc/xdg/autostart, from the same template (ccdad-tray.desktop beside
//     this file), and the XDG rules make a user entry of the same name win.
//   - Windows: a value named "ccdad" under
//     HKCU\Software\Microsoft\Windows\CurrentVersion\Run.
//   - macOS: none here. Ccdad.app registers its own login item, and `ccdad
//     tray` does not run on macOS at all.
//
// Whether a desktop is there to log in to is not this package's question:
// callers ask internal/desktop.Enabled first, as every desktop surface does.
package autostart

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
)

// ErrUnsupported is the answer on a platform with no login item for ccdad.
var ErrUnsupported = errors.New("ccdad has no login item on this platform")

// Manager is one platform's login item.
type Manager interface {
	// Where names the entry, for messages: a file path or a registry value.
	Where() string
	// Registered reports whether ccdad starts at this user's login.
	Registered() (bool, error)
	// Enable makes `<exe> tray` start at this user's login. changed is false
	// when exactly that was already registered.
	Enable(exe string) (changed bool, err error)
	// Disable stops ccdad starting at this user's login. changed is false
	// when it was not going to start anyway.
	Disable() (changed bool, err error)
	// Owned reports whether this user has an entry of their own that starts
	// ccdad: the one Enable writes, as opposed to a package's machine-wide
	// one.
	Owned() (bool, error)
	// Remove deletes this user's own entry and nothing else. A machine-wide
	// entry belongs to the package that installed it and is left in force,
	// so uninstalling ccdad leaves no override behind for a later reinstall
	// of that package to trip over.
	Remove() (changed bool, err error)
}

// TrayArg is the argument the login item passes to ccdad.
const TrayArg = "tray"

// XDGFileName is the autostart entry's file name, user-wide and machine-wide.
const XDGFileName = "ccdad-tray.desktop"

// xdgTemplate is the entry as the Debian package installs it, with a bare
// `ccdad` that /usr/bin resolves. XDGEntry rewrites only its Exec line.
//
//go:embed ccdad-tray.desktop
var xdgTemplate string

// XDGTemplate is the machine-wide entry, verbatim.
func XDGTemplate() string { return xdgTemplate }

// XDGEntry is the per-user autostart entry for the ccdad at exe. The path is
// absolute because a login session's PATH is not the one a terminal has, and
// a user install in ~/.local/bin is on it only if the login shell's profile
// put it there. A path no desktop entry can carry is refused.
func XDGEntry(exe string) (string, error) {
	arg, err := desktopExecArg(exe)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, line := range strings.SplitAfter(xdgTemplate, "\n") {
		if strings.HasPrefix(line, "Exec=") {
			line = "Exec=" + arg + " " + TrayArg + "\n"
		}
		b.WriteString(line)
	}
	return b.String(), nil
}

// desktopExecArg spells one argument of a desktop entry's Exec key.
//
// Two layers of escaping apply, and the outer one is undone first. Exec is a
// string value, whose own rule reads \\ as one backslash; what is left is then
// split by the Exec rule, which quotes an argument holding any reserved
// character and, inside the quotes, puts a backslash before ", `, $ and \. So
// each backslash the Exec rule needs is two in the file: \\$ for a dollar sign
// and \\\\ for a backslash. A literal % is %% in either form, since a bare one
// starts a field code. A line break cannot be in a key's value at all.
func desktopExecArg(arg string) (string, error) {
	if strings.ContainsAny(arg, "\n\r") {
		return "", fmt.Errorf("%q has a line break, which a desktop entry cannot hold", arg)
	}
	arg = strings.ReplaceAll(arg, "%", "%%")
	if !strings.ContainsAny(arg, " \t\"'\\><~|&;$*?#()`") {
		return arg, nil
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range arg {
		switch r {
		case '"', '`', '$':
			b.WriteString(`\\`)
			b.WriteRune(r)
		case '\\':
			b.WriteString(`\\\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

// WindowsCommand is the Run value for the ccdad at exe: the path quoted, as
// Windows needs for any path with a space in it, and the tray argument.
func WindowsCommand(exe string) string {
	return `"` + exe + `" ` + TrayArg
}
