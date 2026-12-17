package liveowner

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
)

// MinAskInterval is the shortest gap between two asks of the identity oracle
// by a process that names logins on a loop: the daemon's tick, and the
// continuous `ccdad auto`.
//
// The oracle is a network call, it carries the login's own bearer, and both
// loops turn once a second. A login nothing can name -- the endpoint offline,
// or refusing -- would otherwise cost one /api/oauth/profile request per
// second for as long as that lasted, and the identity it spends is the one
// whose session is running underneath. A stand-down must cost one request a
// minute, not 3600 an hour.
//
// A minute is chosen from what the oracle can LEARN. Its answer changes only
// when something rewrites a login store, and the repair it delays is one the
// machine has already been waiting on for as long as the rotation is old.
const MinAskInterval = time.Minute

// ErrAskHeld is the oracle not asked because it was asked less than
// MinAskInterval ago.
var ErrAskHeld = errors.New("the profile endpoint was asked less than a minute ago")

// Pace is the one bound on how often a looping process asks the oracle, or
// retries an adoption that failed. The zero value lets the first one through.
//
// It is one bound and not one per caller because the daemon and `ccdad auto`
// are the same engine, the second with nothing detached: two copies of the
// cadence are two chances for one of them to ask every second.
type Pace struct {
	next time.Time
}

// take reports whether the oracle may be asked at now, and if it may, holds
// the next ask for MinAskInterval.
func (p *Pace) take(now time.Time) bool {
	if now.Before(p.next) {
		return false
	}
	p.next = now.Add(MinAskInterval)
	return true
}

// Take is take for a caller paced like the oracle that is not asking it: a
// kept login's refresh (Namer.MayRefresh).
func (p *Pace) Take(now time.Time) bool { return p.take(now) }

// Reset lets the next ask through at once.
func (p *Pace) Reset() { p.next = time.Time{} }

// Ask is ask, held to MinAskInterval on the clock now.
//
// Armed BEFORE the ask, and for EVERY verdict. Before, so an ask that hangs or
// is refused still costs the interval -- an endpoint having a bad day is
// exactly the case that repeats. Every verdict, because the two that resolve
// change the world and do not come back here: adoption gives the next pass a
// baseline again, and nobody's-here is recorded. The verdict that does come
// back every second is the one this bounds.
//
// A held ask answers ErrAskHeld, which Namer.Name reads as Unresolved: not
// "nobody is live", and not "somebody else's". Holding the question leaves
// exactly what an unreachable endpoint leaves -- a login nothing can name --
// so it answers the same, and nothing is written over it.
func (p *Pace) Ask(now func() time.Time, ask Resolver) Resolver {
	return func(ctx context.Context, token string) (string, error) {
		if !p.take(now()) {
			return "", ErrAskHeld
		}
		return ask(ctx, token)
	}
}

// Known names a login, by its LoginIdentity, from the record every process
// writes (store.SpentRecord): a login a command or another process already
// named costs no ask.
//
// A naming whose adoption FAILED is in the record too, and naming it again is
// a store write and a line: it is held to the same interval as an ask, or a
// store that keeps refusing would be retried every pass -- and the pass that
// names a managed account's newer login does not act.
func (p *Pace) Known(rec store.OracleRecord, id string, now time.Time) (string, bool) {
	hash := store.LoginHash(id)
	uuid, ok := rec.NamedLogin(hash)
	if !ok {
		return "", false
	}
	if _, newer, failed := rec.SpentStoredLogin(uuid); failed && newer == hash && !p.take(now) {
		return "", false
	}
	return uuid, true
}

// Clearance is what naming Claude Code's stores established about an
// unattended write over them (switcher.Request.Cleared).
type Clearance struct {
	// Cleared are the logins an unattended write may go over, by
	// LoginIdentity: named as nobody's here (Foreign) or as an older
	// generation of a managed account's login, whose refresh token is spent
	// (Owned) -- or a managed account's newer login that could not be stored,
	// once it is KEPT (store.KeepLogin). Its owner's stored refresh token is
	// held as spent (Unstored), so nothing presents it meanwhile, and NameKept
	// adopts the login from the copy.
	Cleared []string
	// Changed: a managed account's newer login was named -- adopted, or not
	// stored (AdoptFailed). The stored logins changed, or are held, under
	// whatever was decided from them before this, so that decision waits.
	Changed bool
	// Unnamed: a store holds a login nobody has named. Nothing is written
	// over it unattended: it may be a managed account's newer login, and
	// installing that account's stored login over it would present a spent
	// refresh token -- which no copy of the login can prevent, because whose
	// it is, and so which stored login is spent, is what is not known.
	Unnamed bool
}

// Clear names every login in Claude Code's stores that view could not name
// (NameStores), and answers what that establishes for an unattended write
// over BOTH stores.
//
// Both, because the write replaces both. Claude Code falls back to the file
// behind the keychain item and writes its newer login there when its keychain
// write fails, so a file holding a login nobody has named is as likely to be
// an account's only live grant as an item holding one.
//
// What is left unnamed is decided by the rule the write's own guard keeps
// (switcher.LoginView.Unnamed), on the stores' attribution and not on this
// pass's verdicts: a login the view already names -- by an account's history,
// say -- is no reason to stand down because the oracle could not be asked
// about it again. Of what is left, a login the oracle has named as a managed
// account's -- its adoption failed, and Pace holds the retry -- is kept and
// cleared, the way a command keeps a login before writing over it (cli's
// nameBeforeOverwrite): retrying the store is the copy's business, and
// waiting on it would hold every unattended switch on a store that keeps
// refusing. A login nobody has named stands the write down, however long:
// a person decides that one (`ccdad switch` keeps a copy and writes).
func (n Namer) Clear(ctx context.Context, s *store.Store, stores cclink.LoginStores, view switcher.LoginView) Clearance {
	var c Clearance
	var adopted []string
	n.NameStores(ctx, s, stores, view, func(login cclink.Blob, _ store.Account, v Verdict) {
		switch v {
		case Foreign, Owned:
			c.Cleared = append(c.Cleared, cclink.LoginIdentity(login))
		case Adopted:
			c.Changed = true
			adopted = append(adopted, cclink.LoginIdentity(login))
		case AdoptFailed:
			c.Changed = true
		}
	})
	for _, st := range []struct {
		login  cclink.Blob
		holder switcher.StoreHolder
	}{
		{stores.Item, view.Item},
		{stores.File, view.File},
	} {
		// The guard's rule (LoginView.Unnamed), store by store. An adopted
		// login is its account's stored login now, which the next decision's
		// view names.
		id := st.holder.ID
		if st.holder.State != switcher.LiveUnattributed || slices.Contains(c.Cleared, id) || slices.Contains(adopted, id) {
			continue
		}
		if uuid, named := n.Rec.Record().NamedLogin(store.LoginHash(id)); !named || uuid == "" {
			c.Unnamed = true
			continue
		}
		if _, _, err := store.KeepLogin(st.login, &store.KeptBy{Active: s.ActiveUUID()}); err != nil {
			n.Rec.Logf("could not keep a copy of a login Claude Code holds before writing over it: %v", err)
			c.Unnamed = true
			continue
		}
		c.Cleared = append(c.Cleared, id)
	}
	return c
}
