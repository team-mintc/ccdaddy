package shellpolicy

import (
	"time"

	"github.com/team-mintc/ccdaddy/internal/webui"
)

// The reopen backoff. A page that asks to be reopened right after it was
// reopened, or a `ccdad app-url` that fails, waits ReopenBackoffBase, then
// twice that, and so on up to ReopenBackoffMax, so a daemon that is down or
// flapping is asked once a minute rather than in a tight loop. A page that
// lived ReopenStableAfter before asking is a new incident and is reopened at
// once.
const (
	ReopenBackoffBase = time.Second
	ReopenBackoffMax  = time.Minute
	ReopenStableAfter = time.Minute
)

// Reopen decides when a shell replaces its page with a fresh URL from `ccdad
// app-url`. The page sets its title to webui.ReopenTitle when it cannot
// recover by itself (its session ended, or the daemon restarted on a new
// port); the shell reports every title change to Title, and on a yes fetches
// a new URL after the delay it was given. A fetch that fails is reported to
// Failed; one that succeeds is handed to the view and reported to Navigated,
// the start of every top-level load to Started, and the end of every one to
// Completed. Only a page that finished loading ends the reopen: a load that
// fails (the daemon went away again between the fetch and the load) leaves an
// error page that will never ask to be reopened, so it is retried like a
// failed fetch.
//
// The fresh load is the first one to start after Navigated, not merely the
// next one to end. The page it replaces can finish after the shell handed the
// view the fresh URL (measured under WebKitGTK: the old page's end arrives
// between the two, before the fresh load starts), and that end, read as the
// fresh load's, would end the reopen with the page that asked for it still
// asking, and leave the fresh load's own failure unheard.
//
// One change to the reopen title is one reopen: the title staying there, or
// being reported again while a reopen is under way, starts nothing more. The
// zero value is ready to use; it is not safe for concurrent use, and every
// shell calls it from its UI thread.
type Reopen struct {
	reopenTitle bool      // the last title reported was webui.ReopenTitle
	pending     bool      // a reopen is scheduled, or its fetch or load is running
	navigating  bool      // the view has the fresh URL; its load has not started
	loading     bool      // the fresh URL is loading; Completed ends it
	attempts    int       // reopens since the page last lived ReopenStableAfter
	healthy     time.Time // when the current page was loaded, or last left webui.ReopenTitle
}

// Title reports the document's title at now. It answers (delay, true) when
// the shell should fetch a fresh URL once delay has passed.
func (r *Reopen) Title(title string, now time.Time) (time.Duration, bool) {
	isReopen := title == webui.ReopenTitle
	entered := isReopen && !r.reopenTitle
	if !isReopen && (r.reopenTitle || r.healthy.IsZero()) {
		r.healthy = now
	}
	r.reopenTitle = isReopen
	if !entered || r.pending {
		return 0, false
	}
	if now.Sub(r.healthy) >= ReopenStableAfter {
		r.attempts = 0
	}
	r.pending = true
	return r.next(), true
}

// Failed reports that the fetch failed. The answer is the delay before the
// shell fetches again: a window waiting for its daemon keeps asking, at the
// backoff's pace.
func (r *Reopen) Failed() time.Duration {
	r.pending = true
	r.navigating = false
	r.loading = false
	return r.next()
}

// Navigated reports that the shell handed the view the URL it fetched. A
// shell that could not hand it over reports Failed instead. The reopen stays
// under way until Completed hears how the load Started next ended.
func (r *Reopen) Navigated() {
	r.navigating = r.pending
	r.loading = false
}

// Started reports that a top-level load started. The first one after
// Navigated is the fresh URL's; outside a reopen it does nothing.
func (r *Reopen) Started() {
	if r.navigating {
		r.navigating = false
		r.loading = true
	}
}

// Completed reports that a top-level load ended, whether it succeeded, and
// the document's title at that moment. A load that was cancelled because
// another one replaced it is not reported: the replacement is the one that
// counts. Outside a reopen, and before the fresh load has Started, it does
// nothing.
//
// A load that failed answers (delay, true) like Failed. A page that loaded
// ends the reopen, and its life is counted from now; its title is heard
// afresh, so a page that asks to be reopened before (or without) a title
// change reaching the shell is still heard, and answers (delay, true) as
// Title would.
func (r *Reopen) Completed(ok bool, title string, now time.Time) (time.Duration, bool) {
	if !r.loading {
		return 0, false
	}
	if !ok {
		return r.Failed(), true
	}
	r.loading = false
	r.pending = false
	r.reopenTitle = false
	r.healthy = now
	return r.Title(title, now)
}

// Pending is whether a reopen is under way: scheduled, fetching, or loading
// the fresh URL. A load that fails meanwhile is not the window's outcome;
// the reopen's is.
func (r *Reopen) Pending() bool {
	return r.pending
}

// next is the delay for the next attempt, and counts it.
func (r *Reopen) next() time.Duration {
	n := r.attempts
	r.attempts++
	if n == 0 {
		return 0
	}
	d := ReopenBackoffBase
	for i := 1; i < n && d < ReopenBackoffMax; i++ {
		d *= 2
	}
	return min(d, ReopenBackoffMax)
}
