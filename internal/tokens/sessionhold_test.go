package tokens

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/store"
)

// holdSession takes a session hold on uuid's grant, seeded with its stored
// login, and answers the function that settles it.
func holdSession(t *testing.T, uuid string) func() error {
	t.Helper()
	var hold *store.SessionHold
	if err := store.WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		st, err := store.Open()
		if err != nil {
			return err
		}
		stored, err := st.Credentials(uuid)
		if err != nil {
			return err
		}
		hold, err = store.HoldSessionGrant(ctx, uuid, "", stored)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return func() error { return hold.Settle(context.Background()) }
}

// A `ccdad run` session -- either mode -- or a probe holds the account's grant
// in a credential home of its own, and its Claude Code refreshes it there. The
// poller refreshing the stored copy under it revokes the session's access
// token, and the session's own refresh then spends a refresh token the poller
// already spent. So a grant a session holds is never refreshed here; once the
// session lets go, it is an account nobody holds and is refreshed as ever.
func TestAGrantASessionHoldsIsNotRefreshedUnderIt(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
	release := holdSession(t, "u-1")
	held := true
	src := sourceFor(t, func(w http.ResponseWriter, _ *http.Request) {
		if held {
			t.Error("the token endpoint was called while a session held the grant")
		}
		_, _ = io.WriteString(w, tokenResponse("b1", "s1", 28800))
	})

	got, err := src.AccessToken(context.Background(), "u-1")
	if !errors.Is(err, ErrLiveTokenStale) {
		t.Fatalf("AccessToken(u-1) = (%q, %v), want ErrLiveTokenStale and no request spent", got, err)
	}

	held = false
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if got, err := src.AccessToken(context.Background(), "u-1"); err != nil || got != "b1" {
		t.Fatalf("after the session ended, AccessToken(u-1) = (%q, %v), want u-1 refreshed", got, err)
	}
}

// A good stored token spends nothing, so a session's hold is no reason not to
// serve it: the poll still reads the account while the session runs.
func TestAGoodTokenIsServedWhileASessionHoldsTheGrant(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(7*time.Hour), ""))
	release := holdSession(t, "u-1")
	defer func() { _ = release() }()

	src := sourceFor(t, refusingEndpoint(t))
	if got, err := src.AccessToken(context.Background(), "u-1"); err != nil || got != "a1" {
		t.Fatalf("AccessToken(u-1) = (%q, %v), want the stored token served", got, err)
	}
}

// Two ccdad processes reading the same stale stored login never both spend
// its refresh token. The second waits on the grant lock, finds the stored
// login the first refreshed to, and serves it rather than spending the
// refresh token the first already spent.
func TestASecondRefresherServesTheFirstOnesPairInsteadOfSpendingAgain(t *testing.T) {
	isolate(t)
	seed(t, "u-1", oauthRecord("a1", "r1", time.Now().Add(-time.Hour), ""))
	src := sourceFor(t, refusingEndpoint(t))

	locked, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = store.WithGrantLock(context.Background(), "u-1", func(context.Context) error {
			close(locked)
			// The first refresher, mid-flight: it stores the pair it was
			// given while the second waits.
			time.Sleep(300 * time.Millisecond)
			seed(t, "u-1", oauthRecord("b1", "s1", time.Now().Add(8*time.Hour), ""))
			return nil
		})
	}()
	<-locked
	got, err := src.AccessToken(context.Background(), "u-1")
	<-done
	if err != nil || got != "b1" {
		t.Fatalf("AccessToken(u-1) = (%q, %v), want the first refresher's pair served and nothing spent", got, err)
	}
}
