package shellpolicy

import (
	"testing"

	"github.com/team-mintc/ccdaddy/internal/webui"
)

// Both shells end a smoke run on this one rule, so a reopen case reaches the
// fresh page on Windows as it does on Linux rather than stopping at the page
// that asked for it.
func TestSmokeLoadedSkipsTheReplacedPage(t *testing.T) {
	app, err := CheckAppURL("http://127.0.0.1:4242/app/#t=smoke")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, href, title string
		want              bool
	}{
		{"the app page", "http://127.0.0.1:4242/app/?gen=frag#t=fedcba9876543210", "ccdad smoke page reopened", true},
		{"an empty title still loaded", "http://127.0.0.1:4242/app/", "", true},
		{"a page asking to be reopened", "http://127.0.0.1:4242/app/?gen=frag", webui.ReopenTitle, false},
		{"the initial blank document", "about:blank", "", false},
		{"an error page", "chrome-error://chromewebdata/", "127.0.0.1", false},
		{"another origin", "http://127.0.0.1:4243/app/", "x", false},
	} {
		if got := SmokeLoaded(app, c.href, c.title); got != c.want {
			t.Errorf("%s: SmokeLoaded(%q, %q) = %v, want %v", c.name, c.href, c.title, got, c.want)
		}
	}
}
