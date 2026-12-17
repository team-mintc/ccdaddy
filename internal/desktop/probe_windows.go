//go:build windows

package desktop

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// Probe gathers what Detect needs on Windows: the session this process runs
// in, whether the service control manager started it, whether its window
// station is the visible one, and the SSH variables.
func Probe() Input {
	in := Input{OS: runtime.GOOS, SSH: SSHSession(os.Getenv)}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		in.Err = err
		return in
	}
	in.SessionID = session
	isService, err := svc.IsWindowsService()
	if err != nil {
		in.Err = err
		return in
	}
	in.Service = isService
	in.VisibleStation = visibleWindowStation()
	return in
}

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procGetProcessWindowStation  = user32.NewProc("GetProcessWindowStation")
	procGetUserObjectInformation = user32.NewProc("GetUserObjectInformationW")
)

// visibleWindowStation reports whether this process's window station has
// WSF_VISIBLE, which only the interactive WinSta0 does. A process in a
// non-zero session can still sit on an invisible station -- one a service
// started with CreateProcessAsUser, for instance -- and nothing it draws
// would reach a screen.
//
// Any failure answers false, including user32.dll being absent (Nano Server,
// some containers): a machine without it has no desktop to show anything on.
// Find runs first because LazyProc.Call panics on a missing export.
func visibleWindowStation() bool {
	const (
		uoiFlags   = 1
		wsfVisible = 1
	)
	if procGetProcessWindowStation.Find() != nil || procGetUserObjectInformation.Find() != nil {
		return false
	}
	station, _, _ := procGetProcessWindowStation.Call()
	if station == 0 {
		return false
	}
	// USEROBJECTFLAGS: BOOL fInherit, BOOL fReserved, DWORD dwFlags.
	var flags struct {
		inherit  int32
		reserved int32
		flags    uint32
	}
	var needed uint32
	ok, _, _ := procGetUserObjectInformation.Call(
		station, uoiFlags,
		uintptr(unsafe.Pointer(&flags)), unsafe.Sizeof(flags),
		uintptr(unsafe.Pointer(&needed)))
	return ok != 0 && flags.flags&wsfVisible != 0
}
