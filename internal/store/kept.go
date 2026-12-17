package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/provider"
)

// Kept logins: a login a `ccdad` command was about to write over in Claude
// Code's stores while nobody could say whose it was.
//
// Claude Code refreshes the live login itself, and the login it mints is the
// only copy of that account's grant until something stores it (the daemon
// adopts it on its next tick). A switch that writes over it first -- with no
// daemon running, or with the profile endpoint unable to answer -- would
// throw the grant away, and the account's stored refresh token is the one
// Claude Code just spent. So the command keeps the login here first, and
// every process that names logins (liveowner.Namer.NameKept) names it from
// here, and adopts it, exactly as it would have from the store it left.
//
// It is a directory of its own, beside the credentials directory and NOT in
// it: a file in there that no account names is an orphan that doctor tells
// the user to delete (OrphanCredentialsAt), and a kept login is not one. Each
// file is the login's account-scoped keys (cclink.Extract), at 0600, named by
// its LoginHash -- so keeping the same login twice is one file -- and it is
// read with no lock: every write of a kept login is a rename, and its one
// refresh is claimed by creating a marker beside it exclusively
// (ClaimKeptRefresh).

// KeptLoginsDir is the directory under the store home.
const KeptLoginsDir = "unnamed-logins"

// ShortHash is a kept login's LoginHash cut to what a reader matches its file
// by: what every line about a kept login names it with, never a token.
func ShortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// keptByKey is the key of a kept file that says what was true when the login
// was kept (KeptBy). It is not an account-scoped key (cclink.AccountScopedKeys),
// so nothing that adopts a kept login carries it anywhere, and KeptLogins takes
// it out of the login it answers.
const keptByKey = "ccdadKept"

// refreshSuffix names a kept login's RECOVERY MARKER: <hash>.refresh beside
// <hash>.json. It exists from the moment one process claims the login's one
// refresh (ClaimKeptRefresh), or a naming says something else may carry the
// login on (MarkKeptCarried), and it is created O_EXCL, so of a daemon and a
// command reaching the same login, one refreshes it and the other does not --
// with no lock, as the rest of this directory has none.
const refreshSuffix = ".refresh"

// The marker's words. An empty marker is one whose creator has not written
// its word yet, and reads as refreshing: either way the login is not
// refreshed again.
const (
	markRefreshing = "refreshing"
	markCarried    = "carried"
	markRejected   = "rejected"
	markRefreshed  = "refreshed "
)

// KeptRefreshInFlight is how long a claimed refresh whose outcome is not
// recorded yet is taken to be in flight: a token request is bounded at thirty
// seconds, and naming the pair it mints at a minute more. While it is, the
// kept login holds as a pending one does -- the pair it is minting is on no
// disk yet -- and once it has passed, the claim is one a process died holding.
const KeptRefreshInFlight = 5 * time.Minute

// maxKeptRecoveries is how many times one kept grant is refreshed to be named.
// A pair a recovery minted is held nowhere else, so refreshing it again when
// its own access token runs out unnamed spends nothing anybody holds; but an
// endpoint that will never name it would have it refreshed, and hold stale
// stored logins, for good.
const maxKeptRecoveries = 3

// keptGrantLifetime bounds how long a kept login is worth recovering when it
// does not say when its refresh token expires: refresh tokens have been
// observed to last about four weeks.
const keptGrantLifetime = 30 * 24 * time.Hour

// KeptBy is what was true when a login was kept that a later pass decides
// from: Active is the account ccdad had last made live, "" for none; Minted is
// how many times ccdad refreshed this grant to name it -- 0 for a login taken
// from Claude Code's stores, which a running session may still hold.
type KeptBy struct {
	Active string `json:"active"`
	Minted int    `json:"minted,omitempty"`
}

// minted reports whether ccdad minted this pair itself, so that no Claude
// Code store or session has ever held it.
func (b *KeptBy) minted() bool { return b != nil && b.Minted > 0 }

// Recovery is where a kept login stands in its one refresh (Namer.NameKept in
// internal/liveowner).
type Recovery uint8

const (
	// RecoveryNone: no refresh was started, and nothing said another login may
	// carry this one on.
	RecoveryNone Recovery = iota
	// RecoveryStarted: a refresh was claimed and its outcome never recorded --
	// in flight, or interrupted after the token endpoint may have spent the
	// grant. It is never refreshed again.
	RecoveryStarted
	// RecoveryCarried: a login was named since this one was kept that may be
	// its next generation (Namer.Name), so its refresh token may be spent and
	// presenting it may revoke the login that spent it. It is not refreshed.
	RecoveryCarried
	// RecoveryRejected: the token endpoint refused its refresh token as
	// spent. Nothing can recover it.
	RecoveryRejected
	// RecoveryRefreshed: refreshed, and the new pair kept as Successor; this
	// file is what is left to drop.
	RecoveryRefreshed
)

// KeptLogin is one kept login: its LoginHash, its account-scoped keys, when it
// was kept (the file's modification time), what was true then (nil for a login
// kept before KeptBy was recorded), and where its one refresh stands.
type KeptLogin struct {
	Hash      string
	Login     cclink.Blob
	KeptAt    time.Time
	By        *KeptBy
	Recovery  Recovery
	MarkedAt  time.Time
	Successor string
}

// Nameable reports whether the identity oracle can still be asked about the
// kept login: it is asked with the login's access token, so not when it has
// none and not once that has expired. A login that does not say when it
// expires is.
func (k KeptLogin) Nameable(now time.Time) bool {
	if _, ok := cclink.AccessToken(k.Login); !ok {
		return false
	}
	at, ok := cclink.LoginExpiry(k.Login)
	return !ok || now.Before(at)
}

// Recoverable reports whether a kept login the oracle can no longer be asked
// about can still be made nameable: it carries a refresh token that has not
// run out, its refresh has not been started or ruled out, and ccdad has not
// already refreshed this grant as often as it will (maxKeptRecoveries).
func (k KeptLogin) Recoverable(now time.Time) bool {
	if k.Nameable(now) || k.Recovery != RecoveryNone {
		return false
	}
	if _, ok := cclink.RefreshToken(k.Login); !ok {
		return false
	}
	if k.By != nil && k.By.Minted >= maxKeptRecoveries {
		return false
	}
	if at, ok := refreshTokenExpiry(k.Login); ok {
		return now.Before(at)
	}
	return k.KeptAt.IsZero() || now.Sub(k.KeptAt) < keptGrantLifetime
}

// InFlight reports whether a refresh of the kept login was claimed a moment
// ago and its outcome is not recorded yet (KeptRefreshInFlight).
func (k KeptLogin) InFlight(now time.Time) bool {
	return k.Recovery == RecoveryStarted && now.Sub(k.MarkedAt) < KeptRefreshInFlight
}

// Pending reports whether a kept login may still be named -- by asking, by
// refreshing it once first, or by the refresh in flight -- and so may still
// turn out to be a managed account's only live grant.
func (k KeptLogin) Pending(now time.Time) bool {
	return k.Nameable(now) || k.Recoverable(now) || k.InFlight(now)
}

// refreshTokenExpiry is when a login's refresh token runs out, when it says.
func refreshTokenExpiry(login cclink.Blob) (time.Time, bool) {
	var payload struct {
		RefreshTokenExpiresAt *int64 `json:"refreshTokenExpiresAt"`
	}
	if json.Unmarshal(login["claudeAiOauth"], &payload) != nil || payload.RefreshTokenExpiresAt == nil {
		return time.Time{}, false
	}
	return time.UnixMilli(*payload.RefreshTokenExpiresAt), true
}

func keptDir() (string, error) {
	root, err := spentRecordRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, KeptLoginsDir), nil
}

// KeepLogin keeps login and answers the file it is in, and whether this call
// created it rather than finding it kept already. by is what was true when it
// was kept, nil for nothing known. A login with no identity is not one
// anything could name or adopt, and is refused.
func KeepLogin(login cclink.Blob, by *KeptBy) (path string, created bool, err error) {
	id := cclink.LoginIdentity(login)
	if id == "" {
		return "", false, errors.New("the login carries no token to keep")
	}
	dir, err := keptDir()
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false, fmt.Errorf("creating %s: %w", dir, err)
	}
	doc := cclink.Extract(login)
	if by != nil {
		raw, err := json.Marshal(by)
		if err != nil {
			return "", false, fmt.Errorf("encoding the login: %w", err)
		}
		doc[keptByKey] = raw
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return "", false, fmt.Errorf("encoding the login: %w", err)
	}
	path = filepath.Join(dir, LoginHash(id)+".json")
	// The same refresh token kept already, from the other store or an earlier
	// command, with an access token that lasts at least as long: that copy is
	// the one to name it with, and it stays.
	if raw, err := atomicfile.ReadFile(path); err == nil {
		var prior cclink.Blob
		if json.Unmarshal(raw, &prior) == nil && !cclink.IssuedAfter(login, prior) {
			// Seen in a store again: KeptAt is the last time it was, which is
			// what a session that may have read it is measured against.
			now := time.Now()
			_ = os.Chtimes(path, now, now)
			return path, false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("reading %s: %w", path, err)
	}
	_, statErr := os.Stat(path)
	// A marker left from an earlier keep of this same login stays: a refresh
	// token it says is spent, or may be, is that whoever keeps it again.
	created = errors.Is(statErr, os.ErrNotExist)
	if err := atomicfile.WriteFile(path, encoded, 0o600); err != nil {
		return "", false, err
	}
	return path, created, nil
}

// KeptLogins answers every kept login, in hash order. A store that has kept
// none -- no directory -- answers none. A directory that cannot be read is an
// error, and so is a kept file or recovery marker that cannot be read: a
// caller deciding whether a stored login is safe to refresh must read either
// as a login it cannot rule out. A file that reads and does not parse as the
// login its name says is skipped: nothing could name or adopt it, holding for
// it would hold for good, and an interrupted write's temp file is not a kept
// login.
func KeptLogins() ([]KeptLogin, error) {
	root, err := spentRecordRoot()
	if err != nil {
		return nil, err
	}
	return KeptLoginsAt(root)
}

// KeptLoginsAt is KeptLogins for the store at root, creating nothing: what
// `ccdad doctor` reads.
func KeptLoginsAt(root string) ([]KeptLogin, error) {
	// A file that vanishes between the listing and its read was dropped --
	// and a refresh writes its pair BEFORE dropping its predecessor, so a
	// listing taken before the pair was written would miss both. The
	// directory is listed again until a pass reads every file it listed.
	for range 5 {
		kept, vanished, err := keptLoginsOnce(root)
		if err != nil || !vanished {
			return kept, err
		}
	}
	return nil, errors.New("the kept logins kept changing while they were read")
}

func keptLoginsOnce(root string) ([]KeptLogin, bool, error) {
	dir := filepath.Join(root, KeptLoginsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("reading %s: %w", dir, err)
	}
	var kept []KeptLogin
	vanished := false
	for _, e := range entries {
		hash, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := atomicfile.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			// Dropped since the listing: another process settled it, or
			// refreshed it and kept the pair under a name not listed.
			vanished = true
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("reading %s: %w", e.Name(), err)
		}
		var login cclink.Blob
		if json.Unmarshal(raw, &login) != nil || LoginHash(cclink.LoginIdentity(login)) != hash {
			continue
		}
		k := KeptLogin{Hash: hash, Login: login}
		if by, ok := login[keptByKey]; ok {
			delete(login, keptByKey)
			var b KeptBy
			if json.Unmarshal(by, &b) == nil {
				k.By = &b
			}
		}
		if info, err := e.Info(); err == nil {
			k.KeptAt = info.ModTime()
		}
		if k.Recovery, k.MarkedAt, k.Successor, err = readMarker(dir, hash); err != nil {
			return nil, false, err
		}
		kept = append(kept, k)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Hash < kept[j].Hash })
	return kept, vanished, nil
}

func readMarker(dir, hash string) (Recovery, time.Time, string, error) {
	path := filepath.Join(dir, hash+refreshSuffix)
	raw, err := atomicfile.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return RecoveryNone, time.Time{}, "", nil
	case err != nil:
		return RecoveryNone, time.Time{}, "", fmt.Errorf("reading %s%s: %w", hash, refreshSuffix, err)
	}
	var at time.Time
	if info, err := os.Stat(path); err == nil {
		at = info.ModTime()
	}
	word := strings.TrimSpace(string(raw))
	switch {
	case word == markCarried:
		return RecoveryCarried, at, "", nil
	case word == markRejected:
		return RecoveryRejected, at, "", nil
	case strings.HasPrefix(word, markRefreshed):
		return RecoveryRefreshed, at, strings.TrimPrefix(word, markRefreshed), nil
	}
	return RecoveryStarted, at, "", nil
}

// DropKeptLogin removes a kept login, by hash, and its recovery marker. One
// already gone is not an error: two processes naming the same login both drop
// it. The login goes first: a marker left without its login is inert, and a
// login left without its marker could be refreshed a second time.
func DropKeptLogin(hash string) error {
	dir, err := keptDir()
	if err != nil {
		return err
	}
	for _, name := range []string{hash + ".json", hash + refreshSuffix} {
		if err := atomicfile.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ClaimKeptRefresh claims a kept login's one refresh, and reports whether this
// call has it: false when another process claimed it first, or a naming ruled
// it out (MarkKeptCarried). A claim that is never recorded or released stands
// for good, and the login is never refreshed again -- the direction to fail
// in when the token endpoint may have spent the grant.
//
// A claim is taken against the login as it is on disk NOW, not as the caller
// listed it: a process that read the list, and then lost the race to one that
// refreshed the login, recorded the pair and dropped both files, would
// otherwise find no marker and claim a refresh token that is already spent.
// Dropping removes the login before its marker, so a login still on disk
// after the claim is one nobody has finished with.
func ClaimKeptRefresh(hash string) (bool, error) {
	claimed, err := createMarker(hash, markRefreshing)
	if !claimed || err != nil {
		return false, err
	}
	dir, err := keptDir()
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(filepath.Join(dir, hash+".json")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, ReleaseKeptRefresh(hash)
		}
		return false, err
	}
	return true, nil
}

// ReleaseKeptRefresh gives a claim back after a refresh the token endpoint
// never answered, or answered with an outage: the grant is unspent, and the
// next pass may try again.
func ReleaseKeptRefresh(hash string) error {
	dir, err := keptDir()
	if err != nil {
		return err
	}
	if err := atomicfile.Remove(filepath.Join(dir, hash+refreshSuffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// MarkKeptRejected records, under a claim this process holds, that the token
// endpoint refused the kept login's refresh token as spent. The login stays,
// holding nothing: it is not this process's to delete what may still be
// evidence, and `ccdad doctor` says it can go.
func MarkKeptRejected(hash string) error {
	dir, err := keptDir()
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(dir, hash+refreshSuffix), []byte(markRejected), 0o600)
}

// MarkKeptCarried records that a login named since this one was kept may be
// its next generation, so it is never refreshed: its refresh token may be the
// one that generation's refresh spent. A login whose refresh is already
// claimed, or gone, is left as it is.
func MarkKeptCarried(hash string) error {
	dir, err := keptDir()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, hash+".json")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	_, err = createMarker(hash, markCarried)
	return err
}

func createMarker(hash, word string) (bool, error) {
	dir, err := keptDir()
	if err != nil {
		return false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, hash+refreshSuffix), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	_, werr := f.WriteString(word)
	// Synced before the claim is acted on: the refresh that follows spends
	// the grant, and a claim that a crash could undo would let the next pass
	// spend it again.
	if err := errors.Join(werr, f.Sync(), f.Close(), syncDir(dir)); err != nil {
		// Created whatever it says -- an empty marker reads as a refresh in
		// flight, and nothing refreshes the login again -- but not a claim
		// to act on.
		return false, err
	}
	return true, nil
}

// RecordKeptRefresh keeps fresh, the pair k's one refresh minted, and drops
// k, answering the file fresh is in. Ordered so a crash at any point leaves
// the new pair on disk once it has been written: fresh is kept FIRST, then the
// marker says where it went, then k and its marker go. A pass that finds k
// with a marker that names its successor drops k (Namer.NameKept).
//
// The pair is kept as one ccdad minted (KeptBy.Minted): no Claude Code store
// or session has held it, so no later login can be its next generation, and
// refreshing it again spends nothing anybody holds.
//
// A token response may leave the refresh token as it was. The pair is then the
// same login with a new access token, kept in k's own file in place of k --
// and only k's marker goes, since dropping k would drop the pair.
func RecordKeptRefresh(k KeptLogin, fresh cclink.Blob) (string, error) {
	by := KeptBy{Minted: 1}
	if k.By != nil {
		by = KeptBy{Active: k.By.Active, Minted: k.By.Minted + 1}
	}
	path, _, err := KeepLogin(fresh, &by)
	if err != nil {
		return "", err
	}
	next := LoginHash(cclink.LoginIdentity(fresh))
	if dir, err := keptDir(); err == nil {
		// The pair's directory entry is on disk before anything that would
		// leave it the only copy.
		_ = syncDir(dir)
	}
	if next == k.Hash {
		_ = ReleaseKeptRefresh(k.Hash)
		return path, nil
	}
	dir, err := keptDir()
	if err != nil {
		return path, nil
	}
	if err := atomicfile.WriteFile(filepath.Join(dir, k.Hash+refreshSuffix), []byte(markRefreshed+next), 0o600); err != nil {
		// The new pair is kept; k's marker still says a refresh was claimed,
		// so k is never refreshed again. Only the tidying is left undone.
		return path, nil
	}
	_ = DropKeptLogin(k.Hash)
	return path, nil
}

// KeptRecoveryBlocked says why k, a kept login the oracle can no longer be
// asked about, may not be refreshed now, or "" when it may. Refreshing spends
// its refresh token, so it is refreshed only while nothing else can be holding
// that token or the generation after it:
//
//   - Claude Code's stores were read, both of them, and neither holds k: a
//     login Claude Code holds is Claude Code's to refresh.
//   - Neither holds a login nobody has named -- no stored login matches it,
//     no account superseded it, and the oracle's record does not name it --
//     because that may be k's next generation, minted by a session that still
//     had k, and it is named first (Namer.Name marks k carried when it may
//     be).
//   - Every Claude account's stored login can be read, and the oracle's
//     record can: either may name k, or a generation after it.
//   - No other kept login that is still pending and unnamed may be k's next
//     generation: one not provably issued before k (cclink.IssuedAfter) is
//     named, or recovered, first. When it was kept says nothing about that --
//     one switch keeps the newer login in the keychain item before the older
//     one in the file behind it.
//   - With a keychain item -- on macOS, whether or not one is there now -- no
//     Claude Code process that started before k was
//     kept is still running (sessionsBefore). Not because a session spends a
//     login from memory -- it reads the store again at its refresh window and
//     on a 401 and acts on what it holds then (tokens.Source.AccessToken) --
//     but because a session that was running may hold k in the stores of a
//     Claude Code home this process does not read, or may already have
//     refreshed k into a login named before k was kept, which nothing marked
//     as carrying k on (ccactivity.StartedBefore). A pair ccdad
//     minted itself (KeptBy.Minted) was never in a store, and no session read
//     it. Without an item there is only the file, which a session reads again
//     when it changes.
//
// It is the one statement of the rule, for the pass that refreshes and for
// `ccdad doctor`, which says why a kept login waits.
func KeptRecoveryBlocked(k KeptLogin, kept []KeptLogin, stores cclink.LoginStores, storesErr error,
	accounts []Account, lookup func(uuid string) (cclink.Blob, error), oracle OracleRecord,
	sessionsBefore func(t time.Time) (bool, error), now time.Time) string {
	switch {
	case storesErr != nil:
		return fmt.Sprintf("Claude Code's login stores cannot be read (%v)", storesErr)
	case stores.FileErr != nil:
		return fmt.Sprintf("Claude Code's credentials file cannot be read (%v)", stores.FileErr)
	case oracle.LoadError() != nil:
		return fmt.Sprintf("the record of which logins are named cannot be read (%v)", oracle.LoadError())
	}
	for _, a := range accounts {
		if a.Provider != provider.Claude {
			continue
		}
		if _, err := lookup(a.UUID); err != nil {
			return fmt.Sprintf("%s's stored login cannot be read (%v)", a.Label(), err)
		}
	}
	unnamed := func(id, hash string) bool {
		if _, ev := OwnerByEvidence(id, accounts, lookup); ev != NoEvidence {
			return false
		}
		_, named := oracle.NamedLogin(hash)
		return !named
	}
	id := cclink.LoginIdentity(k.Login)
	for _, login := range stores.Logins() {
		lid := cclink.LoginIdentity(login)
		switch {
		case lid == "":
			continue
		case lid == id:
			return "Claude Code holds it again"
		case unnamed(lid, LoginHash(lid)):
			return "Claude Code holds a login nobody has named yet, which may be its next generation"
		}
	}
	for _, j := range kept {
		mayBeLive := j.Pending(now) || j.Recovery == RecoveryStarted
		// Two whose order cannot be told -- the same expiry, or none -- are
		// ordered by hash, so one of them goes first rather than neither.
		older := ProvablyIssuedAfter(k.Login, j.Login) ||
			(!ProvablyIssuedAfter(j.Login, k.Login) && j.Hash < k.Hash)
		if j.Hash == k.Hash || !mayBeLive || older {
			continue
		}
		if unnamed(cclink.LoginIdentity(j.Login), j.Hash) {
			return "another kept login, still unnamed, may be its next generation"
		}
	}
	if (stores.HasItem || runtime.GOOS == "darwin") && !k.By.minted() {
		older, err := false, ErrNoSessionCheck
		if sessionsBefore != nil {
			// A minute's slack: the store is written over a moment after the
			// login is kept, and ps rounds a start time down to the second.
			older, err = sessionsBefore(k.KeptAt.Add(time.Minute))
		}
		switch {
		case err != nil:
			return fmt.Sprintf("whether a Claude Code session that may hold it is still open cannot be told (%v)", err)
		case older:
			return "a Claude Code session started before it was kept is still running, and may hold it"
		}
	}
	return ""
}

// ErrNoSessionCheck is KeptRecoveryBlocked asked with no way to tell which
// Claude Code sessions are running.
var ErrNoSessionCheck = errors.New("no session check was given")

// ProvablyIssuedAfter reports whether login was issued after than by
// evidence: both say when they expire, and login later (cclink.LoginExpiry).
// cclink.IssuedAfter lets a login with no expiry win, which is right for
// adoption and is no proof of order.
func ProvablyIssuedAfter(login, than cclink.Blob) bool {
	at, ok := cclink.LoginExpiry(login)
	was, wasOK := cclink.LoginExpiry(than)
	return ok && wasOK && at.After(was)
}

// syncDir makes a directory's entries durable where the platform can.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
