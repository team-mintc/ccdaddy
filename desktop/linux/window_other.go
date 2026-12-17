//go:build !linux || !cgo

package main

import (
	"errors"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
)

// runWindow needs GTK and WebKitGTK, which this build does not link. The pure
// parts of the program still build and test on any platform.
func runWindow(windowSpec, func([]shellpolicy.Rect) *shellpolicy.Position, func(shellpolicy.Position)) (windowResult, error) {
	return windowResult{}, errors.New("this build has no window: ccdad-desktop needs Linux, cgo, GTK 3 and WebKitGTK 4.1")
}
