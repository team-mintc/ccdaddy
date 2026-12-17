package tray

import (
	"strings"
	"unicode/utf16"
)

// Each menu toolkit treats one character in a label as an access-key marker,
// and a label made of an email or an alias must show that character as it
// is. The escapes are kept side by side so the two backends cannot drift.

// win32MenuLabel escapes a label for AppendMenuW, where & marks the access key.
func win32MenuLabel(s string) string { return strings.ReplaceAll(s, "&", "&&") }

// dbusMenuLabel escapes a label for dbusmenu, where _ marks the access key.
func dbusMenuLabel(s string) string { return strings.ReplaceAll(s, "_", "__") }

// utf16Fixed is s as UTF-16 that fits a fixed WCHAR[n] field with its NUL,
// cut at a code-point boundary: a tooltip longer than the field is shortened,
// never split mid-surrogate.
func utf16Fixed(s string, n int) []uint16 {
	out := make([]uint16, 0, n)
	for _, r := range s {
		enc := utf16.AppendRune(nil, r)
		if len(out)+len(enc) > n-1 {
			break
		}
		out = append(out, enc...)
	}
	return out
}
