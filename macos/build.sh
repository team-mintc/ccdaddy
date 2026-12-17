#!/usr/bin/env bash
#
# Build Ccdad.app into dist/: the menu-bar app, its widget, and a universal
# ccdad at Contents/MacOS/ccdad. The result is ad-hoc signed, which runs on
# the machine that built it. Signing with a Developer ID, notarizing and
# packaging a dmg are not done here and not done in this repository.
#
# Usage:
#   macos/build.sh [--debug] [dist-dir]     # default: <repo>/dist
#   macos/build.sh --unregister [dist-dir]
#
#   --debug       build the Debug configuration, which accepts the --api-json
#                 launch argument (see macos/devapi).
#   --unregister  build nothing: quit every process running from the apps
#                 this script builds (dist-dir/Ccdad.app and the Xcode
#                 products under macos/build), then unregister those apps
#                 from LaunchServices. Run it before deleting the checkout;
#                 see macos/README.md.
#
# Environment:
#   VERSION, COMMIT  the stamp for ccdad and the app; see
#                    scripts/release-stamp.sh for the defaults.
#   LSREGISTER       the lsregister to run; defaults to the system's.
#
# Identifiers (team, bundle-id prefix, App Group) come from macos/Local.xcconfig
# when it exists; see macos/Local.xcconfig.example.

set -euo pipefail
export LC_ALL=C

configuration=Release
mode=build
case ${1:-} in
--debug)
	configuration=Debug
	shift
	;;
--unregister)
	mode=unregister
	shift
	;;
esac

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)
work=$script_dir/build
lsregister=${LSREGISTER:-/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister}

# Every build registers its app with LaunchServices, and every registered
# copy claims the ccdad:// scheme and offers its widget. LaunchServices keeps
# a record until the bundle is unregistered, and unregistering needs the
# bundle on disk: once the checkout is deleted, `lsregister -u` on its path is
# a silent no-op and the record lingers, competing with the installed app.
if [ "$mode" = unregister ]; then
	dist=${1:-$repo_root/dist}
	apps=()
	for app in "$dist/Ccdad.app" "$work"/DerivedData/Build/Products/*/Ccdad.app; do
		[ -d "$app" ] && apps+=("$(CDPATH= cd -- "$app" && pwd)")
	done
	if [ ${#apps[@]} -eq 0 ]; then
		echo "macos/build.sh: no built Ccdad.app under $dist or $work" >&2
		exit 0
	fi
	for app in "${apps[@]}"; do
		# Processes with a file inside the bundle mapped as text: the menu-bar
		# app, its widget, the bundled ccdad, and anything else that mapped one
		# of their binaries (a Spotlight indexer, say). A shell whose working
		# directory is inside the bundle does not count and is left alone.
		pids=$(lsof -a -d txt -t +D "$app" 2>/dev/null || true)
		for pid in $pids; do
			echo "macos/build.sh: quitting $pid, running from $app" >&2
			kill -TERM "$pid" 2>/dev/null || true
		done
		for pid in $pids; do
			for _ in 1 2 3 4 5 6 7 8 9 10; do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.5
			done
			if kill -0 "$pid" 2>/dev/null; then
				echo "macos/build.sh: $pid did not quit; killing it" >&2
				kill -KILL "$pid" 2>/dev/null || true
			fi
		done
		# Unregistering the app takes the widget inside it along.
		"$lsregister" -u "$app"
		echo "macos/build.sh: unregistered $app" >&2
	done
	exit 0
fi

dist=${1:-$repo_root/dist}
mkdir -p -- "$dist"
dist=$(CDPATH= cd -- "$dist" && pwd)
mkdir -p -- "$work"

stamp_prog=macos/build.sh
# shellcheck source=scripts/release-stamp.sh
. "$repo_root/scripts/release-stamp.sh"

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
ldflags="$stamp_ldflags -X ${stamp_pkg}.InstallMethod=app-bundle"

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
# xcodebuild registered the product it built. That copy is an intermediate
# nobody launches, so its record goes now. Spotlight may register it again
# later, which is why --unregister covers it too.
"$lsregister" -u "$built"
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
