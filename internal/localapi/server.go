package localapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
	"github.com/team-mintc/ccdaddy/internal/daemon"
)

// Bounds on what one client may cost the daemon. A loopback client is the
// user's own software, but it is software, and a runaway one must not be able
// to hold the daemon's memory or goroutines.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	idleTimeout       = 60 * time.Second
	// writeTimeout bounds every response, refusals included, from the moment
	// its request was read. The event stream pushes the deadline forward
	// before each write, since its response never ends, and /v1/view restarts
	// it once the document is computed.
	writeTimeout   = 30 * time.Second
	maxHeaderBytes = 8 << 10
	// maxConns caps open connections, authenticated or not, so a local
	// process without the token cannot spend the daemon's descriptors.
	maxConns = 64
	// maxSubscribers caps open event streams. A tray, a window and a widget
	// is three; anything near this many is a client that does not close them.
	maxSubscribers = 16
	// subscriberBuffer is how many events one stream may fall behind before it
	// is dropped. A client that far behind reconnects and re-reads /v1/view,
	// which is better than a stream that silently skips a switch.
	subscriberBuffer = 32
	// shutdownGrace bounds the wait for in-flight responses on shutdown.
	shutdownGrace = 5 * time.Second
	// tokenBytes is 256 bits of token.
	tokenBytes = 32
)

// DefaultHeartbeat keeps an idle stream's connection visibly alive, and lets
// a write to a client that went away fail within one interval. It is
// exported because a client needs it too: a stream silent for several of
// these is a daemon that stopped answering, not a quiet one.
const DefaultHeartbeat = 15 * time.Second

// Config is what the daemon hands the server.
type Config struct {
	// View produces what /v1/view serves: the status document, and the notices
	// a terminal would have printed beside it. The daemon's composition root
	// passes the computation `ccdad status --json` runs, so the API, the
	// terminal dashboard and the MCP read tools read one computation. ctx is
	// the request's.
	View func(ctx context.Context) (status []byte, notices []string, err error)
	// Logf records what the server decided. Nil discards.
	Logf func(format string, a ...any)
	// Heartbeat is the event stream's idle comment interval. Zero means 15s.
	Heartbeat time.Duration
}

// Server is a bound, published local API. Start makes one; Serve runs it until
// its context ends and then takes the discovery file away.
type Server struct {
	cfg   Config
	ln    net.Listener
	port  int
	token string
	pid   int
	path  string

	// viewMu serialises /v1/view. The computation reads the store and the
	// cache; two clients asking at once should share the machine's disk, not
	// race each other through it.
	viewMu sync.Mutex

	hub hub

	// events turns published documents into events. It is touched only from
	// the daemon's publish path, which is one goroutine.
	events tracker
}

// Start binds 127.0.0.1 on a kernel-chosen port, generates the token and
// writes api.json. On any error nothing is left listening and nothing is
// written.
func Start(cfg Config) (*Server, error) {
	if cfg.View == nil {
		return nil, errors.New("localapi: no view function")
	}
	path, err := Path()
	if err != nil {
		return nil, err
	}
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generating the local API token: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("binding the local API: %w", err)
	}
	s := &Server{
		cfg:   cfg,
		ln:    newLimitListener(ln, maxConns),
		port:  ln.Addr().(*net.TCPAddr).Port,
		token: hex.EncodeToString(raw),
		pid:   os.Getpid(),
		path:  path,
	}
	if err := s.publish(); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return s, nil
}

// Port is the bound port.
func (s *Server) Port() int { return s.port }

func (s *Server) discovery() Discovery {
	return Discovery{SchemaVersion: SchemaVersion, Port: s.port, Token: s.token, PID: s.pid}
}

// publish writes api.json. It replaces whatever a previous daemon left there,
// stale or not: the singleton says this process is the only daemon, so a file
// naming any other one is necessarily stale.
func (s *Server) publish() error {
	data, err := json.MarshalIndent(s.discovery(), "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := atomicfile.WriteFile(s.path, data, filePerm); err != nil {
		return fmt.Errorf("writing %s: %w", FileName, err)
	}
	return nil
}

// unpublish removes api.json, but only while it is still this server's. A file
// that names another token was written by someone else and is not ours to
// delete.
func (s *Server) unpublish() error {
	data, err := atomicfile.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var d Discovery
	if json.Unmarshal(data, &d) != nil || d.Token != s.token {
		return nil
	}
	return atomicfile.Remove(s.path)
}

// Serve answers requests until ctx ends, then closes every event stream, waits
// up to shutdownGrace for responses in flight, and removes api.json. It
// returns only after all of that.
func (s *Server) Serve(ctx context.Context) error {
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// Every request context ends with the daemon's, which is what ends an
		// event stream on shutdown: http.Server.Shutdown does not cancel the
		// requests it waits for.
		BaseContext: func(net.Listener) context.Context { return ctx },
		// Without this, net/http answers `OPTIONS *` itself, before ServeHTTP,
		// and so before the guard.
		DisableGeneralOptionsHandler: true,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(s.ln) }()

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errc:
		// The listener failed on its own. Fall through to the same cleanup.
	}
	s.hub.close()
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		serveErr = errors.Join(serveErr, srv.Close())
	}
	if serveErr == nil {
		serveErr = <-errc
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, s.unpublish())
}

// Published is told about every status document the daemon writes, and turns
// it into the events the stream pushes.
func (s *Server) Published(st daemon.Status) {
	for _, ev := range s.events.next(st) {
		s.hub.publish(ev)
	}
}

// dashboardOrigins is the ONE place a browser origin is admitted. It is empty:
// nothing this server serves runs in a browser yet, so every request that
// carries an Origin is cross-origin and refused. The embedded dashboard, when
// it exists, is served from this listener and adds its own origin here.
func (s *Server) dashboardOrigins() []string { return nil }

func (s *Server) logf(format string, a ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, a...)
	}
}

// ServeHTTP is the guard every request passes, then the router.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")

	if !s.hostAllowed(r.Host) {
		writeError(w, http.StatusForbidden, "host not allowed")
		return
	}
	if !s.originAllowed(r.Header) {
		writeError(w, http.StatusForbidden, "cross-origin requests are not allowed")
		return
	}
	// /v1/health is the one route answered without the token, and that is what
	// makes its proof worth anything: a client probing a port it is not yet
	// sure of must not hand the token to whatever answers there, or an
	// impostor could compute the proof from the token it was just sent. It
	// reveals the pid, which `ps` shows anyone, and an HMAC of the client's
	// own nonce.
	public := r.URL.Path == "/v1/health"
	if !public && !s.authorized(r.Header) {
		h.Set("WWW-Authenticate", `Bearer realm="ccdad"`)
		writeError(w, http.StatusUnauthorized, "missing or wrong bearer token")
		return
	}
	if r.Method != http.MethodGet {
		h.Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "only GET is served")
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
		writeError(w, http.StatusRequestEntityTooLarge, "a GET carries no body")
		return
	}

	switch r.URL.Path {
	case "/v1/health":
		s.serveHealth(w, r)
	case "/v1/view":
		s.serveView(w, r)
	case "/v1/events":
		s.serveEvents(w, r)
	default:
		writeError(w, http.StatusNotFound, "no such endpoint")
	}
}

// hostAllowed accepts exactly the two names that mean this listener. Anything
// else -- a rebinding attacker's own domain, a LAN address, ::1 for a server
// that never bound it -- is refused.
func (s *Server) hostAllowed(host string) bool {
	port := strconv.Itoa(s.port)
	return host == "127.0.0.1:"+port || strings.EqualFold(host, "localhost:"+port)
}

// originAllowed refuses any request that carries an Origin header naming an
// origin this server does not serve. A request with no Origin at all is not a
// cross-origin browser fetch, and is left to the token.
func (s *Server) originAllowed(h http.Header) bool {
	vals, present := h["Origin"]
	if !present {
		return true
	}
	if len(vals) != 1 {
		return false
	}
	for _, o := range s.dashboardOrigins() {
		if vals[0] == o {
			return true
		}
	}
	return false
}

// authorized compares the bearer token in constant time. The token's length is
// fixed and public, so only its bytes need protecting.
func (s *Server) authorized(h http.Header) bool {
	vals := h.Values("Authorization")
	if len(vals) != 1 {
		return false
	}
	got, ok := strings.CutPrefix(vals[0], "Bearer ")
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

// serveHealth answers the liveness check. With a nonce it also proves the
// server holds the token, so a client that probes a recorded port learns
// whether the daemon that wrote api.json is the one answering, not merely
// that something answered 200.
func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) {
	h := Health{SchemaVersion: SchemaVersion, PID: s.pid}
	if nonce := r.URL.Query().Get("nonce"); nonce != "" {
		if !validNonce(nonce) {
			writeError(w, http.StatusBadRequest, "nonce must be 32 to 128 hex digits")
			return
		}
		h.Proof = proof(s.token, nonce)
	}
	writeJSON(w, http.StatusOK, h)
}

// View is the /v1/view document.
type View struct {
	SchemaVersion int `json:"schemaVersion"`
	// Status is the document `ccdad status --json` prints, with its own
	// schemaVersion inside.
	Status json.RawMessage `json:"status"`
	// Notices are the sentences that command writes to stderr beside it: a
	// login held back, a cache that could not be read. Never null.
	Notices []string `json:"notices"`
}

func (s *Server) serveView(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.viewMu.Lock()
	// A client that gave up while it queued costs nothing more.
	if ctx.Err() != nil {
		s.viewMu.Unlock()
		// Without a body net/http would send an empty 200. A client that
		// left never reads this; one still connected during shutdown does.
		writeError(w, http.StatusServiceUnavailable, "the request was cancelled before the view was computed")
		return
	}
	status, notices, err := s.cfg.View(ctx)
	s.viewMu.Unlock()
	// The write deadline started when the request was read; the time spent
	// queued and computing is not the client's to lose.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeTimeout))
	if err != nil {
		s.logf("local API: /v1/view: %v", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if notices == nil {
		notices = []string{}
	}
	writeJSON(w, http.StatusOK, View{SchemaVersion: SchemaVersion, Status: status, Notices: notices})
}

// serveEvents is the event stream. It returns when the client goes away, when
// the daemon shuts down, or when the client falls too far behind -- and in
// every case it unsubscribes first, so a stream never outlives its handler.
func (s *Server) serveEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	ch, ok := s.hub.subscribe(maxSubscribers)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "too many event streams open")
		return
	}
	defer s.hub.release(ch)

	heartbeat := s.cfg.Heartbeat
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeat
	}
	// A write to a client that stopped reading blocks until this deadline,
	// which is what bounds a stuck stream's goroutine.
	write := func(b []byte) bool {
		if err := rc.SetWriteDeadline(time.Now().Add(heartbeat + writeTimeout)); err != nil {
			return false
		}
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if !write([]byte(": connected\n\n")) {
		return
	}

	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			if !write(ev.frame()) {
				return
			}
		case <-tick.C:
			if !write([]byte(": heartbeat\n\n")) {
				return
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		http.Error(w, "encoding failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

// errorDoc is every refusal's body.
type errorDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	Error         string `json:"error"`
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, errorDoc{SchemaVersion: SchemaVersion, Error: msg})
}

// proofLabel separates the health proof from any other use of the token.
const proofLabel = "ccdad-localapi-health\x00"

// proof is HMAC-SHA256 of the nonce, keyed by the token, in hex. Only a holder
// of the token can compute it.
func proof(token, nonce string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(proofLabel + nonce))
	return hex.EncodeToString(m.Sum(nil))
}

func validNonce(n string) bool {
	if len(n) < 32 || len(n) > 128 {
		return false
	}
	_, err := hex.DecodeString(n)
	return err == nil
}

// limitListener caps how many accepted connections are open at once. Accept
// waits for a slot rather than accepting and dropping, and Close releases a
// waiting Accept so Serve can return.
type limitListener struct {
	net.Listener
	slots     chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newLimitListener(ln net.Listener, n int) *limitListener {
	return &limitListener{Listener: ln, slots: make(chan struct{}, n), done: make(chan struct{})}
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.slots }}, nil
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

// CloseWrite passes through, so net/http can half-close the connection after
// refusing a request whose body it did not read, as it does on a bare
// *net.TCPConn.
func (c *limitConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
