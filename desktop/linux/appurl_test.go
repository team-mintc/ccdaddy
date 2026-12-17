package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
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

func TestNavVerdictsAreTheOnesTheWindowSpells(t *testing.T) {
	// on_decide_policy in window_linux.go acts on 0, 1 and 2.
	if shellpolicy.NavAllow != 0 || shellpolicy.NavExternal != 1 || shellpolicy.NavDrop != 2 {
		t.Fatalf("Nav values are %d %d %d; the C side expects 0 1 2",
			shellpolicy.NavAllow, shellpolicy.NavExternal, shellpolicy.NavDrop)
	}
}

func TestFetchAppURLChecksWhatCcdadPrinted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub ccdad is a shell script")
	}
	stub := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "ccdad")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ctx := context.Background()
	good := stub(t, `[ "$1 $2" = "app-url --mini" ] && echo 'http://127.0.0.1:41234/app/?mode=mini#t=abc'`)
	u, err := fetchAppURL(ctx, good, true)
	if err != nil || u.String() != "http://127.0.0.1:41234/app/?mode=mini#t=abc" {
		t.Fatalf("fetchAppURL = %v, %v", u, err)
	}
	for name, body := range map[string]string{
		"a remote URL":  `echo 'https://example.com/app/#t=s3cret'`,
		"ccdad failing": `echo 'no daemon' >&2; exit 5`,
		"two lines":     `echo http://127.0.0.1:1/app/; echo http://127.0.0.1:2/app/`,
	} {
		if u, err := fetchAppURL(ctx, stub(t, body), false); err == nil {
			t.Errorf("%s: fetchAppURL accepted %v", name, u)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error quotes the token: %v", name, err)
		}
	}
}
