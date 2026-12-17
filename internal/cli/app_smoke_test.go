package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
	appwindow "github.com/team-mintc/ccdaddy/internal/desktop/window"
	"github.com/team-mintc/ccdaddy/internal/webui"
)

// fakeSmokeWindow stands in for appwindow.Run: it loads the URL it is handed,
// the way the WebView2 control would, and reports the page's title.
func fakeSmokeWindow(t *testing.T, seen *appwindow.Options, rewrite func(string) string) func(appwindow.Options) error {
	return func(o appwindow.Options) error {
		*seen = o
		raw, err := o.URL()
		if err != nil {
			return err
		}
		if _, err := shellpolicy.CheckAppURL(raw); err != nil {
			t.Errorf("the smoke URL is one the window refuses: %v", err)
		}
		if rewrite != nil {
			raw = rewrite(raw)
		}
		resp, err := http.Get(raw)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		m := regexp.MustCompile(`<title>([^<]*)</title>`).FindSubmatch(body)
		if m == nil {
			return errors.New("no title")
		}
		o.Smoke(string(m[1]))
		return nil
	}
}

func smokeCmd() (*cobra.Command, *bytes.Buffer) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	return cmd, &out
}

func TestAppSmokeLoadsTheStubPageForEachMode(t *testing.T) {
	store := isolate(t)
	for _, mini := range []bool{false, true} {
		cmd, out := smokeCmd()
		var seen appwindow.Options
		if err := runAppSmoke(cmd, smokePage, mini, fakeSmokeWindow(t, &seen, nil)); err != nil {
			t.Fatalf("mini=%v: %v", mini, err)
		}
		want := `ccdad app: smoke: ok: loaded "` + smokePageTitle(mini) + `"` + "\n"
		if out.String() != want {
			t.Errorf("mini=%v: stdout %q, want %q", mini, out.String(), want)
		}
		if seen.Mini != mini || seen.Smoke == nil {
			t.Errorf("mini=%v: the window was asked for mini=%v smoke=%v", mini, seen.Mini, seen.Smoke != nil)
		}
		if seen.StateDir == "" || strings.HasPrefix(seen.StateDir, store) {
			t.Errorf("mini=%v: StateDir %q is not a throwaway directory", mini, seen.StateDir)
		}
		if _, err := os.Stat(seen.StateDir); !os.IsNotExist(err) {
			t.Errorf("mini=%v: StateDir %q outlived the run", mini, seen.StateDir)
		}
	}
}

func TestAppSmokeFailsOnTheWrongPage(t *testing.T) {
	isolate(t)
	cmd, out := smokeCmd()
	var seen appwindow.Options
	// A mini window that loaded the full page.
	full := func(u string) string { return strings.Replace(u, "?mode=mini", "", 1) }
	err := runAppSmoke(cmd, smokePage, true, fakeSmokeWindow(t, &seen, full))
	if err == nil || !strings.Contains(err.Error(), `loaded "ccdad smoke page main", want "ccdad smoke page mini"`) {
		t.Errorf("err = %v, want the wrong-page failure", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout %q on a failed smoke", out.String())
	}
}

func TestAppSmokeFailsWhenTheWindowDoes(t *testing.T) {
	isolate(t)
	cmd, out := smokeCmd()
	boom := errors.New("the page did not fire its load event")
	err := runAppSmoke(cmd, smokePage, false, func(appwindow.Options) error { return boom })
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "smoke: FAIL") {
		t.Errorf("err = %v, want the window's error wrapped as a smoke failure", err)
	}
	err = runAppSmoke(cmd, smokePage, false, func(appwindow.Options) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "without reporting the page") {
		t.Errorf("err = %v, want a failure for a window that reported nothing", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout %q on a failed smoke", out.String())
	}
}

func TestAppSmokeIsRefusedOffWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("on Windows --smoke opens the window")
	}
	isolate(t)
	t.Setenv("CCDAD_DESKTOP", "on")
	code, stdout, stderr, top := runRoot(t, "app", "--smoke")
	if code != ExitBlocked || stdout != "" || !strings.Contains(stderr+top, "checks the Windows window") {
		t.Errorf("app --smoke exit %d stdout %q stderr %q, want the refusal", code, stdout, stderr+top)
	}
}

// reopenWalk drives a reopen case's stub the way the window and the web UI's
// script would, one URL at a time from next: it loads the page each URL
// names, trades the URL's token for a session where the page runs app.js,
// and answers whether the stub took it. A page that does not load is
// expected only where the case puts one. It returns the title the walk ends
// on.
func reopenWalk(t *testing.T, kind smokeCase, next func() (string, error)) (string, error) {
	t.Helper()
	takenAt := 2
	if kind == smokeFragment {
		takenAt = 1
	}
	var first, prev *url.URL
	for i := 0; ; i++ {
		raw, err := next()
		if err != nil {
			return "", err
		}
		u, err := shellpolicy.CheckAppURL(raw)
		if err != nil {
			return "", fmt.Errorf("URL %d is one the window refuses: %v", i, err)
		}
		if first == nil {
			first = u
		}
		if prev != nil && (kind == smokeFragment || (kind == smokeErrorPage && i >= 2)) {
			// The case's premise: the fresh URL differs from the address
			// before it only in its fragment.
			a, b := *prev, *u
			a.Fragment, b.Fragment = "", ""
			if a != b || prev.Fragment == u.Fragment {
				return "", fmt.Errorf("URL %d does not differ from URL %d only in its fragment", i, i-1)
			}
		}
		if kind == smokeMoved && (i == 1) == (u.Host == first.Host) {
			return "", fmt.Errorf("URL %d is on %s, the first on %s: only the second moves", i, u.Host, first.Host)
		}
		prev = u
		page := *u
		page.Fragment = ""
		resp, err := http.Get(page.String())
		if kind != smokeFragment && i == 1 {
			// The daemon moved or is away: the window is left on its error
			// page, and fetches again.
			if err == nil {
				resp.Body.Close()
				return "", fmt.Errorf("URL %d: the page that should not load loaded", i)
			}
			continue
		}
		if err != nil {
			return "", fmt.Errorf("URL %d: %w", i, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if kind == smokeMoved {
			// A page whose title is the whole check.
			m := regexp.MustCompile(`<title>([^<]*)</title>`).FindSubmatch(body)
			want := webui.ReopenTitle
			if i == takenAt {
				want = smokeReopenedTitle
			}
			if m == nil || string(m[1]) != want {
				return "", fmt.Errorf("URL %d: the page is not titled %q: %s", i, want, body)
			}
			if i == takenAt {
				return want, nil
			}
			continue
		}
		if !strings.Contains(string(body), `src="app.js"`) || !strings.Contains(string(body), `src="smoke.js"`) {
			return "", fmt.Errorf("URL %d: the page does not run app.js and smoke.js: %s", i, body)
		}
		token := strings.TrimPrefix(u.Fragment, "t=")
		req, _ := http.NewRequest(http.MethodPost, "http://"+u.Host+"/v1/session", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		resp.Body.Close()
		// Only the URL after the one the page asked to be reopened from
		// (and, for smokeErrorPage, after the one its daemon was away for)
		// carries a token the stub takes.
		if took, want := resp.StatusCode == http.StatusOK, i == takenAt; took != want {
			return "", fmt.Errorf("URL %d: the stub answered its token %d", i, resp.StatusCode)
		}
		if i == takenAt {
			return smokeReopenedTitle, nil
		}
	}
}

// servedSmoke runs `ccdad app --smoke-serve` for a case until the test ends,
// and returns the address it printed.
func servedSmoke(t *testing.T, kind smokeCase, mini bool) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := serveAppSmoke(ctx, pw, kind, mini)
		pw.Close()
		done <- err
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serveAppSmoke: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("serveAppSmoke printed nothing: %v", err)
	}
	return strings.TrimSuffix(line, "\n")
}

// fetchServedURL is the stub `ccdad` scripts/smoke-desktop-linux.sh puts
// beside the Linux window: it asks the served stub daemon for the next URL.
func fetchServedURL(endpoint string, mini bool) func() (string, error) {
	return func() (string, error) {
		u := endpoint
		if mini {
			u += "?mode=mini"
		}
		resp, err := http.Get(u)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("GET %s = %d %s", u, resp.StatusCode, body)
		}
		return string(body), nil
	}
}

// smokeBothWays runs a reopen case as the Windows window meets it, in this
// process, and as the Linux window does, through a served stub daemon: one
// stub, two ways in.
func smokeBothWays(t *testing.T, kind smokeCase) {
	t.Run("in process", func(t *testing.T) {
		isolate(t)
		var seen appwindow.Options
		window := func(o appwindow.Options) error {
			seen = o
			title, err := reopenWalk(t, kind, o.URL)
			if err != nil {
				return err
			}
			o.Smoke(title)
			return nil
		}
		cmd, out := smokeCmd()
		if err := runAppSmoke(cmd, kind, false, window); err != nil {
			t.Fatal(err)
		}
		if want := `ccdad app: smoke: ok: loaded "` + smokeReopenedTitle + `"` + "\n"; out.String() != want {
			t.Errorf("stdout %q, want %q", out.String(), want)
		}
		if seen.Smoke == nil {
			t.Error("the window was not asked for a smoke run")
		}
	})
	t.Run("served", func(t *testing.T) {
		for _, mini := range []bool{false, true} {
			title, err := reopenWalk(t, kind, fetchServedURL(servedSmoke(t, kind, mini), mini))
			if err != nil {
				t.Fatalf("mini=%v: %v", mini, err)
			}
			if title != smokeReopenedTitle {
				t.Errorf("mini=%v: ended on %q", mini, title)
			}
		}
	})
}

func TestAppSmokeMovedCaseFailsTheFirstFreshPage(t *testing.T) {
	smokeBothWays(t, smokeMoved)
}

func TestAppSmokeFragmentCaseRefusesTheOldTokenAndTakesTheNew(t *testing.T) {
	smokeBothWays(t, smokeFragment)
}

func TestAppSmokeErrorPageCaseDropsTheFirstFreshPage(t *testing.T) {
	smokeBothWays(t, smokeErrorPage)
}

// A served stub page names its mode, and a window that asks for the other
// mode's URL is refused rather than handed it.
func TestAppSmokeServeHandsOutTheStubPageForItsModeOnly(t *testing.T) {
	for _, mini := range []bool{false, true} {
		endpoint := servedSmoke(t, smokePage, mini)
		raw, err := fetchServedURL(endpoint, mini)()
		if err != nil {
			t.Fatalf("mini=%v: %v", mini, err)
		}
		u, err := shellpolicy.CheckAppURL(raw)
		if err != nil {
			t.Fatalf("mini=%v: %q is a URL the window refuses: %v", mini, raw, err)
		}
		resp, err := http.Get(u.String())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if want := "<title>" + smokePageTitle(mini) + "</title>"; !strings.Contains(string(body), want) {
			t.Errorf("mini=%v: the page is %s, want %s", mini, body, want)
		}
		if _, err := fetchServedURL(endpoint, !mini)(); err == nil || !strings.Contains(err.Error(), "409") {
			t.Errorf("mini=%v: asking for the other mode: err = %v, want a 409", mini, err)
		}
	}
}

func TestAppSmokeServeIsOneRunAtATime(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{{"--smoke", "--smoke-serve"}, {"--smoke-serve=bogus"}, {"--smoke-serve="}} {
		code, stdout, stderr, top := runRoot(t, append([]string{"app"}, args...)...)
		if code != ExitUsage || stdout != "" || stderr+top == "" {
			t.Errorf("app %v exit %d stdout %q stderr %q, want a usage error", args, code, stdout, stderr+top)
		}
	}
}

// A reopen case runs the web UI's own script, the one this binary serves, and
// smoke.js names the page by the token the stub takes.
func TestAppSmokeServesTheRealAppScript(t *testing.T) {
	d := &smokeDaemon{kind: smokeFragment, app: webui.FS()}
	srv := httptest.NewServer(d)
	defer srv.Close()
	want, err := fs.ReadFile(webui.FS(), "app.js")
	if err != nil {
		t.Fatal(err)
	}
	for path, check := range map[string]func(string) bool{
		"/app/app.js": func(b string) bool { return b == string(want) },
		"/app/smoke.js": func(b string) bool {
			return strings.Contains(b, "t="+smokeNewToken) && strings.Contains(b, webui.ReopenTitle)
		},
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !check(string(body)) {
			t.Errorf("GET %s = %d %q", path, resp.StatusCode, body)
		}
	}
}

func TestAppSmokeRefusesAnUnknownCase(t *testing.T) {
	isolate(t)
	t.Setenv("CCDAD_DESKTOP", "on")
	for _, arg := range []string{"--smoke=bogus", "--smoke="} {
		code, stdout, stderr, top := runRoot(t, "app", arg)
		if code != ExitUsage || stdout != "" || !strings.Contains(stderr+top, "fragment") {
			t.Errorf("app %s exit %d stdout %q stderr %q, want a usage error naming the cases", arg, code, stdout, stderr+top)
		}
	}
}
