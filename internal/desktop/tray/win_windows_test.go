//go:build windows

package tray

import (
	"testing"
	"unsafe"
)

// TestWin32StructsHaveTheirCLayout pins the hand-written Win32 structures to
// the sizes the C headers give on both 64-bit targets. A field added, dropped
// or retyped moves every offset after it, and Shell_NotifyIconW would then
// read garbage without failing.
func TestWin32StructsHaveTheirCLayout(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("the release targets are 64-bit")
	}
	var nid notifyIconData
	for _, tt := range []struct {
		name      string
		got, want uintptr
	}{
		{"NOTIFYICONDATAW", unsafe.Sizeof(nid), 976},
		{"NOTIFYICONDATAW.hIcon", unsafe.Offsetof(nid.Icon), 32},
		{"NOTIFYICONDATAW.guidItem", unsafe.Offsetof(nid.GUIDItem), 952},
		{"WNDCLASSEXW", unsafe.Sizeof(wndClassEx{}), 80},
		{"MSG", unsafe.Sizeof(msg{}), 48},
	} {
		if tt.got != tt.want {
			t.Errorf("%s = %d, want %d", tt.name, tt.got, tt.want)
		}
	}
}
