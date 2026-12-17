//go:build darwin

package desktop

import (
	"errors"
	"strings"
	"testing"
	"unsafe"
)

// getaudit_addr(2) is handed the struct's size and writes that many bytes, so
// a layout that drifted from the kernel's would read ai_flags from the wrong
// offset and answer with garbage rather than fail.
func TestAuditinfoAddrMatchesTheKernelLayout(t *testing.T) {
	var ai auditinfoAddr
	if got := unsafe.Sizeof(ai); got != 48 {
		t.Errorf("sizeof(auditinfoAddr) = %d, want 48", got)
	}
	if got := unsafe.Offsetof(ai.flags); got != 40 {
		t.Errorf("offsetof(ai_flags) = %d, want 40", got)
	}
}

// The syscall itself answers on any darwin machine, graphical or not: a CI
// runner has a session too, just not one with graphic access.
func TestAuditSessionFlagsAnswers(t *testing.T) {
	if _, err := auditSessionFlags(); err != nil {
		t.Fatalf("auditSessionFlags: %v", err)
	}
}

// The wiring: Probe reports what this process's own session flags say. A
// probe that read the flags and dropped them would leave every darwin machine
// looking non-graphical; on a graphical one (a developer's Mac) that is red
// here, and on a non-graphical one both sides read false.
func TestProbeReportsThisProcessesSession(t *testing.T) {
	flags, err := auditSessionFlags()
	if err != nil {
		t.Fatalf("auditSessionFlags: %v", err)
	}
	in := Probe()
	if in.Err != nil {
		t.Skipf("the probe could not inspect this machine: %v", in.Err)
	}
	if got, want := in.GraphicSession, graphicalSession(flags); got != want {
		t.Errorf("Probe().GraphicSession = %v, want %v for session flags %#x", got, want, flags)
	}
}

// A session that cannot be read is not a desktop: the probe reports the
// failure, and Detect answers no for any probe failure.
func TestAnUnreadableSessionFailsClosed(t *testing.T) {
	saved := auditSessionFlags
	t.Cleanup(func() { auditSessionFlags = saved })
	auditSessionFlags = func() (uint64, error) { return auSessionFlagHasGraphicAccess, errors.New("ENOSYS") }

	in := Probe()
	if in.Err == nil {
		if _, err := consoleOwner("/dev/console"); err != nil {
			t.Skipf("/dev/console cannot be read here (%v), so the probe stops before the session", err)
		}
		t.Fatalf("Probe() = %+v with the session unreadable, want an error", in)
	}
	if !strings.Contains(in.Err.Error(), "audit session") || in.GraphicSession {
		t.Errorf("Probe() = %+v, want an audit-session error and no graphic session", in)
	}
	if on, why := Detect(in); on {
		t.Errorf("Detect = true (%s) for an unreadable session", why)
	}
}
