# shellcheck shell=bash
#
# The link-time version stamp, sourced by every script that builds a binary
# for a release: scripts/build-release.sh (ccdad), scripts/build-desktop-linux.sh
# (ccdad-desktop) and macos/build.sh (the ccdad inside Ccdad.app). One copy, so
# the window and the ccdad it ships beside report one version from the same
# inputs.
#
# Sourced, never run. The caller sets:
#
#   repo_root   the repository root
#   stamp_prog  the name its error messages start with
#
# and gets back:
#
#   version        VERSION; else the tag Actions is building (GITHUB_REF_NAME,
#                  but not a branch name); else `git describe --tags --always
#                  --dirty`. Any leading "v" is dropped.
#   commit         COMMIT; else `git rev-parse HEAD`.
#   stamp_pkg      the import path the -X flags name.
#   stamp_ldflags  -s -w and the two -X flags.
#
# Neither value may be empty. An unstamped Version is reported as "dev", and
# an unstamped Commit falls through to debug.ReadBuildInfo(), which reports
# the commit of whatever tree the builder happened to be in; neither is
# discoverable once a tag is public, so the build is refused instead.

version=${VERSION:-}
if [ -z "$version" ]; then
	ref=
	if [ "${GITHUB_REF_TYPE:-tag}" = tag ]; then
		ref=${GITHUB_REF_NAME:-}
	fi
	if [ -n "$ref" ]; then
		version=$ref
	else
		version=$(git -C "$repo_root" describe --tags --always --dirty 2>/dev/null || true)
	fi
fi
version=${version#v}
if [ -z "$version" ]; then
	echo "$stamp_prog: cannot determine a version to stamp; set VERSION" >&2
	exit 1
fi

commit=${COMMIT:-$(git -C "$repo_root" rev-parse HEAD 2>/dev/null || true)}
if [ -z "$commit" ]; then
	echo "$stamp_prog: cannot determine a commit to stamp; set COMMIT" >&2
	exit 1
fi

# The linker accepts an unmatched -X without a warning, so a wrong symbol path
# here fails silently and the binary reports "dev". The package path must be
# the full import path of internal/buildinfo, not main.
stamp_pkg=github.com/team-mintc/ccdaddy/internal/buildinfo
# shellcheck disable=SC2034 # read by the sourcing script
stamp_ldflags="-s -w -X ${stamp_pkg}.Version=${version} -X ${stamp_pkg}.Commit=${commit}"
