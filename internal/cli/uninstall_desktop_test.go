package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A login item outliving the binary it starts runs a deleted program at every
// logon, so uninstall names it before asking and takes it away after.
func TestUninstallRemovesTheTraysLoginItem(t *testing.T) {
	isolate(t)
	stubDaemonWorld(t, &fakeDaemon{})
	stubEnvironment(t, false, false)
	item := stubLoginItem(t)
	bin := fakeBinary(t)
	item.exe = bin
	seedAccount(t, "u-1", "work@example.com")

	code, _, errOut, top := runRoot(t, "uninstall", "--yes")
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d\n%s%s", code, ExitOK, errOut, top)
	}
	if !strings.Contains(errOut, "It will also remove the login item that starts ccdad tray") {
		t.Errorf("the login item was not named before the removal:\n%s", errOut)
	}
	if item.exe != "" || !strings.Contains(errOut, "Removed the login item") {
		t.Errorf("the login item survived (registered %q):\n%s", item.exe, errOut)
	}
}

// A machine whose only ccdad residue is the login item is not clean, and
// "nothing to uninstall" would tell a script it was.
func TestUninstallIsNotANoOpWhileTheLoginItemRemains(t *testing.T) {
	isolate(t)
	stubDaemonWorld(t, &fakeDaemon{})
	stubEnvironment(t, false, false)
	item := stubLoginItem(t)
	// No store and no binary this command could find: the login item is all
	// that is left.
	stubExecutable(t, "")
	executablePath = func() (string, error) { return "", errors.New("no /proc on this machine") }
	item.exe = "/gone/ccdad"

	code, _, errOut, _ := runRoot(t, "uninstall", "--yes")
	if code == ExitNothingToDo {
		t.Fatalf("uninstall said there was nothing to do with a login item registered:\n%s", errOut)
	}
	if item.exe != "" {
		t.Errorf("the login item survived:\n%s", errOut)
	}
}

// A package's machine-wide entry is the package's, like its binary: uninstall
// neither removes nor overrides it, and does not mention it.
func TestUninstallLeavesALoginItemAloneWhenNoneIsTheUsers(t *testing.T) {
	for _, machine := range []bool{false, true} {
		t.Run(fmt.Sprintf("machine-wide=%v", machine), func(t *testing.T) {
			isolate(t)
			stubDaemonWorld(t, &fakeDaemon{})
			stubEnvironment(t, false, false)
			item := stubLoginItem(t)
			item.machine = machine
			fakeBinary(t)
			seedAccount(t, "u-1", "work@example.com")

			if code, _, errOut, _ := runRoot(t, "uninstall", "--yes"); code != ExitOK || strings.Contains(errOut, "login item") {
				t.Fatalf("exit %d, and a login item that is not the user's was mentioned:\n%s", code, errOut)
			}
			if item.disables+item.removes != 0 {
				t.Errorf("the login item was changed (%d disables, %d removes)", item.disables, item.removes)
			}
		})
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// install.sh's Linux desktop branch puts ccdad-desktop beside ccdad and its
// menu entry and icons under the XDG data home. The window program is the
// evidence: without it, a ccdad.desktop there is not ours to delete.
func TestLinuxWindowFilesAreFoundOnlyBesideTheWindowProgram(t *testing.T) {
	bin, data := t.TempDir(), t.TempDir()
	menu := filepath.Join(data, "applications", "ccdad.desktop")
	icon16 := filepath.Join(data, "icons", "hicolor", "16x16", "apps", "ccdad.png")
	icon512 := filepath.Join(data, "icons", "hicolor", "512x512", "apps", "ccdad.png")
	for _, f := range []string{menu, icon16, icon512, filepath.Join(data, "icons", "hicolor", "16x16", "apps", "other.png")} {
		touch(t, f)
	}
	if got := linuxWindowFiles(bin, data); len(got) != 0 {
		t.Fatalf("without ccdad-desktop beside ccdad, found %v", got)
	}
	if got := linuxWindowFiles("", data); len(got) != 0 {
		t.Fatalf("with no install directory, found %v", got)
	}
	window := filepath.Join(bin, "ccdad-desktop")
	touch(t, window)
	got := linuxWindowFiles(bin, data)
	want := []string{window, menu, icon16, icon512}
	slices.Sort(got[2:])
	if !slices.Equal(got, want) {
		t.Fatalf("found %v, want %v", got, want)
	}
}

func TestDesktopResidueRemovesTheWindowFiles(t *testing.T) {
	isolate(t)
	bin, data := t.TempDir(), t.TempDir()
	window := filepath.Join(bin, "ccdad-desktop")
	menu := filepath.Join(data, "applications", "ccdad.desktop")
	touch(t, window)
	touch(t, menu)
	t.Setenv("XDG_DATA_HOME", data)

	var out bytes.Buffer
	r := findDesktopResidue(&out, "linux", bin, os.Getenv, t.TempDir())
	if !r.present() {
		t.Fatal("the window files were not found")
	}
	r.remove(&out)
	for _, f := range []string{window, menu} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s survived: %v", f, err)
		}
	}
	// Elsewhere than Linux there is no window program to look for.
	touch(t, window)
	if r := findDesktopResidue(&out, "darwin", bin, os.Getenv, t.TempDir()); r.present() {
		t.Errorf("found Linux window files on darwin: %+v", r)
	}
}

func TestDataHomeFollowsTheSpecification(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if got := dataHome(getenv, "/home/u"); got != filepath.Join("/home/u", ".local", "share") {
		t.Errorf("default = %q", got)
	}
	env["XDG_DATA_HOME"] = "relative"
	if got := dataHome(getenv, "/home/u"); got != filepath.Join("/home/u", ".local", "share") {
		t.Errorf("a relative XDG_DATA_HOME was used: %q", got)
	}
	abs := t.TempDir()
	env["XDG_DATA_HOME"] = abs
	if got := dataHome(getenv, "/home/u"); got != abs {
		t.Errorf("XDG_DATA_HOME = %q, got %q", abs, got)
	}
}
