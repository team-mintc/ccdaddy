#!/usr/bin/env bash
#
# Build the two Debian packages for one release and architecture.
#
# Usage:
#   packaging/deb/build-deb.sh <version> <amd64|arm64> <ccdad> <ccdad-desktop-tarball> [out-dir]
#
#   <ccdad>                  the release binary, ccdad-linux-<arch>
#   <ccdad-desktop-tarball>  ccdad-desktop-linux-<arch>.tar.gz from
#                            scripts/build-desktop-linux.sh
#   out-dir                  default: dist/
#
# Writes <out-dir>/ccdad_<version>_<arch>.deb and
# <out-dir>/ccdad-desktop_<version>_<arch>.deb, named with the release's own
# version (1.2.3-rc.1); the packages' Version field is the Debian spelling of
# it (1.2.3~rc.1).
#
#   ccdad          /usr/bin/ccdad, and nothing it links: a server installs
#                  this one and gets no GTK.
#   ccdad-desktop  /usr/bin/ccdad-desktop with its menu entry and icons, and
#                  /etc/xdg/autostart/ccdad-tray.desktop, which starts
#                  `ccdad tray` at every desktop login. Depends on ccdad of the
#                  same version and on GTK 3 and WebKitGTK 4.1.
#
# The autostart entry is internal/desktop/autostart/ccdad-tray.desktop, the
# same file ccdad renders per user for `ccdad desktop autostart on`; a user
# entry of that name overrides this one, which is how `ccdad desktop autostart
# off` switches it off for one user.
#
# Requires dpkg-deb (Debian and Ubuntu have it), and readelf for the glibc
# floor. scripts/build-release.sh runs this for a release when REQUIRE_DESKTOP
# is 1, from the binaries it has just built. Environment:
#   DEB_MAINTAINER   the Maintainer field, "Name <address>"; required
#
# EXIT CODES: 0 built; 1 a build step failed or an input is missing; 2 usage.

set -euo pipefail
export LC_ALL=C

usage() {
	echo "usage: build-deb.sh <version> <amd64|arm64> <ccdad> <ccdad-desktop-tarball> [out-dir]" >&2
	exit 2
}

[ $# -eq 4 ] || [ $# -eq 5 ] || usage
version=${1#v}
arch=$2
core=$3
desktop=$4

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/../.." && pwd)
out=${5:-$repo_root/dist}

# Debian versions sort by their own rules and must start with a digit; a
# release tag's x.y.z(-pre) is one, with every "-" spelled "~": the first so a
# prerelease sorts before its release as it does in semver, and any inside the
# prerelease (scripts/tag-gate.sh admits v1.0.0-rc-1) because a "-" in a
# Debian version starts the package revision.
#
# The FILE names keep the release's own version. A GitHub release renames an
# uploaded asset whose name holds a "~", and the signed sha256sums.txt would
# then list a name the release does not have.
if ! [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
	echo "build-deb: $1 is not a release version" >&2
	exit 2
fi
debversion=${version//-/\~}
case $arch in
amd64 | arm64) ;;
*)
	echo "build-deb: unknown architecture: $arch (want amd64 or arm64)" >&2
	exit 2
	;;
esac
maintainer=${DEB_MAINTAINER:-}
case $maintainer in
?*" <"?*@?*">") ;;
*)
	echo "build-deb: set DEB_MAINTAINER to the Maintainer field, \"Name <address>\"" >&2
	exit 2
	;;
esac
for f in "$core" "$desktop"; do
	if [ ! -r "$f" ]; then
		echo "build-deb: cannot read $f" >&2
		exit 1
	fi
done
if ! command -v dpkg-deb >/dev/null 2>&1; then
	echo "build-deb: dpkg-deb is not installed; build on Debian or Ubuntu" >&2
	exit 1
fi

homepage=https://github.com/team-mintc/ccdaddy

stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
umask 022

# control writes DEBIAN/control for one package. Installed-Size is in KiB of
# everything outside DEBIAN, which is what dpkg reports.
control() {
	local root=$1 package=$2 depends=$3 summary=$4 body=$5
	local size
	size=$(du -sk --exclude=DEBIAN "$root" 2>/dev/null | cut -f1)
	mkdir -p -- "$root/DEBIAN"
	{
		echo "Package: $package"
		echo "Version: $debversion"
		echo "Architecture: $arch"
		echo "Maintainer: $maintainer"
		echo "Installed-Size: $size"
		[ -z "$depends" ] || echo "Depends: $depends"
		echo "Section: utils"
		echo "Priority: optional"
		echo "Homepage: $homepage"
		echo "Description: $summary"
		printf '%s\n' "$body" | sed 's/^/ /'
	} >"$root/DEBIAN/control"
}

notices() {
	local root=$1 package=$2
	install -d "$root/usr/share/doc/$package"
	install -m 0644 "$repo_root/LICENSE" "$root/usr/share/doc/$package/copyright"
	for f in NOTICE THIRD-PARTY-LICENSES.txt; do
		install -m 0644 "$repo_root/$f" "$root/usr/share/doc/$package/$f"
	done
}

mkdir -p -- "$out"

# ------------------------------------------------------------------- ccdad
root=$stage/ccdad
install -D -m 0755 "$core" "$root/usr/bin/ccdad"
notices "$root" ccdad
control "$root" ccdad "" \
	"Claude Code and Codex account switcher" \
	"ccdad keeps several Claude Code and Codex accounts logged in and switches
the live one before a usage window runs out. This package is the command
line, the daemon and the terminal dashboard; ccdad-desktop adds the tray and
the window."
dpkg-deb --root-owner-group --build "$root" "$out/ccdad_${version}_${arch}.deb" >/dev/null

# ----------------------------------------------------------- ccdad-desktop
root=$stage/ccdad-desktop
unpacked=$stage/unpacked
mkdir -p -- "$root/usr" "$unpacked"
tar -xzf "$desktop" -C "$unpacked"
if [ ! -f "$unpacked/bin/ccdad-desktop" ]; then
	echo "build-deb: $desktop has no bin/ccdad-desktop" >&2
	exit 1
fi
cp -R -- "$unpacked/bin" "$unpacked/share" "$root/usr/"
chmod 0755 "$root/usr/bin/ccdad-desktop"
# copyright is LICENSE under Debian's name; one copy is enough.
rm -f -- "$root/usr/share/doc/ccdad-desktop/LICENSE"
notices "$root" ccdad-desktop
# ccdad-desktop links glibc through cgo, so it needs at least the newest
# symbol version it was linked against. Read from the binary with readelf,
# which parses the ELF itself rather than through a disassembler's target
# list, so it reads the arm64 window on the amd64 runner where
# scripts/build-release.sh packages it. Failing that (no binutils, or no ELF),
# the glibc of this machine -- which is at least as new only if the window was
# built here, so only for this machine's own architecture; for another one a
# guessed floor is refused.
glibc=$(readelf -W -V "$root/usr/bin/ccdad-desktop" 2>/dev/null | grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/^GLIBC_//' | sort -V | tail -n 1 || true)
if [ -z "$glibc" ]; then
	if [ "$(dpkg --print-architecture 2>/dev/null || true)" != "$arch" ]; then
		echo "build-deb: cannot read the glibc floor from the $arch window (is readelf installed?)" >&2
		exit 1
	fi
	glibc=$(getconf GNU_LIBC_VERSION | cut -d' ' -f2)
fi
install -D -m 0644 "$repo_root/internal/desktop/autostart/ccdad-tray.desktop" \
	"$root/etc/xdg/autostart/ccdad-tray.desktop"
control "$root" ccdad-desktop \
	"ccdad (= $debversion), libc6 (>= $glibc), libgtk-3-0t64 | libgtk-3-0, libwebkit2gtk-4.1-0" \
	"tray icon and window for ccdad" \
	"Shows ccdad in the notification area at every desktop login, and opens the
dashboard in a window of its own. The tray needs a StatusNotifierItem host
(KDE, most panels, or GNOME's AppIndicator extension)."
echo /etc/xdg/autostart/ccdad-tray.desktop >"$root/DEBIAN/conffiles"
dpkg-deb --root-owner-group --build "$root" "$out/ccdad-desktop_${version}_${arch}.deb" >/dev/null

echo "build-deb: wrote $out/ccdad_${version}_${arch}.deb and $out/ccdad-desktop_${version}_${arch}.deb" >&2
