package tray

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/localapi/client"
)

func f(v float64) *float64 { return &v }

// acct is a claude account with a known binding window.
func acct(uuid, email string, pct, slack float64) client.Account {
	return client.Account{
		UUID: uuid, Email: email, Provider: "claude", Kind: "subscription",
		Usage: &client.Usage{
			Slack: f(slack), BindingWindow: "five_hour",
			Windows: map[string]client.Window{"five_hour": {UtilizationPct: f(pct)}},
		},
	}
}

func view(mut func(*client.Status)) *client.View {
	st := client.Status{
		SchemaVersion: 1,
		Daemon:        client.Daemon{State: client.DaemonRunning},
		Accounts: []client.Account{
			acct("aaaaaaaa-1", "a@example.com", 42.4, 37.6),
			acct("bbbbbbbb-2", "b@example.com", 10, 70),
		},
		ActiveUUID: "aaaaaaaa-1",
	}
	st.Accounts[0].Active = true
	if mut != nil {
		mut(&st)
	}
	return &client.View{SchemaVersion: 1, Status: st, Notices: []string{}}
}

// labels is the menu as one line per item, a separator as "--", a checked
// row with a leading "* ".
func labels(items []Item) []string {
	out := []string{}
	for _, it := range items {
		switch {
		case it.Kind == ItemSeparator:
			out = append(out, "--")
		case it.Checked:
			out = append(out, "* "+it.Label)
		default:
			out = append(out, it.Label)
		}
	}
	return out
}

var tail = []string{"--", "Open ccdad", "Open compact", "--", "Quit tray"}

func TestBuildDecidesTheIconTheTooltipAndTheMenu(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		in    Input
		state State
		tip   string
		menu  []string
	}{
		{name: "a healthy fleet",
			in:    Input{View: view(nil)},
			state: StateOK, tip: "ccdad: a@example.com  five_hour 42%",
			menu: append([]string{"* a@example.com  five_hour 42%", "b@example.com  five_hour 10%"}, tail...)},
		{name: "no daemon",
			in:    Input{Err: client.ErrNoDaemon},
			state: StateError, tip: "ccdad: the daemon is not running",
			menu: append([]string{"the daemon is not running"}, tail...)},
		{name: "a stale discovery file",
			in:    Input{Err: errors.New("api.json is stale: connection refused")},
			state: StateError, tip: "ccdad: cannot reach the daemon: api.json is stale: connection refused"},
		{name: "before the first update",
			in:    Input{},
			state: StateError, tip: "ccdad: no view yet"},
		{name: "a daemon the document says is stopped",
			in:    Input{View: view(func(s *client.Status) { s.Daemon.State = "stopped" })},
			state: StateError, tip: "ccdad: the daemon is stopped"},
		{name: "a daemon whose state is unknown",
			in:    Input{View: view(func(s *client.Status) { s.Daemon = client.Daemon{State: "unknown", Error: "lock unreadable"} })},
			state: StateError, tip: "ccdad: the daemon's state is unknown: lock unreadable"},
		{name: "a switch moments ago",
			in:    Input{View: view(nil), LastSwitch: now.Add(-3 * time.Second)},
			state: StateSwitching, tip: "ccdad: a@example.com  five_hour 42% (switched)"},
		{name: "a switch whose hold has passed",
			in:    Input{View: view(nil), LastSwitch: now.Add(-SwitchHold)},
			state: StateOK},
		{name: "a switch outranks a warn",
			in: Input{View: view(func(s *client.Status) { s.Accounts[0].Usage.Slack = f(-1) }),
				LastSwitch: now.Add(-time.Second)},
			state: StateSwitching},
		{name: "the live account at its threshold",
			in:    Input{View: view(func(s *client.Status) { s.Accounts[0].Usage.Slack = f(0) })},
			state: StateWarn, tip: "ccdad: a@example.com  five_hour 42% - a@example.com is at its threshold"},
		{name: "another account at its threshold is not a warn",
			in:    Input{View: view(func(s *client.Status) { s.Accounts[1].Usage.Slack = f(-5) })},
			state: StateOK},
		{name: "the live account needs a new login",
			in:    Input{View: view(func(s *client.Status) { s.Accounts[0].Engine = &client.Engine{State: "quarantined"} })},
			state: StateWarn, tip: "ccdad: a@example.com  five_hour 42% - a@example.com is quarantined (its login is failing)"},
		{name: "no live account",
			in: Input{View: view(func(s *client.Status) {
				s.ActiveUUID = ""
				s.Accounts[0].Active = false
			})},
			state: StateWarn, tip: "ccdad - no live account",
			menu: append([]string{"a@example.com  five_hour 42%", "b@example.com  five_hour 10%"}, tail...)},
		{name: "a live account nobody could read",
			in: Input{View: view(func(s *client.Status) {
				s.ActiveUUID = ""
				s.Accounts[0].Active = false
				s.LiveUnreadable = "the keychain lookup timed out"
			})},
			state: StateWarn, tip: "ccdad - the live account is unknown (Claude Code's login store cannot be read)"},
		{name: "no accounts",
			in:    Input{View: view(func(s *client.Status) { s.Accounts = nil; s.ActiveUUID = "" })},
			state: StateWarn, tip: "ccdad - no accounts",
			menu: append([]string{"No accounts"}, tail...)},
		{name: "a failing tick loop",
			in:    Input{View: view(nil), LastWarn: now.Add(-time.Minute), WarnDetail: "disk full"},
			state: StateWarn, tip: "ccdad: a@example.com  five_hour 42% - the daemon's last tick failed: disk full"},
		{name: "a warn whose hold has passed",
			in:    Input{View: view(nil), LastWarn: now.Add(-WarnHold)},
			state: StateOK},
		{name: "a codex-only machine judges the serving account",
			in: Input{View: view(func(s *client.Status) {
				s.Accounts = []client.Account{acct("cccccccc-3", "c@example.com", 20, 60)}
				s.Accounts[0].Provider = "codex"
				s.ActiveUUID, s.CodexServingUUID = "", "cccccccc-3"
			})},
			state: StateOK, tip: "ccdad: c@example.com (codex)  five_hour 20%"},
		{name: "a codex-only machine whose serving account needs a login",
			in: Input{View: view(func(s *client.Status) {
				s.Accounts = []client.Account{acct("cccccccc-3", "c@example.com", 20, 60)}
				s.Accounts[0].Provider = "codex"
				s.Accounts[0].Engine = &client.Engine{State: "needs-relogin"}
				s.ActiveUUID, s.CodexServingUUID = "", "cccccccc-3"
			})},
			state: StateWarn, tip: "ccdad: c@example.com (codex)  five_hour 20% - c@example.com needs a new login"},
		{name: "rows for codex, disabled and unread accounts",
			in: Input{View: view(func(s *client.Status) {
				s.Accounts = append(s.Accounts,
					client.Account{UUID: "cccccccc-3", Email: "c@example.com", Provider: "codex", Usage: acct("", "", 99.5, 0).Usage},
					client.Account{UUID: "dddddddd-4", Email: "d@example.com", Alias: "spare", Provider: "claude", Disabled: true},
					client.Account{UUID: "eeeeeeee-5", Provider: "claude"})
				s.CodexServingUUID = "cccccccc-3"
			})},
			state: StateOK,
			menu: append([]string{"* a@example.com  five_hour 42%", "b@example.com  five_hour 10%",
				"* c@example.com (codex)  five_hour 100%", "spare  disabled", "eeeeeeee  ?"}, tail...)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.in.Now = now
			m := Build(tt.in)
			if m.State != tt.state {
				t.Errorf("state = %s, want %s", m.State.Name(), tt.state.Name())
			}
			if tt.tip != "" && m.Tooltip != tt.tip {
				t.Errorf("tooltip = %q, want %q", m.Tooltip, tt.tip)
			}
			if tt.menu != nil {
				if got := labels(m.Items); strings.Join(got, "|") != strings.Join(tt.menu, "|") {
					t.Errorf("menu =\n  %q\nwant\n  %q", got, tt.menu)
				}
			}
		})
	}
}

// TestEveryMenuEndsWithTheActions holds the fixed tail in place in every
// state: a tray whose daemon is down still opens the window and still quits.
func TestEveryMenuEndsWithTheActions(t *testing.T) {
	for _, in := range []Input{{}, {Err: client.ErrNoDaemon}, {View: view(nil)}} {
		m := Build(in)
		got := m.Items[len(m.Items)-len(actions):]
		for i, it := range got {
			if it != actions[i] {
				t.Fatalf("item %d = %+v, want %+v", i, it, actions[i])
			}
		}
		var acts []Action
		for _, it := range m.Items {
			if it.Action != ActionNone {
				acts = append(acts, it.Action)
			}
		}
		if fmt.Sprint(acts) != fmt.Sprint([]Action{ActionOpen, ActionOpenMini, ActionQuit}) {
			t.Fatalf("actions %v", acts)
		}
	}
}

// The state names are the asset contract's basenames.
func TestStateNamesAreTheAssetBasenames(t *testing.T) {
	var got []string
	for _, s := range States() {
		got = append(got, s.Name())
	}
	if strings.Join(got, ",") != "ok,switching,warn,error" {
		t.Fatalf("names %v", got)
	}
	if icoPath(StateWarn) != "tray/warn.ico" || pngPath(StateSwitching, 44) != "tray/switching-44.png" {
		t.Fatalf("paths %s %s", icoPath(StateWarn), pngPath(StateSwitching, 44))
	}
}
