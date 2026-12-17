package localapi

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
)

// open is how many stream slots are held.
func (h *hub) open() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots
}

func kinds(evs []Event) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.Kind+":"+e.Provider)
	}
	return out
}

// TestTheTrackerTurnsPublishedDocumentsIntoEvents runs sequences of
// documents, as the daemon publishes them, through one tracker each.
func TestTheTrackerTurnsPublishedDocumentsIntoEvents(t *testing.T) {
	start := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	before := start.Add(-time.Hour) // a switch the previous daemon made
	t1, t2 := start.Add(time.Minute), start.Add(2*time.Minute)
	doc := func(mut func(*daemon.Status)) daemon.Status {
		s := daemon.Status{StartedAt: start}
		if mut != nil {
			mut(&s)
		}
		return s
	}
	for _, tt := range []struct {
		name string
		docs []daemon.Status
		want [][]string
	}{
		{"a restart: the first pass restores the last switch from disk",
			[]daemon.Status{doc(nil), doc(func(s *daemon.Status) { s.LastSwitchAt = before })},
			[][]string{{"tick:"}, {"tick:"}}},
		{"a switch this daemon made, announced once",
			[]daemon.Status{doc(nil), doc(func(s *daemon.Status) { s.LastSwitchAt = t1; s.LastSwitchTo = "b" }),
				doc(func(s *daemon.Status) { s.LastSwitchAt = t1; s.ActiveUUID = "b" })},
			[][]string{{"tick:"}, {"tick:", "switch:claude"}, {"tick:"}}},
		{"a switch field that went blank and came back is not a second switch",
			[]daemon.Status{doc(func(s *daemon.Status) { s.LastSwitchAt = t1 }), doc(nil), doc(func(s *daemon.Status) { s.LastSwitchAt = t1 })},
			[][]string{{"tick:", "switch:claude"}, {"tick:"}, {"tick:"}}},
		{"two switches",
			[]daemon.Status{doc(func(s *daemon.Status) { s.LastSwitchAt = t1 }), doc(func(s *daemon.Status) { s.LastSwitchAt = t2 })},
			[][]string{{"tick:", "switch:claude"}, {"tick:", "switch:claude"}}},
		{"codex lane",
			[]daemon.Status{doc(func(s *daemon.Status) { s.CodexLastSwitchAt = before }), doc(func(s *daemon.Status) { s.CodexLastSwitchAt = t1 })},
			[][]string{{"tick:"}, {"tick:", "switch:codex"}}},
		{"failures warn when they start, not on every failing tick, and again after recovering",
			[]daemon.Status{doc(func(s *daemon.Status) { s.TickFailures = 1 }), doc(func(s *daemon.Status) { s.TickFailures = 2 }),
				doc(nil), doc(func(s *daemon.Status) { s.TickFailures = 1 })},
			[][]string{{"tick:", "warn:"}, {"tick:"}, {"tick:"}, {"tick:", "warn:"}}},
		{"stopped says nothing",
			[]daemon.Status{doc(func(s *daemon.Status) { s.Stopped = true; s.LastSwitchAt = t1; s.TickFailures = 1 })},
			[][]string{{}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var tr tracker
			for i, d := range tt.docs {
				got := kinds(tr.next(d))
				if !reflect.DeepEqual(got, tt.want[i]) {
					t.Fatalf("document %d: %v, want %v", i, got, tt.want[i])
				}
			}
		})
	}
}

func TestAWarnCarriesTheTickError(t *testing.T) {
	var tr tracker
	evs := tr.next(daemon.Status{TickFailures: 1, LastTickError: errors.New("store locked").Error()})
	if len(evs) != 2 || evs[1].Detail != "store locked" {
		t.Fatalf("next = %+v", evs)
	}
}

func TestAFrameIsOneServerSentEvent(t *testing.T) {
	f := string(Event{Kind: KindTick, At: time.Unix(0, 0).UTC()}.frame())
	if !strings.HasPrefix(f, "event: tick\ndata: {") || !strings.HasSuffix(f, "}\n\n") || strings.Count(f, "\n") != 3 {
		t.Fatalf("frame = %q", f)
	}
	if !strings.Contains(f, `"schemaVersion":1`) {
		t.Fatalf("frame carries no schema version: %q", f)
	}
}

// A stream that stops reading is dropped from delivery rather than allowed to
// block the daemon's publish, and its channel is closed exactly once. Its
// slot is held until its handler releases it, so a stuck handler still counts
// against the cap.
func TestASlowStreamIsDroppedAndNeverBlocksThePublisher(t *testing.T) {
	var h hub
	ch, ok := h.subscribe(1)
	if !ok {
		t.Fatal("subscribe refused")
	}
	if _, ok := h.subscribe(1); ok {
		t.Fatal("a second stream was admitted past the cap")
	}
	done := make(chan struct{})
	go func() {
		for i := 0; i < subscriberBuffer+5; i++ {
			h.publish(Event{Kind: KindTick})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publish blocked on a stream nobody reads")
	}
	n := 0
	for range ch {
		n++
	}
	if n != subscriberBuffer {
		t.Fatalf("drained %d buffered events, want %d", n, subscriberBuffer)
	}
	if _, ok := h.subscribe(1); ok {
		t.Fatal("a dropped stream's slot was reused before its handler released it")
	}
	h.release(ch) // already closed by the drop: must not panic
	again, ok := h.subscribe(1)
	if !ok {
		t.Fatal("the released slot was not given back")
	}
	h.close()
	if _, open := <-again; open {
		t.Fatal("close left a stream open")
	}
	h.release(again)
	if _, ok := h.subscribe(1); ok {
		t.Fatal("a closed hub admitted a stream")
	}
	if h.open() != 0 {
		t.Fatalf("%d slots held after every handler released", h.open())
	}
}
