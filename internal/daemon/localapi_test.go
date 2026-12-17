package daemon

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeLocalAPI struct {
	events *orderLog
	// linger is how long Serve takes to clean up after its context ends, as
	// the real one takes to shut its server down and remove api.json.
	linger time.Duration
	mu     sync.Mutex
	docs   []Status
}

func (f *fakeLocalAPI) Port() int { return 4321 }

func (f *fakeLocalAPI) Serve(ctx context.Context) error {
	<-ctx.Done()
	time.Sleep(f.linger)
	f.events.add("api-stopped")
	return nil
}

func (f *fakeLocalAPI) Published(s Status) {
	f.mu.Lock()
	f.docs = append(f.docs, s)
	f.mu.Unlock()
	f.events.add("published")
}

func (f *fakeLocalAPI) published() []Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Status(nil), f.docs...)
}

// The API is told about written documents only -- the writer skips one whose
// content did not change, and so does the API -- and it is stopped before Run
// returns, so its api.json is gone before a successor could look.
func TestTheLocalAPIHearsEveryWrittenDocumentAndStopsWithTheDaemon(t *testing.T) {
	isolate(t)
	events := &orderLog{}
	api := &fakeLocalAPI{events: events, linger: 150 * time.Millisecond}
	var n int
	var mu sync.Mutex
	stop := runInBackground(t, Options{
		Interval: 5 * time.Millisecond,
		Snapshot: func() Status {
			mu.Lock()
			defer mu.Unlock()
			n++
			// Changes on the third snapshot and never again.
			if n >= 3 {
				return Status{ActiveUUID: "b"}
			}
			return Status{ActiveUUID: "a"}
		},
		StartLocalAPI: func(func(string, ...any)) (LocalAPI, error) {
			events.add("api-bound")
			return api, nil
		},
	})
	waitForStatus(t, 10*time.Second, func(s Status) bool { return s.ActiveUUID == "b" })
	// Let a few unchanged ticks go by.
	time.Sleep(50 * time.Millisecond)
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Read the moment Run has returned: a Serve still cleaning up has not
	// logged its stop yet, and Run must have waited for it.
	if firstIndex(events.all(), "api-stopped") < 0 {
		t.Fatal("Run returned before the local API finished stopping, so its api.json can outlive the daemon")
	}

	docs := api.published()
	mu.Lock()
	snapshots := n
	mu.Unlock()
	if len(docs) == 0 || len(docs) >= snapshots {
		t.Fatalf("the API heard %d documents out of %d snapshots; want only the ones that were written", len(docs), snapshots)
	}
	for i := 1; i < len(docs); i++ {
		a, b := docs[i-1], docs[i]
		a.GeneratedAt, b.GeneratedAt = time.Time{}, time.Time{}
		if reflect.DeepEqual(a, b) {
			t.Errorf("documents %d and %d are the same content: an unchanged document was announced", i-1, i)
		}
	}
	if docs[0].ActiveUUID != "a" {
		t.Errorf("the first document the API heard is %+v, want the first published", docs[0])
	}
	last := docs[len(docs)-1]
	if last.ActiveUUID != "b" || last.GeneratedAt.IsZero() || last.PID != os.Getpid() {
		t.Errorf("the API did not hear the published document: %+v", last)
	}
	got := events.all()
	if got[0] != "api-bound" || firstIndex(got, "published") < 0 || firstIndex(got, "api-stopped") < 0 {
		t.Fatalf("events = %v, want bind, then publishes, then a stop", got)
	}
}

// A local API that cannot start costs the desktop surfaces and nothing else.
func TestALocalAPIThatCannotStartDoesNotStopTheDaemon(t *testing.T) {
	isolate(t)
	stop := runInBackground(t, Options{
		Interval: 5 * time.Millisecond,
		StartLocalAPI: func(func(string, ...any)) (LocalAPI, error) {
			return nil, errors.New("binding the local API: no loopback")
		},
	})
	waitForStatus(t, 10*time.Second, func(s Status) bool { return s.PID != 0 && s.TickHealthReported })
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	path, err := LogPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "running without the local API: binding the local API: no loopback") {
		t.Fatalf("the log does not say why there is no local API:\n%s", data)
	}
}

// A daemon that loses the singleton race must never reach the hook: the
// winner's api.json is the live one, and a loser that bound and wrote its own
// would point every client at a server about to disappear.
func TestADaemonThatLosesTheSingletonStartsNoLocalAPI(t *testing.T) {
	isolate(t)
	held, err := AcquireSingleton()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	called := false
	err = Run(context.Background(), Options{
		Interval: 5 * time.Millisecond,
		StartLocalAPI: func(func(string, ...any)) (LocalAPI, error) {
			called = true
			return nil, nil
		},
	})
	if !errors.Is(err, ErrSingletonHeld) {
		t.Fatalf("Run() = %v, want ErrSingletonHeld", err)
	}
	if called {
		t.Fatal("the local API hook ran in a daemon that does not hold the singleton")
	}
}
