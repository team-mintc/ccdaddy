//go:build !linux && !windows

package autostart

import (
	"fmt"
	"runtime"
)

// NewSystem has no login item to offer here. On macOS Ccdad.app registers its
// own, and `ccdad tray` does not run.
func NewSystem(func(string) string, string) (Manager, error) {
	if runtime.GOOS == "darwin" {
		return nil, fmt.Errorf("%w: on macOS, Ccdad.app registers its own login item", ErrUnsupported)
	}
	return nil, fmt.Errorf("%w (%s)", ErrUnsupported, runtime.GOOS)
}
