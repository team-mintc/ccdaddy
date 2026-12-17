#!/usr/bin/env bash
#
# Open ccdad-desktop against a stub page under a virtual X server and check
# that the page finished loading, for both the main and the mini window.
#
# Usage:
#   scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz>
#
# Requires xvfb-run (package xvfb) and python3 besides the GTK and WebKitGTK
# runtime libraries. No ccdad daemon is involved: a stub `ccdad` placed next to
# the binary answers `app-url` with the stub server's address, which is the
# same path a real install takes, the sibling lookup included.
#
# EXIT CODES: 0 both windows loaded the page; 1 one did not; 2 usage.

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
# asked for the main page (or the reverse) fails the check below.
python3 -u -c '
import http.server, socketserver
class Stub(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        mode = "mini" if "mode=mini" in self.path else "main"
        body = ("<!doctype html><html><head><meta charset=utf-8>"
                "<title>ccdad smoke page %s</title></head><body>smoke</body></html>" % mode).encode()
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

cat >"$work/bin/ccdad" <<SH
#!/bin/sh
[ "\$1" = app-url ] || exit 64
if [ "\$2" = --mini ]; then
	echo "http://127.0.0.1:$port/app/?mode=mini#t=smoke"
else
	echo "http://127.0.0.1:$port/app/#t=smoke"
fi
SH
chmod +x "$work/bin/ccdad"

failed=0
for mode in main mini; do
	flags=--smoke
	[ "$mode" = mini ] && flags="--smoke --mini"
	# A private HOME and state dir: the mini window remembers its position,
	# and a smoke run must not touch the real one.
	# xvfb-run folds the program's stderr into its stdout, so the verdict is
	# picked out of the log by its own prefix and the rest is shown only when
	# the run failed.
	# shellcheck disable=SC2086
	if HOME=$work XDG_STATE_HOME=$work/state xvfb-run -a "$bin" $flags >"$work/log" 2>&1 &&
		grep -qxF "ccdad-desktop: smoke: ok: loaded \"ccdad smoke page $mode\"" "$work/log"; then
		echo "smoke-desktop-linux: $mode: ok"
	else
		echo "smoke-desktop-linux: $mode: FAILED" >&2
		cat "$work/log" >&2
		failed=1
	fi
done
exit "$failed"
