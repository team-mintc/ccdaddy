//go:build !windows && !linux

package tray

import (
	"fmt"
	"io/fs"
	"runtime"
)

// NewBackend has nothing to offer here. On macOS the menu bar belongs to
// Ccdad.app, which reads the same local API; a second icon from the CLI
// would be a duplicate, not a fallback.
func NewBackend(fs.FS) (Backend, error) {
	if runtime.GOOS == "darwin" {
		return nil, fmt.Errorf("%w: the macOS menubar is provided by Ccdad.app", ErrUnsupported)
	}
	return nil, fmt.Errorf("%w (%s)", ErrUnsupported, runtime.GOOS)
}
