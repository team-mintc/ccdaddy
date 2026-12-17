// Package desktopassets embeds the desktop artwork the core binary shows
// itself. The files are produced artwork (README.md beside them names each);
// nothing here is drawn in code.
//
// It lives beside the files because go:embed cannot reach up a directory,
// and the artwork's home is assets/desktop at the repository root. The macOS
// template icons are not embedded: Ccdad.app packages those itself.
package desktopassets

import "embed"

// AppICO is app/app.ico: the icon of the Windows app window and its taskbar
// button.
//
//go:embed app/app.ico
var AppICO []byte

// Tray holds tray/{ok,switching,warn,error}.ico for the Windows notification
// area and tray/{state}-22.png and -44.png for a Linux StatusNotifierItem, at
// those paths.
//
//go:embed tray/*.ico tray/*-22.png tray/*-44.png
var Tray embed.FS
