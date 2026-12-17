package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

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
// command's own "not running X:"; err is a failure to find out. The release it
// answers gives the hold back, and is called only once the session's grant has been carried
// back into the store (adoptBack) -- before that, the stored copy is a
// generation the session may already have spent.
func sessionSeed(ctx context.Context, s *store.Store, req seedRequest) (g seededGrant, refusal string, err error) {
	var blob cclink.Blob
	var release func()
	a := req.account
	stored, err := s.Credentials(a.UUID)
	if err != nil {
		return seededGrant{}, "", err
	}
	if !seedsLogin(stored) {
		// A token ccdad holds, handed over another way (authorise): no grant
		// is seeded, so there is nothing to spend and nothing to hold.
		return seededGrant{blob: stored, release: func() {}}, "", nil
	}
	err = store.WithGrantLock(ctx, a.UUID, func(ctx context.Context) error {
		var kept cclink.Blob
		if req.prior != nil {
			// A session running in the profile now owns what is in it: the
			// keychain item may be its only copy of the grant. This one joins
			// it rather than reclaiming.
			running, err := store.SharedHomeHeld(ctx, a.UUID, req.sharedHome)
			if err != nil {
				return err
			}
			if running {
				g.joined = true
			} else if kept, err = reclaimProfile(a.UUID, *req.prior); err != nil {
				return err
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
		if d.storesErr != nil {
			refusal = fmt.Sprintf("Claude Code's login stores could not be read (%v), so whether it is using "+
				"this login now cannot be ruled out", d.storesErr)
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
		held, err := store.SessionHoldsGrant(ctx, a.UUID, req.sharedHome)
		if err != nil {
			return err
		}
		if held {
			refusal = "another ccdad session is using its login in a credential home of its own, and a second " +
				"copy would spend the same refresh token: whichever refreshes first logs the other out. " +
				"Wait for that session to end"
			return nil
		}
		unlock, err := store.HoldSessionGrant(ctx, a.UUID, req.sharedHome)
		if err != nil {
			return err
		}
		release = func() { _ = unlock() }
		return nil
	})
	if err != nil || refusal != "" {
		if release != nil {
			release()
		}
		return seededGrant{}, refusal, err
	}
	if release == nil {
		release = func() {}
	}
	g.blob, g.release = blob, release
	return g, "", nil
}

// seededGrant is what sessionSeed hands a session.
type seededGrant struct {
	// blob is the credential the session is given.
	blob cclink.Blob
	// release gives the session hold back; see sessionSeed.
	release func()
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
func reclaimProfile(uuid string, prior runSession) (cclink.Blob, error) {
	left, err := sessionCredentials(prior)
	if err != nil {
		return nil, fmt.Errorf("the profile at %s holds credentials that could not be read (%w); "+
			"it is left as it is", prior.home, err)
	}
	if err := adoptBack(uuid, prior); err != nil && !errors.Is(err, errSessionBehind) {
		return nil, fmt.Errorf("the profile at %s holds a login that could not be carried back into the store "+
			"(%w); it is left as it is", prior.home, err)
	}
	return left, deleteSessionKeychainItem(prior)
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
