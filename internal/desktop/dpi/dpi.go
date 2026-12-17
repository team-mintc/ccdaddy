// Package dpi is how the Windows shells (the tray and the app window) learn
// and follow the monitor's scale. Both declare the same process awareness
// and read a window's DPI the same way, so the steps live here once.
//
// This file is pure and builds everywhere; dpi_windows.go talks to the
// system. Nothing here runs unless a shell calls it.
package dpi

// Default is the DPI at 100% scale, which Windows assumes when it reports
// nothing better.
const Default = 96

// FromWParam is the new DPI WM_DPICHANGED carries: the high word of wParam
// (the low word is the same value for the other axis).
func FromWParam(wParam uintptr) uint32 { return uint32(wParam>>16) & 0xFFFF }
