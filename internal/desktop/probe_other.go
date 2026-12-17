//go:build !linux && !darwin && !windows

package desktop

import "runtime"

// Probe on a platform with no desktop detection reports only the OS, which
// Detect answers false for.
func Probe() Input {
	return Input{OS: runtime.GOOS}
}
