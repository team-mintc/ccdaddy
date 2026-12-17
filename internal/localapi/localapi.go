// Package localapi is the daemon's local HTTP API: the one way a desktop
// surface (a tray icon, a dashboard window, a menu-bar widget) reads what the
// daemon knows.
//
// It exists only in a desktop session. The daemon starts it when
// desktop.Enabled says yes and never otherwise, so a headless machine has no
// listener and no discovery file.
//
// # Discovery
//
// The server binds 127.0.0.1 on a port the kernel picks and generates a
// 256-bit bearer token. Both, with the daemon's pid, go into api.json in the
// store (~/.ccdad/api.json), written atomically with mode 0600 and removed on
// a clean shutdown.
//
// A daemon that dies without shutting down leaves the file behind, and the pid
// in it is NOT evidence that anything is listening: pids are reused, and a
// process holding the recorded pid may be anything at all. Nor is a 200 from
// the recorded port: whatever has taken the port since can answer anything it
// likes. A client decides liveness by asking the recorded port for
// /v1/health with a fresh nonce and checking the answer's proof, an HMAC of
// the nonce keyed by the token. Only a holder of the token can compute it.
// /v1/health is the one route answered without the token, and Probe sends
// none: a probe that carried the token would hand it to whatever holds the
// port, which could then compute the proof from it. Probe does exactly this.
//
// # Defences
//
// Every request passes these checks, in this order:
//
//  1. Host must be 127.0.0.1:<port> or localhost:<port>. A page that has
//     rebound its own DNS name to 127.0.0.1 still sends its own name here, so
//     this is what refuses DNS rebinding.
//  2. A request carrying an Origin header is refused unless the origin is the
//     server's own, http://127.0.0.1:<port>, where the embedded screen runs
//     (see dashboardOrigins). No CORS header is ever written, so a browser
//     never lets another site read a response either.
//  3. The route's credential: the bearer token in the Authorization header,
//     compared in constant time; for /v1/view and /v1/events alternatively
//     the embedded screen's session id, "Authorization: Session <id>" (see
//     session.go, which also carries the CSRF reasoning); nothing for /v1/health and /app/.
//  4. The route's one method -- POST for /v1/session, GET for the rest --
//     with no request body.
//
// # The embedded screen
//
// /app/ serves internal/webui under a strict Content-Security-Policy. Shells
// open it through `ccdad app-url`, with the token in the URL fragment, and
// the page trades it for a session id at POST /v1/session.
//
// There are no write endpoints: minting a session changes nothing the daemon
// does.
package localapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
	"github.com/team-mintc/ccdaddy/internal/ccpath"
	"github.com/team-mintc/ccdaddy/internal/daemon"
)

// FileName is the discovery file's basename in the store. The daemon's layout
// owns the name, so its temp-file sweep reaches this file's leftovers.
const FileName = daemon.APIFileName

// SchemaVersion is the version of every document this package defines: the
// discovery file, the health answer and the event payloads. /v1/view serves
// `ccdad status --json`'s document, which carries its own schemaVersion.
const SchemaVersion = 1

// filePerm is the discovery file's mode. The token in it is the whole of the
// API's authentication, so nobody but the owner may read it.
const filePerm = 0o600

// Discovery is the content of api.json.
type Discovery struct {
	SchemaVersion int    `json:"schemaVersion"`
	Port          int    `json:"port"`
	Token         string `json:"token"`
	// PID is the daemon that wrote the file. It identifies, and it is never
	// liveness evidence: see the package comment.
	PID int `json:"pid"`
}

// BaseURL is where the recorded server would answer.
func (d Discovery) BaseURL() string { return "http://127.0.0.1:" + strconv.Itoa(d.Port) }

// Path is api.json in the store.
func Path() (string, error) {
	root, err := ccpath.StoreHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, FileName), nil
}

// ReadDiscovery reads api.json. A missing file is (zero, false, nil): no
// daemon with a local API has published one, or the last one shut down
// cleanly. A present file says only that one was published; Probe says
// whether it is still answering.
func ReadDiscovery() (Discovery, bool, error) {
	path, err := Path()
	if err != nil {
		return Discovery{}, false, err
	}
	data, err := atomicfile.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Discovery{}, false, nil
	}
	if err != nil {
		return Discovery{}, false, err
	}
	var d Discovery
	if err := json.Unmarshal(data, &d); err != nil {
		return Discovery{}, false, fmt.Errorf("reading %s: %w", FileName, err)
	}
	if d.SchemaVersion != SchemaVersion {
		return Discovery{}, false, fmt.Errorf("reading %s: schema version %d, this build reads %d", FileName, d.SchemaVersion, SchemaVersion)
	}
	if d.Port <= 0 || d.Port > 65535 || d.Token == "" {
		return Discovery{}, false, fmt.Errorf("reading %s: no usable port and token", FileName)
	}
	return d, true, nil
}

// Health is the /v1/health answer.
type Health struct {
	SchemaVersion int `json:"schemaVersion"`
	PID           int `json:"pid"`
	// Proof is present when the request carried a nonce: hex HMAC-SHA256 of
	// the nonce, keyed by the token.
	Proof string `json:"proof,omitempty"`
}

// probeTimeout bounds Probe. A loopback answer takes microseconds; two
// seconds means nothing is there.
const probeTimeout = 2 * time.Second

// Probe is the liveness check a client makes before trusting api.json: a
// GET /v1/health?nonce=... against the recorded port, WITHOUT the token, whose
// answer must carry the proof for that nonce and the recorded pid. Nil means
// the daemon that wrote d is serving. Redirects are not followed.
func Probe(ctx context.Context, d Discovery) (Health, error) {
	client := &http.Client{
		Timeout:       probeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Health{}, err
	}
	nonce := hex.EncodeToString(raw)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.BaseURL()+"/v1/health?nonce="+nonce, nil)
	if err != nil {
		return Health{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Health{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil {
		return Health{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Health{}, fmt.Errorf("127.0.0.1:%d answered %s", d.Port, resp.Status)
	}
	var h Health
	if err := json.Unmarshal(body, &h); err != nil {
		return Health{}, fmt.Errorf("127.0.0.1:%d answered something that is not a health document: %w", d.Port, err)
	}
	if !hmac.Equal([]byte(h.Proof), []byte(proof(d.Token, nonce))) {
		return h, fmt.Errorf("127.0.0.1:%d could not prove it holds the token %s records", d.Port, FileName)
	}
	if h.PID != d.PID {
		return h, fmt.Errorf("127.0.0.1:%d is served by pid %d, not the pid %d %s records", d.Port, h.PID, d.PID, FileName)
	}
	return h, nil
}
