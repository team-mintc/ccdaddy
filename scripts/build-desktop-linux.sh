#!/usr/bin/env bash
#
# Build ccdad-desktop, the native Linux window, on the machine it is for.
#
# Usage:
#   scripts/build-desktop-linux.sh [amd64|arm64] [dist-dir]
#
# The architecture defaults to this machine's, and it is the only one this
# script will build. ccdad-desktop links GTK 3 and WebKitGTK 4.1 through cgo,
# so a cross build needs a cross C toolchain AND a sysroot holding the target's
# GTK and WebKit; a binary that links against the host's libraries instead
# links fine and fails on every machine it is shipped to. Build each
# architecture on a runner of that architecture.
#
# Requires, on Debian or Ubuntu:
#
#   sudo apt-get install -y gcc pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev
#
# and the Go version go.mod names. Writes
# <dist-dir>/ccdad-desktop-linux-<arch>.tar.gz (dist-dir defaults to dist/),
# laid out as an install prefix: extract it under /usr/local or ~/.local and
# the window, its menu entry and its icon are installed.
#
#   bin/ccdad-desktop
#   share/applications/ccdad.desktop
#   share/icons/hicolor/<N>x<N>/apps/ccdad.png     N = 16 32 48 64 128 256 512
#   share/doc/ccdad-desktop/{LICENSE,NOTICE,THIRD-PARTY-LICENSES.txt}
#
# The icons are copied from assets/desktop/app, never drawn here.
#
# EXIT CODES: 0 built; 1 the build failed or an input is missing; 2 usage,
# including a request for an architecture other than this machine's.

set -euo pipefail
export LC_ALL=C

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)

if [ "$(uname -s)" != Linux ]; then
	echo "build-desktop-linux: this builds on Linux only, and this is $(uname -s)" >&2
	exit 2
fi

case $(uname -m) in
x86_64 | amd64) host=amd64 ;;
aarch64 | arm64) host=arm64 ;;
*)
	echo "build-desktop-linux: no release target for this machine ($(uname -m))" >&2
	exit 2
	;;
esac

arch=${1:-$host}
case $arch in
amd64 | arm64) ;;
*)
	echo "build-desktop-linux: unknown architecture: $arch (want amd64 or arm64)" >&2
	exit 2
	;;
esac
if [ "$arch" != "$host" ]; then
	echo "build-desktop-linux: refusing to cross-compile $arch on $host; build it on an $arch machine" >&2
	exit 2
fi

dist=${2:-$repo_root/dist}
mkdir -p -- "$dist"
dist=$(CDPATH= cd -- "$dist" && pwd)

# The same stamp, from the same inputs, as scripts/build-release.sh, so the
# window and the ccdad it ships beside report one version.
version=${VERSION:-}
if [ -z "$version" ]; then
	version=${GITHUB_REF_NAME:-$(git -C "$repo_root" describe --tags --always --dirty 2>/dev/null || true)}
	version=${version#v}
fi
if [ -z "$version" ]; then
	echo "build-desktop-linux: cannot determine a version to stamp; set VERSION" >&2
	exit 1
fi
commit=${COMMIT:-$(git -C "$repo_root" rev-parse HEAD 2>/dev/null || true)}
stamp=github.com/team-mintc/ccdaddy/internal/buildinfo
ldflags="-s -w -X ${stamp}.Version=${version} -X ${stamp}.Commit=${commit}"

for pc in gtk+-3.0 webkit2gtk-4.1; do
	if ! pkg-config --exists "$pc"; then
		echo "build-desktop-linux: pkg-config cannot find $pc; install libgtk-3-dev and libwebkit2gtk-4.1-dev" >&2
		exit 1
	fi
done

sizes="16 32 48 64 128 256 512"
for n in $sizes; do
	if [ ! -f "$repo_root/assets/desktop/app/app-$n.png" ]; then
		echo "build-desktop-linux: assets/desktop/app/app-$n.png is missing" >&2
		exit 1
	fi
done

stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
root=$stage/ccdad-desktop

echo "build-desktop-linux: ccdad-desktop linux/$arch ($version)" >&2
mkdir -p -- "$root/bin"
(
	cd -- "$repo_root/desktop/linux"
	GOOS=linux GOARCH=$arch CGO_ENABLED=1 \
		go build -trimpath -ldflags "$ldflags" -o "$root/bin/ccdad-desktop" .
)

install -D -m 0644 "$repo_root/desktop/linux/ccdad.desktop" "$root/share/applications/ccdad.desktop"
for n in $sizes; do
	install -D -m 0644 "$repo_root/assets/desktop/app/app-$n.png" \
		"$root/share/icons/hicolor/${n}x${n}/apps/ccdad.png"
done
for notice in LICENSE NOTICE THIRD-PARTY-LICENSES.txt; do
	install -D -m 0644 "$repo_root/$notice" "$root/share/doc/ccdad-desktop/$notice"
done

# The top-level entries only, never ".": a "./" entry would carry the staging
# directory's mode, and GNU tar extracting as root under /usr/local applies it
# to /usr/local itself. Modes are normalised for the same reason (a builder's
# umask of 077 must not reach an install prefix), and times are pinned to the
# commit so two builds of one commit produce the same bytes.
epoch=${SOURCE_DATE_EPOCH:-$(git -C "$repo_root" log -1 --format=%ct 2>/dev/null || echo 0)}
asset=$dist/ccdad-desktop-linux-$arch.tar.gz
tar -C "$root" --owner=0 --group=0 --numeric-owner --sort=name \
	--mode='u+rwX,go+rX,go-w' --mtime="@$epoch" -cf - bin share | gzip -n >"$asset"
echo "build-desktop-linux: wrote $asset" >&2
