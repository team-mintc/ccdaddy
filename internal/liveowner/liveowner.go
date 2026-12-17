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
	"fmt"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/identity"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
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
		if uuid, err = n.Ask(ctx, token); err != nil || uuid == "" {
			return store.Account{}, Unresolved
		}
	}
	owner, v := Adopt(s, login, uuid, n.Rec)
	// From either source: a naming Known found in a record rather than in the
	// caller's memory has to reach that memory too, or whatever reads the
	// memory -- the daemon's view of its stores -- never names the login.
	if id != "" && v.Resolved() && n.Remember != nil {
		n.Remember(id, owner.UUID)
	}
	return owner, v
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
// more -- the oracle is asked with that token -- so it is no longer asked
// about, and it stops holding stale stored logins (tokens.keptMayHold), which
// nothing could otherwise ever lift. It is NOT dropped: it may still be the
// only copy of a managed account's grant, and the file is what is left to
// recover it from. Unless it is named already (Known): the oracle said whose
// it is and storing it failed, so it is adopted again with no ask, however
// old its access token.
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
		settled := false
		// Asked afresh for each: an adoption a moment ago changed what the
		// store holds.
		id := cclink.LoginIdentity(k.Login)
		if _, ev := store.OwnerByEvidence(id, s.Accounts(), s.Credentials); ev != store.NoEvidence {
			settled = true
		} else {
			// One that cannot be asked about any more is named from what is
			// known, or left where it is: see above. Known is consulted once,
			// inside Name -- a caller's Known may spend a retry of a failed
			// adoption (Pace.Known), and asking it first only to decide
			// whether to ask spent the retry before the adoption it was for.
			m := n
			if !k.Nameable(now) {
				m.Ask = nil
			}
			_, v := m.Name(ctx, s, k.Login)
			named = named || v == Adopted || v == AdoptFailed
			settled = v.Resolved()
		}
		if settled {
			if err := store.DropKeptLogin(k.Hash); err != nil {
				n.Rec.Logf("could not drop a kept login that is settled: %v", err)
			}
		}
	}
	return named
}
