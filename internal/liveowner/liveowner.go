// Package liveowner names a Claude Code login nothing local can name, and
// adopts it when it is a managed account's newer login.
//
// Claude Code owns the live login's grant and refreshes it itself. The refresh
// token is the anchor attribution compares on and the server rotates it on
// every refresh, so after Claude Code refreshes, its store and ccdad's hold two
// generations of one lineage that share no field. The profile endpoint -- the
// identity ORACLE -- is what turns "these bytes match nothing" back into a
// name, and adoption is what makes the store hold the generation Claude Code
// is on again.
//
// It is one place because two kinds of process do it and must do it the same
// way: the daemon on every tick a store holds such a login, and every `ccdad`
// command about to write over Claude Code's login, which would otherwise throw
// away the only copy of a grant nothing had stored yet. What differs between
// them -- how often the oracle may be asked, what it already said, where its
// answer is written -- is what Namer and Recorder carry.
package liveowner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/identity"
	"github.com/team-mintc/ccdaddy/internal/oauth"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
	"github.com/team-mintc/ccdaddy/internal/tokens"
)

// Verdict is what naming a login established.
//
// The middle values are the reason this type exists. A login that matches no
// stored snapshot used to be read as "nobody is live", which is the answer for
// an EMPTY store and the opposite of the answer for a managed account whose
// refresh token Claude Code has just rotated.
type Verdict uint8

const (
	// Unresolved: the owner could not be established. Indistinguishable from
	// a managed account mid-rotation, so it is treated as one.
	Unresolved Verdict = iota
	// Adopted: the owner is a managed account, and the login is its stored
	// login now -- stored by this call, or already. Attribution matches again.
	Adopted
	// Foreign: the owner is an account this store does not manage. There is
	// nothing of ours in the login, so writing over it loses nothing ccdad
	// could have kept.
	Foreign
	// Owned: the owner is a managed account, and the login is NOT newer than
	// the one it has stored -- an older generation whose refresh token is
	// already spent. It is not adopted: storing it would put a dead grant
	// over a live one.
	Owned
	// AdoptFailed: the owner is a managed account and the login is NEWER than
	// its stored one -- the account's live grant -- but storing it failed.
	// The account's stored refresh token is already spent meanwhile, and
	// Adopt has recorded that (Unstored), so nothing presents it.
	AdoptFailed
)

// Resolved reports a verdict that settles whose the login is, for good: the
// ones a caller may remember the login by. Unresolved is no answer, and
// AdoptFailed is an answer whose repair is still owed -- remembering it would
// name the login from memory on every later pass, so it would never be adopted.
func (v Verdict) Resolved() bool { return v != Unresolved && v != AdoptFailed }

// Resolver asks the identity oracle whose an access token is, answering the
// account uuid.
type Resolver func(ctx context.Context, accessToken string) (uuid string, err error)

// OwnerResolver adapts the profile client to a Resolver.
//
// It returns the uuid and nothing else. The profile endpoint answers with the
// email, the organization and the tier as well, and none of that may travel
// from here: the uuid is the primary key attribution needs, and a resolver that
// handed back a whole profile would invite a caller to trust the email -- which
// is the field a recycled address can make wrong.
func OwnerResolver(c *identity.Client) Resolver {
	return func(ctx context.Context, accessToken string) (string, error) {
		p, err := c.FetchProfile(ctx, accessToken)
		if err != nil {
			return "", err
		}
		return p.AccountUUID, nil
	}
}

// Recorder is where what a naming establishes is said and kept.
type Recorder interface {
	// Logf says something worth a line: a store that could not be read or
	// written while adopting.
	Logf(format string, a ...any)
	// Record is the record of namings decided from, any not yet written
	// included.
	Record() store.OracleRecord
	// Write keeps n where every process reads it (store.SpentRecord).
	Write(n Naming)
}

// Naming is one entry of the record every process reads: login, by
// LoginHash, named as uuid's ("" for nobody's here), and -- unless NameOnly --
// the stored login of uuid it spent, by LoginHash or "" when that could not be
// read.
type Naming struct {
	UUID, Newer, Spent string
	NameOnly           bool
}

// ApplyTo makes the record in st, the way every write of it does.
func (n Naming) ApplyTo(st *store.SpentRecord) {
	st.NameLogin(n.Newer, n.UUID)
	if !n.NameOnly {
		st.RecordSpentStoredLogin(n.UUID, n.Spent, n.Newer)
	}
}

// Unstored is the naming a failed adoption leaves: live is owner's, and
// owner's stored login spent -- the one the verdict compared, nil if it could
// not be read -- is spent, by live. That is what holds owner's stored refresh
// token in every process until owner stores another login
// (store.Account.StoredLoginSpent).
func Unstored(owner store.Account, live, spent cclink.Blob) Naming {
	n := Naming{UUID: owner.UUID, Newer: store.LoginHash(cclink.LoginIdentity(live))}
	if id := cclink.LoginIdentity(spent); id != "" {
		n.Spent = store.LoginHash(id)
	}
	return n
}

// Note records the oracle's answer about a login it leaves where it is --
// nobody's here (Foreign), or a managed account's older generation (Owned) --
// where every process reads it, unless it is there already.
//
// Such a login is still one no stored record matches, and every process's
// token source holds stale stored logins while one sits in a store unnamed
// (tokens.claudeCodeMayHold). The naming is what lifts that, so it cannot live
// in one process's memory alone. An adopted login is matched by its stored
// record and needs no naming.
func Note(rec Recorder, live cclink.Blob, uuid string, v Verdict) {
	if v != Foreign && v != Owned {
		return
	}
	id := cclink.LoginIdentity(live)
	if id == "" {
		return
	}
	if named, ok := rec.Record().NamedLogin(store.LoginHash(id)); ok && named == uuid {
		return
	}
	rec.Write(Naming{UUID: uuid, Newer: store.LoginHash(id), NameOnly: true})
}

// Adopt turns the oracle's answer about live into a verdict, adopting live
// into its owner's stored login when it is the newer of the two. uuid "" is a
// login that belongs to no account here.
//
// Adoption is identity-GUARDED, and that guard is the whole safety argument.
// Writing the live blob into whichever account ccdad last switched to would be
// the cheap version and it is the one that destroys an account: if the user ran
// /login inside Claude Code, the live login is somebody else's grant, and
// storing it over a managed account's snapshot overwrites that account's only
// refresh token with a stranger's. Only a uuid the endpoint itself returned may
// name the account being written.
//
// And it is ORDERED: a login replaces the account's stored one only when it was
// issued later. Two stores can hold a login of the same account in different
// generations, and adopting the older over the newer would put a spent refresh
// token back into the store.
func Adopt(s *store.Store, live cclink.Blob, uuid string, rec Recorder) (store.Account, Verdict) {
	owner, managed := s.Get(uuid)
	if uuid == "" || !managed {
		return store.Account{}, Foreign
	}
	// Overlaid onto what the account already holds, not written in its place.
	// store.Add replaces the credential file WHOLESALE -- `ccdad add claude`
	// carries the same warning for the same reason -- so handing it Extract(live)
	// alone would delete this account's stored api-key record along with any
	// account-scoped key the live login happens not to carry, as the price of
	// adopting a refreshed token.
	//
	// Extract rather than the live blob whole for the other half of it: a
	// stored snapshot holds the account-scoped keys and nothing else, and
	// carrying this machine's device identity into one is what Extract's own
	// doc comment forbids.
	next, err := s.Credentials(owner.UUID)
	if err != nil {
		rec.Logf("could not read %s's stored login to adopt into it: %v", owner.Label(), err)
		// What is stored could not be read, so it cannot be shown to be the
		// later of the two, and the stored token is held with the spent login
		// unknown.
		rec.Write(Unstored(owner, live, nil))
		return owner, AdoptFailed
	}
	if cclink.LoginIdentity(next) == cclink.LoginIdentity(live) {
		// Already stored -- adopted on an earlier pass, or by another process.
		return owner, Adopted
	}
	if !newerThanStored(owner, live, next) {
		return owner, Owned
	}
	v, err := adoptInto(s, owner, live)
	if err != nil {
		// The rotated pair is still where it was, so nothing is lost but the
		// repair -- provided the account's spent stored token is not presented
		// meanwhile; AdoptFailed is how the caller knows, and the record is
		// how every other process does.
		rec.Logf("could not adopt the login Claude Code rotated for %s: %v", owner.Label(), err)
		// Recorded HERE, so it covers every caller, and with the stored login
		// THIS verdict compared as the spent one -- not one read again after
		// the failure. A write that failed on the store lock failed because
		// something else held it, and that something may have stored a NEWER
		// login of this account meanwhile; recorded as spent, that login
		// would hold the account for good. Recorded as `next`, the hold lifts
		// at once, because the stored login is no longer the spent one.
		rec.Write(Unstored(owner, live, next))
		return owner, AdoptFailed
	}
	return owner, v
}

// adoptInto stores live as owner's login when it is still the newer one, as a
// var so a test can describe a write that fails after another process stored
// a newer login meanwhile.
//
// The comparison Adopt made is made AGAIN here, under the store lock and
// against what is stored at that moment, and the write is the stored login
// read there with live laid over it. Adopt's own comparison was against a read
// taken before the lock: another process -- the daemon and a command, both
// naming -- may have stored a newer generation since, and writing the
// decision made before the wait would put the older one back over it.
var adoptInto = func(s *store.Store, owner store.Account, live cclink.Blob) (Verdict, error) {
	v := Adopted
	err := s.Tx(func(s *store.Store) error {
		cur, err := s.Credentials(owner.UUID)
		if err != nil {
			return err
		}
		a, ok := s.Get(owner.UUID)
		if !ok {
			return fmt.Errorf("%s left the store while its login was being adopted", owner.Label())
		}
		switch {
		case cclink.LoginIdentity(cur) == cclink.LoginIdentity(live):
			return nil
		case !newerThanStored(a, live, cur):
			v = Owned
			return nil
		}
		adopted := cclink.Blob{}
		for k, val := range cur {
			adopted[k] = val
		}
		// The live login wins on every account-scoped key, and that is the
		// point: the oracle has established these are this account's, and
		// they are a generation ahead of what the store holds.
		for k, val := range cclink.Extract(live) {
			adopted[k] = val
		}
		return s.Add(a, adopted)
	})
	return v, err
}

// newerThanStored reports whether live was issued after stored, owner's
// stored login. A login owner's store has already replaced (Superseded) never
// is, whatever the expiries say: two logins that carry no expiry each read as
// issued after the other, and adopting a superseded one would put a spent
// refresh token back over the stored grant.
func newerThanStored(owner store.Account, live, stored cclink.Blob) bool {
	return !owner.Superseded(cclink.LoginIdentity(live)) && cclink.IssuedAfter(live, stored)
}

// SetAdoptIntoForTest replaces the store write Adopt makes, until restore.
func SetAdoptIntoForTest(f func(*store.Store, store.Account, cclink.Blob) (Verdict, error)) (restore func()) {
	saved := adoptInto
	adoptInto = f
	return func() { adoptInto = saved }
}

// Namer names logins: from what is already known when it can, from the oracle
// when it must.
type Namer struct {
	// Known is what this process already knows about a login, by its
	// LoginIdentity: the account uuid, "" for nobody's here. Nil knows
	// nothing.
	Known func(loginIdentity string) (uuid string, ok bool)
	// Ask is the oracle. It is where a caller bounds how often it is asked.
	Ask Resolver
	// Remember is told what a login settled as (Verdict.Resolved), by its
	// LoginIdentity: the owner's uuid, "" for nobody's here. Nil remembers
	// nothing.
	Remember func(loginIdentity, uuid string)
	// Rec is where what a naming establishes goes.
	Rec Recorder
	// Now is the clock. Nil is time.Now.
	Now func() time.Time
	// Refresh spends a kept login's refresh token for a new pair
	// (tokens.Source.RefreshKept), Stores reads Claude Code's login stores
	// (cclink.ReadLoginStores), and SessionsBefore says whether a Claude Code
	// process that started before a time is still running
	// (ccactivity.StartedBefore): what NameKept needs to recover a kept login
	// whose access token expired before it was named
	// (store.KeptRecoveryBlocked). Recovery happens only when Refresh and
	// Stores are set; a nil either leaves such a login where it is.
	Refresh        func(ctx context.Context, login cclink.Blob) (cclink.Blob, error)
	Stores         func() (cclink.LoginStores, error)
	SessionsBefore func(t time.Time) (bool, error)
	// MayRefresh is asked before a refresh is claimed, and is where a caller
	// bounds how often the token endpoint is tried. Nil always may.
	MayRefresh func() bool
}

func (n Namer) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

// Name names one login and adopts it when it is a managed account's newer
// login (Adopt). It records nothing about a login it leaves in place; a login
// still in one of Claude Code's stores is Note's.
//
// A failure to reach the oracle answers Unresolved, never Foreign. Offline is
// not evidence that the login belongs to somebody else, and the direction to
// fail in is the one that leaves the login alone.
func (n Namer) Name(ctx context.Context, s *store.Store, login cclink.Blob) (store.Account, Verdict) {
	id := cclink.LoginIdentity(login)
	uuid, known := "", false
	if id != "" && n.Known != nil {
		uuid, known = n.Known(id)
	}
	if !known {
		token, ok := cclink.AccessToken(login)
		if !ok || n.Ask == nil {
			// A login with no access token cannot be named and cannot be used.
			return store.Account{}, Unresolved
		}
		var err error
		// Asked about as the login, so a pace takes it under the same key as
		// a retried adoption of it (Pace.Known): one login, one turn.
		if uuid, err = n.Ask(askingAbout(ctx, id), token); err != nil || uuid == "" {
			return store.Account{}, Unresolved
		}
	}
	// Before the adoption, not after: an adopted login is matched by its
	// stored record from then on and never named again, so a process that
	// died between the two would leave the kept login it may carry on
	// unmarked for good.
	carryKept(login, n.now(), n.Rec)
	owner, v := Adopt(s, login, uuid, n.Rec)
	// From either source: a naming Known found in a record rather than in the
	// caller's memory has to reach that memory too, or whatever reads the
	// memory -- the daemon's view of its stores -- never names the login.
	if id != "" && v.Resolved() && n.Remember != nil {
		n.Remember(id, owner.UUID)
	}
	return owner, v
}

// carryKept marks every kept login this naming may have carried on
// (store.MarkKeptCarried), so its one refresh never happens: login, just
// named, may be the next generation of a login kept before it, minted by a
// Claude Code session that read the kept one from a store before the switch
// wrote over it -- a session refreshes only what a store holds when it looks
// -- and then the kept login's refresh token is spent, and presenting it may
// revoke the login that spent it.
//
// Whose account the naming says is no evidence either way: whose the kept
// login is, is what nobody could say. What is evidence is WHEN: Claude Code
// refreshes a login only inside its five-minute window before expiry
// (cclink.SelfRefreshThreshold), or on a 401 once its access token is
// revoked, which only a refresh of that same login does. So nothing can have
// carried a kept login on before its window opens, and a naming before then
// leaves it alone -- which is what keeps the logins Claude Code mints for the
// account a switch installed, every few hours, from ruling out every
// recovery. A kept login that says no expiry has no window to wait for, and
// a pair ccdad minted itself was never in a store or a session.
func carryKept(login cclink.Blob, now time.Time, rec Recorder) {
	kept, err := store.KeptLogins()
	if err != nil {
		// NameKept reads the same list before it refreshes anything, so
		// nothing is refreshed while it cannot be read; said, because a read
		// that fails now and succeeds later leaves this naming unmarked.
		rec.Logf("could not read the logins ccdad kept, to mark those a login named now may carry on: %v", err)
		return
	}
	hash := store.LoginHash(cclink.LoginIdentity(login))
	for _, k := range kept {
		if k.Hash == hash || k.Recovery != store.RecoveryNone || (k.By != nil && k.By.Minted > 0) {
			continue
		}
		if at, ok := cclink.LoginExpiry(k.Login); ok && now.Before(at.Add(-cclink.SelfRefreshThreshold)) {
			continue
		}
		// Nor can a login issued before k's window opened -- one named long
		// ago and seen again -- be one: grants all last as long, so its
		// expiry is earlier than k's by at least the window.
		if exp, ok := cclink.LoginExpiry(login); ok {
			if at, kok := cclink.LoginExpiry(k.Login); kok && exp.Before(at.Add(-cclink.SelfRefreshThreshold)) {
				continue
			}
		}
		if err := store.MarkKeptCarried(k.Hash); err != nil {
			rec.Logf("could not mark a kept login as one a later login may carry on: %v", err)
		}
	}
}

// NameStores names every login in Claude Code's stores that view could not
// name -- unattributed, or named only by this process's memory -- once per
// login, notes what it leaves in place (Note), and hands each to each.
//
// Both stores, the one behind the item included: Claude Code falls back to the
// file, and a login there nobody has named holds stale stored logins as surely
// as one in the item does.
//
// LiveResolved too: a login one process's memory names and no stored record
// matches is still unnamed to every other process until the naming is
// recorded, and asking again from memory costs no request.
func (n Namer) NameStores(ctx context.Context, s *store.Store, stores cclink.LoginStores, view switcher.LoginView,
	each func(login cclink.Blob, owner store.Account, v Verdict)) {
	settled := map[string]bool{}
	for _, st := range []struct {
		login  cclink.Blob
		holder switcher.StoreHolder
	}{
		{stores.Item, view.Item},
		{stores.File, view.File},
	} {
		unnamed := st.holder.State == switcher.LiveUnattributed || st.holder.State == switcher.LiveResolved
		if !unnamed || st.holder.ID == "" || settled[st.holder.ID] {
			continue
		}
		owner, v := n.Name(ctx, s, st.login)
		// Settled only by an answer: two stores can hold one refresh token
		// beside two different access tokens, and the one that could not be
		// asked with is no reason not to ask with the other.
		settled[st.holder.ID] = v.Resolved()
		Note(n.Rec, st.login, owner.UUID, v)
		if each != nil {
			each(st.login, owner, v)
		}
	}
}

// NameKept names the logins a command kept before writing over them
// (store.KeptLogins), and drops each once it is settled: adopted, an older
// generation, nobody's here, or provably a managed account's by local
// evidence alone -- stored, or superseded -- which costs no ask. One whose
// adoption failed stays, and is tried again on the next pass; so does one the
// oracle could not name.
//
// A kept login whose access token has expired cannot be named by asking any
// more -- the oracle is asked with that token -- and it may still be the only
// copy of a managed account's grant, whose stored refresh token is the one
// that login's own refresh spent. So it is RECOVERED: refreshed once
// (Namer.Refresh), while nothing else can be holding it or the generation
// after it (store.KeptRecoveryBlocked), the new pair kept before anything else
// is done with it (store.RecordKeptRefresh), and that pair named and adopted
// as any kept login is. Until then it holds stale stored logins as an unnamed
// kept login does (tokens.keptMayHold). One whose refresh was ruled out -- a
// later login may carry it on, the token endpoint calls it spent, or a
// refresh was claimed and its outcome never recorded -- stays, holds nothing,
// and is `ccdad doctor`'s to show. Unless it is named already: the oracle
// said whose it is and storing it failed, so it is adopted again with no ask
// and no refresh, however old its access token.
//
// It reports whether it adopted, or named and failed to store, a managed
// account's newer login: the stored logins changed under whatever the caller
// decided before calling.
func (n Namer) NameKept(ctx context.Context, s *store.Store, now time.Time) (named bool) {
	kept, err := store.KeptLogins()
	if err != nil {
		n.Rec.Logf("could not read the logins ccdad kept before writing over them: %v", err)
		return false
	}
	for _, k := range kept {
		// Asked afresh for each: an adoption a moment ago changed what the
		// store holds.
		id := cclink.LoginIdentity(k.Login)
		_, ev := store.OwnerByEvidence(id, s.Accounts(), s.Credentials)
		if ev != store.NoEvidence || k.Recovery == store.RecoveryRefreshed {
			// Settled by local evidence, or refreshed and its successor kept
			// by a pass interrupted before it dropped this one.
			n.drop(k.Hash)
			continue
		}
		// Named already, in this process's memory or the record every
		// process reads. The record is read here as well as through Known,
		// which may hold its answer back to bound how often a failed adoption
		// is retried: held back is not unnamed, and an unnamed login past its
		// expiry is the one that is refreshed.
		_, known := n.Rec.Record().NamedLogin(k.Hash)
		if !known && n.Known != nil {
			_, known = n.Known(id)
		}
		orig, persisted := k.Hash, true
		if !known && !k.Nameable(now) {
			var ok bool
			if k, persisted, ok = n.recover(ctx, s, k, kept, now); !ok {
				continue
			}
		}
		// One that still cannot be asked about is named from what is known,
		// with no ask: its access token would only spend the pace. Known is
		// consulted once more, inside Name -- above it was asked only when
		// the record does not name the login, which costs no retry of a
		// failed adoption (Pace.Known).
		m := n
		if !k.Nameable(now) {
			m.Ask = nil
		}
		_, v := m.Name(ctx, s, k.Login)
		named = named || v == Adopted || v == AdoptFailed
		switch {
		case v.Resolved():
			n.drop(k.Hash)
			if orig != k.Hash {
				// A pair named from memory, its predecessor still on disk
				// with the claim it was refreshed under.
				n.drop(orig)
			}
		case !persisted:
			// Unresolved, or named and not stored: the pair is in this
			// process's memory alone, and its predecessor is spent.
			n.Rec.Logf("the login ccdad refreshed to name a kept login (%s) is held nowhere: it could not be "+
				"kept, and the profile endpoint has not said whose it is", store.ShortHash(orig))
		}
	}
	return named
}

func (n Namer) drop(hash string) {
	if err := store.DropKeptLogin(hash); err != nil {
		n.Rec.Logf("could not drop a kept login that is settled: %v", err)
	}
}

// recover refreshes k once and answers the kept login that refresh minted,
// whether it is on disk, and whether there is one to name.
//
// The claim stands -- the login is never refreshed again -- unless the token
// endpoint provably did not spend the refresh token (spentNothing). A request that connected and lost its answer, or was cancelled, or
// came back as a body that does not parse, may have spent it, and presenting
// it again could revoke the pair the lost answer carried.
func (n Namer) recover(ctx context.Context, s *store.Store, k store.KeptLogin, kept []store.KeptLogin,
	now time.Time) (store.KeptLogin, bool, bool) {
	if n.Refresh == nil || n.Stores == nil || !k.Recoverable(now) {
		return k, false, false
	}
	// Before the stores are read and the process table is: both cost a
	// process, and a login that stays blocked is asked about on every pass.
	if n.MayRefresh != nil && !n.MayRefresh() {
		return k, false, false
	}
	// The stores FIRST, the kept logins after: a command keeps a login before
	// it writes over the store holding it, so a login read in neither is one
	// written after both reads. The list the pass started from may be older
	// than another command's keep.
	stores, storesErr := n.Stores()
	kept, err := store.KeptLogins()
	if err != nil {
		return k, false, false
	}
	current := false
	for _, cur := range kept {
		if cur.Hash == k.Hash && cur.Recovery == store.RecoveryNone {
			current = true
		}
	}
	if !current || store.KeptRecoveryBlocked(k, kept, stores, storesErr, s.Accounts(), s.Credentials,
		n.Rec.Record(), n.SessionsBefore, now) != "" {
		return k, false, false
	}
	claimed, err := store.ClaimKeptRefresh(k.Hash)
	if err != nil {
		n.Rec.Logf("could not claim the refresh of a kept login (%s): %v", store.ShortHash(k.Hash), err)
	}
	if !claimed {
		return k, false, false
	}
	// The claim is against the file as it is now; so is the decision. A
	// process that refreshed it and was handed the same refresh token back
	// kept the pair in this very file and gave the claim up.
	if !stillRecoverable(k, now) {
		if rerr := store.ReleaseKeptRefresh(k.Hash); rerr != nil {
			n.Rec.Logf("could not release the refresh of a kept login (%s): %v", store.ShortHash(k.Hash), rerr)
		}
		return k, false, false
	}
	fresh, err := n.Refresh(ctx, k.Login)
	if err != nil {
		n.refreshFailed(k, kept, err)
		return k, false, false
	}
	next := store.KeptLogin{Hash: store.LoginHash(cclink.LoginIdentity(fresh)), Login: fresh}
	path, err := store.RecordKeptRefresh(k, fresh)
	if err != nil {
		n.Rec.Logf("refreshed a login ccdad kept before writing over it (%s; not the live login), but could "+
			"not keep the new pair: %v; naming it from memory", store.ShortHash(k.Hash), err)
		return next, false, true
	}
	n.Rec.Logf("refreshed a login ccdad kept before writing over it (%s; not the live login, and held "+
		"nowhere else) so the profile endpoint can say whose it is: the new pair is kept at %s",
		store.ShortHash(k.Hash), path)
	return next, true, true
}

// spentNothing reports whether a token-endpoint failure provably left the
// refresh token unspent: the request never connected, or the endpoint refused
// it in a way it answers before rotating anything -- a refused scope set, a
// rate limit or an unavailable service (429, 503), or any other client error
// that is not a dead grant. A server error (500, 502, 504 and the rest of 5xx)
// may come from a proxy after the request was forwarded, or from the endpoint
// after it rotated, so it may have spent the token, and is treated as a lost
// answer.
func spentNothing(te *oauth.TokenError) bool {
	switch {
	case te.Unsent, te.Kind == oauth.TokenErrorInvalidScope:
		return true
	case te.Kind != oauth.TokenErrorStatus:
		return false
	case te.Status == http.StatusTooManyRequests, te.Status == http.StatusServiceUnavailable:
		return true
	}
	return te.Status >= 400 && te.Status < 500
}

// stillRecoverable reports whether k, read again now under this process's
// claim, is still the login listed and still one to refresh.
func stillRecoverable(k store.KeptLogin, now time.Time) bool {
	kept, err := store.KeptLogins()
	if err != nil {
		return false
	}
	for _, cur := range kept {
		if cur.Hash == k.Hash {
			cur.Recovery = store.RecoveryNone // the claim is this process's own
			return cclink.LoginIdentity(cur.Login) == cclink.LoginIdentity(k.Login) &&
				!cur.Nameable(now) && cur.Recoverable(now)
		}
	}
	return false
}

// refreshFailed settles a claimed refresh that did not mint a pair.
func (n Namer) refreshFailed(k store.KeptLogin, kept []store.KeptLogin, err error) {
	short := store.ShortHash(k.Hash)
	var te *oauth.TokenError
	isToken := errors.As(err, &te)
	switch {
	case errors.Is(err, tokens.ErrRejected):
		// Somebody spent it: the generation after it is somewhere, and any
		// other kept login may be that generation's ancestor too.
		n.Rec.Logf("a login ccdad kept before writing over it (%s) expired before anything named it, and the "+
			"token endpoint refuses its refresh token as spent: nothing can recover it", short)
		if merr := store.MarkKeptRejected(k.Hash); merr != nil {
			n.Rec.Logf("could not record that a kept login's refresh token is spent (%s): %v", short, merr)
		}
		for _, j := range kept {
			if j.Hash != k.Hash && j.Recovery == store.RecoveryNone && (j.By == nil || j.By.Minted == 0) {
				if merr := store.MarkKeptCarried(j.Hash); merr != nil {
					n.Rec.Logf("could not mark a kept login as one a later login may carry on: %v", merr)
				}
			}
		}
	case isToken && spentNothing(te):
		// Spent nothing: the next pass tries again.
		if rerr := store.ReleaseKeptRefresh(k.Hash); rerr != nil {
			n.Rec.Logf("could not release the refresh of a kept login (%s): %v", short, rerr)
		}
	default:
		n.Rec.Logf("the refresh of a login ccdad kept before writing over it (%s) failed after the token "+
			"endpoint may have answered (%v); it is not refreshed again, since its refresh token may be spent", short, err)
	}
}
