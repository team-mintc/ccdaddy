package scripts

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The desktop builds are wired into the workflows, and the workflows only run
// on GitHub: a job dropped, a step moved, or a runner renamed is otherwise
// found after a tag is public. These pin the shape the release depends on.

func workflow(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

var jobKey = regexp.MustCompile(`(?m)^  [a-z][a-z0-9-]*:\n`)

// job returns one job's block of a workflow: from its key to the next job's.
func job(t *testing.T, yml, name string) string {
	t.Helper()
	start := strings.Index(yml, "\n  "+name+":\n")
	if start < 0 {
		t.Fatalf("the workflow has no job %q", name)
	}
	body := yml[start+1:]
	if loc := jobKey.FindStringIndex(body[len(name)+4:]); loc != nil {
		body = body[:len(name)+4+loc[0]]
	}
	return body
}

// inOrder fails unless every needle occurs in s, each after the one before.
func inOrder(t *testing.T, what, s string, needles ...string) {
	t.Helper()
	at := -1
	for _, n := range needles {
		i := strings.Index(s, n)
		if i < 0 {
			t.Errorf("%s has no %q", what, n)
			return
		}
		if i < at {
			t.Errorf("%s: %q is out of order", what, n)
			return
		}
		at = i
	}
}

// Each architecture on a runner of its own: the window links GTK and WebKitGTK
// through cgo, and scripts/build-desktop-linux.sh refuses to cross-compile.
func nativeDesktopMatrix(t *testing.T, what, block string) {
	t.Helper()
	for _, want := range []string{
		"- runner: ubuntu-latest\n            arch: amd64",
		"- runner: ubuntu-24.04-arm\n            arch: arm64",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("%s does not build on %q", what, want)
		}
	}
	inOrder(t, what, block,
		"libwebkit2gtk-4.1-dev xvfb",
		`scripts/build-desktop-linux.sh "$ARCH" "$RUNNER_TEMP/dist"`,
		`scripts/smoke-desktop-linux.sh "$RUNNER_TEMP/dist/ccdad-desktop-linux-$ARCH.tar.gz"`)
}

// The tarballs reach the release through dist, before build-release.sh writes
// the sums file, so the one signature covers them; and a tarball that did not
// open under the smoke never reaches publish at all.
func TestReleaseWorkflowPublishesTheDesktopTarballsUnderTheSignature(t *testing.T) {
	yml := workflow(t, "release.yml")
	desktop := job(t, yml, "desktop")
	nativeDesktopMatrix(t, "release.yml desktop job", desktop)
	if !strings.Contains(desktop, "needs: gate") {
		t.Error("the desktop job does not wait for the gate: a tag CI never proved green would spend runner minutes")
	}
	if !strings.Contains(desktop, "VERSION: ${{ needs.gate.outputs.version }}") {
		t.Error("the desktop tarball is not stamped with the gate's version, so the window and ccdad could report two versions")
	}
	if !strings.Contains(desktop, "path: ${{ runner.temp }}/dist/ccdad-desktop-linux-${{ matrix.arch }}.tar.gz") {
		t.Error("the desktop job does not hand on the tarball it built")
	}
	for _, name := range desktopTarballs {
		arch := strings.TrimSuffix(strings.TrimPrefix(name, "ccdad-desktop-linux-"), ".tar.gz")
		if !strings.Contains(desktop, "arch: "+arch) {
			t.Errorf("the release ships %s but no desktop leg builds %s", name, arch)
		}
	}

	publish := job(t, yml, "publish")
	if !strings.Contains(publish, "needs: [gate, desktop]") {
		t.Error("publish does not wait for the desktop tarballs")
	}
	inOrder(t, "release.yml publish job", publish,
		"name: Fetch the desktop tarballs",
		"pattern: desktop-linux-*",
		"path: dist",
		"name: Build the release assets",
		"REQUIRE_DESKTOP: 1",
		// build-release.sh builds the Debian packages under REQUIRE_DESKTOP,
		// and build-deb.sh refuses to without a Maintainer field.
		"DEB_MAINTAINER: ",
		"run: scripts/build-release.sh",
		"name: Sign the checksums",
		"name: Attest the build provenance",
		`gh release upload "$TAG" dist/* --clobber`)
}

// The signed dmg is uploaded to the release by hand after this workflow. A
// re-run of publish must leave it alone: it uploads only what it built and
// deletes nothing.
func TestReleaseWorkflowLeavesALaterAssetAlone(t *testing.T) {
	// Commands only: the comments quote the upload line too.
	var commands []string
	for _, line := range strings.Split(workflow(t, "release.yml"), "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "#") {
			commands = append(commands, l)
		}
	}
	var uploads []string
	for _, l := range commands {
		for _, forbidden := range []string{"delete-asset", "gh release delete", "gh release edit"} {
			if strings.Contains(l, forbidden) {
				t.Errorf("release.yml runs %q, which could remove an asset added after it", l)
			}
		}
		if strings.HasPrefix(l, "gh release upload ") {
			uploads = append(uploads, l)
		}
	}
	if len(uploads) != 1 || uploads[0] != `gh release upload "$TAG" dist/* --clobber` {
		t.Errorf("release.yml uploads %q; want exactly the assets in dist", uploads)
	}
}

// Every commit builds and opens every desktop shell somewhere: the Linux
// window on both architectures, the macOS app with its Swift tests, and the
// Windows window, full and mini.
func TestCIWorkflowBuildsEveryDesktopShell(t *testing.T) {
	yml := workflow(t, "ci.yml")
	const forkGuard = "github.event.pull_request.head.repo.full_name != github.repository"

	linux := job(t, yml, "desktop-linux")
	nativeDesktopMatrix(t, "ci.yml desktop-linux job", linux)
	if !strings.Contains(linux, "CGO_ENABLED=1 go -C desktop/linux test -race -count=1 ./...") {
		t.Error("the desktop module's tests run nowhere: the root module's ./... stops at its go.mod")
	}
	// The packages from the tarball the smoke just opened, read back by dpkg:
	// otherwise the first build of a .deb is a tag's.
	inOrder(t, "ci.yml desktop-linux job", linux,
		"scripts/smoke-desktop-linux.sh",
		"DEB_MAINTAINER: ",
		`packaging/deb/build-deb.sh 0.0.0-ci "$ARCH"`,
		"dpkg-deb --info",
		"dpkg-deb --contents")

	mac := job(t, yml, "macos-app")
	if !strings.Contains(mac, "runs-on: macos-latest") {
		t.Error("the macOS app job is not on a macOS runner")
	}
	inOrder(t, "ci.yml macos-app job", mac,
		"swift test --package-path macos/CcdadKit",
		`macos/build.sh "$RUNNER_TEMP/dist"`)

	win := job(t, yml, "windows-app")
	if !strings.Contains(win, "runs-on: windows-latest") || !strings.Contains(win, "run: scripts/smoke-app-windows.sh") {
		t.Error("the Windows window is not opened on a Windows runner")
	}

	for name, block := range map[string]string{"desktop-linux": linux, "macos-app": mac, "windows-app": win} {
		if !strings.Contains(block, forkGuard) {
			t.Errorf("ci.yml job %s has no fork guard, so a same-repository pull request runs it twice", name)
		}
	}
}

// The smoke script checks the exact line `ccdad app --smoke` prints, for the
// exact title the stub page carries per case, and asks for the cases by the
// names the flag takes; the two are written in two languages and only this
// holds them together.
func TestTheWindowsSmokeScriptReadsWhatTheAppPrints(t *testing.T) {
	raw, err := os.ReadFile("smoke-app-windows.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	if !strings.Contains(script, `"ccdad app: smoke: ok: loaded \"ccdad smoke page $want\""`) {
		t.Error("smoke-app-windows.sh does not look for the line ccdad app --smoke prints")
	}
	if !strings.Contains(script, "for mode in main mini moved fragment errorpage; do") || !strings.Contains(script, "flags=--smoke=$mode") {
		t.Error("smoke-app-windows.sh does not run the reopen cases ccdad app --smoke=<case> offers")
	}
	app, err := os.ReadFile(filepath.Join("..", "internal", "cli", "app_smoke.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ccdad app: smoke: ok: loaded %q\n"`, `"ccdad smoke page mini"`, `"ccdad smoke page main"`,
		`"ccdad smoke page reopened"`, `smokeMoved smokeCase = "moved"`, `smokeFragment smokeCase = "fragment"`,
		`smokeErrorPage smokeCase = "errorpage"`} {
		if !strings.Contains(string(app), want) {
			t.Errorf("internal/cli/app_smoke.go no longer has %s, which smoke-app-windows.sh matches", want)
		}
	}
}

// The Linux smoke serves the window the stub daemon `ccdad app --smoke` opens
// the Windows window on, case by case, rather than a copy of its pages and
// tokens: the copy had no test holding it to the original.
func TestTheLinuxSmokeScriptServesTheAppsStub(t *testing.T) {
	raw, err := os.ReadFile("smoke-desktop-linux.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	for _, want := range []string{
		"for mode in main mini moved fragment errorpage; do",
		`*) serve=$mode mini= want="ccdad smoke page reopened" ;;`,
		`"$ccdad" app --smoke-serve="$serve" $mini >"$work/endpoint"`,
		`grep -qxF "ccdad-desktop: smoke: ok: loaded \"$want\"" "$work/log"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("smoke-desktop-linux.sh does not have %s", want)
		}
	}
	// What the stub daemon owns, which the script must not say again.
	for _, copied := range []string{"python3", "smokeHash", "app.js", "/v1/session", "0123456789abcdef", "fedcba9876543210", "ccdad: reopen"} {
		if strings.Contains(script, copied) {
			t.Errorf("smoke-desktop-linux.sh carries %q, which the stub daemon in internal/cli/app_smoke.go owns", copied)
		}
	}
	app, err := os.ReadFile(filepath.Join("..", "internal", "cli", "app_smoke.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`smokeServeFlag = "smoke-serve"`, `smokePage smokeCase = "page"`, `smokeAppURLPath = "/smoke/app-url"`} {
		if !strings.Contains(string(app), want) {
			t.Errorf("internal/cli/app_smoke.go no longer has %s, which smoke-desktop-linux.sh relies on", want)
		}
	}
}
