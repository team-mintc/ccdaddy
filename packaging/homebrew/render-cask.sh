#!/usr/bin/env bash
#
# Fill in the Homebrew cask for one release.
#
# Usage:
#   packaging/homebrew/render-cask.sh <version> <Ccdad-<version>.dmg>
#
# Writes the cask to stdout, for Casks/ccdad.rb in the project's Homebrew tap.
# The version is the release's, with or without its leading "v"; the dmg is
# the notarized one uploaded to that release, whose digest the cask pins.
#
# The tap is github.com/team-mintc/homebrew-tap. Once a release's dmg is
# uploaded, update it from the tapped clone, so the audit reads the new file:
#
#   cd "$(brew --repository team-mintc/tap)"
#   gh release download v<version> -R team-mintc/ccdaddy -p 'Ccdad-*.dmg'
#   <ccdaddy>/packaging/homebrew/render-cask.sh <version> Ccdad-<version>.dmg \
#     > Casks/ccdad.rb
#   brew style Casks/ccdad.rb && brew audit --cask team-mintc/tap/ccdad
#   rm Ccdad-<version>.dmg
#   git commit -am "Update ccdad to <version>" && git push
#
# Render from the dmg on the release, not a local build: the cask pins the
# digest of the file Homebrew will download. The tap is not official: users
# install with `brew install --cask team-mintc/tap/ccdad`, which taps it and
# trusts the cask named in full.
#
# EXIT CODES: 0 written; 1 the dmg cannot be read or hashed; 2 usage.

set -euo pipefail
export LC_ALL=C

usage() {
	echo "usage: render-cask.sh <version> <Ccdad-<version>.dmg>" >&2
	exit 2
}

[ $# -eq 2 ] || usage
version=${1#v}
dmg=$2

if ! [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
	echo "render-cask: $1 is not a release version" >&2
	exit 2
fi
if [ "$(basename -- "$dmg")" != "Ccdad-$version.dmg" ]; then
	echo "render-cask: $dmg is not Ccdad-$version.dmg, the name the cask downloads" >&2
	exit 2
fi
[ -r "$dmg" ] || {
	echo "render-cask: cannot read $dmg" >&2
	exit 1
}

if command -v sha256sum >/dev/null 2>&1; then
	sum=$(sha256sum -- "$dmg" | cut -d' ' -f1)
else
	sum=$(shasum -a 256 -- "$dmg" | cut -d' ' -f1)
fi
[[ $sum =~ ^[0-9a-f]{64}$ ]] || {
	echo "render-cask: could not hash $dmg" >&2
	exit 1
}

template=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/ccdad.rb.in
sed -e "s/@VERSION@/$version/" -e "s/@SHA256@/$sum/" "$template"
