package tray

import (
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf16"

	"github.com/team-mintc/ccdaddy/internal/localapi"
	"github.com/team-mintc/ccdaddy/internal/localapi/client"
)

// fakeBackend records every model it is shown.
type fakeBackend struct {
	mu     sync.Mutex
	shown  []Model
	clicks chan Action
	done   chan struct{}
	closed bool
	notify chan struct{}
}

func newFake() *fakeBackend {
	return &fakeBackend{clicks: make(chan Action), done: make(chan struct{}), notify: make(chan struct{}, 64)}
}

func (b *fakeBackend) Show(m Model) error {
	b.mu.Lock()
	b.shown = append(b.shown, m)
	b.mu.Unlock()
	b.notify <- struct{}{}
	return nil
}
func (b *fakeBackend) Clicks() <-chan Action { return b.clicks }
func (b *fakeBackend) Done() <-chan struct{} { return b.done }
func (b *fakeBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return nil
}

func (b *fakeBackend) last() Model {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.shown[len(b.shown)-1]
}

// waitShown waits for the next Show.
func (b *fakeBackend) waitShown(t *testing.T) Model {
	t.Helper()
	select {
	case <-b.notify:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was shown")
	}
	return b.last()
}

type runHarness struct {
	backend *fakeBackend
	updates chan client.Update
	opened  chan bool
	result  chan error
	cancel  context.CancelFunc
}

func startRun(t *testing.T, now func() time.Time) *runHarness {
	return startRunWith(t, now, nil)
}

func startRunWith(t *testing.T, now func() time.Time, after func(time.Duration) <-chan time.Time) *runHarness {
	t.Helper()
	h := &runHarness{
		backend: newFake(),
		updates: make(chan client.Update),
		opened:  make(chan bool, 4),
		result:  make(chan error, 1),
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	t.Cleanup(cancel)
	go func() {
		h.result <- Run(ctx, Options{
			Backend: h.backend,
			Updates: h.updates,
			Open:    func(mini bool) error { h.opened <- mini; return nil },
			Logf:    t.Logf,
			Now:     now,
			after:   after,
		})
	}()
	return h
}

func (h *runHarness) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	return nil
}

func TestRunFollowsUpdatesAndClicks(t *testing.T) {
	h := startRun(t, nil)
	if m := h.backend.waitShown(t); m.State != StateError {
		t.Fatalf("before any update: %s, want error", m.State.Name())
	}
	h.updates <- client.Update{View: view(nil)}
	if m := h.backend.waitShown(t); m.State != StateOK {
		t.Fatalf("after a view: %s", m.State.Name())
	}
	h.updates <- client.Update{View: view(nil), Event: &localapi.Event{Kind: localapi.KindSwitch}}
	if m := h.backend.waitShown(t); m.State != StateSwitching {
		t.Fatalf("after a switch: %s", m.State.Name())
	}
	h.updates <- client.Update{Err: client.ErrNoDaemon}
	if m := h.backend.waitShown(t); m.State != StateError {
		t.Fatalf("after losing the daemon: %s", m.State.Name())
	}

	h.backend.clicks <- ActionOpenMini
	h.backend.clicks <- ActionOpen
	// Open runs off the loop, so the two may land in either order.
	if a, b := <-h.opened, <-h.opened; a == b {
		t.Fatalf("opened mini=%v and mini=%v, want one of each", a, b)
	}
	h.backend.clicks <- ActionQuit
	if err := h.wait(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if !h.backend.closed {
		t.Fatal("Run returned without closing the backend")
	}
}

// TestRunDropsTheSwitchIconWhenTheHoldLapses: no further event arrives, and
// the icon must still go back to ok.
func TestRunDropsTheSwitchIconWhenTheHoldLapses(t *testing.T) {
	var mu sync.Mutex
	clock := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	fire := make(chan time.Time)
	asked := make(chan time.Duration, 4)
	after := func(d time.Duration) <-chan time.Time { asked <- d; return fire }
	h := startRunWith(t, now, after)
	h.backend.waitShown(t)
	h.updates <- client.Update{View: view(nil), Event: &localapi.Event{Kind: localapi.KindSwitch}}
	if m := h.backend.waitShown(t); m.State != StateSwitching {
		t.Fatalf("after a switch: %s", m.State.Name())
	}
	if d := <-asked; d != SwitchHold {
		t.Fatalf("the tray waits %v for the hold, want %v", d, SwitchHold)
	}
	mu.Lock()
	clock = clock.Add(SwitchHold)
	mu.Unlock()
	fire <- clock
	if m := h.backend.waitShown(t); m.State != StateOK {
		t.Fatalf("after the hold: %s, want ok", m.State.Name())
	}
}

func TestRunEndsWhenTheBackendStops(t *testing.T) {
	h := startRun(t, nil)
	h.backend.waitShown(t)
	close(h.backend.done)
	if err := h.wait(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
}

func TestNextExpiryIsTheEarliestRunningHold(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		in   Input
		want time.Duration
		ok   bool
	}{
		{"none", Input{}, 0, false},
		{"a switch", Input{LastSwitch: now.Add(-4 * time.Second)}, SwitchHold - 4*time.Second, true},
		{"a lapsed switch and a warn", Input{LastSwitch: now.Add(-time.Hour), LastWarn: now.Add(-time.Minute)}, WarnHold - time.Minute, true},
		{"both running", Input{LastSwitch: now, LastWarn: now}, SwitchHold, true},
	} {
		tt.in.Now = now
		got, ok := nextExpiry(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("%s: nextExpiry = %v %v, want %v %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}

func TestClickQueueNeverBlocksAndIgnoresInformationalRows(t *testing.T) {
	q := make(clickQueue, 1)
	q.send(ActionNone)
	q.send(ActionOpen)
	q.send(ActionQuit) // full: dropped, not blocked
	if got := <-q; got != ActionOpen {
		t.Fatalf("got %v", got)
	}
	select {
	case a := <-q:
		t.Fatalf("an extra click %v", a)
	default:
	}
}

func TestLabelsShowTheAccessKeyCharacterLiterally(t *testing.T) {
	if got := win32MenuLabel("R&D a@b"); got != "R&&D a@b" {
		t.Errorf("win32 %q", got)
	}
	if got := dbusMenuLabel("five_hour"); got != "five__hour" {
		t.Errorf("dbus %q", got)
	}
}

func TestUTF16FixedFitsTheFieldWithoutSplittingASurrogate(t *testing.T) {
	// 3 units of field: 2 for text, 1 for the NUL. The emoji is a surrogate
	// pair and must not be cut in half.
	got := utf16Fixed("a\U0001F600b", 3)
	if string(utf16.Decode(got)) != "a" {
		t.Fatalf("got %q", string(utf16.Decode(got)))
	}
	if got := utf16Fixed("abc", 128); string(utf16.Decode(got)) != "abc" {
		t.Fatalf("short text altered: %q", string(utf16.Decode(got)))
	}
}

// ico builds an .ico container around opaque image payloads. The payloads
// are never decoded; only the directory is under test.
func ico(sizes []int, payloads [][]byte) []byte {
	head := make([]byte, 6+16*len(sizes))
	binary.LittleEndian.PutUint16(head[2:], 1)
	binary.LittleEndian.PutUint16(head[4:], uint16(len(sizes)))
	off := len(head)
	var body []byte
	for i, s := range sizes {
		e := head[6+16*i:]
		e[0], e[1] = byte(s%256), byte(s%256)
		binary.LittleEndian.PutUint32(e[8:], uint32(len(payloads[i])))
		binary.LittleEndian.PutUint32(e[12:], uint32(off+len(body)))
		body = append(body, payloads[i]...)
	}
	return append(head, body...)
}

func TestParseICOAndPickTheSmallestImageThatIsLargeEnough(t *testing.T) {
	b := ico([]int{16, 32, 24, 256}, [][]byte{{1}, {2, 2}, {3, 3, 3}, {4}})
	imgs, err := parseICO(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 4 || imgs[3].width != 256 {
		t.Fatalf("parsed %+v", imgs)
	}
	for _, tt := range []struct{ want, width int }{{16, 16}, {20, 24}, {24, 24}, {33, 256}, {300, 256}} {
		if got := pickICO(imgs, tt.want); got.width != tt.width {
			t.Errorf("pickICO(%d) = %d, want %d", tt.want, got.width, tt.width)
		}
	}
	if got := pickICO(imgs, 20); len(got.data) != 3 || got.data[0] != 3 {
		t.Errorf("the 24px payload was not the one returned: %v", got.data)
	}
}

func TestParseICORefusesWhatIsNotAnICO(t *testing.T) {
	good := ico([]int{16}, [][]byte{{1, 2, 3}})
	truncated := append([]byte(nil), good...)
	binary.LittleEndian.PutUint32(truncated[6+8:], 1000) // size past the end
	for name, b := range map[string][]byte{
		"empty":              nil,
		"a png":              []byte("\x89PNG\r\n\x1a\n...."),
		"no images":          {0, 0, 1, 0, 0, 0},
		"image past the end": truncated,
	} {
		if _, err := parseICO(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := parseICO(good); err != nil {
		t.Errorf("good: %v", err)
	}
	if _, err := loadICOs(fstest.MapFS{}); err == nil {
		t.Error("loadICOs with no files succeeded")
	}
}
