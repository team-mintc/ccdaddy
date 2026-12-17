package daemon

import (
	"context"
	"time"

	"github.com/team-mintc/ccdaddy/internal/ccactivity"
	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/liveowner"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
)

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
// is what lifts that, one oracle ask -- liveowner.MinAskInterval apart at most --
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

// resolveStore names one login -- the store Claude Code reads first, or the
// other one (identifyStores) -- and it is where the oracle is actually asked.
//
// This is the identity ORACLE, and it is a network call because nothing local
// can answer. The refresh token is the anchor attribution compares on, the
// server rotates it whenever anything refreshes, and after a rotation the
// store and ccdad hold two generations of one lineage that share no field.
// The endpoint is what turns "these bytes match nothing" back into a name.
//
// Naming and adoption are liveowner's, shared with every `ccdad` command that
// writes over Claude Code's login; liveowner.Adopt says why adoption is
// identity-guarded and ordered, and liveowner.Namer.Name why a failure to
// reach the endpoint answers Unresolved and never Foreign. The answer is
// REMEMBERED per login (e.owners, for as long as a store holds the login --
// loginMemory), so a login is asked about once rather than once a minute, and
// a LoginView can name it from memory.
func (e *Engine) resolveStore(ctx context.Context, s *store.Store, live cclink.Blob) (store.Account, liveowner.Verdict) {
	if e.ResolveOwner == nil {
		return store.Account{}, liveowner.Unresolved
	}
	owner, v := e.namer().Name(ctx, s, live)
	liveowner.Note(e.recorder(), live, owner.UUID, v)
	return owner, v
}

// namer is the daemon's liveowner.Namer: its memory first, then the record
// every process writes, and the oracle -- both held to e.pace
// (liveowner.Pace) -- with what it establishes queued for the record
// (recorder).
//
// Remembered only once the verdict SETTLED (liveowner.Verdict.Resolved). A
// failed adoption answers AdoptFailed, and remembering the owner anyway would
// name the login from memory on every later tick -- so it would never be
// asked about or adopted again, and the account's only live grant would sit
// unadopted.
func (e *Engine) namer() liveowner.Namer {
	n := liveowner.Namer{
		Known: func(id string) (string, bool) {
			if uuid, ok := e.owners.get(id); ok {
				return uuid, true
			}
			return e.pace.Known(e.oracleRecord(), id, e.now())
		},
		Remember: e.remember,
		Rec:      e.recorder(),
		Now:      e.now,
		Stores:   cclink.ReadLoginStores,
		SessionsBefore: func(t time.Time) (bool, error) {
			return sessionsStartedBefore(t, e.now())
		},
	}
	if e.ResolveOwner != nil {
		n.Ask = e.pace.Ask(e.now, func(ctx context.Context, token string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, e.pollTimeout())
			defer cancel()
			return e.ResolveOwner(ctx, token)
		})
	}
	if e.RefreshKept != nil {
		n.Refresh = func(ctx context.Context, login cclink.Blob) (cclink.Blob, error) {
			ctx, cancel := context.WithTimeout(ctx, e.pollTimeout())
			defer cancel()
			return e.RefreshKept(ctx, login)
		}
		// Held to the oracle's interval, and armed before the claim for the
		// reason Ask's is: the case that repeats is an endpoint that cannot be
		// reached, and a tick turns once a second. A refresh that succeeds
		// happens once per kept login whatever this says
		// (store.ClaimKeptRefresh).
		n.MayRefresh = func() bool { return e.keptPace.Take(e.now()) }
	}
	return n
}

// sessionsStartedBefore is ccactivity.StartedBefore, as a var so a test does
// not read the process table of the machine it runs on.
var sessionsStartedBefore = ccactivity.StartedBefore
