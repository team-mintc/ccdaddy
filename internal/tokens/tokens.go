// Package tokens hands out a valid access token for a managed account,
// refreshing the stored credential snapshot when one has expired.
//
// It exists because polling N accounts means holding N valid bearers, and every
// stored access token expires in about eight hours. Without it, `oauth.Refresh`
// has no production caller at all: every inactive account answers "unknown"
// after the first day, and the unknown-is-not-zero rule then leaves the engine
// with nothing it may rank.
//
// It is its own package rather than a corner of internal/usage or
// internal/store. It is a TOKEN-endpoint concern, not a usage-endpoint one, and
// internal/store must never make a network call — an account database that can
// block on api.anthropic.com is one every CLI command inherits a timeout from.
package tokens

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/cclock"
	"github.com/team-mintc/ccdaddy/internal/oauth"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
)

// DefaultSkew is how long before its stated expiry a token is treated as
// expired. A poll that starts with four minutes left can still be answering
// when the token dies, and a 401 costs a retry against a 28-30 requests per
// rolling hour budget.
const DefaultSkew = 5 * time.Minute

// DefaultLockTimeout bounds the wait for Claude Code's refresh lock. Claude
// Code holds it for one token-endpoint round trip, so this outlasts a normal
// hold without stalling a tick.
const DefaultLockTimeout = 9 * time.Second

var (
	// ErrRejected means the token endpoint refused the stored refresh token
	// itself. This is the ONLY failure that says anything about the account,
	// and the only one the anti-flap quarantine may trigger on.
	ErrRejected = errors.New("the stored refresh token was rejected")

	// ErrUnavailable means the endpoint could not be reached or would not
	// answer — a laptop on a plane, or Anthropic returning 503. It says
	// nothing about the account, and quarantining on it would take the whole
	// fleet out over one outage.
	ErrUnavailable = errors.New("the token endpoint could not be reached")

	// ErrLiveMoved means the live login changed while it was being read: it is
	// now another managed account's, or no OAuth login at all. Nothing was
	// written, nothing was spent, and the next read asks again. It says nothing
	// about the account.
	ErrLiveMoved = errors.New("the live login changed while it was being read")

	// ErrNoOAuthCredential means the account has no claudeAiOauth to refresh.
	// A `ccdad add-token` account is the ordinary case: Claude Code reads those
	// from an environment variable or ~/.claude.json, and there is no refresh
	// grant behind them.
	ErrNoOAuthCredential = errors.New("that account has no OAuth login to refresh")

	// ErrLivenessUnknown means the live credential store could not be READ, so
	// this account cannot be shown to be — or not to be — the login Claude Code
	// is authenticating with. On macOS a locked login keychain answers
	// errSecInteractionNotAllowed and cclink.Load reports it rather than
	// falling back to the file, which is the ordinary way to reach this.
	//
	// It says NOTHING about the account, so it must never quarantine one: it is
	// a fact about this machine's ability to look, not about the grant. See
	// AccessToken for why the answer is a refusal rather than a refresh.
	ErrLivenessUnknown = errors.New("the live credential store could not be read, so whether this account is the live login cannot be established")

	// ErrLiveTokenStale means the account's grant is Claude Code's to spend,
	// and this Source would have had to spend it: the LIVE login has reached
	// Claude Code's own refresh window, or the stored login is one Claude Code
	// holds -- or may have rotated past -- in a store this Source did not take
	// it from, or a session ccdad seeded holds it in a credential home of its
	// own (store.HoldSessionGrant), or another ccdad process is spending it.
	// ccdad never rotates a login Claude Code holds; a second spender there
	// revokes the grant every running session is using. See AccessToken.
	ErrLiveTokenStale = errors.New("this account's grant is Claude Code's to refresh, not ccdad's")
)

// Source hands out access tokens.
//
// The zero value is not usable; call New.
type Source struct {
	Client *oauth.Client
	// Now is the clock, injectable because every decision here is an expiry
	// comparison.
	Now func() time.Time
	// Skew is how long before expiry a token counts as expired.
	Skew time.Duration
	// LockTimeout bounds the wait for Claude Code's refresh lock.
	LockTimeout time.Duration

	// Log records every refresh grant this Source SPENDS. Nil is silent.
	//
	// A refresh token is single-use: minting a new pair revokes the old one. So
	// a mint nobody recorded is a credential destroyed leaving nothing behind
	// but a file mtime, and that is how the 2026-09-01 logout read as causeless
	// -- five grants were spent between 22:45 and 03:28 while daemon.log's
	// entire account of those eight hours was "tick still failing". See logMint
	// for what one line has to say.
	Log func(format string, a ...any)
}

// New returns a Source with the production client and clock.
func New() *Source {
	return &Source{
		Client:      oauth.NewClient(),
		Now:         time.Now,
		Skew:        DefaultSkew,
		LockTimeout: DefaultLockTimeout,
	}
}

// AccessToken returns a usable bearer for one managed account.
//
// THE LIVE ACCOUNT IS THE WHOLE DESIGN HERE, and the rule is ownership: the
// grant Claude Code is logged in with is Claude Code's, and ccdad never spends
// it. Rotating a refresh token revokes the old one, and since 2026-12-16 the
// token endpoint revokes the old ACCESS token with it, so a second spender of
// a grant a running session holds is a logout rather than a race.
//
// Measured on Claude Code 2.1.341-2.1.348 against a synthetic token server
// that revokes as the real one does, which is what the rule is built on: it
// refreshes ahead of a 401 only inside its own five-minute window
// (cclink.SelfRefreshThreshold), under `.oauth_refresh.lock`; it caches the
// macOS keychain item for about thirty seconds, and a write to the
// credentials file ends that cache at once. At its window, and on a 401, it
// reads the store again past the cache and acts on what the store holds NOW:
// another login whose access token is good is adopted, spending nothing; no
// login at all is "Not logged in"; and the login it was using is refreshed
// with the refresh token that store holds. So the one rotation that kills a
// session is one the store does not show yet. ccdad's rotation ahead of
// Claude Code (f834bc53, the (5m, 30m] band) spent the grant and wrote the
// new pair over both stores afterwards; a session whose request 401'd in
// between -- the access token was revoked -- read the spent login back,
// refreshed with it, got invalid_grant, and blanked the login. The harness
// reproduces that sequence with the error text the three logouts since the
// server began revoking showed, "OAuth session expired and could not be
// refreshed"; that each of them ran exactly so is inferred, not observed.
// Claude Code's own rotation is written under `.oauth_refresh.lock`; that a
// session's 401 recovery waits on that lock is read from the bundle's
// strings ("OAuth 401 recovery: waiting up to"), not measured.
//
// A session still holding an account a switch moved away from is NOT such a
// spender, cached keychain item or not: every store of the home the switch
// wrote holds another login, or none, by then, so when the account's refresh here revokes the access token
// the session is using, its next request 401s and it acts on what the store
// holds, which is never the stored login. So no account is held here for
// sessions that started before a switch. (A kept login's one refresh does
// wait for them -- store.KeptRecoveryBlocked -- but not for this: there a
// session's process stands for stores and spends ccdad cannot see.) A
// Claude Code session becomes a second spender only while a store it reads still holds that
// login or a generation of it ccdad has not stored, and the refusals below
// are for exactly those: isLiveLogin and claudeCodeMayHold for Claude Code's
// own stores (ErrLivenessUnknown when they cannot be read), keptMayHold for a
// login a command kept before writing over it, and store.SessionHoldsGrant
// for a session ccdad seeded in a credential home of its own. A Claude Code
// started on a CLAUDE_CONFIG_DIR ccdad did not make is visible to none of
// them.
//
// The live login is therefore READ, never refreshed: this reads what Claude
// Code has, adopts it into the stored snapshot so a later `ccdad switch` back is
// not carrying a dead token, and returns it. Claude Code's `.oauth_refresh.lock`
// IS taken for that read -- it is the only thing that stops the read landing
// between Claude Code's write of a new access token and its write of the
// matching refresh token. An INACTIVE account takes no Claude Code lock at all:
// nothing in ~/.claude is being read or written for it, and taking a lock over
// a file that is not involved would stall Claude Code for no reason.
//
// A live login inside Claude Code's window answers ErrLiveTokenStale. Claude
// Code refreshes it the next time it makes a request, or when it starts, and
// the result is adopted; with no Claude Code running an expired live token
// costs nothing but this account's readings meanwhile.
//
// What f834bc53 bought by rotating -- a stored snapshot that never falls a
// generation behind the live store, so attribution never loses the account --
// is bought by ADOPTION instead, and the generation gap it leaves is closed
// from both ends. The daemon names an unattributed live login through the
// identity oracle on every tick it is there, not only when a switch is
// planned, and stores it when it is a managed account's newer login
// (daemon.Engine.adoptLive). Until that has happened, no stored login past use
// is refreshed here (claudeCodeMayHold): its refresh token may be the one
// Claude Code just spent, and spending it again is invalid_grant at best and a
// revocation of the newer grant at worst. Nor is a stored login a session
// ccdad seeded is holding in a credential home of its own -- `ccdad run`, or a
// probe -- refreshed under it (store.HoldSessionGrant). Only accounts no Claude Code can
// be holding are refreshed by ccdad, as they always were.
func (s *Source) AccessToken(ctx context.Context, uuid string) (string, error) {
	st, err := store.Open()
	if err != nil {
		return "", err
	}
	stores, liveErr := cclink.ReadLoginStores()
	// A STORED LOGIN WHOSE REFRESH TOKEN IS SPENT is not presented at all, live
	// or not, refreshed or merely handed out: whoever minted the newer login
	// spent it, and presenting it again can revoke the newer login with it.
	// The decision is store.Account.StoredLoginSpent, taken on the very copy
	// used below (store.Store.PresentableLogin) against the stores just read,
	// so every process that gets a token here -- the daemon's poll, a `ccdad
	// status --refresh` -- applies it. It is taken when the read FAILED too, on
	// the zero stores it returned: no evidence, and the daemon's record
	// decides alone.
	oracle := store.LoadOracleRecord()
	stored, hold, err := st.PresentableLogin(uuid, stores, oracle)
	if err != nil {
		return "", err
	}
	if hold.Held() {
		a, _ := st.Get(uuid)
		return "", &store.SpentError{UUID: uuid, Label: a.Label(), Hold: hold}
	}
	rec, ok := recordOf(stored)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNoOAuthCredential, uuid)
	}

	// An unreadable live store does not make this account INACTIVE. It makes
	// its liveness UNKNOWN, and those are opposite answers, because the
	// inactive branch below SPENDS the account's refresh token. The grant is
	// rotating and single-use, so spending one that somebody else is still
	// holding — Claude Code here, another machine — revokes their copy, and
	// the next thing they do with it is told the refresh token expired. (A
	// `ccdad run` session in its own credential home is a holder this Source
	// can see: it holds the account's session hold; see refreshOwned.)
	//
	// This is rotation-stomp invariant 1, "cannot attribute the live file" is
	// not "nobody is live". The switcher honours it and this Source did not:
	// on 2026-09-01 a login keychain that had locked answered
	// errSecInteractionNotAllowed for eight hours, cclink.Load reported that
	// rather than falling back to the file, isLiveLogin then answered false for
	// every account, and every managed account's grant was rotated from here
	// with no log line and no live-store write.
	//
	// Serving a stored token that is still good stays allowed: it spends
	// nothing and takes no lock. Only the rotation is refused, which is also
	// what makes refresh's own precondition true rather than merely assumed.
	//
	// The live branch needs no guard of its own: a failed Load answers a nil
	// blob, isLiveLogin refuses that, and liveToken re-reads under the lock and
	// reports the same failure if it is ever reached another way.
	var live cclink.Blob
	if liveErr == nil {
		live, _, liveErr = stores.Live()
	}
	if isLiveLogin(rec, live) {
		return s.liveToken(uuid, rec)
	}

	if !s.expired(rec) {
		return rec.AccessToken, nil
	}
	// Everything from here decides whether to SPEND the grant, so it is
	// decided under the account's grant lock, on what is read once that is
	// held: see refreshOwned.
	if !store.GrantLockHeld(ctx, uuid) {
		return s.refreshOwned(ctx, uuid)
	}
	if liveErr != nil {
		return "", fmt.Errorf("%w: %q: %v", ErrLivenessUnknown, uuid, liveErr)
	}
	// The store BEHIND the item is a store Claude Code falls back to, so a
	// file that could not be read is a login that cannot be ruled out -- the
	// same answer as an unreadable lead store, for the same reason.
	if stores.HasItem && stores.FileErr != nil {
		return "", fmt.Errorf("%w: %q: the credentials file behind the keychain item: %v",
			ErrLivenessUnknown, uuid, stores.FileErr)
	}
	// A login Claude Code holds, or may hold, is not refreshed here: in the
	// other store behind the keychain item, or rotated past what is stored and
	// not adopted yet. See claudeCodeMayHold.
	if why, held := claudeCodeMayHold(st, uuid, rec, stores, oracle); held {
		return "", fmt.Errorf("%w: %q %s", ErrLiveTokenStale, uuid, why)
	}
	if why, held := keptMayHold(st, uuid, rec, oracle, s.now()); held {
		return "", fmt.Errorf("%w: %q %s", ErrLiveTokenStale, uuid, why)
	}
	// A session ccdad seeded with the grant -- `ccdad run` in either mode, or
	// a probe -- is a Claude Code holding it in a credential home of its own,
	// and it refreshes the grant itself; the store gets the new pair back when
	// the session ends. One that ended without that carry-back holds the stored
	// login still: it may be a generation the session rotated past
	// (store.HoldSessionGrant).
	if held, err := store.SessionHoldsGrant(ctx, uuid, "", stored); err != nil {
		return "", fmt.Errorf("%w: %q: whether a ccdad session holds its grant: %v", ErrLivenessUnknown, uuid, err)
	} else if held {
		return "", fmt.Errorf("%w: %q is held by a ccdad session, which refreshes it itself -- or ended "+
			"without carrying its login back (`ccdad doctor` names it)", ErrLiveTokenStale, uuid)
	}
	return s.refresh(ctx, uuid, rec)
}

// refreshOwned takes uuid's grant lock (store.WithGrantLock), which every
// ccdad process spending this grant or seeding a session with it takes, and
// asks AccessToken again under it: every decision -- the spent-login hold,
// liveness, what Claude Code's stores and the kept logins may hold, whether a
// session holds the grant -- is taken afresh on what is read once the lock is
// held, and nothing else in ccdad spends the refresh token or hands it to a
// session until the new pair is saved. A login another process refreshed
// while this one waited is read as the good login it now is, and served.
func (s *Source) refreshOwned(ctx context.Context, uuid string) (string, error) {
	var token string
	err := store.WithGrantLock(ctx, uuid, func(ctx context.Context) error {
		var err error
		token, err = s.AccessToken(ctx, uuid)
		return err
	})
	if errors.Is(err, store.ErrGrantLockBusy) {
		return "", fmt.Errorf("%w: %q: %v", ErrLiveTokenStale, uuid, err)
	}
	return token, err
}

// afterIdentityCheck runs between AccessToken's unlocked identity check and
// liveToken's locked re-read, and does nothing. A test replaces it to land a
// switch in that window, which no timing can arrange reliably.
var afterIdentityCheck = func() {}

// liveToken answers for the account Claude Code is logged in as.
func (s *Source) liveToken(uuid string, stored record) (string, error) {
	afterIdentityCheck()
	lockDir, err := cclock.OAuthRefreshLockDir()
	if err != nil {
		return "", err
	}
	lock, err := cclock.Acquire(lockDir, cclock.Options{
		Stale:   cclock.RefreshStale,
		Timeout: s.LockTimeout,
	})
	if err != nil {
		return "", fmt.Errorf("waiting for Claude Code's refresh lock: %w", err)
	}
	live, rerr := cclink.Load()
	// Release's own error is part of the answer — it performs the synchronous
	// re-stat that is the only check able to see a takeover since the touch
	// goroutine's last tick — so it is joined rather than dropped. Nothing is
	// written under this lock, so a takeover only means the read may be torn;
	// reporting it is what lets the caller retry instead of believing it.
	err = errors.Join(rerr, lock.Release())
	if err != nil {
		return "", fmt.Errorf("reading the live login: %w", err)
	}

	current, ok := recordOf(live)
	if !ok {
		// The file changed under us between the identity check and this read.
		return "", fmt.Errorf("%w: the live credentials file no longer holds an OAuth login", ErrLiveMoved)
	}

	// Adopt whatever Claude Code has rotated to, so a later `ccdad switch` back
	// to this account does not install a token the server has already revoked.
	if current.AccessToken != stored.AccessToken || current.RefreshToken != stored.RefreshToken {
		if err := s.adopt(uuid, live, current, stored); err != nil {
			return "", err
		}
	}
	// Inside Claude Code's window the grant is about to be spent, by Claude
	// Code and nobody else. See AccessToken.
	if s.expired(current) {
		return "", fmt.Errorf("%w: %q", ErrLiveTokenStale, uuid)
	}
	return current.AccessToken, nil
}

// refresh trades an inactive account's stored refresh token for a new pair.
//
// The store lock is NOT held across the network call. It is a flock, so it has
// no staleness to lose, but a thirty-second token round trip would stall every
// CLI command that wants to write for its whole duration. The read is taken
// before the call and the write after it, and the write re-reads under the lock
// — see save.
//
// No Claude Code lock is taken at any point: this account is not the live
// login, so nothing in ~/.claude is being read or written for it.
func (s *Source) refresh(ctx context.Context, uuid string, rec record) (string, error) {
	updated, access, err := s.mint(ctx, rec)
	if err != nil {
		return "", err
	}
	serr := s.save(uuid, updated, rec.RefreshToken)
	// After the save and before its error returns. The grant is already spent
	// either way, and the error the caller gets names a store that would not
	// write -- never the rotation that made writing necessary.
	s.logMint(uuid, serr)
	if serr != nil {
		return "", serr
	}
	return access, nil
}

// mint spends rec's refresh token for a new pair and answers rec with the pair
// folded in, and the new access token. It is the one call to the token
// endpoint here, for refresh and RefreshKept alike.
func (s *Source) mint(ctx context.Context, rec record) (json.RawMessage, string, error) {
	fresh, err := s.Client.Refresh(ctx, oauth.RefreshParams{
		RefreshToken:     rec.RefreshToken,
		StoredScopes:     rec.Scopes,
		SubscriptionType: rec.SubscriptionType,
		ClientID:         rec.ClientID,
	})
	if err != nil {
		return nil, "", classify(err)
	}
	updated, err := rec.apply(fresh, s.now())
	if err != nil {
		return nil, "", err
	}
	return updated, fresh.AccessToken, nil
}

// RefreshKept spends the refresh token of a login a `ccdad` command kept
// before writing over it (store.KeptLogins), and answers the login with the
// new pair in place of the old -- every other key as it was. It writes
// nothing: the caller keeps the answer before anything else
// (store.RecordKeptRefresh), because the token it spent is revoked the moment
// the endpoint answers.
//
// It exists for one purpose, and the caller is what makes it safe: the
// identity oracle is asked with a login's access token, so a kept login whose
// access token expired before anything named it can be named again only with
// a new one (liveowner.Namer.NameKept). The caller refreshes only a login no
// Claude Code store and no stored login holds (store.KeptRecoveryBlocked), and
// once (store.ClaimKeptRefresh). A refusal that names the refresh token dead
// answers ErrRejected, and an outage ErrUnavailable, as AccessToken's do.
func (s *Source) RefreshKept(ctx context.Context, login cclink.Blob) (cclink.Blob, error) {
	rec, ok := recordOf(login)
	if !ok || rec.RefreshToken == "" {
		return nil, fmt.Errorf("%w: the kept login carries no refresh token", ErrNoOAuthCredential)
	}
	updated, _, err := s.mint(ctx, rec)
	if err != nil {
		return nil, err
	}
	out := cclink.Blob{}
	for k, v := range login {
		out[k] = v
	}
	out["claudeAiOauth"] = updated
	return out, nil
}

// logMint records one spent grant, and whether the store took the replacement.
//
// Only an account Claude Code cannot be holding is ever refreshed here (see
// AccessToken), so the store is the one copy, and a store that refused the new
// pair has lost it outright -- the grant it replaced is revoked and nothing
// holds the replacement. That outcome returns an error, but to a caller that
// may only retry; this line is what says a grant was spent.
//
// "not the live login" stays in every line: it is what a reader of daemon.log
// greps for when a session died, and it says ccdad was not the spender.
//
// No token text is ever formatted here. The uuid is the account's primary key
// and says everything a reader needs; the secret says nothing a reader needs
// and would be in a file that rotates.
func (s *Source) logMint(uuid string, storeErr error) {
	if s.Log == nil {
		return
	}
	if storeErr != nil {
		s.Log("refreshed the grant for %s (not the live login), but the ccdad store refused the new pair: %v; "+
			"the grant it replaced is revoked and the replacement is held nowhere", uuid, storeErr)
		return
	}
	s.Log("refreshed the grant for %s (not the live login): the new pair is in the ccdad store", uuid)
}

// save writes a claudeAiOauth record back into the account's stored snapshot,
// under the store lock, re-reading inside it.
//
// expect is the refresh token that was on disk when this operation started. The
// re-read compares against it, and that is what makes two processes refreshing
// the same account survivable rather than merely unlikely. Refresh is not
// idempotent: if something else rotated this account while the request was in
// flight, one of the two tokens has already been revoked and there is no way
// from here to tell which. The stored one wins, because whoever wrote it is
// already using it — writing ours over the top would put a token in the file
// that its own holder does not know about. The real mitigation is upstream: the
// daemon singleton means only one process polls.
func (s *Source) save(uuid string, updated json.RawMessage, expect string) error {
	return store.WithStore(func(st *store.Store) error { return writeRecord(st, uuid, updated, expect) })
}

// adopt takes the live login into this account's stored snapshot, deciding
// whose it is in the SAME store transaction that writes it.
//
// The identity check in AccessToken ran before Claude Code's refresh lock was
// taken, and a switch can land in between: it installs another managed
// account's stored record, so adopting what it left would file that account's
// grant under this uuid, and the next switch to this account would log in as
// the other one. A rotation of THIS login is not stored anywhere yet, so
// "matches another account's record" is what tells a switch from a rotation.
// See liveOwner for what it cannot tell apart.
//
// Under one lock, because a decision taken outside it can be overtaken: a
// remove deletes an account's credential file before its entry, and a scan
// that ran in between would miss the account it was looking for.
func (s *Source) adopt(uuid string, live cclink.Blob, current, stored record) error {
	return store.WithStore(func(st *store.Store) error {
		if !isLiveLogin(stored, live) {
			if owner := liveOwner(st, live, uuid); owner != "" {
				return fmt.Errorf("%w: it is now %s's, not %s's", ErrLiveMoved, owner, uuid)
			}
		}
		return writeRecord(st, uuid, current.raw, stored.RefreshToken)
	})
}

// writeRecord is save's body, for a caller already inside the store lock.
func writeRecord(st *store.Store, uuid string, updated json.RawMessage, expect string) error {
	current, err := st.Credentials(uuid)
	if err != nil {
		return err
	}
	if theirs, ok := recordOf(current); ok && theirs.RefreshToken != expect {
		// Something rotated this account while the request was in flight.
		return nil
	}
	next := cclink.Blob{}
	for k, v := range current {
		next[k] = v
	}
	next["claudeAiOauth"] = updated

	acct, ok := st.Get(uuid)
	if !ok {
		return fmt.Errorf("%w: %q", store.ErrNotFound, uuid)
	}
	return st.Add(acct, next)
}

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Source) skew() time.Duration {
	if s.Skew > 0 {
		return s.Skew
	}
	return DefaultSkew
}

// expired reports whether a record's access token is past use.
//
// A record with no expiry answers false: it is what a hand-written or very old
// credential looks like, and refreshing on every single tick because a field is
// missing would burn the token endpoint for nothing. The 401 that follows is
// recoverable; the request storm is not.
func (s *Source) expired(rec record) bool {
	if rec.ExpiresAt.IsZero() {
		return false
	}
	return !s.now().Add(s.skew()).Before(rec.ExpiresAt)
}

// classify maps a token-endpoint failure onto the two outcomes a caller may act
// on, and it is the one place the distinction is drawn.
//
// Only TokenErrorInvalidCode says anything about the ACCOUNT: a 401, or any
// status carrying RFC 6749's invalid_grant, means this refresh token is dead.
// TokenErrorTransport is a laptop on a plane and TokenErrorStatus is Anthropic
// having a bad minute; quarantining the fleet on either would turn one outage
// into a manual re-login for every account. TokenErrorInvalidScope has already
// had its one retry inside oauth.Refresh, and surfacing here still means the
// ENDPOINT refused the scope set rather than the credential.
func classify(err error) error {
	var te *oauth.TokenError
	if !errors.As(err, &te) {
		// A context cancellation, or a malformed body. Neither is evidence
		// about the account.
		return err
	}
	if te.Kind == oauth.TokenErrorInvalidCode {
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// record is the parsed shape of a claudeAiOauth object, plus the raw bytes it
// came from so unknown fields can be written back untouched.
type record struct {
	AccessToken      string
	RefreshToken     string
	ExpiresAt        time.Time
	Scopes           []string
	SubscriptionType string
	ClientID         string

	raw json.RawMessage
}

func recordOf(b cclink.Blob) (record, bool) {
	raw, ok := b["claudeAiOauth"]
	if !ok {
		return record{}, false
	}
	return parseRecord(raw)
}

func parseRecord(raw json.RawMessage) (record, bool) {
	var wire struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		// ExpiresAt is in MILLISECONDS. oauth.TokenResponse.ExpiresIn is in
		// SECONDS, and the credential writer bridges them as `now +
		// expires_in*1000`. Comparing the two directly puts every expiry
		// roughly fifty years in the past, which refreshes on every tick and
		// burns the token endpoint — the exact failure this comment exists to
		// stop the next reader reintroducing.
		ExpiresAt        *int64   `json:"expiresAt"`
		Scopes           []string `json:"scopes"`
		SubscriptionType string   `json:"subscriptionType"`
		ClientID         string   `json:"clientId"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return record{}, false
	}
	if wire.AccessToken == "" && wire.RefreshToken == "" {
		return record{}, false
	}
	rec := record{
		AccessToken:      wire.AccessToken,
		RefreshToken:     wire.RefreshToken,
		Scopes:           wire.Scopes,
		SubscriptionType: wire.SubscriptionType,
		ClientID:         wire.ClientID,
		raw:              raw,
	}
	if wire.ExpiresAt != nil {
		rec.ExpiresAt = time.UnixMilli(*wire.ExpiresAt)
	}
	return rec, true
}

// apply folds a token response into the stored record, preserving every field
// the response did not speak to.
//
// The round-trip rule: decode as map[string]json.RawMessage and replace only
// what is being changed. clauth's typed struct drops refreshTokenExpiresAt,
// rateLimitTier and clientId on every re-serialize, and clientId is what a
// revocation request needs.
func (rec record) apply(fresh *oauth.TokenResponse, now time.Time) (json.RawMessage, error) {
	payload := map[string]any{}
	if len(rec.raw) > 0 {
		// A record we cannot parse as an object is replaced rather than
		// merged: there is nothing in it to preserve.
		_ = json.Unmarshal(rec.raw, &payload)
	}
	ms := now.UnixMilli()
	payload["accessToken"] = fresh.AccessToken
	payload["refreshToken"] = fresh.RefreshToken
	// Seconds in, milliseconds out. See parseRecord.
	payload["expiresAt"] = ms + fresh.ExpiresIn*1000
	if fresh.RefreshTokenExpiresIn > 0 {
		payload["refreshTokenExpiresAt"] = ms + fresh.RefreshTokenExpiresIn*1000
	}
	// An empty scope string means the endpoint did not restate the set, which
	// is not the same as restating it as empty.
	if scopes := strings.Fields(fresh.Scope); len(scopes) > 0 {
		payload["scopes"] = scopes
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encoding the refreshed credential: %w", err)
	}
	return encoded, nil
}

// liveOwner is the managed Claude account other than except whose stored
// record the live login is, or "" when it is none of theirs -- which is what a
// fresh rotation of except looks like, because the rotated pair has not been
// stored anywhere yet.
//
// "" is an inference by elimination and not a resolved identity: a login this
// store does not hold at all also answers "". Telling those apart needs the
// identity oracle, which is liveowner's and not this package's.
// What this does rule out is the case a switch produces.
//
// It runs inside the store lock, and an account whose credential cannot be
// read is SKIPPED. Under the lock no remove is half done, so an unreadable file
// is a broken one, and a switch installs the record it reads from that very
// file: an account whose file cannot be read now is not one a switch has just
// installed. Refusing there instead would leave a genuine rotation of except
// unadopted, and the next read would spend the grant Claude Code has already
// rotated away.
func liveOwner(st *store.Store, live cclink.Blob, except string) string {
	for _, a := range st.Accounts() {
		if a.UUID == except || a.Provider != provider.Claude {
			continue
		}
		creds, err := st.Credentials(a.UUID)
		if err != nil {
			continue
		}
		if rec, ok := recordOf(creds); ok && isLiveLogin(rec, live) {
			return a.UUID
		}
	}
	return ""
}

// isLiveLogin reports whether this stored record is the login Claude Code is
// currently using. Both tokens are compared because a record can carry either
// one alone, which is the same anchor `ccdad which` attributes on.
func isLiveLogin(rec record, live cclink.Blob) bool {
	current, ok := recordOf(live)
	if !ok {
		return false
	}
	switch {
	case rec.RefreshToken != "" && current.RefreshToken != "":
		return rec.RefreshToken == current.RefreshToken
	case rec.AccessToken != "" && current.AccessToken != "":
		return rec.AccessToken == current.AccessToken
	}
	return false
}

// claudeCodeMayHold reports whether one of Claude Code's login stores holds,
// or may hold, a generation of uuid's login that is not rec, and says how. rec
// is the stored login, past use, and the caller is about to refresh it.
//
// Two shapes, and both are the ownership rule rather than a guard of their
// own:
//
//   - THE STORE BEHIND THE ITEM holds rec exactly. With a keychain item,
//     Claude Code falls back to the credentials file whenever its keychain
//     read fails, so an account the file holds -- a split login -- can be the
//     one a session is spending even though the item names somebody else. The
//     split repair puts it in both stores, and Claude Code refreshes it
//     meanwhile.
//   - A STORE HOLDS A LOGIN NOBODY HAS NAMED: no managed account's stored
//     record matches it, and the identity oracle's record does not name it
//     (store.OracleRecord.NamedLogin -- an account ccdad manages, or nobody
//     here), and no account superseded it (loginOwner). A login one of
//     those names as uuid's own holds uuid alone. That is what Claude Code
//     refreshing a login leaves, from either store: the refresh token is the
//     attribution anchor and the rotation changed it. Until the daemon's oracle names the new login and stores it
//     (daemon.Engine.adoptLive, identifyStores), any stored login past use may
//     be the generation Claude Code just spent, and which one cannot be told
//     locally -- so none is refreshed. A login the oracle named as uuid's own
//     holds uuid too: the newer one is store.HeldByNewerLogin already, and an
//     older one means a session may be holding a generation ccdad has stored.
//
// The second shape holds every stale account rather than a presumed one, and
// that is deliberate. A presumption -- the account ccdad last made live --
// misses a split login whose file side Claude Code rotated through its
// fallback, and that is a spender ccdad cannot see. What bounds the hold is
// the oracle: the daemon asks about an unnamed login on the tick it appears,
// at most liveowner.MinAskInterval apart, and records the answer for every process.
func claudeCodeMayHold(st *store.Store, uuid string, rec record, stores cclink.LoginStores, oracle store.OracleRecord) (string, bool) {
	for _, login := range stores.Logins() {
		if _, ok := recordOf(login); !ok {
			continue
		}
		if isLiveLogin(rec, login) {
			return "is live in a store Claude Code falls back to", true
		}
		if owner := loginOwner(st, login); owner != "" {
			if owner != uuid {
				continue
			}
			// uuid's own: a login the store has moved past (a generation
			// it superseded), or one stored since rec was read -- the
			// daemon adopting the very rotation this call would otherwise
			// race. Either way rec is not the login to spend.
			return "is held by Claude Code in a generation other than the stored one this call read", true
		}
		if named, ok := oracle.NamedLogin(store.LoginHash(cclink.LoginIdentity(login))); ok && named != uuid {
			continue
		}
		return "may be the login Claude Code just refreshed: it holds a login ccdad has not named yet, " +
			"and the daemon names and adopts it before any stale stored login is refreshed", true
	}
	return "", false
}

// keptMayHold is claudeCodeMayHold for the logins a `ccdad` command kept
// before writing over them, because nobody could say whose they were
// (store.KeptLogins): a login Claude Code had just refreshed is the only copy
// of that account's grant, and the account's stored refresh token is the one
// that refresh spent. Until the login is named, no stored login past use is
// refreshed -- the same rule as for a login nobody has named in Claude Code's
// own stores, for the same reason, lifted the same way: the daemon, or the
// next command that writes over Claude Code's login, names it and adopts it
// (liveowner.Namer.NameKept).
//
// A kept login provably a managed account's by local evidence (loginOwner) is
// settled -- stored, or a generation the store moved past -- and holds
// nothing, and neither does one the oracle has named as another account's or
// nobody's. Unlike a login in Claude Code's stores, nothing is presenting a
// kept one, so an older generation of uuid is no reason to hold uuid. What
// does hold is a stored login that is not rec any more: a kept login adopted
// and dropped by another process between the read of rec and this check
// leaves no kept login behind, only the stored one it became, and rec is then
// the spent generation. One whose access token has expired holds exactly as
// long as it can still be recovered -- refreshed once and named -- or its
// refresh is in flight (store.KeptLogin.Pending, liveowner.Namer.NameKept):
// that is what lifts the hold. One whose refresh was ruled out, or claimed
// and never recorded, or that has no usable refresh token holds nothing,
// since nothing could ever lift the hold. A kept login that cannot be read
// may be any of these, and is a login that cannot be ruled out.
func keptMayHold(st *store.Store, uuid string, rec record, oracle store.OracleRecord, now time.Time) (string, bool) {
	kept, err := store.KeptLogins()
	if err != nil {
		return fmt.Sprintf("may be held by a login ccdad kept before writing over it, and those cannot be read (%v)", err), true
	}
	if stored, err := st.Credentials(uuid); err != nil || !isLiveLogin(rec, stored) {
		return "has stored another login since this call read it", true
	}
	for _, k := range kept {
		if !k.Pending(now) || isLiveLogin(rec, k.Login) {
			continue
		}
		if loginOwner(st, k.Login) != "" {
			continue
		}
		if named, ok := oracle.NamedLogin(k.Hash); ok && named != uuid {
			continue
		}
		return "may be the login Claude Code refreshed before a switch wrote over it: ccdad kept that login " +
			"because nobody could say whose it was, and names and adopts it before any stale stored login is " +
			"refreshed", true
	}
	return "", false
}

// loginOwner is the managed Claude account a login provably belongs to by
// local evidence alone, or "": the account whose stored record it is, read
// NOW rather than from the snapshot the caller decided on, or the account
// that superseded it (store.Account.Superseded) -- an older generation
// Claude Code may still hold, which the identity oracle cannot name because
// its access token is revoked.
func loginOwner(st *store.Store, login cclink.Blob) string {
	if owner := liveOwner(st, login, ""); owner != "" {
		return owner
	}
	id := cclink.LoginIdentity(login)
	for _, a := range st.Accounts() {
		if a.Provider == provider.Claude && a.Superseded(id) {
			return a.UUID
		}
	}
	return ""
}

// Freshen refreshes an account's stored credential and returns the snapshot a
// switch should install in its place.
//
// It exists because a switch and a poll want the same work and stop at
// different places: the poll wants a bearer, the switch wants the RECORD, and
// the record is what AccessToken leaves behind in the store rather than what it
// returns. So this runs the same path and reads the result back, instead of a
// second refresh-and-save that could disagree with the first.
//
// THE LIVE LOGIN IS NOT REFRESHED HERE either, and it does not need its own
// branch to be safe: AccessToken answers ErrLiveTokenStale for a live account
// whose token has expired, and for one Claude Code has rotated and ccdad has
// not adopted yet, which arrives at the caller as a refusal to switch
// rather than as a rotation performed behind a running session. switcher's own
// exemption for the account it believes is live is the first line of that
// defence; this is the second, and the one that holds when the belief is stale.
func (s *Source) Freshen(ctx context.Context, uuid string) (cclink.Blob, error) {
	if _, err := s.AccessToken(ctx, uuid); err != nil {
		return nil, err
	}
	st, err := store.Open()
	if err != nil {
		return nil, err
	}
	return st.Credentials(uuid)
}
