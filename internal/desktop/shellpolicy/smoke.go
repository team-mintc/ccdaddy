package shellpolicy

import (
	"net/url"
	"time"

	"github.com/team-mintc/ccdaddy/internal/webui"
)

// SmokeTimeout bounds a shell's smoke run (`ccdad app --smoke` on Windows,
// `ccdad-desktop --smoke` on Linux). A page that never fires its load event
// is a failure, not a hang.
const SmokeTimeout = 30 * time.Second

// SmokeLoaded is whether a page that fired its load event, at address href
// and with title, ends a smoke run: it is the app's own page (not the web
// view's initial about:blank, nor an error page), and it is not a page asking
// to be reopened, whose replacement is the load that counts.
func SmokeLoaded(app *url.URL, href, title string) bool {
	return IsAppPage(app, href) && title != webui.ReopenTitle
}
