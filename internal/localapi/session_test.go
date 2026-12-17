package localapi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func do(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// mintSession performs the screen's exchange, as the page does, and returns
// the session id.
func mintSession(t *testing.T, s *Server) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, s.url("/v1/session"), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Origin", "http://127.0.0.1:"+strconv.Itoa(s.port))
	resp, body := do(t, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/session: %s %s", resp.Status, body)
	}
	if len(resp.Cookies()) != 0 {
		t.Fatalf("POST /v1/session set a cookie: %v", resp.Header.Values("Set-Cookie"))
	}
	var doc sessionDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("POST /v1/session: %v: %s", err, body)
	}
	return doc.Session
}

// getWith GETs path with the given headers and returns the status.
func getWith(t *testing.T, s *Server, path string, header map[string][]string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.url(path), nil)
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func asSession(id string) map[string][]string {
	return map[string][]string{"Authorization": {"Session " + id}}
}

// TestTheScreenTradesItsTokenForASession is the exchange end to end: what the
// id is, what it opens, and what it does not.
func TestTheScreenTradesItsTokenForASession(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	id := mintSession(t, s)

	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" || id == s.token {
		t.Errorf("session %q is not a fresh 256-bit id", id)
	}
	if got := getWith(t, s, "/v1/view", asSession(id)); got != http.StatusOK {
		t.Errorf("view with the session: %d, want 200", got)
	}
	if got := getWith(t, s, "/v1/events", asSession(id)); got != http.StatusOK {
		t.Errorf("events with the session: %d, want 200", got)
	}

	own := "http://127.0.0.1:" + strconv.Itoa(s.port)
	refused := []struct {
		name   string
		path   string
		header map[string][]string
	}{
		{"nothing", "/v1/view", map[string][]string{}},
		{"wrong id", "/v1/view", asSession(strings.Repeat("0", 64))},
		{"the token under the session scheme", "/v1/view", asSession(s.token)},
		{"the id as a bearer token", "/v1/view", map[string][]string{"Authorization": {"Bearer " + id}}},
		{"the id with trailing data", "/v1/view", asSession(id + "x")},
		{"two authorization headers", "/v1/view", map[string][]string{"Authorization": {"Session " + id, "Session " + id}}},
		// No cookie is ever honoured: a cookie is what the browser would hand
		// another loopback port, and this server sets none.
		{"the id as a cookie", "/v1/view", map[string][]string{"Cookie": {"ccdad_session_" + strconv.Itoa(s.port) + "=" + id}}},
		{"another loopback origin", "/v1/view", map[string][]string{"Authorization": {"Session " + id}, "Origin": {"http://127.0.0.1:1"}}},
		{"a session cannot open an unknown path", "/v1/switch", asSession(id)},
	}
	for _, r := range refused {
		got := getWith(t, s, r.path, r.header)
		if got != http.StatusUnauthorized && got != http.StatusForbidden {
			t.Errorf("%s: %d, want a refusal", r.name, got)
		}
	}
	if got := getWith(t, s, "/v1/view", map[string][]string{"Authorization": {"Session " + id}, "Origin": {own}}); got != http.StatusOK {
		t.Errorf("the screen's own origin with the session: %d, want 200", got)
	}

	// A session mints nothing: only the token does.
	req, _ := http.NewRequest(http.MethodPost, s.url("/v1/session"), nil)
	req.Header.Set("Authorization", "Session "+id)
	if resp, _ := do(t, req); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST /v1/session with a session: %s, want 401", resp.Status)
	}
}

// TestASessionDiesWithItsDaemon: the table is in memory, so a session from one
// server is nothing to the next, even on the same store.
func TestASessionDiesWithItsDaemon(t *testing.T) {
	isolate(t)
	first, stop := running(t, Config{})
	id := mintSession(t, first)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	second, _ := running(t, Config{})
	if got := getWith(t, second, "/v1/view", asSession(id)); got != http.StatusUnauthorized {
		t.Errorf("a previous daemon's session: %d, want 401", got)
	}
}

// TestASessionExpires: a session ends after sessionIdle without use and after
// sessionMaxAge however much it is used, and use is what keeps it from idling.
func TestASessionExpires(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tab := sessions{now: func() time.Time { return now }}
	valid := func(id string) bool { _, ok := tab.use(id); return ok }

	idle, _ := tab.mint()
	now = now.Add(sessionIdle - time.Second)
	if !valid(idle) {
		t.Fatal("a session expired before sessionIdle")
	}
	now = now.Add(sessionIdle - time.Second)
	if !valid(idle) {
		t.Fatal("use did not keep the session from idling")
	}
	now = now.Add(sessionIdle)
	if valid(idle) {
		t.Fatal("a session idle for sessionIdle is still valid")
	}
	if _, ok := tab.ids[sha256.Sum256([]byte(idle))]; ok {
		t.Error("an expired session was not forgotten")
	}

	busy, _ := tab.mint()
	for elapsed := time.Duration(0); elapsed < sessionMaxAge-time.Hour; elapsed += time.Hour {
		now = now.Add(time.Hour)
		if !valid(busy) {
			t.Fatalf("a session in use died after %v", elapsed+time.Hour)
		}
	}
	now = now.Add(time.Hour)
	if valid(busy) {
		t.Fatal("a session outlived sessionMaxAge by being used")
	}
}

// fakeSessionClock pins a running server's session clock and returns a
// function that moves it.
func fakeSessionClock(s *Server) func(time.Duration) {
	var mu sync.Mutex
	now := time.Now()
	s.sessions.mu.Lock()
	s.sessions.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s.sessions.mu.Unlock()
	return func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
}

// TestAnExpiredSessionIsRefusedOverHTTP is the same rule through the guard.
func TestAnExpiredSessionIsRefusedOverHTTP(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	advance := fakeSessionClock(s)
	id := mintSession(t, s)
	if got := getWith(t, s, "/v1/view", asSession(id)); got != http.StatusOK {
		t.Fatalf("a fresh session: %d", got)
	}
	advance(sessionMaxAge)
	if got := getWith(t, s, "/v1/view", asSession(id)); got != http.StatusUnauthorized {
		t.Fatalf("an expired session: %d, want 401", got)
	}
}

func TestSessionsAreCapped(t *testing.T) {
	var tab sessions
	first, err := tab.mint()
	if err != nil {
		t.Fatal(err)
	}
	var last string
	for i := 0; i < maxSessions; i++ {
		if last, err = tab.mint(); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := tab.use(first); ok {
		t.Error("the oldest session survived the cap")
	}
	if _, ok := tab.use(last); !ok {
		t.Error("the newest session was dropped")
	}
	if n := len(tab.ids); n != maxSessions || len(tab.order) != maxSessions {
		t.Errorf("table holds %d ids and %d in order, want %d", n, len(tab.order), maxSessions)
	}
}

// TestAnExpiredSessionDoesNotCostALiveOneItsSlot: sessions forgotten on
// expiry leave the order list, so the cap evicts only when 32 are live.
func TestAnExpiredSessionDoesNotCostALiveOneItsSlot(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tab := sessions{now: func() time.Time { return now }}
	old, _ := tab.mint()
	now = now.Add(sessionMaxAge)
	if _, ok := tab.use(old); ok {
		t.Fatal("the session did not expire")
	}
	ids := make([]string, maxSessions)
	for i := range ids {
		ids[i], _ = tab.mint()
	}
	for i, id := range ids {
		if _, ok := tab.use(id); !ok {
			t.Fatalf("live session %d of %d was evicted to make room for an expired one", i+1, maxSessions)
		}
	}
}

// openSessionStream opens /v1/events on a session and returns a reader past
// the connected comment.
func openSessionStream(t *testing.T, ctx context.Context, s *Server, id string) *bufio.Reader {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.url("/v1/events"), nil)
	req.Header.Set("Authorization", "Session "+id)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/events: %s", resp.Status)
	}
	r := bufio.NewReader(resp.Body)
	readUntil(t, r, ": connected")
	return r
}

// streamEnds reads until the server closes the stream, failing if it does not
// within the timeout.
func streamEnds(t *testing.T, r *bufio.Reader, within time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := r.ReadString('\n'); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(within):
		t.Fatal("the stream is still open after its session ended")
	}
}

// TestEvictingASessionEndsItsStream: a stream opened on a session that the cap
// evicts is closed at once, not left delivering switches to a credential that
// no longer exists.
func TestEvictingASessionEndsItsStream(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{Heartbeat: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := mintSession(t, s)
	r := openSessionStream(t, ctx, s, id)
	for i := 0; i < maxSessions; i++ {
		mintSession(t, s)
	}
	streamEnds(t, r, 5*time.Second)
}

// TestAnExpiredSessionsStreamEndsAtTheNextHeartbeat: expiry is noticed on the
// stream's own clock, not only on the session's next request.
func TestAnExpiredSessionsStreamEndsAtTheNextHeartbeat(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{Heartbeat: 50 * time.Millisecond})
	advance := fakeSessionClock(s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := mintSession(t, s)
	r := openSessionStream(t, ctx, s, id)
	readUntil(t, r, ": heartbeat") // alive while the session is
	advance(sessionMaxAge)
	streamEnds(t, r, 5*time.Second)
}

// TestTheScreenIsServedUnderAStrictPolicy: every file under /app/ carries
// exactly the CSP below, which refuses inline script and every other origin,
// and is typed by a fixed table rather than by the machine's MIME database.
func TestTheScreenIsServedUnderAStrictPolicy(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	want := map[string]string{
		"default-src":     "'self'",
		"script-src":      "'self'",
		"style-src":       "'self'",
		"img-src":         "'self'",
		"connect-src":     "'self'",
		"object-src":      "'none'",
		"base-uri":        "'none'",
		"form-action":     "'none'",
		"frame-ancestors": "'none'",
	}
	for path, wantType := range map[string]string{
		"/app/":           "text/html; charset=utf-8",
		"/app/index.html": "text/html; charset=utf-8",
		"/app/app.js":     "text/javascript; charset=utf-8",
		"/app/app.css":    "text/css; charset=utf-8",
	} {
		req, _ := http.NewRequest(http.MethodGet, s.url(path), nil)
		resp, body := do(t, req)
		if resp.StatusCode != http.StatusOK || body == "" {
			t.Fatalf("%s: %s", path, resp.Status)
		}
		got := map[string]string{}
		for _, d := range strings.Split(resp.Header.Get("Content-Security-Policy"), ";") {
			fields := strings.Fields(d)
			if len(fields) == 0 {
				continue
			}
			if _, dup := got[fields[0]]; dup {
				t.Errorf("%s: directive %s twice", path, fields[0])
			}
			got[fields[0]] = strings.Join(fields[1:], " ")
		}
		if len(got) != len(want) {
			t.Errorf("%s: CSP has %d directives, want exactly %d: %v", path, len(got), len(want), got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: CSP %s is %q, want exactly %q", path, k, got[k], v)
			}
		}
		if got := resp.Header.Get("Content-Type"); got != wantType {
			t.Errorf("%s: Content-Type %q, want %q", path, got, wantType)
		}
		if resp.Header.Get("X-Frame-Options") != "DENY" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing frame or sniffing refusal", path)
		}
	}
}
