package scripts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// runScript runs a bash script from the repository root and returns its
// stdout, its stderr and its exit code.
func runScript(t *testing.T, script string, args ...string) (string, string, int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the packaging scripts run on macOS and Linux")
	}
	path, err := filepath.Abs(filepath.Join("..", script))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{path}, args...)...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode()
	}
	if err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return stdout.String(), stderr.String(), 0
}

// The cask downloads Ccdad-<version>.dmg from the release and pins its
// digest: the asset name is the contract with the release, and a digest from
// any other file is a cask Homebrew refuses to install.
func TestRenderCaskPinsTheDmgItIsGiven(t *testing.T) {
	dmg := filepath.Join(t.TempDir(), "Ccdad-1.2.3.dmg")
	if err := os.WriteFile(dmg, []byte("not really a disk image"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("not really a disk image"))

	cask, stderr, code := runScript(t, "packaging/homebrew/render-cask.sh", "v1.2.3", dmg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{
		`cask "ccdad" do`,
		`version "1.2.3"`,
		`sha256 "` + hex.EncodeToString(digest[:]) + `"`,
		`url "https://github.com/team-mintc/ccdaddy/releases/download/v#{version}/Ccdad-#{version}.dmg"`,
		`app "Ccdad.app"`,
		`binary "#{appdir}/Ccdad.app/Contents/MacOS/ccdad"`,
		// The plain symbol: `brew style` and current Homebrew deprecate the
		// ">= :sonoma" string form, and the tap's cask must pass its audit.
		`depends_on macos: :sonoma`,
	} {
		if !strings.Contains(cask, want) {
			t.Errorf("the cask has no line %q:\n%s", want, cask)
		}
	}
	if strings.Contains(cask, "@") {
		t.Errorf("a placeholder survived:\n%s", cask)
	}
}

func TestRenderCaskRefusesWhatItCannotPin(t *testing.T) {
	dir := t.TempDir()
	wrong := filepath.Join(dir, "Ccdad-9.9.9.dmg")
	if err := os.WriteFile(wrong, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{nil, 2, "usage"},
		{[]string{"1.2.3"}, 2, "usage"},
		{[]string{"latest", wrong}, 2, "not a release version"},
		{[]string{"1.2.3", wrong}, 2, "not Ccdad-1.2.3.dmg"},
		{[]string{"9.9.9", filepath.Join(t.TempDir(), "Ccdad-9.9.9.dmg")}, 1, "cannot read"},
	} {
		_, stderr, code := runScript(t, "packaging/homebrew/render-cask.sh", tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.msg) {
			t.Errorf("render-cask %v: exit %d, stderr %q; want %d and %q", tc.args, code, stderr, tc.code, tc.msg)
		}
	}
}

func TestBuildDebRefusesBadArguments(t *testing.T) {
	t.Setenv("DEB_MAINTAINER", "Test Maintainer <test@example.com>")
	core := filepath.Join(t.TempDir(), "ccdad")
	if err := os.WriteFile(core, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{nil, 2, "usage"},
		{[]string{"1.2.3", "amd64", core}, 2, "usage"},
		{[]string{"main", "amd64", core, core}, 2, "not a release version"},
		{[]string{"1.2.3", "riscv64", core, core}, 2, "unknown architecture"},
		{[]string{"1.2.3", "amd64", core, filepath.Join(t.TempDir(), "missing.tar.gz")}, 1, "cannot read"},
	} {
		_, stderr, code := runScript(t, "packaging/deb/build-deb.sh", tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.msg) {
			t.Errorf("build-deb %v: exit %d, stderr %q; want %d and %q", tc.args, code, stderr, tc.code, tc.msg)
		}
	}
	// The Maintainer field has no default worth publishing, so it is asked for.
	for _, m := range []string{"", "nobody", "Name <no-address>"} {
		t.Setenv("DEB_MAINTAINER", m)
		_, stderr, code := runScript(t, "packaging/deb/build-deb.sh", "1.2.3", "amd64", core, core)
		if code != 2 || !strings.Contains(stderr, "DEB_MAINTAINER") {
			t.Errorf("DEB_MAINTAINER=%q: exit %d, stderr %q; want 2", m, code, stderr)
		}
	}
}

// What a Debian or Ubuntu user installs: ccdad alone for a server, and
// ccdad-desktop beside it for the tray, the window and the autostart entry.
func TestBuildDebPackagesCcdadAndTheDesktop(t *testing.T) {
	if _, err := exec.LookPath("dpkg-deb"); err != nil {
		t.Skip("dpkg-deb is not installed")
	}
	t.Setenv("DEB_MAINTAINER", "Test Maintainer <test@example.com>")
	// This machine's own architecture: the window below is no ELF, so its
	// glibc floor is this machine's, which build-deb accepts only for a
	// window that could have been built here.
	arch := runtime.GOARCH
	in, out := t.TempDir(), t.TempDir()
	core := filepath.Join(in, "ccdad-linux-"+arch)
	if err := os.WriteFile(core, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tarball := filepath.Join(in, "ccdad-desktop-linux-"+arch+".tar.gz")
	if err := os.WriteFile(tarball, desktopTarball(t, "window"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A prerelease with a "-" inside it, which scripts/tag-gate.sh admits:
	// every "-" becomes "~" in the Version field, and none in the file name.
	if _, stderr, code := runScript(t, "packaging/deb/build-deb.sh", "v1.2.3-rc-1.2", arch, core, tarball, out); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}

	field := func(deb, name string) string {
		b, err := exec.Command("dpkg-deb", "-f", deb, name).Output()
		if err != nil {
			t.Fatalf("dpkg-deb -f %s %s: %v", deb, name, err)
		}
		return strings.TrimSpace(string(b))
	}
	contents := func(deb string) []string {
		b, err := exec.Command("dpkg-deb", "-c", deb).Output()
		if err != nil {
			t.Fatalf("dpkg-deb -c %s: %v", deb, err)
		}
		var paths []string
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			fields := strings.Fields(line)
			paths = append(paths, strings.TrimPrefix(fields[len(fields)-1], "."))
		}
		return paths
	}

	core1 := filepath.Join(out, "ccdad_1.2.3-rc-1.2_"+arch+".deb")
	if got := field(core1, "Depends"); got != "" {
		t.Errorf("ccdad depends on %q; a server must be able to install it alone", got)
	}
	if got := field(core1, "Version"); got != "1.2.3~rc~1.2" {
		t.Errorf("ccdad version %q, want the prerelease sorting before 1.2.3", got)
	}
	if paths := contents(core1); !slices.Contains(paths, "/usr/bin/ccdad") || slices.Contains(paths, "/usr/bin/ccdad-desktop") {
		t.Errorf("ccdad holds %v", paths)
	}

	desk := filepath.Join(out, "ccdad-desktop_1.2.3-rc-1.2_"+arch+".deb")
	if got := field(desk, "Depends"); !strings.HasPrefix(got, "ccdad (= 1.2.3~rc~1.2), libc6 (>= 2.") || !strings.Contains(got, "libwebkit2gtk-4.1-0") {
		t.Errorf("ccdad-desktop depends on %q", got)
	}
	paths := contents(desk)
	for _, want := range []string{
		"/usr/bin/ccdad-desktop",
		"/usr/share/applications/ccdad.desktop",
		"/usr/share/icons/hicolor/16x16/apps/ccdad.png",
		"/etc/xdg/autostart/ccdad-tray.desktop",
		"/usr/share/doc/ccdad-desktop/copyright",
	} {
		if !slices.Contains(paths, want) {
			t.Errorf("ccdad-desktop has no %s; it holds %v", want, paths)
		}
	}
	if slices.Contains(paths, "/usr/share/doc/ccdad-desktop/LICENSE") {
		t.Error("the license is in ccdad-desktop twice, as copyright and as LICENSE")
	}
}

// A window whose glibc floor cannot be read is given this machine's -- which
// is right only for a window built here. build-release.sh packages the arm64
// window on an amd64 runner, and a floor guessed there would be the runner's
// glibc rather than the one the window was linked against.
func TestBuildDebRefusesToGuessAnotherArchitecturesGlibcFloor(t *testing.T) {
	if _, err := exec.LookPath("dpkg-deb"); err != nil {
		t.Skip("dpkg-deb is not installed")
	}
	t.Setenv("DEB_MAINTAINER", "Test Maintainer <test@example.com>")
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
	if other == "" {
		t.Skipf("no release architecture is the other of %s", runtime.GOARCH)
	}
	in := t.TempDir()
	core := filepath.Join(in, "ccdad-linux-"+other)
	if err := os.WriteFile(core, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tarball := filepath.Join(in, "ccdad-desktop-linux-"+other+".tar.gz")
	if err := os.WriteFile(tarball, desktopTarball(t, "not an ELF"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runScript(t, "packaging/deb/build-deb.sh", "1.2.3", other, core, tarball, t.TempDir())
	if code != 1 || !strings.Contains(stderr, "cannot read the glibc floor") {
		t.Errorf("exit %d, stderr %q; want 1 and a refusal to guess", code, stderr)
	}
}
