package cli

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/team-mintc/ccdaddy/internal/localapi"
)

// startTestAPI serves a real local API on the isolated store until the test
// ends, the way a desktop daemon would.
func startTestAPI(t *testing.T) localapi.Discovery {
	t.Helper()
	storeDir(t)
	api, err := localAPIStarter(desktopEnv("on"), headlessProbe)(t.Logf)
	if err != nil || api == nil {
		t.Fatalf("starting the local API: (%v, %v)", api, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- api.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	d, ok, err := localapi.ReadDiscovery()
	if err != nil || !ok {
		t.Fatalf("ReadDiscovery = (%v, %v)", ok, err)
	}
	return d
}

// storeDir creates the isolated store, which the daemon would have made.
func storeDir(t *testing.T) string {
	t.Helper()
	path, err := localapi.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(path)
}

// TestAppURLPointsAtTheScreenWithTheTokenInTheFragment: the one entry every
// shell uses prints the daemon's own origin, the screen's path, the layout in
// the query and the token in the fragment -- never in the query, which a web
// view would send to the server and keep in its history.
func TestAppURLPointsAtTheScreenWithTheTokenInTheFragment(t *testing.T) {
	isolate(t)
	d := startTestAPI(t)
	for _, tc := range []struct {
		args   []string
		layout string
	}{
		{[]string{"app-url"}, "full"},
		{[]string{"app-url", "--mini"}, "mini"},
	} {
		code, stdout, stderr, _ := runRoot(t, tc.args...)
		if code != ExitOK {
			t.Fatalf("%v: exit %d: %s", tc.args, code, stderr)
		}
		line := strings.TrimSuffix(stdout, "\n")
		if strings.Contains(line, "\n") {
			t.Fatalf("%v printed more than one line: %q", tc.args, stdout)
		}
		u, err := url.Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Scheme + "://" + u.Host; got != d.BaseURL() {
			t.Errorf("%v: origin %s, want %s", tc.args, got, d.BaseURL())
		}
		if u.Path != "/app/" || u.Query().Get("mode") != tc.layout || len(u.Query()) != 1 {
			t.Errorf("%v: %s, want /app/?mode=%s", tc.args, line, tc.layout)
		}
		if u.Fragment != "t="+d.Token {
			t.Errorf("%v: fragment %q does not carry the token", tc.args, u.Fragment)
		}
		if strings.Contains(u.RawQuery, d.Token) {
			t.Errorf("%v: the token is in the query", tc.args)
		}
	}
}

// TestAppURLSaysWhenThereIsNoScreenToOpen: no api.json (desktop off, or no
// daemon) and a stale one (a daemon that died) are both exit 5 with a sentence
// that says what to do, and nothing on stdout a shell could try to open.
func TestAppURLSaysWhenThereIsNoScreenToOpen(t *testing.T) {
	isolate(t)
	code, stdout, stderr, top := runRoot(t, "app-url")
	all := stderr + top
	if code != ExitProbeNegative || stdout != "" {
		t.Fatalf("no api.json: exit %d, stdout %q; want 5 and nothing", code, stdout)
	}
	if !strings.Contains(all, "not running") || !strings.Contains(all, "desktop") {
		t.Errorf("no api.json: %q does not say why", all)
	}

	// A file left behind by a daemon that died: port 1 answers nothing.
	path := filepath.Join(storeDir(t), localapi.FileName)
	stale := `{"schemaVersion":1,"port":1,"token":"` + strings.Repeat("ab", 32) + `","pid":1}`
	if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, top = runRoot(t, "app-url", "--mini")
	all = stderr + top
	if code != ExitProbeNegative || stdout != "" {
		t.Fatalf("stale api.json: exit %d, stdout %q; want 5 and nothing", code, stdout)
	}
	if !strings.Contains(all, "left over") || !strings.Contains(all, "daemon start") {
		t.Errorf("stale api.json: %q does not say what to do", all)
	}

	// An unreadable file is not "not running": nothing is known.
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _, _ = runRoot(t, "app-url"); code != ExitFailure {
		t.Errorf("unreadable api.json: exit %d, want 1", code)
	}
}
