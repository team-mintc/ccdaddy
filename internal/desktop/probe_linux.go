//go:build linux

package desktop

import (
	"os"
	"runtime"
)

// Probe gathers what Detect needs on Linux: the display variables and whether
// a DBus session bus accepts a connection. The bus is dialled only when a
// display is set outside SSH, so a headless server makes no connection at all.
func Probe() Input {
	in := Input{
		OS:             runtime.GOOS,
		WaylandDisplay: os.Getenv("WAYLAND_DISPLAY"),
		X11Display:     os.Getenv("DISPLAY"),
		SSH:            SSHSession(os.Getenv),
	}
	if !in.SSH && (in.WaylandDisplay != "" || in.X11Display != "") {
		in.SessionBus = sessionBusReachable(
			os.Getenv("DBUS_SESSION_BUS_ADDRESS"), os.Getenv("XDG_RUNTIME_DIR"), dialAndClose)
	}
	return in
}
