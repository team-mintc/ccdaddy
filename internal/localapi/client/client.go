// Package client is how a desktop shell written in Go -- the tray today, a
// window or a widget helper later -- talks to the daemon's local API. There is
// one of these so that no shell grows its own idea of how to find the daemon,
// what proves it is the daemon, or what the view document looks like.
//
// A client never trusts api.json on its own say-so. Connect reads the file and
// then asks the recorded port to prove it holds the recorded token
// (localapi.Probe, the /v1/health nonce proof) before it sends that token
// anywhere: a recorded pid can belong to anything by now, and a bare 200 from
// the recorded port can come from whatever took the port since.
package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/team-mintc/ccdaddy/internal/localapi"
)

// ErrNoDaemon is Connect's answer when no api.json exists: no daemon with a
// local API is running, or the last one shut down cleanly.
var ErrNoDaemon = errors.New("no running daemon has published a local API (" + localapi.FileName + " is absent)")

// maxViewBytes bounds a /v1/view body. A fleet of a hundred accounts is well
// under a megabyte; anything near this is not the daemon.
const maxViewBytes = 8 << 20

// maxEventLine bounds one line of the event stream.
const maxEventLine = 64 << 10

// viewTimeout bounds one /v1/view request. The daemon computes the document
// from local files; thirty seconds means it is wedged.
const viewTimeout = 30 * time.Second

// headerTimeout bounds the wait for any response's headers, the event
// stream's included: the server sends them before it computes or waits for
// anything.
const headerTimeout = 10 * time.Second

// streamIdle is how long the event stream may go without a single line before
// the client gives up on it. The server writes a heartbeat every
// localapi.DefaultHeartbeat, so three missed in a row is a daemon that has
// stopped (SIGSTOP, a wedged loop), and a shell that kept waiting would show
// the last state as current indefinitely.
const streamIdle = 3 * localapi.DefaultHeartbeat

// Client is a connection to one proven daemon. It holds that daemon's port and
// token; a daemon that restarts publishes new ones, and the caller connects
// again (Watch does).
type Client struct {
	d    localapi.Discovery
	http *http.Client
	// idle is streamIdle; a test shortens it.
	idle time.Duration
}

// Connect discovers the daemon and proves it. It returns ErrNoDaemon when
// there is no discovery file, and an error naming the failed proof when the
// file is stale.
func Connect(ctx context.Context) (*Client, error) {
	d, ok, err := localapi.ReadDiscovery()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNoDaemon
	}
	return ConnectTo(ctx, d)
}

// ConnectTo proves the daemon d describes and returns a client for it.
func ConnectTo(ctx context.Context, d localapi.Discovery) (*Client, error) {
	if _, err := localapi.Probe(ctx, d); err != nil {
		return nil, fmt.Errorf("%s is stale: %w", localapi.FileName, err)
	}
	return &Client{
		d: d,
		http: &http.Client{
			// No proxy: the daemon is on loopback, and a proxy setting is no
			// reason to route the token through anything.
			Transport: &http.Transport{ResponseHeaderTimeout: headerTimeout},
			// Never follow a redirect. The token rides on every request, and
			// net/http carries Authorization across a redirect to the same
			// host on another port.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		idle: streamIdle,
	}, nil
}

// PID is the proven daemon's pid.
func (c *Client) PID() int { return c.d.PID }

func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.d.BaseURL()+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.d.Token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, refusal(path, resp)
	}
	return resp, nil
}

// refusal turns a non-200 into an error carrying the server's own reason.
func refusal(path string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	var doc struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &doc) == nil && doc.Error != "" {
		return fmt.Errorf("%s: %s: %s", path, resp.Status, doc.Error)
	}
	return fmt.Errorf("%s: %s", path, resp.Status)
}

// View fetches and decodes /v1/view.
func (c *Client) View(ctx context.Context) (View, error) {
	ctx, cancel := context.WithTimeout(ctx, viewTimeout)
	defer cancel()
	resp, err := c.get(ctx, "/v1/view")
	if err != nil {
		return View{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxViewBytes+1))
	if err != nil {
		return View{}, err
	}
	if len(body) > maxViewBytes {
		return View{}, fmt.Errorf("/v1/view: the document is larger than %d bytes", maxViewBytes)
	}
	return DecodeView(body)
}

// Events opens /v1/events and returns the stream. The stream ends -- the
// channel closes -- when ctx ends, the daemon shuts down, or the connection
// fails; Err then says which. Heartbeat comments are consumed here and never
// delivered.
func (c *Client) Events(ctx context.Context) (*Stream, error) {
	resp, err := c.get(ctx, "/v1/events")
	if err != nil {
		return nil, err
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		resp.Body.Close()
		return nil, fmt.Errorf("/v1/events: answered %q, not an event stream", ct)
	}
	out := make(chan localapi.Event)
	s := &Stream{C: out, done: make(chan struct{})}
	go s.read(ctx, resp.Body, out, c.idle)
	return s, nil
}

// Stream is an open event stream.
type Stream struct {
	// C delivers each event, and closes when the stream ends.
	C    <-chan localapi.Event
	done chan struct{}
	err  error
}

// Err is why the stream ended. It is valid only after C has closed.
func (s *Stream) Err() error {
	<-s.done
	return s.err
}

func (s *Stream) read(ctx context.Context, body io.ReadCloser, out chan<- localapi.Event, idle time.Duration) {
	defer close(s.done)
	defer close(out)
	defer body.Close()
	// A reader blocked on the body does not see ctx or the clock; closing the
	// body wakes it for both.
	stop := context.AfterFunc(ctx, func() { body.Close() })
	defer stop()
	var silent atomic.Bool
	watchdog := time.AfterFunc(idle, func() { silent.Store(true); body.Close() })
	defer watchdog.Stop()

	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 4<<10), maxEventLine)
	var data []string
	for sc.Scan() {
		watchdog.Reset(idle)
		line := sc.Text()
		switch {
		case line == "":
			if len(data) == 0 {
				continue
			}
			ev, err := decodeEvent(strings.Join(data, "\n"))
			data = data[:0]
			if err != nil {
				s.err = err
				return
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				s.err = ctx.Err()
				return
			}
		case strings.HasPrefix(line, ":"):
			// A comment: the connect line or a heartbeat.
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		// "event:" names the kind, which the data repeats; anything else is a
		// field this client does not use.
	}
	switch {
	case ctx.Err() != nil:
		s.err = ctx.Err()
	case silent.Load():
		s.err = fmt.Errorf("/v1/events: nothing from the daemon for %v", idle)
	case sc.Err() != nil:
		s.err = sc.Err()
	default:
		s.err = io.EOF
	}
}

func decodeEvent(data string) (localapi.Event, error) {
	var doc struct {
		SchemaVersion int `json:"schemaVersion"`
		localapi.Event
	}
	if err := json.Unmarshal([]byte(data), &doc); err != nil {
		return localapi.Event{}, fmt.Errorf("/v1/events: an event that is not JSON: %w", err)
	}
	if doc.SchemaVersion != localapi.SchemaVersion {
		return localapi.Event{}, fmt.Errorf("/v1/events: schema version %d, this build reads %d", doc.SchemaVersion, localapi.SchemaVersion)
	}
	return doc.Event, nil
}
