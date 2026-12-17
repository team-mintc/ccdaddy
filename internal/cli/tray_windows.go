package cli

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// appWindowAttrs starts `ccdad app` without a console of its own and outside
// the tray's console process group, so the window neither flashes a console
// nor dies with a Ctrl+C meant for the tray.
func appWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP}
}
