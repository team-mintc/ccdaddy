package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
)

// loginBlob is a stored login whose identity is refresh token rt.
func loginBlob(rt string) cclink.Blob {
	return cclink.Blob{"claudeAiOauth": json.RawMessage(`{"accessToken":"a-` + rt + `","refreshToken":"` + rt + `"}`)}
}

// seeded is the login every hold in these tests is seeded with, and the one
// the store holds unless a test moves it.
var seeded = loginBlob("rt-1")

// holds asks, under the grant lock, whether a session in a home other than
// except holds uuid's grant while the store holds stored.
func holdsWith(t *testing.T, uuid, except string, stored cclink.Blob) bool {
	t.Helper()
	var held bool
	if err := WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		var err error
		held, err = SessionHoldsGrant(ctx, uuid, except, stored)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func holds(t *testing.T, uuid, except string) bool {
	t.Helper()
	return holdsWith(t, uuid, except, seeded)
}

// hold takes a session hold and answers the function that settles it.
func hold(t *testing.T, uuid, sharedHome string) func() error {
	t.Helper()
	h := takeHold(t, uuid, sharedHome)
	return func() error { return h.Settle(context.Background()) }
}

func takeHold(t *testing.T, uuid, sharedHome string) *SessionHold {
	t.Helper()
	var h *SessionHold
	if err := WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		var err error
		h, err = HoldSessionGrant(ctx, uuid, sharedHome, seeded)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// As a session does once its home holds its login.
	if err := h.SetHome(context.Background(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return h
}

// Two sessions sharing one home hold the grant together, and it is held
// until the last of them lets go. A session in that home does not count as
// another home's.
func TestASessionHoldLastsUntilTheLastSessionLetsGo(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	if holds(t, "u-1", "") {
		t.Fatal("an account no session ever held reads as held")
	}
	first := hold(t, "u-1", "profile")
	second := hold(t, "u-1", "profile")
	if !holds(t, "u-1", "") {
		t.Fatal("a held grant reads as free")
	}
	if holds(t, "u-1", "profile") {
		t.Fatal("a session in the same home reads as another home's")
	}
	if holds(t, "u-2", "") {
		t.Fatal("another account reads as held")
	}
	if err := first(); err != nil {
		t.Fatal(err)
	}
	if !holds(t, "u-1", "") {
		t.Fatal("the grant reads as free while a second session still holds it")
	}
	if err := second(); err != nil {
		t.Fatal(err)
	}
	if holds(t, "u-1", "") {
		t.Fatal("the grant still reads as held after every session let go")
	}
}

// A session in a home of its own is another home to everyone, including a
// second session in a home of its own.
func TestASessionInAHomeOfItsOwnIsAnotherHomeToEveryone(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	release := hold(t, "u-1", "")
	defer func() { _ = release() }()
	if !holds(t, "u-1", "profile") {
		t.Fatal("a session in a home of its own does not count against the profile")
	}
}

// A session that died left its file behind, unlocked. It holds nothing, and
// the next probe clears it away.
func TestALeftoverSessionFileHoldsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CCDAD_HOME", home)
	dir := filepath.Join(home, GrantHoldsDirName, "u-1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(dir, "own-DEAD"+sessionHoldSuffix)
	if err := os.WriteFile(leftover, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if holds(t, "u-1", "") {
		t.Fatal("a file nobody holds reads as a session")
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("the leftover is still there (stat: %v)", err)
	}
}

// Asking creates nothing: a store no session ever used is left as found.
func TestAskingAboutASessionHoldCreatesNoHoldFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CCDAD_HOME", home)
	holds(t, "u-1", "")
	entries, _ := os.ReadDir(filepath.Join(home, GrantHoldsDirName, "u-1"))
	for _, e := range entries {
		if e.Name() != grantLockFile {
			t.Fatalf("asking created %s", e.Name())
		}
	}
}

// The grant lock excludes every other holder, in this process or another
// (a flock is per open file), and a call made under it with its context runs
// under the one already held rather than waiting on itself.
func TestTheGrantLockExcludesOthersAndNotItsOwnCallers(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	saved := GrantLockTimeout
	GrantLockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { GrantLockTimeout = saved })

	err := WithGrantLock(context.Background(), "u-1", func(ctx context.Context) error {
		if err := WithGrantLock(ctx, "u-1", func(context.Context) error { return nil }); err != nil {
			t.Errorf("a call under the held lock waited on it: %v", err)
		}
		other := WithGrantLock(context.Background(), "u-1", func(context.Context) error { return nil })
		if !errors.Is(other, ErrGrantLockBusy) {
			t.Errorf("a second holder got in: %v", other)
		}
		if _, err := SessionHoldsGrant(context.Background(), "u-1", "", seeded); err == nil {
			t.Error("a probe without the grant lock was answered")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A session whose ccdad ended without carrying its grant back -- a failed
// carry-back, a ccdad killed while its claude ran on -- leaves the store
// holding a login the session may have rotated past. That stored login stays
// held, by every home, until the store holds another; then the hold is gone
// and its files with it.
func TestAnAbandonedHoldKeepsTheStoredLoginUntilTheStoreMovesPastIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CCDAD_HOME", home)
	h := takeHold(t, "u-1", "")
	if err := h.Abandon(); err != nil {
		t.Fatal(err)
	}
	if !holds(t, "u-1", "") {
		t.Fatal("the stored login a session may have rotated past reads as free once its ccdad let go")
	}
	if !holds(t, "u-1", "profile") {
		t.Fatal("an abandoned hold in a home of its own does not count against the profile")
	}
	if !holdsWith(t, "u-1", "", nil) {
		t.Fatal("a stored login that cannot be read reads as free beside an abandoned hold")
	}
	if recs, err := SessionHoldRecords("u-1", seeded); err != nil || len(recs) != 1 {
		t.Fatalf("SessionHoldRecords = %v, %v; want the abandoned hold named", recs, err)
	}
	if holdsWith(t, "u-1", "", loginBlob("rt-2")) {
		t.Fatal("an abandoned hold still holds once the store holds a newer login")
	}
	entries, _ := os.ReadDir(filepath.Join(home, GrantHoldsDirName, "u-1"))
	for _, e := range entries {
		if e.Name() != grantLockFile {
			t.Fatalf("the moot hold left %s behind", e.Name())
		}
	}
}

// A ccdad killed while its session ran never gives the hold back at all: the
// kernel drops the lock, and the record is what is left. It holds as an
// abandoned hold does.
func TestAHoldWhoseCcdadDiedKeepsTheStoredLogin(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	h := takeHold(t, "u-1", "")
	// What the kernel does to a process's flocks when it dies.
	if err := h.fl.Close(); err != nil {
		t.Fatal(err)
	}
	if !holds(t, "u-1", "") {
		t.Fatal("the grant of a session whose ccdad died reads as free")
	}
}

// Every session holds for itself, in a shared home too: one that carried
// back and settled gives back its own hold and never another's, whichever
// order they end in.
func TestSettlingOneSessionLeavesAnotherInTheSameHomeHeld(t *testing.T) {
	for _, settleFirst := range []bool{true, false} {
		t.Setenv("CCDAD_HOME", t.TempDir())
		first := takeHold(t, "u-1", "profile")
		second := takeHold(t, "u-1", "profile")
		if settleFirst {
			if err := first.Settle(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if err := second.Abandon(); err != nil {
			t.Fatal(err)
		}
		if !settleFirst {
			if err := first.Settle(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if !holds(t, "u-1", "") {
			t.Fatalf("settleFirst=%v: the second session's abandoned hold was given back with the first's", settleFirst)
		}
	}
}

// A carry-back from a shared home is noted in the record of every session of
// that home before the store is written, so a session of it that fails to
// carry back later still holds the login that was stored, after the session
// that carried it back has settled and gone. Only a login no record names,
// such as one logged in again, ends the holds.
func TestACarryBackIsHeldForEverySessionOfItsHome(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	first := takeHold(t, "u-1", "profile")
	second := takeHold(t, "u-1", "profile")
	carried := loginBlob("rt-2")
	if err := WithGrantLock(context.Background(), "u-1", func(ctx context.Context) error {
		return first.Carrying(ctx, carried)
	}); err != nil {
		t.Fatal(err)
	}
	// The first session settles once its carry-back is stored; the second
	// rotates past what it carried and ends without carrying back.
	if err := first.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.Abandon(); err != nil {
		t.Fatal(err)
	}
	if !holdsWith(t, "u-1", "", carried) {
		t.Fatal("the login carried back reads as free beside a session of its home that did not carry back")
	}
	if holdsWith(t, "u-1", "", loginBlob("rt-new")) {
		t.Fatal("the holds outlived a login no record names")
	}
}

// A profile whose last session was carried back holds nothing any more, and
// SettleSessionHome forgets it -- but never a profile a session is running in.
func TestSettleSessionHomeLeavesARunningSessionAlone(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	running := takeHold(t, "u-1", "profile")
	settle := func() {
		if err := WithGrantLock(context.Background(), "u-1", func(ctx context.Context) error {
			return SettleSessionHome(ctx, "u-1", "profile")
		}); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	if !holds(t, "u-1", "") {
		t.Fatal("settling the profile dropped the hold of a session running in it")
	}
	if err := running.Abandon(); err != nil {
		t.Fatal(err)
	}
	settle()
	if holds(t, "u-1", "") {
		t.Fatal("a profile carried back still holds")
	}
}

// What the plan asks without the grant lock answers as the locked question
// does, and clears nothing.
func TestTheHintSeesWhatTheLockedQuestionSees(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	if SessionHoldsGrantHint("u-1", seeded) {
		t.Fatal("an account no session ever held reads as held")
	}
	h := takeHold(t, "u-1", "")
	if !SessionHoldsGrantHint("u-1", seeded) {
		t.Fatal("a running session's hold reads as free")
	}
	if err := h.Abandon(); err != nil {
		t.Fatal(err)
	}
	if !SessionHoldsGrantHint("u-1", seeded) {
		t.Fatal("an abandoned hold reads as free")
	}
	if SessionHoldsGrantHint("u-1", loginBlob("rt-2")) {
		t.Fatal("a moot hold reads as held")
	}
}

// A record that cannot be read -- or one naming no login, which nothing here
// writes -- holds every stored login, a new one included, and is never
// cleared away or written over as if it were a record.
func TestARecordThatCannotBeReadHoldsEveryStoredLogin(t *testing.T) {
	for _, body := range []string{"not json", "{}", "null"} {
		home := t.TempDir()
		t.Setenv("CCDAD_HOME", home)
		dir := filepath.Join(home, GrantHoldsDirName, "u-1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "own.BROKEN"+sessionRecordSuffix)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if !holdsWith(t, "u-1", "", loginBlob("rt-new")) {
			t.Fatalf("%q: a record that cannot be read reads as free beside a new login", body)
		}
		recs, err := SessionHoldRecords("u-1", loginBlob("rt-new"))
		if err != nil || len(recs) != 1 || !recs[0].Unreadable {
			t.Fatalf("%q: SessionHoldRecords = %+v, %v; want it named unreadable", body, recs, err)
		}
	}
}

// A session whose ccdad died before its home held its login -- before it
// recorded the home -- never handed anything to a Claude Code, so its record
// holds nothing.
func TestAHoldThatNeverRecordedItsHomeHoldsNothingOnceLeft(t *testing.T) {
	t.Setenv("CCDAD_HOME", t.TempDir())
	var h *SessionHold
	if err := WithGrantLock(context.Background(), "u-1", func(ctx context.Context) error {
		var err error
		h, err = HoldSessionGrant(ctx, "u-1", "", seeded)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !holds(t, "u-1", "") {
		t.Fatal("a session starting reads as nobody's")
	}
	if err := h.fl.Close(); err != nil { // its ccdad dies
		t.Fatal(err)
	}
	if holds(t, "u-1", "") {
		t.Fatal("a session that died before starting its claude still holds the stored login")
	}
}
