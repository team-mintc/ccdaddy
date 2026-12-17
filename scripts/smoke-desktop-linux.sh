#!/usr/bin/env bash
#
# Open ccdad-desktop against a stub page under a virtual X server and check
# that the page finished loading, for both the main and the mini window, and
# that a page asking to be reopened is replaced by a fresh one: on a daemon
# that moved, on the same daemon, whose fresh URL differs from the page's
# address only in its fragment, and on a daemon that came back on the same port
# after a fresh URL failed to load, whose next URL differs only in its fragment
# from the error page that failure left behind.
#
# Usage:
#   scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz>
#
# Requires xvfb-run (package xvfb) and python3 besides the GTK and WebKitGTK
# runtime libraries, and it runs from a checkout: the fragment case serves the
# web UI's own script (internal/webui/static/app.js), since what it checks is
# that script reloading itself. No ccdad daemon is involved: a stub `ccdad`
# placed next to the binary answers `app-url` with the stub server's address,
# which is the same path a real install takes, the sibling lookup included.
#
# EXIT CODES: 0 every case loaded the page it should; 1 one did not; 2 usage.

set -euo pipefail

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
app_js=$script_dir/../internal/webui/static/app.js

if [ $# -ne 1 ] || [ ! -f "$1" ]; then
	echo "usage: scripts/smoke-desktop-linux.sh <ccdad-desktop binary or .tar.gz>" >&2
	exit 2
fi
if [ ! -f "$app_js" ]; then
	echo "smoke-desktop-linux: $app_js is missing; run this from a checkout" >&2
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
#
# A page asked for with gen=frag runs the web UI's own script, and the stub
# answers its session exchange as the daemon would: the old token is refused
# (its session is over, so the script asks to be reopened), the new one is
# taken. The server never sees the fragment, so the page's title is decided in
# the page from the token it was opened with: noted before the script takes it
# from the address, and set after the script has run (smoke.js, deferred after
# it), as the real page asks to be reopened only once its script is running.
# A fresh URL that differs only in its fragment loads nothing by itself; the
# page reaches the reopened title only if the script reloads itself on the new
# token.
#
# A page asked for with gen=err is the same page, but until $work/back exists
# every request for it is dropped without an answer (every one, as a web view
# may retry such a request): the daemon was away when the window loaded it, so
# the window shows its error page at that address. The stub `ccdad` creates
# $work/back when it hands out the next URL, the same address with a new
# token, and nothing on an error page reloads itself on a fragment.
old_token=0123456789abcdef
gone_token=00112233445566ff
new_token=fedcba9876543210
python3 -u -c '
import http.server, os, socketserver, sys
app_js = open(sys.argv[1], "rb").read()
new_token = sys.argv[2]
back = sys.argv[3]
class Stub(http.server.BaseHTTPRequestHandler):
    def send(self, status, ctype, body):
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def do_POST(self):
        if self.path == "/v1/session" and self.headers.get("Authorization") == "Bearer " + new_token:
            self.send(200, "application/json", b"{\"session\":\"smoke\"}")
        else:
            self.send(401, "text/plain", b"")
    def do_GET(self):
        if self.path.startswith("/app/app.js"):
            self.send(200, "text/javascript", app_js)
            return
        if self.path.startswith("/v1/"):
            self.send(404, "text/plain", b"")
            return
        if self.path.startswith("/app/smoke.js"):
            body = ("document.title = smokeHash.indexOf(\"t=%s\") >= 0 ?"
                    " \"ccdad smoke page reopened\" : \"ccdad: reopen\";" % new_token).encode()
            self.send(200, "text/javascript", body)
            return
        if "gen=err" in self.path and not os.path.exists(back):
            self.close_connection = True
            return
        if "gen=frag" in self.path or "gen=err" in self.path:
            body = ("<!doctype html><html><head><meta charset=utf-8>"
                    "<script>var smokeHash = location.hash;</script>"
                    "<script src=\"app.js\" defer></script>"
                    "<script src=\"smoke.js\" defer></script></head>"
                    "<body><main id=\"app\"></main></body></html>").encode()
            self.send(200, "text/html; charset=utf-8", body)
            return
        mode = "mini" if "mode=mini" in self.path else "main"
        title = "ccdad smoke page %s" % mode
        if "gen=1" in self.path:
            title = "ccdad: reopen"
        elif "gen=2" in self.path:
            title = "ccdad smoke page reopened"
        body = ("<!doctype html><html><head><meta charset=utf-8>"
                "<title>%s</title></head><body>smoke</body></html>" % title).encode()
        self.send(200, "text/html; charset=utf-8", body)
    def log_message(self, *a): pass
# A window that closed while the page was still talking to the stub leaves a
# broken pipe; that is the run ending, not news.
# Anything else the stub trips on is still reported.
class Server(socketserver.TCPServer):
    def handle_error(self, request, client_address):
        if not isinstance(sys.exc_info()[1], (BrokenPipeError, ConnectionResetError)):
            super().handle_error(request, client_address)
# Port 0: the kernel picks a free one, and the server says which.
with Server(("127.0.0.1", 0), Stub) as s:
    print(s.server_address[1], flush=True)
    s.serve_forever()
' "$app_js" "$new_token" "$work/back" >"$work/port" &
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
# failed to load, not only one that failed to fetch. With $work/fragment
# present it is a daemon that kept running while the page's session ended:
# every URL names the same page, and only the first carries the old token.
# With $work/errorpage present it is that daemon going away and coming back on
# its port: the first URL carries the old token, the second names a page the
# daemon is not there to answer, and every later one the same page with the new
# token.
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
elif [ -f "$work/fragment" ]; then
	n=\$(cat "$work/fragment")
	echo \$((n + 1)) >"$work/fragment"
	case \$n in
	0) echo "http://127.0.0.1:$port/app/?gen=frag#t=$old_token" ;;
	*) echo "http://127.0.0.1:$port/app/?gen=frag#t=$new_token" ;;
	esac
elif [ -f "$work/errorpage" ]; then
	n=\$(cat "$work/errorpage")
	echo \$((n + 1)) >"$work/errorpage"
	case \$n in
	0) echo "http://127.0.0.1:$port/app/?gen=frag#t=$old_token" ;;
	1) echo "http://127.0.0.1:$port/app/?gen=err#t=$gone_token" ;;
	*)
		: >"$work/back"
		echo "http://127.0.0.1:$port/app/?gen=err#t=$new_token"
		;;
	esac
elif [ "\$2" = --mini ]; then
	echo "http://127.0.0.1:$port/app/?mode=mini#t=smoke"
else
	echo "http://127.0.0.1:$port/app/#t=smoke"
fi
SH
chmod +x "$work/bin/ccdad"

failed=0
for mode in main mini reopen fragment errorpage; do
	flags=--smoke
	want="ccdad smoke page $mode"
	case $mode in
	mini) flags="--smoke --mini" ;;
	reopen)
		echo 0 >"$work/reopen"
		want="ccdad smoke page reopened"
		;;
	fragment)
		rm -f -- "$work/reopen"
		echo 0 >"$work/fragment"
		want="ccdad smoke page reopened"
		;;
	errorpage)
		rm -f -- "$work/fragment"
		echo 0 >"$work/errorpage"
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
