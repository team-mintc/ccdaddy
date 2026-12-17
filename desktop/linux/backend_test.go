package main

import "testing"

func TestMiniBackend(t *testing.T) {
	cases := []struct {
		name string
		mini bool
		env  map[string]string
		want string
		set  bool
	}{
		{"wayland with xwayland", true, map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, "x11", true},
		{"wayland without xwayland", true, map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, "", false},
		{"plain x11", true, map[string]string{"DISPLAY": ":0"}, "", false},
		{"user chose a backend", true, map[string]string{"WAYLAND_DISPLAY": "w", "DISPLAY": ":0", "GDK_BACKEND": "wayland"}, "", false},
		{"main window", false, map[string]string{"WAYLAND_DISPLAY": "w", "DISPLAY": ":0"}, "", false},
	}
	for _, c := range cases {
		got, set := miniBackend(c.mini, func(k string) string { return c.env[k] })
		if got != c.want || set != c.set {
			t.Errorf("%s: miniBackend = %q, %v; want %q, %v", c.name, got, set, c.want, c.set)
		}
	}
}
