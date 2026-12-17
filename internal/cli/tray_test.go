package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/desktop"
	"github.com/team-mintc/ccdaddy/internal/desktop/tray"
	"github.com/team-mintc/ccdaddy/internal/localapi/client"
)

// trayBackend is a tray.Backend that quits as soon as it is shown something.
type trayBackend struct {
	clicks chan tray.Action
	done   chan struct{}
	shown  []tray.Model
	closed bool
}

func newTrayBackend() *trayBackend {
	return &trayBackend{clicks: make(chan tray.Action, 1), done: make(chan struct{})}
}

func (b *trayBackend) Show(m tray.Model) error {
	b.shown = append(b.shown, m)
	if len(b.shown) == 2 {
		b.clicks <- tray.ActionQuit
	}
	return nil
}
func (b *trayBackend) Clicks() <-chan tray.Action { return b.clicks }
func (b *trayBackend) Done() <-chan struct{}      { return b.done }
func (b *trayBackend) Close() error               { b.closed = true; return nil }

type trayRun struct {
	env      trayEnv
	opened   []bool
	backends int
	detached int
}

func newTrayRun(mode string, backend func() (tray.Backend, error)) *trayRun {
	r := &trayRun{}
	r.env = trayEnv{
		getenv: desktopEnv(mode),
		probe:  headlessProbe,
		icons:  fstest.MapFS{},
		newBackend: func(fs.FS) (tray.Backend, error) {
			r.backends++
			return backend()
		},
		open:   func(mini bool) error { r.opened = append(r.opened, mini); return nil },
		detach: func() { r.detached++ },
		watch: func(ctx context.Context) <-chan client.Update {
			ch := make(chan client.Update, 1)
			ch <- client.Update{Err: client.ErrNoDaemon}
			return ch
		},
	}
	return r
}

func (r *trayRun) run(t *testing.T) (error, string) {
	t.Helper()
	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&stderr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := runTray(ctx, cmd, r.env)
	return err, stderr.String()
}

// TestTrayRefusesWhenTheDesktopIsOff: a headless machine, or desktop.mode =
// off, gets a reason and a non-zero exit, and no backend is ever started.
func TestTrayRefusesWhenTheDesktopIsOff(t *testing.T) {
	isolate(t)
	for _, mode := range []string{"off", ""} {
		r := newTrayRun(mode, func() (tray.Backend, error) { return newTrayBackend(), nil })
		err, stderr := r.run(t)
		if CodeFor(err) != ExitBlocked {
			t.Errorf("mode %q: exit %d, want %d", mode, CodeFor(err), ExitBlocked)
		}
		if !strings.Contains(stderr, "the desktop is off") {
			t.Errorf("mode %q: stderr %q does not say why", mode, stderr)
		}
		if r.backends != 0 {
			t.Errorf("mode %q: a backend was started", mode)
		}
	}
}

// TestTrayRefusesOnAnUnreadableConfigFile: the same fail-closed rule the
// daemon's local API follows.
func TestTrayRefusesOnAnUnreadableConfigFile(t *testing.T) {
	isolate(t)
	writeConfig(t, "this is = = not toml\n")
	r := newTrayRun("", func() (tray.Backend, error) { return newTrayBackend(), nil })
	r.env.probe = func() desktop.Input { return desktop.Input{OS: "linux", X11Display: ":0", SessionBus: true} }
	err, stderr := r.run(t)
	if CodeFor(err) != ExitBlocked || !strings.Contains(stderr, "config file cannot be read") {
		t.Fatalf("exit %d, stderr %q", CodeFor(err), stderr)
	}
}

// TestTrayWithoutAHostOpensTheWindowOnce is stock GNOME: the desktop is on
// but nothing draws tray icons.
func TestTrayWithoutAHostOpensTheWindowOnce(t *testing.T) {
	isolate(t)
	r := newTrayRun("on", func() (tray.Backend, error) { return nil, fmt.Errorf("asking: %w", tray.ErrNoHost) })
	err, stderr := r.run(t)
	if err != nil {
		t.Fatalf("runTray = %v, want a clean exit", err)
	}
	if len(r.opened) != 1 || r.opened[0] {
		t.Fatalf("opened %v, want the full window once", r.opened)
	}
	if !strings.Contains(stderr, "AppIndicator") {
		t.Errorf("stderr %q does not tell a GNOME user what is missing", stderr)
	}
}

func TestTrayOnAPlatformWithoutABackendExplains(t *testing.T) {
	isolate(t)
	r := newTrayRun("on", func() (tray.Backend, error) {
		return nil, fmt.Errorf("%w: the macOS menubar is provided by Ccdad.app", tray.ErrUnsupported)
	})
	err, stderr := r.run(t)
	if CodeFor(err) != ExitBlocked || !strings.Contains(stderr, "Ccdad.app") {
		t.Fatalf("exit %d, stderr %q", CodeFor(err), stderr)
	}
	if len(r.opened) != 0 {
		t.Fatal("a window was opened on a platform that has its own app")
	}
}

func TestTrayRunsUntilQuit(t *testing.T) {
	isolate(t)
	b := newTrayBackend()
	r := newTrayRun("on", func() (tray.Backend, error) { return b, nil })
	err, _ := r.run(t)
	if err != nil {
		t.Fatalf("runTray = %v", err)
	}
	if !b.closed {
		t.Fatal("the backend was not closed")
	}
	if last := b.shown[len(b.shown)-1]; last.State != tray.StateError || !strings.Contains(last.Tooltip, "not running") {
		t.Fatalf("with no daemon the tray shows %+v", last)
	}
	if r.detached != 1 {
		t.Errorf("the tray let go of its console %d times, want once, after its icon was up", r.detached)
	}
}

// TestTrayKeepsItsConsoleWhenItRefuses: a refusal is printed, so the console
// it is printed to must still be there.
func TestTrayKeepsItsConsoleWhenItRefuses(t *testing.T) {
	isolate(t)
	for name, r := range map[string]*trayRun{
		"desktop off":    newTrayRun("off", func() (tray.Backend, error) { return newTrayBackend(), nil }),
		"no backend":     newTrayRun("on", func() (tray.Backend, error) { return nil, tray.ErrUnsupported }),
		"backend failed": newTrayRun("on", func() (tray.Backend, error) { return nil, errors.New("bus refused") }),
	} {
		r.run(t)
		if r.detached != 0 {
			t.Errorf("%s: the tray let go of its console before saying why it stopped", name)
		}
	}
}

// TestOnlyAConsoleOfItsOwnIsLetGo: a tray started from a terminal shares
// that terminal's console, and freeing it would take the user's logs and
// their Ctrl+C away.
func TestOnlyAConsoleOfItsOwnIsLetGo(t *testing.T) {
	for _, tc := range []struct {
		attached uint32
		want     bool
	}{{0, false}, {1, true}, {2, false}, {5, false}} {
		if got := ownsConsoleAlone(tc.attached); got != tc.want {
			t.Errorf("ownsConsoleAlone(%d) = %v, want %v", tc.attached, got, tc.want)
		}
	}
}

func TestTrayBackendFailureIsAnError(t *testing.T) {
	isolate(t)
	r := newTrayRun("on", func() (tray.Backend, error) { return nil, errors.New("bus refused") })
	err, _ := r.run(t)
	if err == nil || CodeFor(err) != ExitFailure || !strings.Contains(err.Error(), "bus refused") {
		t.Fatalf("runTray = %v (exit %d)", err, CodeFor(err))
	}
}

func TestTheWindowIsOpenedThroughCcdadApp(t *testing.T) {
	if got := strings.Join(appWindowArgs(false), " "); got != "app" {
		t.Errorf("full window: %q", got)
	}
	if got := strings.Join(appWindowArgs(true), " "); got != "app --mini" {
		t.Errorf("compact window: %q", got)
	}
}

// TestTheClientDecodesTheDocumentTheDaemonServes is the contract between the
// producer of /v1/view (statusPayload, through the daemon's own hook) and
// every Go shell's typed decoder. A key renamed on one side and not the other
// fails here, not on somebody's desktop.
func TestTheClientDecodesTheDocumentTheDaemonServes(t *testing.T) {
	isolate(t)
	now := listNow
	movableClock(t, &now)
	seedAccount(t, "uuid-a", "work@example.com")
	seedAccount(t, "uuid-b", "home@example.com")
	seedUsageAt(t, "uuid-a", 40, now.Add(-time.Minute)) // 40% headroom, 60% used
	writeLiveFile(t, liveLoginJSON("RT-uuid-a", ""))
	if code, _, stderr, _ := runRoot(t, "alias", "work@example.com", "work"); code != ExitOK {
		t.Fatalf("alias: %d %s", code, stderr)
	}
	if code, _, stderr, _ := runRoot(t, "disable", "home@example.com"); code != ExitOK {
		t.Fatalf("disable: %d %s", code, stderr)
	}

	api, err := localAPIStarter(desktopEnv("on"), headlessProbe)(t.Logf)
	if err != nil || api == nil {
		t.Fatalf("starting the local API: (%v, %v)", api, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- api.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	c, err := client.Connect(ctx)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	v, err := c.View(ctx)
	if err != nil {
		t.Fatalf("client View: %v", err)
	}
	st := v.Status
	if st.Daemon.State == "" || st.Strategy == "" {
		t.Errorf("daemon/strategy did not decode: %+v", st)
	}
	if st.ActiveUUID != "uuid-a" || len(st.Accounts) != 2 {
		t.Fatalf("activeUuid %q, %d accounts", st.ActiveUUID, len(st.Accounts))
	}
	byUUID := map[string]client.Account{}
	for _, a := range st.Accounts {
		byUUID[a.UUID] = a
	}
	a, b := byUUID["uuid-a"], byUUID["uuid-b"]
	if !a.Active || b.Active || a.Alias != "work" || a.Label() != "work" || a.Provider != "claude" || a.Ref == "" {
		t.Errorf("account a %+v", a)
	}
	if !b.Disabled || b.Email != "home@example.com" {
		t.Errorf("account b %+v", b)
	}
	if a.Usage == nil || a.Usage.Slack == nil || a.Usage.HeadroomPct == nil || a.Usage.WindowThreshold == nil {
		t.Fatalf("the headroom triple did not decode: %+v", a.Usage)
	}
	name, pct, ok := a.Usage.Binding()
	if !ok || name != "five_hour" || pct != 60 {
		t.Errorf("Binding() = %q %v %v, want the seeded five_hour at 60%%", name, pct, ok)
	}
	if *a.Usage.HeadroomPct != 40 {
		t.Errorf("headroomPct %v, want 40", *a.Usage.HeadroomPct)
	}
	if b.Usage != nil {
		t.Errorf("an account with no reading decoded a usage: %+v", b.Usage)
	}
	// No daemon is running in this test, and the document says so; the tray
	// reads that as an error and still lists the accounts it decoded.
	if st.Daemon.State == client.DaemonRunning {
		t.Fatalf("daemon state %q with no daemon", st.Daemon.State)
	}
	m := tray.Build(tray.Input{View: &v, Now: now})
	if m.State != tray.StateError || len(m.Items) == 0 || !m.Items[0].Checked ||
		!strings.Contains(m.Items[0].Label+m.Items[1].Label, "work  five_hour 60%") {
		t.Errorf("tray model %+v", m)
	}
}

func TestAWindowThatFailsAtOnceIsReportedWithItsReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	err := startWatchingEarlyExit(exec.Command("/bin/sh", "-c", "echo 'unknown command \"app\"' >&2; exit 2"), 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), `unknown command "app"`) {
		t.Fatalf("err = %v, want the child's own refusal", err)
	}
	if err := startWatchingEarlyExit(exec.Command("/bin/sh", "-c", "exit 0"), 5*time.Second); err != nil {
		t.Fatalf("a clean exit: %v", err)
	}
	slow := exec.Command("/bin/sh", "-c", "sleep 30")
	start := time.Now()
	if err := startWatchingEarlyExit(slow, 50*time.Millisecond); err != nil {
		t.Fatalf("a window still running: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("waited for a window that was still running")
	}
	_ = slow.Process.Kill()
}
