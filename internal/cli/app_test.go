package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func lookPathFinds(path string) func(string) (string, error) {
	return func(name string) (string, error) {
		if path == "" {
			return "", errors.New("not found")
		}
		return path, nil
	}
}

func TestPlanApp(t *testing.T) {
	const desktop = "/usr/local/bin/ccdad-desktop"
	for _, c := range []struct {
		name      string
		goos      string
		mini      bool
		smoke     bool
		desktopOn bool
		found     string
		want      appLaunch
		reasonHas string
	}{
		{name: "windows window", goos: "windows", desktopOn: true, want: appLaunch{kind: appWindow}},
		{name: "windows mini", goos: "windows", mini: true, desktopOn: true, want: appLaunch{kind: appWindow}},
		{name: "macOS opens the app", goos: "darwin", desktopOn: true,
			want: appLaunch{kind: appOpen, argv: []string{"open", "-a", "Ccdad", "ccdad://open?mode=full"}}},
		{name: "macOS mini asks for the mini screen by URL", goos: "darwin", mini: true, desktopOn: true,
			want: appLaunch{kind: appOpen, argv: []string{"open", "-a", "Ccdad", "ccdad://open?mode=mini"}}},
		{name: "linux execs the desktop binary", goos: "linux", desktopOn: true, found: desktop,
			want: appLaunch{kind: appExec, argv: []string{desktop}}},
		{name: "linux mini", goos: "linux", mini: true, desktopOn: true, found: desktop,
			want: appLaunch{kind: appExec, argv: []string{desktop, "--mini"}}},
		{name: "linux without the desktop binary", goos: "linux", desktopOn: true,
			want: appLaunch{kind: appRefuse}, reasonHas: "ccdad-desktop is not installed"},
		{name: "an unsupported OS", goos: "freebsd", desktopOn: true,
			want: appLaunch{kind: appRefuse}, reasonHas: "no window on freebsd"},
		{name: "headless windows", goos: "windows", desktopOn: false,
			want: appLaunch{kind: appRefuse}, reasonHas: "needs a desktop session: desktop session 0"},
		{name: "headless macOS", goos: "darwin", mini: true, desktopOn: false,
			want: appLaunch{kind: appRefuse}, reasonHas: "needs a desktop session"},
		{name: "headless linux with the binary installed", goos: "linux", desktopOn: false, found: desktop,
			want: appLaunch{kind: appRefuse}, reasonHas: "needs a desktop session"},
		{name: "windows smoke opens the window", goos: "windows", smoke: true, desktopOn: true, want: appLaunch{kind: appWindow}},
		{name: "windows mini smoke", goos: "windows", mini: true, smoke: true, desktopOn: true, want: appLaunch{kind: appWindow}},
		{name: "headless windows smoke", goos: "windows", smoke: true, desktopOn: false,
			want: appLaunch{kind: appRefuse}, reasonHas: "needs a desktop session"},
		{name: "linux smoke names the linux check", goos: "linux", smoke: true, desktopOn: true, found: desktop,
			want: appLaunch{kind: appRefuse}, reasonHas: "ccdad-desktop --smoke"},
		{name: "macOS smoke opens nothing", goos: "darwin", smoke: true, desktopOn: true,
			want: appLaunch{kind: appRefuse}, reasonHas: "checks the Windows window"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := planApp(c.goos, c.mini, c.smoke, c.desktopOn, "session 0 has no interactive desktop", lookPathFinds(c.found))
			if got.kind != c.want.kind || !reflect.DeepEqual(got.argv, c.want.argv) {
				t.Errorf("planApp = %+v, want kind %d argv %q", got, c.want.kind, c.want.argv)
			}
			if c.reasonHas != "" && !strings.Contains(got.reason, c.reasonHas) {
				t.Errorf("reason %q does not contain %q", got.reason, c.reasonHas)
			}
			if got.kind == appRefuse && got.reason == "" {
				t.Error("a refusal with no reason")
			}
		})
	}
}

func TestAppRefusesAHeadlessMachine(t *testing.T) {
	isolate(t)
	t.Setenv("CCDAD_DESKTOP", "off")
	code, stdout, stderr, top := runRoot(t, "app", "--mini")
	if code != ExitBlocked {
		t.Fatalf("app on a headless machine exit %d, want %d", code, ExitBlocked)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}
	if msg := stderr + top; !strings.Contains(msg, "needs a desktop session") || !strings.Contains(msg, "CCDAD_DESKTOP=off") {
		t.Errorf("refusal = %q, want the reason and its source", msg)
	}
}

func TestAppTakesNoArguments(t *testing.T) {
	isolate(t)
	t.Setenv("CCDAD_DESKTOP", "off")
	if code, _, _, _ := runRoot(t, "app", "extra"); code != ExitUsage {
		t.Errorf("app with an argument exit %d, want %d", code, ExitUsage)
	}
}

// A tray started at login has the session's PATH, which may not hold the
// directory install.sh put ccdad and ccdad-desktop in; the window beside the
// running ccdad is found first.
func TestTheLinuxWindowBesideCcdadIsFoundBeforePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Linux window is looked up on Linux; Windows has no execute bit to find it by")
	}
	dir := t.TempDir()
	self := filepath.Join(dir, "ccdad")
	exe := func() (string, error) { return self, nil }
	onPath := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	notOnPath := func(name string) (string, error) { return "", errors.New("not found") }

	if got, _ := besideThenPath(exe, onPath)("ccdad-desktop"); got != "/usr/bin/ccdad-desktop" {
		t.Errorf("with nothing beside ccdad, found %q; want PATH's", got)
	}
	beside := filepath.Join(dir, "ccdad-desktop")
	if err := os.WriteFile(beside, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := besideThenPath(exe, notOnPath)("ccdad-desktop"); err == nil {
		t.Error("a file beside ccdad that is not executable was taken for the window")
	}
	if err := os.Chmod(beside, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := besideThenPath(exe, onPath)("ccdad-desktop"); err != nil || got != beside {
		t.Errorf("found %q (%v), want the one beside ccdad", got, err)
	}
	broken := func() (string, error) { return "", errors.New("no /proc") }
	if got, _ := besideThenPath(broken, onPath)("ccdad-desktop"); got != "/usr/bin/ccdad-desktop" {
		t.Errorf("with the running binary unknown, found %q; want PATH's", got)
	}
}
