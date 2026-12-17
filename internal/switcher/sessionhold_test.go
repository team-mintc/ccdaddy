package switcher

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/strategy"
)

// holdGrant takes a session hold on uuid's grant, seeded with its stored
// login, the way `ccdad run` and a probe do.
func holdGrant(t *testing.T, uuid string) *store.SessionHold {
	t.Helper()
	var h *store.SessionHold
	if err := store.WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		stored, err := openStore(t).Credentials(uuid)
		if err != nil {
			return err
		}
		h, err = store.HoldSessionGrant(ctx, uuid, "", stored)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.SetHome(context.Background(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return h
}

// A `ccdad run` session or a probe refreshes the grant it was seeded with in
// a credential home of its own. A switch that wrote the stored copy into
// Claude Code's stores would put one refresh token in two homes, and since
// 2026-12-16 whichever refreshes first revokes the other -- however far the
// target is from its refresh window, so the guard is not the staleness one.
// Every caller: the daemon's switch, `ccdad auto`, and `ccdad switch`.
func TestExecuteDoesNotInstallAGrantASessionHolds(t *testing.T) {
	for _, unattended := range []bool{true, false} {
		isolate(t)
		seed(t, "u-1", "one@example.com")
		target := seedExpiring(t, "u-2", "two@example.com", 8*time.Hour)
		liveAs(t, "u-1")
		before := readLive(t)
		h := holdGrant(t, "u-2")

		freshened := false
		res, err := Execute(context.Background(), openStore(t), Request{
			Target: target, LiveUUID: "u-1", Unattended: unattended, Now: at(fixedNow),
			Freshen: func(context.Context, string) (cclink.Blob, error) {
				freshened = true
				return nil, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != SessionHeld {
			t.Fatalf("unattended=%v: outcome = %v, want %v", unattended, res.Outcome, SessionHeld)
		}
		if freshened {
			t.Fatalf("unattended=%v: a held grant was refreshed to decide the switch", unattended)
		}
		if !bytes.Equal(before, readLive(t)) {
			t.Fatalf("unattended=%v: a held grant reached the live file: %s", unattended, readLive(t))
		}

		// The session ended and carried its grant back: an account nobody
		// holds again.
		if err := h.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		res, err = Execute(context.Background(), openStore(t), Request{
			Target: target, LiveUUID: "u-1", Unattended: unattended, Now: at(fixedNow),
		})
		if err != nil || res.Outcome != Switched {
			t.Fatalf("unattended=%v: after the session ended, outcome = %v (%v), want %v",
				unattended, res.Outcome, err, Switched)
		}
	}
}

// A session whose ccdad ended without carrying its grant back holds the
// stored login it may have rotated past, and a switch does not install it
// either -- until the store holds another login.
func TestExecuteDoesNotInstallALoginASessionEndedWithoutCarryingBack(t *testing.T) {
	isolate(t)
	seed(t, "u-1", "one@example.com")
	target := seedExpiring(t, "u-2", "two@example.com", 8*time.Hour)
	liveAs(t, "u-1")
	if err := holdGrant(t, "u-2").Abandon(); err != nil {
		t.Fatal(err)
	}
	res, err := Execute(context.Background(), openStore(t), Request{
		Target: target, LiveUUID: "u-1", Unattended: true, Now: at(fixedNow),
	})
	if err != nil || res.Outcome != SessionHeld {
		t.Fatalf("outcome = %v (%v), want %v", res.Outcome, err, SessionHeld)
	}

	// Logged in again: the store holds a login no session was seeded from.
	if err := openStore(t).Add(target, expiringBlob("RT-u-2-new", 8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	res, err = Execute(context.Background(), openStore(t), Request{
		Target: target, LiveUUID: "u-1", Unattended: true, Now: at(fixedNow),
	})
	if err != nil || res.Outcome != Switched {
		t.Fatalf("after a new login was stored, outcome = %v (%v), want %v", res.Outcome, err, Switched)
	}
}

// The plan does not choose an account a session holds, so the engine moves
// to the next candidate rather than standing down on it for as long as the
// session runs.
func TestEvaluateDoesNotTargetAnAccountASessionHolds(t *testing.T) {
	isolate(t)
	seed(t, "u-1", "one@example.com")
	seed(t, "u-2", "two@example.com")
	seed(t, "u-3", "three@example.com")
	liveAs(t, "u-1")
	now := time.Now().UTC()
	seedBurning(t, "u-1", 88, now, 1800*time.Second)
	seedReading(t, "u-2", 90)
	seedReading(t, "u-3", 60)
	h := holdGrant(t, "u-2")
	defer func() { _ = h.Settle(context.Background()) }()

	ev, err := Evaluate(openStore(t), EvalOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Plan.Action != strategy.ActionSwitch || !ev.HasTarget || ev.Target.UUID != "u-3" {
		t.Fatalf("Action = %v, Target = %q (%v); want a switch to u-3, past the held u-2",
			ev.Plan.Action, ev.Target.UUID, ev.HasTarget)
	}
}

// The switch is decided under the target's grant lock: while another ccdad
// process holds it -- refreshing the grant, or seeding a session and taking
// its hold -- the switch waits, and writes nothing if it cannot have it.
func TestExecuteWaitsForTheTargetsGrantLock(t *testing.T) {
	isolate(t)
	seed(t, "u-1", "one@example.com")
	target := seedExpiring(t, "u-2", "two@example.com", 8*time.Hour)
	liveAs(t, "u-1")
	before := readLive(t)
	saved := store.GrantLockTimeout
	store.GrantLockTimeout = 100 * time.Millisecond
	t.Cleanup(func() { store.GrantLockTimeout = saved })

	if err := store.WithGrantLock(context.Background(), "u-2", func(context.Context) error {
		// Another process's call: not this lock's context.
		_, err := Execute(context.Background(), openStore(t), Request{
			Target: target, LiveUUID: "u-1", Unattended: true, Now: at(fixedNow),
		})
		if !errors.Is(err, store.ErrGrantLockBusy) {
			t.Errorf("Execute under another holder's grant lock = %v, want store.ErrGrantLockBusy", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, readLive(t)) {
		t.Fatalf("a switch wrote while another process held the target's grant lock: %s", readLive(t))
	}
}
