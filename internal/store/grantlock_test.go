package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// holds asks, under the grant lock, whether a session in a home other than
// except holds uuid's grant.
func holds(t *testing.T, uuid, except string) bool {
	t.Helper()
	var held bool
	if err := WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		var err error
		held, err = SessionHoldsGrant(ctx, uuid, except)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func hold(t *testing.T, uuid, sharedHome string) func() error {
	t.Helper()
	var release func() error
	if err := WithGrantLock(context.Background(), uuid, func(ctx context.Context) error {
		var err error
		release, err = HoldSessionGrant(ctx, uuid, sharedHome)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return release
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
		if _, err := SessionHoldsGrant(context.Background(), "u-1", ""); err == nil {
			t.Error("a probe without the grant lock was answered")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
