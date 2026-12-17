#!/usr/bin/env bash
#
# Open ccdad-desktop against a stub daemon under a virtual X server and check
# that the page finished loading, for both the main and the mini window, and
# that a page asking to be reopened is replaced by a fresh one: on a daemon
# that moved (moved), on the same daemon, whose fresh URL differs from the
# page's address only in its fragment (fragment), and on a daemon that came
# back on the same port after a fresh URL failed to load, whose next URL
# differs only in its fragment from the error page that failure left behind
# (errorpage).
#
# Usage:
#   scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz> [ccdad]
#
# Requires xvfb-run (package xvfb) and curl besides the GTK and WebKitGTK
# runtime libraries, and Go unless a ccdad binary is given. No ccdad daemon is
# involved: each case's stub daemon is `ccdad app --smoke-serve=<case>`, the
# same stub `ccdad app --smoke` opens the Windows window on, so both shells
# meet the same pages, tokens and the web UI's own script. A stub `ccdad`
# placed next to the window answers `app-url` by asking that stub daemon for
# its next URL, which is the same path a real install takes, the sibling
# lookup included.
#
# EXIT CODES: 0 every case loaded the page it should; 1 one did not; 2 usage.

set -euo pipefail

usage() {
	echo "usage: scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz> [ccdad]" >&2
	exit 2
}
if [ $# -lt 1 ] || [ $# -gt 2 ] || [ ! -f "$1" ]; then
	usage
fi

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)

work=$(mktemp -d)
server_pid=
stop_server() {
	if [ -n "$server_pid" ]; then
		kill "$server_pid" 2>/dev/null || true
		wait "$server_pid" 2>/dev/null || true
		server_pid=
	fi
}
cleanup() {
	stop_server
	rm -rf -- "$work"
}
trap cleanup EXIT

case $1 in
*.tar.gz)
	tar -C "$work" -xzf "$1"
	bin=$work/bin/ccdad-desktop
	;;
*)
	mkdir -p -- "$work/bin"
	cp -- "$1" "$work/bin/ccdad-desktop"
	bin=$work/bin/ccdad-desktop
	;;
esac

# The ccdad that serves the stub daemon. It is not the one beside the window:
# that one is the stub below.
ccdad=${2:-}
if [ -z "$ccdad" ]; then
	ccdad=$work/ccdad
	(cd -- "$repo_root" && CGO_ENABLED=0 go build -o "$ccdad" ./cmd/ccdad)
fi
if [ ! -f "$ccdad" ]; then
	usage
fi

# The stub `ccdad` beside the window. It passes the window's mode on, so a
# mini window that asked for the main URL (or the reverse) is refused by the
# stub daemon, which serves the mode it was started for.
cat >"$work/bin/ccdad" <<SH
#!/bin/sh
[ "\$1" = app-url ] || exit 64
q=
[ "\$2" = --mini ] && q='?mode=mini'
exec curl -fsS "\$(cat "$work/endpoint")\$q"
SH
chmod +x "$work/bin/ccdad"

failed=0
for mode in main mini moved fragment errorpage; do
	case $mode in
	main) serve=page mini= want="ccdad smoke page main" ;;
	mini) serve=page mini=--mini want="ccdad smoke page mini" ;;
	*) serve=$mode mini= want="ccdad smoke page reopened" ;;
	esac
	# One stub daemon per case, so every case starts from its first URL. It
	# prints the address it hands out URLs at, and serves until stopped. It
	# reads no store, and a private one makes sure.
	: >"$work/endpoint"
	# shellcheck disable=SC2086
	HOME=$work CCDAD_HOME=$work/store "$ccdad" app --smoke-serve="$serve" $mini >"$work/endpoint" 2>"$work/serve.log" &
	server_pid=$!
	for _ in $(seq 50); do
		[ -s "$work/endpoint" ] && break
		sleep 0.1
	done
	if [ ! -s "$work/endpoint" ]; then
		echo "smoke-desktop-linux: $mode: the stub daemon did not start" >&2
		cat "$work/serve.log" >&2
		exit 1
	fi
	# A private HOME and state dir: a smoke run must leave no trace in the
	# real ones, and a --smoke window keeps no position anyway.
	# xvfb-run folds the program's stderr into its stdout, so the verdict is
	# picked out of the log by its own prefix and the rest is shown only when
	# the run failed.
	# shellcheck disable=SC2086
	if HOME=$work XDG_STATE_HOME=$work/state xvfb-run -a "$bin" --smoke $mini >"$work/log" 2>&1 &&
		grep -qxF "ccdad-desktop: smoke: ok: loaded \"$want\"" "$work/log"; then
		echo "smoke-desktop-linux: $mode: ok"
	else
		echo "smoke-desktop-linux: $mode: FAILED" >&2
		cat "$work/log" "$work/serve.log" >&2
		failed=1
	fi
	stop_server
done
exit "$failed"
