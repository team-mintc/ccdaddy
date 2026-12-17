package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/tokens"
)

// newTokenSource is the token source every command spends a grant through. A
// var so a test can point it at a token endpoint of its own.
var newTokenSource = tokens.New

// profileHome is the name a --full-profile session's credential home goes by
// in its session hold (store.HoldSessionGrant): an account has one profile, so
// its sessions share one home and Claude Code's refresh lock in it.
const profileHome = "profile"

// seedRequest is a session ccdad is about to start in a credential home of its
// own -- `ccdad run` in either mode, a probe -- for one account.
type seedRequest struct {
	account store.Account
	// sharedHome names the home when sessions share it, and is "" for a home
	// of the session's own (store.HoldSessionGrant).
	sharedHome string
	// prior is the home when it persists between sessions and holds what the
	// last one left, which is carried back before anything is decided.
	prior *runSession
	// log receives a line for every grant ccdad spends on the session's
	// behalf; nil is silent.
	log io.Writer
}

// sessionSeed is what such a session is given: the credential it is seeded
// with, decided by the rules every other spender of a grant keeps, and the
// session hold that keeps every other ccdad process from spending the grant,
// or seeding a second home with it, while the session runs.
//
// The session's Claude Code refreshes the login it is seeded with, so seeding
// one is handing over the grant, and a session is held to the ownership rule
// ccdad's own refresh keeps rather than to a copy of part of it. Under the
// account's grant lock (store.WithGrantLock), so nothing in ccdad spends the
// grant between the decision and the hold:
//
//   - a profile's leftovers are carried back into the store first
//     (reclaimProfile);
//   - a stored login past use is refreshed by ccdad (tokens.Source.Freshen),
//     and refused exactly where that refresh is refused: a login Claude Code
//     may have rotated past -- an unnamed login in its stores, or one a
//     command kept -- or one another session holds;
//   - the copy seeded is the one the spent-login hold is decided on
//     (store.Store.PresentableLogin), and one that reached Claude Code's
//     refresh window while it was read goes round once more;
//   - a login Claude Code is using now, or that a session in another home
//     holds, is refused however good it is: two homes holding one grant each
//     spend the same refresh token, and since 2026-12-16 whichever refreshes
//     first kills the other.
//
// refusal is why the login is not seeded, in the words that follow a
// command's own "not running X:"; err is a failure to find out. The hold it
// answers is settled only once the session's grant has been carried back into
// the store (adoptBack), and abandoned when it could not be -- before that,
// the stored copy is a generation the session may already have spent, and an
// abandoned hold goes on keeping it from every spender (store.SessionHold).
func sessionSeed(ctx context.Context, s *store.Store, req seedRequest) (g seededGrant, refusal string, err error) {
	var blob cclink.Blob
	var hold *store.SessionHold
	a := req.account
	stored, err := s.Credentials(a.UUID)
	if err != nil {
		return seededGrant{}, "", err
	}
	if !seedsLogin(stored) {
		// A token ccdad holds, handed over another way (authorise): no grant
		// is seeded, so there is nothing to spend and nothing to hold.
		return seededGrant{blob: stored}, "", nil
	}
	err = store.WithGrantLock(ctx, a.UUID, func(ctx context.Context) error {
		reclaimLeftSessions(ctx, a, req.log)
		var kept cclink.Blob
		if req.prior != nil {
			// A session running in the profile now owns what is in it: the
			// keychain item may be its only copy of the grant. This one joins
			// it rather than reclaiming.
			running, ready, left, err := store.SharedHomeState(ctx, a.UUID, req.sharedHome)
			if err != nil {
				return err
			}
			switch {
			case running && !ready:
				// The session running there has not written its login into
				// the profile yet; joining now would start on whatever the
				// profile held before.
				refusal = "another --full-profile session of it is starting; run this again in a moment"
				return nil
			case running, left && !store.ChildLocksPass:
				// A session running there owns what the profile holds. So
				// may one whose ccdad died, where its claude could not
				// inherit the hold's lock and still runs unseen: joining
				// shares the profile, and Claude Code's refresh lock in it,
				// where carrying back would take the grant from under it.
				g.joined = true
			default:
				// Asked before the carry-back, which clears the profile's
				// keychain item, the store Claude Code reads first.
				carried := homeHoldsGrant(*req.prior)
				if kept, err = reclaimProfile(ctx, a.UUID, req.sharedHome, *req.prior); err != nil {
					return err
				}
				// What the profile held is in the store now, so a session
				// of it that ended without carrying back -- its ccdad
				// killed, say -- holds nothing any more. Not when the
				// profile held no login to carry back: the grant that
				// session rotated to is then nowhere, and the stored login
				// may be the one it spent.
				if carried {
					if err := store.SettleSessionHome(ctx, a.UUID, req.sharedHome); err != nil {
						return err
					}
				}
			}
		}
		d, err := decideSeed(ctx, s, req)
		if err != nil {
			return err
		}
		blob, refusal = d.blob, d.refusal
		if refusal != "" {
			return nil
		}
		if !seedsLogin(blob) {
			return nil
		}
		blob = carryOver(kept, blob)
		// "Cannot read Claude Code's stores" is not "Claude Code is using
		// nobody": the login it is using may be this one.
		storesErr := d.storesErr
		if storesErr == nil {
			// The file behind the item is a store Claude Code falls back to,
			// and one that could not be read holds no login Logins can name.
			storesErr = d.stores.FileErr
		}
		if storesErr != nil {
			refusal = fmt.Sprintf("Claude Code's login stores could not be read (%v), so whether it is using "+
				"this login now cannot be ruled out", storesErr)
			return nil
		}
		for _, login := range d.stores.Logins() {
			if id := cclink.LoginIdentity(login); id != "" && id == cclink.LoginIdentity(blob) {
				refusal = "it is the login Claude Code is using now, and a session holding a second copy of it " +
					"would spend the same refresh token: whichever refreshes first logs the other out. Run " +
					"claude itself for this account, or make another account the live one first"
				return nil
			}
		}
		held, err := store.SessionHoldsGrant(ctx, a.UUID, req.sharedHome, blob)
		if err != nil {
			return err
		}
		if held {
			refusal = "another ccdad session is using its login in a credential home of its own, or one ended " +
				"without carrying its login back (`ccdad doctor` names it), and a second copy would spend the " +
				"same refresh token: whichever refreshes first logs the other out. Wait for that session to end"
			return nil
		}
		hold, err = store.HoldSessionGrant(ctx, a.UUID, req.sharedHome, blob)
		return err
	})
	if err != nil || refusal != "" {
		return seededGrant{}, refusal, err
	}
	g.blob, g.hold = blob, hold
	return g, "", nil
}

// seededGrant is what sessionSeed hands a session.
type seededGrant struct {
	// blob is the credential the session is given.
	blob cclink.Blob
	// hold is the session hold, nil when no grant was seeded; see
	// sessionSeed and carryBack.
	hold *store.SessionHold
	// joined is a session joining one already running in its shared home:
	// the home's credential stores are that session's, holding the grant as
	// it now is, and are not written -- a seed would put back a generation it
	// may have rotated past.
	joined bool
}

// seedDecision is what decideSeed settled on: the login to seed, or why not,
// and the login stores it was decided against with why they could not be read.
type seedDecision struct {
	blob      cclink.Blob
	stores    cclink.LoginStores
	storesErr error
	refusal   string
}

// decideSeed is the stored login a session may be given, under the grant lock
// sessionSeed holds.
func decideSeed(ctx context.Context, s *store.Store, req seedRequest) (seedDecision, error) {
	a := req.account
	src := newTokenSource()
	if req.log != nil {
		src.Log = func(format string, args ...any) { fmt.Fprintf(req.log, "note: "+format+"\n", args...) }
	}
	for round := 0; ; round++ {
		if _, ferr := src.Freshen(ctx, a.UUID); ferr != nil {
			if hold, spent := spentHoldOf(ferr); spent {
				stores, storesErr := cclink.ReadLoginStores()
				return seedDecision{refusal: spentLoginReason(a, hold, loginView(s, stores, storesErr))}, nil
			}
			switch {
			case errors.Is(ferr, tokens.ErrNoOAuthCredential):
				// No refresh grant behind it: nothing to refresh.
			case errors.Is(ferr, tokens.ErrLiveTokenStale), errors.Is(ferr, tokens.ErrLivenessUnknown):
				return seedDecision{refusal: ferr.Error()}, nil
			default:
				return seedDecision{}, ferr
			}
		}
		d := seedDecision{}
		d.stores, d.storesErr = cclink.ReadLoginStores() // the zero value when it failed: no evidence
		blob, hold, err := s.PresentableLogin(a.UUID, d.stores, store.LoadOracleRecord())
		if err != nil {
			return seedDecision{}, err
		}
		switch {
		case hold.Held() && seedsLogin(blob):
			d.refusal = spentLoginReason(a, hold, loginView(s, d.stores, d.storesErr))
		case !seedsLogin(blob) || !cclink.WouldSelfRefresh(blob, src.Now()):
			d.blob = blob
		case round > 0:
			d.refusal = "its login reached Claude Code's refresh window while it was being read; try again"
		default:
			continue
		}
		return d, nil
	}
}

// reclaimProfile carries what a profile's last session left back into the
// store, and clears the profile's keychain item, before the next session's
// login is decided, and answers what was left so the keys it carries besides
// the login survive (carryOver).
//
// Claude Code reads a profile's login from the keychain item first, and the
// item outlives the session that wrote it -- and the profile directory, which
// `ccdad remove` deletes while the item stays. Seeding only the credentials
// file would leave the next session spending whatever the item still holds: a
// generation the store, and the refresh this command is about to make, have
// moved past. A leftover newer than the store is carried back, so the decision
// is taken on it; one older is a revoked generation and is dropped with the
// item.
func reclaimProfile(ctx context.Context, uuid, sharedHome string, prior runSession) (cclink.Blob, error) {
	left, err := sessionCredentials(prior)
	if err != nil {
		return nil, fmt.Errorf("the profile at %s holds credentials that could not be read (%w); "+
			"it is left as it is", prior.home, err)
	}
	carrying := func(b cclink.Blob) error { return store.CarryingFromHome(ctx, uuid, sharedHome, b) }
	if err := adoptBack(uuid, prior, carrying); err != nil && !errors.Is(err, errSessionBehind) {
		return nil, fmt.Errorf("the profile at %s holds a login that could not be carried back into the store "+
			"(%w); it is left as it is", prior.home, err)
	}
	return left, deleteSessionKeychainItem(prior)
}

// reclaimLeftSessions carries back what each session of a's in a home of
// its own left when its ccdad ended without doing so -- killed, or the
// machine powered off -- and forgets its hold once its grant is accounted
// for in the store, before the next session's login is decided. Nothing runs
// for such a session any more (store.LeftSessionHolds), so its home is a
// leftover. Without this the hold, and the stored login with it, lasted until
// the account was logged in again, even for a session that had rotated
// nothing. A leftover that cannot be carried back keeps its hold and its
// directory, and is said on log; the session being seeded is then refused by
// the hold, as before.
func reclaimLeftSessions(ctx context.Context, a store.Account, log io.Writer) {
	left, err := store.LeftSessionHolds(ctx, a.UUID)
	if err != nil {
		noteLeft(log, "%s's left session holds could not be read (%v)", a.Label(), err)
		return
	}
	for _, l := range left {
		session := ownSessionAt(l.Home)
		// A home with no login to carry back -- gone, or one whose refresh
		// was refused -- says nothing about the grant the session rotated
		// to, and the stored login may be the one it spent.
		if !homeHoldsGrant(session) {
			continue
		}
		if err := adoptBack(a.UUID, session, func(b cclink.Blob) error { return l.Carrying(ctx, b) }); err != nil &&
			!errors.Is(err, errSessionBehind) {
			noteLeft(log, "the session %s left for %s could not be carried back (%v); it is kept", l.Home, a.Label(), err)
			continue
		}
		if err := l.Forget(ctx); err != nil {
			noteLeft(log, "the hold of the session %s left for %s could not be forgotten (%v)", l.Home, a.Label(), err)
			continue
		}
		if err := removeSession(session); err != nil {
			noteLeft(log, "could not remove the session directory %s (%v); 'ccdad doctor' reports it", l.Home, err)
		}
	}
}

// homeHoldsGrant reports whether a session's home holds a login with a
// refresh grant in it.
func homeHoldsGrant(session runSession) bool {
	if _, err := os.Stat(session.home); err != nil {
		return false
	}
	fresh, ok, err := sessionLogin(session)
	return err == nil && ok && carriesGrant(fresh)
}

func noteLeft(log io.Writer, format string, args ...any) {
	if log != nil {
		fmt.Fprintf(log, "note: "+format+".\n", args...)
	}
}

// carryOver is the credential a profile's session is seeded with: the login
// decided on, over what the profile's last session left -- its MCP logins and
// whatever else Claude Code keeps beside the login, which belong to the profile
// rather than to the account.
func carryOver(left, seed cclink.Blob) cclink.Blob {
	if len(left) == 0 {
		return seed
	}
	out := cclink.Blob{}
	for k, v := range left {
		if k != "claudeAiOauth" {
			out[k] = v
		}
	}
	for k, v := range seed {
		out[k] = v
	}
	return out
}

// settle gives the session hold back once its grant is accounted for in the
// store. A failure is said on log, and answered.
func (g seededGrant) settle(ctx context.Context, log io.Writer) error {
	err := g.hold.Settle(context.WithoutCancel(ctx))
	if err != nil && log != nil {
		fmt.Fprintf(log, "note: the session's hold on its login could not be given back (%v); "+
			"'ccdad doctor' reports it.\n", err)
	}
	return err
}

// carryBack carries the session's grant back into the store (adoptBack)
// under the account's grant lock, and gives the session hold back by what
// came of it: settled once the grant is accounted for in the store, abandoned
// when not, so the stored login the session may have rotated past stays held
// (store.SessionHold). Every session in the session's home is told of what is
// stored before it is (store.SessionHold.Carrying). A carry-back that failed
// still settles when the session's login is the one it was seeded with: it
// rotated nothing, and the store already holds its grant. The error is the
// carry-back's, for the caller to keep the session's directory by.
func (g seededGrant) carryBack(ctx context.Context, uuid string, session runSession, log io.Writer) error {
	ctx = context.WithoutCancel(ctx)
	var aerr error
	err := store.WithGrantLock(ctx, uuid, func(ctx context.Context) error {
		aerr = adoptBack(uuid, session, func(b cclink.Blob) error { return g.hold.Carrying(ctx, b) })
		return nil
	})
	if err == nil {
		err = aerr
	}
	if err != nil && !sessionRotatedFrom(session, g.blob) {
		_ = g.settle(ctx, log)
		return err
	}
	if err != nil {
		_ = g.hold.Abandon()
		return err
	}
	// A hold that could not be given back is an error too: the caller keeps
	// the session's directory, which the account's next session carries back
	// and forgets the hold by (reclaimLeftSessions).
	return g.settle(ctx, log)
}

// sessionRotatedFrom reports whether the session's login may be other than
// seeded: it is, or it cannot be read.
func sessionRotatedFrom(session runSession, seeded cclink.Blob) bool {
	fresh, ok, err := sessionLogin(session)
	if err != nil {
		return true
	}
	if !ok {
		return false
	}
	id := cclink.LoginIdentity(cclink.Blob{"claudeAiOauth": fresh})
	return id == "" || id != cclink.LoginIdentity(seeded)
}
