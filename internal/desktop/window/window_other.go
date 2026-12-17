//go:build !windows

package window

// Run is the Windows window. Elsewhere `ccdad app` hands the request to the
// platform's own shell and never calls this.
func Run(Options) error { return ErrUnsupported }
