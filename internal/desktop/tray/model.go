// Package tray is ccdad's notification-area icon on Windows and Linux: an
// icon that follows the fleet's state, a tooltip naming the live account, and
// a menu with one row per account and the actions that open the dashboard.
//
// The package is split the way internal/desktop is. Build is a pure function
// from what the local API last said to what the tray should show, so every
// rule is a table test on every platform. Run is the platform-neutral loop
// that feeds Build from internal/localapi/client and hands its result to a
// Backend. The backends -- Shell_NotifyIcon on Windows, StatusNotifierItem
// with com.canonical.dbusmenu on Linux -- only draw what they are given and
// report which action was clicked; neither decides anything.
//
// macOS has no backend here: the menu bar belongs to Ccdad.app.
package tray

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
	"github.com/team-mintc/ccdaddy/internal/localapi/client"
	"github.com/team-mintc/ccdaddy/internal/provider"
	ccview "github.com/team-mintc/ccdaddy/internal/view"
)

// State is the icon's state. Its Name is the asset's basename in the
// assets/desktop/tray contract.
type State int

const (
	StateOK State = iota
	StateSwitching
	StateWarn
	StateError
)

// States is every state, for a backend that loads one icon per state.
func States() []State { return []State{StateOK, StateSwitching, StateWarn, StateError} }

// Name is the state's spelling in the asset contract: ok, switching, warn,
// error.
func (s State) Name() string {
	switch s {
	case StateSwitching:
		return "switching"
	case StateWarn:
		return "warn"
	case StateError:
		return "error"
	}
	return "ok"
}

// Action is what clicking a menu item does.
type Action int

const (
	// ActionNone is an informational row.
	ActionNone Action = iota
	ActionOpen
	ActionOpenMini
	ActionQuit
)

// ItemKind is how a backend draws an item.
type ItemKind int

const (
	ItemText ItemKind = iota
	// ItemAccount is an account row, drawn as a radio item checked when the
	// account is live.
	ItemAccount
	ItemSeparator
)

// Item is one menu entry.
type Item struct {
	Kind    ItemKind
	Label   string
	Checked bool
	Enabled bool
	Action  Action
}

// Model is everything a backend shows.
type Model struct {
	State   State
	Tooltip string
	Items   []Item
}

// Input is what Build reads: the last thing the local API said, and the
// recent events whose effect outlives the view that followed them.
type Input struct {
	// View is the last view read. Nil with Err set means the daemon is not
	// reachable now.
	View *client.View
	Err  error
	Now  time.Time
	// LastSwitch is when the last switch event arrived.
	LastSwitch time.Time
	// LastWarn and WarnDetail are the last warn event: the daemon's tick loop
	// starting to fail.
	LastWarn   time.Time
	WarnDetail string
}

// SwitchHold is how long the icon says "switching" after a switch event. The
// view that follows the event already names the new account; the hold is
// what makes the change visible to somebody who glances at the tray.
const SwitchHold = 10 * time.Second

// WarnHold is how long a warn event keeps the icon in warn. The status
// document carries no failure count, so recovery is not announced; a failing
// loop announces itself again when it starts failing again.
const WarnHold = 2 * time.Minute

// liveTrouble is the engine states that mean the live account should not or
// cannot carry the next prompt, as the tooltip says them.
var liveTrouble = map[string]string{
	string(daemon.StateExhausted):    "is past its threshold",
	string(daemon.StateEmpty):        "has no quota left",
	string(daemon.StateQuarantined):  "is quarantined (its login is failing)",
	string(daemon.StateNeedsRelogin): "needs a new login",
}

// productName leads the tooltip.
const productName = "ccdad"

// The fixed actions, in menu order after the account rows.
var actions = []Item{
	{Kind: ItemSeparator},
	{Kind: ItemText, Label: "Open ccdad", Enabled: true, Action: ActionOpen},
	{Kind: ItemText, Label: "Open compact", Enabled: true, Action: ActionOpenMini},
	{Kind: ItemSeparator},
	{Kind: ItemText, Label: "Quit tray", Enabled: true, Action: ActionQuit},
}

// Build is the whole decision: icon, tooltip and menu.
//
// The icon's precedence is error, switching, warn, ok. Error is anything that
// leaves the view unknown or the daemon not running. Switching outranks warn
// because a switch is the remedy a warn is waiting for, and the view after it
// is the one to judge by once the hold passes.
func Build(in Input) Model {
	if in.View == nil {
		reason := "no view yet"
		if in.Err != nil {
			reason = errorReason(in.Err)
		}
		return Model{
			State:   StateError,
			Tooltip: productName + ": " + reason,
			Items:   append([]Item{{Kind: ItemText, Label: reason}}, actions...),
		}
	}
	st := in.View.Status
	rows := accountRows(st)

	if st.Daemon.State != client.DaemonRunning {
		reason := "the daemon is " + st.Daemon.State
		if st.Daemon.Error != "" {
			reason = "the daemon's state is unknown: " + st.Daemon.Error
		}
		return Model{State: StateError, Tooltip: productName + ": " + reason, Items: withActions(rows)}
	}

	live, hasLive := liveAccount(st)
	warn := ""
	switch {
	case !in.LastWarn.IsZero() && in.Now.Sub(in.LastWarn) < WarnHold:
		warn = "the daemon's last tick failed"
		if in.WarnDetail != "" {
			warn += ": " + in.WarnDetail
		}
	case len(st.Accounts) == 0:
		warn = "no accounts"
	case !hasLive && st.LiveUnreadable != "":
		// Not "no live account": nobody could read who it is.
		warn = "the live account is " + ccview.LiveUnreadableLabel
	case !hasLive:
		warn = "no live account"
	case live.Engine != nil && liveTrouble[live.Engine.State] != "":
		warn = live.Label() + " " + liveTrouble[live.Engine.State]
	case live.Usage != nil && live.Usage.Slack != nil && *live.Usage.Slack <= 0:
		warn = live.Label() + " is at its threshold"
	}

	state := StateOK
	switch {
	case !in.LastSwitch.IsZero() && in.Now.Sub(in.LastSwitch) < SwitchHold:
		state = StateSwitching
	case warn != "":
		state = StateWarn
	}

	tip := productName
	if hasLive {
		tip += ": " + accountSummary(live)
	}
	switch {
	case state == StateSwitching:
		tip += " (switched)"
	case warn != "":
		tip += " - " + warn
	}
	return Model{State: state, Tooltip: tip, Items: withActions(rows)}
}

func withActions(rows []Item) []Item {
	return append(rows, actions...)
}

// liveAccount is the account the tooltip names and the warn rules judge:
// Claude Code's live account, or, on a machine with no Claude account at all,
// the one the Codex lane serves. A machine with Claude accounts and no live
// one is a Claude Code that is logged out, which is worth the warn; a
// Codex-only machine never has a Claude live account, and reading that as a
// warn would keep its icon yellow forever.
func liveAccount(st client.Status) (client.Account, bool) {
	uuid := st.ActiveUUID
	if uuid == "" && !hasProvider(st, provider.Claude.String()) {
		uuid = st.CodexServingUUID
	}
	if uuid == "" {
		return client.Account{}, false
	}
	for _, a := range st.Accounts {
		if a.UUID == uuid {
			return a, true
		}
	}
	return client.Account{}, false
}

func hasProvider(st client.Status, p string) bool {
	for _, a := range st.Accounts {
		if a.Provider == p {
			return true
		}
	}
	return false
}

// accountRows is one row per account. The live marker is Claude Code's live
// account, or the account the Codex lane serves: each lane has one, and a row
// is checked when it is its lane's.
func accountRows(st client.Status) []Item {
	if len(st.Accounts) == 0 {
		return []Item{{Kind: ItemText, Label: "No accounts"}}
	}
	rows := make([]Item, 0, len(st.Accounts))
	for _, a := range st.Accounts {
		live := a.Active || (st.CodexServingUUID != "" && a.UUID == st.CodexServingUUID)
		rows = append(rows, Item{Kind: ItemAccount, Label: accountSummary(a), Checked: live, Enabled: true})
	}
	return rows
}

// accountSummary is "label  window 42%", or the reason there is no figure.
func accountSummary(a client.Account) string {
	label := a.Label()
	if a.Provider != "" && a.Provider != provider.Claude.String() {
		label += " (" + a.Provider + ")"
	}
	if a.Disabled {
		return label + "  disabled"
	}
	name, pct, ok := a.Usage.Binding()
	if !ok {
		return label + "  ?"
	}
	return fmt.Sprintf("%s  %s %d%%", label, name, int(math.Round(pct)))
}

// errorReason is the error as one short line a tray can show.
func errorReason(err error) string {
	if errors.Is(err, client.ErrNoDaemon) {
		return "the daemon is not running"
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return "cannot reach the daemon: " + msg
}
