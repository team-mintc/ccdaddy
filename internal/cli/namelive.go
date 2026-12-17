package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/ccactivity"
	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/liveowner"
	"github.com/team-mintc/ccdaddy/internal/store"
	"github.com/team-mintc/ccdaddy/internal/switcher"
	"github.com/team-mintc/ccdaddy/internal/tokens"
)

// nameBeforeOverwrite is what a command that writes over Claude Code's login
// does first: name every login in Claude Code's stores that this store cannot
// name, and adopt it when it is a managed account's newer login -- the daemon's
// naming, through the same code (liveowner).
//
// Claude Code refreshes the live login itself, and until something stores the
// login it minted, that login is the only copy of the account's grant: the
// account's stored refresh token is the one the refresh spent. The daemon
// adopts it on its next tick; with no daemon running nothing did, and a switch
// wrote over the only copy -- so switching back later installed the spent one.
//
// A login the profile endpoint cannot name now -- offline, refused, an
// expired bearer -- is KEPT before the write (store.KeepLogin) and named from
// there later, by the daemon or by the next command that comes through here;
// so is one whose adoption failed. The write itself goes ahead as it always
// did: refusing it would strand the user on a login they asked to leave over a
// question the endpoint may answer in a minute. A login that can be neither
// named nor kept is the one case that refuses, with an error: writing over it
// would throw it away, which is the loss this exists to stop. A login the
// endpoint names as nobody's here is not kept: there is nothing of any managed
// account in it. Nor is one with no access token, which cannot be named and
// cannot authenticate a session either.
//
// It answers what the stores held once they were named, for the write's
// Request.Expect, or nil when they could not be read. It costs nothing when
// every login in the stores is one this store can name, which is the ordinary
// case: no request, no line.
func nameBeforeOverwrite(cmd *cobra.Command, s *store.Store) (*switcher.StoresAt, error) {
	stderr := cmd.ErrOrStderr()
	rec := cliRecorder{logf: func(format string, a ...any) {
		fmt.Fprintf(stderr, "note: "+format+"\n", a...)
	}}
	n := liveowner.Namer{
		// The record is this process's memory of what the oracle said: a
		// login it already named costs no request.
		Known: func(id string) (string, bool) { return rec.Record().NamedLogin(store.LoginHash(id)) },
		Ask:   askOnce(liveowner.OwnerResolver(newProfileClient())),
		Rec:   rec,
		// A kept login whose access token expired is refreshed once to be
		// named, here as in the daemon: a command is one pass, so it is tried
		// at most once per command.
		Refresh:        refreshKept,
		Stores:         cclink.ReadLoginStores,
		SessionsBefore: sessionsBefore,
	}
	n.NameKept(cmd.Context(), s, time.Now())
	stores, err := cclink.ReadLoginStores()
	if err != nil {
		// Unread, so unnamed: the write goes ahead as a switch always has
		// over a store it cannot read (`ccdad switch` says why), and decides
		// under the lock from its own read.
		return nil, nil
	}
	var lost error
	view := switcher.ViewLogin(stores, s.Accounts(), s.Credentials, s.ActiveUUID(), nil)
	n.NameStores(cmd.Context(), s, stores, view, func(login cclink.Blob, _ store.Account, v liveowner.Verdict) {
		if _, usable := cclink.AccessToken(login); v.Resolved() || !usable {
			return
		}
		path, created, err := store.KeepLogin(login, &store.KeptBy{Active: s.ActiveUUID()})
		if err != nil {
			lost = fmt.Errorf("Claude Code holds a login ccdad cannot name yet, and keeping a copy of it "+
				"failed (%w); not writing over it, because it may be the only copy of a managed account's "+
				"login. Try again once the profile endpoint answers, or start the daemon", err)
			return
		}
		if created {
			fmt.Fprintf(stderr, "note: Claude Code holds a login ccdad cannot name yet; a copy is kept at %s "+
				"and adopted once the profile endpoint says whose it is\n", path)
		}
	})
	if lost != nil {
		return nil, lost
	}
	// The stores as they were NAMED, not read again: naming writes nothing to
	// them, so a second read could only differ by a login written since --
	// one nobody named or kept, which the write must stand down for.
	at := view.At()
	return &at, nil
}

// refreshKept spends a kept login's refresh token (tokens.Source.RefreshKept).
// It is a var so a test can describe the token endpoint without dialing it.
var refreshKept = func(ctx context.Context, login cclink.Blob) (cclink.Blob, error) {
	return tokens.New().RefreshKept(ctx, login)
}

// sessionsBefore is ccactivity.StartedBefore as of now, as a var so a test
// can describe which Claude Code sessions are running.
var sessionsBefore = func(t time.Time) (bool, error) { return ccactivity.StartedBefore(t, time.Now()) }

// askOnce is ask, asked at most once per access token: a login kept a moment
// ago because the endpoint could not name it is the next thing NameKept asks
// about, and the answer would be the same.
func askOnce(ask liveowner.Resolver) liveowner.Resolver {
	type answer struct {
		uuid string
		err  error
	}
	asked := map[string]answer{}
	return func(ctx context.Context, token string) (string, error) {
		if a, ok := asked[token]; ok {
			return a.uuid, a.err
		}
		uuid, err := ask(ctx, token)
		asked[token] = answer{uuid, err}
		return uuid, err
	}
}

// recordTimeout is how long a command waits for the record's lock: a write is
// a sub-second operation, as the daemon's is.
const recordTimeout = 5 * time.Second

// cliRecorder is a command's liveowner.Recorder: its notes, and the record
// every process reads, written at once.
type cliRecorder struct{ logf func(format string, a ...any) }

func (r cliRecorder) Logf(format string, a ...any) { r.logf(format, a...) }

func (r cliRecorder) Record() store.OracleRecord { return store.LoadOracleRecord() }

// Write records n now. A record that cannot be written is said: the daemon
// keeps such a naming in memory and retries it, and a command has no later
// pass to retry from.
func (r cliRecorder) Write(n liveowner.Naming) {
	if err := store.WithSpentRecord(recordTimeout, func(st *store.SpentRecord) error {
		n.ApplyTo(st)
		return nil
	}); err != nil {
		r.Logf("could not record what the profile endpoint said about a login Claude Code holds: %v", err)
	}
}
