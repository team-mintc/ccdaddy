package liveowner

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
)

var epoch = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

func isolate(t *testing.T) *store.Store {
	t.Helper()
	t.Setenv("CCDAD_HOME", filepath.Join(t.TempDir(), "ccdad"))
	s, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func login(t *testing.T, rt string, exp time.Time) cclink.Blob {
	t.Helper()
	var b cclink.Blob
	raw := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"AT-%s","refreshToken":%q,"expiresAt":%d,`+
		`"scopes":["user:inference","user:profile"]}}`, rt, rt, exp.UnixMilli())
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func keep(t *testing.T, b cclink.Blob) {
	t.Helper()
	if _, _, err := store.KeepLogin(b); err != nil {
		t.Fatal(err)
	}
}

func kept(t *testing.T) int {
	t.Helper()
	k, err := store.KeptLogins()
	if err != nil {
		t.Fatal(err)
	}
	return len(k)
}

type logRecorder struct{}

func (r *logRecorder) Logf(string, ...any)        {}
func (r *logRecorder) Record() store.OracleRecord { return store.LoadOracleRecord() }
func (r *logRecorder) Write(Naming)               {}

// A kept login whose access token has expired can no longer be named by
// asking -- the oracle is asked with that token -- so it is not asked about.
// It is not dropped either: it may still be the only copy of a managed
// account's grant.
func TestAKeptLoginPastItsExpiryIsKeptAndNotAskedAbout(t *testing.T) {
	s := isolate(t)
	keep(t, login(t, "RT-expired", epoch.Add(-time.Minute)))
	n := Namer{
		Ask: func(context.Context, string) (string, error) {
			t.Error("the oracle was asked about a login whose access token has expired")
			return "", nil
		},
		Rec: &logRecorder{},
	}

	n.NameKept(context.Background(), s, epoch)

	if got := kept(t); got != 1 {
		t.Fatalf("kept = %d, want the expired login still kept", got)
	}
}

// A kept login a managed account already stores was adopted since -- by the
// daemon, or another command -- and is settled by local evidence, which costs
// no ask.
func TestAKeptLoginAnAccountStoresIsDroppedWithoutAnAsk(t *testing.T) {
	s := isolate(t)
	b := login(t, "RT-a-1", epoch.Add(8*time.Hour))
	if err := s.Add(store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}, b); err != nil {
		t.Fatal(err)
	}
	keep(t, b)
	n := Namer{
		Ask: func(context.Context, string) (string, error) {
			t.Error("the oracle was asked about a login an account stores")
			return "", nil
		},
		Rec: &logRecorder{},
	}

	n.NameKept(context.Background(), s, epoch)

	if got := kept(t); got != 0 {
		t.Fatalf("still kept: %d", got)
	}
}

// A kept login the oracle cannot name yet stays kept, to be asked about again.
func TestAKeptLoginTheOracleCannotNameStaysKept(t *testing.T) {
	s := isolate(t)
	keep(t, login(t, "RT-a-1", epoch.Add(8*time.Hour)))
	n := Namer{
		Ask: func(context.Context, string) (string, error) { return "", fmt.Errorf("unavailable") },
		Rec: &logRecorder{},
	}

	if n.NameKept(context.Background(), s, epoch) {
		t.Error("NameKept reports a naming it did not make")
	}
	if got := kept(t); got != 1 {
		t.Fatalf("kept = %d, want the login still kept", got)
	}
}

// The comparison is made again under the store lock: another process may have
// stored a newer generation of the account since Adopt read what was stored,
// and the older login is not written over it.
func TestAdoptionDoesNotPutAnOlderLoginOverOneStoredMeanwhile(t *testing.T) {
	s := isolate(t)
	a := store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}
	if err := s.Add(a, login(t, "RT-a-2", epoch.Add(16*time.Hour))); err != nil {
		t.Fatal(err)
	}

	v, err := adoptInto(s, a, login(t, "RT-a-1", epoch.Add(8*time.Hour)))
	if err != nil || v != Owned {
		t.Fatalf("adoptInto = (%v, %v), want Owned", v, err)
	}
	creds, err := s.Credentials("uuid-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-a-2" {
		t.Fatalf("a stores %q, want the newer login stored meanwhile", got)
	}
}

// A kept login the oracle has already named -- its adoption failed -- is
// adopted again with no ask, however old its access token: whose it is does
// not need asking again.
func TestAKeptLoginAlreadyNamedIsAdoptedPastItsExpiry(t *testing.T) {
	s := isolate(t)
	a := store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}
	if err := s.Add(a, login(t, "RT-a-0", epoch.Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	keep(t, login(t, "RT-a-1", epoch.Add(-time.Minute)))
	n := Namer{
		Known: func(id string) (string, bool) { return "uuid-a", id == "refresh:RT-a-1" },
		Ask: func(context.Context, string) (string, error) {
			t.Error("the oracle was asked about a login it has named already")
			return "", nil
		},
		Rec: &logRecorder{},
	}

	if !n.NameKept(context.Background(), s, epoch) {
		t.Error("NameKept does not report the adoption")
	}
	creds, err := s.Credentials("uuid-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-a-1" {
		t.Fatalf("a stores %q, want the kept login adopted", got)
	}
	if got := kept(t); got != 0 {
		t.Fatalf("still kept: %d", got)
	}
}
