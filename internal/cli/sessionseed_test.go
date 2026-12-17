package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/cclink/cclinktest"
	"github.com/team-mintc/ccdaddy/internal/ccpath"
	"github.com/team-mintc/ccdaddy/internal/oauth"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/tokens"
)

// loginExpiring is a stored login whose access token expires at, which is
// what decides whether presenting it means refreshing it.
func loginExpiring(refresh string, at time.Time) cclink.Blob {
	return cclink.Blob{"claudeAiOauth": json.RawMessage(fmt.Sprintf(
		`{"accessToken":"AT-%s","refreshToken":"%s","expiresAt":%d,"scopes":["user:inference","user:profile"]}`,
		refresh, refresh, at.UnixMilli()))}
}

func seedAccountLogin(t *testing.T, uuid, email string, login cclink.Blob) {
	t.Helper()
	s, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(store.Account{Provider: provider.Claude, SubscriptionStatus: "active", UUID: uuid, Email: email}, login); err != nil {
		t.Fatal(err)
	}
}

// stubTokenEndpoint points every token source a command builds at h, and
// counts the refreshes it is asked for.
func stubTokenEndpoint(t *testing.T, h http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	saved := newTokenSource
	t.Cleanup(func() { newTokenSource = saved })
	newTokenSource = func() *tokens.Source {
		src := tokens.New()
		src.Client = &oauth.Client{HTTP: srv.Client(), TokenEndpoint: srv.URL}
		return src
	}
	return &calls
}

func refusedTokenEndpoint(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "no refresh was expected", http.StatusTeapot)
}

// sessionHolds is whether a ccdad session holds uuid's grant, asked the way
// the token source asks.
func sessionHolds(t *testing.T, uuid string) bool {
	t.Helper()
	var held bool
	if err := store.WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		var err error
		held, err = store.SessionHoldsGrant(ctx, uuid, "")
		return err
	}); err != nil {
		t.Error(err)
	}
	return held
}

// seededRefresh is the refresh token the session's credentials file holds.
func seededRefresh(t *testing.T, spec launchSpec) string {
	t.Helper()
	home, _ := envOf(spec.Env, "CLAUDE_SECURESTORAGE_CONFIG_DIR")
	if home == "" {
		home, _ = envOf(spec.Env, "CLAUDE_CONFIG_DIR")
	}
	raw, err := os.ReadFile(filepath.Join(home, ccpath.CredentialsFile))
	if err != nil {
		t.Errorf("reading the session credentials: %v", err)
		return ""
	}
	var blob cclink.Blob
	if err := json.Unmarshal(raw, &blob); err != nil {
		t.Errorf("the session credentials are not a blob: %v", err)
	}
	return cclink.LoginIdentity(blob)
}

// Claude Code refreshed a login nobody has named yet -- it may be chip's, and
// chip's stored refresh token the one that refresh spent. A session seeded
// with chip's stale stored login would refresh it on its first request: the
// second spend of that refresh token, which can revoke the newer grant. ccdad
// refuses to refresh it for the same reason (tokens.claudeCodeMayHold), and a
// session is held to the same rule, in either mode.
func TestRunDoesNotSeedAStaleStoredLoginWhileClaudeCodeHoldsAnUnnamedLogin(t *testing.T) {
	for _, mode := range [][]string{{"run"}, {"run", "--full-profile"}} {
		t.Run(strings.Join(mode, " "), func(t *testing.T) {
			isolate(t)
			suppressAutoStart(t)
			seedAccountLogin(t, "uuid-chip", "chip@example.com", loginExpiring("RT-uuid-chip", time.Now().Add(-time.Hour)))
			writeLiveFile(t, liveLoginJSON("RT-nobody-named-this", ""))
			calls := stubTokenEndpoint(t, refusedTokenEndpoint)
			stub := stubClaude(t, ExitOK)

			code, _, stderr, top := runRoot(t, append(mode, "chip@example.com")...)
			if code != ExitBlocked || stub.started {
				t.Fatalf("exit = %d, started = %v; want %d and no session:\n%s%s", code, stub.started, ExitBlocked, top, stderr)
			}
			if n := calls.Load(); n != 0 {
				t.Fatalf("the token endpoint was asked %d times; nothing may be spent", n)
			}
			if !strings.Contains(top+stderr, "not running chip@example.com") {
				t.Fatalf("the refusal does not say what it refused:\n%s%s", top, stderr)
			}
		})
	}
}

// The same, for a login a switch kept before writing over it because nobody
// could say whose it was (store.KeepLogin): out of Claude Code's stores, and
// still possibly the only copy of chip's grant.
func TestRunDoesNotSeedAStaleStoredLoginWhileAKeptLoginIsUnnamed(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccountLogin(t, "uuid-chip", "chip@example.com", loginExpiring("RT-uuid-chip", time.Now().Add(-time.Hour)))
	if _, _, err := store.KeepLogin(loginExpiring("RT-kept", time.Now().Add(7*time.Hour)), nil); err != nil {
		t.Fatal(err)
	}
	calls := stubTokenEndpoint(t, refusedTokenEndpoint)
	stub := stubClaude(t, ExitOK)

	code, _, stderr, top := runRoot(t, "run", "chip@example.com")
	if code != ExitBlocked || stub.started || calls.Load() != 0 {
		t.Fatalf("exit = %d, started = %v, refreshes = %d; want %d, no session, nothing spent:\n%s%s",
			code, stub.started, calls.Load(), ExitBlocked, top, stderr)
	}
}

// With nothing holding chip's grant, a stale stored login is refreshed by
// ccdad -- said and stored, like every refresh ccdad performs -- and the
// session starts with the new pair rather than spending the old one itself.
func TestRunRefreshesAStaleStoredLoginBeforeSeedingIt(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccountLogin(t, "uuid-chip", "chip@example.com", loginExpiring("RT-uuid-chip", time.Now().Add(-time.Hour)))
	stubTokenEndpoint(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"access_token":"AT-new","refresh_token":"RT-new","expires_in":28800,"scope":"user:inference user:profile"}`)
	})
	var seeded string
	stubClaudeDuring(t, ExitOK, func(spec launchSpec) { seeded = seededRefresh(t, spec) })

	code, _, stderr, top := runRoot(t, "run", "chip@example.com")
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d:\n%s%s", code, ExitOK, top, stderr)
	}
	if seeded != "refresh:RT-new" {
		t.Fatalf("the session was seeded with %q, want the pair ccdad refreshed to", seeded)
	}
	if got := storedRefreshOf(t, "uuid-chip"); got != "refresh:RT-new" {
		t.Fatalf("chip stores %q, want the refreshed pair", got)
	}
	if !strings.Contains(stderr, "refreshed the grant for uuid-chip") {
		t.Fatalf("the refresh ccdad made was not said:\n%s", stderr)
	}
}

// For as long as the session runs, in either mode, ccdad's token source sees
// that the grant is the session's (store.SessionHoldsGrant), and the hold
// lasts until the session's grant has been carried back into the store --
// a refresh of the stored copy before that would spend the generation the
// session may already have rotated past.
func TestRunHoldsTheGrantUntilTheSessionIsCarriedBack(t *testing.T) {
	for _, mode := range [][]string{{"run"}, {"run", "--full-profile"}} {
		t.Run(strings.Join(mode, " "), func(t *testing.T) {
			isolate(t)
			suppressAutoStart(t)
			seedAccount(t, "u-1", "a@example.com")
			var during, started bool
			stubClaudeDuring(t, ExitOK, func(spec launchSpec) {
				started = true
				during = sessionHolds(t, "u-1")
				// The session rotates its grant, so the carry-back below
				// has something to write.
				home, _ := envOf(spec.Env, "CLAUDE_SECURESTORAGE_CONFIG_DIR")
				if home == "" {
					home, _ = envOf(spec.Env, "CLAUDE_CONFIG_DIR")
				}
				if err := os.WriteFile(filepath.Join(home, ccpath.CredentialsFile),
					[]byte(liveLoginJSON("RT-u-1-rotated", "")), 0o600); err != nil {
					t.Error(err)
				}
			})
			// adoptBack reads the session's keychain item first, so this is
			// the carry-back, caught as it starts.
			heldAtCarryBack := false
			saved := sessionKeychainRead
			t.Cleanup(func() { sessionKeychainRead = saved })
			sessionKeychainRead = func(cclink.KeychainItem) (string, bool, error) {
				// A profile is also read before it is seeded, under the
				// grant lock; only the read after the session counts.
				if started {
					heldAtCarryBack = sessionHolds(t, "u-1")
				}
				return "", false, cclink.ErrKeychainUnsupported
			}

			if code, _, stderr, top := runRoot(t, append(mode, "a@example.com")...); code != ExitOK {
				t.Fatalf("exit = %d:\n%s%s", code, top, stderr)
			}
			if !during {
				t.Fatal("the token source could not see the session holding the grant")
			}
			if !heldAtCarryBack {
				t.Fatal("the hold was let go before the session's grant was carried back")
			}
			if sessionHolds(t, "u-1") {
				t.Fatal("the hold outlived the session")
			}
			if got := storedRefreshOf(t, "u-1"); got != "refresh:RT-u-1-rotated" {
				t.Fatalf("u-1 stores %q, want the session's rotation carried back", got)
			}
		})
	}
}

// A probe seeds a stored login into a session of its own, and the Claude Code
// it runs refreshes it: the same rule as `ccdad run`, forced or not.
func TestAProbeDoesNotSeedAStaleStoredLoginWhileClaudeCodeHoldsAnUnnamedLogin(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	freezeClock(t, probeNow)
	seedAccountLogin(t, "uuid-chip", "chip@example.com", loginExpiring("RT-uuid-chip", time.Now().Add(-time.Hour)))
	writeLiveFile(t, liveLoginJSON("RT-nobody-named-this", ""))
	calls := stubTokenEndpoint(t, refusedTokenEndpoint)
	stub := stubClaude(t, ExitOK)

	code, _, stderr, top := runRoot(t, "probe", "--uuid", "uuid-chip", "--force")
	if stub.started || calls.Load() != 0 {
		t.Fatalf("exit = %d, started = %v, refreshes = %d; want no probe and nothing spent:\n%s%s",
			code, stub.started, calls.Load(), top, stderr)
	}
}

// A probe holds the grant for as long as its Claude Code runs, as a `ccdad
// run` session does.
func TestAProbeHoldsTheGrantWhileItRuns(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	freezeClock(t, probeNow)
	seedAccount(t, "u-1", "a@example.com")
	var during bool
	stubClaudeDuring(t, ExitOK, func(launchSpec) { during = sessionHolds(t, "u-1") })

	if code, _, stderr, top := runRoot(t, "probe", "--uuid", "u-1", "--force"); code != ExitOK {
		t.Fatalf("exit = %d:\n%s%s", code, top, stderr)
	}
	if !during {
		t.Fatal("the token source could not see the probe holding the grant")
	}
	if sessionHolds(t, "u-1") {
		t.Fatal("the hold outlived the probe")
	}
}

// The login Claude Code is using now is not copied into a session, however
// good it is: the two would spend one refresh token, and whichever refreshes
// first logs the other out.
func TestRunDoesNotSeedTheLoginClaudeCodeIsUsing(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccount(t, "u-1", "a@example.com")
	writeLiveFile(t, liveLoginJSON("RT-u-1", ""))
	stub := stubClaude(t, ExitOK)

	code, _, stderr, top := runRoot(t, "run", "a@example.com")
	if code != ExitBlocked || stub.started {
		t.Fatalf("exit = %d, started = %v; want %d and no session:\n%s%s", code, stub.started, ExitBlocked, top, stderr)
	}
}

// A session in a home of its own already holds the grant: a second home
// would spend the same refresh token. Two --full-profile sessions share one
// home, and Claude Code's refresh lock in it, so they may run together.
func TestASecondSessionInAnotherHomeIsRefused(t *testing.T) {
	for _, tc := range []struct {
		first, second []string
		ok            bool
	}{
		{[]string{"run"}, []string{"run"}, false},
		{[]string{"run"}, []string{"run", "--full-profile"}, false},
		{[]string{"run", "--full-profile"}, []string{"run"}, false},
		{[]string{"run", "--full-profile"}, []string{"run", "--full-profile"}, true},
	} {
		t.Run(strings.Join(tc.first, " ")+" then "+strings.Join(tc.second, " "), func(t *testing.T) {
			isolate(t)
			suppressAutoStart(t)
			seedAccount(t, "u-1", "a@example.com")
			var code ExitCode
			var out string
			nested := false
			stubClaudeDuring(t, ExitOK, func(launchSpec) {
				if nested {
					return
				}
				nested = true
				var stderr, top string
				code, _, stderr, top = runRoot(t, append(tc.second, "a@example.com")...)
				out = top + stderr
			})
			if c, _, stderr, top := runRoot(t, append(tc.first, "a@example.com")...); c != ExitOK {
				t.Fatalf("the first session: exit = %d:\n%s%s", c, top, stderr)
			}
			switch {
			case tc.ok && code != ExitOK:
				t.Fatalf("the second session sharing the profile was refused (exit %d):\n%s", code, out)
			case !tc.ok && code != ExitBlocked:
				t.Fatalf("the second session in another home: exit = %d, want %d:\n%s", code, ExitBlocked, out)
			}
		})
	}
}

// A profile's keychain item outlives the session that wrote it, and Claude
// Code reads it before the credentials file. The next session's login is
// decided after carrying the item's login back -- a newer one is stored, an
// older one is a revoked generation -- and the item is cleared, so the file
// ccdad seeds is what the session reads.
func TestRunFullProfileReclaimsTheProfilesKeychainItemBeforeSeeding(t *testing.T) {
	for _, tc := range []struct {
		name, item, want string
	}{
		{"an item newer than the store", "RT-u-1-newer", "refresh:RT-u-1-newer"},
		{"an item older than the store", "RT-u-1-older", "refresh:RT-u-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			suppressAutoStart(t)
			now := time.Now()
			seedAccountLogin(t, "u-1", "a@example.com", loginExpiring("RT-u-1", now.Add(4*time.Hour)))
			if err := os.MkdirAll(profilePathFor("u-1"), 0o700); err != nil {
				t.Fatal(err)
			}
			at := now.Add(6 * time.Hour)
			if tc.item == "RT-u-1-older" {
				at = now.Add(2 * time.Hour)
			}
			raw, _ := json.Marshal(loginExpiring(tc.item, at))
			item := string(raw)
			savedRead, savedDelete := sessionKeychainRead, sessionKeychainDelete
			t.Cleanup(func() { sessionKeychainRead, sessionKeychainDelete = savedRead, savedDelete })
			sessionKeychainRead = func(cclink.KeychainItem) (string, bool, error) {
				return item, item != "", nil
			}
			sessionKeychainDelete = func(cclink.KeychainItem) error {
				item = ""
				return nil
			}
			var seeded, itemAtStart string
			stubClaudeDuring(t, ExitOK, func(spec launchSpec) {
				seeded, itemAtStart = seededRefresh(t, spec), item
			})

			if code, _, stderr, top := runRoot(t, "run", "--full-profile", "a@example.com"); code != ExitOK {
				t.Fatalf("exit = %d:\n%s%s", code, top, stderr)
			}
			if itemAtStart != "" {
				t.Fatalf("the session started with the profile's old keychain item in place: %s", itemAtStart)
			}
			if seeded != tc.want {
				t.Fatalf("the session was seeded with %q, want %q", seeded, tc.want)
			}
		})
	}
}

// A second --full-profile session joins the one already running in the
// profile: it neither reclaims nor clears the keychain item that session may
// hold its only copy of the grant in, nor writes a seed over the credentials
// that session rotated to.
func TestASecondFullProfileSessionJoinsTheRunningOne(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccount(t, "u-1", "a@example.com")
	savedRead, savedDelete := sessionKeychainRead, sessionKeychainDelete
	t.Cleanup(func() { sessionKeychainRead, sessionKeychainDelete = savedRead, savedDelete })
	sessionKeychainRead = func(cclink.KeychainItem) (string, bool, error) {
		return "", false, cclink.ErrKeychainUnsupported
	}
	deletedDuring := false
	inFirst := false
	sessionKeychainDelete = func(cclink.KeychainItem) error {
		if inFirst {
			deletedDuring = true
		}
		return nil
	}
	var code ExitCode
	var out, after string
	nested := false
	stubClaudeDuring(t, ExitOK, func(spec launchSpec) {
		if nested {
			return
		}
		nested, inFirst = true, true
		defer func() { inFirst = false }()
		home, _ := envOf(spec.Env, "CLAUDE_CONFIG_DIR")
		creds := filepath.Join(home, ccpath.CredentialsFile)
		// The first session rotates its grant.
		if err := os.WriteFile(creds, []byte(liveLoginJSON("RT-u-1-rotated", "")), 0o600); err != nil {
			t.Error(err)
		}
		var stderr, top string
		code, _, stderr, top = runRoot(t, "run", "--full-profile", "a@example.com")
		out = top + stderr
		raw, _ := os.ReadFile(creds)
		after = string(raw)
	})
	if c, _, stderr, top := runRoot(t, "run", "--full-profile", "a@example.com"); c != ExitOK {
		t.Fatalf("the first session: exit = %d:\n%s%s", c, top, stderr)
	}
	if code != ExitOK {
		t.Fatalf("the second session was refused (exit %d):\n%s", code, out)
	}
	if !strings.Contains(after, "RT-u-1-rotated") {
		t.Fatalf("the second session wrote over the running one's credentials:\n%s", after)
	}
	if deletedDuring {
		t.Fatal("the second session cleared the profile's keychain item under the running one")
	}
}

// What the profile's last session kept beside its login -- its MCP logins --
// belongs to the profile, and the next session is seeded with it.
func TestRunFullProfileKeepsTheProfilesMCPLogins(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccount(t, "u-1", "a@example.com")
	home := profilePathFor("u-1")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ccpath.CredentialsFile),
		[]byte(liveLoginJSON("RT-u-1", `"mcpOAuth":{"server":{"accessToken":"MCP"}}`)), 0o600); err != nil {
		t.Fatal(err)
	}
	var seeded []byte
	stubClaudeDuring(t, ExitOK, func(spec launchSpec) {
		h, _ := envOf(spec.Env, "CLAUDE_CONFIG_DIR")
		seeded, _ = os.ReadFile(filepath.Join(h, ccpath.CredentialsFile))
	})
	if code, _, stderr, top := runRoot(t, "run", "--full-profile", "a@example.com"); code != ExitOK {
		t.Fatalf("exit = %d:\n%s%s", code, top, stderr)
	}
	if !strings.Contains(string(seeded), "mcpOAuth") || !strings.Contains(string(seeded), "RT-u-1") {
		t.Fatalf("the session was not seeded with the profile's MCP logins beside the account's login:\n%s", seeded)
	}
}

// Claude Code's stores that cannot be read are not stores holding nobody: the
// login it is using may be this account's, and a second copy would be a
// second spender.
func TestRunDoesNotSeedALoginWhenClaudeCodesStoresCannotBeRead(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	seedAccount(t, "u-1", "a@example.com")
	kc := cclinktest.NewKeychain(liveLoginJSON("RT-u-2", ""))
	cclinktest.Install(t, kc)
	kc.FailReads(true)
	stub := stubClaude(t, ExitOK)

	code, _, stderr, top := runRoot(t, "run", "a@example.com")
	if code != ExitBlocked || stub.started {
		t.Fatalf("exit = %d, started = %v; want %d and no session:\n%s%s", code, stub.started, ExitBlocked, top, stderr)
	}
}
