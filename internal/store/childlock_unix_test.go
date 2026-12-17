//go:build !windows

package store

import (
	"context"
	"testing"
)

// The session's claude inherits a lock on its hold (ChildLock), so a ccdad
// that dies first leaves a hold that reads as RUNNING for as long as the
// claude does -- and a profile's next session joins it rather than carrying
// back a grant the claude is still using. Once the claude is gone too, the
// hold is a record and nothing more.
func TestAHoldReadsAsRunningWhileTheChildHoldsItsLock(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	h := takeHold(t, "u-1", "profile")
	child, err := h.ChildLock()
	if err != nil {
		t.Fatal(err)
	}
	// The ccdad dies; the claude runs on.
	if err := h.fl.Close(); err != nil {
		t.Fatal(err)
	}
	running := func() bool {
		var held bool
		if err := WithGrantLock(context.Background(), "u-1", func(ctx context.Context) error {
			var err error
			held, _, _, err = SharedHomeState(ctx, "u-1", "profile")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if !running() {
		t.Fatal("a profile whose claude still runs reads as nobody's once its ccdad died")
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	if running() {
		t.Fatal("a profile reads as running after its claude ended too")
	}
	if !holds(t, "u-1", "") {
		t.Fatal("the record of a session that never carried back was lost with its locks")
	}
}
