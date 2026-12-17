package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/cclink/cclinktest"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
)

// unnamedBehindTheItem is u-1 live in the keychain item, spent, beside a file
// holding a login nobody has named -- what Claude Code writes there when its
// keychain write fails after a refresh -- and u-2 with room.
func unnamedBehindTheItem(t *testing.T) *cclinktest.Keychain {
	t.Helper()
	seedAccount(t, "u-1", "a@example.com")
	seedAccount(t, "u-2", "b@example.com")
	kc := cclinktest.NewKeychain(liveLoginJSON("RT-u-1", ""))
	cclinktest.Install(t, kc)
	writeLiveFile(t, liveLoginJSON("RT-nobody-named", ""))
	recordLive(t, "u-1")
	seedUsage(t, "u-1", 10)
	seedUsage(t, "u-2", 80)
	clearCooldown(t)
	return kc
}

// `ccdad auto` writes both of Claude Code's stores, and it used to ask only
// the item whether it held a login nobody had named. While the file's login
// cannot be named, auto stands down on it -- exit 4, the file and the item
// untouched -- rather than throw away what may be a managed account's only
// live grant.
func TestAutoOnceDoesNotOverwriteAnUnnamedLoginBehindTheItem(t *testing.T) {
	isolate(t)
	kc := unnamedBehindTheItem(t)
	stubProfile(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	before := liveFileNow(t)

	code, _, errOut, top := runRoot(t, "auto", "--once")
	if code != ExitBlocked {
		t.Fatalf("exit = %d (%s / %s), want %d", code, errOut, top, ExitBlocked)
	}
	if liveFileNow(t) != before {
		t.Fatalf("auto overwrote the unnamed login behind the item: %s", liveFileNow(t))
	}
	if secret, _ := kc.Secret(); !strings.Contains(secret, `"RT-u-1"`) {
		t.Fatalf("auto wrote the item while the file could not be named: %s", secret)
	}
	if !strings.Contains(errOut, "cannot name") {
		t.Fatalf("stderr does not say why: %s", errOut)
	}
}

// Named as nobody's here, the file is a login auto may write over, and it
// does: the naming is the shared namer's, from the profile endpoint.
func TestAutoOnceSwitchesOverALoginNamedAsNobodysHere(t *testing.T) {
	isolate(t)
	kc := unnamedBehindTheItem(t)
	stubProfile(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(profileJSON("uuid-stranger", "stranger@example.com")))
	})

	code, _, errOut, top := runRoot(t, "auto", "--once")
	if code != ExitOK {
		t.Fatalf("exit = %d (%s / %s), want 0", code, errOut, top)
	}
	if !strings.Contains(liveFileNow(t), `"RT-u-2"`) {
		t.Fatalf("the file = %s, want u-2's login", liveFileNow(t))
	}
	if secret, _ := kc.Secret(); !strings.Contains(secret, `"RT-u-2"`) {
		t.Fatalf("the item = %s, want u-2's login", secret)
	}
}

// The continuous form names on every pass, a millisecond apart here, and the
// profile endpoint behind the naming is asked once a minute at most -- the
// daemon's pace, from the same code -- not once a pass.
func TestTheContinuousFormAsksTheProfileEndpointOnceAMinute(t *testing.T) {
	isolate(t)
	unnamedBehindTheItem(t)
	var asks atomic.Int32
	stubProfile(t, func(w http.ResponseWriter, _ *http.Request) {
		asks.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	root := NewRootCmd()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = runAutoLoopForTest(ctx, newAutoEmitter(root, true))

	if passes := strings.Count(out.String(), `"kind":"evaluated"`); passes < 2 {
		t.Fatalf("only %d passes ran; the bound was not exercised", passes)
	}
	if n := asks.Load(); n != 1 {
		t.Fatalf("the profile endpoint was asked %d times in half a second, want 1", n)
	}
}

// A split login the plan leaves: the item on u-1, the file on u-2's newer
// login, which the repair would install -- so the plan measures from u-2 and
// moves to u-3. Its switch is checked against both stores as the plan saw
// them, as the daemon's is; checked against the store Claude Code reads first,
// it called every such pass a race and never moved.
func TestAutoOnceLeavesASplitLoginFromTheAccountItRepairsTowards(t *testing.T) {
	isolate(t)
	s, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	blob := func(rt string, exp time.Time) string {
		return `{"claudeAiOauth":{"accessToken":"AT-` + rt + `","refreshToken":"` + rt + `","expiresAt":` +
			strconv.FormatInt(exp.UnixMilli(), 10) + `,"scopes":["user:inference","user:profile"]}}`
	}
	for _, a := range []struct {
		uuid string
		exp  time.Time
	}{{"u-1", now.Add(time.Hour)}, {"u-2", now.Add(8 * time.Hour)}, {"u-3", now.Add(8 * time.Hour)}} {
		var b cclink.Blob
		if err := json.Unmarshal([]byte(blob("RT-"+a.uuid, a.exp)), &b); err != nil {
			t.Fatal(err)
		}
		if err := s.Add(store.Account{Provider: provider.Claude, SubscriptionStatus: "active", UUID: a.uuid,
			Email: a.uuid + "@example.com"}, b); err != nil {
			t.Fatal(err)
		}
	}
	cclinktest.Install(t, cclinktest.NewKeychain(blob("RT-u-1", now.Add(time.Hour))))
	writeLiveFile(t, blob("RT-u-2", now.Add(8*time.Hour)))
	recordLive(t, "u-2")
	seedUsage(t, "u-1", 10)
	seedUsage(t, "u-2", 10)
	seedUsage(t, "u-3", 80)
	clearCooldown(t)

	code, _, errOut, top := runRoot(t, "auto", "--once")
	if code != ExitOK {
		t.Fatalf("exit = %d (%s / %s), want 0", code, errOut, top)
	}
	if !strings.Contains(liveFileNow(t), `"RT-u-3"`) {
		t.Fatalf("the file = %s, want u-3's login", liveFileNow(t))
	}
}
