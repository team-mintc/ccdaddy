package localapi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// viewFresh is how long a computed view is reused while no new status document
// has been published. The generation is what makes a view stale in the
// ordinary case; this bound covers what the daemon never publishes about -- an
// account added from a terminal before the daemon's next document, a notice
// that depends on the keychain -- and the countdowns, which are worded at the
// moment of computation.
const viewFresh = 5 * time.Second

// viewIncompleteFresh is how long a view marked Incomplete -- computed past a
// read that failed, on a locked keychain -- is reused instead of viewFresh.
//
// Such a view costs what a complete one does not: each of its two keychain
// reads waits out its own five-second bound, so a computation takes about
// ten seconds and spawns `security` twice, and a request that has to
// compute one waits that long for an answer the last one already gave.
// Concurrent requests share one computation regardless; this is about the
// ones that come one after another. An open desktop screen re-reads every
// 30s on its own (REFRESH_MS in webui's app.js), so a TTL at or under 30s
// would recompute at every such read, and one of 60s or more would let two
// of them pass. 45s sits between: it serves every other read from the cache
// whether the computation takes ten seconds or none, and answers the trays,
// windows and widget asking in between at once. Absent publishes, a locked
// keychain then costs at most one ten-second probe per 45s however many
// clients ask. An unlocked keychain shows at the first read after the TTL
// -- on an open screen, at most 75s after the probe that last saw it
// locked -- and at once when the daemon publishes, since a view from an
// earlier generation is never served for a newer one. Countdowns in it may
// be that much older than viewFresh allows; it already says it cannot tell
// the main thing.
const viewIncompleteFresh = 45 * time.Second

// fresh is how long v may be reused for the generation it was computed for.
func fresh(v View) time.Duration {
	if v.Incomplete {
		return viewIncompleteFresh
	}
	return viewFresh
}

// viewTimeout bounds one computation, from the moment it starts. It reads
// local files and the keychain; one that takes this long is stuck, and its
// waiters are better told so.
const viewTimeout = 20 * time.Second

// errViewCancelled is what a waiter gets when its own request ended first, or
// when the server is shutting down.
var errViewCancelled = errors.New("the request was cancelled before the view was computed")

// viewWaitLimit bounds one waiter, whatever the computation does. viewTimeout
// bounds a computation only if it honours its context; this is the bound that
// does not depend on that.
const viewWaitLimit = viewTimeout + 5*time.Second

// errViewStuck is what a waiter gets after viewWaitLimit.
var errViewStuck = errors.New("the view computation did not finish in time")

// viewCache shares one /v1/view computation across every client asking at
// once.
//
// A tray, a window and a widget all re-read the view on the same event, and
// each computation reads the account store, the usage cache and, on macOS,
// the keychain twice. So:
//
//   - requests that arrive while a computation for the current generation is
//     in flight wait for it instead of starting their own;
//   - a computed view is served again until the daemon publishes a new status
//     document (Published bumps the generation) or viewFresh passes -- or,
//     for a view marked Incomplete, viewIncompleteFresh;
//   - a failure is shared with the requests that waited on it, and never
//     cached: the next request after it tries again.
//
// There is at most ONE computation running and at most one queued behind it.
// A request for a newer generation that arrives mid-computation joins the
// queued flight (and moves it to the newest generation) rather than starting
// a computation of its own, so a slow read under a stream of publishes costs
// two flights, never one goroutine per publish.
//
// The computation runs on the server's lifetime context, not on any one
// request's, so the first client giving up does not fail the others who are
// waiting on the same answer.
type viewCache struct {
	compute func(context.Context) (View, error)
	now     func() time.Time

	mu      sync.Mutex
	gen     uint64
	last    *viewResult
	running *viewFlight // being computed
	queued  *viewFlight // to compute once running returns
	closed  bool

	// workers counts computation goroutines, so Serve can wait for them: a
	// computation is no request's, and http.Server.Shutdown does not see it.
	workers sync.WaitGroup
}

type viewResult struct {
	gen  uint64
	at   time.Time
	view View
	err  error
}

type viewFlight struct {
	gen     uint64
	done    chan struct{}
	waiters int // for tests: how many requests joined this flight
	res     viewResult
}

func newFlight(gen uint64) *viewFlight {
	return &viewFlight{gen: gen, done: make(chan struct{})}
}

// bump records that the daemon published a new status document.
func (c *viewCache) bump() {
	c.mu.Lock()
	c.gen++
	c.mu.Unlock()
}

// get returns the current view, computing it at most once for any number of
// concurrent callers. life bounds the computation; ctx bounds only this
// caller's wait.
func (c *viewCache) get(ctx, life context.Context) (View, error) {
	c.mu.Lock()
	// After close nothing new starts: a worker added now could race close's
	// wait for the workers, and would run on a dead context anyway.
	if c.closed {
		c.mu.Unlock()
		return View{}, errViewCancelled
	}
	if l := c.last; l != nil && l.gen == c.gen && c.now().Sub(l.at) < fresh(l.view) {
		c.mu.Unlock()
		return l.view, nil
	}
	var f *viewFlight
	switch {
	case c.running != nil && c.running.gen == c.gen:
		f = c.running
	case c.running == nil:
		f = newFlight(c.gen)
		c.running = f
		c.workers.Add(1)
		go c.work(life)
	default:
		// Something older is being computed: queue behind it, sharing the one
		// queued flight. Its waiters asked for "the view now", and a newer
		// generation answers them better.
		if c.queued == nil {
			c.queued = newFlight(c.gen)
		}
		c.queued.gen = c.gen
		f = c.queued
	}
	f.waiters++
	c.mu.Unlock()

	limit := time.NewTimer(viewWaitLimit)
	defer limit.Stop()
	select {
	case <-f.done:
	case <-ctx.Done():
	case <-limit.C:
		return View{}, errViewStuck
	}
	// Checked after the wait as well as by it: a request that ended while the
	// answer was arriving is answered as cancelled, not with a view it can no
	// longer use, and the order does not depend on which channel select chose.
	if ctx.Err() != nil {
		return View{}, errViewCancelled
	}
	return f.res.view, f.res.err
}

// work computes the running flight, then the queued one if there is one, until
// nothing is left.
func (c *viewCache) work(life context.Context) {
	defer c.workers.Done()
	c.mu.Lock()
	f := c.running
	for f != nil {
		gen := f.gen
		c.mu.Unlock()
		view, err := c.computeOnce(life)
		c.mu.Lock()
		f.res = viewResult{gen: gen, at: c.now(), view: view, err: err}
		if err == nil && (c.last == nil || gen >= c.last.gen) {
			res := f.res
			c.last = &res
		}
		// After f.res is written: the close is what publishes it to the
		// waiters.
		close(f.done)
		f, c.queued = c.queued, nil
		c.running = f
	}
	c.mu.Unlock()
}

// computeOnce runs the computation and turns a panic into an error. On a
// request's goroutine net/http would have caught that panic and dropped one
// connection; on this goroutine nothing would, and the daemon -- the engine
// that rotates accounts -- would die over a dashboard.
func (c *viewCache) computeOnce(life context.Context) (v View, err error) {
	ctx, cancel := context.WithTimeout(life, viewTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			v, err = View{}, fmt.Errorf("computing the view panicked: %v", p)
		}
	}()
	return c.compute(ctx)
}

// close refuses new computations, then waits until every running one has
// returned, or until ctx ends. Refusing first, under mu, is what makes the
// wait sound: no worker can be added once it has begun.
func (c *viewCache) close(ctx context.Context) {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { c.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
