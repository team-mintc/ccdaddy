//go:build darwin

package desktop

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Probe gathers what Detect needs on macOS, without cgo.
//
// The console user is the owner of /dev/console: loginwindow hands the device
// to whoever is logged in at the screen and back to root when nobody is. So
// "this user owns /dev/console" is "this user's Aqua session is the one on the
// display", which is what the SystemConfiguration console-user API reports
// and what a cgo-free binary can read with one stat.
//
// The console owner says who is at the screen, not that this process is part
// of that login: a LaunchDaemon running as the same user, or a shell opened
// with `sudo -u` from one, sees the same owner. The second half of the probe
// reads this process's own audit session, which says whether it was started
// inside a session with access to the window server.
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
	flags, err := auditSessionFlags()
	if err != nil {
		in.Err = fmt.Errorf("reading this process's audit session: %w", err)
		return in
	}
	in.GraphicSession = graphicalSession(flags)
	return in
}

// auditinfoAddr is struct auditinfo_addr from <bsm/audit.h>, laid out as the
// kernel writes it on both darwin architectures: 48 bytes, with ai_flags at
// offset 40.
type auditinfoAddr struct {
	auid  uint32
	mask  [2]uint32
	port  int32
	typ   uint32
	addr  [4]uint32
	asid  int32
	flags uint64
}

// auditSessionFlags is readAuditSessionFlags, as a seam for the failure test.
var auditSessionFlags = readAuditSessionFlags

// readAuditSessionFlags asks the kernel for this process's audit session with
// getaudit_addr(2), the call the Security framework's SessionGetInfo makes
// for sessionHasGraphicAccess. It is a plain syscall, so it needs no cgo.
func readAuditSessionFlags() (uint64, error) {
	var ai auditinfoAddr
	_, _, errno := unix.Syscall(unix.SYS_GETAUDIT_ADDR, uintptr(unsafe.Pointer(&ai)), unsafe.Sizeof(ai), 0)
	if errno != 0 {
		return 0, errno
	}
	return ai.flags, nil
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
