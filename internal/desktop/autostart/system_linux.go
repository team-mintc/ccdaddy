//go:build linux

package autostart

// NewSystem is this machine's login item: the XDG entry, resolved from the
// environment and the home directory.
func NewSystem(getenv func(string) string, home string) (Manager, error) {
	return NewXDG(getenv, home), nil
}
