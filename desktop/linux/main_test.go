package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunRejectsStrayArguments(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"extra"}, &out, &errb); code != 2 {
		t.Fatalf("run(extra) = %d, want 2", code)
	}
}

func TestRunVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--version"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "ccdad-desktop ") {
		t.Fatalf("run(--version) = %d, %q", code, out.String())
	}
}

func TestReportSmoke(t *testing.T) {
	var out, errb bytes.Buffer
	if code := reportSmoke(windowResult{Loaded: true, Title: "ccdad"}, &out, &errb); code != 0 || !strings.Contains(out.String(), `smoke: ok: loaded "ccdad"`) {
		t.Fatalf("loaded: %d %q", code, out.String())
	}
	out.Reset()
	if code := reportSmoke(windowResult{LoadErr: "timed out"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "FAIL: timed out") || out.Len() != 0 {
		t.Fatalf("failed: %d %q %q", code, out.String(), errb.String())
	}
}
