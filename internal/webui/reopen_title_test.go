package webui

import "testing"

// Ccdad.app watches its web views' titles for this exact string
// (macos/CcdadKit, ScreenTitle.reopen) and its tests pin the same literal.
// Changing it here turns this red, which is the reminder that the Swift copy
// has to move with it: an app watching for the old title never reopens.
func TestReopenTitleSharedWithTheMacApp(t *testing.T) {
	if ReopenTitle != "ccdad: reopen" {
		t.Errorf("ReopenTitle = %q; macos/CcdadKit pins %q", ReopenTitle, "ccdad: reopen")
	}
}
