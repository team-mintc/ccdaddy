//go:build windows

package autostart

import (
	"errors"

	"golang.org/x/sys/windows/registry"
)

// runKey is the per-user Run key. A package var so a test can point it at a
// scratch key rather than at the real one of whoever runs the suite.
var runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// runValue is the value's name under runKey.
const runValue = "ccdad"

// RunKey is the Windows login item: one string value under HKCU's Run key,
// which Explorer starts at every logon of this user.
type RunKey struct{}

// Where names the value.
func (RunKey) Where() string { return `HKCU\` + runKey + `\` + runValue }

// Registered reports whether the value exists.
func (RunKey) Registered() (bool, error) {
	_, ok, err := readRun()
	return ok, err
}

// Enable writes the value for exe.
func (RunKey) Enable(exe string) (bool, error) {
	want := WindowsCommand(exe)
	if have, ok, err := readRun(); err != nil {
		return false, err
	} else if ok && have == want {
		return false, nil
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return false, err
	}
	defer key.Close()
	return true, key.SetStringValue(runValue, want)
}

// Disable deletes the value.
func (RunKey) Disable() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer key.Close()
	err = key.DeleteValue(runValue)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Owned is Registered: there is no machine-wide entry of ccdad's on Windows.
func (r RunKey) Owned() (bool, error) { return r.Registered() }

// Remove is Disable, for the same reason.
func (r RunKey) Remove() (bool, error) { return r.Disable() }

func readRun() (string, bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer key.Close()
	v, _, err := key.GetStringValue(runValue)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// NewSystem is this machine's login item.
func NewSystem(func(string) string, string) (Manager, error) { return RunKey{}, nil }
