package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ccdad-desktop links GTK and WebKitGTK through cgo, and every release target
// of the core is built with CGO_ENABLED=0. What keeps the two apart is that
// desktop/linux is a module of its own: the root module's `./...` stops at a
// directory holding a go.mod, so neither the core build nor the core suite
// ever compiles it. Without that go.mod nothing fails loudly at first -- the
// CGO_ENABLED=0 builds still pass, on a stub with no window -- but the suite's
// `CGO_ENABLED=1 go test -race ./...` then compiles the GTK half on every
// Linux runner, none of which has the headers. So this asks both halves of
// the arrangement directly, and does not stop at the first.
func TestDesktopLinuxIsItsOwnModule(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "desktop", "linux", "go.mod"))
	if err != nil {
		t.Errorf("desktop/linux has no go.mod of its own: %v", err)
	}
	const want = "module github.com/team-mintc/ccdaddy/desktop/linux\n"
	if !strings.HasPrefix(string(raw), want) {
		t.Errorf("desktop/linux/go.mod does not start with %q", want)
	}
	if !strings.Contains(string(raw), "replace github.com/team-mintc/ccdaddy => ../..") {
		t.Error("desktop/linux/go.mod must build against this tree, not a published version of it")
	}

	out, err := exec.Command("go", "list", "-e", "-f", "{{.ImportPath}}", "../...").Output()
	if err != nil {
		t.Fatalf("go list ../...: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg, "github.com/team-mintc/ccdaddy/desktop/linux") {
			t.Errorf("the root module lists %s; ccdad-desktop must stay outside it", pkg)
		}
	}
}

// The other side of that separation: the root suite never compiles
// desktop/linux, so its own tests would never run in CI unless something asks
// for them. They need no GTK -- under CGO_ENABLED=0 the window is a stub and
// every pure rule (which ccdad to ask, which URL to accept, where the window
// may navigate, where the mini window comes back) builds and runs on any OS.
func TestDesktopLinuxModuleTestsPass(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a second go test")
	}
	// ccdad-desktop is a Linux program and its rules are POSIX ones: an
	// execute bit picks the sibling ccdad, XDG paths are slash-separated, the
	// position file is 0600. macOS answers all three the way Linux does;
	// Windows has none of them, so it would be testing a program that cannot
	// run there.
	if runtime.GOOS == "windows" {
		t.Skip("ccdad-desktop's rules are POSIX; Linux and macOS run them")
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = filepath.Join("..", "desktop", "linux")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("go %s in desktop/linux: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}
