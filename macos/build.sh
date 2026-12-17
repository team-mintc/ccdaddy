#!/usr/bin/env bash
#
# Build Ccdad.app into dist/: the menu-bar app, its widget, and a universal
# ccdad at Contents/MacOS/ccdad. The result is ad-hoc signed, which runs on
# the machine that built it. Signing with a Developer ID, notarizing and
# packaging a dmg are not done here and not done in this repository.
#
# Usage:
#   macos/build.sh [--debug] [dist-dir]     # default: <repo>/dist
#
#   --debug   build the Debug configuration, which accepts the --api-json
#             launch argument (see macos/devapi).
#
# Environment:
#   VERSION   version to stamp into ccdad and the app. Default:
#             `git describe --tags --always --dirty` without its leading "v".
#   COMMIT    commit to stamp. Default: `git rev-parse HEAD`.
#
# Identifiers (team, bundle-id prefix, App Group) come from macos/Local.xcconfig
# when it exists; see macos/Local.xcconfig.example.

set -euo pipefail
export LC_ALL=C

configuration=Release
if [ "${1:-}" = "--debug" ]; then
	configuration=Debug
	shift
fi

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
dist=${1:-$repo_root/dist}
mkdir -p -- "$dist"
dist=$(CDPATH= cd -- "$dist" && pwd)
work=$script_dir/build
mkdir -p -- "$work"

version=${VERSION:-$(git -C "$repo_root" describe --tags --always --dirty 2>/dev/null || true)}
version=${version#v}
commit=${COMMIT:-$(git -C "$repo_root" rev-parse HEAD 2>/dev/null || true)}
if [ -z "$version" ] || [ -z "$commit" ]; then
	echo "macos/build.sh: cannot determine a version and commit to stamp; set VERSION and COMMIT" >&2
	exit 1
fi

# CFBundleShortVersionString must be numbers and dots. A tagged build is
# exactly that; anything else (a describe with commits after the tag, a bare
# sha) keeps its leading x.y.z if it has one.
marketing=0.0.0
if [[ $version =~ ^([0-9]+\.[0-9]+\.[0-9]+) ]]; then
	marketing=${BASH_REMATCH[1]}
fi
build_number=$(git -C "$repo_root" rev-list --count HEAD 2>/dev/null || echo 1)

# The same stamp scripts/build-release.sh writes, plus the install method:
# this copy belongs to the app, and `ccdad update` refuses to replace it.
stamp=github.com/team-mintc/ccdaddy/internal/buildinfo
ldflags="-s -w -X ${stamp}.Version=${version} -X ${stamp}.Commit=${commit} -X ${stamp}.InstallMethod=app-bundle"

echo "macos/build.sh: ccdad $version, universal" >&2
for arch in amd64 arm64; do
	(cd -- "$repo_root" && GOOS=darwin GOARCH=$arch CGO_ENABLED=0 \
		go build -trimpath -ldflags "$ldflags" -o "$work/ccdad-$arch" ./cmd/ccdad)
done
lipo -create -output "$work/ccdad" "$work/ccdad-amd64" "$work/ccdad-arm64"

echo "macos/build.sh: Ccdad.app ($configuration, $marketing build $build_number)" >&2
xcodebuild -quiet \
	-project "$script_dir/Ccdad.xcodeproj" \
	-scheme Ccdad \
	-configuration "$configuration" \
	-derivedDataPath "$work/DerivedData" \
	-destination generic/platform=macOS \
	MARKETING_VERSION="$marketing" \
	CURRENT_PROJECT_VERSION="$build_number" \
	build

built=$work/DerivedData/Build/Products/$configuration/Ccdad.app
app=$dist/Ccdad.app
rm -rf -- "$app"
ditto "$built" "$app"
# On a case-insensitive volume, which is the macOS default, an app executable
# called "Ccdad" and this binary are one file: the copy below would silently
# replace the app. The project names the executable CcdadMenuBar for that
# reason, and this refuses to build if that ever changes.
main_exe=$(/usr/libexec/PlistBuddy -c 'Print :CFBundleExecutable' "$app/Contents/Info.plist")
if [ "$(printf '%s' "$main_exe" | tr '[:upper:]' '[:lower:]')" = ccdad ]; then
	echo "macos/build.sh: the app's executable is named $main_exe, which collides with ccdad" >&2
	exit 1
fi
install -m 0755 "$work/ccdad" "$app/Contents/MacOS/ccdad"

# Adding a file to Contents/MacOS breaks the seal Xcode wrote, so the binary
# is signed, then the app around it again, keeping the entitlements Xcode
# signed the app with. The widget inside is left as Xcode signed it.
codesign --force --sign - --options runtime --timestamp=none "$app/Contents/MacOS/ccdad"
codesign --force --sign - --options runtime --timestamp=none --preserve-metadata=entitlements "$app"
codesign --verify --deep --strict "$app"

# Proves the install-method stamp landed, which --version does not show: the
# linker accepts an -X that matches nothing. The bundled copy must refuse to
# update itself, a refusal made before anything touches the network or the
# store; it runs with a throwaway HOME and store all the same.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
refusal=$(env -i HOME="$scratch" CCDAD_HOME="$scratch/store" PATH=/usr/bin:/bin \
	"$app/Contents/MacOS/ccdad" update --check --json || true)
case $refusal in
*'"reason": "app-bundle"'*) ;;
*)
	echo "macos/build.sh: the bundled ccdad does not refuse to update itself; the app-bundle stamp did not land:" >&2
	echo "$refusal" >&2
	exit 1
	;;
esac
"$app/Contents/MacOS/ccdad" --version >&2
echo "$app"
