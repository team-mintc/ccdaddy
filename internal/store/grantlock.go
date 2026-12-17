package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
	"github.com/team-mintc/ccdaddy/internal/cclink"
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
//	<store home>/grant-holds/<uuid>/<home>.<id>.session   shared, for a session's life
//	<store home>/grant-holds/<uuid>/<home>.<id>.carry     until its grant is carried back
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
// into the store. The token source never refreshes a held grant, no second
// home is seeded with it, and no switch installs it in Claude Code's own
// stores (switcher.Execute): two homes would each spend the same refresh
// token. Sessions sharing ONE home -- `ccdad run --full-profile`
// gives an account one -- share Claude Code's refresh lock there and re-read
// under it, so they hold the grant together.
//
// Both locks are flocks, so the kernel is the only liveness authority: a
// process that dies drops them with its last descriptor, and no recorded pid
// can be wrong about it. But a session's grant outlives the ccdad that seeded
// it -- a carry-back that failed, a ccdad killed while its claude ran on -- so
// each session hold also keeps a RECORD of the stored logins the session's
// grant may still be, given back only once that grant is accounted for in the
// store (SessionHold.Settle). A record nobody holds holds those stored logins
// until the store holds another: no pid and no clock decides it, only the
// store moving past every login the record names. Where the kernel can, the
// session's claude inherits the lock too (SessionHold.ChildLock), so a ccdad
// that dies before its claude does leaves a hold that still reads as running.
// Every hold is created, locked, probed and removed under the grant
// lock, so a probe can never meet one created and not yet locked.

// GrantHoldsDirName is the directory under the store home holding the grant
// locks. Exported because a top-level name in the store belongs to the package
// that creates it, and `ccdad uninstall` recognises the store by those names.
const GrantHoldsDirName = "grant-holds"

// GrantLockTimeout bounds the wait for an account's grant lock. Its holder is
// usually at most one refresh round trip (30 s) and a Claude Code lock wait
// away from letting go. A switch holds it across its write to Claude Code's
// stores, which on a slow keychain is longer (cclink.WorstCaseSwitch); a
// session seeded in that window fails with ErrGrantLockBusy and is started
// again, rather than every waiter stalling for minutes.
var GrantLockTimeout = 45 * time.Second

// ErrGrantLockBusy reports that an account's grant lock stayed held for
// GrantLockTimeout: another ccdad process is refreshing the grant or seeding a
// session with it. Its own sentinel rather than ErrLockBusy, which a store
// write inside the lock can return and which means something else.
var ErrGrantLockBusy = errors.New("another ccdad process is refreshing this account's grant or seeding a session with it")

const (
	grantLockFile       = "refresh.lock"
	sessionHoldSuffix   = ".session"
	sessionRecordSuffix = ".carry"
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

// SessionHold is one session's hold on an account's grant (HoldSessionGrant).
// It is given back one of two ways, and which is the whole point of it: Settle
// once the session's grant is accounted for in the store, Abandon when it is
// not. The caller keeps it reachable until then: os.File's finalizer closes
// the descriptor, and closing it drops the lock -- though not the record.
type SessionHold struct {
	uuid string
	dir  string
	name string
	fl   *flock.Flock
}

// sessionRecord is a session's record (<home>.<id>.carry). Logins are the
// stored logins, by LoginHash, the store may hold while that session's grant
// is not accounted for: the one it was seeded from, and every one carried
// back from its home since (CarryingFromHome). "" among them is a login that
// could not be read, and holds whatever is stored. Home is the session's
// credential home, for `ccdad doctor` to name.
type sessionRecord struct {
	Logins []string `json:"logins"`
	Home   string   `json:"home,omitempty"`
}

// holds reports whether the record holds the stored login with LoginHash
// storedHash ("" for one that cannot be read).
func (r sessionRecord) holds(storedHash string) bool {
	if storedHash == "" {
		return true
	}
	for _, h := range r.Logins {
		if h == "" || h == storedHash {
			return true
		}
	}
	return false
}

// ownHome names the credential home of a session's own in a hold's name.
const ownHome = "own"

// HoldSessionGrant takes a session hold on uuid's grant for the credential home
// sharedHome names, for a session seeded with the login seeded. sharedHome is
// "" for a home of the session's own; sessions passing the same non-empty name
// share one home. ctx must carry uuid's grant lock (WithGrantLock).
//
// Every session gets a hold of its own, even in a shared home, and a hold is
// two files answering two different questions. The session file's flock says
// a process holding the session is alive -- the ccdad that took it, and on
// Unix the claude it hands the lock to (ChildLock) -- and the kernel is its
// only authority. The record beside it says the session's grant is not yet
// accounted for in the store, and it outlives every process: a carry-back
// that failed, or a ccdad killed while its claude went on running, leaves the
// store holding a login the session may have rotated past -- a refresh token
// spent, or one whose spending would revoke the session's newer grant. Until
// the store holds a login the record does not name, that stored login is
// held exactly as a running session's is (SessionHoldsGrant).
func HoldSessionGrant(ctx context.Context, uuid, sharedHome string, seeded cclink.Blob) (*SessionHold, error) {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return nil, err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return nil, err
	}
	home := sharedHome
	if home == "" {
		home = ownHome
	} else if home == ownHome || strings.ContainsAny(home, `/\.`) {
		return nil, fmt.Errorf("%q cannot name a shared credential home", sharedHome)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", dir, err)
	}
	name := home + "." + rand.Text()
	// The record first: under the grant lock nobody looks between the two.
	if err := writeSessionRecord(dir, name, sessionRecord{Logins: []string{loginHashOf(seeded)}}); err != nil {
		return nil, err
	}
	fl := flock.New(filepath.Join(dir, name+sessionHoldSuffix))
	ok, err := fl.TryRLock()
	if err == nil && !ok {
		// A file nobody else has ever named: only a kernel that cannot
		// lock it gets here.
		err = fmt.Errorf("%w: %s could not be locked", ErrLockBusy, fl.Path())
	}
	if err != nil {
		// Nothing has been handed out yet, so the record holds nothing.
		_ = removeSessionHold(dir, name)
		return nil, classifyLockError(err)
	}
	return &SessionHold{uuid: uuid, dir: dir, name: name, fl: fl}, nil
}

// SetHome records the session's credential home, for `ccdad doctor` to name
// once the session has ended without carrying back. A nil hold records
// nothing.
func (h *SessionHold) SetHome(ctx context.Context, home string) error {
	if h == nil {
		return nil
	}
	return WithGrantLock(ctx, h.uuid, func(context.Context) error {
		rec, _, bad := readSessionRecord(h.dir, h.name)
		if bad {
			return nil
		}
		rec.Home = home
		return writeSessionRecord(h.dir, h.name, rec)
	})
}

// Carrying adds the login about to be carried back from the session's home
// into the store to the record of every session in that home, BEFORE the
// store is written: once it is, the stored login is a generation those
// sessions' Claude Code may rotate past. ctx must carry the grant lock. A nil
// hold carries nothing.
func (h *SessionHold) Carrying(ctx context.Context, login cclink.Blob) error {
	if h == nil {
		return nil
	}
	if err := requireGrantLock(ctx, h.uuid); err != nil {
		return err
	}
	home, _, _ := strings.Cut(h.name, ".")
	if home == ownHome {
		return addToRecords(h.dir, []string{h.name}, loginHashOf(login))
	}
	return CarryingFromHome(ctx, h.uuid, home, login)
}

// CarryingFromHome is Carrying for every session of the shared home
// sharedHome names, for a carry-back no session of it is making -- a
// profile's leftovers carried back before its next session is seeded.
func CarryingFromHome(ctx context.Context, uuid, sharedHome string, login cclink.Blob) error {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return err
	}
	names, err := holdNames(dir)
	if err != nil {
		return err
	}
	var same []string
	for _, name := range names {
		if home, _, _ := strings.Cut(name, "."); home == sharedHome {
			same = append(same, name)
		}
	}
	return addToRecords(dir, same, loginHashOf(login))
}

func addToRecords(dir string, names []string, loginHash string) error {
	for _, name := range names {
		rec, found, bad := readSessionRecord(dir, name)
		if !found || bad {
			continue
		}
		if !slices.Contains(rec.Logins, loginHash) {
			rec.Logins = append(rec.Logins, loginHash)
		}
		if err := writeSessionRecord(dir, name, rec); err != nil {
			return err
		}
	}
	return nil
}

// ChildLock opens the session file again and locks it shared, for the
// session's claude to inherit (exec.Cmd.ExtraFiles): a flock belongs to the
// open file, so the hold then reads as running for as long as the claude
// does, even once the ccdad that started it has died. The caller closes its
// own copy once the child has started or failed to; it never unlocks it,
// which would unlock the child's too. Nil, with no error, where a lock does
// not pass to a child (Windows): there a ccdad that dies leaves only the
// record. A nil hold answers nil.
func (h *SessionHold) ChildLock() (*os.File, error) {
	if h == nil {
		return nil, nil
	}
	return childLock(filepath.Join(h.dir, h.name+sessionHoldSuffix))
}

// Settle gives the hold back once the session's grant is accounted for in
// the store: carried back, or never handed to a Claude Code at all. Only this
// session's hold goes; another session in the same home keeps its own. A nil
// hold settles nothing.
func (h *SessionHold) Settle(ctx context.Context) error {
	if h == nil {
		return nil
	}
	uerr := h.fl.Unlock()
	err := WithGrantLock(ctx, h.uuid, func(context.Context) error {
		return removeSessionHold(h.dir, h.name)
	})
	return errors.Join(uerr, err)
}

// Abandon gives the hold's lock back and keeps its record: the session ended
// and its grant was NOT carried back, so the stored login stays held until
// the store holds one the record does not name. A nil hold abandons nothing.
func (h *SessionHold) Abandon() error {
	if h == nil {
		return nil
	}
	return h.fl.Unlock()
}

// SettleSessionHome forgets the records of the shared home sharedHome names
// whose sessions are not running, once what that home holds has been carried
// back into the store. ctx must carry uuid's grant lock.
func SettleSessionHome(ctx context.Context, uuid, sharedHome string) error {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return err
	}
	names, err := holdNames(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if home, _, _ := strings.Cut(name, "."); home != sharedHome {
			continue
		}
		running, err := sessionRunning(filepath.Join(dir, name+sessionHoldSuffix))
		if err != nil {
			return err
		}
		if !running {
			if err := removeSessionHold(dir, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// SessionHoldsGrant reports whether a session holds uuid's grant in a
// credential home other than the one exceptSharedHome names ("" excepts
// none): one running now, or one whose grant was never carried back while
// stored -- the account's stored login -- is a login its record names. ctx
// must carry uuid's grant lock. An error is a hold that could not be ruled
// out, and a caller about to spend the grant reads it as one.
func SessionHoldsGrant(ctx context.Context, uuid, exceptSharedHome string, stored cclink.Blob) (bool, error) {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return false, err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return false, err
	}
	storedHash := loginHashOf(stored)
	names, err := holdNames(dir)
	if err != nil {
		return false, err
	}
	held := false
	for _, name := range names {
		home, _, _ := strings.Cut(name, ".")
		running, err := sessionRunning(filepath.Join(dir, name+sessionHoldSuffix))
		if err != nil {
			return false, err
		}
		rec, found, bad := readSessionRecord(dir, name)
		if !running && (!found || !rec.holds(storedHash) || (!bad && rec.Home == "")) {
			// Nobody holds it, and its record -- if it has one -- names
			// no login the store holds: whatever the session did with its
			// grant, the store has moved past it. Or it never recorded its
			// home, which a session does once the home holds its login and
			// before its claude starts (SessionHold.SetHome): its ccdad
			// died with nothing handed to a Claude Code. Under the grant lock no
			// session is between writing its record and locking its file,
			// so removing them cannot hide a hold.
			_ = removeSessionHold(dir, name)
			continue
		}
		if exceptSharedHome == "" || home != exceptSharedHome {
			held = true
		}
	}
	return held, nil
}

// SharedHomeState is what the sessions of the shared home sharedHome names
// say about it: running, a session is running there now; ready, one of those
// has recorded the home (SessionHold.SetHome), which a session does once the
// home holds the login it was seeded with; left, a session of it that is not
// running kept its record. ctx must carry uuid's grant lock.
func SharedHomeState(ctx context.Context, uuid, sharedHome string) (running, ready, left bool, err error) {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return false, false, false, err
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return false, false, false, err
	}
	names, err := holdNames(dir)
	if err != nil {
		return false, false, false, err
	}
	for _, name := range names {
		if home, _, _ := strings.Cut(name, "."); home != sharedHome {
			continue
		}
		on, err := sessionRunning(filepath.Join(dir, name+sessionHoldSuffix))
		if err != nil {
			return false, false, false, err
		}
		rec, found, _ := readSessionRecord(dir, name)
		switch {
		case on:
			running = true
			ready = ready || rec.Home != ""
		case found:
			left = true
		}
	}
	return running, ready, left, nil
}

// LeftHold is the hold of a session in a home of its own that ended without
// carrying its grant back and recorded its home (LeftSessionHolds).
type LeftHold struct {
	// Home is the session's credential home.
	Home string
	uuid string
	dir  string
	name string
}

// LeftSessionHolds is every hold of uuid's sessions in homes of their own
// that nothing is running for any more -- no ccdad, and no claude holding
// the lock it inherited (ChildLock) -- and that recorded its home, for the
// next session of the account to carry back and forget. ctx must carry
// uuid's grant lock. Nil where a child cannot inherit a lock (ChildLocksPass):
// there a hold nothing holds may still be a claude running.
func LeftSessionHolds(ctx context.Context, uuid string) ([]LeftHold, error) {
	if err := requireGrantLock(ctx, uuid); err != nil {
		return nil, err
	}
	if !ChildLocksPass {
		return nil, nil
	}
	dir, err := grantDir(uuid)
	if err != nil {
		return nil, err
	}
	names, err := holdNames(dir)
	if err != nil {
		return nil, err
	}
	var out []LeftHold
	for _, name := range names {
		if home, _, _ := strings.Cut(name, "."); home != ownHome {
			continue
		}
		running, err := sessionRunning(filepath.Join(dir, name+sessionHoldSuffix))
		if err != nil {
			return nil, err
		}
		rec, found, bad := readSessionRecord(dir, name)
		if running || !found || bad || rec.Home == "" {
			continue
		}
		out = append(out, LeftHold{Home: rec.Home, uuid: uuid, dir: dir, name: name})
	}
	return out, nil
}

// Carrying is SessionHold.Carrying for a left session's carry-back.
func (l LeftHold) Carrying(ctx context.Context, login cclink.Blob) error {
	if err := requireGrantLock(ctx, l.uuid); err != nil {
		return err
	}
	return addToRecords(l.dir, []string{l.name}, loginHashOf(login))
}

// Forget removes the hold once its session's grant is accounted for in the
// store. ctx must carry the grant lock.
func (l LeftHold) Forget(ctx context.Context) error {
	if err := requireGrantLock(ctx, l.uuid); err != nil {
		return err
	}
	return removeSessionHold(l.dir, l.name)
}

// HeldRecord is a session's record that holds the stored login, as read
// without the grant lock (SessionHoldRecords).
type HeldRecord struct {
	// Home is the session's credential home, "" when it never recorded one.
	Home string
	// Shared is the shared home's name, "" for a home of the session's own.
	Shared string
	// Path is the record's file.
	Path string
	// Unreadable is a record that could not be read or parsed: it holds
	// every stored login, a new one included, until it is removed.
	Unreadable bool
}

// SessionHoldRecords is every session record of uuid that holds stored, the
// account's stored login: a session running now, or one that ended without
// carrying its grant back. Asked without the grant lock, so it creates and
// clears nothing, and it takes no lock either -- a lock taken here would read,
// to a caller holding the grant lock, as a session running.
func SessionHoldRecords(uuid string, stored cclink.Blob) ([]HeldRecord, error) {
	dir, err := grantDir(uuid)
	if err != nil {
		return nil, err
	}
	names, err := holdNames(dir)
	if err != nil {
		return nil, err
	}
	storedHash := loginHashOf(stored)
	var out []HeldRecord
	for _, name := range names {
		raw, rerr := atomicfile.ReadFile(filepath.Join(dir, name+sessionRecordSuffix))
		if errors.Is(rerr, os.ErrNotExist) {
			continue
		}
		var rec sessionRecord
		bad := rerr != nil || json.Unmarshal(raw, &rec) != nil || len(rec.Logins) == 0
		if !bad && (!rec.holds(storedHash) || rec.Home == "") {
			// A record with no home is a session not started yet, or one
			// whose ccdad died before it started: see SessionHoldsGrant.
			continue
		}
		shared, _, _ := strings.Cut(name, ".")
		if shared == ownHome {
			shared = ""
		}
		out = append(out, HeldRecord{Home: rec.Home, Shared: shared,
			Path: filepath.Join(dir, name+sessionRecordSuffix), Unreadable: bad})
	}
	return out, nil
}

// SessionHoldsGrantHint is SessionHoldsGrant asked without the grant lock,
// for a plan choosing between accounts rather than a write: what it answers
// may change before anything acts on it, and the decision to act is taken
// again under the lock (switcher.Execute). It reads records only (see
// SessionHoldRecords), and a failure to read reads as held: either costs the
// plan one candidate for one pass.
func SessionHoldsGrantHint(uuid string, stored cclink.Blob) bool {
	recs, err := SessionHoldRecords(uuid, stored)
	return err != nil || len(recs) > 0
}

// holdNames is every session hold in dir, by name: a session file, a record,
// or both.
func holdNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		for _, suffix := range []string{sessionHoldSuffix, sessionRecordSuffix} {
			if name, ok := strings.CutSuffix(e.Name(), suffix); ok && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

// sessionRunning reports whether a process holds the session file at path:
// its session is running. Asked only under the grant lock, by callers that
// take no other lock on it.
func sessionRunning(path string) (bool, error) {
	fl := flock.New(path, flock.SetFlag(os.O_RDONLY))
	free, err := fl.TryLock()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, classifyLockError(err)
	}
	if !free {
		return true, nil
	}
	return false, fl.Unlock()
}

// readSessionRecord reads a session's record. One that cannot be read or
// parsed is found and bad, naming a login that cannot be read: it holds
// whatever is stored, as an unreadable record of spent logins does, and is
// never written over -- that would hide it from `ccdad doctor`, the one place
// that names its file.
func readSessionRecord(dir, name string) (rec sessionRecord, found, bad bool) {
	raw, err := atomicfile.ReadFile(filepath.Join(dir, name+sessionRecordSuffix))
	if errors.Is(err, os.ErrNotExist) {
		return sessionRecord{}, false, false
	}
	// A record naming no login at all -- `{}`, `null` -- is no record this
	// code writes, and is as unreadable as one that does not parse.
	if err != nil || json.Unmarshal(raw, &rec) != nil || len(rec.Logins) == 0 {
		return sessionRecord{Logins: []string{""}}, true, true
	}
	return rec, true, false
}

func writeSessionRecord(dir, name string, rec sessionRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(dir, name+sessionRecordSuffix), raw, 0o600)
}

// removeSessionHold removes a session's record and its session file, once the
// caller has found that they hold nothing. Retried as a store file's removal
// is, since on Windows a reader holding one open makes a single delete fail.
func removeSessionHold(dir, name string) error {
	if err := atomicfile.Remove(filepath.Join(dir, name+sessionRecordSuffix)); err != nil {
		return err
	}
	return atomicfile.Remove(filepath.Join(dir, name+sessionHoldSuffix))
}

// loginHashOf is the LoginHash of b's login, "" when it carries none.
func loginHashOf(b cclink.Blob) string {
	id := cclink.LoginIdentity(b)
	if id == "" {
		return ""
	}
	return LoginHash(id)
}
