package client

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/team-mintc/ccdaddy/internal/localapi"
	"github.com/team-mintc/ccdaddy/internal/store"
)

// StatusSchemaVersion is the version of `ccdad status --json`'s document that
// this decoder reads. /v1/view nests that document, and it carries its own
// version beside the envelope's.
const StatusSchemaVersion = 1

// View is the /v1/view envelope, decoded.
type View struct {
	SchemaVersion int      `json:"schemaVersion"`
	Status        Status   `json:"status"`
	Notices       []string `json:"notices"`
}

// Status is the part of `ccdad status --json`'s document a desktop shell
// reads. Fields this type does not name are ignored, so the document may grow
// without breaking a shell; a field it does name and the producer renames is
// caught by the contract test in internal/cli, which decodes the producer's
// real output with this type.
type Status struct {
	SchemaVersion int       `json:"schemaVersion"`
	Daemon        Daemon    `json:"daemon"`
	Accounts      []Account `json:"accounts"`
	Strategy      string    `json:"strategy"`
	// ActiveUUID is Claude Code's live account; absent when none is
	// attributable.
	ActiveUUID string `json:"activeUuid,omitempty"`
	// LiveUnreadable is why ActiveUUID is absent when Claude Code's login
	// store could not be read: the live account is unknown, not none.
	LiveUnreadable string `json:"liveUnreadable,omitempty"`
	// CodexServingUUID is the account the Codex lane serves next.
	CodexServingUUID string `json:"codexServingUuid,omitempty"`
	// Mode is the ranking mode; absent when no ranking ran.
	Mode  string `json:"mode,omitempty"`
	Hover bool   `json:"hover,omitempty"`
}

// Daemon is the daemon half of the status document.
type Daemon struct {
	// State is "running", "stopped" or "unknown".
	State string `json:"state"`
	// Error is why the daemon's state could not be determined.
	Error       string    `json:"error,omitempty"`
	PID         int       `json:"pid,omitempty"`
	GeneratedAt time.Time `json:"generatedAt,omitempty"`
	Stopped     bool      `json:"stopped,omitempty"`
}

// DaemonRunning is Daemon.State for a daemon that is up.
const DaemonRunning = "running"

// Account is one row of the status document.
type Account struct {
	UUID     string `json:"uuid"`
	Idx      int    `json:"idx"`
	Ref      string `json:"ref"`
	Email    string `json:"email"`
	Alias    string `json:"alias,omitempty"`
	Kind     string `json:"kind"`
	Provider string `json:"provider"`
	Tier     string `json:"tier,omitempty"`
	Active   bool   `json:"active"`
	Disabled bool   `json:"disabled,omitempty"`
	Primary  bool   `json:"primary,omitempty"`
	// Usage is absent when the account has no reading; an account that could
	// not be read is not one at 0%.
	Usage *Usage `json:"usage,omitempty"`
	// Engine is absent when the daemon published nothing about the account.
	Engine *Engine `json:"engine,omitempty"`
}

// Label is the name every other surface prints for the account: the alias,
// else the email, else the uuid's prefix. It is store.Account.Label, asked of
// the same three fields, so a shell and the terminal cannot name one account
// two ways.
func (a Account) Label() string {
	return store.Account{UUID: a.UUID, Email: a.Email, Alias: a.Alias}.Label()
}

// Usage is the quota half of a row.
type Usage struct {
	FetchedAt time.Time `json:"fetchedAt"`
	// HeadroomPct, Slack, WindowThreshold and BindingWindow are present
	// together, when the headroom is known.
	HeadroomPct     *float64          `json:"headroomPct,omitempty"`
	Slack           *float64          `json:"slack,omitempty"`
	WindowThreshold *float64          `json:"windowThreshold,omitempty"`
	BindingWindow   string            `json:"bindingWindow,omitempty"`
	Windows         map[string]Window `json:"windows,omitempty"`
}

// Window is one rate-limit window of a reading.
type Window struct {
	UtilizationPct *float64   `json:"utilizationPct,omitempty"`
	ResetsAt       *time.Time `json:"resetsAt,omitempty"`
}

// Binding is the binding window's name and utilization, when both are known.
// The utilization is the window's own reading, which is what the terminal's
// WINDOW column prints beside the same name.
func (u *Usage) Binding() (name string, pct float64, ok bool) {
	if u == nil || u.BindingWindow == "" {
		return "", 0, false
	}
	w, found := u.Windows[u.BindingWindow]
	if !found || w.UtilizationPct == nil {
		return "", 0, false
	}
	return u.BindingWindow, *w.UtilizationPct, true
}

// Engine is what the daemon published about an account.
type Engine struct {
	// State is a daemon.AccountState spelling: "active", "exhausted",
	// "needs-relogin", ...
	State         string `json:"state,omitempty"`
	LastPollError string `json:"lastPollError,omitempty"`
}

// DecodeView decodes a /v1/view body and checks both schema versions.
func DecodeView(body []byte) (View, error) {
	var v View
	if err := json.Unmarshal(body, &v); err != nil {
		return View{}, fmt.Errorf("/v1/view: not a view document: %w", err)
	}
	if v.SchemaVersion != localapi.SchemaVersion {
		return View{}, fmt.Errorf("/v1/view: schema version %d, this build reads %d", v.SchemaVersion, localapi.SchemaVersion)
	}
	if v.Status.SchemaVersion != StatusSchemaVersion {
		return View{}, fmt.Errorf("/v1/view: status schema version %d, this build reads %d", v.Status.SchemaVersion, StatusSchemaVersion)
	}
	return v, nil
}
