package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/team-mintc/ccdaddy/internal/desktop/autostart"
)

// The installers branch on this exit code alone, so it is the contract: 0 is
// on, and anything else, including an older binary's unknown-command 2, is
// headless.
func TestDesktopStatusFollowsTheOverride(t *testing.T) {
	isolate(t)
	for _, tc := range []struct {
		env    string
		code   ExitCode
		prefix string
	}{
		{"on", ExitOK, "on: forced on by CCDAD_DESKTOP=on"},
		{"off", ExitProbeNegative, "off: turned off by CCDAD_DESKTOP=off"},
	} {
		t.Setenv("CCDAD_DESKTOP", tc.env)
		code, stdout, _, _ := runRoot(t, "desktop", "status")
		if code != tc.code || !strings.HasPrefix(stdout, tc.prefix) {
			t.Errorf("CCDAD_DESKTOP=%s: exit %d, stdout %q; want %d and %q", tc.env, code, stdout, tc.code, tc.prefix)
		}
	}
}

func TestDesktopStatusReadsTheConfiguredMode(t *testing.T) {
	isolate(t)
	writeConfig(t, "[desktop]\nmode = \"on\"\n")
	if code, stdout, _, _ := runRoot(t, "desktop", "status"); code != ExitOK || !strings.Contains(stdout, "desktop.mode = on") {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
	// The environment outranks the file, as it does for every surface.
	t.Setenv("CCDAD_DESKTOP", "off")
	if code, _, _, _ := runRoot(t, "desktop", "status"); code != ExitProbeNegative {
		t.Fatalf("CCDAD_DESKTOP=off over mode = on: exit %d", code)
	}
}

func TestDesktopNeedsASubcommand(t *testing.T) {
	isolate(t)
	if code, _, _, _ := runRoot(t, "desktop"); code != ExitUsage {
		t.Fatalf("bare desktop: exit %d, want %d", code, ExitUsage)
	}
	if code, _, _, _ := runRoot(t, "desktop", "autostart", "maybe"); code != ExitUsage {
		t.Fatalf("autostart maybe: exit %d, want %d", code, ExitUsage)
	}
}

func TestDesktopAutostartOnRegistersThisBinary(t *testing.T) {
	isolate(t)
	item := stubLoginItem(t)
	stubExecutable(t, "/opt/ccdad/ccdad")
	t.Setenv("CCDAD_DESKTOP", "on")

	if code, stdout, _, _ := runRoot(t, "desktop", "autostart"); code != ExitProbeNegative || !strings.HasPrefix(stdout, "not registered") {
		t.Fatalf("query before: exit %d, stdout %q", code, stdout)
	}
	if code, _, stderr, _ := runRoot(t, "desktop", "autostart", "on"); code != ExitOK || !strings.Contains(stderr, "will start at login") {
		t.Fatalf("on: exit %d, stderr %q", code, stderr)
	}
	if item.exe != "/opt/ccdad/ccdad" {
		t.Fatalf("registered %q, want this binary", item.exe)
	}
	if code, _, _, _ := runRoot(t, "desktop", "autostart", "on"); code != ExitNothingToDo {
		t.Errorf("a second on: exit %d, want %d", code, ExitNothingToDo)
	}
	if code, stdout, _, _ := runRoot(t, "desktop", "autostart"); code != ExitOK || !strings.HasPrefix(stdout, "registered") {
		t.Errorf("query after: exit %d, stdout %q", code, stdout)
	}
	if code, _, _, _ := runRoot(t, "desktop", "autostart", "off"); code != ExitOK || item.exe != "" {
		t.Errorf("off: exit %d, still registered as %q", code, item.exe)
	}
	if code, _, _, _ := runRoot(t, "desktop", "autostart", "off"); code != ExitNothingToDo {
		t.Errorf("a second off: exit %d, want %d", code, ExitNothingToDo)
	}
}

// A login item for a tray that refuses to start is a broken entry in the
// user's session, so `on` asks the same question the tray does, first.
func TestDesktopAutostartOnIsRefusedWhenTheDesktopIsOff(t *testing.T) {
	isolate(t)
	item := stubLoginItem(t)
	t.Setenv("CCDAD_DESKTOP", "off")
	code, _, stderr, _ := runRoot(t, "desktop", "autostart", "on")
	if code != ExitBlocked || !strings.Contains(stderr, "the desktop is off") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if item.enables != 0 {
		t.Fatal("the login item was written for a desktop that is off")
	}
	// Taking it away needs no desktop.
	item.exe = "/opt/ccdad/ccdad"
	if code, _, _, _ := runRoot(t, "desktop", "autostart", "off"); code != ExitOK || item.exe != "" {
		t.Fatalf("off on a headless session: exit %d, still %q", code, item.exe)
	}
}

func TestDesktopAutostartWhereThereIsNoLoginItem(t *testing.T) {
	isolate(t)
	saved := newLoginItem
	t.Cleanup(func() { newLoginItem = saved })
	newLoginItem = func() (autostart.Manager, error) {
		return nil, errors.Join(autostart.ErrUnsupported, errors.New("on macOS, Ccdad.app registers its own login item"))
	}
	t.Setenv("CCDAD_DESKTOP", "on")
	for verb, want := range map[string]ExitCode{"on": ExitBlocked, "off": ExitNothingToDo, "": ExitProbeNegative} {
		args := []string{"desktop", "autostart"}
		if verb != "" {
			args = append(args, verb)
		}
		code, _, stderr, _ := runRoot(t, args...)
		if code != want || !strings.Contains(stderr, "Ccdad.app") {
			t.Errorf("autostart %q: exit %d, stderr %q; want %d", verb, code, stderr, want)
		}
	}
}
