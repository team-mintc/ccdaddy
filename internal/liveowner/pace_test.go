package liveowner

import (
	"context"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
)

// A kept login whose adoption failed is retried at the pace's interval, and
// the retry is spent on the adoption. NameKept used to consult Known once to
// decide whether to ask and again inside Name, so a Known that spends the
// retry (Pace.Known) spent it on the first call and the adoption never came.
func TestAKeptLoginWhoseAdoptionFailedIsAdoptedOnItsRetry(t *testing.T) {
	s := isolate(t)
	a := store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}
	stored := login(t, "RT-a-0", epoch.Add(time.Hour))
	if err := s.Add(a, stored); err != nil {
		t.Fatal(err)
	}
	newer := login(t, "RT-a-1", epoch.Add(8*time.Hour))
	keep(t, newer)
	if err := store.WithSpentRecord(time.Second, func(st *store.SpentRecord) error {
		Unstored(a, newer, stored).ApplyTo(st)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var pace Pace
	n := Namer{
		Known: func(id string) (string, bool) { return pace.Known(store.LoadOracleRecord(), id, epoch) },
		Rec:   &logRecorder{},
	}

	if !n.NameKept(context.Background(), s, epoch) {
		t.Error("NameKept does not report the adoption")
	}
	creds, err := s.Credentials("uuid-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-a-1" {
		t.Fatalf("a stores %q, want the kept login adopted on its retry", got)
	}
}

// The pace holds the oracle to one ask per interval, an ask that failed
// included, and lets the next one through once the interval has passed.
func TestThePaceHoldsTheOracleToOneAskAMinute(t *testing.T) {
	var pace Pace
	now := epoch
	asks := 0
	ask := pace.Ask(func() time.Time { return now }, func(context.Context, string) (string, error) {
		asks++
		return "", context.DeadlineExceeded
	})
	for i := 0; i < 3; i++ {
		_, _ = ask(context.Background(), "AT")
	}
	if asks != 1 {
		t.Fatalf("asked %d times inside one interval, want 1", asks)
	}
	if _, err := ask(context.Background(), "AT"); err != ErrAskHeld {
		t.Fatalf("a held ask = %v, want ErrAskHeld", err)
	}
	now = now.Add(MinAskInterval)
	_, _ = ask(context.Background(), "AT")
	if asks != 2 {
		t.Fatalf("asked %d times after the interval, want 2", asks)
	}
}

// A login the account's store has already replaced is never adopted over the
// stored one, whatever the expiries say. Two logins that carry no expiry each
// read as issued after the other, and adopting the replaced one would put its
// spent refresh token back over the stored grant.
func TestASupersededLoginIsNeverAdopted(t *testing.T) {
	s := isolate(t)
	a := store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}
	old := cclink.Blob{"claudeAiOauth": []byte(`{"accessToken":"AT-0","refreshToken":"RT-a-0"}`)}
	cur := cclink.Blob{"claudeAiOauth": []byte(`{"accessToken":"AT-1","refreshToken":"RT-a-1"}`)}
	if err := s.Add(a, old); err != nil {
		t.Fatal(err)
	}
	a, _ = s.Get("uuid-a")
	if err := s.Add(a, cur); err != nil {
		t.Fatal(err)
	}

	if _, v := Adopt(s, old, "uuid-a", &logRecorder{}); v != Owned {
		t.Fatalf("verdict = %v, want Owned: the login the store replaced is not the newer one", v)
	}
	creds, err := s.Credentials("uuid-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-a-1" {
		t.Fatalf("a stores %q, want the login it stored last", got)
	}
}

// Two different logins nobody has named, one in each of Claude Code's stores,
// share the one ask a minute, and both are asked within two intervals. A pass
// names the keychain item's first, and the pace used to go to whichever asked
// first: the item's login took every minute, refused each time, and the
// file's -- which may be the account's only live grant -- expired unasked.
func TestTwoUnnamedLoginsAreBothAskedWithinTwoIntervals(t *testing.T) {
	s := isolate(t)
	item, file := login(t, "RT-item", epoch.Add(time.Hour)), login(t, "RT-file", epoch.Add(8*time.Hour))
	stores := cclink.LoginStores{Item: item, File: file}
	view := switcher.LoginView{
		HasItem: true,
		Item:    switcher.StoreHolder{State: switcher.LiveUnattributed, ID: cclink.LoginIdentity(item)},
		File:    switcher.StoreHolder{State: switcher.LiveUnattributed, ID: cclink.LoginIdentity(file)},
	}
	var pace Pace
	now := epoch
	asked := map[string]int{}
	n := Namer{
		Known: func(id string) (string, bool) { return pace.Known(store.LoadOracleRecord(), id, now) },
		Ask: pace.Ask(func() time.Time { return now }, func(_ context.Context, token string) (string, error) {
			asked[token]++
			return "", context.DeadlineExceeded
		}),
		Rec: &logRecorder{},
	}

	// One pass a second, as the daemon's tick and `ccdad auto` turn.
	for ; now.Before(epoch.Add(2 * MinAskInterval)); now = now.Add(time.Second) {
		n.NameStores(context.Background(), s, stores, view, nil)
	}
	if asked["AT-RT-item"] != 1 || asked["AT-RT-file"] != 1 {
		t.Fatalf("asked %v in two intervals, want each login asked once", asked)
	}
}

// A login that stops asking -- named meanwhile, or gone from its store --
// stops holding the interval for the rest a minute after it last asked. Left
// waiting for good, it would hold every other login unasked forever.
func TestALoginThatStopsAskingStopsHoldingTheInterval(t *testing.T) {
	var pace Pace
	now := epoch
	asked := map[string]int{}
	ask := pace.Ask(func() time.Time { return now }, func(_ context.Context, token string) (string, error) {
		asked[token]++
		return "", context.DeadlineExceeded
	})
	// Both ask every second through the first interval; a takes it.
	for ; now.Before(epoch.Add(MinAskInterval)); now = now.Add(time.Second) {
		_, _ = ask(context.Background(), "AT-a")
		_, _ = ask(context.Background(), "AT-b")
	}
	// The next is b's: b has waited longer. But b never asks again.
	if _, err := ask(context.Background(), "AT-a"); err != ErrAskHeld {
		t.Fatalf("a took the interval b has waited longer for: %v", err)
	}
	for ; now.Before(epoch.Add(2 * MinAskInterval)); now = now.Add(time.Second) {
		_, _ = ask(context.Background(), "AT-a")
	}
	if asked["AT-a"] != 2 || asked["AT-b"] != 0 {
		t.Fatalf("asked %v, want a twice: b stopped asking a minute before the second", asked)
	}
}

// A retried adoption held for another login's turn is held as that login's
// turn, and does not come back as an ask about it. Pace.Known answers a held
// retry as not known, so Name goes on to ask the oracle about the same login;
// keyed apart, that ask was a second turn for one login and a request about a
// login the record already names.
func TestAHeldAdoptionRetryDoesNotBecomeAnAsk(t *testing.T) {
	s := isolate(t)
	a := store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}
	stored := login(t, "RT-a-0", epoch.Add(time.Hour))
	if err := s.Add(a, stored); err != nil {
		t.Fatal(err)
	}
	newer := login(t, "RT-a-1", epoch.Add(8*time.Hour))
	if err := store.WithSpentRecord(time.Second, func(st *store.SpentRecord) error {
		Unstored(a, newer, stored).ApplyTo(st)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defer SetAdoptIntoForTest(func(*store.Store, store.Account, cclink.Blob) (Verdict, error) {
		return 0, context.DeadlineExceeded
	})()
	unnamed := login(t, "RT-file", epoch.Add(8*time.Hour))
	stores := cclink.LoginStores{Item: newer, File: unnamed}
	view := switcher.LoginView{
		HasItem: true,
		Item:    switcher.StoreHolder{State: switcher.LiveUnattributed, ID: cclink.LoginIdentity(newer)},
		File:    switcher.StoreHolder{State: switcher.LiveUnattributed, ID: cclink.LoginIdentity(unnamed)},
	}
	var pace Pace
	now := epoch
	asked := map[string]int{}
	n := Namer{
		Known: func(id string) (string, bool) { return pace.Known(store.LoadOracleRecord(), id, now) },
		Ask: pace.Ask(func() time.Time { return now }, func(_ context.Context, token string) (string, error) {
			asked[token]++
			return "", context.DeadlineExceeded
		}),
		Rec: &logRecorder{},
	}

	for ; now.Before(epoch.Add(3 * MinAskInterval)); now = now.Add(time.Second) {
		n.NameStores(context.Background(), s, stores, view, nil)
	}
	if asked["AT-RT-a-1"] != 0 || asked["AT-RT-file"] != 1 {
		t.Fatalf("asked %v in three intervals, want only the unnamed login asked, once", asked)
	}
}
