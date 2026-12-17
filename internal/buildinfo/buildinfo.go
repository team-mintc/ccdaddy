// Package buildinfo carries the version stamped in at link time.
package buildinfo

import "runtime/debug"

// Version and Commit are overridden at build time with
// -ldflags "-X github.com/team-mintc/ccdaddy/internal/buildinfo.Version=1.2.3".
var (
	Version = "dev"
	Commit  = ""
	// InstallMethod names who owns this copy of the binary when that is not
	// the binary itself. Empty is every ordinary install: the installer, a
	// release archive, go install. macos/build.sh stamps InstallAppBundle into
	// the copy it puts inside Ccdad.app.
	InstallMethod = ""
)

// InstallAppBundle is the InstallMethod of the copy inside Ccdad.app. That copy
// is sealed by the app's code signature, so replacing it in place would break
// the signature; the app is updated as a whole instead.
const InstallAppBundle = "app-bundle"

// AppBundle reports whether this binary is the copy inside Ccdad.app.
func AppBundle() bool { return InstallMethod == InstallAppBundle }

// String renders the version for `ccdad --version`. When the binary was built
// without ldflags (go install, go run), Go stamps VCS data into BuildInfo, so
// fall back to that rather than reporting nothing useful.
func String() string {
	v := Version
	c := Commit
	if c == "" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" {
					c = s.Value
					break
				}
			}
		}
	}
	if c == "" {
		return v
	}
	if len(c) > 12 {
		c = c[:12]
	}
	return v + " (" + c + ")"
}
