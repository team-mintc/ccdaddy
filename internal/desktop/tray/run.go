package tray

import (
	"context"
	"errors"
	"time"

	"github.com/team-mintc/ccdaddy/internal/localapi"
	"github.com/team-mintc/ccdaddy/internal/localapi/client"
)

// ErrUnsupported is NewBackend's answer on a platform with no tray here.
var ErrUnsupported = errors.New("no tray backend on this platform")

// ErrNoHost is the Linux backend's answer when the session bus has no
// StatusNotifierItem host: nothing would draw the icon. Stock GNOME is the
// common case; the AppIndicator extension provides one.
var ErrNoHost = errors.New("no StatusNotifierItem host on the session bus (org.kde.StatusNotifierWatcher has no owner)")

// Backend draws a Model and reports clicks. Show and Close are called from
// Run's goroutine only; a backend that needs a thread of its own (Windows'
// message loop) hands the model over itself.
type Backend interface {
	// Show replaces what the tray shows.
	Show(Model) error
	// Clicks delivers the action of every clicked item that has one.
	Clicks() <-chan Action
	// Done is closed when the backend stopped on its own: the icon is gone
	// and the tray should exit.
	Done() <-chan struct{}
	// Close removes the icon and releases everything the backend holds.
	Close() error
}

// Options is what Run needs. Every field is required except Now.
type Options struct {
	Backend Backend
	// Updates is client.Watch's channel, or a test's.
	Updates <-chan client.Update
	// Open opens the dashboard window; mini asks for the compact one. It runs
	// on a goroutine of its own.
	Open func(mini bool) error
	// Logf reports what failed without stopping the tray. It may be called
	// from more than one goroutine.
	Logf func(format string, a ...any)
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// after is the timer a lapsing hold waits on; nil means time.After. A
	// test replaces it so it need not sleep through SwitchHold.
	after func(time.Duration) <-chan time.Time
}

// Run shows the tray until the user picks Quit, the backend stops, or ctx
// ends. It closes the backend before it returns.
func Run(ctx context.Context, o Options) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.after == nil {
		o.after = time.After
	}
	defer o.Backend.Close()

	var in Input
	// expire re-renders when a hold lapses, so "switching" does not stay up
	// until the next event happens to arrive.
	var expire <-chan time.Time
	show := func() {
		in.Now = o.Now()
		if err := o.Backend.Show(Build(in)); err != nil {
			o.Logf("tray: %v", err)
		}
		expire = nil
		if d, ok := nextExpiry(in); ok {
			expire = o.after(d)
		}
	}
	show()

	updates := o.Updates
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-o.Backend.Done():
			o.Logf("tray: the icon was removed (the tray host or the session went away); exiting")
			return nil
		case <-expire:
			show()
		case u, ok := <-updates:
			if !ok {
				// The watcher stopped, which only happens when ctx ended.
				updates = nil
				continue
			}
			apply(&in, u, o.Now())
			show()
		case a := <-o.Backend.Clicks():
			switch a {
			case ActionQuit:
				return nil
			case ActionOpen, ActionOpenMini:
				// Off the loop: Open may wait to see whether the window
				// failed at once, and the icon must keep following meanwhile.
				go func(mini bool) {
					if err := o.Open(mini); err != nil {
						o.Logf("tray: opening the dashboard: %v", err)
					}
				}(a == ActionOpenMini)
			}
		}
	}
}

// apply folds one update into the input.
func apply(in *Input, u client.Update, now time.Time) {
	if u.Err != nil {
		in.View, in.Err = nil, u.Err
		return
	}
	in.View, in.Err = u.View, nil
	if u.Event == nil {
		return
	}
	switch u.Event.Kind {
	case localapi.KindSwitch:
		in.LastSwitch = now
	case localapi.KindWarn:
		in.LastWarn, in.WarnDetail = now, u.Event.Detail
	}
}

// nextExpiry is how long until the earliest hold still running lapses.
func nextExpiry(in Input) (time.Duration, bool) {
	var best time.Duration
	found := false
	for _, h := range []struct {
		at   time.Time
		hold time.Duration
	}{{in.LastSwitch, SwitchHold}, {in.LastWarn, WarnHold}} {
		if h.at.IsZero() {
			continue
		}
		left := h.at.Add(h.hold).Sub(in.Now)
		if left <= 0 {
			continue
		}
		if !found || left < best {
			best, found = left, true
		}
	}
	return best, found
}

// clickQueue is how a backend reports clicks. send never blocks the
// toolkit's thread: a tray whose loop is busy loses a click, which the user
// repeats, rather than freezing the menu.
type clickQueue chan Action

func newClickQueue() clickQueue { return make(clickQueue, 4) }

func (q clickQueue) send(a Action) {
	if a == ActionNone {
		return
	}
	select {
	case q <- a:
	default:
	}
}
