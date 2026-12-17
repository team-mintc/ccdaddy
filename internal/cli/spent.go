package cli

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/provider"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
	"github.com/team-mintc/ccdaddy/internal/view"
)

// spentLoginReason is why a's stored login is not presented, and what lifts
// the hold, in the words every command uses after its own "Not ...ing X:" --
// store.HoldReason's, with what the login stores hold now taken from v (nil
// when they could not be read).
func spentLoginReason(a store.Account, hold store.Hold, v *switcher.LoginView) string {
	now := store.StoresUnknown
	switch {
	case v == nil:
	case holdsUnnamedLogin(*v):
		now = store.StoresHoldUnnamed
	default:
		now = store.StoresHoldNoneUnnamed
	}
	return store.HoldReason(hold, a.Label(), now)
}

// holdsUnnamedLogin reports whether a login store holds a login this store
// cannot name: one the identity oracle has still to name.
func holdsUnnamedLogin(v switcher.LoginView) bool {
	return (v.HasItem && v.Item.State == switcher.LiveUnattributed) || v.File.State == switcher.LiveUnattributed
}

// loginView is the stores as a command read them, attributed against s, or nil
// when the read failed.
func loginView(s *store.Store, stores cclink.LoginStores, err error) *switcher.LoginView {
	if err != nil {
		return nil
	}
	v := switcher.ViewLogin(stores, s.Accounts(), s.Credentials, s.ActiveUUID(), nil)
	return &v
}

// spentHoldOf is the hold a refusal carries, and whether it carries one.
func spentHoldOf(err error) (store.Hold, bool) {
	var se *store.SpentError
	if errors.As(err, &se) {
		return se.Hold, true
	}
	return store.NotHeld, false
}

// spentLoginNotices is one line per account whose stored login no command
// presents, for status: such an account is out of every plan and every poll,
// and a hold only a new login lifts would otherwise go unseen.
func spentLoginNotices(s *store.Store, stores cclink.LoginStores, storesErr error) []string {
	holds := s.SpentLogins(stores, store.LoadOracleRecord()) // stores are the zero value when the read failed
	v := loginView(s, stores, storesErr)
	var out []string
	for _, a := range s.Accounts() {
		if hold := holds[a.UUID]; hold.Held() {
			out = append(out, fmt.Sprintf("Not presenting %s's stored login: %s.\n", a.Label(), spentLoginReason(a, hold, v)))
		}
	}
	return out
}

// checkSpentLogins reports every account whose stored login no command
// presents, and what lifts each hold (spentLoginReason).
//
// A hold the record keeps is a warning: it is what keeps a spent refresh token
// from revoking a newer login, but the account is out of every plan, every
// poll and every probe while it lasts, and some holds only a new login lifts.
// A record that cannot be read is a failure, and its row names every account
// the record may hold, for the advice that comes with it
// (store.SpentRecordAdvice).
func checkSpentLogins(root string, usable, accountsUsable bool, stores cclink.LoginStores, storesErr error) check {
	const name = "spent-logins"
	if !usable {
		return check{name, levelSkipped, "there is no store to check"}
	}
	if !accountsUsable {
		return check{name, levelSkipped, noAccountList}
	}
	accounts, err := store.AccountsAt(root)
	if err != nil {
		return check{name, levelFail, fmt.Sprintf("the account list cannot be read: %v", err)}
	}
	recorded, _ := store.ActiveAt(root)
	lookup := func(uuid string) (cclink.Blob, error) { return store.CredentialsAt(root, uuid) }
	var v *switcher.LoginView
	if storesErr == nil {
		view := switcher.ViewLogin(stores, accounts, lookup, recorded, nil)
		v = &view
	} else {
		stores = cclink.LoginStores{} // no evidence: the record decides alone
	}
	rec := store.LoadOracleRecord()
	owners := store.OwnersOf(accounts, lookup)
	var held, unreadable []string
	for _, a := range accounts {
		if a.Provider != provider.Claude {
			continue
		}
		stored, lerr := lookup(a.UUID)
		// A stored login that cannot be read is no evidence it is not spent:
		// the record may hold it, and once the file reads again removing the
		// record would let it be presented. It is on the list like the rest.
		if lerr != nil && rec.LoadError() != nil {
			unreadable = append(unreadable, fmt.Sprintf("%s (%s, whose stored login cannot be read either)",
				a.Label(), a.UUID))
			continue
		}
		switch hold := a.StoredLoginSpent(stored, stores, owners, rec); hold {
		case store.NotHeld:
		case store.HeldUnreadableRecord:
			unreadable = append(unreadable, fmt.Sprintf("%s (%s)", a.Label(), a.UUID))
		default:
			held = append(held, fmt.Sprintf("%s (%s): %s", a.Label(), a.UUID, spentLoginReason(a, hold, v)))
		}
	}
	// AN UNREADABLE RECORD is a failure, and its advice names every account
	// it may hold: each must be logged in again before the file can go, or the
	// file restored (store.SpentRecordAdvice).
	if lerr := rec.LoadError(); lerr != nil {
		who := "each account it may hold as spent"
		if len(unreadable) > 0 {
			who += ": " + strings.Join(unreadable, ", ")
		}
		return check{name, levelFail, fmt.Sprintf("the record of which stored logins are spent cannot be "+
			"read (%v), so no stored login Claude Code is not already using is presented -- to a refresh, a "+
			"switch, `ccdad run` or a probe -- until it can. %s", lerr, store.SpentRecordAdvice(who))}
	}
	if len(held) == 0 {
		return check{name, levelOK, "no stored login is held back as spent"}
	}
	return check{name, levelWarn, "ccdad presents none of these stored logins -- to a refresh, a switch, " +
		"`ccdad run` or a probe -- and the engine plans around them: " + strings.Join(held, "; ")}
}

// checkKeptLogins reports the logins a `ccdad` command kept before writing
// over Claude Code's login because nobody could say whose they were
// (store.KeptLogins): how many, how long ago, whether each can still be named
// and what happens to it next. No token is printed: a login is shown by the
// start of its file name, which is a hash of it.
//
// Such a login may be the only copy of a managed account's grant, and while
// it can still be named -- asked about with its access token, or refreshed
// once first when that has expired -- no stored login past use is refreshed
// (tokens.keptMayHold). The daemon and the next `ccdad switch` name it; this
// row is where a login nothing will ever name is seen at all. A warning while
// any is kept, and a report rather than a repair, like every row here.
func checkKeptLogins(root string, usable, accountsUsable bool, stores cclink.LoginStores, storesErr error,
	now time.Time) check {
	const name = "kept-logins"
	if !usable {
		return check{name, levelSkipped, "there is no store to check"}
	}
	if !accountsUsable {
		return check{name, levelSkipped, noAccountList}
	}
	kept, err := store.KeptLoginsAt(root)
	if err != nil {
		return check{name, levelFail, fmt.Sprintf("the logins ccdad kept before writing over Claude Code's "+
			"cannot be read (%v), so no stored login past use is refreshed until they can", err)}
	}
	if len(kept) == 0 {
		return check{name, levelOK, "no login is kept unnamed"}
	}
	accounts, err := store.AccountsAt(root)
	if err != nil {
		return check{name, levelFail, fmt.Sprintf("the account list cannot be read: %v", err)}
	}
	lookup := func(uuid string) (cclink.Blob, error) { return store.CredentialsAt(root, uuid) }
	rec := store.LoadOracleRecord()
	var lines []string
	for _, k := range kept {
		// A file written a moment after now was read, or under a clock that
		// stepped back, is kept now, not "due".
		age := max(now.Sub(k.KeptAt), 0)
		lines = append(lines, fmt.Sprintf("%s, kept %s ago: %s", store.ShortHash(k.Hash),
			view.HumanDuration(age), keptLoginState(k, kept, stores, storesErr, accounts, lookup, rec, now)))
	}
	return check{name, levelWarn, fmt.Sprintf(
		"%d login%s ccdad kept before writing over Claude Code's, because nobody could say whose %s, "+
			"%s in %s: %s",
		len(kept), plural(len(kept), "", "s"), plural(len(kept), "it was", "they were"),
		plural(len(kept), "is", "are"), filepath.Join(root, store.KeptLoginsDir), strings.Join(lines, "; "))}
}

// keptLoginState is what a kept login is waiting for, in the words of the
// kept-logins row. It never suggests deleting a login that still holds
// (store.KeptLogin.Pending), or whose refresh may be in flight.
func keptLoginState(k store.KeptLogin, kept []store.KeptLogin, stores cclink.LoginStores, storesErr error,
	accounts []store.Account, lookup func(string) (cclink.Blob, error), rec store.OracleRecord, now time.Time) string {
	const holds = "; until then no stored login past use is refreshed"
	if owner, ev := store.OwnerByEvidence(cclink.LoginIdentity(k.Login), accounts, lookup); ev != store.NoEvidence {
		return fmt.Sprintf("%s stores it now; the next pass drops this copy", owner.Label())
	}
	if uuid, ok := rec.NamedLogin(k.Hash); ok {
		if uuid == "" {
			return "the profile endpoint named it as an account ccdad does not manage; the next pass drops it"
		}
		who := uuid
		for _, a := range accounts {
			if a.UUID == uuid {
				who = a.Label()
			}
		}
		return fmt.Sprintf("the profile endpoint named it as %s's and storing it failed; the next pass "+
			"stores it", who)
	}
	if k.Nameable(now) {
		return "unnamed; the daemon or the next `ccdad switch` asks the profile endpoint whose it is" + holds
	}
	switch {
	case k.Recovery == store.RecoveryRefreshed:
		return fmt.Sprintf("refreshed, and kept again as %s; the next pass drops this copy",
			store.ShortHash(k.Successor))
	case k.InFlight(now):
		return "its access token has expired, and a refresh of it, to name it, is in flight" + holds
	case k.Recovery == store.RecoveryStarted:
		return "a refresh of it was started and its outcome never recorded, so it is never refreshed again " +
			"and holds nothing; if an account has lost its login since, log in to it again with `ccdad add " +
			"claude`. The file can then be deleted"
	case k.Recovery == store.RecoveryCarried:
		return "its access token has expired, and a login named since it was kept may carry it on, so it " +
			"is not refreshed and holds nothing. The file can be deleted once every account still has its login"
	case k.Recovery == store.RecoveryRejected:
		return "its access token has expired, and the token endpoint refused its refresh token as spent, so " +
			"nothing can recover it and it holds nothing. The file can be deleted"
	case !k.Recoverable(now):
		return "its access token has expired and it carries no refresh token that can still be used, so " +
			"nothing can name it; it holds nothing, and the file can be deleted"
	}
	if why := store.KeptRecoveryBlocked(k, kept, stores, storesErr, accounts, lookup, rec,
		sessionsBefore, now); why != "" {
		return "its access token has expired; it is refreshed once, to be named, as soon as nothing else " +
			"may hold it, and now " + why + holds
	}
	return "its access token has expired; the daemon or the next `ccdad switch` refreshes it once, to be " +
		"named" + holds
}
