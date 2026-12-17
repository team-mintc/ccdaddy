package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/identity"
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

// liveVerdict is what resolving an unnameable live login established.
//
// The three values are the three answers, and the reason this type exists is
// that the middle one used to be missing. A credentials file that matches no
// stored snapshot was read as "nobody is live", which is the answer for an
// EMPTY file and the opposite of the answer for a managed account whose refresh
// token Claude Code has just rotated.
type liveVerdict uint8

const (
	// liveUnresolved: the owner could not be established. Indistinguishable
	// from a managed account mid-rotation, so it is treated as one.
	liveUnresolved liveVerdict = iota
	// liveAdopted: the owner is a managed account, and the rotated pair has
	// been taken back into its stored snapshot. Attribution matches again.
	liveAdopted
	// liveForeign: the owner is an account this store does not manage. There
	// is nothing of ours under the file, so a swap may proceed.
	liveForeign
	// liveOwned: the owner is a managed account, and the login is NOT newer
	// than the one it has stored -- an older generation whose refresh token is
	// already spent. It is not adopted: storing it would put a dead grant over
	// a live one. The oracle's memory names it, so a LoginView sees it as that
	// account's (switcher.LiveResolved).
	liveOwned
	// liveAdoptFailed: the owner is a managed account and the login is NEWER
	// than its stored one -- the account's live grant -- but storing it
	// failed. Not remembered, so it is asked about and adopted again; until
	// then the account's stored refresh token is already spent, and nothing
	// may present it (verdictFor records the naming every process holds it
	// by; see Engine.nameUnstored).
	liveAdoptFailed
)

// resolveLive answers who owns the login in the credentials file when the file
// itself cannot say, and repairs the store when the answer is one of ours.
//
// This is the identity ORACLE, and it is a network call because nothing local
// can answer. The refresh token is the anchor attribution compares on, the
// server rotates it whenever anything refreshes, and after a rotation the file
// and the store hold two generations of one lineage that share no field. The
// endpoint is what turns "these bytes match nothing" back into a name.
//
// Adoption is identity-GUARDED, and that guard is the whole safety argument.
// Writing the live blob into whichever account ccdad last switched to would be
// the cheap version and it is the one that destroys an account: if the user ran
// /login inside Claude Code, the live file holds somebody else's grant, and
// storing it over a managed account's snapshot overwrites that account's only
// refresh token with a stranger's. Only a uuid the endpoint itself returned may
// name the account being written.
//
// A failure to reach the endpoint answers liveUnresolved, never liveForeign.
// Offline is not evidence that the login belongs to somebody else, and the
// direction to fail in is the one that leaves a running session alone.
func (e *Engine) resolveLive(ctx context.Context, s *store.Store) (store.Account, liveVerdict) {
	if e.ResolveOwner == nil {
		return store.Account{}, liveUnresolved
	}
	live, err := cclink.Load()
	if err != nil {
		return store.Account{}, liveUnresolved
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
// older generation -- lifts it too: resolveStore records the naming where
// every process reads it.
//
// It reports whether it named a managed account's newer login -- adopted, or
// adopted and not stored -- so the caller knows the evaluation it holds
// predates that and does not act on it.
func (e *Engine) adoptLive(ctx context.Context, s *store.Store, ev switcher.Evaluation) (named bool) {
	asked := map[string]bool{}
	for _, st := range []struct {
		blob   cclink.Blob
		holder switcher.StoreHolder
	}{
		{ev.Stores.Item, ev.Login.Item},
		{ev.Stores.File, ev.Login.File},
	} {
		// Both stores, the one behind the item included: Claude Code falls
		// back to the file, and a login there nobody has named holds stale
		// stored logins as surely as one in the item does -- with the item
		// blanked, nothing else would ever ask about it.
		//
		// LiveResolved too: a login the daemon's memory names and no stored
		// record matches is still unnamed to every other process until the
		// naming is recorded (recordNaming), and asking again from memory
		// costs no request.
		unnamed := st.holder.State == switcher.LiveUnattributed || st.holder.State == switcher.LiveResolved
		if !unnamed || st.holder.ID == "" || asked[st.holder.ID] {
			continue
		}
		asked[st.holder.ID] = true
		owner, verdict := e.resolveStore(ctx, s, st.blob)
		switch verdict {
		case liveAdopted:
			e.logf("adopted the login Claude Code refreshed for %s; it is %s's stored login now",
				owner.Label(), owner.Label())
			named = true
		case liveAdoptFailed:
			// verdictFor has logged it and placed the hold.
			named = true
		}
	}
	return named
}

// resolveStore is resolveLive for any one login -- the store Claude Code reads
// first, or the other one (identifyStores) -- and it is where the oracle is
// actually asked.
//
// Two things were added for the split-login repair. The answer is REMEMBERED
// per login (e.owners, for as long as a store holds the login -- loginMemory),
// so a login is asked about once rather than once a minute, and a LoginView can
// name it from memory. And adoption is ORDERED: a
// login replaces the account's stored one only when it was issued later. Both
// stores can hold a login of the same account in different generations, and
// adopting the older over the newer would put a spent refresh token back into
// the store and undo the adoption the other store had just made.
func (e *Engine) resolveStore(ctx context.Context, s *store.Store, live cclink.Blob) (store.Account, liveVerdict) {
	if e.ResolveOwner == nil {
		return store.Account{}, liveUnresolved
	}
	id := cclink.LoginIdentity(live)
	if uuid, known := e.owners.get(id); known && id != "" {
		owner, verdict := e.verdictFor(s, live, uuid)
		e.recordNaming(live, uuid, verdict)
		return owner, verdict
	}
	token, ok := liveAccessToken(live)
	if !ok {
		// A login with no access token cannot be resolved and cannot be used.
		// Standing down on it costs nothing: Claude Code cannot authenticate
		// with it either, so nothing is running underneath.
		return store.Account{}, liveUnresolved
	}

	// Armed BEFORE the ask, and for EVERY verdict. Before, so an ask that hangs
	// or is refused still costs the interval -- an endpoint having a bad day is
	// exactly the case that repeats. Every verdict, because the two that resolve
	// change the world within this tick and do not come back here: adoption
	// gives the next tick a baseline again, and foreign lets the swap proceed.
	// The verdict that does come back every second is the one this bounds.
	now := e.now()
	if now.Before(e.nextResolveAt) {
		// Not "nobody is live", and not "somebody else's". Holding the question
		// leaves exactly what an unreachable endpoint leaves -- a file this
		// store still cannot name -- so it answers with the same verdict, and
		// act() stands the swap down rather than writing over a running login.
		return store.Account{}, liveUnresolved
	}
	e.nextResolveAt = now.Add(resolveMinInterval)

	ctx, cancel := context.WithTimeout(ctx, e.pollTimeout())
	defer cancel()
	uuid, err := e.ResolveOwner(ctx, token)
	if err != nil || uuid == "" {
		return store.Account{}, liveUnresolved
	}
	if _, managed := s.Get(uuid); !managed {
		uuid = ""
	}
	owner, verdict := e.verdictFor(s, live, uuid)
	// Remembered only once the verdict SUCCEEDED. A failed adoption answers
	// unresolved, and remembering the owner anyway would name the login from
	// memory on every later tick -- so it would never be asked about or
	// adopted again, and the account's only live grant would sit unadopted.
	if id != "" && verdict != liveUnresolved && verdict != liveAdoptFailed {
		e.remember(id, uuid)
		e.recordNaming(live, uuid, verdict)
	}
	return owner, verdict
}

// recordNaming puts the oracle's answer about a login it leaves where it is
// -- nobody's here, or a managed account's older generation -- where every
// process reads it, unless it is there already.
//
// Such a login is still one no stored record matches, and every process's
// token source holds stale stored logins while one sits in a store unnamed
// (tokens.claudeCodeMayHold). The naming is what lifts that, so it cannot live
// in this daemon's memory alone. It is checked on the memory path too: the
// record forgets a naming the moment no store holds the login, the memory
// keeps it for loginMemoryGrace, and a login back inside that grace would
// otherwise be named here and held everywhere else for good. An adopted login
// is matched by its stored record and needs no naming.
func (e *Engine) recordNaming(live cclink.Blob, uuid string, verdict liveVerdict) {
	if verdict != liveForeign && verdict != liveOwned {
		return
	}
	id := cclink.LoginIdentity(live)
	if id == "" {
		return
	}
	if named, ok := e.oracleRecord().NamedLogin(store.LoginHash(id)); ok && named == uuid {
		return
	}
	e.nameLogin(live, uuid)
}

// verdictFor turns the oracle's answer about live into a verdict, adopting
// live into its owner's stored login when it is the newer of the two. uuid ""
// is a login that belongs to no account here.
func (e *Engine) verdictFor(s *store.Store, live cclink.Blob, uuid string) (store.Account, liveVerdict) {
	owner, managed := s.Get(uuid)
	if uuid == "" || !managed {
		return store.Account{}, liveForeign
	}
	// Overlaid onto what the account already holds, not written in its place.
	// store.Add replaces the credential file WHOLESALE -- `ccdad add claude`
	// carries the same warning for the same reason -- so handing it Extract(live)
	// alone would delete this account's stored api-key record along with any
	// account-scoped key the live file happens not to carry, as the price of
	// adopting a refreshed token.
	//
	// Extract rather than the live blob whole for the other half of it: a
	// stored snapshot holds the account-scoped keys and nothing else, and
	// carrying this machine's device identity into one is what Extract's own
	// doc comment forbids.
	next, err := s.Credentials(owner.UUID)
	if err != nil {
		e.logf("could not read %s's stored login to adopt into it: %v", owner.Label(), err)
		// What is stored could not be read, so it cannot be shown to be the
		// later of the two, and the stored token is held (nameUnstored) with
		// the spent login unknown.
		e.nameUnstored(owner, live, nil)
		return owner, liveAdoptFailed
	}
	if cclink.LoginIdentity(next) == cclink.LoginIdentity(live) {
		// Already stored -- adopted on an earlier pass.
		return owner, liveAdopted
	}
	if !cclink.IssuedAfter(live, next) {
		return owner, liveOwned
	}
	adopted := cclink.Blob{}
	for k, v := range next {
		adopted[k] = v
	}
	// The live file wins on every account-scoped key, and that is the point:
	// the oracle has just established these are this account's, and they are a
	// generation ahead of what the store holds.
	for k, v := range cclink.Extract(live) {
		adopted[k] = v
	}
	if err := adoptInto(s, owner, adopted); err != nil {
		// The rotated pair is still in the live file and the account is still
		// live, so nothing is lost but the repair -- provided the account's
		// spent stored token is not presented meanwhile; liveAdoptFailed is
		// how the caller knows to hold it.
		e.logf("could not adopt the login Claude Code rotated for %s: %v", owner.Label(), err)
		// Recorded HERE, so it covers every caller of the oracle, act's
		// resolveLive included, and with the stored login THIS verdict
		// compared as the spent one -- not one read again after the failure.
		// A write that failed on the store lock failed because something
		// else held it, and that something may have stored a NEWER login of
		// this account meanwhile; recorded as spent, that login would hold
		// the account for good. Recorded as `next`, the hold lifts at once,
		// because the stored login is no longer the spent one.
		e.nameUnstored(owner, live, next)
		return owner, liveAdoptFailed
	}
	return owner, liveAdopted
}

// adoptInto stores an adopted login, as a var so a test can describe a write
// that fails after another process stored a newer login meanwhile.
var adoptInto = func(s *store.Store, a store.Account, creds cclink.Blob) error { return s.Add(a, creds) }

// liveAccessToken pulls the bearer the oracle needs out of the live file.
//
// It is the one place in this package that handles a raw access token, it hands
// it straight to the resolver, and it keeps no copy — the credentials rule this
// tree holds is about tokens that travel, not about tokens that are used once
// at the site that read them.
func liveAccessToken(live cclink.Blob) (string, bool) {
	raw, ok := live["claudeAiOauth"]
	if !ok {
		return "", false
	}
	var wire struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.AccessToken == "" {
		return "", false
	}
	return wire.AccessToken, true
}

// ownerResolver adapts the profile client to the oracle's signature.
//
// It returns the uuid and nothing else. The profile endpoint answers with the
// email, the organization and the tier as well, and none of that may travel
// from here: the uuid is the primary key attribution needs, and a resolver that
// handed back a whole profile would invite a caller to trust the email — which
// is the field a recycled address can make wrong.
func ownerResolver(c *identity.Client) func(context.Context, string) (string, error) {
	return func(ctx context.Context, accessToken string) (string, error) {
		p, err := c.FetchProfile(ctx, accessToken)
		if err != nil {
			return "", err
		}
		return p.AccountUUID, nil
	}
}
