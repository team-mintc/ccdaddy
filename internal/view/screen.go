package view

import (
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/usage"
)

// Screen is the dashboard as a document: every line and cell the terminal
// dashboard draws, already worded, for a surface that is not a terminal.
//
// It exists so that a desktop screen draws the SAME sentences and cells the
// terminal does without deriving any of them. Every field is filled by the
// function the terminal dashboard calls for the same thing -- SummaryLines,
// HoverLines, TrailerLines, ListCell, WindowCell -- so the two surfaces differ
// in layout and never in what they say. A surface that needed a figure this
// document does not carry adds it here, from the one function that owns it,
// rather than recomputing it from the status document beside it.
//
// The only raw values are the ones a picture needs and a sentence cannot
// carry: a window's utilization as a number, to size a bar by.
type Screen struct {
	// Daemon is the liveness line, "Daemon:  running  pid 1  up 3h02m".
	Daemon string `json:"daemon"`
	// Summary is the labelled block above the table: who is live on each
	// lane, the strategy, the mode in force.
	Summary []SummaryLine `json:"summary"`
	// Sections are Claude then Codex, both always present; see Sections.
	Sections []ScreenSection `json:"sections"`
	// Hover is the hover block, empty when hover is off.
	Hover []string `json:"hover"`
	// Notes are the other lines under the table: the unranked-window note and
	// one credit line per credit-metered seat.
	Notes []string `json:"notes"`
	// Legends map each section's column headers back to the wire's window
	// names, one per section that has windows.
	Legends []string `json:"legends"`
	// LiveUnreadable is LiveUnreadableLine when Claude Code's login store
	// could not be read, and absent otherwise: no row is live then because
	// nobody could tell which one is, and a surface that has a sentence for
	// "no account is live" must say this one instead.
	LiveUnreadable string `json:"liveUnreadable,omitempty"`
}

// ScreenSection is one provider's half of the table.
type ScreenSection struct {
	Provider string         `json:"provider"`
	Header   string         `json:"header"`
	Columns  []ScreenColumn `json:"columns"`
	Rows     []ScreenRow    `json:"rows"`
}

// ScreenColumn is one quota window this section draws.
type ScreenColumn struct {
	Name   string `json:"name"`
	Header string `json:"header"`
	Ranked bool   `json:"ranked"`
}

// ScreenRow is one account, as the dashboard's cells word it.
type ScreenRow struct {
	UUID string `json:"uuid"`
	// Ref is the handle the next command takes, "c1".
	Ref   string `json:"ref"`
	Label string `json:"label"`
	Type  string `json:"type"`
	// Live is Claude Code's live login; Serving is the account the Codex
	// proxy serves new threads from. At most one of each per fleet.
	Live    bool `json:"live"`
	Serving bool `json:"serving"`
	// State is the engine's raw state key, for a surface to colour by; Status
	// is the word the STATE column prints.
	State  string `json:"state"`
	Status string `json:"status"`
	// Tone is the emphasis the STATE column is painted with (StateRole), as a
	// theme role's name.
	Tone string `json:"tone"`
	Auto string `json:"auto"`
	Age  string `json:"age"`
	// Flags are the parenthesised flags `ccdad status` prints after the age:
	// primary, disabled, another machine.
	Flags   string         `json:"flags,omitempty"`
	Windows []ScreenWindow `json:"windows"`
}

// ScreenWindow is one quota cell and its countdown.
type ScreenWindow struct {
	Name   string `json:"name"`
	Header string `json:"header"`
	// Cell is what the terminal prints: "87%", "-" (no such window) or "?"
	// (unreadable).
	Cell string `json:"cell"`
	// Pct is the utilization behind Cell, present only when Cell is a
	// percentage.
	Pct *float64 `json:"pct,omitempty"`
	// Tone is the emphasis the cell is painted with: the utilization band
	// (theme.UtilizationRole) when there is a percentage, muted when there is
	// none -- the terminal dashboard's colouring, by name.
	Tone string `json:"tone"`
	// Threshold is the line the engine hands an account off at on this
	// window, the number a cell is coloured against.
	Threshold float64 `json:"threshold"`
	// Reset is the countdown to this window's rollover, worded as the
	// terminal's reset column words it, at Snapshot.Now.
	Reset string `json:"reset"`
	// Binding marks the window the account's headroom is reported on
	// (Row.ReportedName), the one a compact surface must not leave out.
	Binding bool `json:"binding,omitempty"`
}

// Screen builds the document from the snapshot. now is the snapshot's own.
func (s Snapshot) Screen() Screen {
	out := Screen{
		Daemon:   DaemonLine(s.Report, s.Now),
		Summary:  s.SummaryLines(),
		Sections: []ScreenSection{},
		Hover:    nonNil(s.HoverLines()),
		Notes:    nonNil(TrailerLines(s.Rows, ColumnsOf(s.Rows), nil)),
		Legends:  []string{},
	}
	if s.LiveUnreadable != nil {
		out.LiveUnreadable = LiveUnreadableLine(s.LiveUnreadable)
	}
	state := ListColumn{Kind: ColumnState}
	for _, sec := range Sections(s.Rows) {
		cols := sec.Columns()
		ss := ScreenSection{
			Provider: sec.Provider.String(),
			Header:   sec.Header,
			Columns:  []ScreenColumn{},
			Rows:     []ScreenRow{},
		}
		for _, w := range cols.Windows {
			ss.Columns = append(ss.Columns, ScreenColumn{Name: string(w.Name), Header: w.Header, Ranked: w.Ranked})
		}
		for _, line := range sec.Rows {
			r := line.Row
			row := ScreenRow{
				UUID:    r.Account.UUID,
				Ref:     r.Account.Ref(),
				Label:   r.ListLabel(),
				Type:    r.TypeLabel(),
				Live:    r.Active,
				Serving: r.Serving,
				State:   string(r.Engine.State),
				Status:  r.ListCell(state, cols, s.Now),
				Tone:    StateRole(r.Engine.State).Name(),
				Auto:    r.AutoLabel(),
				Age:     r.AgeLabel(s.Now),
				Flags:   strings.Join(r.Flags(), ", "),
				Windows: []ScreenWindow{},
			}
			for _, w := range cols.Windows {
				row.Windows = append(row.Windows, screenWindow(r, w, s.Now))
			}
			ss.Rows = append(ss.Rows, row)
		}
		if legend := SectionLegend(sec.Header, cols); legend != "" {
			out.Legends = append(out.Legends, legend)
		}
		out.Sections = append(out.Sections, ss)
	}
	return out
}

func screenWindow(r Row, w WindowColumn, now time.Time) ScreenWindow {
	sw := ScreenWindow{
		Name:      string(w.Name),
		Header:    w.Header,
		Cell:      r.WindowCell(w.Name),
		Tone:      r.WindowRole(w.Name).Name(),
		Threshold: r.WindowThreshold(w.Name),
		Reset:     r.ResetCell(ResetColumn{Header: w.Header, Windows: []usage.WindowName{w.Name}}, now),
	}
	sw.Binding = r.Headroom.Known && r.ReportedName() == w.Name
	if pct, st := r.WindowPct(w.Name); st == WindowRead {
		sw.Pct = &pct
	}
	return sw
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
