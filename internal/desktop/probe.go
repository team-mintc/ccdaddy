package desktop

import (
	"net"
	"net/url"
	"strings"
	"time"
)

// busDialTimeout bounds the one connection attempt the Linux probe makes. The
// bus is a local socket, so a healthy one answers in microseconds; the bound
// only matters for a tcp: address that points somewhere unreachable.
const busDialTimeout = 500 * time.Millisecond

// SSHSession reports whether the environment says this process was started by
// sshd. OpenSSH sets SSH_CONNECTION for every session and SSH_TTY when it
// allocated a terminal, on Unix and on Windows alike.
//
// It is exported because it is the one spelling of "is this an SSH session"
// in the tree: internal/browser asks the same question before it launches a
// browser, for the same reason a desktop surface must not start -- a display
// forwarded over SSH belongs to the machine the user is sitting at, not this
// one.
func SSHSession(getenv func(string) string) bool {
	return getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != ""
}

// SessionBusAddress is where the session bus is, in DBus address syntax:
// DBUS_SESSION_BUS_ADDRESS when it is set, else unix:path=$XDG_RUNTIME_DIR/bus,
// else "". It is the one spelling of that fallback, shared by Probe and by the
// Linux tray, which must reach the bus Probe found without the dbus-launch
// fallback some client libraries add.
func SessionBusAddress(addr, runtimeDir string) string {
	if a := strings.TrimSpace(addr); a != "" {
		return a
	}
	if runtimeDir == "" {
		return ""
	}
	return "unix:path=" + strings.TrimRight(runtimeDir, "/") + "/bus"
}

// busTarget is one (network, address) pair net.Dial understands.
type busTarget struct {
	network string
	address string
}

// sessionBusTargets turns a DBUS_SESSION_BUS_ADDRESS value into the places a
// client may connect to, in the order the specification says to try them.
//
// An empty address falls back to $XDG_RUNTIME_DIR/bus, which is where
// systemd's user bus and dbus-broker listen and what libdbus and sd-bus try
// when the variable is unset. Listen-only forms (unix:dir=, unix:tmpdir=,
// unix:runtime=yes)
// and transports that would start a process (autolaunch:, unixexec:) or need a
// handshake before the socket means anything (nonce-tcp:) are skipped: the
// probe connects and hangs up, and must never launch anything.
func sessionBusTargets(addr, runtimeDir string) []busTarget {
	addr = SessionBusAddress(addr, runtimeDir)
	var out []busTarget
	for _, entry := range strings.Split(addr, ";") {
		transport, rest, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok {
			continue
		}
		kv := map[string]string{}
		for _, pair := range strings.Split(rest, ",") {
			k, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			if uv, err := url.PathUnescape(v); err == nil {
				v = uv
			}
			kv[k] = v
		}
		switch transport {
		case "unix":
			switch {
			case kv["path"] != "":
				out = append(out, busTarget{"unix", kv["path"]})
			case kv["abstract"] != "":
				// Go dials a Linux abstract socket by a leading '@'.
				out = append(out, busTarget{"unix", "@" + kv["abstract"]})
			}
		case "tcp":
			host, port := kv["host"], kv["port"]
			if port == "" {
				continue
			}
			if host == "" {
				host = "localhost"
			}
			out = append(out, busTarget{"tcp", net.JoinHostPort(host, port)})
		}
	}
	return out
}

// sessionBusReachable reports whether any target accepts a connection. It
// connects and closes: no DBus handshake, no message, nothing that could
// activate a service.
func sessionBusReachable(addr, runtimeDir string, dial func(network, address string) error) bool {
	for _, t := range sessionBusTargets(addr, runtimeDir) {
		if dial(t.network, t.address) == nil {
			return true
		}
	}
	return false
}

// dialAndClose is the real dial sessionBusReachable is given outside tests.
func dialAndClose(network, address string) error {
	c, err := net.DialTimeout(network, address, busDialTimeout)
	if err != nil {
		return err
	}
	return c.Close()
}

// Audit session flags, from <bsm/audit_session.h>. The kernel keeps them on
// the audit session every process belongs to, and a child inherits its
// parent's session, so they describe where a process was started rather than
// who it runs as.
const (
	auSessionFlagHasGraphicAccess = 0x0010
	auSessionFlagIsRemote         = 0x1000
)

// graphicalSession reports whether audit session flags describe a session
// with access to the window server that did not come in over the network.
//
// This is the question the console owner cannot answer. A process the user
// starts in their Aqua login session inherits a session with graphic access.
// A LaunchDaemon that runs as that user, a background launchd agent, and a
// shell `sudo -u` opened from either run in sessions that have none, yet the
// user still owns /dev/console while they are logged in at the screen.
// sshd marks the sessions it creates remote.
func graphicalSession(flags uint64) bool {
	return flags&auSessionFlagHasGraphicAccess != 0 && flags&auSessionFlagIsRemote == 0
}
