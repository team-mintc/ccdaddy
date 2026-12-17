package daemon

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/team-mintc/ccdaddy/internal/cclink"
)

// THE STORE BEHIND THE ITEM. The item holds u-2, which is live and spent; the
// file holds a login nobody has named -- what Claude Code writes there when
// its keychain write fails after a refresh. The plan wants u-1, and its switch
// writes both stores. While the file's login cannot be named it is not written
// over: it may be the only copy of a managed account's grant.
func TestATickDoesNotOverwriteAnUnnamedLoginBehindTheItem(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	seedAccount(t, "u-2", "org-2")
	kc := withItem(t, "u-2")
	writeLiveLoginRT(t, "RT-nobody-named", tickEpoch.Add(9*time.Hour))
	recordActive(t, "u-2")

	srv, fetch := usageByToken("u-1")
	defer srv.Close()
	e := engineFor(t, tokensAreFine, fetch)
	e.ResolveOwner = func(context.Context, string) (string, error) {
		return "", errors.New("the profile endpoint did not answer")
	}

	before := readLiveFile(t)
	tick(t, e)
	tick(t, e)

	if !bytes.Equal(before, readLiveFile(t)) {
		t.Fatalf("the tick overwrote the unnamed login behind the item: %s", readLiveFile(t))
	}
	if secret, _ := kc.Secret(); !strings.Contains(secret, `"RT-u-2"`) {
		t.Fatalf("the item was written while the file could not be named: %s", secret)
	}
}

// Named as nobody's here, the same file is the machine ccdad exists to move
// off, and the plan's switch writes over it.
func TestATickSwitchesOverAForeignLoginBehindTheItem(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	seedAccount(t, "u-2", "org-2")
	kc := withItem(t, "u-2")
	writeLiveLoginRT(t, "RT-somebody-else", tickEpoch.Add(9*time.Hour))
	recordActive(t, "u-2")

	srv, fetch := usageByToken("u-1")
	defer srv.Close()
	e := engineFor(t, tokensAreFine, fetch)
	e.ResolveOwner = func(context.Context, string) (string, error) {
		return "an-account-this-store-does-not-hold", nil
	}

	tick(t, e)
	tick(t, e)

	if !strings.Contains(string(readLiveFile(t)), `"RT-u-1"`) {
		t.Fatalf("the file = %s, want u-1's login: a foreign login held the switch off", readLiveFile(t))
	}
	if secret, _ := kc.Secret(); !strings.Contains(secret, `"RT-u-1"`) {
		t.Fatalf("the item = %s, want u-1's login", secret)
	}
}

// A login the stores' own evidence names is not one to stand down on because
// the oracle cannot be asked about it again. The file holds u-1's older login,
// which u-1's history names (superseded), and the oracle refuses its revoked
// access token;
// the plan leaves u-1, so its switch is also the split's repair, and it goes
// ahead.
func TestAnOlderLoginTheStoreNamesDoesNotHoldTheSwitch(t *testing.T) {
	isolateEngine(t)
	seedAccount(t, "u-1", "org-1")
	seedAccount(t, "u-2", "org-2")
	s := openEngineStore(t)
	a, _ := s.Get("u-1")
	var old cclink.Blob
	mustUnmarshal(t, blobExpiring("RT-u-1-old", tickEpoch.Add(time.Hour)), &old)
	if err := s.Add(a, old); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(a, oauthBlob("RT-u-1")); err != nil {
		t.Fatal(err)
	}
	withItem(t, "u-1")
	writeLiveLoginRT(t, "RT-u-1-old", tickEpoch.Add(time.Hour))
	recordActive(t, "u-1")
	splitReadings(t) // u-1 at 99%: the plan moves to u-2

	e := engineFor(t, tokensAreFine, noFetch)
	e.ResolveOwner = func(context.Context, string) (string, error) {
		return "", errors.New("401: that access token was revoked")
	}
	tick(t, e)

	if got := activeOnDisk(t); got != "u-2" {
		t.Fatalf("active = %q, want u-2: a login u-1's own history names held the switch", got)
	}
}
