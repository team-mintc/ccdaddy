package cli

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
	appwindow "github.com/team-mintc/ccdaddy/internal/desktop/window"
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
		if err := runAppSmoke(cmd, mini, fakeSmokeWindow(t, &seen, nil)); err != nil {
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
	err := runAppSmoke(cmd, true, fakeSmokeWindow(t, &seen, full))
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
	err := runAppSmoke(cmd, false, func(appwindow.Options) error { return boom })
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "smoke: FAIL") {
		t.Errorf("err = %v, want the window's error wrapped as a smoke failure", err)
	}
	err = runAppSmoke(cmd, false, func(appwindow.Options) error { return nil })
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
