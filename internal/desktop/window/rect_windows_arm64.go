package window

import "unsafe"

// rectArg is a RECT passed BY VALUE to a COM method. The ARM64 calling
// convention passes a composite of up to 16 bytes in two registers, so the
// argument is the struct's two words.
func rectArg(r *rect) []uintptr {
	words := (*[2]uintptr)(unsafe.Pointer(r))
	return []uintptr{words[0], words[1]}
}
