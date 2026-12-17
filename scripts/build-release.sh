#!/usr/bin/env bash
#
# Build the six release assets plus sha256sums.txt into a distribution
# directory. This is the single source of truth for the core asset names, and
# it applies the link-time version stamp scripts/release-stamp.sh defines: both
# installers, the sums file, the build-provenance attestation subject and the
# post-release smoke test all compute from what this script writes, so a wrong
# name or a missing stamp is wrong in four places at once and is only
# discovered after a public tag exists.
#
# Usage:
#   scripts/build-release.sh [dist-dir]     # default: <repo>/dist
#
# Environment:
#   VERSION, COMMIT  the stamp; see scripts/release-stamp.sh for the defaults.
#   REQUIRE_DESKTOP  when 1, refuse to write a sums file unless both desktop
#                    tarballs are in the directory, and build the Debian
#                    packages from them. The release job sets it.
#   DEB_MAINTAINER   the packages' Maintainer field; required with
#                    REQUIRE_DESKTOP=1 (see packaging/deb/build-deb.sh).
#
# The six binaries, the notices and the Debian packages are this script's. The
# Linux desktop tarballs (ccdad-desktop-linux-<arch>.tar.gz, from
# scripts/build-desktop-linux.sh) are built on runners of their own
# architecture and put into the same directory BEFORE this runs; they are left
# alone by the sweep and hashed into sha256sums.txt with everything else, so
# one signature covers the release.
#
# The packages, ccdad_<version>_<arch>.deb and ccdad-desktop_<version>_<arch>.deb
# for amd64 and arm64, are built HERE rather than beside the tarballs, because
# the ccdad they carry has to be the ccdad-linux-<arch> this script has just
# built: a second build of the same commit on another runner is a second set
# of bytes nobody has hashed, and the deb would then install a binary that is
# not the one the release publishes. They need dpkg-deb, which is why only
# REQUIRE_DESKTOP=1 -- the release runner, which is Ubuntu -- builds them.
#
# Two things this deliberately does not do:
#
#   * It never post-processes the binaries. `strip` or UPX after linking breaks
#     the ad-hoc LC_CODE_SIGNATURE the Go linker emits for darwin/arm64, and the
#     result is SIGKILLed on Apple Silicon with no diagnostic. `-s -w` at link
#     time is safe and the signature survives it.
#   * It never passes -buildvcs=false. `go build` refuses to run inside a git
#     repository when it cannot exec git ("error obtaining VCS status"), and the
#     tempting fix also kills the debug.ReadBuildInfo fallback that gives
#     `go install`-built binaries a commit. A slim build container needs git
#     installed instead.

set -euo pipefail

# The sums file is consumed by an anchored regex in both installers, and the
# glob below decides its line order. Pin the collation so the file does not
# depend on the builder's locale.
export LC_ALL=C

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)

dist=${1:-$repo_root/dist}
mkdir -p -- "$dist"
dist=$(CDPATH= cd -- "$dist" && pwd)

stamp_prog=build-release
# shellcheck source=scripts/release-stamp.sh
. "$script_dir/release-stamp.sh"

targets="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"

cd -- "$repo_root"

# The notice files ship WITH the binaries, not only in the repository.
# BSD-3-Clause and Apache-2.0 both require their notices to accompany a BINARY
# distribution, and a GitHub release is a binary distribution: somebody who
# downloads ccdad-linux-amd64 and never clones the repository has still received
# eight modules' worth of licensed code. They are hashed into sha256sums.txt
# with everything else, so they are covered by the same checksum and the same
# provenance attestation as the binaries.
notices="LICENSE NOTICE THIRD-PARTY-LICENSES.txt"

# Sweep before building, not after, so the glob below sees exactly what this
# run produced. An asset left over from an earlier run with a different target
# list would otherwise be hashed into the sums file and then attested and
# published, with nothing in the release that explains where it came from.
#
# Everything named ccdad-* is swept except the two desktop tarballs, by their
# exact names: a tarball in the directory was put there on purpose by the job
# that built it, which this script cannot rebuild, and sweeping it would
# publish a release without it. Anything else that merely starts with
# ccdad-desktop- (a partial download, a renamed copy, an earlier run's
# ccdad-desktop deb) goes like any leftover, and so does every ccdad_*.deb:
# the packages are rebuilt from this run's binaries or not shipped at all.
#
# The signature is swept too even though this script never produces one: it is
# written into this same directory by the release workflow, and a stale one left
# beside a fresh sums file is worse than a missing one -- `gh release upload
# dist/*` would publish a signature over checksums that no longer exist.
desktop_tarballs="ccdad-desktop-linux-amd64.tar.gz ccdad-desktop-linux-arm64.tar.gz"
for f in "$dist"/ccdad-*; do
	case " $desktop_tarballs " in
	*" ${f##*/} "*) ;;
	*) rm -f -- "$f" ;;
	esac
done
rm -f -- "$dist"/ccdad_*.deb "$dist"/sha256sums.txt "$dist"/sha256sums.txt.minisig
for notice in $notices; do
	rm -f -- "$dist/$notice"
done

# Before six builds, not after: a release re-run after the build artifacts
# expired would otherwise publish a sums file that no longer covers the
# tarballs already on the release.
# The packages' prerequisites are checked here for the same reason.
if [ "${REQUIRE_DESKTOP:-}" = 1 ]; then
	for tarball in $desktop_tarballs; do
		if [ ! -f "$dist/$tarball" ]; then
			echo "build-release: $tarball is missing from $dist, and REQUIRE_DESKTOP=1" >&2
			exit 1
		fi
	done
	if [ -z "${DEB_MAINTAINER:-}" ]; then
		echo "build-release: REQUIRE_DESKTOP=1 builds the Debian packages; set DEB_MAINTAINER" >&2
		exit 1
	fi
	if ! command -v dpkg-deb >/dev/null 2>&1; then
		echo "build-release: REQUIRE_DESKTOP=1 builds the Debian packages, and dpkg-deb is not installed" >&2
		exit 1
	fi
fi

failed=
for target in $targets; do
	goos=${target%/*}
	goarch=${target#*/}
	ext=
	if [ "$goos" = windows ]; then
		ext=.exe
	fi
	asset=ccdad-$goos-$goarch$ext
	echo "build-release: $asset ($version)" >&2
	if ! GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 \
		go build -trimpath -ldflags "$stamp_ldflags" -o "$dist/$asset" ./cmd/ccdad; then
		failed="$failed $target"
	fi
done

# The packages, from the two Linux binaries just built and the tarballs the
# desktop jobs handed over. Skipped for an architecture whose binary failed to
# build: the failure is already recorded and fails the run below.
if [ "${REQUIRE_DESKTOP:-}" = 1 ]; then
	for arch in amd64 arm64; do
		[ -f "$dist/ccdad-linux-$arch" ] || continue
		if ! "$repo_root/packaging/deb/build-deb.sh" "$version" "$arch" \
			"$dist/ccdad-linux-$arch" "$dist/ccdad-desktop-linux-$arch.tar.gz" "$dist"; then
			failed="$failed deb/$arch"
		fi
	done
fi

for notice in $notices; do
	[ -f "$repo_root/$notice" ] || {
		echo "build-release: $notice is missing from the repository" >&2
		exit 1
	}
	cp -- "$repo_root/$notice" "$dist/$notice"
done

# Glob what actually landed rather than replaying the target list: a partial
# build then still gets a sums file that matches its own assets, instead of one
# naming a binary nobody can download.
cd -- "$dist"
shopt -s nullglob
assets=(ccdad-darwin-* ccdad-linux-* ccdad-windows-*)
desktop=()
for tarball in $desktop_tarballs; do
	if [ -f "$tarball" ]; then
		desktop+=("$tarball")
	fi
done
debs=(ccdad_*.deb ccdad-desktop_*.deb)
shopt -u nullglob
if [ ${#assets[@]} -eq 0 ]; then
	echo "build-release: no assets in $dist" >&2
	exit 1
fi
# The binaries first, then the desktop tarballs and packages, then the
# notices, so the file the installers parse opens with the lines they are
# looking for. Both
# installers match their own asset with an anchored per-line regex, so the
# extra lines are inert to them -- but the shape check they run first ("does
# this look like a checksum file") would fail on a file that led with
# something else.
# The +-expansion is for bash 3.2 (macOS), where an empty array under set -u
# is an unbound variable.
sums_inputs=("${assets[@]}" ${desktop[@]+"${desktop[@]}"} ${debs[@]+"${debs[@]}"})
for notice in $notices; do
	sums_inputs+=("$notice")
done
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum -- "${sums_inputs[@]}" >sha256sums.txt
else
	shasum -a 256 -- "${sums_inputs[@]}" >sha256sums.txt
fi

echo "build-release: ${#assets[@]} binary asset(s), ${#desktop[@]} desktop tarball(s), ${#debs[@]} Debian package(s), ${#sums_inputs[@]} sums line(s) in $dist" >&2

if [ -n "$failed" ]; then
	echo "build-release: failed for:$failed" >&2
	exit 1
fi
