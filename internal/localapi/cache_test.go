package localapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
)

// countingView is a View that blocks until released and counts how often it
// was computed.
type countingView struct {
	calls   atomic.Int32
	release chan struct{}
	fail    atomic.Bool
}

func (v *countingView) view(ctx context.Context) (View, error) {
	v.calls.Add(1)
	if v.release != nil {
		select {
		case <-v.release:
		case <-ctx.Done():
			return View{}, ctx.Err()
		}
	}
	if v.fail.Load() {
		return View{}, errors.New("the store is locked")
	}
	return fixedView(ctx)
}

func waitForWaiters(t *testing.T, s *Server, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.views.mu.Lock()
		got := 0
		for _, f := range []*viewFlight{s.views.running, s.views.queued} {
			if f != nil {
				got += f.waiters
			}
		}
		s.views.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d requests have joined a computation, want %d", got, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// getView asks for /v1/view with the token and sends the status code to out.
func getView(s *Server, out chan<- int) {
	req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		out <- 0
		return
	}
	resp.Body.Close()
	out <- resp.StatusCode
}

// TestConcurrentViewsShareOneComputation: N clients asking at once cause one
// computation, and all N get its answer.
func TestConcurrentViewsShareOneComputation(t *testing.T) {
	isolate(t)
	cv := &countingView{release: make(chan struct{})}
	s, _ := running(t, Config{View: cv.view})
	const n = 8
	var wg sync.WaitGroup
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
			req.Header.Set("Authorization", "Bearer "+s.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				codes <- 0
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	waitForWaiters(t, s, n)
	close(cv.release)
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusOK {
			t.Errorf("a waiting request got %d, want 200", c)
		}
	}
	if got := cv.calls.Load(); got != 1 {
		t.Fatalf("%d concurrent requests caused %d computations, want 1", n, got)
	}
}

// TestAViewIsReusedUntilTheDaemonPublishes: a computed view is served again
// for the same generation, recomputed after Published, and recomputed once
// viewFresh passes even without one. A failure is never served twice.
func TestAViewIsReusedUntilTheDaemonPublishes(t *testing.T) {
	isolate(t)
	cv := &countingView{}
	s, _ := running(t, Config{View: cv.view})
	clock := time.Now()
	var clockMu sync.Mutex
	s.views.mu.Lock()
	s.views.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	s.views.mu.Unlock()
	advance := func(d time.Duration) { clockMu.Lock(); clock = clock.Add(d); clockMu.Unlock() }

	get := func() int {
		req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		resp, _ := do(t, req)
		return resp.StatusCode
	}
	step := func(what string, wantCode int, wantCalls int32) {
		t.Helper()
		if got := get(); got != wantCode {
			t.Fatalf("%s: status %d, want %d", what, got, wantCode)
		}
		if got := cv.calls.Load(); got != wantCalls {
			t.Fatalf("%s: %d computations so far, want %d", what, got, wantCalls)
		}
	}
	step("first read", http.StatusOK, 1)
	step("same generation", http.StatusOK, 1)
	s.Published(daemon.Status{GeneratedAt: time.Now()})
	step("after a publish", http.StatusOK, 2)
	advance(viewFresh + time.Second)
	step("after viewFresh", http.StatusOK, 3)

	cv.fail.Store(true)
	s.Published(daemon.Status{GeneratedAt: time.Now()})
	step("a failing computation", http.StatusInternalServerError, 4)
	step("a failure is not cached", http.StatusInternalServerError, 5)
	cv.fail.Store(false)
	step("recovered", http.StatusOK, 6)
}

// TestAnIncompleteViewIsReusedForViewIncompleteFresh: a view computed past a
// failed read -- Claude Code's login store on a locked keychain -- is
// answered, and reused for viewIncompleteFresh rather than viewFresh, because
// computing it again costs two keychain reads that each wait out their bound.
// A publish still recomputes it at once, and the first complete view after
// it is reused for viewFresh as usual.
func TestAnIncompleteViewIsReusedForViewIncompleteFresh(t *testing.T) {
	isolate(t)
	var calls atomic.Int32
	var incomplete atomic.Bool
	incomplete.Store(true)
	compute := func(ctx context.Context) (View, error) {
		calls.Add(1)
		v, err := fixedView(ctx)
		v.Incomplete = incomplete.Load()
		return v, err
	}
	s, _ := running(t, Config{View: compute})
	clock := time.Now()
	var clockMu sync.Mutex
	s.views.mu.Lock()
	s.views.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }
	s.views.mu.Unlock()
	advance := func(d time.Duration) { clockMu.Lock(); clock = clock.Add(d); clockMu.Unlock() }

	step := func(what string, wantCalls int32) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		resp, body := do(t, req)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d, want 200 (an incomplete view is still an answer)", what, resp.StatusCode)
		}
		if strings.Contains(body, "ncomplete") {
			t.Fatalf("%s: the marker reached the wire: %s", what, body)
		}
		if got := calls.Load(); got != wantCalls {
			t.Fatalf("%s: %d computations so far, want %d", what, got, wantCalls)
		}
	}
	step("an incomplete view", 1)
	step("the same generation at once", 1)
	advance(viewFresh + time.Second)
	step("past viewFresh", 1)
	advance(viewIncompleteFresh - viewFresh - time.Second - time.Nanosecond)
	step("a nanosecond inside viewIncompleteFresh", 1)
	advance(time.Nanosecond)
	step("exactly viewIncompleteFresh old", 2)
	s.Published(daemon.Status{GeneratedAt: time.Now()})
	step("after a publish", 3)

	// The store reads again: the complete view that replaces it is reused
	// for viewFresh, not viewIncompleteFresh -- the mark, not the slot it
	// was cached in, decides.
	incomplete.Store(false)
	s.Published(daemon.Status{GeneratedAt: time.Now()})
	step("a complete view", 4)
	advance(viewFresh - time.Nanosecond)
	step("a complete view a nanosecond inside viewFresh", 4)
	advance(time.Nanosecond)
	step("a complete view exactly viewFresh old", 5)
}

// TestTheFirstClientGivingUpDoesNotFailTheOthers: the computation runs on the
// server's lifetime, not on the request that started it, so cancelling that
// request leaves the others waiting for, and getting, the answer.
func TestTheFirstClientGivingUpDoesNotFailTheOthers(t *testing.T) {
	isolate(t)
	cv := &countingView{release: make(chan struct{})}
	s, _ := running(t, Config{View: cv.view})

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		req, _ := http.NewRequestWithContext(firstCtx, http.MethodGet, s.url("/v1/view"), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	waitForWaiters(t, s, 1)
	second := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			second <- 0
			return
		}
		resp.Body.Close()
		second <- resp.StatusCode
	}()
	waitForWaiters(t, s, 2)
	cancelFirst()
	<-firstDone
	// Let the server see the first connection close and cancel its request
	// context, which is what a computation bound to it would die of.
	time.Sleep(100 * time.Millisecond)
	close(cv.release)
	if got := <-second; got != http.StatusOK {
		t.Fatalf("the second client got %d after the first gave up, want 200", got)
	}
	if got := cv.calls.Load(); got != 1 {
		t.Fatalf("%d computations, want 1", got)
	}
}

// TestComputationsNeverOverlap: a publish during a computation starts the next
// one only after the first returns.
func TestComputationsNeverOverlap(t *testing.T) {
	isolate(t)
	var inside, most atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	s, _ := running(t, Config{View: func(ctx context.Context) (View, error) {
		n := inside.Add(1)
		defer inside.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		once.Do(func() { <-release })
		return fixedView(ctx)
	}})
	get := func(out chan<- int) {
		req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			out <- 0
			return
		}
		resp.Body.Close()
		out <- resp.StatusCode
	}
	codes := make(chan int, 2)
	go get(codes)
	waitForWaiters(t, s, 1)
	s.Published(daemon.Status{GeneratedAt: time.Now()})
	go get(codes)
	waitForWaiters(t, s, 2) // the second joined the queued flight
	time.Sleep(50 * time.Millisecond)
	close(release)
	for i := 0; i < 2; i++ {
		if c := <-codes; c != http.StatusOK {
			t.Fatalf("status %d", c)
		}
	}
	if most.Load() != 1 {
		t.Fatalf("%d computations ran at once, want 1", most.Load())
	}
}

// TestAPanickingViewIsAnErrorNotACrash: the computation runs on its own
// goroutine, where nothing else would catch a panic.
func TestAPanickingViewIsAnErrorNotACrash(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{View: func(context.Context) (View, error) { panic("nil snapshot") }})
	req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, body := do(t, req)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "panicked") {
		t.Fatalf("%s %s, want a 500 naming the panic", resp.Status, body)
	}
}

// TestPublishesDuringASlowReadQueueOneComputation: however many generations
// arrive while one computation is stuck, they share one queued flight, so the
// whole burst costs two computations and every request is answered.
func TestPublishesDuringASlowReadQueueOneComputation(t *testing.T) {
	isolate(t)
	cv := &countingView{release: make(chan struct{})}
	s, _ := running(t, Config{View: cv.view})
	codes := make(chan int, 6)
	go getView(s, codes)
	waitForWaiters(t, s, 1)
	for i := 0; i < 5; i++ {
		s.Published(daemon.Status{GeneratedAt: time.Now()})
		go getView(s, codes)
		waitForWaiters(t, s, i+2)
	}
	close(cv.release)
	for i := 0; i < 6; i++ {
		if c := <-codes; c != http.StatusOK {
			t.Fatalf("status %d", c)
		}
	}
	if got := cv.calls.Load(); got != 2 {
		t.Fatalf("a slow read under five publishes cost %d computations, want 2", got)
	}
	// The queued computation answered the NEWEST generation, so the next read
	// is served from it rather than computed again.
	go getView(s, codes)
	if c := <-codes; c != http.StatusOK {
		t.Fatalf("status %d", c)
	}
	if got := cv.calls.Load(); got != 2 {
		t.Fatalf("the queued computation was cached for an old generation: %d computations, want 2", got)
	}
}

// TestServeWaitsForARunningComputation: a computation is no request's, so
// http.Server.Shutdown does not wait for it; Serve must, and must start no
// new one once it is stopping.
func TestServeWaitsForARunningComputation(t *testing.T) {
	isolate(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	s, stop := running(t, Config{View: func(ctx context.Context) (View, error) {
		close(entered)
		<-release // ignores ctx, as a stuck read would
		finished.Store(true)
		return fixedView(ctx)
	}})
	codes := make(chan int, 1)
	go getView(s, codes)
	<-entered
	stopped := make(chan struct{})
	go func() { _ = stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Serve returned while a computation was still running")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	<-stopped
	if !finished.Load() {
		t.Fatal("Serve returned before the computation did")
	}
	<-codes
	if _, err := s.views.get(context.Background(), context.Background()); !errors.Is(err, errViewCancelled) {
		t.Fatalf("a view asked for after shutdown: %v, want it refused", err)
	}
}
