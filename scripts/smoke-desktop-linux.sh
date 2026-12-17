#!/usr/bin/env bash
#
# Open ccdad-desktop against a stub page under a virtual X server and check
# that the page finished loading, for both the main and the mini window, and
# that a page asking to be reopened is replaced by a fresh one.
#
# Usage:
#   scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz>
#
# Requires xvfb-run (package xvfb) and python3 besides the GTK and WebKitGTK
# runtime libraries. No ccdad daemon is involved: a stub `ccdad` placed next to
# the binary answers `app-url` with the stub server's address, which is the
# same path a real install takes, the sibling lookup included.
#
# EXIT CODES: 0 every case loaded the page it should; 1 one did not; 2 usage.

set -euo pipefail

if [ $# -ne 1 ] || [ ! -f "$1" ]; then
	echo "usage: scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz>" >&2
	exit 2
fi

work=$(mktemp -d)
server_pid=
cleanup() {
	if [ -n "$server_pid" ]; then
		kill "$server_pid" 2>/dev/null || true
		wait "$server_pid" 2>/dev/null || true
	fi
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

# The page's title names the layout it was asked for, so a mini window that
# asked for the main page (or the reverse) fails the check below. A page asked
# for with gen=1 is one whose session is over: its title is the reopen signal
# (internal/webui's ReopenTitle), and only the window loading the gen=2 URL a
# second `ccdad app-url` hands out reaches the title the reopen case expects.
python3 -u -c '
import http.server, socketserver
class Stub(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        mode = "mini" if "mode=mini" in self.path else "main"
        title = "ccdad smoke page %s" % mode
        if "gen=1" in self.path:
            title = "ccdad: reopen"
        elif "gen=2" in self.path:
            title = "ccdad smoke page reopened"
        body = ("<!doctype html><html><head><meta charset=utf-8>"
                "<title>%s</title></head><body>smoke</body></html>" % title).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a): pass
# Port 0: the kernel picks a free one, and the server says which.
with socketserver.TCPServer(("127.0.0.1", 0), Stub) as s:
    print(s.server_address[1], flush=True)
    s.serve_forever()
' >"$work/port" &
server_pid=$!
for _ in $(seq 50); do
	[ -s "$work/port" ] && break
	sleep 0.1
done
port=$(head -n1 "$work/port")
if [ -z "$port" ]; then
	echo "smoke-desktop-linux: the stub server did not start" >&2
	exit 1
fi

# A port nothing listens on: bound and released, so a load there is refused.
dead=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')

# With $work/reopen present the stub is a daemon that restarted: the first
# URL it prints leads to a page asking to be reopened, the second to a daemon
# that went away again before the window loaded it, and every later one to a
# fresh page on the "new" daemon. So the window must retry a fresh URL that
# failed to load, not only one that failed to fetch.
cat >"$work/bin/ccdad" <<SH
#!/bin/sh
[ "\$1" = app-url ] || exit 64
if [ -f "$work/reopen" ]; then
	n=\$(cat "$work/reopen")
	echo \$((n + 1)) >"$work/reopen"
	case \$n in
	0) echo "http://127.0.0.1:$port/app/?gen=1#t=old" ;;
	1) echo "http://127.0.0.1:$dead/app/?gen=2#t=gone" ;;
	*) echo "http://127.0.0.1:$port/app/?gen=2#t=new" ;;
	esac
elif [ "\$2" = --mini ]; then
	echo "http://127.0.0.1:$port/app/?mode=mini#t=smoke"
else
	echo "http://127.0.0.1:$port/app/#t=smoke"
fi
SH
chmod +x "$work/bin/ccdad"

failed=0
for mode in main mini reopen; do
	flags=--smoke
	want="ccdad smoke page $mode"
	case $mode in
	mini) flags="--smoke --mini" ;;
	reopen)
		echo 0 >"$work/reopen"
		want="ccdad smoke page reopened"
		;;
	esac
	# A private HOME and state dir: a smoke run must leave no trace in the
	# real ones, and a --smoke window keeps no position anyway.
	# xvfb-run folds the program's stderr into its stdout, so the verdict is
	# picked out of the log by its own prefix and the rest is shown only when
	# the run failed.
	# shellcheck disable=SC2086
	if HOME=$work XDG_STATE_HOME=$work/state xvfb-run -a "$bin" $flags >"$work/log" 2>&1 &&
		grep -qxF "ccdad-desktop: smoke: ok: loaded \"$want\"" "$work/log"; then
		echo "smoke-desktop-linux: $mode: ok"
	else
		echo "smoke-desktop-linux: $mode: FAILED" >&2
		cat "$work/log" >&2
		failed=1
	fi
done
exit "$failed"
