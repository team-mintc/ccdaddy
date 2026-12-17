package webui

import (
	"bytes"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
	"github.com/team-mintc/ccdaddy/internal/identity"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/strategy"
	"github.com/team-mintc/ccdaddy/internal/usage"
	"github.com/team-mintc/ccdaddy/internal/view"
)

var update = flag.Bool("update", false, "rewrite testdata/view.json from the fixture snapshot")

var fixtureNow = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)

// FixtureSnapshot is a fleet that exercises every part of the screen: both
// lanes live, a seat over its threshold, an exhausted one, an unreadable one,
// a disabled one, hover's order and a notice.
func fixtureSnapshot() view.Snapshot {
	pct := func(v float64) *float64 { return &v }
	in := func(d time.Duration) *time.Time { t := fixtureNow.Add(d); return &t }
	row := func(a store.Account, s *usage.Snapshot, age time.Duration, h strategy.Headroom, st daemon.AccountState) view.Row {
		r := view.Row{Account: a, Headroom: h, Engine: daemon.AccountStatus{UUID: a.UUID, State: st}}
		if s != nil {
			r.HasEntry = true
			r.Entry = usage.Entry{Snapshot: s, FetchedAt: fixtureNow.Add(-age)}
		}
		return r
	}
	rows := []view.Row{
		row(store.Account{UUID: "d3b07384-d9a0-4f9b-9a2c-5f0c3a1e7b21", Email: "work@example.com", Alias: "work", Idx: 1,
			Provider: provider.Claude, Kind: identity.KindSubscription, Tier: "claude_max", Primary: true, SubscriptionStatus: "active"},
			&usage.Snapshot{FiveHour: usage.NewWindow(pct(87), in(82*time.Minute)), SevenDay: usage.NewWindow(pct(41), in(52*time.Hour))},
			4*time.Minute, strategy.Headroom{Known: true, Binding: usage.WindowFiveHour, Pct: 13, Slack: -7, Threshold: 80}, daemon.StateActive),
		row(store.Account{UUID: "7f2e1b90-3c45-4a6d-9e08-b1d7c4a5f6e2", Email: "spare@example.com", Idx: 2,
			Provider: provider.Claude, Kind: identity.KindSubscription, Tier: "claude_pro", SubscriptionStatus: "active"},
			&usage.Snapshot{FiveHour: usage.NewWindow(pct(52), in(4*time.Hour+11*time.Minute)), SevenDay: usage.NewWindow(pct(18), in(101*time.Hour))},
			6*time.Minute, strategy.Headroom{Known: true, Binding: usage.WindowFiveHour, Pct: 48, Slack: 28, Threshold: 80}, daemon.StateCandidate),
		row(store.Account{UUID: "1c8f9a52-4e6b-4d18-8f77-2a9d5c0b6e34", Email: "research-team-shared@enterprise.example", Alias: "research", Idx: 3,
			Provider: provider.Claude, Kind: identity.KindSubscription, SubscriptionStatus: "active"},
			&usage.Snapshot{FiveHour: usage.NewWindow(pct(100), in(37*time.Minute)), SevenDay: usage.NewWindow(pct(96), in(19*time.Hour))},
			2*time.Minute, strategy.Headroom{Known: true, Binding: usage.WindowFiveHour, Pct: 0, Slack: -20, Threshold: 80}, daemon.StateExhausted),
		row(store.Account{UUID: "b6a4c2d0-8e15-4f37-a9c6-3d5b7e1f0a48", Email: "keyonly@example.com", Idx: 4,
			Provider: provider.Claude, Kind: identity.KindAPIKey, Disabled: true},
			nil, 0, strategy.Headroom{}, daemon.StateDisabled),
		row(store.Account{UUID: "4a9e0c17-6b32-4d58-8107-c2f4e6a9d3b5", Email: "cx@example.com", Idx: 1,
			Provider: provider.Codex, Kind: identity.KindSubscription, Tier: "chatgpt_plus"},
			&usage.Snapshot{CodexPrimary: usage.NewWindow(pct(31), in(3*time.Hour+9*time.Minute)), CodexSecondary: usage.NewWindow(pct(64), in(70*time.Hour))},
			3*time.Minute, strategy.Headroom{Known: true, Binding: usage.WindowFiveHour, Pct: 69, Slack: 49, Threshold: 80}, daemon.StateServing),
	}
	rows[0].Active = true
	rows[4].Serving = true
	order := []strategy.Ranked{}
	for _, i := range []int{0, 1, 2} {
		order = append(order, strategy.Ranked{UUID: rows[i].Account.UUID, Kind: rows[i].Account.Kind, Headroom: rows[i].Headroom})
	}
	return view.Snapshot{
		Now:  fixtureNow,
		Rows: rows,
		Report: daemon.Report{State: daemon.DaemonRunning, HasStatus: true,
			Status: daemon.Status{PID: 8123, StartedAt: fixtureNow.Add(-2*time.Hour - 5*time.Minute)}},
		ActiveLabel:       "work@example.com (work)",
		CodexServingLabel: "cx@example.com",
		CodexServingUUID:  "4a9e0c17-6b32-4d58-8107-c2f4e6a9d3b5",
		Strategy:          "hover",
		Hover:             true,
		HoverOrder:        order,
		Mode:              strategy.ModeHover,
		HasMode:           true,
		Notices:           []string{"A stored login for spare@example.com is held back: it was spent by another process.\n"},
	}
}

// fixtureView is the /v1/view document the fixture yields, built the way
// internal/cli's viewDocument builds it.
func fixtureView(t *testing.T) []byte {
	t.Helper()
	snap := fixtureSnapshot()
	screen, err := json.Marshal(snap.Screen())
	if err != nil {
		t.Fatal(err)
	}
	notices := []string{}
	for _, n := range snap.Notices {
		notices = append(notices, strings.TrimRight(n, "\n"))
	}
	doc := map[string]any{
		"schemaVersion": 1,
		"status":        json.RawMessage(`{"schemaVersion":1}`),
		"screen":        json.RawMessage(screen),
		"notices":       notices,
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

// TestTheFixtureViewIsWhatTheScreenProduces keeps testdata/view.json -- the
// document the screenshots and the page are checked against -- a real output
// of view.Snapshot.Screen rather than a hand-written guess at its shape.
func TestTheFixtureViewIsWhatTheScreenProduces(t *testing.T) {
	got := fixtureView(t)
	path := filepath.Join("testdata", "view.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), got) {
		t.Fatalf("testdata/view.json is not what the fixture snapshot produces; rerun with -update and look at the diff")
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(FS(), name)
	if err != nil {
		t.Fatalf("%s is not embedded: %v", name, err)
	}
	return string(b)
}

// TestThePageIsSelfContained is the render check's structural half: the page
// loads exactly its own two files, carries no inline script or style and no
// handler attributes (the CSP forbids them, and a page that relied on one
// would render blank), and reaches nothing outside its origin.
func TestThePageIsSelfContained(t *testing.T) {
	page := read(t, "index.html")
	for _, want := range []string{
		`<!DOCTYPE html>`,
		`<html lang="en">`,
		`<meta name="color-scheme" content="light dark">`,
		`<link rel="stylesheet" href="app.css">`,
		`<script src="app.js" defer></script>`,
		`id="app"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	if n := strings.Count(page, "<script"); n != 1 {
		t.Errorf("index.html has %d script tags, want exactly the one that loads app.js", n)
	}
	if strings.Contains(page, "<style") || regexp.MustCompile(`\son[a-z]+=`).MatchString(page) || strings.Contains(page, "style=") {
		t.Error("index.html carries inline style or an inline handler; the CSP refuses both")
	}
	external := regexp.MustCompile(`(?i)(https?:)?//[a-z0-9.-]+\.[a-z]{2,}`)
	for _, name := range []string{"index.html", "app.css", "app.js"} {
		body := read(t, name)
		if m := external.FindString(body); m != "" {
			t.Errorf("%s reaches outside its origin: %q", name, m)
		}
		if strings.Contains(body, "@import") || strings.Contains(body, "@font-face") {
			t.Errorf("%s loads a stylesheet or a font; the screen uses the system face and nothing else", name)
		}
	}
}

// TestTheScriptSignalsReopenWithTheContractTitle: shells compare the title
// against ReopenTitle, so the script must set exactly that string.
func TestTheScriptSignalsReopenWithTheContractTitle(t *testing.T) {
	js := read(t, "app.js")
	if !strings.Contains(js, "const REOPEN_TITLE = '"+ReopenTitle+"';") || !strings.Contains(js, "document.title = REOPEN_TITLE") {
		t.Fatalf("app.js does not set the title to %q", ReopenTitle)
	}
}

// TestTheScriptReloadsOnAFreshToken: a shell reopening the page on the same
// daemon hands it a URL that differs only in its fragment, which a web view
// loads as a jump within the page; the script reloads on the new token, and
// reads it with the same pattern exchange does. Every shell relies on this
// (none carries a detour of its own); scripts/smoke-desktop-linux.sh's
// fragment case is the behaviour, this pins where it lives.
func TestTheScriptReloadsOnAFreshToken(t *testing.T) {
	js := read(t, "app.js")
	for _, want := range []string{
		"window.addEventListener('hashchange', function () {\n    if (TOKEN.test(location.hash)) location.reload();",
		"const m = TOKEN.exec(location.hash);",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// TestTheMiniLayoutDrivesAShellWithoutATitleBar: the Linux mini window moves
// and closes only when the page asks, through the handler and the two messages
// it understands; the controls exist only where that handler does.
func TestTheMiniLayoutDrivesAShellWithoutATitleBar(t *testing.T) {
	js := read(t, "app.js")
	for _, want := range []string{"window.webkit.messageHandlers.ccdad", "postMessage('drag')", "postMessage('close')", "if (shell)"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}

// TestTheScriptNeverWritesMarkupFromData pins the one rule that keeps the
// screen safe from what it displays: an alias or an e-mail address is text,
// and it reaches the page through textContent only.
func TestTheScriptNeverWritesMarkupFromData(t *testing.T) {
	js := read(t, "app.js")
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"} {
		if strings.Contains(js, bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
}

// TestTheScriptDrawsEveryPartOfTheScreen checks that the script reads every
// field of the screen document a surface must show, under the names
// view.Screen publishes; a renamed field would otherwise draw nothing,
// silently.
func TestTheScriptDrawsEveryPartOfTheScreen(t *testing.T) {
	js := read(t, "app.js")
	var doc struct {
		Screen  map[string]json.RawMessage `json:"screen"`
		Notices []string                   `json:"notices"`
	}
	if err := json.Unmarshal(fixtureView(t), &doc); err != nil {
		t.Fatal(err)
	}
	for key := range doc.Screen {
		if !strings.Contains(js, "."+key) {
			t.Errorf("app.js never reads screen.%s", key)
		}
	}
	for _, key := range []string{".notices", ".liveUnreadable", ".live", ".serving", ".windows", ".pct", ".threshold", ".reset", ".status", ".label", ".ref", "/v1/session", "/v1/view", "/v1/events", "mini"} {
		if !strings.Contains(js, key) {
			t.Errorf("app.js never mentions %s", key)
		}
	}
}
