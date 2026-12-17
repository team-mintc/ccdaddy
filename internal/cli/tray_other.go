//go:build !windows

package cli

import "syscall"

// appWindowAttrs starts `ccdad app` in a session of its own, so a terminal
// hangup or a Ctrl+C meant for the tray does not close the window too.
func appWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// detachLaunchConsole has nothing to do here: only Windows gives a program a
// console window of its own for being a console program.
func detachLaunchConsole() {}
