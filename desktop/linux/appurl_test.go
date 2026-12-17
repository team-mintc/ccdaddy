package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveCcdadPrefersTheSibling(t *testing.T) {
	exe := filepath.Join("/opt", "ccdad", "ccdad-desktop")
	sibling := filepath.Join("/opt", "ccdad", "ccdad")
	got, err := resolveCcdad(exe,
		func(p string) bool { return p == sibling },
		func(string) (string, error) { return "/usr/bin/ccdad", nil })
	if err != nil || got != sibling {
		t.Fatalf("resolveCcdad = %q, %v; want the sibling %q", got, err, sibling)
	}
}

func TestResolveCcdadFallsBackToPath(t *testing.T) {
	got, err := resolveCcdad("/opt/x/ccdad-desktop",
		func(string) bool { return false },
		func(name string) (string, error) { return "/usr/bin/" + name, nil })
	if err != nil || got != "/usr/bin/ccdad" {
		t.Fatalf("resolveCcdad = %q, %v; want /usr/bin/ccdad", got, err)
	}
}

func TestResolveCcdadReportsWhenThereIsNone(t *testing.T) {
	_, err := resolveCcdad("/opt/x/ccdad-desktop",
		func(string) bool { return false },
		func(string) (string, error) { return "", errors.New("not found") })
	if err == nil {
		t.Fatal("resolveCcdad found a ccdad where there is none")
	}
}

func TestIsExecutableFile(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "x")
	plain := filepath.Join(dir, "y")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !isExecutableFile(exe) || isExecutableFile(plain) || isExecutableFile(dir) || isExecutableFile(filepath.Join(dir, "none")) {
		t.Fatal("isExecutableFile must accept only an existing regular file with an execute bit")
	}
}

func TestAppURLArgs(t *testing.T) {
	if got := strings.Join(appURLArgs(false), " "); got != "app-url" {
		t.Fatalf("main window asks %q", got)
	}
	if got := strings.Join(appURLArgs(true), " "); got != "app-url --mini" {
		t.Fatalf("mini window asks %q", got)
	}
}

func TestParseAppURL(t *testing.T) {
	ok := map[string]string{
		"http://127.0.0.1:41234/app/#t=abc\n": "http://127.0.0.1:41234/app/#t=abc",
		"  http://[::1]:9/app/?mode=mini  ":   "http://[::1]:9/app/?mode=mini",
		"http://localhost:9/app/":             "http://localhost:9/app/",
	}
	for in, want := range ok {
		got, err := parseAppURL([]byte(in))
		if err != nil || got != want {
			t.Errorf("parseAppURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"",
		"http://127.0.0.1:1/app/\nhttp://127.0.0.1:2/app/",
		"https://example.com/app/",
		"http://10.0.0.1:9/app/",
		"file:///etc/passwd",
		"/app/#t=abc",
		"daemon not running",
	}
	for _, in := range bad {
		if _, err := parseAppURL([]byte(in)); err == nil {
			t.Errorf("parseAppURL(%q) accepted it", in)
		}
	}
}

func TestParseAppURLNeverQuotesWhatItRejected(t *testing.T) {
	secret := "https://example.com/app/#t=s3cret-token"
	_, err := parseAppURL([]byte(secret))
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error %v must exist and must not quote the output", err)
	}
}

func TestDecideNavigation(t *testing.T) {
	app := "http://127.0.0.1:41234/app/#t=abc"
	cases := []struct {
		target        string
		newWindow     bool
		userInitiated bool
		want          navigation
	}{
		{"http://127.0.0.1:41234/app/?mode=mini", false, false, navAllow},
		{"http://127.0.0.1:41234/v1/view", false, false, navAllow},
		{"http://127.0.0.1:41234/app/", true, false, navAllow},
		{"about:blank", false, false, navAllow},
		{"about:blank", true, true, navBlock},
		{"http://127.0.0.1:9999/app/", false, true, navExternal},
		{"https://github.com/team-mintc/ccdaddy", false, true, navExternal},
		{"https://github.com/team-mintc/ccdaddy", true, true, navExternal},
		{"https://github.com/team-mintc/ccdaddy", false, false, navBlock},
		{"https://github.com/team-mintc/ccdaddy", true, false, navBlock},
		{"http://localhost:41234/app/", false, true, navExternal},
		{"file:///etc/passwd", false, true, navBlock},
		{"javascript:alert(1)", false, true, navBlock},
		{"data:text/html,hi", false, true, navBlock},
	}
	for _, c := range cases {
		if got := decideNavigation(app, c.target, c.newWindow, c.userInitiated); got != c.want {
			t.Errorf("decideNavigation(%q, newWindow=%v, user=%v) = %d, want %d", c.target, c.newWindow, c.userInitiated, got, c.want)
		}
	}
}

func TestIsAppPage(t *testing.T) {
	app := "http://127.0.0.1:41234/app/#t=abc"
	if !isAppPage(app, "http://127.0.0.1:41234/app/?mode=mini") {
		t.Error("a page of the app origin is not an app page")
	}
	for _, target := range []string{"about:blank", "http://127.0.0.1:1/app/", "https://127.0.0.1:41234/app/", ""} {
		if isAppPage(app, target) {
			t.Errorf("isAppPage(%q) = true", target)
		}
	}
}
