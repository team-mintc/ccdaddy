package daemon

import "context"

// LocalAPI is the desktop surfaces' local HTTP API, as this package sees it:
// something bound, served for the daemon's lifetime, and told about every
// status document the daemon writes.
//
// It is an interface for the reason Proxy is: the order this package owns --
// bind after the singleton, serve on the run context, stop with everything
// else -- is testable without taking a port, and nothing here depends on how
// the API answers a request. internal/localapi implements it, and imports this
// package for Status; this package never imports that one.
type LocalAPI interface {
	Port() int
	// Serve answers requests until ctx ends, and returns only once it has
	// stopped and taken its discovery file away.
	Serve(ctx context.Context) error
	// Published is called with each status document the writer actually
	// wrote -- it skips one whose content did not change -- after the write.
	// It runs on the publishing goroutine and must not block.
	Published(Status)
}

// startLocalAPI calls the hook, and turns every way it can fail to produce an
// API into "this daemon runs without one". Unlike the Codex proxy, whose port
// sessions are already pointed at, nothing depends on the local API being up:
// a desktop surface that finds no api.json says the daemon is not reachable,
// which is true. Stopping the engine over a dashboard would be the wrong trade.
func (o Options) startLocalAPI(log *Logger) LocalAPI {
	if o.StartLocalAPI == nil {
		return nil
	}
	api, err := o.StartLocalAPI(log.Printf)
	if err != nil {
		log.Printf("running without the local API: %v", err)
		return nil
	}
	if api != nil {
		log.Printf("the local API is listening on 127.0.0.1:%d", api.Port())
	}
	return api
}
