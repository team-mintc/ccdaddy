package localapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/daemon"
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

const viewDoc = `{"schemaVersion":1,"accounts":[]}`

func fixedView(context.Context) (View, error) {
	return View{Status: json.RawMessage(viewDoc), Notices: []string{"a notice"}}, nil
}

// running starts a server on a fresh store and serves it until the test ends.
// stop cancels it and returns Serve's error.
func running(t *testing.T, cfg Config) (s *Server, stop func() error) {
	t.Helper()
	if cfg.View == nil {
		cfg.View = fixedView
	}
	s, err := Start(cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	var stopped bool
	var serveErr error
	stop = func() error {
		if !stopped {
			stopped = true
			cancel()
			select {
			case serveErr = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Serve did not return after its context was cancelled")
			}
		}
		return serveErr
	}
	t.Cleanup(func() { _ = stop() })
	return s, stop
}

func (s *Server) url(path string) string { return "http://127.0.0.1:" + strconv.Itoa(s.port) + path }

// TestEveryRequestThatFailsAGuardIsRefused is the defence table: each row
// breaks exactly one rule and must get exactly that refusal, and the last rows
// break none and must be served.
func TestEveryRequestThatFailsAGuardIsRefused(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	port := strconv.Itoa(s.port)
	good := "Bearer " + s.token

	type row struct {
		name   string
		method string
		path   string
		host   string // "" means 127.0.0.1:<port>
		header map[string][]string
		body   string
		want   int
	}
	rows := []row{
		{name: "rebinding host", host: "attacker.example:" + port, want: http.StatusForbidden},
		{name: "right name wrong port", host: "127.0.0.1:1", want: http.StatusForbidden},
		{name: "host without port", host: "127.0.0.1", want: http.StatusForbidden},
		{name: "ipv6 loopback is not bound", host: "[::1]:" + port, want: http.StatusForbidden},
		{name: "localhost suffix trick", host: "localhost.attacker.example:" + port, want: http.StatusForbidden},

		{name: "cross-site origin", header: map[string][]string{"Origin": {"https://attacker.example"}}, want: http.StatusForbidden},
		{name: "own origin is admitted", header: map[string][]string{"Authorization": {good}, "Origin": {"http://127.0.0.1:" + port}}, want: http.StatusOK},
		{name: "own origin under the other name", header: map[string][]string{"Origin": {"http://localhost:" + port}}, want: http.StatusForbidden},
		{name: "another loopback port", header: map[string][]string{"Origin": {"http://127.0.0.1:1"}}, want: http.StatusForbidden},
		{name: "own origin over https", header: map[string][]string{"Origin": {"https://127.0.0.1:" + port}}, want: http.StatusForbidden},
		{name: "own origin with a path", header: map[string][]string{"Origin": {"http://127.0.0.1:" + port + "/"}}, want: http.StatusForbidden},
		{name: "own origin twice", header: map[string][]string{"Origin": {"http://127.0.0.1:" + port, "http://127.0.0.1:" + port}}, want: http.StatusForbidden},
		{name: "opaque origin", header: map[string][]string{"Origin": {"null"}}, want: http.StatusForbidden},
		{name: "empty origin", header: map[string][]string{"Origin": {""}}, want: http.StatusForbidden},

		{name: "no token", header: map[string][]string{}, want: http.StatusUnauthorized},
		{name: "wrong token", header: map[string][]string{"Authorization": {"Bearer " + strings.Repeat("0", len(s.token))}}, want: http.StatusUnauthorized},
		{name: "token prefix", header: map[string][]string{"Authorization": {"Bearer " + s.token[:len(s.token)-1]}}, want: http.StatusUnauthorized},
		{name: "token with trailing data", header: map[string][]string{"Authorization": {good + "x"}}, want: http.StatusUnauthorized},
		{name: "wrong scheme", header: map[string][]string{"Authorization": {"Basic " + s.token}}, want: http.StatusUnauthorized},
		{name: "bare token", header: map[string][]string{"Authorization": {s.token}}, want: http.StatusUnauthorized},
		{name: "two authorization headers", header: map[string][]string{"Authorization": {good, good}}, want: http.StatusUnauthorized},
		{name: "token in the query string", path: "/v1/view?token=" + s.token, header: map[string][]string{}, want: http.StatusUnauthorized},

		{name: "post", method: http.MethodPost, want: http.StatusMethodNotAllowed},
		{name: "get a session", path: "/v1/session", want: http.StatusMethodNotAllowed},
		{name: "session without a token", method: http.MethodPost, path: "/v1/session", header: map[string][]string{}, want: http.StatusUnauthorized},
		{name: "session from another site", method: http.MethodPost, path: "/v1/session", header: map[string][]string{"Authorization": {good}, "Origin": {"https://attacker.example"}}, want: http.StatusForbidden},
		{name: "session with a body", method: http.MethodPost, path: "/v1/session", body: "x", want: http.StatusRequestEntityTooLarge},
		{name: "session minted", method: http.MethodPost, path: "/v1/session", want: http.StatusOK},
		{name: "session minted by the screen", method: http.MethodPost, path: "/v1/session", header: map[string][]string{"Authorization": {good}, "Origin": {"http://127.0.0.1:" + port}}, want: http.StatusOK},
		{name: "app needs no token", path: "/app/", header: map[string][]string{}, want: http.StatusOK},
		{name: "app still checks the host", path: "/app/", host: "attacker.example:" + port, header: map[string][]string{}, want: http.StatusForbidden},
		{name: "app still checks the origin", path: "/app/app.js", header: map[string][]string{"Origin": {"https://attacker.example"}}, want: http.StatusForbidden},
		{name: "app is read-only", method: http.MethodPost, path: "/app/", header: map[string][]string{}, want: http.StatusMethodNotAllowed},
		{name: "app file that is not there", path: "/app/nope.js", header: map[string][]string{}, want: http.StatusNotFound},
		{name: "app cannot be walked out of", path: "/app/../v1/view", header: map[string][]string{}, want: http.StatusNotFound},
		{name: "app without the slash is not the app", path: "/app", header: map[string][]string{}, want: http.StatusUnauthorized},
		{name: "delete", method: http.MethodDelete, want: http.StatusMethodNotAllowed},
		{name: "get with a body", body: "x", want: http.StatusRequestEntityTooLarge},
		{name: "unknown path", path: "/v1/switch", want: http.StatusNotFound},

		{name: "served on 127.0.0.1", want: http.StatusOK},
		{name: "served on localhost", host: "localhost:" + port, want: http.StatusOK},
		{name: "served on LOCALHOST", host: "LOCALHOST:" + port, want: http.StatusOK},
		{name: "health", path: "/v1/health", want: http.StatusOK},
		{name: "health needs no token", path: "/v1/health", header: map[string][]string{}, want: http.StatusOK},
		{name: "health still checks the host", path: "/v1/health", host: "attacker.example:" + port, header: map[string][]string{}, want: http.StatusForbidden},
		{name: "health still checks the origin", path: "/v1/health", header: map[string][]string{"Origin": {"https://attacker.example"}}, want: http.StatusForbidden},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			method, path := r.method, r.path
			if method == "" {
				method = http.MethodGet
			}
			if path == "" {
				path = "/v1/view"
			}
			var body io.Reader
			if r.body != "" {
				body = strings.NewReader(r.body)
			}
			req, err := http.NewRequest(method, s.url(path), body)
			if err != nil {
				t.Fatal(err)
			}
			if r.host != "" {
				req.Host = r.host
			}
			if r.header == nil {
				req.Header.Set("Authorization", good)
			}
			for k, vs := range r.header {
				for _, v := range vs {
					req.Header.Add(k, v)
				}
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != r.want {
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, r.want, got)
			}
			// No CORS header on any answer, refused or served: a browser must
			// never be told another site may read it.
			for k := range resp.Header {
				if strings.HasPrefix(strings.ToLower(k), "access-control-") {
					t.Errorf("response carries %s", k)
				}
			}
			if r.want == http.StatusOK && path == "/v1/view" {
				var v View
				if err := json.Unmarshal(got, &v); err != nil {
					t.Fatalf("body %s: %v", got, err)
				}
				var status bytes.Buffer
				if err := json.Compact(&status, v.Status); err != nil {
					t.Fatal(err)
				}
				if v.SchemaVersion != SchemaVersion || status.String() != viewDoc || len(v.Notices) != 1 || v.Notices[0] != "a notice" {
					t.Errorf("body = %s, want the view envelope", got)
				}
			}
		})
	}
}

// TestTheDiscoveryFileIsPrivateAndReplacedAtomically: a stale, world-readable
// api.json left by a crashed daemon is replaced by a new file -- a rename, not
// an overwrite in place -- with mode 0600, and no temp file is left beside it.
func TestTheDiscoveryFileIsPrivateAndReplacedAtomically(t *testing.T) {
	dir := isolate(t)
	path := filepath.Join(dir, FileName)
	stale := `{"schemaVersion":1,"port":1,"token":"stale","pid":1}`
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	s, _ := running(t, Config{})

	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if mode := after.Mode().Perm(); mode != 0o600 {
			t.Errorf("api.json mode = %o, want 600", mode)
		}
		if os.SameFile(before, after) {
			t.Error("api.json is the same file as before: it was written in place, not replaced by a rename")
		}
	}
	d, ok, err := ReadDiscovery()
	if err != nil || !ok {
		t.Fatalf("ReadDiscovery = (%v, %v)", ok, err)
	}
	want := Discovery{SchemaVersion: SchemaVersion, Port: s.port, Token: s.token, PID: os.Getpid()}
	if d != want {
		t.Errorf("api.json = %+v, want %+v", d, want)
	}
	if len(d.Token) != 64 {
		t.Errorf("token is %d hex digits, want 64 (256 bits)", len(d.Token))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != FileName {
			t.Errorf("left beside api.json: %s", e.Name())
		}
	}
}

func TestTwoServersNeverShareAToken(t *testing.T) {
	isolate(t)
	a, _ := running(t, Config{})
	b, _ := running(t, Config{})
	if a.token == b.token {
		t.Fatal("two servers generated the same token")
	}
}

// A clean shutdown takes api.json away; a file someone else has since written
// is left alone.
func TestShutdownRemovesOnlyItsOwnDiscoveryFile(t *testing.T) {
	dir := isolate(t)
	path := filepath.Join(dir, FileName)

	_, stop := running(t, Config{})
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("api.json after a clean shutdown: %v, want it gone", err)
	}

	_, stop = running(t, Config{})
	other := `{"schemaVersion":1,"port":2,"token":"someone-else","pid":2}`
	if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != other {
		t.Fatalf("api.json = %q, %v; want the other writer's file untouched", got, err)
	}
}

// The pid in api.json is never liveness evidence: Probe trusts only an
// authenticated answer, so a file left by a server that is gone reads stale.
func TestProbeTrustsOnlyAnAuthenticatedAnswer(t *testing.T) {
	isolate(t)
	_, stop := running(t, Config{})
	d, ok, err := ReadDiscovery()
	if err != nil || !ok {
		t.Fatalf("ReadDiscovery = (%v, %v)", ok, err)
	}
	if _, err := Probe(context.Background(), d); err != nil {
		t.Fatalf("Probe against a live server: %v", err)
	}
	wrong := d
	wrong.Token = strings.Repeat("f", 64)
	if _, err := Probe(context.Background(), wrong); err == nil {
		t.Error("Probe with the wrong token succeeded")
	}
	otherPID := d
	otherPID.PID = d.PID + 1
	if _, err := Probe(context.Background(), otherPID); err == nil {
		t.Error("Probe accepted a server whose pid is not the recorded one")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), d); err == nil {
		t.Error("Probe succeeded against a server that has shut down")
	}
}

func TestReadDiscoveryRefusesAFileItCannotUse(t *testing.T) {
	dir := isolate(t)
	if _, ok, err := ReadDiscovery(); ok || err != nil {
		t.Fatalf("no file: (%v, %v), want (false, nil)", ok, err)
	}
	for _, body := range []string{
		`not json`,
		`{"schemaVersion":2,"port":1,"token":"t","pid":1}`,
		`{"schemaVersion":1,"port":0,"token":"t","pid":1}`,
		`{"schemaVersion":1,"port":1,"token":"","pid":1}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ReadDiscovery(); ok || err == nil {
			t.Errorf("%s: (%v, %v), want a refusal", body, ok, err)
		}
	}
}

func TestAViewThatFailsIsAServerError(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{View: func(context.Context) (View, error) {
		return View{}, errors.New("the account store cannot be read")
	}})
	req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc errorDoc
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(doc.Error, "account store") {
		t.Fatalf("status %d, %+v", resp.StatusCode, doc)
	}
}

// openStream connects to /v1/events and returns a line reader. The response
// body closes when ctx is cancelled.
func openStream(t *testing.T, ctx context.Context, s *Server) (*bufio.Reader, *http.Response) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url("/v1/events"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/events: %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	return bufio.NewReader(resp.Body), resp
}

// readUntil reads lines until one has the prefix, and returns it.
func readUntil(t *testing.T, r *bufio.Reader, prefix string) string {
	t.Helper()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before %q: %v", prefix, err)
		}
		if strings.HasPrefix(line, prefix) {
			return strings.TrimRight(line, "\n")
		}
	}
}

func waitForSubscribers(t *testing.T, s *Server, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.hub.open() != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d event streams open, want %d", s.hub.open(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestTheEventStreamDeliversAnEventAndClosesCleanly: a published status
// reaches an open stream as named events, idle time carries heartbeat
// comments, and a client that goes away leaves no subscriber behind -- nor
// does a shutdown, which ends the stream from the server side.
func TestTheEventStreamDeliversAnEventAndClosesCleanly(t *testing.T) {
	isolate(t)
	s, stop := running(t, Config{Heartbeat: 20 * time.Millisecond})

	ctx, cancel := context.WithCancel(context.Background())
	r, resp := openStream(t, ctx, s)
	waitForSubscribers(t, s, 1)

	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.Published(daemon.Status{GeneratedAt: at})
	s.Published(daemon.Status{GeneratedAt: at.Add(time.Second), LastSwitchAt: at, LastSwitchTo: "uuid-b"})

	if got := readUntil(t, r, "event: "); got != "event: tick" {
		t.Fatalf("first event = %q, want tick", got)
	}
	readUntil(t, r, "event: tick")
	if got := readUntil(t, r, "event: "); got != "event: switch" {
		t.Fatalf("event = %q, want switch", got)
	}
	data := strings.TrimPrefix(readUntil(t, r, "data: "), "data: ")
	var ev struct {
		SchemaVersion int    `json:"schemaVersion"`
		Kind          string `json:"kind"`
		Provider      string `json:"provider"`
		To            string `json:"to"`
	}
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		t.Fatalf("data %q: %v", data, err)
	}
	if ev.SchemaVersion != SchemaVersion || ev.Kind != KindSwitch || ev.Provider != ProviderClaude || ev.To != "uuid-b" {
		t.Errorf("switch payload = %+v", ev)
	}
	readUntil(t, r, ": heartbeat")

	// The client goes away: its subscription must go with it.
	cancel()
	resp.Body.Close()
	waitForSubscribers(t, s, 0)

	// A second stream, ended by the server shutting down.
	r2, resp2 := openStream(t, context.Background(), s)
	defer resp2.Body.Close()
	waitForSubscribers(t, s, 1)
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if _, err := io.Copy(io.Discard, r2); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("reading the stream to its end: %v", err)
	}
	if n := s.hub.open(); n != 0 {
		t.Fatalf("%d streams open after shutdown", n)
	}
}

func TestEventStreamsAreCapped(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i := 0; i < maxSubscribers; i++ {
		_, resp := openStream(t, ctx, s)
		defer resp.Body.Close()
	}
	waitForSubscribers(t, s, maxSubscribers)
	req, _ := http.NewRequest(http.MethodGet, s.url("/v1/events"), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("stream %d: %s, want 503", maxSubscribers+1, resp.Status)
	}
}

// net/http answers `OPTIONS *` on its own unless told not to, which would put
// a request past the guard.
func TestOptionsStarStillMeetsTheGuard(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(s.port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "OPTIONS * HTTP/1.1\r\nHost: 127.0.0.1:"+strconv.Itoa(s.port)+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("OPTIONS * without a token: %s, want 401", resp.Status)
	}
}

// Whatever takes a dead daemon's port can answer 200 with the recorded pid,
// which `ps` shows anyone. It cannot answer the nonce, because it does not
// hold the token.
func TestProbeRefusesAnImpostorThatKnowsThePID(t *testing.T) {
	isolate(t)
	impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The strongest impostor: it computes the proof from whatever token it
		// is sent. Probe must send none.
		if r.Header.Get("Authorization") != "" {
			t.Error("Probe sent the bearer token to a port it had not verified")
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		writeJSON(w, http.StatusOK, Health{SchemaVersion: SchemaVersion, PID: 4242, Proof: proof(token, r.URL.Query().Get("nonce"))})
	}))
	defer impostor.Close()
	port := impostor.Listener.Addr().(*net.TCPAddr).Port
	d := Discovery{SchemaVersion: SchemaVersion, Port: port, Token: strings.Repeat("a", 64), PID: 4242}
	if _, err := Probe(context.Background(), d); err == nil || !strings.Contains(err.Error(), "prove") {
		t.Fatalf("Probe against an impostor = %v, want a refused proof", err)
	}

	redirect := httptest.NewServer(http.RedirectHandler("http://127.0.0.1:1/", http.StatusFound))
	defer redirect.Close()
	d.Port = redirect.Listener.Addr().(*net.TCPAddr).Port
	if _, err := Probe(context.Background(), d); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("Probe against a redirect = %v, want the redirect refused as an answer", err)
	}
}

func TestHealthRefusesABadNonce(t *testing.T) {
	isolate(t)
	s, _ := running(t, Config{})
	for _, n := range []string{"short", strings.Repeat("z", 32), strings.Repeat("a", 130)} {
		req, _ := http.NewRequest(http.MethodGet, s.url("/v1/health?nonce="+n), nil)
		req.Header.Set("Authorization", "Bearer "+s.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("nonce %q: %s, want 400", n, resp.Status)
		}
	}
}

// Connections past the cap wait for a slot rather than being served, and a
// waiting Accept does not stop Serve from returning.
func TestConnectionsAreCapped(t *testing.T) {
	isolate(t)
	s, stop := running(t, Config{})
	var conns []net.Conn
	for i := 0; i < maxConns; i++ {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(s.port))
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	client := &http.Client{Timeout: 300 * time.Millisecond}
	req, _ := http.NewRequest(http.MethodGet, s.url("/v1/health"), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("connection %d was served past the cap: %s", maxConns+1, resp.Status)
	}
	conns[0].Close()
	conns = conns[1:]
	client.Timeout = 5 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("after a slot freed: %v", err)
	}
	resp.Body.Close()
	for _, c := range conns {
		c.Close()
	}
	conns = nil
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// A /v1/view still queued when the daemon stops is answered 503, not with the
// empty 200 net/http sends for a handler that writes nothing.
func TestAViewQueuedAtShutdownIsRefusedNotEmpty(t *testing.T) {
	isolate(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once bool
	s, stop := running(t, Config{View: func(context.Context) (View, error) {
		if !once {
			once = true
			close(entered)
			<-release
		}
		return View{Status: json.RawMessage(viewDoc)}, nil
	}})
	get := func() chan *http.Response {
		out := make(chan *http.Response, 1)
		go func() {
			req, _ := http.NewRequest(http.MethodGet, s.url("/v1/view"), nil)
			req.Header.Set("Authorization", "Bearer "+s.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				out <- nil
				return
			}
			out <- resp
		}()
		return out
	}
	first := get()
	<-entered
	second := get()
	time.Sleep(100 * time.Millisecond) // let the second request wait on the first's computation
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	time.Sleep(100 * time.Millisecond)
	close(release)
	if r := <-first; r != nil {
		r.Body.Close()
	}
	r := <-second
	if r == nil {
		t.Fatal("the queued request got no response at all")
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("queued request at shutdown: %s, want 503", r.Status)
	}
	if err := <-stopped; err != nil {
		t.Fatalf("Serve: %v", err)
	}
}
