//go:build darwin

package desktop

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
)

// Probe gathers what Detect needs on macOS, without cgo.
//
// The console user is the owner of /dev/console: loginwindow hands the device
// to whoever is logged in at the screen and back to root when nobody is. So
// "this user owns /dev/console" is "this user's Aqua session is the one on the
// display", which is what the SystemConfiguration console-user API reports
// and what a cgo-free binary can read with one stat.
func Probe() Input {
	in := Input{OS: runtime.GOOS, SSH: SSHSession(os.Getenv)}
	owner, err := consoleOwner("/dev/console")
	if err != nil {
		in.Err = err
		return in
	}
	uid := uint32(os.Getuid())
	// Root owns the console when nobody is logged in, so root matching it is
	// the login window, not a desktop.
	in.ConsoleUser = owner == uid && owner != 0
	return in
}

func consoleOwner(path string) (uint32, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("%s: no owner information", path)
	}
	return st.Uid, nil
}
