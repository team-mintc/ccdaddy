package localapi

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
)

// The event kinds /v1/events pushes. An event says THAT something happened;
// what the state now is, is what /v1/view answers, and a client re-reads it.
const (
	// KindTick is a status document the daemon wrote. The daemon rewrites
	// status.json only when something in it moved (or the file went missing),
	// so this is "the view may have changed", not a once-a-second pulse. A
	// change made outside the daemon -- `ccdad config set`, an account added
	// -- is announced when the daemon's next document reflects it, if it does.
	KindTick = "tick"
	// KindSwitch is a switch the engine made: Claude Code's live login, or the
	// account the Codex proxy serves next.
	KindSwitch = "switch"
	// KindWarn is the daemon's tick loop starting to fail.
	KindWarn = "warn"
)

// Providers a switch event names.
const (
	ProviderClaude = "claude"
	ProviderCodex  = "codex"
)

// Event is one pushed event.
type Event struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	// Provider and To are a switch's lane and the uuid it switched to.
	Provider string `json:"provider,omitempty"`
	To       string `json:"to,omitempty"`
	// Detail is a warning's text.
	Detail string `json:"detail,omitempty"`
}

// frame is the event as one server-sent-events message.
func (e Event) frame() []byte {
	payload := struct {
		SchemaVersion int `json:"schemaVersion"`
		Event
	}{SchemaVersion, e}
	data, err := json.Marshal(payload)
	if err != nil {
		// Every field is a string or a time; this cannot fail. A frame that
		// says nothing is still a frame a client can count.
		data = []byte(`{}`)
	}
	out := make([]byte, 0, len(data)+len(e.Kind)+16)
	out = append(out, "event: "...)
	out = append(out, e.Kind...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	out = append(out, "\n\n"...)
	return out
}

// tracker turns the daemon's published status documents into events. It is a
// plain value with no I/O, so every rule is a table test over a sequence of
// documents.
type tracker struct {
	// claude and codex are the last switch time each lane announced.
	claude, codex time.Time
	// failing is whether the last document reported failing ticks.
	failing bool
}

// next is the events one more published document yields.
//
// A switch is announced when its time is after the daemon started and after
// the last one announced on its lane. Both halves matter. The engine restores
// the previous daemon's last switch from disk on its first pass, so a
// document after a restart carries a switch time this daemon never made; and
// a document whose switch field went blank and came back must not announce
// the same switch twice. The comparisons are strict, so a wall clock stepped
// backwards (NTP) delays an announcement until it passes the old time again;
// the alternative, comparing loosely, would announce a switch whose stored
// time lost precision twice. A document marked stopped yields nothing: the stream
// ends with the daemon.
func (t *tracker) next(cur daemon.Status) []Event {
	if cur.Stopped {
		return nil
	}
	events := []Event{{Kind: KindTick, At: cur.GeneratedAt}}
	if announce(&t.claude, cur.LastSwitchAt, cur.StartedAt) {
		events = append(events, Event{Kind: KindSwitch, At: cur.LastSwitchAt, Provider: ProviderClaude, To: cur.LastSwitchTo})
	}
	if announce(&t.codex, cur.CodexLastSwitchAt, cur.StartedAt) {
		events = append(events, Event{Kind: KindSwitch, At: cur.CodexLastSwitchAt, Provider: ProviderCodex, To: cur.CodexLastSwitchTo})
	}
	failing := cur.TickFailures > 0
	if failing && !t.failing {
		events = append(events, Event{Kind: KindWarn, At: cur.GeneratedAt, Detail: cur.LastTickError})
	}
	t.failing = failing
	return events
}

// announce reports whether a lane's switch time is news, and records it.
func announce(last *time.Time, at, started time.Time) bool {
	if at.IsZero() || !at.After(started) || !at.After(*last) {
		return false
	}
	*last = at
	return true
}

// hub fans events out to the open streams.
//
// Delivery and slots are separate on purpose. A stream that falls behind is
// taken off delivery at once, but its handler may still be blocked in a write
// for up to its deadline, and its connection is open until then; so the slot
// it holds is given back only when the handler returns, through release.
type hub struct {
	mu     sync.Mutex
	subs   map[chan Event]struct{}
	slots  int
	closed bool
}

// subscribe opens a stream, or refuses when max slots are held or the hub is
// closed. Every successful subscribe must be paired with release.
func (h *hub) subscribe(max int) (chan Event, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.slots >= max {
		return nil, false
	}
	if h.subs == nil {
		h.subs = map[chan Event]struct{}{}
	}
	ch := make(chan Event, subscriberBuffer)
	h.subs[ch] = struct{}{}
	h.slots++
	return ch, true
}

// release gives the slot back, and closes the stream if the hub has not
// already. Closing it twice would panic.
func (h *hub) release(ch chan Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.slots--
	h.drop(ch)
}

// drop takes a stream off delivery and closes it. The caller holds mu.
func (h *hub) drop(ch chan Event) {
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

// publish never blocks the daemon. A stream whose buffer is full is dropped:
// its handler sees the channel close and returns, and the client reconnects.
func (h *hub) publish(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
			h.drop(ch)
		}
	}
}

// close ends every stream and refuses new ones.
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		h.drop(ch)
	}
}
