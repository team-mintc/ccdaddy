//go:build windows

package dpi

import (
	"errors"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	shcore = windows.NewLazySystemDLL("shcore.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procGetDpiForSystem               = user32.NewProc("GetDpiForSystem")
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	procSetProcessDpiAwareness        = shcore.NewProc("SetProcessDpiAwareness")
)

const (
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	contextPerMonitorAwareV2 = ^uintptr(3)
	// PROCESS_PER_MONITOR_DPI_AWARE
	processPerMonitorAware = 2

	eAccessDenied = 0x80070005
)

// DeclareAware makes the process per-monitor DPI aware, so the system stops
// stretching its bitmaps and tells each window its monitor's DPI instead. It
// must run before the first window is created and is process-wide.
//
// Each step falls back to the one Windows had before it: per-monitor v2
// (Windows 10 1703 and later, which also scales menus and the non-client
// area), per-monitor v1 (Windows 8.1), system aware (Vista). A step that
// reports the awareness already set -- by a manifest or an earlier call --
// ends the chain: that one stands.
func DeclareAware() {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		ok, _, err := procSetProcessDpiAwarenessContext.Call(contextPerMonitorAwareV2)
		if ok != 0 || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return
		}
	}
	if procSetProcessDpiAwareness.Find() == nil {
		hr, _, _ := procSetProcessDpiAwareness.Call(processPerMonitorAware)
		if hr == 0 || uint32(hr) == eAccessDenied {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

// System is the system DPI: the primary monitor's at logon.
func System() uint32 {
	if procGetDpiForSystem.Find() != nil {
		return Default
	}
	if v, _, _ := procGetDpiForSystem.Call(); v != 0 {
		return uint32(v)
	}
	return Default
}

// ForWindow is the DPI of the monitor a window is on, or System where Windows
// cannot say (before 10 version 1607).
func ForWindow(hwnd uintptr) uint32 {
	if procGetDpiForWindow.Find() == nil {
		if v, _, _ := procGetDpiForWindow.Call(hwnd); v != 0 {
			return uint32(v)
		}
	}
	return System()
}
