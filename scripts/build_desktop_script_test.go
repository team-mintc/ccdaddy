package scripts

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// runBuildDesktopLinux runs the script and returns its combined output and
// exit code.
func runBuildDesktopLinux(t *testing.T, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{"build-desktop-linux.sh"}, args...)...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode()
	}
	if err != nil {
		t.Fatalf("build-desktop-linux.sh: %v", err)
	}
	return string(out), 0
}

// A cgo build for another architecture links fine against the host's GTK and
// fails on every machine it ships to, so the script refuses before building
// anything. Both refusals exit 2 and leave nothing in dist.
func TestBuildDesktopLinuxRefusesToCrossCompile(t *testing.T) {
	dist := t.TempDir()
	if runtime.GOOS != "linux" {
		out, code := runBuildDesktopLinux(t, "amd64", dist)
		if code != 2 || !strings.Contains(out, "builds on Linux only") {
			t.Fatalf("on %s: exit %d, output %q; want exit 2 and a Linux-only refusal", runtime.GOOS, code, out)
		}
		return
	}
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
	if other == "" {
		t.Skipf("no release target for %s", runtime.GOARCH)
	}
	out, code := runBuildDesktopLinux(t, other, dist)
	if code != 2 || !strings.Contains(out, "refusing to cross-compile "+other) {
		t.Fatalf("exit %d, output %q; want exit 2 and a cross-compile refusal", code, out)
	}
}

func TestBuildDesktopLinuxRejectsAnUnknownArchitecture(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script refuses every non-Linux host before reading its arguments")
	}
	out, code := runBuildDesktopLinux(t, "riscv64", t.TempDir())
	if code != 2 || !strings.Contains(out, "unknown architecture: riscv64") {
		t.Fatalf("exit %d, output %q; want exit 2", code, out)
	}
}
