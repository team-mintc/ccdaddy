package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/team-mintc/ccdaddy/internal/atomicfile"
	"github.com/team-mintc/ccdaddy/internal/cclink"
)

// Kept logins: a login a `ccdad` command was about to write over in Claude
// Code's stores while nobody could say whose it was.
//
// Claude Code refreshes the live login itself, and the login it mints is the
// only copy of that account's grant until something stores it (the daemon
// adopts it on its next tick). A switch that writes over it first -- with no
// daemon running, or with the profile endpoint unable to answer -- would
// throw the grant away, and the account's stored refresh token is the one
// Claude Code just spent. So the command keeps the login here first, and
// every process that names logins (liveowner.Namer.NameKept) names it from
// here, and adopts it, exactly as it would have from the store it left.
//
// It is a directory of its own, beside the credentials directory and NOT in
// it: a file in there that no account names is an orphan that doctor tells
// the user to delete (OrphanCredentialsAt), and a kept login is not one. Each
// file is the login's account-scoped keys (cclink.Extract), at 0600, named by
// its LoginHash -- so keeping the same login twice is one file -- and it is
// read with no lock: every write is a rename, and a kept login is written
// once and then only removed.

// keptLoginsDir is the directory under the store home.
const keptLoginsDir = "unnamed-logins"

// KeptLogin is one kept login: its LoginHash, and its account-scoped keys.
type KeptLogin struct {
	Hash  string
	Login cclink.Blob
}

// Nameable reports whether the identity oracle can still be asked about the
// kept login: it is asked with the login's access token, so not when it has
// none and not once that has expired. A login that does not say when it
// expires is.
func (k KeptLogin) Nameable(now time.Time) bool {
	if _, ok := cclink.AccessToken(k.Login); !ok {
		return false
	}
	at, ok := cclink.LoginExpiry(k.Login)
	return !ok || now.Before(at)
}

func keptDir() (string, error) {
	root, err := spentRecordRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, keptLoginsDir), nil
}

// KeepLogin keeps login and answers the file it is in, and whether this call
// created it rather than finding it kept already. A login with no identity is
// not one anything could name or adopt, and is refused.
func KeepLogin(login cclink.Blob) (path string, created bool, err error) {
	id := cclink.LoginIdentity(login)
	if id == "" {
		return "", false, errors.New("the login carries no token to keep")
	}
	dir, err := keptDir()
	if err != nil {
		return "", false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false, fmt.Errorf("creating %s: %w", dir, err)
	}
	encoded, err := json.Marshal(cclink.Extract(login))
	if err != nil {
		return "", false, fmt.Errorf("encoding the login: %w", err)
	}
	path = filepath.Join(dir, LoginHash(id)+".json")
	// The same refresh token kept already, from the other store or an earlier
	// command, with an access token that lasts at least as long: that copy is
	// the one to name it with, and it stays.
	if raw, err := atomicfile.ReadFile(path); err == nil {
		var prior cclink.Blob
		if json.Unmarshal(raw, &prior) == nil && !cclink.IssuedAfter(login, prior) {
			return path, false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("reading %s: %w", path, err)
	}
	_, statErr := os.Stat(path)
	if err := atomicfile.WriteFile(path, encoded, 0o600); err != nil {
		return "", false, err
	}
	return path, errors.Is(statErr, os.ErrNotExist), nil
}

// KeptLogins answers every kept login, in hash order. A store that has kept
// none -- no directory -- answers none. A directory that cannot be read is an
// error, and so is a kept file that cannot be read: a caller deciding whether
// a stored login is safe to refresh must read either as a login it cannot
// rule out. A file that reads and does not parse as the login its name says is
// skipped: nothing could name or adopt it, holding for it would hold for good,
// and an interrupted write's temp file is not a kept login.
func KeptLogins() ([]KeptLogin, error) {
	dir, err := keptDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	var kept []KeptLogin
	for _, e := range entries {
		hash, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		raw, err := atomicfile.ReadFile(filepath.Join(dir, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			// Dropped since the listing: another process settled it.
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", e.Name(), err)
		}
		var login cclink.Blob
		if json.Unmarshal(raw, &login) != nil || LoginHash(cclink.LoginIdentity(login)) != hash {
			continue
		}
		kept = append(kept, KeptLogin{Hash: hash, Login: login})
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Hash < kept[j].Hash })
	return kept, nil
}

// DropKeptLogin removes a kept login, by hash. One already gone is not an
// error: two processes naming the same login both drop it.
func DropKeptLogin(hash string) error {
	dir, err := keptDir()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, hash+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
