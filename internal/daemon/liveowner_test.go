package daemon

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/cclink/cclinktest"
	"github.com/team-mintc/ccdaddy/internal/store"
)

// Claude Code owns the live login's grant and refreshes it itself, so the
// login it leaves has to be adopted whether or not the plan wants to switch:
// until it is, the token source holds the recorded account's stored login, and
// that account's readings wait. The first tick has no readings at all, which
// is exactly the tick act() returns from before it ever asks the oracle.
func TestATickAdoptsAClaudeCodeRefreshWithNoSwitchPlanned(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	seedAccount(t, "u-2", "org-2")
	liveAsRotated(t, "u-1")

	srv, fetch := usageByToken("u-1")
	defer srv.Close()
	e := engineFor(t, tokensAreFine, fetch)
	asked := 0
	e.ResolveOwner = func(context.Context, string) (string, error) {
		asked++
		return "u-1", nil
	}

	tick(t, e)

	if asked != 1 {
		t.Fatalf("the oracle was asked %d times on a tick with no readings, want 1", asked)
	}
	if got := liveUUID(t); got != "u-1" {
		t.Fatalf("attribution after one tick = %q, want u-1: the login Claude Code refreshed was not adopted", got)
	}
}

// A login the oracle names and leaves where it is -- here, a user logged in as
// somebody else -- is still one no stored record matches, and every process's
// token source holds stale stored logins beside an unnamed one. The naming is
// what lifts that, so it is recorded where they read it; and recorded again
// from the daemon's memory when the record has dropped it, or a login back
// within the memory's grace would stay held everywhere but here.
func TestALoginNamedForeignIsRecordedForEveryProcess(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	liveAsRotated(t, "someone-else")
	live, err := cclink.Load()
	if err != nil {
		t.Fatal(err)
	}
	hash := store.LoginHash(cclink.LoginIdentity(live))

	srv, fetch := usageByToken("u-1")
	defer srv.Close()
	e := engineFor(t, tokensAreFine, fetch)
	asked := 0
	e.ResolveOwner = func(context.Context, string) (string, error) { asked++; return "someone-else", nil }

	tick(t, e)
	if uuid, ok := store.LoadOracleRecord().NamedLogin(hash); !ok || uuid != "" {
		t.Fatalf("the record names the foreign login (%q, %v), want nobody's here", uuid, ok)
	}

	path, err := store.SpentRecordPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	tick(t, e)
	if asked != 1 {
		t.Fatalf("the oracle was asked %d times, want once: the second naming comes from memory", asked)
	}
	if _, ok := store.LoadOracleRecord().NamedLogin(hash); !ok {
		t.Fatal("a naming the record dropped was not recorded again from the daemon's memory")
	}
}

// Claude Code blanks a login whose refresh failed, and the keychain item can be
// blank while the credentials file behind it holds a newer login of an
// account. Nothing names a blank item, so a split check that needs both stores
// named never asks about the file -- and a login there nobody has named holds
// every stale stored login. It is asked about and adopted like the lead.
func TestALoginBehindABlankItemIsAdopted(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	seedAccount(t, "u-2", "org-2")
	cclinktest.Install(t, cclinktest.NewKeychain(`{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0}}`))
	liveAsRotated(t, "u-1")

	srv, fetch := usageByToken("u-1")
	defer srv.Close()
	e := engineFor(t, tokensAreFine, fetch)
	e.ResolveOwner = func(context.Context, string) (string, error) { return "u-1", nil }

	tick(t, e)

	creds, err := mustStore(t).Credentials("u-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != cclink.LoginIdentity(mustFileLogin(t)) {
		t.Fatal("the newer login behind the blank item was not adopted into u-1's stored login")
	}
}

func mustFileLogin(t *testing.T) cclink.Blob {
	t.Helper()
	var b cclink.Blob
	if err := json.Unmarshal(readLiveFile(t), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// A `ccdad` command wrote over a login Claude Code had refreshed while the
// profile endpoint could not say whose it was, and kept it. No store holds it
// any more, so nothing else would ever ask about it: the daemon names it from
// where it was kept, adopts it into its account, and stops keeping it.
func TestATickAdoptsALoginACommandKeptBeforeWritingOverIt(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	seedAccount(t, "u-2", "org-2")
	writeLiveLoginRT(t, "RT-u-2", tickEpoch.Add(8*time.Hour))
	var kept cclink.Blob
	mustUnmarshal(t, blobExpiring("RT-u-1-rotated", tickEpoch.Add(16*time.Hour)), &kept)
	if _, _, err := store.KeepLogin(kept); err != nil {
		t.Fatal(err)
	}

	srv, fetch := usageByToken("u-2")
	defer srv.Close()
	e := engineFor(t, tokensAreFine, fetch)
	asked := 0
	e.ResolveOwner = func(context.Context, string) (string, error) {
		asked++
		return "u-1", nil
	}

	tick(t, e)

	creds, err := openEngineStore(t).Credentials("u-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := cclink.LoginIdentity(creds); got != "refresh:RT-u-1-rotated" {
		t.Fatalf("u-1 stores %q, want the login the command kept", got)
	}
	if left, err := store.KeptLogins(); err != nil || len(left) != 0 {
		t.Fatalf("still kept after it was adopted: %d (%v)", len(left), err)
	}
	if asked != 1 {
		t.Fatalf("the oracle was asked %d times, want once", asked)
	}
}
