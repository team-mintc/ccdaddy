package localapi

import (
	"io/fs"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/webui"
)

// viewIncompleteFresh is reasoned against the screen's own re-read interval:
// it must sit strictly between REFRESH_MS and twice it, so that a screen
// re-reading on its own is answered from the cache every other read whether
// the locked-keychain computation takes ten seconds or none. This pins that
// reasoning to the page actually served, so changing either value alone fails.
func TestViewIncompleteFreshSitsBetweenOneAndTwoScreenRefreshes(t *testing.T) {
	src, err := fs.ReadFile(webui.FS(), "app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	m := regexp.MustCompile(`const REFRESH_MS = (\d+);`).FindSubmatch(src)
	if m == nil {
		t.Fatal("app.js has no `const REFRESH_MS = <ms>;` line")
	}
	ms, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatalf("REFRESH_MS %q: %v", m[1], err)
	}
	refresh := time.Duration(ms) * time.Millisecond
	if !(viewIncompleteFresh > refresh && viewIncompleteFresh < 2*refresh) {
		t.Fatalf("viewIncompleteFresh = %v, want strictly between REFRESH_MS (%v) and 2*REFRESH_MS (%v)",
			viewIncompleteFresh, refresh, 2*refresh)
	}
}
