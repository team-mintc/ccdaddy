package localapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The embedded screen's session.
//
// The shell opens /app/#t=<token>. The fragment never leaves the web view --
// it is not part of the request line, so it is in no server log and no
// Referer -- and the page trades it, once, for a session:
//
//	POST /v1/session   Authorization: Bearer <token>
//	-> 200 {"schemaVersion":1,"session":"<id>"}
//
// then forgets the token and clears the fragment. From then on it sends
//
//	Authorization: Session <id>
//
// on GET /v1/view and GET /v1/events; the event stream is read with fetch
// rather than EventSource, which could not send the header.
//
// Why a header and not a cookie. A cookie is ambient: the browser attaches it
// by itself, and on loopback that is the whole problem. Cookies are scoped by
// host and not by port, and for an IP-address host SameSite treats every
// port as the same site, so a cookie set by this daemon is attached to
// requests the web view makes to ANY 127.0.0.1 port -- an old window still
// polling the port a previous daemon had, which another program now holds,
// would hand that program a live session. A header is sent only by the
// script that holds the id, only to the origin it fetches from, and nothing
// in the web view's storage remembers it.
//
// The same property closes CSRF: no request another page can make carries a
// credential it does not know. The Origin check in the guard still refuses
// any cross-origin request outright.
//
// Why a session and not the token. The id is a narrower credential: it opens
// the two read routes and nothing else (a write endpoint, when one exists,
// demands the bearer token), it cannot mint further sessions, it ends with the
// daemon, after sessionIdle without use and sessionMaxAge after it was
// minted, and the oldest is evicted past maxSessions -- each of which also
// ends an event stream it opened. The screen then sets its title to the
// reopen signal, and the shell opens a fresh URL (see internal/webui).

// maxSessions bounds the table. A window, a popover and a widget are three; a
// shell that mints a session on every open would otherwise grow it for the
// daemon's whole lifetime. The oldest is dropped first.
const maxSessions = 32

const sessionBytes = 32

// sessionIdle and sessionMaxAge bound one session. The screen re-reads the
// view every 30 seconds while it is shown, and an open event stream counts as
// use at every heartbeat, so idle means the window has been closed or hidden
// that long; the absolute bound is a day.
const (
	sessionIdle   = 8 * time.Hour
	sessionMaxAge = 24 * time.Hour
)

// sessionScheme is the Authorization scheme a session id is sent under.
const sessionScheme = "Session "

// sessions is the server-side table. Keys are SHA-256 of the id, so a map
// lookup's timing says nothing about any live id, and the table never holds a
// value a heap dump could replay.
type sessions struct {
	now func() time.Time // nil means time.Now

	mu    sync.Mutex
	ids   map[[sha256.Size]byte]*session
	order [][sha256.Size]byte // oldest first
}

type session struct {
	minted, used time.Time
	// ended is closed when the session is evicted or found expired, which
	// ends any event stream it opened.
	ended chan struct{}
}

func (t *sessions) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// drop forgets one session and ends its streams. The caller holds mu.
func (t *sessions) drop(key [sha256.Size]byte) {
	if ss, ok := t.ids[key]; ok {
		close(ss.ended)
		delete(t.ids, key)
	}
}

func (t *sessions) mint() (string, error) {
	raw := make([]byte, sessionBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)
	key := sha256.Sum256([]byte(id))
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ids == nil {
		t.ids = map[[sha256.Size]byte]*session{}
	}
	live := t.order[:0]
	for _, k := range t.order {
		if _, ok := t.ids[k]; ok {
			live = append(live, k)
		}
	}
	t.order = live
	for len(t.order) >= maxSessions {
		t.drop(t.order[0])
		t.order = t.order[1:]
	}
	t.ids[key] = &session{minted: now, used: now, ended: make(chan struct{})}
	t.order = append(t.order, key)
	return id, nil
}

// use reports whether id names a live session, counts this as its use, and
// returns the channel that closes when the session ends. An expired session
// is forgotten on the spot.
func (t *sessions) use(id string) (<-chan struct{}, bool) {
	if len(id) != 2*sessionBytes {
		return nil, false
	}
	key := sha256.Sum256([]byte(id))
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	ss, ok := t.ids[key]
	if !ok {
		return nil, false
	}
	if now.Sub(ss.used) >= sessionIdle || now.Sub(ss.minted) >= sessionMaxAge {
		t.drop(key)
		return nil, false
	}
	ss.used = now
	return ss.ended, true
}

// sessionOf is the session id a request presents, or "".
func sessionOf(h http.Header) string {
	vals := h.Values("Authorization")
	if len(vals) != 1 {
		return ""
	}
	id, ok := strings.CutPrefix(vals[0], sessionScheme)
	if !ok {
		return ""
	}
	return id
}

// sessionDoc is POST /v1/session's answer.
type sessionDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	Session       string `json:"session"`
}

// serveSession trades the bearer token, already checked by the guard, for a
// session id.
func (s *Server) serveSession(w http.ResponseWriter) {
	id, err := s.sessions.mint()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not generate a session")
		return
	}
	writeJSON(w, http.StatusOK, sessionDoc{SchemaVersion: SchemaVersion, Session: id})
}
