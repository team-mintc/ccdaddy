package localapi

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/team-mintc/ccdaddy/internal/webui"
)

// appPrefix is where the embedded screen is served.
const appPrefix = "/app/"

// appCSP is the screen's Content-Security-Policy. Everything comes from this
// origin, script only from files (no inline script, no eval), and the page may
// talk to nothing but this server. It may not be framed, so another page
// cannot dress it up, and it has no forms and no base to redirect.
const appCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; " +
	"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var appFiles = webui.FS()

// appTypes is a fixed table rather than mime.TypeByExtension, which consults
// the machine: a Windows registry can map .js to text/plain, and with nosniff
// a web view would then refuse to run the page's script.
var appTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".png":  "image/png",
}

// serveApp serves one embedded file. /app/ is the page; anything that is not
// a file in the embed is 404, so the route can never be walked out of it.
func (s *Server) serveApp(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, appPrefix)
	if name == "" {
		name = "index.html"
	}
	if !fs.ValidPath(name) || strings.HasPrefix(path.Base(name), ".") {
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	data, err := fs.ReadFile(appFiles, name)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such file")
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", appCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	ct, ok := appTypes[path.Ext(name)]
	if !ok {
		ct = "application/octet-stream"
	}
	h.Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
