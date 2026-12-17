//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// heldSignals reach the child from its own process group as well; relayed
// ones may name ccdad alone. See signalRelay.
var (
	heldSignals    = []os.Signal{os.Interrupt}
	relayedSignals = []os.Signal{syscall.SIGTERM, syscall.SIGHUP}
)
