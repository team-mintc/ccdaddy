package desktop

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Every rule Detect applies, one row per arm, so dropping a requirement (the
// session bus, the SSH refusal, the console owner, session 0) turns a row red.
func TestDetectDecidesEachPlatformByItsOwnRule(t *testing.T) {
	tests := []struct {
		name string
		in   Input
		want bool
		why  string
	}{
		{"linux wayland with a bus", Input{OS: "linux", WaylandDisplay: "wayland-0", SessionBus: true}, true, "Wayland display wayland-0"},
		{"linux x11 with a bus", Input{OS: "linux", X11Display: ":0", SessionBus: true}, true, "X display :0"},
		{"linux display without a bus", Input{OS: "linux", X11Display: ":0"}, false, "no reachable DBus session bus"},
		{"linux wayland without a bus", Input{OS: "linux", WaylandDisplay: "wayland-0"}, false, "no reachable DBus session bus"},
		{"linux bus without a display", Input{OS: "linux", SessionBus: true}, false, "neither WAYLAND_DISPLAY nor DISPLAY"},
		{"linux headless server", Input{OS: "linux"}, false, "neither WAYLAND_DISPLAY nor DISPLAY"},
		{"linux ssh with x11 forwarding", Input{OS: "linux", X11Display: "localhost:10.0", SessionBus: true, SSH: true}, false, "SSH"},
		{"darwin console user in the graphical session", Input{OS: "darwin", ConsoleUser: true, GraphicSession: true}, true, "owns the console"},
		{"darwin someone else at the console", Input{OS: "darwin", GraphicSession: true}, false, "not this user's"},
		{"darwin same-user launchd daemon", Input{OS: "darwin", ConsoleUser: true}, false, "not in a graphical login session"},
		{"darwin ssh while logged in at the console", Input{OS: "darwin", ConsoleUser: true, GraphicSession: true, SSH: true}, false, "SSH"},
		{"windows interactive session", Input{OS: "windows", SessionID: 1, VisibleStation: true}, true, "session 1"},
		{"windows session 0", Input{OS: "windows", SessionID: 0, VisibleStation: true}, false, "session 0"},
		{"windows invisible window station", Input{OS: "windows", SessionID: 1}, false, "window station"},
		{"windows service", Input{OS: "windows", SessionID: 1, VisibleStation: true, Service: true}, false, "service"},
		{"windows ssh", Input{OS: "windows", SessionID: 2, VisibleStation: true, SSH: true}, false, "SSH"},
		{"probe failure", Input{OS: "darwin", ConsoleUser: true, GraphicSession: true, Err: errors.New("stat failed")}, false, "stat failed"},
		{"unsupported os", Input{OS: "plan9", X11Display: ":0", SessionBus: true}, false, "plan9"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, why := Detect(tt.in)
			if got != tt.want {
				t.Errorf("Detect(%+v) = %v (%s), want %v", tt.in, got, why, tt.want)
			}
			if !strings.Contains(why, tt.why) {
				t.Errorf("Detect(%+v) reason = %q, want it to mention %q", tt.in, why, tt.why)
			}
		})
	}
}

// The environment outranks the config file, the config file outranks
// detection, and `auto` at either level hands the question down to detection.
func TestEnabledPrecedenceIsEnvThenConfigThenDetection(t *testing.T) {
	desktopHere := Input{OS: "darwin", ConsoleUser: true, GraphicSession: true}
	headless := Input{OS: "linux"}
	tests := []struct {
		name       string
		env        string
		configured string
		probe      Input
		want       bool
		why        string
	}{
		{"env on beats config off and a headless probe", "on", "off", headless, true, "CCDAD_DESKTOP=on"},
		{"env off beats config on and a desktop probe", "off", "on", desktopHere, false, "CCDAD_DESKTOP=off"},
		{"env auto beats config on and detects", "auto", "on", headless, false, "detected"},
		{"env auto beats config off and detects", "auto", "off", desktopHere, true, "detected"},
		{"env is trimmed and case-folded", " OFF ", "on", desktopHere, false, "CCDAD_DESKTOP=off"},
		{"config on beats a headless probe", "", "on", headless, true, "desktop.mode = on"},
		{"config off beats a desktop probe", "", "off", desktopHere, false, "desktop.mode = off"},
		{"config auto detects a desktop", "", "auto", desktopHere, true, "detected"},
		{"config auto detects a headless machine", "", "auto", headless, false, "detected"},
		{"an unknown env value falls through to config", "maybe", "off", desktopHere, false, "ignored"},
		{"an unknown configured value reads as auto", "", "sometimes", desktopHere, true, "detected"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(name string) string {
				if name == EnvVar {
					return tt.env
				}
				return ""
			}
			got, why := Enabled(tt.configured, getenv, func() Input { return tt.probe })
			if got != tt.want {
				t.Errorf("Enabled(%q, env=%q) = %v (%s), want %v", tt.configured, tt.env, got, why, tt.want)
			}
			if !strings.Contains(why, tt.why) {
				t.Errorf("Enabled(%q, env=%q) reason = %q, want it to mention %q", tt.configured, tt.env, why, tt.why)
			}
		})
	}
}

// `on` and `off` must decide without looking at the machine: a headless server
// that said off is not to have its session bus dialled.
func TestAnExplicitModeNeverProbes(t *testing.T) {
	for _, c := range []struct{ env, configured string }{
		{"on", "auto"}, {"off", "auto"}, {"", "on"}, {"", "off"},
	} {
		probed := false
		getenv := func(name string) string {
			if name == EnvVar {
				return c.env
			}
			return ""
		}
		Enabled(c.configured, getenv, func() Input { probed = true; return Input{} })
		if probed {
			t.Errorf("Enabled(%q, env=%q) probed the machine; an explicit mode decides on its own", c.configured, c.env)
		}
	}
}

func TestParseModeAcceptsExactlyTheThreeNames(t *testing.T) {
	if got := ModeNames(); !slices.Equal(got, []string{"auto", "on", "off"}) {
		t.Fatalf("ModeNames() = %v", got)
	}
	for _, bad := range []string{"", "On", " on", "true", "yes", "1"} {
		if _, ok := ParseMode(bad); ok {
			t.Errorf("ParseMode(%q) accepted it", bad)
		}
	}
}

func TestSessionBusTargetsFollowTheAddressSyntax(t *testing.T) {
	tests := []struct {
		name, addr, runtime string
		want                []busTarget
	}{
		{"unset falls back to the runtime dir", "", "/run/user/1000", []busTarget{{"unix", "/run/user/1000/bus"}}},
		{"unset with no runtime dir", "", "", nil},
		{"unix path", "unix:path=/run/user/1000/bus", "", []busTarget{{"unix", "/run/user/1000/bus"}}},
		{"escaped path", "unix:path=/tmp/a%20b,guid=abc", "", []busTarget{{"unix", "/tmp/a b"}}},
		{"abstract socket", "unix:abstract=/tmp/dbus-XYZ,guid=1", "", []busTarget{{"unix", "@/tmp/dbus-XYZ"}}},
		{"runtime=yes is listen-only", "unix:runtime=yes", "/run/user/7/", nil},
		{"tcp", "tcp:host=127.0.0.1,port=4000,family=ipv4", "", []busTarget{{"tcp", "127.0.0.1:4000"}}},
		{"tcp without host", "tcp:port=4000", "", []busTarget{{"tcp", "localhost:4000"}}},
		{"several, in order", "unix:abstract=a;unix:path=/b", "", []busTarget{{"unix", "@a"}, {"unix", "/b"}}},
		{"listen-only and launching transports are skipped", "unix:tmpdir=/tmp;autolaunch:;unixexec:path=/bin/sh;nonce-tcp:host=h,port=1", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionBusTargets(tt.addr, tt.runtime); !slices.Equal(got, tt.want) {
				t.Errorf("sessionBusTargets(%q, %q) = %v, want %v", tt.addr, tt.runtime, got, tt.want)
			}
		})
	}
}

func TestSessionBusIsReachableWhenAnyTargetAnswers(t *testing.T) {
	var dialed []string
	dial := func(network, address string) error {
		dialed = append(dialed, address)
		if address == "/b" {
			return nil
		}
		return errors.New("refused")
	}
	if !sessionBusReachable("unix:path=/a;unix:path=/b", "", dial) {
		t.Errorf("unreachable with the second address answering; dialled %v", dialed)
	}
	if sessionBusReachable("unix:path=/a", "", dial) {
		t.Error("reachable with the only address refusing")
	}
	if sessionBusReachable("autolaunch:", "", func(string, string) error { return nil }) {
		t.Error("reachable with no dialable address")
	}
}

func TestSSHSessionReadsBothVariables(t *testing.T) {
	for _, env := range []map[string]string{
		{"SSH_CONNECTION": "10.0.0.1 22 10.0.0.2 22"},
		{"SSH_TTY": "/dev/pts/3"},
	} {
		if !SSHSession(func(k string) string { return env[k] }) {
			t.Errorf("SSHSession(%v) = false", env)
		}
	}
	if SSHSession(func(string) string { return "" }) {
		t.Error("SSHSession(empty) = true")
	}
}

// The wiring: Probe on the machine running the test describes that machine's
// OS, which is what selects Detect's rule. `func Probe() Input { return
// Input{} }` is green on every table above and red here.
func TestProbeDescribesThisOS(t *testing.T) {
	if got := Probe().OS; got != runtime.GOOS {
		t.Errorf("Probe().OS = %q, want %q", got, runtime.GOOS)
	}
}

// The flags measured on a real Mac (2026-12): 0x2030 from a Terminal in the
// Aqua login (graphic access, a tty, console access), 0x0 from a launchd job
// bootstrapped into the user's Background domain. The remote bit is what sshd
// sets on the sessions it creates.
func TestGraphicalSessionNeedsGraphicAccessAndNotRemote(t *testing.T) {
	tests := []struct {
		name  string
		flags uint64
		want  bool
	}{
		{"aqua terminal, measured", 0x2030, true},
		{"graphic access alone", auSessionFlagHasGraphicAccess, true},
		{"background launchd job, measured", 0x0, false},
		{"tty and console access but no graphic access", 0x2020, false},
		{"remote session with graphic access", auSessionFlagHasGraphicAccess | auSessionFlagIsRemote, false},
		{"remote session", auSessionFlagIsRemote | 0x0020, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := graphicalSession(tt.flags); got != tt.want {
				t.Errorf("graphicalSession(%#x) = %v, want %v", tt.flags, got, tt.want)
			}
		})
	}
}
