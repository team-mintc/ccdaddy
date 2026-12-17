package cli

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// appWindowAttrs starts `ccdad app` without a console of its own and outside
// the tray's console process group, so the window neither flashes a console
// nor dies with a Ctrl+C meant for the tray.
func appWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}

var (
	procGetConsoleProcessList = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")
	procFreeConsole           = windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole")
)

// detachLaunchConsole closes the console window a login item would otherwise
// leave on the desktop for as long as the tray runs.
//
// ccdad.exe is a console program, and has to be: it is the CLI too, and a
// GUI-subsystem image is one cmd.exe and PowerShell do not wait for and whose
// output they do not show. So when the HKCU Run key starts `ccdad tray` at
// logon, Windows gives it a console of its own before any of its code runs.
// That console is ours alone, which is how it is told apart from a terminal
// the user started the tray from (where the shell is attached as well and the
// console is theirs). Letting go of a console nothing else is attached to
// closes its window. The window still exists for the moment between process
// start and this call; nothing a console program does can prevent that.
func detachLaunchConsole() {
	var pids [2]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if ownsConsoleAlone(uint32(n)) {
		_, _, _ = procFreeConsole.Call()
	}
}
