package main

// miniBackend says which GDK backend the mini window should ask for, and
// whether to ask at all. Wayland gives a client no say over where its window
// goes or whether it stays on top, so the two things that make the mini
// window what it is — keep-above and the remembered position — are no-ops
// there. Under a Wayland session that also runs XWayland (DISPLAY set) the
// mini window therefore runs as an X11 client. A GDK_BACKEND the user set
// themselves is left alone, and so is the main window, which needs neither.
// The choice is applied to this process alone (gdk_set_allowed_backends), so
// a browser it launches is not pushed onto XWayland with it.
func miniBackend(mini bool, getenv func(string) string) (string, bool) {
	if !mini || getenv("GDK_BACKEND") != "" {
		return "", false
	}
	if getenv("WAYLAND_DISPLAY") != "" && getenv("DISPLAY") != "" {
		return "x11", true
	}
	return "", false
}
