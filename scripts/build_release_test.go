// Package scripts tests the shell and PowerShell entry points that ship
// alongside the binary. It has no non-test source: the artefacts under test are
// scripts/build-release.sh, install.sh and install.ps1, and the tests exist
// because nothing else in the repository constrains them.
package scripts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The six assets a release ships. Both installers compute these names
// independently, so this list is the contract between three files.
var releaseAssets = []string{
	"ccdad-darwin-amd64",
	"ccdad-darwin-arm64",
	"ccdad-linux-amd64",
	"ccdad-linux-arm64",
	"ccdad-windows-amd64.exe",
	"ccdad-windows-arm64.exe",
}

// releaseNotices ship beside the binaries and are hashed into the same sums
// file. BSD-3-Clause and Apache-2.0 require their notices to accompany a BINARY
// distribution, and somebody who downloads one asset from the releases page has
// received eight modules' worth of licensed code without ever seeing the
// repository. They are asserted here rather than left to a human because the
// failure mode is silent: a release that ships without them looks identical.
var releaseNotices = []string{
	"LICENSE",
	"NOTICE",
	"THIRD-PARTY-LICENSES.txt",
}

// desktopTarballs are the Linux desktop window's release assets. They are
// built by scripts/build-desktop-linux.sh on a runner of each architecture
// and put into dist before build-release.sh runs, which must keep them and
// hash them with everything else.
var desktopTarballs = []string{
	"ccdad-desktop-linux-amd64.tar.gz",
	"ccdad-desktop-linux-arm64.tar.gz",
}

// releaseFiles is everything in dist after build-release.sh besides the sums
// file itself: its own output and the desktop tarballs buildRelease seeds.
func releaseFiles() []string {
	files := append(slices.Clone(releaseAssets), desktopTarballs...)
	return append(files, releaseNotices...)
}

const (
	stampedVersion = "9.9.9-test"
	stampedCommit  = "0123456789abcdef0123456789abcdef01234567"
)

// The line shape both installers extract with: sixty-four lowercase hex, TWO
// spaces, then the asset name and nothing else. \S rather than . is deliberate
// — it makes a CRLF sums file, which .gitattributes exists to prevent, fail
// here rather than in a user's shell.
var sumsLine = regexp.MustCompile(`^([0-9a-f]{64})  (\S+)$`)

// buildRelease runs scripts/build-release.sh into a fresh directory and returns
// it. The directory is pre-seeded with a stale asset and a stale sums file,
// because a dist/ carried between runs is the normal case on a developer's
// machine and on a re-run of a release job -- and with the desktop tarballs,
// because that is how the release job hands them over.
func buildRelease(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("cross-compiles six targets")
	}
	if runtime.GOOS == "windows" {
		// The script runs on the ubuntu-latest release runner, and this is the
		// only place it would ever run anywhere else. It could not run here as
		// written in any case: exec hands bash an absolute C:\… path, and the
		// script locates its own repository with `dirname -- "$0"`, which
		// splits on "/" and answers "." for a backslash path.
		t.Skip("the release builds on ubuntu-latest")
	}
	dist := t.TempDir()
	for name, body := range map[string]string{
		"ccdad-freebsd-amd64":    "a target this repository does not ship",
		"sha256sums.txt":         "stale contents\n",
		"sha256sums.txt.minisig": "a signature over an earlier run's sums file\n",
		desktopTarballs[0]:       "pretend amd64 desktop tarball\n",
		desktopTarballs[1]:       "pretend arm64 desktop tarball\n",
		// Named like a tarball and not one: a leftover like any other.
		desktopTarballs[0] + ".partial": "half a download\n",
		// An earlier release's packages. They carry an earlier run's ccdad,
		// so they are swept with the binaries rather than kept like a tarball.
		"ccdad_0.0.1_amd64.deb":         "a stale package\n",
		"ccdad-desktop_0.0.1_amd64.deb": "a stale package\n",
	} {
		if err := os.WriteFile(filepath.Join(dist, name), []byte(body), 0o644); err != nil {
			t.Fatalf("seeding %s: %v", name, err)
		}
	}

	out, err := buildReleaseCmd(t, dist).CombinedOutput()
	if err != nil {
		t.Fatalf("build-release.sh: %v\n%s", err, out)
	}
	return dist
}

// buildReleaseCmd is scripts/build-release.sh writing into dist, stamped with
// stampedVersion and stampedCommit, with env added to the environment.
func buildReleaseCmd(t *testing.T, dist string, env ...string) *exec.Cmd {
	t.Helper()
	script, err := filepath.Abs("build-release.sh")
	if err != nil {
		t.Fatalf("resolving build-release.sh: %v", err)
	}
	cmd := exec.Command("bash", script, dist)
	// Deliberately not the repository: the script is invoked from the workspace
	// root by Actions and from anywhere by a human, so it has to locate its own
	// repository root rather than trust the working directory.
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(),
		"VERSION="+stampedVersion,
		"COMMIT="+stampedCommit,
		// A release job has this set; the version must come from VERSION here
		// regardless.
		"GITHUB_REF_NAME=",
	)
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

func TestBuildReleaseShipsSixAssetsAndAMatchingSumsFile(t *testing.T) {
	dist := buildRelease(t)

	entries, err := os.ReadDir(dist)
	if err != nil {
		t.Fatalf("reading %s: %v", dist, err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(got)
	want := append(releaseFiles(), "sha256sums.txt")
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("dist contains %v, want %v — the asset names are what both installers compute, "+
			"and a leftover from an earlier run must not survive into the sums file", got, want)
	}
}

func TestBuildReleaseSumsFileIsTheFormatTheInstallersParse(t *testing.T) {
	dist := buildRelease(t)

	raw, err := os.ReadFile(filepath.Join(dist, "sha256sums.txt"))
	if err != nil {
		t.Fatalf("reading sha256sums.txt: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")

	listed := make(map[string]string, len(lines))
	for i, line := range lines {
		m := sumsLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("sha256sums.txt line %d = %q, want %q — the installers match "+
				"^[0-9a-f]{64}  ${ASSET}$, so one space or a stray \\r verifies nothing at all",
				i+1, line, "<64 lowercase hex><space><space><asset>")
		}
		listed[m[2]] = m[1]
	}

	names := make([]string, 0, len(listed))
	for name := range listed {
		names = append(names, name)
	}
	slices.Sort(names)
	wantListed := releaseFiles()
	slices.Sort(wantListed)
	if !slices.Equal(names, wantListed) {
		t.Fatalf("sha256sums.txt lists %v, want %v", names, wantListed)
	}

	// The binaries come FIRST in the file. Both installers run a shape check
	// ("does this look like a checksum file at all") before their anchored
	// per-asset match, and a file that opened with something else would be the
	// kind of thing that passes here and fails on a user's machine. The
	// desktop tarballs follow them, and the notices close the file.
	order := append(slices.Clone(releaseAssets), desktopTarballs...)
	for i, name := range order {
		if got := sumsLine.FindStringSubmatch(lines[i])[2]; got != name {
			t.Errorf("sha256sums.txt line %d names %q, want %q — binaries, then desktop tarballs, then notices", i+1, got, name)
		}
	}

	for name, sum := range listed {
		body, err := os.ReadFile(filepath.Join(dist, name))
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		digest := sha256.Sum256(body)
		if got := hex.EncodeToString(digest[:]); got != sum {
			t.Errorf("%s: sums file says %s, bytes on disk hash to %s", name, sum, got)
		}
	}
}

// The defect this pins is silent. The obvious stamp, `-X main.version=…`,
// names a symbol cmd/ccdad/main.go does not declare — the version lives in
// internal/buildinfo — and the linker accepts an unmatched -X without a
// warning, so the build succeeds, the release publishes, and every binary
// reports "dev". Only running one and reading its version catches it.
func TestBuildReleaseStampsTheVersionIntoTheBinary(t *testing.T) {
	dist := buildRelease(t)

	asset := "ccdad-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	if !slices.Contains(releaseAssets, asset) {
		t.Skipf("no release asset for %s/%s to run natively", runtime.GOOS, runtime.GOARCH)
	}

	out, err := exec.Command(filepath.Join(dist, asset), "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("%s --version: %v\n%s", asset, err, out)
	}
	got := strings.TrimSpace(string(out))
	want := "ccdad version " + stampedVersion + " (" + stampedCommit[:12] + ")"
	if got != want {
		t.Errorf("%s --version = %q, want %q — a binary that answers \"dev\" here was linked "+
			"against a symbol that does not exist", asset, got, want)
	}
}

// Both stamps are fail-closed for the same reason: the linker and
// buildinfo.String() between them turn a missing stamp into a plausible wrong
// answer rather than an error. A version that cannot be determined would
// silently become "dev", and a commit that cannot be determined would silently
// become whatever tree debug.ReadBuildInfo() saw. Neither is discoverable once
// a tag is public, so the script refuses instead.
func TestBuildReleaseRefusesToBuildWithoutAStampToApply(t *testing.T) {
	// The guards are reached only where git cannot answer, so the script is
	// copied out of the repository to be run.
	root := t.TempDir()
	if err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Run(); err == nil {
		t.Skipf("%s is inside a git repository, so neither guard can be reached", root)
	}
	if err := os.Mkdir(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatalf("creating scripts dir: %v", err)
	}
	// release-stamp.sh too: the guards live there, sourced.
	for _, name := range []string{"build-release.sh", "release-stamp.sh"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(root, "scripts", name), body, 0o755); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	script := filepath.Join(root, "scripts", "build-release.sh")

	for _, tc := range []struct {
		name    string
		version string
		env     []string
		want    string
	}{
		{"no version", "", nil, "cannot determine a version to stamp"},
		{"no commit", stampedVersion, nil, "cannot determine a commit to stamp"},
		// Actions sets GITHUB_REF_NAME on every run, and on a branch push it
		// is the branch: "main" is not a version.
		{"a branch name", "", []string{"GITHUB_REF_TYPE=branch", "GITHUB_REF_NAME=main"}, "cannot determine a version to stamp"},
		// The tag is: it gets past the version guard and stops at the commit.
		{"a tag", "", []string{"GITHUB_REF_TYPE=tag", "GITHUB_REF_NAME=v1.2.3"}, "cannot determine a commit to stamp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", script, t.TempDir())
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(),
				"VERSION="+tc.version,
				"COMMIT=",
				"GITHUB_REF_NAME=",
				"GITHUB_REF_TYPE=",
			)
			cmd.Env = append(cmd.Env, tc.env...)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("build-release.sh exited 0 with nothing to stamp:\n%s", out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Errorf("build-release.sh said:\n%s\nwant a message containing %q", out, tc.want)
			}
		})
	}
}

// The sums file is generated by globbing what landed, not by replaying the
// target list, so that a build which loses one target still publishes a sums
// file describing its own assets rather than one naming a binary nobody can
// download. That difference is invisible on a clean build — both spellings
// produce identical output — so it can only be pinned by making a target fail.
func TestBuildReleaseStillDescribesItselfWhenATargetFails(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles five targets")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the shim below is an extensionless shebang script, which only the bash layer resolves")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("locating go: %v", err)
	}
	// A go(1) that refuses exactly one target and is otherwise the real thing.
	shimDir := t.TempDir()
	shim := "#!/usr/bin/env bash\n" +
		"if [ \"${GOOS:-}\" = darwin ] && [ \"${GOARCH:-}\" = arm64 ]; then\n" +
		"\techo 'shim: this target is broken' >&2\n" +
		"\texit 1\n" +
		"fi\n" +
		"exec " + goBin + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(shimDir, "go"), []byte(shim), 0o755); err != nil {
		t.Fatalf("writing the go shim: %v", err)
	}

	script, err := filepath.Abs("build-release.sh")
	if err != nil {
		t.Fatalf("resolving build-release.sh: %v", err)
	}
	dist := t.TempDir()
	cmd := exec.Command("bash", script, dist)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(),
		"VERSION="+stampedVersion,
		"COMMIT="+stampedCommit,
		"GITHUB_REF_NAME=",
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("build-release.sh exited 0 with a target unbuilt:\n%s", out)
	}
	if !strings.Contains(string(out), "failed for: darwin/arm64") {
		t.Errorf("build-release.sh said:\n%s\nwant it to name the target that failed", out)
	}

	shipped := slices.DeleteFunc(slices.Clone(releaseAssets), func(a string) bool {
		return a == "ccdad-darwin-arm64"
	})
	entries, err := os.ReadDir(dist)
	if err != nil {
		t.Fatalf("reading %s: %v", dist, err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(got)
	want := append(slices.Clone(shipped), releaseNotices...)
	want = append(want, "sha256sums.txt")
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("dist contains %v, want %v", got, want)
	}

	raw, err := os.ReadFile(filepath.Join(dist, "sha256sums.txt"))
	if err != nil {
		t.Fatalf("reading sha256sums.txt: %v", err)
	}
	var listed []string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		m := sumsLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("sha256sums.txt line %q does not parse", line)
		}
		listed = append(listed, m[2])
	}
	slices.Sort(listed)
	// The notices ship whether or not every target built: they describe the
	// binaries that DID land, and a partial release still distributes them.
	wantListed := append(slices.Clone(shipped), releaseNotices...)
	slices.Sort(wantListed)
	if !slices.Equal(listed, wantListed) {
		t.Fatalf("sha256sums.txt lists %v, want %v — a sums file must not name an asset the release does not have", listed, wantListed)
	}
}

// The one seam between the three files: build-release.sh decides the asset
// names, and each installer computes its own half of the list independently.
// Nothing else would notice the two halves drifting apart, because each side's
// tests are self-consistent - the release would simply publish assets no
// installer asks for.
func TestTheInstallersBetweenThemCoverEveryAsset(t *testing.T) {
	both := append(slices.Clone(unixAssets), windowsAssets...)
	slices.Sort(both)
	if !slices.Equal(both, releaseAssets) {
		t.Errorf("install.sh and install.ps1 between them resolve to %v, but the release ships %v", both, releaseAssets)
	}
}

// The release job sets REQUIRE_DESKTOP=1, because the tarballs come from
// other jobs and a re-run after their artifacts expired would otherwise
// publish a sums file that no longer covers the tarballs already on the
// release. The refusal comes before the six builds.
func TestBuildReleaseRefusesADistWithoutTheDesktopTarballsWhenTheyAreRequired(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the release builds on ubuntu-latest")
	}
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, desktopTarballs[0]), []byte("only one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := buildReleaseCmd(t, dist, "REQUIRE_DESKTOP=1", "DEB_MAINTAINER=Test <test@example.com>").CombinedOutput()
	if err == nil {
		t.Fatalf("build-release.sh exited 0 with %s missing:\n%s", desktopTarballs[1], out)
	}
	if !strings.Contains(string(out), desktopTarballs[1]+" is missing") {
		t.Errorf("build-release.sh said:\n%s\nwant it to name the missing tarball", out)
	}
	if _, err := os.Stat(filepath.Join(dist, "ccdad-linux-amd64")); !os.IsNotExist(err) {
		t.Errorf("build-release.sh built before refusing (stat err: %v)", err)
	}
}

// The packages need a Maintainer field, and the release job is the one place
// that supplies it. Missing, the run is refused before six builds rather than
// after them, at the first package.
func TestBuildReleaseRefusesToPackageWithoutAMaintainer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the release builds on ubuntu-latest")
	}
	dist := t.TempDir()
	for _, name := range desktopTarballs {
		if err := os.WriteFile(filepath.Join(dist, name), []byte("tarball\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := buildReleaseCmd(t, dist, "REQUIRE_DESKTOP=1", "DEB_MAINTAINER=").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "set DEB_MAINTAINER") {
		t.Fatalf("build-release.sh: %v\n%s\nwant a refusal naming DEB_MAINTAINER", err, out)
	}
	if _, err := os.Stat(filepath.Join(dist, "ccdad-linux-amd64")); !os.IsNotExist(err) {
		t.Errorf("build-release.sh built before refusing (stat err: %v)", err)
	}
}

// releaseDebs are the Debian packages a release built at stampedVersion
// ships, in the order the sums file lists them. The names keep the release's
// "-": a GitHub release renames an asset whose name holds the "~" of the
// packages' Debian Version field, and the sums file would then name a file
// the release does not have.
var releaseDebs = []string{
	"ccdad_9.9.9-test_amd64.deb",
	"ccdad_9.9.9-test_arm64.deb",
	"ccdad-desktop_9.9.9-test_amd64.deb",
	"ccdad-desktop_9.9.9-test_arm64.deb",
}

// The release builds the Debian packages itself, from the very binaries it
// publishes: a deb that installed a different build of ccdad than the one
// beside it in the release would be a binary no checksum and no attestation
// describes. They are hashed into the one signed sums file, after the
// tarballs and before the notices.
func TestBuildReleasePackagesTheBinariesItPublishes(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles six targets")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the packages are built on the ubuntu-latest release runner")
	}
	for _, tool := range []string{"dpkg-deb", "readelf"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	// A real glibc-linked ELF as both windows, so build-deb reads a floor
	// from each rather than falling back to this machine's glibc, which it
	// refuses for the architecture this machine is not. Both are this
	// machine's own ELF, so this does not show readelf reading an ELF of the
	// other architecture; that is readelf's own property.
	window, err := os.ReadFile("/bin/true")
	if err != nil {
		t.Skip("no /bin/true to stand in for the window")
	}
	dist := t.TempDir()
	for _, name := range desktopTarballs {
		if err := os.WriteFile(filepath.Join(dist, name), desktopTarballHolding(t, string(window)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := buildReleaseCmd(t, dist, "REQUIRE_DESKTOP=1", "DEB_MAINTAINER=Test Maintainer <test@example.com>").CombinedOutput()
	if err != nil {
		t.Fatalf("build-release.sh: %v\n%s", err, out)
	}

	raw, err := os.ReadFile(filepath.Join(dist, "sha256sums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		m := sumsLine.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("sha256sums.txt line %q is not the installers' shape", line)
		}
		listed = append(listed, m[2])
	}
	want := slices.Concat(releaseAssets, desktopTarballs, releaseDebs, releaseNotices)
	if !slices.Equal(listed, want) {
		t.Fatalf("sha256sums.txt lists\n%v\nwant\n%v", listed, want)
	}

	for _, arch := range []string{"amd64", "arm64"} {
		published, err := os.ReadFile(filepath.Join(dist, "ccdad-linux-"+arch))
		if err != nil {
			t.Fatal(err)
		}
		deb := filepath.Join(dist, "ccdad_9.9.9-test_"+arch+".deb")
		packaged, err := exec.Command("sh", "-c", `dpkg-deb --fsys-tarfile "$1" | tar -xOf - ./usr/bin/ccdad`, "sh", deb).Output()
		if err != nil {
			t.Fatalf("extracting /usr/bin/ccdad from %s: %v", deb, err)
		}
		if !bytes.Equal(packaged, published) {
			t.Errorf("%s installs a ccdad that is not the published ccdad-linux-%s", deb, arch)
		}
		desk := filepath.Join(dist, "ccdad-desktop_9.9.9-test_"+arch+".deb")
		depends, err := exec.Command("dpkg-deb", "-f", desk, "Depends").Output()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(depends), "ccdad (= 9.9.9~test), libc6 (>= 2.") {
			t.Errorf("%s depends on %q", desk, depends)
		}
	}
}
