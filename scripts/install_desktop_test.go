package scripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The desktop branches of both installers. Whether a machine is a desktop is
// asked of the installed binary (`ccdad desktop status`), whose rules and
// precedence internal/cli's desktop tests pin; the fake binary here answers
// yes to CCDAD_DESKTOP=on and no otherwise, so these tests are about what the
// installers DO with each answer.

// desktopTarball is a ccdad-desktop-linux-<arch>.tar.gz laid out as
// scripts/build-desktop-linux.sh lays it out: an install prefix.
func desktopTarball(t *testing.T, marker string) []byte {
	t.Helper()
	return desktopTarballHolding(t, "#!/bin/sh\necho "+marker+"\n")
}

// desktopTarballHolding is desktopTarball with window as bin/ccdad-desktop.
func desktopTarballHolding(t *testing.T, window string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		mode int64
		body string
	}{
		{"bin/ccdad-desktop", 0o755, window},
		{"share/applications/ccdad.desktop", 0o644, "[Desktop Entry]\nExec=ccdad-desktop\n"},
		{"share/icons/hicolor/16x16/apps/ccdad.png", 0o644, "png"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newDesktopRelease is newFakeRelease plus the Linux window assets.
func newDesktopRelease(t *testing.T) *fakeRelease {
	t.Helper()
	files := make(map[string][]byte)
	for _, name := range unixAssets {
		files[name] = fakeBinary("9.9.9-" + name)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		files["ccdad-desktop-linux-"+arch+".tar.gz"] = desktopTarball(t, "window-"+arch)
	}
	f := &fakeRelease{files: files, sums: sumsFor(files)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("CCDAD_TEST_ORIGIN", srv.URL)
	return f
}

type desktopRun struct {
	dir, data, log, out string
	err                 error
}

func runDesktopInstallSh(t *testing.T, system, machine string, extra ...string) desktopRun {
	t.Helper()
	r := desktopRun{dir: t.TempDir(), data: t.TempDir(), log: filepath.Join(t.TempDir(), "calls.log")}
	shim := unameShim(t, system, machine)
	env := append([]string{
		"PATH=" + shim + string(os.PathListSeparator) + os.Getenv("PATH"),
		"XDG_DATA_HOME=" + r.data,
		"CCDAD_FAKE_LOG=" + r.log,
	}, extra...)
	r.out, r.err = runInstallSh(t, r.dir, env...)
	return r
}

func (r desktopRun) calls(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(r.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallShOnALinuxDesktopAddsTheWindowAndTheTray(t *testing.T) {
	release := newDesktopRelease(t)
	r := runDesktopInstallSh(t, "Linux", "aarch64", "CCDAD_DESKTOP=on")
	if r.err != nil {
		t.Fatalf("install.sh: %v\n%s", r.err, r.out)
	}
	if !slices.Contains(release.asked(), "/latest/download/ccdad-desktop-linux-arm64.tar.gz") {
		t.Errorf("asked for %v, want the arm64 window", release.asked())
	}
	window, err := os.ReadFile(filepath.Join(r.dir, "ccdad-desktop"))
	if err != nil || !strings.Contains(string(window), "window-arm64") {
		t.Fatalf("ccdad-desktop was not installed beside ccdad (%v): %q", err, window)
	}
	if info, _ := os.Stat(filepath.Join(r.dir, "ccdad-desktop")); info == nil || info.Mode()&0o111 == 0 {
		t.Error("ccdad-desktop is not executable")
	}
	if _, err := os.Stat(filepath.Join(r.data, "icons/hicolor/16x16/apps/ccdad.png")); err != nil {
		t.Errorf("the icon is not in the XDG data home: %v", err)
	}
	// By absolute path: the login session's PATH may not hold the install
	// directory, and the menu entry has no other way to find the window.
	menu, err := os.ReadFile(filepath.Join(r.data, "applications", "ccdad.desktop"))
	if err != nil || !strings.Contains(string(menu), "\nExec="+filepath.Join(r.dir, "ccdad-desktop")+"\n") {
		t.Errorf("the menu entry does not run the installed window by path (%v):\n%s", err, menu)
	}
	// Only what uninstall knows to take back goes into the data home.
	if _, err := os.Stat(filepath.Join(r.data, "doc")); err == nil {
		t.Error("the archive's doc directory was copied into the XDG data home")
	}
	if calls := r.calls(t); !strings.Contains(calls, "desktop autostart on") {
		t.Errorf("the tray's login item was not registered; the binary was asked:\n%s", calls)
	}
	if !strings.Contains(r.out, "ccdad tray starts at your next login") {
		t.Errorf("install.sh said:\n%s", r.out)
	}
	if got := leftovers(t, r.dir); len(got) > 0 {
		t.Errorf("staging directories left behind: %v", got)
	}
}

// Headless is the install as it always was: the binary, verified, and nothing
// else downloaded, unpacked, registered or said.
func TestInstallShOnAHeadlessLinuxAddsNothing(t *testing.T) {
	release := newDesktopRelease(t)
	r := runDesktopInstallSh(t, "Linux", "x86_64")
	if r.err != nil {
		t.Fatalf("install.sh: %v\n%s", r.err, r.out)
	}
	want := []string{"/latest/download/sha256sums.txt", "/latest/download/ccdad-linux-amd64"}
	if got := release.asked(); !slices.Equal(got, want) {
		t.Errorf("asked for %v, want exactly %v", got, want)
	}
	entries, _ := os.ReadDir(r.dir)
	if len(entries) != 1 || entries[0].Name() != "ccdad" {
		t.Errorf("the install directory holds %v, want only ccdad", entries)
	}
	if entries, _ := os.ReadDir(r.data); len(entries) != 0 {
		t.Errorf("the XDG data home was written: %v", entries)
	}
	if calls := r.calls(t); calls != "desktop status \n" {
		t.Errorf("the binary was asked %q; a headless install asks only for the verdict", calls)
	}
	for _, word := range []string{"desktop", "tray", "Ccdad.app"} {
		if strings.Contains(r.out, word) {
			t.Errorf("a headless install mentioned %q:\n%s", word, r.out)
		}
	}
}

// The real binary turns CCDAD_DESKTOP=off into a no; the installer passes the
// environment through to it and adds no rule of its own.
func TestInstallShHonoursTheBinarysNo(t *testing.T) {
	release := newDesktopRelease(t)
	r := runDesktopInstallSh(t, "Linux", "x86_64", "CCDAD_DESKTOP=off")
	if r.err != nil {
		t.Fatalf("install.sh: %v\n%s", r.err, r.out)
	}
	if slices.ContainsFunc(release.asked(), func(p string) bool { return strings.Contains(p, "desktop") }) {
		t.Errorf("asked for %v with the desktop off", release.asked())
	}
}

func TestInstallShOnAMacDesktopPointsAtTheApp(t *testing.T) {
	release := newDesktopRelease(t)
	r := runDesktopInstallSh(t, "Darwin", "arm64", "CCDAD_DESKTOP=on")
	if r.err != nil {
		t.Fatalf("install.sh: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "Ccdad.app") || !strings.Contains(r.out, "/releases (Ccdad-<version>.dmg)") {
		t.Errorf("install.sh did not say where Ccdad.app is:\n%s", r.out)
	}
	// The full name: Homebrew trusts a cask from an unofficial tap only when
	// it is installed by its tap's name.
	if !strings.Contains(r.out, "brew install --cask team-mintc/tap/ccdad") {
		t.Errorf("install.sh did not name the Homebrew cask:\n%s", r.out)
	}
	if slices.ContainsFunc(release.asked(), func(p string) bool { return strings.Contains(p, "desktop") }) {
		t.Errorf("asked for %v on macOS", release.asked())
	}
	if calls := r.calls(t); strings.Contains(calls, "autostart") {
		t.Errorf("a login item was registered on macOS, where Ccdad.app owns it:\n%s", calls)
	}
}

// A release pinned from before the window existed has no asset for it. The
// tray is in ccdad itself, so it is still registered.
func TestInstallShOnALinuxDesktopWithoutTheWindowAssetStillAddsTheTray(t *testing.T) {
	release := newFakeRelease(t)
	r := runDesktopInstallSh(t, "Linux", "x86_64", "CCDAD_DESKTOP=on")
	if r.err != nil {
		t.Fatalf("install.sh: %v\n%s", r.err, r.out)
	}
	if !strings.Contains(r.out, "has no ccdad-desktop-linux-amd64.tar.gz") || !strings.Contains(r.out, "the ccdad window is not installed") {
		t.Errorf("install.sh did not say the window is missing:\n%s", r.out)
	}
	if slices.Contains(release.asked(), "/latest/download/ccdad-desktop-linux-amd64.tar.gz") {
		t.Error("an unlisted asset was downloaded")
	}
	if calls := r.calls(t); !strings.Contains(calls, "desktop autostart on") {
		t.Errorf("the tray was not registered:\n%s", calls)
	}
}

// The window is verified against the sums file as ccdad is, and one that
// does not match is never installed. It is optional, so the install that
// already put ccdad in place reports it and finishes rather than failing.
func TestInstallShRefusesAWindowItCannotVerify(t *testing.T) {
	const asset = "ccdad-desktop-linux-amd64.tar.gz"
	for _, tc := range []struct {
		name   string
		mutate func(*fakeRelease)
		msg    string
	}{
		{"the digest does not match", func(f *fakeRelease) { f.files[asset] = desktopTarball(t, "tampered") }, "checksum mismatch for " + asset},
		{"the download fails", func(f *fakeRelease) { delete(f.files, asset) }, "cannot download"},
		{"it is not the archive", func(f *fakeRelease) {
			f.files[asset] = []byte("<html>404</html>")
			f.sums = sumsFor(f.files)
		}, "is not the ccdad window's archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := newDesktopRelease(t)
			tc.mutate(release)
			r := runDesktopInstallSh(t, "Linux", "x86_64", "CCDAD_DESKTOP=on")
			if r.err != nil {
				t.Fatalf("install.sh failed over an optional window: %v\n%s", r.err, r.out)
			}
			if !strings.Contains(r.out, tc.msg) || !strings.Contains(r.out, "the ccdad window is not installed") {
				t.Errorf("install.sh said:\n%s\nwant %q", r.out, tc.msg)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "ccdad-desktop")); err == nil {
				t.Error("the unverified window was installed")
			}
			if entries, _ := os.ReadDir(r.data); len(entries) != 0 {
				t.Errorf("the XDG data home was written: %v", entries)
			}
			if calls := r.calls(t); !strings.Contains(calls, "desktop autostart on") {
				t.Errorf("the tray, which needs no window, was not registered:\n%s", calls)
			}
			if got := leftovers(t, r.dir); len(got) > 0 {
				t.Errorf("staging directories left behind: %v", got)
			}
		})
	}
}

// The sums lookup escapes the name's dots, so the window's line cannot be
// stood in for by a neighbour whose name differs only where a dot is.
func TestInstallShMatchesTheWindowsSumLineExactly(t *testing.T) {
	release := newDesktopRelease(t)
	const asset = "ccdad-desktop-linux-amd64.tar.gz"
	impostor := map[string][]byte{"ccdad-desktop-linux-amd64-tarXgz": release.files[asset]}
	for name, body := range release.files {
		if name != asset {
			impostor[name] = body
		}
	}
	release.sums = sumsFor(impostor)

	r := runDesktopInstallSh(t, "Linux", "x86_64", "CCDAD_DESKTOP=on")
	if r.err != nil {
		t.Fatalf("install.sh: %v\n%s", r.err, r.out)
	}
	if slices.Contains(release.asked(), "/latest/download/"+asset) {
		t.Errorf("the window was fetched on the strength of another name's sum line:\n%s", r.out)
	}
}

// install.ps1's two desktop functions, against a fake binary planted
// executable. (The whole-installer runs off Windows cannot run what they
// download: Invoke-WebRequest writes no execute bit.)
func TestInstallPs1AsksTheBinaryForTheVerdictAndTheLoginItem(t *testing.T) {
	if runtime.GOOS == "windows" {
		// The stand-in is a bash script, which Windows will not run as an
		// .exe; against a real ccdad.exe this is the install-smoke
		// workflow's job.
		t.Skip("the fake binary is a shell script, which Windows cannot execute")
	}
	bin := filepath.Join(t.TempDir(), "ccdad.exe")
	if err := os.WriteFile(bin, fakeBinary("9.9.9"), 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(t.TempDir(), "calls.log")
	for _, tc := range []struct{ desktop, binary, want string }{
		{"on", bin, "True"},
		{"", bin, "False"},
		{"off", bin, "False"},
		{"on", filepath.Join(t.TempDir(), "missing.exe"), "False"},
	} {
		got := dotSource(t, "$env:CCDAD_FAKE_LOG = '"+logFile+"'; $env:CCDAD_DESKTOP = '"+tc.desktop+"'; "+
			"Test-CcdadDesktop -Binary '"+tc.binary+"'")
		if got != tc.want {
			t.Errorf("CCDAD_DESKTOP=%q, binary %s: Test-CcdadDesktop = %q, want %s", tc.desktop, tc.binary, got, tc.want)
		}
	}
	got := dotSource(t, "$env:CCDAD_FAKE_LOG = '"+logFile+"'; $env:CCDAD_DESKTOP = 'on'; Register-CcdadTray -Binary '"+bin+"'")
	if !strings.HasSuffix(got, "True") {
		t.Errorf("Register-CcdadTray = %q, want True", got)
	}
	calls, _ := os.ReadFile(logFile)
	if !strings.Contains(string(calls), "desktop autostart on") {
		t.Errorf("the binary was asked:\n%s\nwant the login item registered", calls)
	}
}

// installWithVerdict runs the whole installer with the verdict answered by a
// stand-in, and Register-CcdadTray recorded rather than run.
func installWithVerdict(t *testing.T, verdict string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.ps1 writes the user's real PATH on Windows; the install-smoke workflow owns that")
	}
	_, origin := newWindowsRelease(t)
	dir := t.TempDir()
	return dotSource(t, "$env:CCDAD_BASE_URL = '"+origin+"'; $env:CCDAD_INSTALL_DIR = '"+dir+"'; "+
		"$env:CCDAD_VERSION = ''; $env:PROCESSOR_ARCHITEW6432 = ''; $env:PROCESSOR_ARCHITECTURE = 'AMD64'\n"+
		"function Test-CcdadDesktop { param([string]$Binary) return $"+verdict+" }\n"+
		"function Register-CcdadTray { param([string]$Binary) Write-Host \"REGISTERED $Binary\"; return $true }\n"+
		"Invoke-CcdadInstall")
}

func TestInstallPs1OnADesktopRegistersTheTray(t *testing.T) {
	out := installWithVerdict(t, "true")
	if !strings.Contains(out, "REGISTERED ") || !strings.Contains(out, "ccdad tray starts at your next sign-in") {
		t.Errorf("install.ps1 said:\n%s", out)
	}
}

func TestInstallPs1WithoutADesktopAddsNothing(t *testing.T) {
	out := installWithVerdict(t, "false")
	if strings.Contains(out, "REGISTERED") || strings.Contains(out, "tray") {
		t.Errorf("a headless install registered or mentioned the tray:\n%s", out)
	}
}
