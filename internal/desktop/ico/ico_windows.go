//go:build windows

package ico

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
	procGetSystemMetricsForDpi   = user32.NewProc("GetSystemMetricsForDpi")
)

const (
	smCxIcon   = 11
	smCxSmIcon = 49

	// iconVersion is the format CreateIconFromResourceEx is told the bytes
	// are in: 3.0, which covers both BMP and PNG images.
	iconVersion = 0x00030000
)

// SmallSize is the system's small icon size (SM_CXSMICON) at dpi: what the
// notification area and a title bar draw.
func SmallSize(dpi uint32) int { return metric(smCxSmIcon, dpi) }

// LargeSize is the system's icon size (SM_CXICON) at dpi: what Alt+Tab and the
// taskbar draw.
func LargeSize(dpi uint32) int { return metric(smCxIcon, dpi) }

// metric asks for a size at a given DPI. Windows before 10 version 1607 has
// no GetSystemMetricsForDpi; there the process cannot be per-monitor v2
// aware either, and the plain metric is the one at the DPI it runs at.
func metric(index uintptr, dpi uint32) int {
	if dpi != 0 && procGetSystemMetricsForDpi.Find() == nil {
		if v, _, _ := procGetSystemMetricsForDpi.Call(index, uintptr(dpi)); v != 0 {
			return int(v)
		}
	}
	v, _, _ := procGetSystemMetrics.Call(index)
	return int(v)
}

// Handle makes an icon of size x size pixels from the image. The caller owns
// the handle and frees it with Destroy.
func (im Image) Handle(size int) (windows.Handle, error) {
	if len(im.Data) == 0 {
		return 0, errors.New("an empty .ico image")
	}
	h, _, err := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&im.Data[0])), uintptr(len(im.Data)),
		1, iconVersion, uintptr(size), uintptr(size), 0)
	if h == 0 {
		return 0, fmt.Errorf("CreateIconFromResourceEx: %w", err)
	}
	return windows.Handle(h), nil
}

// Destroy frees an icon Handle made.
func Destroy(h windows.Handle) {
	if h != 0 {
		procDestroyIcon.Call(uintptr(h))
	}
}
