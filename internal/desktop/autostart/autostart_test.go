package autostart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mustEntry is XDGEntry for a path it accepts.
func mustEntry(t *testing.T, exe string) string {
	t.Helper()
	entry, err := XDGEntry(exe)
	if err != nil {
		t.Fatalf("XDGEntry(%q): %v", exe, err)
	}
	return entry
}

func TestXDGEntryRewritesOnlyTheExecLine(t *testing.T) {
	got := mustEntry(t, "/home/u/.local/bin/ccdad")
	want := strings.Replace(XDGTemplate(), "Exec=ccdad tray\n", "Exec=/home/u/.local/bin/ccdad tray\n", 1)
	if got != want {
		t.Fatalf("XDGEntry =\n%s\nwant\n%s", got, want)
	}
	if !strings.Contains(XDGTemplate(), "\nExec=ccdad tray\n") {
		t.Fatalf("the template's Exec line is not the bare `ccdad tray` the Debian package relies on:\n%s", XDGTemplate())
	}
}

// The desktop entry specification's quoting, which is two layers: the
// string-value escaping, undone first, reads \\ as one backslash, and the Exec
// quoting then needs a backslash before ", `, $ and \. So each of those
// backslashes is two in the file.
func TestXDGEntryQuotesAPathTheSpecificationReserves(t *testing.T) {
	for _, tc := range []struct{ exe, want string }{
		{"/opt/ccdad/ccdad", "/opt/ccdad/ccdad"},
		{"/home/a b/ccdad", `"/home/a b/ccdad"`},
		{`/home/a"b/ccdad`, `"/home/a\\"b/ccdad"`},
		{"/home/$x/ccdad", `"/home/\\$x/ccdad"`},
		{"/home/a`b/ccdad", "\"/home/a\\\\`b/ccdad\""},
		{`/home/a\b/ccdad`, `"/home/a\\\\b/ccdad"`},
		{"/home/100%/ccdad", "/home/100%%/ccdad"},
		{"/home/100% x/ccdad", `"/home/100%% x/ccdad"`},
	} {
		got := mustEntry(t, tc.exe)
		if want := "\nExec=" + tc.want + " tray\n"; !strings.Contains(got, want) {
			t.Errorf("XDGEntry(%q) has no line %q:\n%s", tc.exe, strings.TrimSpace(want), got)
		}
	}
	for _, exe := range []string{"/home/a\nb/ccdad", "/home/a\rb/ccdad"} {
		if _, err := XDGEntry(exe); err == nil {
			t.Errorf("XDGEntry(%q) wrote a line break into an entry", exe)
		}
	}
}

func TestWindowsCommandQuotesThePath(t *testing.T) {
	got := WindowsCommand(`C:\Users\a b\AppData\Local\Programs\ccdad\ccdad.exe`)
	if want := `"C:\Users\a b\AppData\Local\Programs\ccdad\ccdad.exe" tray`; got != want {
		t.Fatalf("WindowsCommand = %q, want %q", got, want)
	}
}

func newTestXDG(t *testing.T) (XDG, string) {
	t.Helper()
	machine := t.TempDir()
	return XDG{ConfigHome: filepath.Join(t.TempDir(), "config"), ConfigDirs: []string{machine}}, machine
}

func TestXDGEnableWritesTheEntryAndIsIdempotent(t *testing.T) {
	x, _ := newTestXDG(t)
	if on, err := x.Registered(); err != nil || on {
		t.Fatalf("Registered before Enable = %v, %v; want false", on, err)
	}
	changed, err := x.Enable("/usr/local/bin/ccdad")
	if err != nil || !changed {
		t.Fatalf("Enable = %v, %v; want a change", changed, err)
	}
	body, err := os.ReadFile(filepath.Join(x.ConfigHome, "autostart", XDGFileName))
	if err != nil {
		t.Fatalf("reading the entry: %v", err)
	}
	if string(body) != mustEntry(t, "/usr/local/bin/ccdad") {
		t.Errorf("wrote\n%s", body)
	}
	if changed, err := x.Enable("/usr/local/bin/ccdad"); err != nil || changed {
		t.Errorf("a second Enable = %v, %v; want no change", changed, err)
	}
	if changed, err := x.Enable("/elsewhere/ccdad"); err != nil || !changed {
		t.Errorf("Enable for a moved binary = %v, %v; want a change", changed, err)
	}
	if on, err := x.Registered(); err != nil || !on {
		t.Errorf("Registered after Enable = %v, %v; want true", on, err)
	}
}

func TestXDGDisableRemovesTheUserEntry(t *testing.T) {
	x, _ := newTestXDG(t)
	if changed, err := x.Disable(); err != nil || changed {
		t.Fatalf("Disable with nothing registered = %v, %v; want no change", changed, err)
	}
	if _, err := x.Enable("/usr/bin/ccdad"); err != nil {
		t.Fatal(err)
	}
	if changed, err := x.Disable(); err != nil || !changed {
		t.Fatalf("Disable = %v, %v; want a change", changed, err)
	}
	if _, err := os.Stat(x.Where()); !os.IsNotExist(err) {
		t.Errorf("the entry is still there: %v", err)
	}
}

// XDG has one way for a user to switch off a machine-wide entry, and deleting
// a user file is not it: the /etc/xdg one would go on starting the tray.
func TestXDGDisableHidesAMachineWideEntry(t *testing.T) {
	x, machine := newTestXDG(t)
	if err := os.MkdirAll(filepath.Join(machine, "autostart"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machine, "autostart", XDGFileName), []byte(XDGTemplate()), 0o644); err != nil {
		t.Fatal(err)
	}
	if on, err := x.Registered(); err != nil || !on {
		t.Fatalf("Registered with a machine-wide entry = %v, %v; want true", on, err)
	}
	if changed, err := x.Disable(); err != nil || !changed {
		t.Fatalf("Disable = %v, %v; want a change", changed, err)
	}
	body, err := os.ReadFile(x.Where())
	if err != nil {
		t.Fatalf("no user entry was written to hide the machine-wide one: %v", err)
	}
	if !strings.Contains(string(body), "\nHidden=true\n") {
		t.Errorf("the user entry does not hide the machine-wide one:\n%s", body)
	}
	if on, err := x.Registered(); err != nil || on {
		t.Errorf("Registered after Disable = %v, %v; want false", on, err)
	}
	if changed, err := x.Disable(); err != nil || changed {
		t.Errorf("a second Disable = %v, %v; want no change", changed, err)
	}
	if changed, err := x.Enable("/usr/bin/ccdad"); err != nil || !changed {
		t.Errorf("Enable over a hidden entry = %v, %v; want a change", changed, err)
	}
	if on, _ := x.Registered(); !on {
		t.Error("Enable did not undo the hidden entry")
	}
}

func TestNewXDGFollowsTheSpecificationDefaults(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	x := NewXDG(getenv, "/home/u")
	if x.ConfigHome != filepath.Join("/home/u", ".config") || len(x.ConfigDirs) != 1 || x.ConfigDirs[0] != "/etc/xdg" {
		t.Errorf("defaults = %+v", x)
	}
	// A relative value is invalid by the specification and is ignored.
	env["XDG_CONFIG_HOME"] = "relative"
	if x := NewXDG(getenv, "/home/u"); x.ConfigHome != filepath.Join("/home/u", ".config") {
		t.Errorf("a relative XDG_CONFIG_HOME was used: %+v", x)
	}
	abs := t.TempDir()
	env["XDG_CONFIG_HOME"] = abs
	env["XDG_CONFIG_DIRS"] = filepath.Join(abs, "a") + string(filepath.ListSeparator) + "rel"
	x = NewXDG(getenv, "/home/u")
	if x.ConfigHome != abs || len(x.ConfigDirs) != 1 || x.ConfigDirs[0] != filepath.Join(abs, "a") {
		t.Errorf("from the environment = %+v", x)
	}
}

// Uninstalling ccdad takes back what ccdad wrote and nothing else: no
// override for a package's machine-wide entry, which would outlive the
// package and silently stop a reinstall of it from starting the tray.
func TestXDGRemoveTakesOnlyTheUsersOwnEntry(t *testing.T) {
	x, machine := newTestXDG(t)
	if err := os.MkdirAll(filepath.Join(machine, "autostart"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machine, "autostart", XDGFileName), []byte(XDGTemplate()), 0o644); err != nil {
		t.Fatal(err)
	}
	if owned, err := x.Owned(); err != nil || owned {
		t.Fatalf("Owned with only a machine-wide entry = %v, %v; want false", owned, err)
	}
	if changed, err := x.Remove(); err != nil || changed {
		t.Fatalf("Remove with only a machine-wide entry = %v, %v; want no change", changed, err)
	}
	if _, err := os.Stat(x.Where()); !os.IsNotExist(err) {
		t.Fatalf("Remove wrote a user entry: %v", err)
	}

	if _, err := x.Enable("/home/u/.local/bin/ccdad"); err != nil {
		t.Fatal(err)
	}
	if owned, _ := x.Owned(); !owned {
		t.Fatal("Owned after Enable is false")
	}
	if changed, err := x.Remove(); err != nil || !changed {
		t.Fatalf("Remove = %v, %v; want a change", changed, err)
	}
	if _, err := os.Stat(x.Where()); !os.IsNotExist(err) {
		t.Errorf("the user entry survived: %v", err)
	}

	// A hidden entry is the user's own choice to keep the tray off, not
	// something ccdad started; it stays.
	if _, err := x.Disable(); err != nil {
		t.Fatal(err)
	}
	if changed, err := x.Remove(); err != nil || changed {
		t.Errorf("Remove of a hidden entry = %v, %v; want no change", changed, err)
	}
}
