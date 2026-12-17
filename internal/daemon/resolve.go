package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/liveowner"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
)

// resolveMinInterval is the shortest gap between two asks of the identity
// oracle.
//
// The oracle is a network call, it carries the LIVE login's own bearer, and
// act() reaches it from a loop that turns once a second. Nothing bounded it:
// the LOG line is latched on e.saidUnattributed, the request behind it was not,
// so a login this store could not name cost one /api/oauth/profile request per
// second for as long as that lasted -- and after a rotation that lasts until a
// human intervenes. A stand-down must cost one request, not 3600 an hour, and
// the identity it spends is the one whose session is running underneath.
//
// A minute is chosen from what the oracle can LEARN. Its answer changes only
// when something rewrites the credentials file, and the repair it delays is one
// the machine has already been waiting on for as long as the rotation is old.
const resolveMinInterval = time.Minute

// resolveLive answers who owns the login in the credentials file when the file
// itself cannot say, and repairs the store when the answer is one of ours.
//
// This is the identity ORACLE, and it is a network call because nothing local
// can answer. The refresh token is the anchor attribution compares on, the
// server rotates it whenever anything refreshes, and after a rotation the file
// and the store hold two generations of one lineage that share no field. The
// endpoint is what turns "these bytes match nothing" back into a name.
//
// Naming and adoption are liveowner's, shared with every `ccdad` command that
// writes over Claude Code's login; liveowner.Adopt says why adoption is
// identity-guarded and ordered, and liveowner.Namer.Name why a failure to reach
// the endpoint answers Unresolved and never Foreign.
func (e *Engine) resolveLive(ctx context.Context, s *store.Store) (store.Account, liveowner.Verdict) {
	if e.ResolveOwner == nil {
		return store.Account{}, liveowner.Unresolved
	}
	live, err := cclink.Load()
	if err != nil {
		return store.Account{}, liveowner.Unresolved
	}
	return e.resolveStore(ctx, s, live)
}

// adoptLive is the half of live-login ownership that ccdad's own rotation used
// to cover: a login in either of Claude Code's stores that this store cannot
// name is named, and adopted when it is a managed account's newer login, on
// EVERY tick it is there -- not only on a tick whose plan wants to switch,
// which is where act asks. A split whose stores hold two different logins is
// identifyStores', which says more about it.
//
// Claude Code owns the live login's grant and refreshes it itself (see
// tokens.Source.AccessToken), so the ordinary way to reach this is Claude Code
// having just done so. Until the login is named, no stored login past use is
// refreshed (tokens.claudeCodeMayHold) and those accounts' readings wait; this
// is what lifts that, one oracle ask -- resolveMinInterval apart at most --
// after the rotation. A login named and NOT adopted -- nobody's here, or an
// older generation -- lifts it too: liveowner.Note records the naming where
// every process reads it.
//
// It reports whether it named a managed account's newer login -- adopted, or
// adopted and not stored -- so the caller knows the evaluation it holds
// predates that and does not act on it.
func (e *Engine) adoptLive(ctx context.Context, s *store.Store, ev switcher.Evaluation) (named bool) {
	if e.ResolveOwner == nil {
		return false
	}
	e.namer().NameStores(ctx, s, ev.Stores, ev.Login, func(_ cclink.Blob, owner store.Account, v liveowner.Verdict) {
		switch v {
		case liveowner.Adopted:
			e.logf("adopted the login Claude Code refreshed for %s; it is %s's stored login now",
				owner.Label(), owner.Label())
			named = true
		case liveowner.AdoptFailed:
			// Adopt has logged it and placed the hold.
			named = true
		}
	})
	return named
}

// nameKept names the logins a command kept before writing over them, which no
// store holds any more and nothing else would ever ask about, and adopts them
// (liveowner.Namer.NameKept). The tick calls it on every pass, whichever way
// the pass went -- a split repair, an unresolved split, a switch -- and after
// the pass's own naming, so the logins Claude Code is on are asked about
// first; what it adopts, the next pass decides from.
func (e *Engine) nameKept(ctx context.Context, s *store.Store) {
	e.namer().NameKept(ctx, s, e.now())
}

// resolveStore is resolveLive for any one login -- the store Claude Code reads
// first, or the other one (identifyStores) -- and it is where the oracle is
// actually asked.
//
// Two things were added for the split-login repair. The answer is REMEMBERED
// per login (e.owners, for as long as a store holds the login -- loginMemory),
// so a login is asked about once rather than once a minute, and a LoginView can
// name it from memory. And adoption is ORDERED (liveowner.Adopt): both stores
// can hold a login of the same account in different generations, and adopting
// the older over the newer would undo the adoption the other store had just
// made.
func (e *Engine) resolveStore(ctx context.Context, s *store.Store, live cclink.Blob) (store.Account, liveowner.Verdict) {
	if e.ResolveOwner == nil {
		return store.Account{}, liveowner.Unresolved
	}
	owner, v := e.namer().Name(ctx, s, live)
	liveowner.Note(e.recorder(), live, owner.UUID, v)
	return owner, v
}

// namer is the daemon's liveowner.Namer: its memory first, the oracle at most
// resolveMinInterval apart, and what it establishes queued for the record
// (recorder).
//
// Remembered only once the verdict SETTLED (liveowner.Verdict.Resolved). A
// failed adoption answers AdoptFailed, and remembering the owner anyway would
// name the login from memory on every later tick -- so it would never be
// asked about or adopted again, and the account's only live grant would sit
// unadopted.
func (e *Engine) namer() liveowner.Namer {
	n := liveowner.Namer{
		// Memory first, then the record every process writes: a login a
		// command named -- or one whose adoption failed, which memory does
		// not keep -- costs no ask.
		//
		// A naming whose adoption FAILED is in the record too, and retrying
		// it is a store write and a line: it is held to the same interval as
		// an ask, or a store that keeps refusing would be retried every tick
		// -- and the tick that names a newer login does not act.
		Known: func(id string) (string, bool) {
			if uuid, ok := e.owners.get(id); ok {
				return uuid, true
			}
			rec := e.oracleRecord()
			hash := store.LoginHash(id)
			uuid, ok := rec.NamedLogin(hash)
			if !ok {
				return "", false
			}
			if _, newer, failed := rec.SpentStoredLogin(uuid); failed && newer == hash {
				now := e.now()
				if now.Before(e.nextResolveAt) {
					return "", false
				}
				e.nextResolveAt = now.Add(resolveMinInterval)
			}
			return uuid, true
		},
		Ask: func(ctx context.Context, token string) (string, error) {
			// Armed BEFORE the ask, and for EVERY verdict. Before, so an ask
			// that hangs or is refused still costs the interval -- an
			// endpoint having a bad day is exactly the case that repeats.
			// Every verdict, because the two that resolve change the world
			// within this tick and do not come back here: adoption gives the
			// next tick a baseline again, and foreign lets the swap proceed.
			// The verdict that does come back every second is the one this
			// bounds.
			now := e.now()
			if now.Before(e.nextResolveAt) {
				// Not "nobody is live", and not "somebody else's". Holding the
				// question leaves exactly what an unreachable endpoint leaves
				// -- a login this store still cannot name -- so it answers the
				// same, and act() stands the swap down rather than writing
				// over a running login.
				return "", errAskHeld
			}
			e.nextResolveAt = now.Add(resolveMinInterval)
			ctx, cancel := context.WithTimeout(ctx, e.pollTimeout())
			defer cancel()
			return e.ResolveOwner(ctx, token)
		},
		Remember: e.remember,
		Rec:      e.recorder(),
	}
	if e.ResolveOwner == nil {
		n.Ask = nil
	}
	return n
}

// errAskHeld is the oracle not asked because it was asked less than
// resolveMinInterval ago.
var errAskHeld = errors.New("the profile endpoint was asked less than a minute ago")
