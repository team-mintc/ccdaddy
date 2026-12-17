//go:build !windows

package store

import (
	"fmt"
	"os"
	"syscall"
)

// childLock opens path and takes a shared flock on that open file, for a child
// to inherit. See SessionHold.ChildLock.
func childLock(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("locking %s for the session's claude: %w", path, err)
	}
	return f, nil
}

// ChildLocksPass reports that a child inherits a session hold's lock
// (SessionHold.ChildLock), so a hold nothing holds has no claude running.
const ChildLocksPass = true
