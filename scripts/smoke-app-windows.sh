#!/usr/bin/env bash
#
# Open the Windows app window on a stub page and check that the page finished
# loading, for both the full and the mini window. The Windows counterpart of
# scripts/smoke-desktop-linux.sh, run by CI on a windows-latest runner, where
# the WebView2 runtime is preinstalled.
#
# Usage (Git Bash on Windows):
#   scripts/smoke-app-windows.sh [ccdad.exe]    # default: build one
#
# `ccdad app --smoke` serves the stub page itself and keeps the window's state
# in a throwaway directory, so no daemon, account or store is involved. The
# store is pointed at a temporary directory anyway, and the desktop check is
# forced on: the question here is whether the window opens and loads, and
# whether this runner's session counts as a desktop is a different one,
# answered by internal/desktop's own tests.
#
# EXIT CODES: 0 both windows loaded the page; 1 one did not; 2 usage.

set -euo pipefail

if [ $# -gt 1 ]; then
	echo "usage: scripts/smoke-app-windows.sh [ccdad.exe]" >&2
	exit 2
fi

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

bin=${1:-}
if [ -z "$bin" ]; then
	bin=$work/ccdad.exe
	(cd -- "$repo_root" && CGO_ENABLED=0 go build -o "$bin" ./cmd/ccdad)
fi
if [ ! -f "$bin" ]; then
	echo "usage: scripts/smoke-app-windows.sh [ccdad.exe]" >&2
	exit 2
fi

failed=0
for mode in main mini; do
	flags=--smoke
	[ "$mode" = mini ] && flags="--smoke --mini"
	# shellcheck disable=SC2086
	if CCDAD_HOME=$work/store CCDAD_DESKTOP=on "$bin" app $flags >"$work/out" 2>"$work/err" &&
		grep -qxF "ccdad app: smoke: ok: loaded \"ccdad smoke page $mode\"" "$work/out"; then
		echo "smoke-app-windows: $mode: ok"
	else
		echo "smoke-app-windows: $mode: FAILED" >&2
		cat "$work/out" "$work/err" >&2
		failed=1
	fi
done
exit "$failed"
