// Package desktop decides whether ccdad is running in a graphical desktop
// session, and therefore whether any desktop surface (a tray icon, a dashboard
// window) may start.
//
// The decision is split in two on purpose. Detect is a pure function of an
// Input, so every rule below is pinned by a table test on every platform. The
// Probe functions in the probe_*.go files are the only code that looks at the
// machine, and each one does as little as it can: read a few environment
// variables, stat one file, dial one socket, or ask Windows for a session id.
//
// Enabled is the single question every desktop piece asks. A headless machine
// answers false and no desktop code runs.
package desktop

import (
	"fmt"
	"strings"
)

// EnvVar overrides both the config key and detection for one process.
const EnvVar = "CCDAD_DESKTOP"

// Mode is how a user asks for the desktop surfaces: detect, always, or never.
type Mode string

const (
	ModeAuto Mode = "auto"
	ModeOn   Mode = "on"
	ModeOff  Mode = "off"
)

// Modes is the accepted set, in the order a refusal lists them: auto first,
// because it is the default.
func Modes() []Mode { return []Mode{ModeAuto, ModeOn, ModeOff} }

// ParseMode accepts exactly the three spellings Modes lists. It does not trim
// or fold case: config validation trims shell input before it gets here, and a
// hand edit that says something unusable is worth reporting.
func ParseMode(s string) (Mode, bool) {
	for _, m := range Modes() {
		if string(m) == s {
			return m, true
		}
	}
	return "", false
}

// ModeNames is Modes as plain strings, for refusal messages.
func ModeNames() []string {
	modes := Modes()
	out := make([]string, len(modes))
	for i, m := range modes {
		out[i] = string(m)
	}
	return out
}

// Input is everything Detect needs, gathered by Probe.
type Input struct {
	// OS is runtime.GOOS of the machine that was probed.
	OS string

	// WaylandDisplay and X11Display are WAYLAND_DISPLAY and DISPLAY (Linux).
	WaylandDisplay string
	X11Display     string
	// SessionBus reports that a DBus session bus accepted a connection (Linux).
	SessionBus bool

	// ConsoleUser reports that the macOS console (the logged-in Aqua session)
	// belongs to the user running this process.
	ConsoleUser bool
	// GraphicSession reports that this process runs in a macOS audit session
	// with access to the window server, rather than in a launchd daemon's,
	// a background agent's or an SSH login's. See graphicalSession.
	GraphicSession bool

	// SSH reports that the process runs inside an SSH session. See SSHSession.
	SSH bool

	// SessionID is the Windows session the process runs in. Session 0 is
	// where services run and has no interactive desktop.
	SessionID uint32
	// Service reports that the process runs as a Windows service.
	Service bool
	// VisibleStation reports that the process's window station is the
	// visible, interactive one (WSF_VISIBLE). A non-zero session is not
	// enough on its own: a process can run there on a station no screen shows.
	VisibleStation bool

	// Err is a probe failure that leaves the answer unknown. Detect answers
	// false for it: no desktop code should start on a guess.
	Err error
}

// Detect reports whether in describes a graphical desktop session the current
// user is sitting at, and a short reason a person can read.
func Detect(in Input) (bool, string) {
	if in.Err != nil {
		return false, fmt.Sprintf("the session could not be inspected: %v", in.Err)
	}
	switch in.OS {
	case "linux":
		// Checked first, as internal/browser checks it: X11 forwarding sets
		// DISPLAY, and that display is the remote user's screen, not this
		// machine's.
		if in.SSH {
			return false, "running inside an SSH session"
		}
		display := ""
		switch {
		case in.WaylandDisplay != "":
			display = "Wayland display " + in.WaylandDisplay
		case in.X11Display != "":
			display = "X display " + in.X11Display
		default:
			return false, "neither WAYLAND_DISPLAY nor DISPLAY is set"
		}
		if !in.SessionBus {
			return false, display + " but no reachable DBus session bus"
		}
		return true, display + " with a DBus session bus"
	case "darwin":
		if in.SSH {
			return false, "running inside an SSH session"
		}
		// Before the console owner, because the console owner is the
		// question a same-user LaunchDaemon answers yes to.
		if !in.GraphicSession {
			return false, "this process is not in a graphical login session (a launchd daemon, a background agent or a shell started from one)"
		}
		if !in.ConsoleUser {
			return false, "the console is not this user's login session"
		}
		return true, "this user owns the console login session, and this process runs in it"
	case "windows":
		if in.SSH {
			return false, "running inside an SSH session"
		}
		if in.Service {
			return false, "running as a Windows service"
		}
		if in.SessionID == 0 {
			return false, "session 0 has no interactive desktop"
		}
		if !in.VisibleStation {
			return false, "the window station is not the interactive one"
		}
		return true, fmt.Sprintf("interactive desktop session %d", in.SessionID)
	}
	return false, fmt.Sprintf("no desktop detection on %s", in.OS)
}

// Enabled is the one decision every desktop surface asks.
//
// Precedence, highest first: the CCDAD_DESKTOP environment variable, then the
// configured desktop.mode, then Detect. `on` and `off` decide outright; `auto`
// at either level hands the question to detection. probe is called only when
// detection is actually needed, so `off` never touches the machine.
//
// An environment value outside auto|on|off is ignored rather than fatal, and
// the reason says so; configured is validated by the config loader before it
// gets here, and anything unexpected in it reads as auto.
func Enabled(configured string, getenv func(string) string, probe func() Input) (bool, string) {
	note := ""
	if raw := getenv(EnvVar); raw != "" {
		v := strings.ToLower(strings.TrimSpace(raw))
		if m, ok := ParseMode(v); ok {
			return decide(m, EnvVar+"="+v, probe)
		}
		note = fmt.Sprintf("%s=%q ignored (want %s); ", EnvVar, raw, strings.Join(ModeNames(), ", "))
	}
	m, ok := ParseMode(configured)
	if !ok {
		m = ModeAuto
	}
	on, reason := decide(m, ConfigKey+" = "+string(m), probe)
	return on, note + reason
}

func decide(m Mode, source string, probe func() Input) (bool, string) {
	switch m {
	case ModeOn:
		return true, "forced on by " + source
	case ModeOff:
		return false, "turned off by " + source
	}
	on, why := Detect(probe())
	return on, "detected: " + why
}

// ConfigKey is the config.toml key that carries a Mode. It is spelled here,
// in the leaf package, and internal/config takes its name from this constant,
// so the key the reason strings print and the key `ccdad config set` accepts
// cannot drift apart.
const ConfigKey = "desktop.mode"
