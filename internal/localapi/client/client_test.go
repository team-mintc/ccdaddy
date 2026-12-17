package client

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
	"github.com/team-mintc/ccdaddy/internal/localapi"
)

// isolate points the store at a temp directory, so nothing here can read or
// write the real ~/.ccdad.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CCDAD_HOME", dir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	return dir
}

const statusDoc = `{
  "schemaVersion": 1,
  "daemon": {"state": "running", "pid": 4242},
  "accounts": [
    {"uuid": "11111111-aaaa", "idx": 1, "ref": "1", "email": "a@example.com", "kind": "subscription",
     "provider": "claude", "active": true,
     "usage": {"fetchedAt": "2026-12-17T09:00:00Z", "headroomPct": 58, "slack": 22, "windowThreshold": 80,
               "bindingWindow": "five_hour", "windows": {"five_hour": {"utilizationPct": 42}}},
     "engine": {"state": "active"}},
    {"uuid": "22222222-bbbb", "idx": 2, "ref": "2", "email": "b@example.com", "alias": "work",
     "kind": "subscription", "provider": "claude", "active": false, "disabled": true}
  ],
  "strategy": "headroom",
  "activeUuid": "11111111-aaaa",
  "someFutureKey": {"ignored": true}
}`

// server is an in-process local API serving a view this test controls.
type server struct {
	*localapi.Server
	stop  func()
	views atomic.Int64
}

func serve(t *testing.T, doc string) *server {
	t.Helper()
	s := &server{}
	srv, err := localapi.Start(localapi.Config{
		View: func(context.Context) (localapi.View, error) {
			s.views.Add(1)
			return localapi.View{Status: json.RawMessage(doc)}, nil
		},
		Heartbeat: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("localapi.Start: %v", err)
	}
	s.Server = srv
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	var stopped atomic.Bool
	s.stop = func() {
		if stopped.CompareAndSwap(false, true) {
			cancel()
			<-done
		}
	}
	t.Cleanup(s.stop)
	return s
}

func ctxFor(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestConnectWithoutADiscoveryFileSaysNoDaemon(t *testing.T) {
	isolate(t)
	if _, err := Connect(ctxFor(t)); !errors.Is(err, ErrNoDaemon) {
		t.Fatalf("Connect = %v, want ErrNoDaemon", err)
	}
}

// TestConnectRefusesAPortThatAnswersWithoutTheProof is the reason the client
// exists: api.json names a port, something answers 200 there, and it is not
// the daemon. The token must never be sent to it.
func TestConnectRefusesAPortThatAnswersWithoutTheProof(t *testing.T) {
	dir := isolate(t)
	var sawToken atomic.Bool
	impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawToken.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":1,"pid":7}`))
	}))
	defer impostor.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(impostor.URL, "http://"))
	doc := `{"schemaVersion":1,"port":` + port + `,"token":"` + strings.Repeat("ab", 32) + `","pid":7}`
	if err := os.WriteFile(filepath.Join(dir, localapi.FileName), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Connect(ctxFor(t))
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("Connect = %v, want a stale-file refusal", err)
	}
	if sawToken.Load() {
		t.Fatal("the token was sent to a port that had not proved itself")
	}
}

func TestViewDecodesTheEnvelopeTheServerServes(t *testing.T) {
	isolate(t)
	serve(t, statusDoc)
	c, err := Connect(ctxFor(t))
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.PID() != os.Getpid() {
		t.Errorf("PID = %d, want this process %d", c.PID(), os.Getpid())
	}
	v, err := c.View(ctxFor(t))
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	st := v.Status
	if st.Daemon.State != DaemonRunning || st.ActiveUUID != "11111111-aaaa" || len(st.Accounts) != 2 {
		t.Fatalf("decoded %+v", st)
	}
	a, b := st.Accounts[0], st.Accounts[1]
	name, pct, ok := a.Usage.Binding()
	if !ok || name != "five_hour" || pct != 42 {
		t.Errorf("Binding() = %q %v %v, want five_hour 42 true", name, pct, ok)
	}
	if a.Label() != "a@example.com" || b.Label() != "work" {
		t.Errorf("labels %q %q", a.Label(), b.Label())
	}
	if !b.Disabled || b.Usage != nil {
		t.Errorf("second account %+v", b)
	}
	if v.Notices == nil {
		t.Error("Notices decoded as nil; the server promises an array")
	}
}

func TestDecodeViewRefusesAnotherSchema(t *testing.T) {
	for _, tt := range []struct{ name, body, want string }{
		{"envelope", `{"schemaVersion":2,"status":{"schemaVersion":1}}`, "schema version 2"},
		{"status", `{"schemaVersion":1,"status":{"schemaVersion":9}}`, "status schema version 9"},
		{"not json", `<html>`, "not a view document"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := DecodeView([]byte(tt.body))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("DecodeView = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestEventsDeliversASwitchAndSkipsHeartbeats(t *testing.T) {
	isolate(t)
	s := serve(t, statusDoc)
	ctx := ctxFor(t)
	c, err := Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := c.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Let a few heartbeats pass first; none of them may surface as an event.
	time.Sleep(80 * time.Millisecond)
	started := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.Published(daemon.Status{StartedAt: started, GeneratedAt: started.Add(time.Minute),
		LastSwitchAt: started.Add(time.Minute), LastSwitchTo: "22222222-bbbb"})
	var got []string
	for len(got) < 2 {
		ev, ok := <-stream.C
		if !ok {
			t.Fatalf("stream ended early: %v", stream.Err())
		}
		got = append(got, ev.Kind+":"+ev.To)
	}
	if strings.Join(got, ",") != "tick:,switch:22222222-bbbb" {
		t.Fatalf("events %v", got)
	}
	s.stop()
	if _, ok := <-stream.C; ok {
		t.Fatal("stream delivered after the daemon shut down")
	}
	if stream.Err() == nil {
		t.Fatal("a stream the daemon ended reports no reason")
	}
}

// TestWatchReconnectsToARestartedDaemon is the whole life of a shell: no
// daemon yet, a daemon, an event, the daemon going away, and a new one with
// a new port and token.
func TestWatchReconnectsToARestartedDaemon(t *testing.T) {
	isolate(t)
	ctx := ctxFor(t)
	updates := Watch(ctx, WatchOptions{MinBackoff: 10 * time.Millisecond, MaxBackoff: 40 * time.Millisecond})
	next := func() Update {
		t.Helper()
		select {
		case u, ok := <-updates:
			if !ok {
				t.Fatal("Watch closed early")
			}
			return u
		case <-ctx.Done():
			t.Fatal("no update in time")
		}
		return Update{}
	}
	// No daemon: an error, and Watch keeps going.
	if u := next(); !errors.Is(u.Err, ErrNoDaemon) {
		t.Fatalf("first update %+v, want ErrNoDaemon", u)
	}

	first := serve(t, statusDoc)
	u := next()
	for u.Err != nil {
		u = next()
	}
	if u.View == nil || u.Event != nil || u.View.Status.ActiveUUID != "11111111-aaaa" {
		t.Fatalf("connect update %+v", u)
	}
	first.Published(daemon.Status{GeneratedAt: time.Now()})
	if u := next(); u.View == nil || u.Event == nil || u.Event.Kind != localapi.KindTick {
		t.Fatalf("event update %+v", u)
	}

	firstPort := first.Port()
	first.stop()
	if u := next(); u.Err == nil {
		t.Fatalf("after shutdown %+v, want an error", u)
	}

	second := serve(t, statusDoc)
	if second.Port() == firstPort {
		t.Log("the kernel reused the port; the token still differs")
	}
	for {
		u := next()
		if u.View != nil {
			break
		}
	}
	if second.views.Load() == 0 {
		t.Fatal("the view did not come from the restarted daemon")
	}
}

func TestWatchClosesWhenItsContextEnds(t *testing.T) {
	isolate(t)
	ctx, cancel := context.WithCancel(context.Background())
	updates := Watch(ctx, WatchOptions{MinBackoff: time.Hour})
	<-updates // the first refusal
	cancel()
	select {
	case _, ok := <-updates:
		if ok {
			t.Fatal("an update after the context ended")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not close")
	}
}

// The status fixture must stay a document the server would accept as JSON,
// or every test above reads a decode failure as a client bug.
func TestTheFixtureIsJSON(t *testing.T) {
	if !json.Valid([]byte(statusDoc)) {
		t.Fatal("statusDoc is not JSON")
	}
}

// TestAStreamThatGoesSilentEnds: a daemon that stopped answering (SIGSTOP,
// a wedged loop) sends no heartbeat, and the stream must end rather than
// leave a shell showing the last state as current.
func TestAStreamThatGoesSilentEnds(t *testing.T) {
	isolate(t)
	srv, err := localapi.Start(localapi.Config{
		View: func(context.Context) (localapi.View, error) {
			return localapi.View{Status: json.RawMessage(statusDoc)}, nil
		},
		Heartbeat: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	c, err := Connect(ctxFor(t))
	if err != nil {
		t.Fatal(err)
	}
	c.idle = 100 * time.Millisecond
	stream, err := c.Events(ctxFor(t))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-stream.C:
		if ok {
			t.Fatal("an event from a silent daemon")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a silent stream was kept open")
	}
	if err := stream.Err(); err == nil || !strings.Contains(err.Error(), "nothing from the daemon") {
		t.Fatalf("Err = %v", err)
	}
}

// proofFor is the server's health proof, recomputed so a fake server can
// pass the probe and then misbehave after it.
func proofFor(token, nonce string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("ccdad-localapi-health\x00" + nonce))
	return hex.EncodeToString(m.Sum(nil))
}

// TestTheTokenNeverFollowsARedirect: net/http carries Authorization across a
// redirect to the same host on another port, so a server that passes the
// probe and then redirects must not get the token sent onward.
func TestTheTokenNeverFollowsARedirect(t *testing.T) {
	dir := isolate(t)
	var leaked atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
	}))
	defer elsewhere.Close()
	token := strings.Repeat("cd", 32)
	pid := 7
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(localapi.Health{SchemaVersion: 1, PID: pid, Proof: proofFor(token, r.URL.Query().Get("nonce"))})
			return
		}
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(redirector.URL, "http://"))
	doc := `{"schemaVersion":1,"port":` + port + `,"token":"` + token + `","pid":7}`
	if err := os.WriteFile(filepath.Join(dir, localapi.FileName), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Connect(ctxFor(t))
	if err != nil {
		t.Fatalf("Connect: %v (the fake must pass the probe for this test to mean anything)", err)
	}
	if _, err := c.View(ctxFor(t)); err == nil {
		t.Fatal("a redirect was read as a view")
	}
	if _, err := c.Events(ctxFor(t)); err == nil {
		t.Fatal("a redirect was read as an event stream")
	}
	if leaked.Load() {
		t.Fatal("the token followed the redirect")
	}
}

func TestWatchBacksOffWhileThereIsNoDaemon(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var at []time.Time
	updates := Watch(ctx, WatchOptions{
		MinBackoff: 20 * time.Millisecond,
		MaxBackoff: 80 * time.Millisecond,
		Connect: func(context.Context) (*Client, error) {
			mu.Lock()
			at = append(at, time.Now())
			mu.Unlock()
			return nil, ErrNoDaemon
		},
	})
	for i := 0; i < 5; i++ {
		if u := <-updates; !errors.Is(u.Err, ErrNoDaemon) {
			t.Fatalf("update %d: %+v", i, u)
		}
	}
	cancel()
	mu.Lock()
	defer mu.Unlock()
	// Waits are 20, 40, 80, 80 ms: each gap at least its scheduled wait.
	for i, want := range []time.Duration{20, 40, 80, 80} {
		if gap := at[i+1].Sub(at[i]); gap < want*time.Millisecond {
			t.Errorf("gap %d = %v, want at least %v", i, gap, want*time.Millisecond)
		}
	}
}
