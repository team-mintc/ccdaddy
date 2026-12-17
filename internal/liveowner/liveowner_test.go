package liveowner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/oauth"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/tokens"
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
	if _, _, err := store.KeepLogin(b, nil); err != nil {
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

// storesHolding is Claude Code's login stores holding login in the file, and
// no keychain item.
func storesHolding(login cclink.Blob) func() (cclink.LoginStores, error) {
	return func() (cclink.LoginStores, error) { return cclink.LoginStores{File: login}, nil }
}

// keepBy keeps b as a command does, with active the account ccdad had last
// made live.
func keepBy(t *testing.T, b cclink.Blob, active string) string {
	t.Helper()
	if _, _, err := store.KeepLogin(b, &store.KeptBy{Active: active}); err != nil {
		t.Fatal(err)
	}
	return store.LoginHash(cclink.LoginIdentity(b))
}

// keptFile is the path of a kept login's file, or of its marker with suffix
// ".refresh".
func keptFile(hash, suffix string) string {
	return filepath.Join(os.Getenv("CCDAD_HOME"), store.KeptLoginsDir, hash+suffix)
}

// setKeptAt dates a kept login's file.
func setKeptAt(t *testing.T, hash string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(keptFile(hash, ".json"), at, at); err != nil {
		t.Fatal(err)
	}
}

// keptHash is the hash of the login a recoveredMachine keeps.
var keptHash = store.LoginHash("refresh:RT-a-1")

// recoveredMachine is a switch from a to b that kept a's newest login, which
// nobody could name, and that login's access token has expired since: a
// stores the login that login's refresh spent, b is live and stores what
// Claude Code holds.
func recoveredMachine(t *testing.T) (*store.Store, cclink.Blob) {
	t.Helper()
	s := isolate(t)
	if err := s.Add(store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"},
		login(t, "RT-a-0", epoch.Add(-9*time.Hour))); err != nil {
		t.Fatal(err)
	}
	b := login(t, "RT-b-1", epoch.Add(6*time.Hour))
	if err := s.Add(store.Account{Provider: provider.Claude, UUID: "uuid-b", Email: "b@example.com"}, b); err != nil {
		t.Fatal(err)
	}
	if err := s.SetActive("uuid-b"); err != nil {
		t.Fatal(err)
	}
	keepBy(t, login(t, "RT-a-1", epoch.Add(-time.Minute)), "uuid-a")
	setKeptAt(t, keptHash, epoch.Add(-7*time.Hour))
	return s, b
}

// refreshTo is a token endpoint that mints rt's pair for the first refresh,
// counting them, and refuses any after.
func refreshTo(t *testing.T, rt string, calls *int) func(context.Context, cclink.Blob) (cclink.Blob, error) {
	t.Helper()
	return func(_ context.Context, old cclink.Blob) (cclink.Blob, error) {
		*calls++
		if *calls > 1 {
			t.Errorf("a kept login was refreshed %d times", *calls)
		}
		if got := cclink.LoginIdentity(old); got != "refresh:RT-a-1" {
			t.Errorf("refreshed %q, want the kept login", got)
		}
		return login(t, rt, epoch.Add(8*time.Hour)), nil
	}
}

// refusing is a token endpoint no test expects to reach.
func refusing(t *testing.T) func(context.Context, cclink.Blob) (cclink.Blob, error) {
	return func(context.Context, cclink.Blob) (cclink.Blob, error) {
		t.Error("a kept login was refreshed")
		return nil, fmt.Errorf("refused")
	}
}

// askSays is an oracle naming AT-<rt> as uuid's and nothing else.
func askSays(rt, uuid string) Resolver {
	return func(_ context.Context, token string) (string, error) {
		if token != "AT-"+rt {
			return "", fmt.Errorf("unauthorized")
		}
		return uuid, nil
	}
}

// noSessions is a machine with no Claude Code session older than any keep.
func noSessions(time.Time) (bool, error) { return false, nil }

func askDown(context.Context, string) (string, error) { return "", fmt.Errorf("unavailable") }

func keptNow(t *testing.T) []store.KeptLogin {
	t.Helper()
	k, err := store.KeptLogins()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// THE RECOVERY. A kept login whose access token expired before anything named
// it can no longer be asked about, and it may be a's only live grant: a's
// stored refresh token is the one its refresh spent. With nothing else
// holding it, it is refreshed ONCE, and the new pair is named and adopted
// as any kept login is.
func TestAnExpiredKeptLoginNothingHoldsIsRefreshedOnceNamedAndAdopted(t *testing.T) {
	s, b := recoveredMachine(t)
	calls := 0
	n := Namer{
		Ask:            askSays("RT-a-2", "uuid-a"),
		Rec:            &logRecorder{},
		Now:            func() time.Time { return epoch },
		Refresh:        refreshTo(t, "RT-a-2", &calls),
		Stores:         storesHolding(b),
		SessionsBefore: noSessions,
	}

	if !n.NameKept(context.Background(), s, epoch) {
		t.Error("NameKept does not report the adoption")
	}
	creds, err := s.Credentials("uuid-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-a-2" {
		t.Fatalf("a stores %q, want the refreshed kept login adopted", got)
	}
	if got := kept(t); got != 0 {
		t.Fatalf("still kept: %d", got)
	}
	n.NameKept(context.Background(), s, epoch)
	if calls != 1 {
		t.Fatalf("refreshed %d times, want once", calls)
	}
}

// The new pair is on disk before anything else is done with it -- before the
// profile endpoint is asked whose it is -- because the refresh spent the only
// other copy, and a process that dies before the naming must not lose it. A
// pass that cannot name it leaves it kept in its predecessor's place, named
// on a later pass with no second refresh.
func TestTheRefreshedPairIsKeptBeforeItIsNamed(t *testing.T) {
	s, b := recoveredMachine(t)
	calls, asked := 0, 0
	n := Namer{
		Ask: func(context.Context, string) (string, error) {
			asked++
			k := keptNow(t)
			if len(k) != 1 || cclink.LoginIdentity(k[0].Login) != "refresh:RT-a-2" {
				t.Errorf("the profile endpoint was asked before the refreshed pair was kept: %v", k)
			}
			return "", fmt.Errorf("unavailable")
		},
		Rec:            &logRecorder{},
		Now:            func() time.Time { return epoch },
		Refresh:        refreshTo(t, "RT-a-2", &calls),
		Stores:         storesHolding(b),
		SessionsBefore: noSessions,
	}

	n.NameKept(context.Background(), s, epoch)

	left := keptNow(t)
	if asked != 1 || len(left) != 1 || cclink.LoginIdentity(left[0].Login) != "refresh:RT-a-2" {
		t.Fatalf("asked %d times, kept %v; want one ask and the refreshed pair alone in its predecessor's place",
			asked, left)
	}
	if left[0].By == nil || left[0].By.Active != "uuid-a" || left[0].By.Minted != 1 {
		t.Errorf("the refreshed pair is kept as %+v, want its predecessor's origin and minted once", left[0].By)
	}

	n.Ask = askSays("RT-a-2", "uuid-a")
	n.NameKept(context.Background(), s, epoch)
	creds, err := s.Credentials("uuid-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-a-2" || calls != 1 {
		t.Fatalf("a stores %q after %d refreshes, want the kept pair adopted after one", got, calls)
	}
}

// A token response may leave the refresh token as it was. The pair is then
// the same login with a new access token, kept in place of the old one --
// never dropped with it.
func TestARefreshThatKeepsTheRefreshTokenKeepsThePairInPlace(t *testing.T) {
	s, b := recoveredMachine(t)
	n := Namer{
		Ask: askDown,
		Rec: &logRecorder{},
		Now: func() time.Time { return epoch },
		Refresh: func(context.Context, cclink.Blob) (cclink.Blob, error) {
			return login(t, "RT-a-1", epoch.Add(8*time.Hour)), nil
		},
		Stores:         storesHolding(b),
		SessionsBefore: noSessions,
	}

	n.NameKept(context.Background(), s, epoch)

	left := keptNow(t)
	if len(left) != 1 || left[0].Hash != keptHash || !left[0].Nameable(epoch) {
		t.Fatalf("kept %v, want the login kept in place with its new access token", left)
	}
	if left[0].Recovery != store.RecoveryNone {
		t.Errorf("the pair kept in place carries its predecessor's claim: %v", left[0].Recovery)
	}
}

// A kept login is refreshed only while nothing else can be holding it or the
// generation after it: Claude Code holding it again, Claude Code holding a
// login nobody has named -- which may be its next generation, minted by a
// session that still had it -- stores that cannot be read, or, with a
// keychain item, a Claude Code session that started before it was kept, which
// may hold it in a home this process does not read or may have refreshed it
// already.
func TestAnExpiredKeptLoginIsNotRefreshedWhileSomethingMayHoldIt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stores   func(b cclink.Blob, t *testing.T) func() (cclink.LoginStores, error)
		sessions func(time.Time) (bool, error)
	}{
		{"Claude Code holds it again", func(_ cclink.Blob, t *testing.T) func() (cclink.LoginStores, error) {
			return storesHolding(login(t, "RT-a-1", epoch.Add(-time.Minute)))
		}, nil},
		{"Claude Code holds a login nobody has named", func(_ cclink.Blob, t *testing.T) func() (cclink.LoginStores, error) {
			return storesHolding(login(t, "RT-x-1", epoch.Add(8*time.Hour)))
		}, nil},
		{"the credentials file cannot be read", func(b cclink.Blob, _ *testing.T) func() (cclink.LoginStores, error) {
			return func() (cclink.LoginStores, error) {
				return cclink.LoginStores{Item: b, HasItem: true, FileErr: fmt.Errorf("permission denied")}, nil
			}
		}, nil},
		{"the stores cannot be read", func(cclink.Blob, *testing.T) func() (cclink.LoginStores, error) {
			return func() (cclink.LoginStores, error) { return cclink.LoginStores{}, fmt.Errorf("locked") }
		}, nil},
		{"a session older than the keep may hold it", func(b cclink.Blob, _ *testing.T) func() (cclink.LoginStores, error) {
			return func() (cclink.LoginStores, error) { return cclink.LoginStores{Item: b, HasItem: true, File: b}, nil }
		}, func(at time.Time) (bool, error) {
			if !at.Equal(epoch.Add(-7*time.Hour + time.Minute)) {
				return false, fmt.Errorf("asked about sessions before %v, not when the login was kept", at)
			}
			return true, nil
		}},
		{"which sessions run cannot be told", func(b cclink.Blob, _ *testing.T) func() (cclink.LoginStores, error) {
			return func() (cclink.LoginStores, error) { return cclink.LoginStores{Item: b, HasItem: true, File: b}, nil }
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := recoveredMachine(t)
			sessions := tc.sessions
			if sessions == nil && tc.name != "which sessions run cannot be told" {
				sessions = noSessions
			}
			n := Namer{
				Ask:            askDown,
				Rec:            &logRecorder{},
				Now:            func() time.Time { return epoch },
				Refresh:        refusing(t),
				Stores:         tc.stores(b, t),
				SessionsBefore: sessions,
			}

			n.NameKept(context.Background(), s, epoch)

			if got := kept(t); got != 1 {
				t.Fatalf("kept = %d, want the login still kept", got)
			}
		})
	}
}

// With a keychain item and no Claude Code session older than the keep still
// running, nothing ccdad cannot see can hold the login, and it is refreshed.
func TestAnExpiredKeptLoginIsRefreshedOnceNoSessionOlderThanTheKeepRuns(t *testing.T) {
	s, b := recoveredMachine(t)
	calls := 0
	n := Namer{
		Ask:            askSays("RT-a-2", "uuid-a"),
		Rec:            &logRecorder{},
		Now:            func() time.Time { return epoch },
		Refresh:        refreshTo(t, "RT-a-2", &calls),
		Stores:         func() (cclink.LoginStores, error) { return cclink.LoginStores{Item: b, HasItem: true, File: b}, nil },
		SessionsBefore: func(time.Time) (bool, error) { return false, nil },
	}

	n.NameKept(context.Background(), s, epoch)

	if calls != 1 || kept(t) != 0 {
		t.Fatalf("refreshed %d times with %d still kept, want it refreshed and adopted", calls, kept(t))
	}
}

// Another kept login, unnamed, may be this one's next generation unless it
// was provably issued before it -- and when it was KEPT says nothing about
// that: one switch keeps the newer login in the keychain item before the
// older one in the file behind it. The newer one is named, or recovered,
// first.
func TestAnExpiredKeptLoginWaitsForANewerOneStillUnnamed(t *testing.T) {
	s, b := recoveredMachine(t)
	newer := keepBy(t, login(t, "RT-a-2", epoch.Add(7*time.Hour)), "uuid-a")
	setKeptAt(t, newer, epoch.Add(-8*time.Hour)) // kept BEFORE the older login
	n := Namer{
		Ask:            askDown,
		Rec:            &logRecorder{},
		Now:            func() time.Time { return epoch },
		Refresh:        refusing(t),
		Stores:         storesHolding(b),
		SessionsBefore: noSessions,
	}

	n.NameKept(context.Background(), s, epoch)

	if got := kept(t); got != 2 {
		t.Fatalf("kept = %d, want both still kept", got)
	}
}

// statusErr is the token endpoint answering status, as tokens classifies it.
func statusErr(status int) error {
	return fmt.Errorf("%w: %w", tokens.ErrUnavailable, &oauth.TokenError{Kind: oauth.TokenErrorStatus, Status: status})
}

// How a refresh that minted nothing is settled. Refused as spent: nothing can
// recover it, it is never refreshed again, and every other kept login that
// may be its ancestor is ruled out with it. Never sent, or refused before
// anything rotates -- 429, 503, another client error, a refused scope set:
// nothing was spent, and the next pass tries again. A server error, which may
// come after the endpoint rotated or from a proxy after forwarding, or a
// request sent and unanswered: the refresh token may be spent, and it is
// never presented again.
func TestAKeptLoginsFailedRefreshIsRetriedOnlyWhenNothingWasSpent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		calls    int
		recovery store.Recovery
	}{
		{"spent", fmt.Errorf("%w: %w", tokens.ErrRejected, &oauth.TokenError{Kind: oauth.TokenErrorInvalidCode, Status: 400}),
			1, store.RecoveryRejected},
		{"unavailable", statusErr(503), 2, store.RecoveryNone},
		{"rate limited", statusErr(429), 2, store.RecoveryNone},
		{"a client error that is not a dead grant", statusErr(400), 2, store.RecoveryNone},
		{"a refused scope set", fmt.Errorf("%w: %w", tokens.ErrUnavailable,
			&oauth.TokenError{Kind: oauth.TokenErrorInvalidScope, Status: 400}), 2, store.RecoveryNone},
		{"a server error", statusErr(500), 1, store.RecoveryStarted},
		{"a bad gateway", statusErr(502), 1, store.RecoveryStarted},
		{"a gateway timeout", statusErr(504), 1, store.RecoveryStarted},
		{"never sent", fmt.Errorf("%w: %w", tokens.ErrUnavailable, &oauth.TokenError{Kind: oauth.TokenErrorTransport, Unsent: true}),
			2, store.RecoveryNone},
		{"sent and unanswered", fmt.Errorf("%w: %w", tokens.ErrUnavailable, &oauth.TokenError{Kind: oauth.TokenErrorTransport}),
			1, store.RecoveryStarted},
		{"cancelled", context.Canceled, 1, store.RecoveryStarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := recoveredMachine(t)
			other := keepBy(t, login(t, "RT-c-1", epoch.Add(-2*time.Hour)), "uuid-a")
			calls := 0
			n := Namer{
				Ask: askDown,
				Rec: &logRecorder{},
				Now: func() time.Time { return epoch },
				Refresh: func(_ context.Context, old cclink.Blob) (cclink.Blob, error) {
					if cclink.LoginIdentity(old) == "refresh:RT-a-1" {
						calls++
						return nil, tc.err
					}
					return nil, fmt.Errorf("%w: %w", tokens.ErrUnavailable, &oauth.TokenError{Kind: oauth.TokenErrorStatus, Status: 503})
				},
				Stores:         storesHolding(b),
				SessionsBefore: noSessions,
			}

			n.NameKept(context.Background(), s, epoch)
			n.NameKept(context.Background(), s, epoch)

			if calls != tc.calls {
				t.Fatalf("refreshed %d times over two passes, want %d", calls, tc.calls)
			}
			for _, k := range keptNow(t) {
				switch k.Hash {
				case keptHash:
					if k.Recovery != tc.recovery {
						t.Errorf("the login reads as %v, want %v", k.Recovery, tc.recovery)
					}
				case other:
					if carried := k.Recovery == store.RecoveryCarried; carried != (tc.recovery == store.RecoveryRejected) {
						t.Errorf("the other kept login reads as %v", k.Recovery)
					}
				}
			}
			if got := kept(t); got != 2 {
				t.Errorf("kept = %d, want both still kept", got)
			}
		})
	}
}

// The one refresh is claimed before it is made, against the login as it is
// on disk then rather than as the pass listed it. Another process claiming it
// in between, or finishing it -- refreshing, keeping the pair and dropping
// both files -- leaves nothing for this pass to refresh: the refresh token it
// listed is spent.
func TestAKeptLoginsRefreshIsClaimedOnceAgainstWhatIsOnDisk(t *testing.T) {
	for _, tc := range []struct {
		name     string
		meantime func(t *testing.T)
	}{
		{"claimed by another process", func(t *testing.T) {
			if claimed, err := store.ClaimKeptRefresh(keptHash); err != nil || !claimed {
				t.Fatalf("ClaimKeptRefresh = (%v, %v)", claimed, err)
			}
		}},
		{"finished by another process", func(t *testing.T) {
			if err := store.DropKeptLogin(keptHash); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b := recoveredMachine(t)
			n := Namer{
				Ask:     askDown,
				Rec:     &logRecorder{},
				Now:     func() time.Time { return epoch },
				Refresh: refusing(t),
				// Read after the pass listed the kept logins and before it
				// claims: where another process lands.
				Stores: func() (cclink.LoginStores, error) {
					tc.meantime(t)
					return storesHolding(b)()
				},
				SessionsBefore: noSessions,
			}

			n.NameKept(context.Background(), s, epoch)

			if _, err := os.Stat(keptFile(keptHash, ".json")); err == nil {
				if _, err := os.Stat(keptFile(keptHash, ".refresh")); err != nil {
					t.Errorf("the other process's claim is gone: %v", err)
				}
			} else if _, err := os.Stat(keptFile(keptHash, ".refresh")); err == nil {
				t.Error("a claim was left on a login another process finished")
			}
		})
	}
}

// A refresh claimed a moment ago is in flight, and its kept login holds as a
// pending one does: the pair it is minting is on no disk yet. One claimed
// long ago is a claim a process died holding, and holds nothing.
func TestAClaimedRefreshHoldsOnlyWhileItIsInFlight(t *testing.T) {
	recoveredMachine(t)
	if claimed, err := store.ClaimKeptRefresh(keptHash); err != nil || !claimed {
		t.Fatalf("ClaimKeptRefresh = (%v, %v)", claimed, err)
	}
	k := keptNow(t)[0]
	if k.Recovery != store.RecoveryStarted {
		t.Fatalf("a claimed refresh reads as %v", k.Recovery)
	}
	if !k.Pending(k.MarkedAt.Add(time.Minute)) {
		t.Error("a refresh claimed a minute ago holds nothing")
	}
	if k.Pending(k.MarkedAt.Add(store.KeptRefreshInFlight)) {
		t.Error("a claim a process died holding still holds")
	}
}

// A pass that died after keeping the refreshed pair and before dropping its
// predecessor left the predecessor marked with where the pair went: the next
// pass drops it, and refreshes nothing.
func TestAPredecessorWhosePairWasKeptIsDropped(t *testing.T) {
	s, b := recoveredMachine(t)
	k := keptNow(t)
	if _, _, err := store.KeepLogin(login(t, "RT-a-2", epoch.Add(8*time.Hour)), k[0].By); err != nil {
		t.Fatal(err)
	}
	next := store.LoginHash("refresh:RT-a-2")
	if err := os.WriteFile(keptFile(keptHash, ".refresh"), []byte("refreshed "+next), 0o600); err != nil {
		t.Fatal(err)
	}
	n := Namer{
		Ask:            askDown,
		Rec:            &logRecorder{},
		Now:            func() time.Time { return epoch },
		Refresh:        refusing(t),
		Stores:         storesHolding(b),
		SessionsBefore: noSessions,
	}

	n.NameKept(context.Background(), s, epoch)

	left := keptNow(t)
	if len(left) != 1 || left[0].Hash != next {
		t.Fatalf("kept %v, want the refreshed pair alone", left)
	}
	if _, err := os.Stat(keptFile(keptHash, ".refresh")); !os.IsNotExist(err) {
		t.Errorf("the predecessor's marker is left: %v", err)
	}
}

// A login named since one was kept may be its next generation -- minted by a
// Claude Code session that read it from a store before the switch wrote over
// it -- and then the kept login's refresh
// token is spent. Whose account the naming says is no evidence: whose the
// kept login is, is what nobody could say. When is: nothing refreshes a login
// before its five-minute window opens, so a naming before then leaves it
// alone, and so does one of a login issued before then; any other rules its
// refresh out. A pair ccdad minted itself was
// never in a store or a session, and nothing carries it on.
func TestANamingRulesOutTheRefreshOfAKeptLoginItMayCarryOn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expires time.Duration
		minted  int
		uuid    string
		named   time.Duration
		carried bool
	}{
		{"inside its window, as the account live since", 4 * time.Minute, 0, "uuid-b", 8 * time.Hour, true},
		{"inside its window, as nobody here", 4 * time.Minute, 0, "", 8 * time.Hour, true},
		{"past its expiry", -time.Hour, 0, "uuid-b", 8 * time.Hour, true},
		{"before its window opens", time.Hour, 0, "uuid-a", 8 * time.Hour, false},
		{"a login issued before its window, named again", 4 * time.Minute, 0, "", -time.Hour, false},
		{"a pair ccdad minted", -time.Hour, 1, "uuid-a", 8 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := isolate(t)
			for _, u := range []string{"uuid-a", "uuid-b"} {
				if err := s.Add(store.Account{Provider: provider.Claude, UUID: u, Email: u + "@example.com"},
					login(t, "RT-"+u, epoch.Add(-time.Hour))); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := store.KeepLogin(login(t, "RT-k", epoch.Add(tc.expires)),
				&store.KeptBy{Active: "uuid-a", Minted: tc.minted}); err != nil {
				t.Fatal(err)
			}
			n := Namer{
				Known: func(id string) (string, bool) { return tc.uuid, id == "refresh:RT-new" },
				Rec:   &logRecorder{},
				Now:   func() time.Time { return epoch },
			}

			n.Name(context.Background(), s, login(t, "RT-new", epoch.Add(tc.named)))

			k := keptNow(t)
			if len(k) != 1 {
				t.Fatalf("kept %v", k)
			}
			if got := k[0].Recovery == store.RecoveryCarried; got != tc.carried {
				t.Fatalf("carried = %v, want %v", got, tc.carried)
			}
		})
	}
}

// A pair ccdad minted is refreshed again when its own access token runs out
// unnamed -- nothing else holds it -- but only so often: an endpoint that will
// never name it would otherwise have it refreshed, and hold stale stored
// logins, for good.
func TestAMintedPairIsRecoveredOnlySoOften(t *testing.T) {
	isolate(t)
	b := login(t, "RT-m", epoch.Add(-time.Minute))
	for minted, want := range map[int]bool{1: true, 2: true, 3: false} {
		if _, _, err := store.KeepLogin(b, &store.KeptBy{Minted: minted}); err != nil {
			t.Fatal(err)
		}
		k := keptNow(t)[0]
		if got := k.Recoverable(epoch); got != want {
			t.Errorf("minted %d times: recoverable = %v, want %v", minted, got, want)
		}
		if err := store.DropKeptLogin(k.Hash); err != nil {
			t.Fatal(err)
		}
	}
}

// Another command may keep a login after this pass listed the kept logins and
// before it reads Claude Code's stores -- a login that may be this one's next
// generation, gone from the stores by the time they are read. The kept
// logins are read again after the stores, so it is seen in one or the other.
func TestAKeptLoginWaitsForOneAnotherCommandKeptMeanwhile(t *testing.T) {
	s, b := recoveredMachine(t)
	n := Namer{
		Ask:     askDown,
		Rec:     &logRecorder{},
		Now:     func() time.Time { return epoch },
		Refresh: refusing(t),
		Stores: func() (cclink.LoginStores, error) {
			keepBy(t, login(t, "RT-a-2", epoch.Add(7*time.Hour)), "uuid-b")
			return storesHolding(b)()
		},
		SessionsBefore: noSessions,
	}

	n.NameKept(context.Background(), s, epoch)

	if got := kept(t); got != 2 {
		t.Fatalf("kept = %d, want both still kept", got)
	}
}

// A kept login the record names -- its adoption failed -- whose retry the
// pace holds back is neither asked about nor refreshed: its access token has
// expired, so an ask would only spend the oracle's interval, and a login the
// oracle has named is no recovery's to refresh.
func TestAHeldRetryOfAnExpiredKeptLoginSpendsNoAsk(t *testing.T) {
	s := isolate(t)
	a := store.Account{Provider: provider.Claude, UUID: "uuid-a", Email: "a@example.com"}
	stored := login(t, "RT-a-0", epoch.Add(-2*time.Hour))
	if err := s.Add(a, stored); err != nil {
		t.Fatal(err)
	}
	newer := login(t, "RT-a-1", epoch.Add(-time.Minute))
	keep(t, newer)
	if err := store.WithSpentRecord(time.Second, func(st *store.SpentRecord) error {
		Unstored(a, newer, stored).ApplyTo(st)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pace := Pace{}
	pace.Take(epoch) // the retry was spent a moment ago
	n := Namer{
		Known: func(id string) (string, bool) { return pace.Known(store.LoadOracleRecord(), id, epoch) },
		Ask: func(context.Context, string) (string, error) {
			t.Error("the oracle was asked with an expired access token")
			return "", fmt.Errorf("unauthorized")
		},
		Rec:            &logRecorder{},
		Now:            func() time.Time { return epoch },
		Refresh:        refusing(t),
		Stores:         func() (cclink.LoginStores, error) { return cclink.LoginStores{}, nil },
		SessionsBefore: noSessions,
	}

	if n.NameKept(context.Background(), s, epoch) {
		t.Error("NameKept reports an adoption the pace held back")
	}
	if got := kept(t); got != 1 {
		t.Fatalf("kept: %d, want the login left for the retry", got)
	}
}
