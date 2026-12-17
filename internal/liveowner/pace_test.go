package liveowner

import (
	"context"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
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
