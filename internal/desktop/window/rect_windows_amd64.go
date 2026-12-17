package window

import "unsafe"

// rectArg is a RECT passed BY VALUE to a COM method. The x64 calling
// convention passes a 16-byte struct by reference, so the argument is its
// address.
func rectArg(r *rect) []uintptr { return []uintptr{uintptr(unsafe.Pointer(r))} }
