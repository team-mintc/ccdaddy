package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/ccpath"
	"github.com/team-mintc/ccdaddy/internal/daemon"
	"github.com/team-mintc/ccdaddy/internal/desktop"
	"github.com/team-mintc/ccdaddy/internal/localapi"
	"github.com/team-mintc/ccdaddy/internal/localapi/client"
	"github.com/team-mintc/ccdaddy/internal/view"
)

func desktopEnv(value string) func(string) string {
	return func(k string) string {
		if k == desktop.EnvVar {
			return value
		}
		return ""
	}
}

// headlessProbe is a Linux server: no display, no session bus.
func headlessProbe() desktop.Input { return desktop.Input{OS: "linux"} }

// getView asks a started API for /v1/view with the token from api.json.
func getView(t *testing.T) localapi.View {
	t.Helper()
	d, ok, err := localapi.ReadDiscovery()
	if err != nil || !ok {
		t.Fatalf("ReadDiscovery = (%v, %v)", ok, err)
	}
	req, err := http.NewRequest(http.MethodGet, d.BaseURL()+"/v1/view", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+d.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/v1/view: %s: %s", resp.Status, body)
	}
	var v localapi.View
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("/v1/view %s: %v", body, err)
	}
	return v
}

// TestTheViewEndpointServesTheModelTheDashboardRenders: /v1/view is not a
// second computation of the dashboard. For one fixture, its status is the
// document built from the Snapshot the terminal dashboard's Load returns --
// which is also what `ccdad status --json` prints and what the MCP status tool
// returns -- and its notices are that Snapshot's notices.
func TestTheViewEndpointServesTheModelTheDashboardRenders(t *testing.T) {
	isolate(t)
	now := listNow
	movableClock(t, &now)
	seedAccount(t, "uuid-a", "work@example.com")
	seedAccount(t, "uuid-b", "home@example.com")
	seedUsageAt(t, "uuid-a", 40, now.Add(-time.Minute))
	seedUsageAt(t, "uuid-b", 90, now.Add(-2*time.Minute))
	writeLiveFile(t, liveLoginJSON("RT-uuid-a", ""))
	// A notice the dashboard draws and the document does not carry.
	writeConfig(t, "threshold = \"not a number\"\n")

	snap, err := tuiOptions(dashboardRoot()).Load(now)
	if err != nil {
		t.Fatalf("the dashboard's Load: %v", err)
	}
	var want bytes.Buffer
	c := &cobra.Command{}
	c.SetOut(&want)
	if err := writeJSON(c, statusPayload(snap, nil)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(want.String(), "uuid-b") {
		t.Fatalf("the fixture did not reach the dashboard model:\n%s", want.String())
	}

	start := localAPIStarter(desktopEnv("on"), headlessProbe)
	api, err := start(t.Logf)
	if err != nil || api == nil {
		t.Fatalf("starting the local API with the desktop forced on: (%v, %v)", api, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- api.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	got := getView(t)
	if got.SchemaVersion != localapi.SchemaVersion {
		t.Errorf("schemaVersion = %d", got.SchemaVersion)
	}
	if !sameJSON(got.Status, want.Bytes()) {
		t.Fatalf("/v1/view is not the dashboard's model.\n got: %s\nwant: %s", got.Status, want.String())
	}
	if len(snap.Notices) == 0 {
		t.Fatal("the fixture produced no notice, so the comparison below proves nothing")
	}
	if len(got.Notices) != len(snap.Notices) {
		t.Fatalf("notices = %q, want the dashboard's %q", got.Notices, snap.Notices)
	}
	for i := range snap.Notices {
		if got.Notices[i] != strings.TrimRight(snap.Notices[i], "\n") {
			t.Errorf("notice %d = %q, want %q", i, got.Notices[i], snap.Notices[i])
		}
	}

	// The screen is the same snapshot's, worded by view.
	wantScreen, err := json.Marshal(snap.Screen())
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(got.Screen, wantScreen) {
		t.Fatalf("/v1/view's screen is not the dashboard's.\n got: %s\nwant: %s", got.Screen, wantScreen)
	}

	// And the CLI document is the same bytes, so the MCP read tool, which runs
	// exactly that command, reads them too.
	err, stdout, _ := runCmd(t, dashboardRoot(), "status", "--json")
	if err != nil {
		t.Fatalf("status --json: %v", err)
	}
	if stdout != want.String() {
		t.Fatalf("status --json differs from the dashboard's model.\n got: %s\nwant: %s", stdout, want.String())
	}
}

// TestAHeadlessDaemonStartsNoLocalAPI: with the desktop off -- forced, or
// detected absent -- the hook returns no API, never consults the probe when it
// does not have to, and a daemon run through it writes no api.json.
func TestAHeadlessDaemonStartsNoLocalAPI(t *testing.T) {
	isolate(t)

	probed := false
	start := localAPIStarter(desktopEnv("off"), func() desktop.Input { probed = true; return headlessProbe() })
	var logged []string
	api, err := start(func(f string, a ...any) { logged = append(logged, f) })
	if api != nil || err != nil {
		t.Fatalf("CCDAD_DESKTOP=off: (%v, %v), want no API and no error", api, err)
	}
	if probed {
		t.Error("the session was probed although the environment had already decided")
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "the local API is off") {
		t.Errorf("the log does not say the API is off: %q", logged)
	}

	if api, err := localAPIStarter(desktopEnv(""), headlessProbe)(t.Logf); api != nil || err != nil {
		t.Fatalf("auto on a headless machine: (%v, %v), want no API", api, err)
	}

	// A whole daemon, headless: it runs, publishes, and never writes api.json.
	path := mustPath(localapi.Path())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Run(ctx, daemon.Options{
			Interval:      5 * time.Millisecond,
			StartLocalAPI: localAPIStarter(desktopEnv(""), headlessProbe),
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s, ok, _ := daemon.ReadStatus()
		if ok && s.PID != 0 && s.TickHealthReported {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the daemon never published")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a headless daemon wrote %s: %v", localapi.FileName, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	data, err := os.ReadFile(mustPath(daemon.LogPath()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "the local API is off: desktop detected:") {
		t.Errorf("the daemon log does not say why there is no local API:\n%s", data)
	}
}

// A desktop daemon publishes api.json while it runs and takes it away when it
// stops.
func TestADesktopDaemonPublishesItsLocalAPIAndRemovesItOnShutdown(t *testing.T) {
	isolate(t)
	path := mustPath(localapi.Path())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Run(ctx, daemon.Options{
			Interval:      5 * time.Millisecond,
			StartLocalAPI: localAPIStarter(desktopEnv("on"), headlessProbe),
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok, _ := localapi.ReadDiscovery(); ok {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("the daemon never published api.json")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if c := checkLocalAPI(true, "forced on"); c.Level != levelOK || !strings.Contains(c.Detail, "listening on 127.0.0.1:") {
		t.Errorf("doctor row with a live API = %s: %s", c.Level, c.Detail)
	}
	_ = getView(t)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("api.json after a clean shutdown: %v, want it gone", err)
	}
}

// The doctor row is informational in every state: off, absent, stale, live.
func TestTheLocalAPIRowNeverFails(t *testing.T) {
	isolate(t)
	if c := checkLocalAPI(false, "turned off by desktop.mode = off"); c.Level != levelSkipped || !strings.Contains(c.Detail, "off: desktop turned off by desktop.mode = off") {
		t.Errorf("desktop off = %s: %s", c.Level, c.Detail)
	}
	if c := checkLocalAPI(true, "forced on"); c.Level != levelSkipped || !strings.Contains(c.Detail, "not listening") {
		t.Errorf("no file = %s: %s", c.Level, c.Detail)
	}

	// A file left by a daemon that died: the pid in it is this very process,
	// which is alive, and the row must still not believe it.
	stale := `{"schemaVersion":1,"port":1,"token":"` + strings.Repeat("a", 64) + `","pid":` + strconv.Itoa(os.Getpid()) + `}`
	if err := os.MkdirAll(mustPath(ccpath.StoreHome()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mustPath(localapi.Path()), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := checkLocalAPI(true, "forced on"); c.Level != levelSkipped || !strings.Contains(c.Detail, "stale") {
		t.Errorf("stale file with a live pid = %s: %s", c.Level, c.Detail)
	}

	code, r, _ := runDoctor(t)
	if code != ExitOK {
		t.Fatalf("doctor exit %d with a stale api.json, want 0", code)
	}
	if got := r.level(t, "local-api"); got != "skipped" {
		t.Errorf("local-api = %q, want skipped", got)
	}
}

// A config file that cannot be read fails closed: it might be the very file
// that said desktop.mode = off. The environment still decides when it speaks.
func TestAnUnreadableConfigKeepsTheLocalAPIOff(t *testing.T) {
	isolate(t)
	writeConfig(t, "[desktop]\nmode = \"off\"\nthreshold = [\n")
	desktopSession := func() desktop.Input { return desktop.Input{OS: "linux", X11Display: ":0", SessionBus: true} }
	var logged []string
	logf := func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	if api, err := localAPIStarter(desktopEnv(""), desktopSession)(logf); api != nil || err != nil {
		t.Fatalf("unreadable config in a desktop session: (%v, %v), want no API", api, err)
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "cannot be read") {
		t.Errorf("the log does not say why: %q", logged)
	}
	api, err := localAPIStarter(desktopEnv("on"), desktopSession)(t.Logf)
	if err != nil || api == nil {
		t.Fatalf("CCDAD_DESKTOP=on with an unreadable config: (%v, %v), want the API", api, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := api.Serve(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestAViewWhoseContextEndsDoesNotWaitOnALockedKeychain: the view computation
// runs under the local API's deadline, and a keychain that never answers -- a
// locked one on a session nobody is in front of -- must not hold it past that.
// Both reads loadSnapshot makes, the live stores and the engine's own, are
// ended by the context rather than by the lookup bound, and a snapshot cut
// short is refused instead of served as a dashboard with no live login.
func TestAViewWhoseContextEndsDoesNotWaitOnALockedKeychain(t *testing.T) {
	isolate(t)
	seedAccount(t, "uuid-a", "work@example.com")
	writeLiveFile(t, liveLoginJSON("RT-uuid-a", ""))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	reads, inFlight := 0, 0
	t.Cleanup(cclink.SetSecurityRunnerForTest(func(rctx context.Context, args ...string) (cclink.SecurityAnswer, error) {
		mu.Lock()
		reads++
		inFlight++
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()
		// The request gives up once the first read is waiting.
		cancel()
		<-rctx.Done()
		return cclink.SecurityAnswer{}, rctx.Err()
	}))

	start := time.Now()
	_, err := viewDocument(ctx)
	elapsed := time.Since(start)

	// The lookup bound is five seconds a read; a read that ignored ctx would
	// wait it out.
	if elapsed > 2*time.Second {
		t.Fatalf("viewDocument took %v after its context was cancelled: a keychain read waited for its own bound", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("viewDocument = %v, want the context's cancellation: a snapshot cut short was returned as a view", err)
	}
	mu.Lock()
	defer mu.Unlock()
	// Two: the live stores, and the engine's own. Fewer means the test no
	// longer reaches one of the reads it is about.
	if reads != 2 {
		t.Fatalf("the fake keychain was asked %d times, want 2 (the live stores, then the engine's read)", reads)
	}
	if inFlight != 0 {
		t.Fatalf("%d keychain reads still running after viewDocument returned", inFlight)
	}
}

// TestAViewOnALockedKeychainSaysTheLiveLoginIsUnknown: each keychain read
// gives up at its own bound, well inside the view's deadline, so a locked
// keychain does not end the computation -- it finishes, with nothing
// attributed. That view must say the live login is unknown, on every half of
// the document a desktop surface reads, and must be marked Incomplete so the
// cache does not hand it out as fresh.
func TestAViewOnALockedKeychainSaysTheLiveLoginIsUnknown(t *testing.T) {
	isolate(t)
	seedAccount(t, "uuid-a", "work@example.com")
	writeLiveFile(t, liveLoginJSON("RT-uuid-a", ""))
	locked := errors.New("security: the keychain lookup timed out")
	t.Cleanup(cclink.SetSecurityRunnerForTest(func(context.Context, ...string) (cclink.SecurityAnswer, error) {
		return cclink.SecurityAnswer{}, locked
	}))

	v, err := viewDocument(context.Background())
	if err != nil {
		t.Fatalf("viewDocument = %v, want a view: a store that cannot be read is a state to show, not a failure", err)
	}
	if !v.Incomplete {
		t.Error("the view is not marked Incomplete: the cache would serve it as fresh")
	}

	var c client.View
	if err := json.Unmarshal(mustJSON(t, v), &c); err != nil {
		t.Fatal(err)
	}
	if c.Status.ActiveUUID != "" {
		t.Errorf("activeUuid = %q with the live store unreadable", c.Status.ActiveUUID)
	}
	if !strings.Contains(c.Status.LiveUnreadable, locked.Error()) {
		t.Errorf("status liveUnreadable = %q, want the read's error", c.Status.LiveUnreadable)
	}

	var screen view.Screen
	if err := json.Unmarshal(v.Screen, &screen); err != nil {
		t.Fatal(err)
	}
	if screen.LiveUnreadable != view.LiveUnreadableLine(locked) {
		t.Errorf("screen liveUnreadable = %q, want %q", screen.LiveUnreadable, view.LiveUnreadableLine(locked))
	}
	if got := screen.Summary[0]; got.Value != view.LiveUnreadableLabel {
		t.Errorf("the screen's first summary line = %+v, want the Active (Claude) value %q", got, view.LiveUnreadableLabel)
	}
	if !containsString(v.Notices, view.LiveUnreadableLine(locked)) {
		t.Errorf("notices = %q, want the live-store sentence among them", v.Notices)
	}
}

// TestAReadableLiveStoreLeavesTheViewComplete is the control: the same machine
// with a keychain that answers "no item" is attributed from the file, and
// nothing about it is unknown.
func TestAReadableLiveStoreLeavesTheViewComplete(t *testing.T) {
	isolate(t)
	seedAccount(t, "uuid-a", "work@example.com")
	writeLiveFile(t, liveLoginJSON("RT-uuid-a", ""))
	t.Cleanup(cclink.SetSecurityRunnerForTest(func(context.Context, ...string) (cclink.SecurityAnswer, error) {
		return cclink.SecurityAnswer{Code: 44}, nil
	}))

	v, err := viewDocument(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.Incomplete {
		t.Error("a view read from a readable store is marked Incomplete")
	}
	var c client.View
	if err := json.Unmarshal(mustJSON(t, v), &c); err != nil {
		t.Fatal(err)
	}
	if c.Status.ActiveUUID != "uuid-a" || c.Status.LiveUnreadable != "" {
		t.Errorf("activeUuid = %q, liveUnreadable = %q; want uuid-a and nothing unknown", c.Status.ActiveUUID, c.Status.LiveUnreadable)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
