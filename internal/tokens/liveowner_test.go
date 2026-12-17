package tokens

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/cclink/cclinktest"
	"github.com/team-mintc/ccdaddy/internal/store"
)

func readLiveRecord(t *testing.T) record {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	var blob cclink.Blob
	if err := json.Unmarshal(b, &blob); err != nil {
		t.Fatal(err)
	}
	rec, ok := recordOf(blob)
	if !ok {
		t.Fatalf("the live credentials file is not an OAuth record: %s", b)
	}
	return rec
}

// THE REGRESSION. ccdad used to rotate the live login itself in the band
// (5m, 30m] before expiry. Since 2026-12-16 the token endpoint revokes the old
// access token on refresh, so a running Claude Code session 401'd before
// ccdad's write of the new pair landed, read the spent login back from the
// store, refreshed with it, and blanked the login (see AccessToken).
// The live login's grant is Claude Code's: wherever it sits in its life, the
// token endpoint is not called and the live file is not touched.
func TestTheLiveLoginIsNeverRefreshedByCcdad(t *testing.T) {
	for _, tc := range []struct {
		name  string
		left  time.Duration
		stale bool
	}{
		{"hours left", 6 * time.Hour, false},
		{"inside the band ccdad used to rotate in", 20 * time.Minute, false},
		{"inside Claude Code's own window", 4 * time.Minute, true},
		{"already expired", -time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			rec := oauthRecord("AT", "RT", time.Now().Add(tc.left), "")
			seed(t, "u-1", rec)
			writeLive(t, rec)

			src := sourceFor(t, refusingEndpoint(t))
			got, err := src.AccessToken(context.Background(), "u-1")
			switch {
			case tc.stale:
				if !errors.Is(err, ErrLiveTokenStale) {
					t.Fatalf("AccessToken() = (%q, %v), want ErrLiveTokenStale", got, err)
				}
			default:
				if err != nil || got != "AT" {
					t.Fatalf("AccessToken() = (%q, %v), want the live token and no error", got, err)
				}
			}
			if live := readLiveRecord(t); live.AccessToken != "AT" || live.RefreshToken != "RT" {
				t.Errorf("the live file was rewritten: %+v", live)
			}
		})
	}
}

// Claude Code refreshed the login ccdad last made live, and the daemon has not
// adopted the result yet: the live store holds a login nothing here matches,
// and the stored refresh token is the one Claude Code just spent. Spending it
// again is invalid_grant at best and a revocation of the newer grant at worst,
// so it is held until the newer login is adopted.
func TestALoginClaudeCodeRotatedIsNotSpentBeforeItIsAdopted(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("OLD-AT", "OLD-RT", time.Now().Add(2*time.Minute), ""))
	writeLive(t, oauthRecord("NEW-AT", "NEW-RT", time.Now().Add(8*time.Hour), ""))

	src := sourceFor(t, refusingEndpoint(t))
	got, err := src.AccessToken(context.Background(), "u-1")
	if !errors.Is(err, ErrLiveTokenStale) {
		t.Fatalf("AccessToken() = (%q, %v), want ErrLiveTokenStale and no request spent", got, err)
	}
	if rec := storedRecord(t, "u-1"); rec.RefreshToken != "OLD-RT" {
		t.Fatalf("the stored login changed to %q while it was held", rec.RefreshToken)
	}
}

// Which stored login a rotation was OF cannot be told locally: the refresh
// token is the only anchor and the rotation changed it. Claude Code can also
// rotate the FILE side of a split login through its keychain fallback, which
// is an account ccdad did not make live. So a login nobody has named holds
// every stored login past use, not a presumed one.
func TestAnUnnamedLoginHoldsEveryStaleStoredLogin(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
	seed(t, "u-2", oauthRecord("a2", "r2", time.Now().Add(7*time.Hour), ""))
	writeLive(t, oauthRecord("NEW-AT", "NEW-RT", time.Now().Add(8*time.Hour), ""))

	src := sourceFor(t, refusingEndpoint(t))
	if got, err := src.AccessToken(context.Background(), "u-1"); !errors.Is(err, ErrLiveTokenStale) {
		t.Fatalf("AccessToken(u-1) = (%q, %v), want ErrLiveTokenStale and no request spent", got, err)
	}
	// A stored token still in use spends nothing, and is still served.
	if got, err := src.AccessToken(context.Background(), "u-2"); err != nil || got != "a2" {
		t.Fatalf("AccessToken(u-2) = (%q, %v), want its good stored token", got, err)
	}
}

// A named login holds nothing: one a managed account's stored record matches
// is that account's, and one the identity oracle recorded as nobody's here is
// a user logged in as somebody else. Either way it is not a rotation of u-1,
// which is refreshed as it always was.
func TestANamedLoginHoldsNothing(t *testing.T) {
	for _, tc := range []string{"another account's stored login", "a login named as nobody's here"} {
		t.Run(tc, func(t *testing.T) {
			isolate(t)
			seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
			other := oauthRecord("AT-2", "RT-2", time.Now().Add(7*time.Hour), "")
			if tc == "another account's stored login" {
				seed(t, "u-2", other)
			} else {
				var live cclink.Blob
				if err := json.Unmarshal([]byte(`{"claudeAiOauth":`+string(other)+`}`), &live); err != nil {
					t.Fatal(err)
				}
				if err := store.WithSpentRecord(time.Second, func(r *store.SpentRecord) error {
					r.NameLogin(store.LoginHash(cclink.LoginIdentity(live)), "")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			writeLive(t, other)

			src := sourceFor(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tokenResponse("a2", "r2", 28800))
			})
			if got, err := src.AccessToken(context.Background(), "u-1"); err != nil || got != "a2" {
				t.Fatalf("AccessToken() = (%q, %v), want u-1 refreshed", got, err)
			}
		})
	}
}

// An older generation of an account is that account's by local evidence: the
// store recorded it as superseded when the newer one was stored. Claude Code
// may still hold it, which holds that account -- and nobody else, because the
// identity oracle cannot name a login whose access token is revoked, and
// waiting for it would hold every stale account for good.
func TestAnOlderGenerationHoldsOnlyItsOwnAccount(t *testing.T) {
	isolate(t)
	older := oauthRecord("A0", "R0", time.Now().Add(-2*time.Hour), "")
	seed(t, "u-1", older)
	seed(t, "u-1", oauthRecord("A1", "R1", time.Now().Add(-time.Hour), ""))
	seed(t, "u-2", oauthRecord("a2", "r2", time.Now().Add(-time.Hour), ""))
	writeLive(t, older)

	src := sourceFor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, tokenResponse("b2", "s2", 28800))
	})
	if got, err := src.AccessToken(context.Background(), "u-1"); !errors.Is(err, ErrLiveTokenStale) {
		t.Fatalf("AccessToken(u-1) = (%q, %v), want ErrLiveTokenStale", got, err)
	}
	if got, err := src.AccessToken(context.Background(), "u-2"); err != nil || got != "b2" {
		t.Fatalf("AccessToken(u-2) = (%q, %v), want u-2 refreshed", got, err)
	}
}

// The credentials file behind a keychain item is a store Claude Code falls
// back to. One that cannot be read may hold this account, so its liveness is
// unknown, exactly as for an unreadable lead store, and nothing is spent.
func TestAnUnreadableFileBehindTheItemSpendsNoRefreshToken(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
	item := oauthRecord("a2", "r2", time.Now().Add(time.Hour), "")
	seed(t, "u-2", item)
	cclinktest.Install(t, cclinktest.NewKeychain(`{"claudeAiOauth":`+string(item)+`}`))
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".credentials.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	src := sourceFor(t, refusingEndpoint(t))
	if got, err := src.AccessToken(context.Background(), "u-1"); !errors.Is(err, ErrLivenessUnknown) {
		t.Fatalf("AccessToken = (%q, %v), want ErrLivenessUnknown and no request spent", got, err)
	}
}

// keep has a `ccdad` command keep rec as a login it was about to write over
// while nobody could say whose it was (store.KeepLogin).
func keep(t *testing.T, rec json.RawMessage) (hash string) {
	t.Helper()
	var login cclink.Blob
	if err := json.Unmarshal([]byte(`{"claudeAiOauth":`+string(rec)+`}`), &login); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.KeepLogin(login, nil); err != nil {
		t.Fatal(err)
	}
	return store.LoginHash(cclink.LoginIdentity(login))
}

// A switch wrote over a login Claude Code had just refreshed, and nobody could
// say whose it was, so the command kept it. It is out of Claude Code's stores
// now, and still the only copy of some account's grant: the stored refresh
// token of that account is the one the refresh spent. It holds every stale
// stored login, as it did while it sat in a store -- and still once its access
// token has expired, for as long as it can be refreshed once and named
// (liveowner.Namer.NameKept), which is what lifts the hold. One that can never
// be named -- its one refresh ruled out, or no refresh token to refresh with --
// holds nothing, since nothing could ever lift the hold.
func TestAKeptLoginNobodyHasNamedHoldsEveryStaleStoredLogin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		left    time.Duration
		noRT    bool
		carried bool
		held    bool
	}{
		{"while the oracle can still name it", 7 * time.Hour, false, false, true},
		{"once its access token has expired, while it can be recovered", -time.Minute, false, false, true},
		{"once its access token has expired and its refresh is ruled out", -time.Minute, false, true, false},
		{"once its access token has expired with no refresh token", -time.Minute, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
			seed(t, "u-2", oauthRecord("a2", "r2", time.Now().Add(7*time.Hour), ""))
			writeLive(t, oauthRecord("a2", "r2", time.Now().Add(7*time.Hour), ""))
			rt := "KEPT-RT"
			if tc.noRT {
				rt = ""
			}
			k := keep(t, oauthRecord("KEPT-AT", rt, time.Now().Add(tc.left), ""))
			if tc.carried {
				if err := store.MarkKeptCarried(k); err != nil {
					t.Fatal(err)
				}
			}

			src := sourceFor(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.held {
					t.Error("the token endpoint was called while a kept login nobody has named held it")
				}
				_, _ = io.WriteString(w, tokenResponse("b1", "s1", 28800))
			})
			got, err := src.AccessToken(context.Background(), "u-1")
			switch {
			case tc.held && !errors.Is(err, ErrLiveTokenStale):
				t.Fatalf("AccessToken(u-1) = (%q, %v), want ErrLiveTokenStale and no request spent", got, err)
			case !tc.held && (err != nil || got != "b1"):
				t.Fatalf("AccessToken(u-1) = (%q, %v), want u-1 refreshed", got, err)
			}
		})
	}
}

// RefreshKept spends a kept login's refresh token and answers the login with
// the new pair, every other key as it was, and writes nothing anywhere: the
// caller keeps the pair before anything else.
func TestRefreshKeptAnswersTheLoginWithTheNewPairAndWritesNothing(t *testing.T) {
	isolate(t)
	var login cclink.Blob
	raw := `{"claudeAiOauth":` + string(oauthRecord("OLD-AT", "OLD-RT", time.Now().Add(-time.Hour), "")) +
		`,"organizationUuid":"org-1"}`
	if err := json.Unmarshal([]byte(raw), &login); err != nil {
		t.Fatal(err)
	}
	var sent string
	src := sourceFor(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		_, _ = io.WriteString(w, tokenResponse("NEW-AT", "NEW-RT", 28800))
	})

	got, err := src.RefreshKept(context.Background(), login)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, "OLD-RT") {
		t.Errorf("the refresh did not present the kept refresh token: %s", sent)
	}
	if id := cclink.LoginIdentity(got); id != "refresh:NEW-RT" {
		t.Errorf("the answer carries %q, want the new pair", id)
	}
	if at, ok := cclink.AccessToken(got); !ok || at != "NEW-AT" {
		t.Errorf("the answer's access token is %q, want the new one", at)
	}
	if string(got["organizationUuid"]) != `"org-1"` {
		t.Errorf("a key the refresh does not speak to was lost: %s", got["organizationUuid"])
	}
	if exp, ok := cclink.LoginExpiry(got); !ok || !exp.After(time.Now()) {
		t.Errorf("the answer expires at %v, want the new pair's expiry", exp)
	}
	if kept, err := store.KeptLogins(); err != nil || len(kept) != 0 {
		t.Errorf("RefreshKept wrote a kept login: %v %v", kept, err)
	}
}

// A refusal that names the refresh token dead is ErrRejected, and the caller
// drops the login on it: nothing can recover it.
func TestRefreshKeptReportsASpentRefreshTokenAsRejected(t *testing.T) {
	isolate(t)
	var login cclink.Blob
	if err := json.Unmarshal([]byte(`{"claudeAiOauth":`+
		string(oauthRecord("OLD-AT", "OLD-RT", time.Now().Add(-time.Hour), ""))+`}`), &login); err != nil {
		t.Fatal(err)
	}
	src := sourceFor(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	})
	if _, err := src.RefreshKept(context.Background(), login); !errors.Is(err, ErrRejected) {
		t.Fatalf("RefreshKept = %v, want ErrRejected", err)
	}
}

// A kept login a managed account stores now -- adopted since -- is settled,
// and holds nothing.
func TestAKeptLoginAnAccountStoresHoldsNothing(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
	kept := oauthRecord("KEPT-AT", "KEPT-RT", time.Now().Add(7*time.Hour), "")
	seed(t, "u-2", kept)
	writeLive(t, kept)
	keep(t, kept)

	src := sourceFor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, tokenResponse("b1", "s1", 28800))
	})
	if got, err := src.AccessToken(context.Background(), "u-1"); err != nil || got != "b1" {
		t.Fatalf("AccessToken(u-1) = (%q, %v), want u-1 refreshed", got, err)
	}
}
