//go:build windows

package store

import "os"

// childLock answers nil: a LockFileEx lock belongs to the process that took
// it and ends with that process, so no child can carry it on. See
// SessionHold.ChildLock.
func childLock(string) (*os.File, error) { return nil, nil }

// ChildLocksPass reports that a child inherits a session hold's lock. It does
// not here, so a hold nothing holds may still have a claude running.
const ChildLocksPass = false
