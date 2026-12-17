//go:build windows

package autostart

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// The real Run key is never touched: every test here points runKey at a
// scratch key under HKCU\Software and deletes it afterwards.
func scratchRunKey(t *testing.T) {
	t.Helper()
	path := `Software\ccdad-test\` + strings.NewReplacer("/", "_", `\`, "_").Replace(t.Name())
	old := runKey
	runKey = path
	t.Cleanup(func() {
		runKey = old
		_ = registry.DeleteKey(registry.CURRENT_USER, path)
		_ = registry.DeleteKey(registry.CURRENT_USER, `Software\ccdad-test`)
	})
}

func TestRunKeyEnableDisable(t *testing.T) {
	scratchRunKey(t)
	var m Manager = RunKey{}
	if on, err := m.Registered(); err != nil || on {
		t.Fatalf("Registered before Enable = %v, %v", on, err)
	}
	if changed, err := m.Disable(); err != nil || changed {
		t.Fatalf("Disable with no key = %v, %v; want no change", changed, err)
	}
	exe := `C:\Program Files\ccdad\ccdad.exe`
	if changed, err := m.Enable(exe); err != nil || !changed {
		t.Fatalf("Enable = %v, %v", changed, err)
	}
	if v, ok, err := readRun(); err != nil || !ok || v != WindowsCommand(exe) {
		t.Fatalf("the value is %q (%v, %v), want %q", v, ok, err, WindowsCommand(exe))
	}
	if changed, err := m.Enable(exe); err != nil || changed {
		t.Errorf("a second Enable = %v, %v; want no change", changed, err)
	}
	if changed, err := m.Disable(); err != nil || !changed {
		t.Errorf("Disable = %v, %v; want a change", changed, err)
	}
	if on, err := m.Registered(); err != nil || on {
		t.Errorf("Registered after Disable = %v, %v", on, err)
	}
	if _, err := m.Enable(exe); err != nil {
		t.Fatal(err)
	}
	if owned, err := m.Owned(); err != nil || !owned {
		t.Errorf("Owned after Enable = %v, %v", owned, err)
	}
	if changed, err := m.Remove(); err != nil || !changed {
		t.Errorf("Remove = %v, %v; want a change", changed, err)
	}
}
