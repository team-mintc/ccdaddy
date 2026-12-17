//go:build windows

package cli

import (
	"os"
	"syscall"
)

// A console's Ctrl-C and its closing reach every process attached to it, the
// child included, and a process cannot be sent a signal here anyway, so both
// are only held. See signalRelay.
var (
	heldSignals    = []os.Signal{os.Interrupt, syscall.SIGTERM}
	relayedSignals []os.Signal
)
