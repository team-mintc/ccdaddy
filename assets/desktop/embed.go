// Package desktopassets embeds the desktop artwork the core binary shows
// itself. The files are produced artwork (see the provenance beside them);
// nothing here is drawn in code.
//
// It lives beside the files because go:embed cannot reach up a directory,
// and the artwork's home is assets/desktop at the repository root.
package desktopassets

import _ "embed"

// AppICO is app/app.ico: the icon of the Windows app window and its taskbar
// button.
//
//go:embed app/app.ico
var AppICO []byte
