//go:build !windows

package cli

import "testing"

// A SIGTERM or SIGHUP sent to ccdad while its claude runs -- a closed terminal
// tab, a service manager stopping the daemon's probe -- used to end ccdad
// without its deferred carry-back, leaving the account's stored login held
// until it was logged in again. It is sent on to the child now, and ccdad
// waits for the child as before: the child here traps the signal it provokes
// and exits 7, and that status is what comes back, from a test process that
// is still alive to read it.
func TestRunChildSendsATerminationOnAndOutlivesTheChild(t *testing.T) {
	code, err := runChild(launchSpec{
		Path: "/bin/sh",
		Args: []string{"-c", `trap 'exit 7' TERM; kill -TERM $PPID; i=0; while [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done; exit 1`},
		Env:  []string{"PATH=/bin:/usr/bin"},
	})
	if err != nil || code != 7 {
		t.Fatalf("runChild = (%d, %v), want 7: the child's own answer to the SIGTERM sent to ccdad", code, err)
	}
}

// The session's claude inherits its hold's lock (store.SessionHold.ChildLock),
// so a ccdad that dies first leaves a hold that reads as running.
func TestRunHandsTheSessionHoldsLockToTheChild(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccount(t, "u-1", "a@example.com")
	stub := stubClaude(t, ExitOK)
	if code, _, stderr, top := runRoot(t, "run", "a@example.com"); code != ExitOK {
		t.Fatalf("exit = %d:\n%s%s", code, top, stderr)
	}
	if len(stub.spec.ExtraFiles) != 1 {
		t.Fatalf("the child was handed %d extra descriptors, want the session hold's lock", len(stub.spec.ExtraFiles))
	}
}
