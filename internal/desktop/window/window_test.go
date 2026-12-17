package window

import (
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
)

func TestModesAreSeparateInstances(t *testing.T) {
	if Title(true) == Title(false) {
		t.Errorf("both modes are titled %q: a second launch could focus the other mode's window", Title(true))
	}
	if MutexName(true) == MutexName(false) {
		t.Errorf("both modes lock %q: the mini window could never open beside the full one", MutexName(true))
	}
	for _, mini := range []bool{false, true} {
		if !strings.HasPrefix(MutexName(mini), `Local\`) {
			t.Errorf("MutexName(%v) = %q, want the per-session Local\\ namespace", mini, MutexName(mini))
		}
	}
}

func TestScale(t *testing.T) {
	for _, c := range []struct {
		v    int
		dpi  uint32
		want int
	}{{340, 96, 340}, {340, 144, 510}, {240, 192, 480}, {340, 0, 340}} {
		if got := Scale(c.v, c.dpi); got != c.want {
			t.Errorf("Scale(%d, %d) = %d, want %d", c.v, c.dpi, got, c.want)
		}
	}
}

func TestDragScriptPostsTheMessageTheWindowHandles(t *testing.T) {
	if !strings.Contains(DragScript, "postMessage('"+MessageDrag+"')") {
		t.Errorf("DragScript does not post %q", MessageDrag)
	}
}

func TestFailureKindMapsWebView2Kinds(t *testing.T) {
	for kind, want := range map[int32]ProcessFailure{
		0:  FailureBrowser, // BROWSER_PROCESS_EXITED
		1:  FailureRender,  // RENDER_PROCESS_EXITED
		2:  FailureRender,  // RENDER_PROCESS_UNRESPONSIVE
		3:  FailureOther,   // FRAME_RENDER_PROCESS_EXITED
		4:  FailureOther,   // UTILITY_PROCESS_EXITED
		6:  FailureOther,   // GPU_PROCESS_EXITED
		9:  FailureOther,   // UNKNOWN_PROCESS_EXITED
		99: FailureOther,
	} {
		if got := FailureKind(kind); got != want {
			t.Errorf("FailureKind(%d) = %v, want %v", kind, got, want)
		}
	}
}

func TestFailurePolicyRecoversOnceThenGivesUp(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	type step struct {
		at   time.Duration
		f    ProcessFailure
		want Recovery
	}
	for name, steps := range map[string][]step{
		"a renderer is reloaded, then given up on": {
			{0, FailureRender, RecoverReload},
			{10 * time.Second, FailureRender, RecoverGiveUp},
		},
		"the browser is restarted, then given up on": {
			{0, FailureBrowser, RecoverRestart},
			{RecoveryWindow - time.Second, FailureBrowser, RecoverGiveUp},
		},
		"a renderer failing after a browser restart still counts": {
			{0, FailureBrowser, RecoverRestart},
			{5 * time.Second, FailureRender, RecoverGiveUp},
		},
		"a failure after the window is a new incident": {
			{0, FailureRender, RecoverReload},
			{RecoveryWindow, FailureRender, RecoverReload},
			{RecoveryWindow + 30*time.Second, FailureBrowser, RecoverGiveUp},
		},
		"helper processes are left to WebView2 and do not count": {
			{0, FailureOther, RecoverNone},
			{time.Second, FailureRender, RecoverReload},
			{2 * time.Second, FailureOther, RecoverNone},
			{RecoveryWindow + 2*time.Second, FailureRender, RecoverReload},
		},
		"nothing more after giving up": {
			{0, FailureRender, RecoverReload},
			{time.Second, FailureRender, RecoverGiveUp},
			{2 * time.Second, FailureRender, RecoverNone},
			{time.Hour, FailureBrowser, RecoverNone},
		},
	} {
		var p FailurePolicy
		for i, s := range steps {
			if got := p.Decide(s.f, t0.Add(s.at)); got != s.want {
				t.Errorf("%s: step %d (%v at %v) = %v, want %v", name, i, s.f, s.at, got, s.want)
			}
		}
	}
}

func TestGaveUpErrorNamesTheProcessAndTheWayBack(t *testing.T) {
	msg := GaveUpError(FailureRender).Error()
	for _, want := range []string{"renderer", "ccdad app"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q does not mention %q", msg, want)
		}
	}
}

func TestSmokeLoadedTakesOnlyTheAppPage(t *testing.T) {
	app, err := shellpolicy.CheckAppURL("http://127.0.0.1:4242/app/#t=smoke")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, message, title string
		ok                   bool
	}{
		{"the app page", MessageSmoke + `["http://127.0.0.1:4242/app/#t=smoke","ccdad smoke page main"]`, "ccdad smoke page main", true},
		{"an empty title still loaded", MessageSmoke + `["http://127.0.0.1:4242/app/",""]`, "", true},
		{"the initial blank document", MessageSmoke + `["about:blank",""]`, "", false},
		{"another origin", MessageSmoke + `["http://127.0.0.1:4243/app/","x"]`, "", false},
		{"a page asking to be reopened", MessageSmoke + `["http://127.0.0.1:4242/app/","ccdad: reopen"]`, "", false},
		{"the drag message", MessageDrag, "", false},
		{"no prefix", `["http://127.0.0.1:4242/app/","x"]`, "", false},
		{"not JSON", MessageSmoke + `nope`, "", false},
		{"one field", MessageSmoke + `["http://127.0.0.1:4242/app/"]`, "", false},
	} {
		title, ok := SmokeLoaded(app, c.message)
		if ok != c.ok || title != c.title {
			t.Errorf("%s: SmokeLoaded = %q, %v; want %q, %v", c.name, title, ok, c.title, c.ok)
		}
	}
}

func TestSmokeScriptPostsTheMessageTheWindowReads(t *testing.T) {
	if !strings.Contains(SmokeScript, "'"+MessageSmoke+"'") || !strings.Contains(SmokeScript, "'load'") {
		t.Errorf("SmokeScript does not post %q on the load event:\n%s", MessageSmoke, SmokeScript)
	}
}
