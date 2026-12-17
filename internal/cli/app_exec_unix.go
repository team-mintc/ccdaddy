//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// execReplace runs argv in place of this process, so the window's exit status
// is the command's.
func execReplace(argv []string) error {
	return syscall.Exec(argv[0], argv, os.Environ())
}
