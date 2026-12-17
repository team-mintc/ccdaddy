package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// Grant ownership across ccdad's processes: who may spend an account's grant,
// and which session ccdad started holds it.
//
// Since 2026-12-16 the token endpoint revokes the old access token on every
// refresh, so a refresh by anyone but the holder kills the Claude Code holding
// the grant at its next request, and a refresh by the holder of a refresh token
// somebody else already spent is invalid_grant -- or a revocation of the newer
// grant with it. A grant therefore has one owner at a time, and ccdad's part
// of that rule is kept here, per account:
//
//	<store home>/grant-holds/<uuid>/refresh.lock     exclusive, for an instant
//	<store home>/grant-holds/<uuid>/<home>.session   shared, for a session's life
//
// THE GRANT LOCK (WithGrantLock) is taken by every ccdad process about to
// spend the account's grant or hand it to a session: the token source for the
// whole of a refresh -- the hold check, the re-read and the save -- and a
// session for deciding what it is seeded with and taking its hold. Two
// refreshers cannot both spend one refresh token, and a session cannot take a
// stored copy a refresh is about to spend.
//
// A SESSION HOLD (HoldSessionGrant) is one Claude Code credential home ccdad
// seeded with the grant -- a `ccdad run` session in either mode, a probe --
// for as long as that session runs and until its rotation is carried back
// into the store. The token source never refreshes a held grant, and no
// second home is seeded with it: sessions in two homes would each spend the
// same refresh token. Sessions sharing ONE home -- `ccdad run --full-profile`
// gives an account one -- share Claude Code's refresh lock there and re-read
// under it, so they hold the grant together.
//
// Both are flocks, so the kernel is the only liveness authority: a process
// that dies drops them with its last descriptor, and no recorded pid can be
// wrong about it. Every session file is created, locked, probed and removed
// under the grant lock, so a probe can never meet a file created and not yet
// locked, and a file nobody holds is a leftover it may remove.

// GrantHoldsDirName is the directory under the store home holding the grant
// locks. Exported because a top-level name in the store belongs to the package
// that creates it, and `ccdad uninstall` recognises the store by those names.
const GrantHoldsDirName = "grant-holds"

// GrantLockTimeout bounds the wait for an account's grant lock. Its holder is
// at most one refresh round trip (30 s) and a Claude Code lock wait away from
// letting go.
var GrantLockTimeout = 45 * time.Second

// ErrGrantLockBusy reports that an account's grant lock stayed held for
// GrantLockTimeout: another ccdad process is refreshing the grant or seeding a
// session with it. Its own sentinel rather than ErrLockBusy, which a store
// write inside the lock can return and which means something else.
var ErrGrantLockBusy = errors.New("another ccdad process is refreshing this account's grant or seeding a session with it")

const (
	grantLockFile     = "refresh.lock"
	sessionHoldSuffix = ".session"
)

// grantLockKey marks a context whose caller holds the grant lock of the
// account it names, so a call it makes that would take the lock again -- a
// refresh inside a session's seeding -- runs under the one already held. A
// flock is per open file, so a second acquire in the same process would wait
// on itself.
type grantLockKey struct{ uuid string }

func grantDir(uuid string) (string, error) {
	if err := ValidateUUID(uuid); err != nil {
		return "", err
	}
	root, err := spentRecordRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, GrantHoldsDirName, uuid), nil
}

// WithGrantLock runs fn holding uuid's grant lock, handing it a context that
// says so. A ctx already carrying the lock runs fn under it. Waiting longer
// than GrantLockTimeout is ErrGrantLockBusy, and a filesystem that cannot lock is
// ErrLocksUnsupported.
func WithGrantLock(ctx context.Context, uuid string, fn func(context.Context) error) (err error) {
	if GrantLockHeld(ctx, uuid) {
		return fn(ctx)
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	path := filepath.Join(dir, grantLockFile)
	fl := flock.New(path)
	deadline := time.Now().Add(GrantLockTimeout)
	for {
		ok, lerr := fl.TryLock()
		if lerr != nil {
			return classifyLockError(lerr)
		}
		if ok {
			break
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%w: %s did not become free within %s", ErrGrantLockBusy, path, GrantLockTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockRetryDelay):
		}
	}
	defer func() { err = errors.Join(err, fl.Unlock()) }()
	return fn(context.WithValue(ctx, grantLockKey{uuid}, true))
}

// GrantLockHeld reports whether ctx carries uuid's grant lock.
func GrantLockHeld(ctx context.Context, uuid string) bool {
	return ctx.Value(grantLockKey{uuid}) != nil
}

func requireGrantLock(ctx context.Context, uuid string) error {
	if !GrantLockHeld(ctx, uuid) {
		return fmt.Errorf("the grant lock for %q is not held", uuid)
	}
	return nil
}

// HoldSessionGrant takes a session hold on uuid's grant for the credential home
// sharedHome names, and answers the function that gives it back. sharedHome is
// "" for a home of the session's own; sessions passing the same non-empty name
// share one home. ctx must carry uuid's grant lock (WithGrantLock).
//
// The caller keeps release reachable until it calls it: os.File's finalizer
// closes the descriptor, and closing it drops the hold.
func HoldSessionGrant(ctx context.Context, uuid, sharedHome string) (release func() error, err error) {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return nil, err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return nil, err
	}
	name := sharedHome
	if name == "" {
		name = "own-" + rand.Text()
	}
	if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, fmt.Errorf("%q cannot name a credential home", sharedHome)
	}
	path := filepath.Join(dir, name+sessionHoldSuffix)
	fl := flock.New(path)
	ok, err := fl.TryRLock()
	if err != nil {
		return nil, classifyLockError(err)
	}
	if !ok {
		// Only a probe holds a session file exclusively, and probes run under
		// the grant lock this caller holds.
		return nil, fmt.Errorf("%w: %s is locked exclusively", ErrLockBusy, path)
	}
	return func() error {
		uerr := fl.Unlock()
		if sharedHome != "" {
			return uerr
		}
		// A home of the session's own is never held again. A failure to
		// remove the file leaves a leftover the next probe removes.
		_ = os.Remove(path)
		return uerr
	}, nil
}

// SessionHoldsGrant reports whether a session holds uuid's grant in a
// credential home other than the one exceptSharedHome names ("" excepts
// none). ctx must carry uuid's grant lock. An error is a hold that could not
// be ruled out, and a caller about to spend the grant reads it as one.
func SessionHoldsGrant(ctx context.Context, uuid, exceptSharedHome string) (bool, error) {
	return scanSessionHolds(ctx, uuid, func(name string) bool {
		return exceptSharedHome == "" || name != exceptSharedHome
	})
}

// SharedHomeHeld reports whether a session holds uuid's grant in the shared
// home sharedHome names: one is running there now. ctx must carry uuid's grant
// lock.
func SharedHomeHeld(ctx context.Context, uuid, sharedHome string) (bool, error) {
	return scanSessionHolds(ctx, uuid, func(name string) bool { return name == sharedHome })
}

// scanSessionHolds reports whether a session holds one of the session files
// of uuid whose name counts says count, clearing away leftovers of homes of a
// session's own as it goes.
func scanSessionHolds(ctx context.Context, uuid string, counts func(name string) bool) (bool, error) {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return false, err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), sessionHoldSuffix)
		if !ok || e.IsDir() || !counts(name) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		fl := flock.New(path, flock.SetFlag(os.O_RDONLY))
		free, err := fl.TryLock()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, classifyLockError(err)
		}
		if !free {
			return true, nil
		}
		if err := fl.Unlock(); err != nil {
			return false, err
		}
		// Nobody holds it: a session that died before giving it back. Under
		// the grant lock no session is between creating a file and locking
		// it, so removing it cannot hide a hold.
		if strings.HasPrefix(name, "own-") {
			_ = os.Remove(path)
		}
	}
	return false, nil
}
