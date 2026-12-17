package shellpolicy

import (
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/webui"
)

// TestReopenDecision walks the reopen policy through what a shell reports:
// each step is a title change (title), a failed fetch (fail), a fresh URL
// loaded and finished with title (load) or failing to load (loadfail), or a
// load the shell did not start for a reopen ending (done), at an offset from
// t0, and what the policy answers.
func TestReopenDecision(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	const reopen = webui.ReopenTitle
	type step struct {
		at     time.Duration
		op     string // "title", "fail", "load", "loadfail" or "done"
		title  string
		reopen bool          // whether to fetch (fail always does)
		delay  time.Duration // when it fetches, after how long
	}
	for name, steps := range map[string][]step{
		"the reopen title reopens at once": {
			{0, "title", "ccdad", false, 0},
			{10 * time.Minute, "title", reopen, true, 0},
		},
		"other titles never reopen": {
			{0, "title", "", false, 0},
			{time.Second, "title", "ccdad", false, 0},
			{2 * time.Second, "title", "ccdad: something else", false, 0},
			{3 * time.Second, "title", "CCDAD: REOPEN", false, 0},
		},
		"once per transition: the title staying there starts nothing more": {
			{0, "title", "ccdad", false, 0},
			{time.Minute, "title", reopen, true, 0},
			{time.Minute + time.Second, "title", reopen, false, 0},
		},
		"a second transition during a pending reopen starts nothing more": {
			{0, "title", "ccdad", false, 0},
			{time.Minute, "title", reopen, true, 0},
			{time.Minute + time.Second, "title", "ccdad", false, 0},
			{time.Minute + 2*time.Second, "title", reopen, false, 0},
		},
		"a failed fetch backs off, doubling up to the cap": {
			{0, "title", reopen, true, 0},
			{time.Second, "fail", "", false, ReopenBackoffBase},
			{2 * time.Second, "fail", "", false, 2 * ReopenBackoffBase},
			{4 * time.Second, "fail", "", false, 4 * ReopenBackoffBase},
			{8 * time.Second, "fail", "", false, 8 * ReopenBackoffBase},
			{16 * time.Second, "fail", "", false, 16 * ReopenBackoffBase},
			{32 * time.Second, "fail", "", false, 32 * ReopenBackoffBase},
			{64 * time.Second, "fail", "", false, ReopenBackoffMax},
			{2 * time.Minute, "fail", "", false, ReopenBackoffMax},
		},
		"a page that asks again soon after it was reopened backs off": {
			{0, "title", "ccdad", false, 0},
			{time.Minute, "title", reopen, true, 0},
			{time.Minute + time.Second, "load", "", false, 0},
			{time.Minute + 2*time.Second, "title", "ccdad", false, 0},
			{time.Minute + 3*time.Second, "title", reopen, true, ReopenBackoffBase},
			{time.Minute + 5*time.Second, "load", "", false, 0},
			{time.Minute + 6*time.Second, "title", reopen, true, 2 * ReopenBackoffBase},
		},
		"the next page is heard even with no title in between": {
			{0, "title", reopen, true, 0},
			{time.Second, "load", "", false, 0},
			{2 * time.Second, "title", reopen, true, ReopenBackoffBase},
		},
		"a fresh URL that fails to load is retried like a failed fetch": {
			{0, "title", reopen, true, 0},
			{time.Second, "loadfail", "", true, ReopenBackoffBase},
			{2 * time.Second, "loadfail", "", true, 2 * ReopenBackoffBase},
			{4 * time.Second, "load", "ccdad", false, 0},
			{5 * time.Second, "title", reopen, true, 4 * ReopenBackoffBase},
		},
		"titles while the fresh URL loads start nothing": {
			{0, "title", reopen, true, 0},
			{time.Second, "title", "ccdad", false, 0},
			{2 * time.Second, "title", reopen, false, 0},
		},
		"a page that loads already asking to be reopened is heard": {
			{0, "title", reopen, true, 0},
			{time.Second, "title", reopen, false, 0},
			{2 * time.Second, "load", reopen, true, ReopenBackoffBase},
		},
		"a load outside a reopen is no answer": {
			{0, "title", "ccdad", false, 0},
			{time.Second, "done", "", false, 0},
			{2 * time.Second, "title", reopen, true, 0},
		},
		"a page that lived long enough is a new incident": {
			{0, "title", reopen, true, 0},
			{time.Second, "fail", "", false, ReopenBackoffBase},
			{3 * time.Second, "load", "", false, 0},
			{4 * time.Second, "title", "ccdad", false, 0},
			{3*time.Second + ReopenStableAfter, "title", reopen, true, 0},
		},
	} {
		var r Reopen
		for i, s := range steps {
			now := t0.Add(s.at)
			switch s.op {
			case "title":
				d, ok := r.Title(s.title, now)
				if ok != s.reopen || (ok && d != s.delay) {
					t.Errorf("%s: step %d Title(%q) = (%v, %v), want (%v, %v)", name, i, s.title, d, ok, s.delay, s.reopen)
				}
			case "fail":
				if d := r.Failed(); d != s.delay {
					t.Errorf("%s: step %d Failed() = %v, want %v", name, i, d, s.delay)
				}
			case "load", "loadfail", "done":
				if s.op != "done" {
					r.Navigated()
				}
				d, ok := r.Completed(s.op == "load", s.title, now)
				if ok != s.reopen || (ok && d != s.delay) {
					t.Errorf("%s: step %d %s Completed(%q) = (%v, %v), want (%v, %v)", name, i, s.op, s.title, d, ok, s.delay, s.reopen)
				}
			}
		}
	}
}
