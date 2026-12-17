package cli

import (
	"os"
	"os/signal"
	"slices"
)

// signalRelay keeps the signals a terminal or a service manager sends from
// ending ccdad while the claude it started runs. Go ends a process on SIGINT,
// SIGTERM or SIGHUP without running deferred calls, and `run` and `probe`
// carry the session's grant back into the store, and give its hold back, in
// deferred calls: a closed terminal tab or a Ctrl-C left the account's stored
// login held until it was logged in again. Held, ccdad waits for its child as
// any wrapper does and the defers run once it has gone.
//
// A signal the child gets from its own process group -- the terminal's
// Ctrl-C -- is only held here, not sent on: sent twice, Claude Code would
// read a second Ctrl-C. One that names ccdad alone (relayedSignals) is sent
// on to the child, which decides what it means.
type signalRelay struct {
	ch    chan os.Signal
	child chan *os.Process
	done  chan struct{}
}

func relaySignals() *signalRelay {
	r := &signalRelay{
		ch:    make(chan os.Signal, 4),
		child: make(chan *os.Process, 1),
		done:  make(chan struct{}),
	}
	// Not a signal ccdad was started ignoring -- `nohup ccdad run` -- which
	// Notify would turn back on for the child it execs.
	var sigs []os.Signal
	for _, sig := range append(slices.Clone(heldSignals), relayedSignals...) {
		if !signal.Ignored(sig) {
			sigs = append(sigs, sig)
		}
	}
	if len(sigs) > 0 {
		signal.Notify(r.ch, sigs...)
	}
	go func() {
		var p *os.Process
		for {
			select {
			case p = <-r.child:
			case sig := <-r.ch:
				if p != nil && slices.Contains(relayedSignals, sig) {
					_ = p.Signal(sig)
				}
			case <-r.done:
				return
			}
		}
	}()
	return r
}

// to names the child signals are sent on to.
func (r *signalRelay) to(p *os.Process) { r.child <- p }

func (r *signalRelay) stop() {
	signal.Stop(r.ch)
	close(r.done)
}
