package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// copyFile copies src to dst with the given mode.
func copyFile(t *testing.T, src, dst string, mode os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, mode); err != nil {
		t.Fatal(err)
	}
}

// startReaped starts cmd and reaps it as soon as it exits, so a process the
// script kills does not linger as a zombie that still answers kill -0.
func startReaped(t *testing.T, cmd *exec.Cmd) <-chan error {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return done
}

// A dev Ccdad.app left registered after its checkout is deleted keeps
// claiming ccdad:// with no way to unregister it. --unregister quits what
// runs from the built apps (the dist copy and the Xcode products) and
// unregisters each of them, and leaves alone a process that merely has its
// working directory inside a bundle.
func TestMacosBuildUnregisterQuitsDevInstancesAndUnregistersBuiltApps(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("lsof's executable-mapping lookup is the macOS one")
	}
	root := t.TempDir()
	// A copy of the script, so its macos/build is a temp directory and not
	// the checkout's, where a real dev instance might be running.
	copyFile(t, "../macos/build.sh", filepath.Join(root, "macos", "build.sh"), 0o755)
	dist := filepath.Join(root, "dist")
	distApp := filepath.Join(dist, "Ccdad.app")
	xcodeApp := filepath.Join(root, "macos", "build", "DerivedData", "Build", "Products", "Debug", "Ccdad.app")
	devExe := filepath.Join(distApp, "Contents", "MacOS", "CcdadMenuBar")
	// A copied /bin/sleep is killed at exec (a platform binary away from its
	// path), so the stand-in is built here.
	src := filepath.Join(root, "sleeper.go")
	if err := os.WriteFile(src, []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Minute) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", devExe, src).CombinedOutput(); err != nil {
		t.Fatalf("building the stand-in: %v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(xcodeApp, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}

	log := filepath.Join(root, "lsregister.log")
	fake := filepath.Join(root, "lsregister")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" >> \""+log+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	dev := startReaped(t, exec.Command(devExe))
	bystanderCmd := exec.Command("/bin/sleep", "60")
	bystanderCmd.Dir = filepath.Join(distApp, "Contents")
	bystander := startReaped(t, bystanderCmd)
	cmd := exec.Command("bash", filepath.Join(root, "macos", "build.sh"), "--unregister", dist)
	cmd.Env = append(os.Environ(), "LSREGISTER="+fake)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build.sh --unregister: %v\n%s", err, out)
	}

	select {
	case err := <-dev:
		var ws syscall.WaitStatus
		if ee, ok := err.(*exec.ExitError); ok {
			ws, _ = ee.Sys().(syscall.WaitStatus)
		}
		if !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
			t.Errorf("dev instance ended with %v; want SIGTERM", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the dev instance running from %s is still running\n%s", distApp, out)
	}
	select {
	case err := <-bystander:
		t.Errorf("a process whose working directory is inside the bundle was stopped: %v\n%s", err, out)
	default:
	}

	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("lsregister never ran: %v\n%s", err, out)
	}
	for _, app := range []string{distApp, xcodeApp} {
		if !strings.Contains(string(got), "-u "+app+"\n") {
			t.Errorf("lsregister calls %q do not unregister %s", got, app)
		}
	}
}
