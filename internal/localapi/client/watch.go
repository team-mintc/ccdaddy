package client

import (
	"context"
	"fmt"
	"time"

	"github.com/team-mintc/ccdaddy/internal/localapi"
)

// Update is one thing Watch reports. Exactly one of View and Err is set.
type Update struct {
	// View is the document as of this update.
	View *View
	// Event is what prompted the read, or nil for the read made on connecting.
	Event *localapi.Event
	// Err is why there is no view: no daemon, a stale discovery file, a
	// refused request, or a stream that ended. Watch keeps trying after it.
	Err error
}

// WatchOptions tunes Watch. The zero value is what a shell wants.
type WatchOptions struct {
	// MinBackoff and MaxBackoff bound the wait between attempts to reach a
	// daemon that is not there. Zero means 1s and 30s.
	MinBackoff, MaxBackoff time.Duration
	// Connect discovers and proves a daemon. Nil means Connect.
	Connect func(context.Context) (*Client, error)
}

const (
	defaultMinBackoff = time.Second
	defaultMaxBackoff = 30 * time.Second
)

// Watch keeps a shell current until ctx ends, and then closes the channel.
//
// Each connection subscribes to /v1/events BEFORE it reads /v1/view, so a
// change that lands between the two is announced on the stream rather than
// lost. Every event is followed by a fresh read of /v1/view -- an event says
// that something happened, the view says what is now true -- and the update
// carries both.
//
// Every attempt starts from Connect, which re-reads api.json: a daemon that
// restarted has a new port and token, and the old ones prove nothing. Failed
// attempts back off exponentially from MinBackoff to MaxBackoff. Only a
// connection that stayed up for MaxBackoff resets the wait: one that produced
// a view and then dropped at once, over and over, is a failing daemon, and
// meeting it every MinBackoff would be a reconnect loop.
func Watch(ctx context.Context, opts WatchOptions) <-chan Update {
	if opts.MinBackoff <= 0 {
		opts.MinBackoff = defaultMinBackoff
	}
	if opts.MaxBackoff < opts.MinBackoff {
		opts.MaxBackoff = max(defaultMaxBackoff, opts.MinBackoff)
	}
	if opts.Connect == nil {
		opts.Connect = Connect
	}
	out := make(chan Update)
	go func() {
		defer close(out)
		w := watcher{opts: opts, out: out, wait: opts.MinBackoff}
		for ctx.Err() == nil {
			if up := w.session(ctx); up >= opts.MaxBackoff {
				w.wait = opts.MinBackoff
			}
			if !w.sleep(ctx) {
				return
			}
		}
	}()
	return out
}

type watcher struct {
	opts WatchOptions
	out  chan<- Update
	wait time.Duration
}

// session is one connection, from discovery to the stream's end. It reports
// how long the connection was up after its first view; zero when it never got
// one.
func (w *watcher) session(ctx context.Context) (up time.Duration) {
	c, err := w.opts.Connect(ctx)
	if err != nil {
		w.emit(ctx, Update{Err: err})
		return 0
	}
	// The stream ends with this session whichever way it ends.
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.Events(sctx)
	if err != nil {
		w.emit(ctx, Update{Err: err})
		return 0
	}
	if !w.read(ctx, c, nil) {
		return 0
	}
	since := time.Now()
	for ev := range stream.C {
		if !w.read(ctx, c, &ev) {
			return time.Since(since)
		}
	}
	if ctx.Err() == nil {
		w.emit(ctx, Update{Err: fmt.Errorf("the daemon's event stream ended: %w", stream.Err())})
	}
	return time.Since(since)
}

// read fetches the view and reports it; false means it could not.
func (w *watcher) read(ctx context.Context, c *Client, ev *localapi.Event) bool {
	v, err := c.View(ctx)
	if err != nil {
		w.emit(ctx, Update{Err: err})
		return false
	}
	return w.emit(ctx, Update{View: &v, Event: ev})
}

func (w *watcher) emit(ctx context.Context, u Update) bool {
	select {
	case w.out <- u:
		return true
	case <-ctx.Done():
		return false
	}
}

// sleep waits out the current backoff and doubles it, up to the cap. False
// means ctx ended first.
func (w *watcher) sleep(ctx context.Context) bool {
	t := time.NewTimer(w.wait)
	defer t.Stop()
	w.wait = min(w.wait*2, w.opts.MaxBackoff)
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
