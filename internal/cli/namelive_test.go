package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/team-mintc/ccdaddy/internal/cclink"
	"github.com/team-mintc/ccdaddy/internal/store"
)

// profileDown stands the profile endpoint up as one that cannot answer.
func profileDown(t *testing.T) {
	t.Helper()
	stubProfile(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
}

// profileSays has the profile endpoint name the bearer AT-<rt> as uuid's, and
// refuse every other bearer, counting the asks. Every login in these tests
// carries its own bearer (liveLoginWithBearer), so an implementation asking
// with the wrong login's bearer is refused rather than told the answer.
func profileSays(t *testing.T, rt, uuid string) *atomic.Int32 {
	t.Helper()
	var asks atomic.Int32
	stubProfile(t, func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		if r.Header.Get("Authorization") != "Bearer AT-"+rt {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(profileJSON(uuid, uuid+"@example.com")))
	})
	return &asks
}

// profileSaysNobodyHere has the profile endpoint name every access token as
// an account this store does not manage.
func profileSaysNobodyHere(t *testing.T) {
	t.Helper()
	stubProfile(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(profileJSON("uuid-stranger", "stranger@example.com")))
	})
}

// liveLoginWithBearer is a login whose access token is its own, AT-<rt>.
func liveLoginWithBearer(rt string) string {
	return `{"claudeAiOauth":{"accessToken":"AT-` + rt + `","refreshToken":"` + rt +
		`","scopes":["user:inference","user:profile"]}}`
}

func storedRefreshOf(t *testing.T, uuid string) string {
	t.Helper()
	s, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	creds, err := s.Credentials(uuid)
	if err != nil {
		t.Fatal(err)
	}
	return cclink.LoginIdentity(creds)
}

func keptLogins(t *testing.T) []store.KeptLogin {
	t.Helper()
	kept, err := store.KeptLogins()
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

// refreshedMachine is a machine with no daemon on which Claude Code has just
// refreshed a's login: the live store holds a's newer login, which nothing has
// stored, and a's stored refresh token is the one that refresh spent.
func refreshedMachine(t *testing.T) {
	t.Helper()
	seedAccount(t, "uuid-a", "a@example.com")
	seedAccount(t, "uuid-b", "b@example.com")
	recordLive(t, "uuid-a")
	writeLiveFile(t, liveLoginWithBearer("RT-uuid-a-1"))
}

// THE GAP. With no daemon to adopt it, a manual switch wrote over the login
// Claude Code had just minted -- the only copy of a's grant -- and switching
// back to a later installed the refresh token that refresh had spent. The
// switch names the login first and stores it as a's, the way the daemon does,
// and says nothing about it: nothing went wrong.
func TestSwitchAdoptsTheLoginClaudeCodeRefreshedBeforeWritingOverIt(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	refreshedMachine(t)
	asks := profileSays(t, "RT-uuid-a-1", "uuid-a")

	code, _, stderr, top := runRoot(t, "switch", "b@example.com")
	if code != ExitOK {
		t.Fatalf("switch b = %d (%s):\n%s", code, top, stderr)
	}
	if got := storedRefreshOf(t, "uuid-a"); got != "refresh:RT-uuid-a-1" {
		t.Fatalf("a stores %q, want the login Claude Code refreshed: the switch wrote over its only copy", got)
	}
	if strings.Contains(stderr, "note:") || strings.Contains(stderr, "warning:") {
		t.Errorf("an adoption that went right was reported:\n%s", stderr)
	}
	if kept := keptLogins(t); len(kept) != 0 {
		t.Errorf("an adopted login was kept as well: %d", len(kept))
	}
	if n := asks.Load(); n != 1 {
		t.Errorf("the profile endpoint was asked %d times, want once", n)
	}

	if code, _, stderr, top := runRoot(t, "switch", "a@example.com"); code != ExitOK {
		t.Fatalf("switch a = %d (%s):\n%s", code, top, stderr)
	}
	if got := liveFileNow(t); !strings.Contains(got, "RT-uuid-a-1") {
		t.Fatalf("switching back installed something other than a's newer login:\n%s", got)
	}
	if n := asks.Load(); n != 1 {
		t.Errorf("a login every store can name was asked about again: %d asks", n)
	}
}

// The profile endpoint cannot answer, so the login cannot be named now. The
// switch goes ahead -- the user asked to leave it -- but the login is kept, and
// the next command that comes this way names it and adopts it from there.
func TestSwitchKeepsALoginItCannotNameAndAdoptsItLater(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	refreshedMachine(t)
	profileDown(t)

	code, _, stderr, top := runRoot(t, "switch", "b@example.com")
	if code != ExitOK {
		t.Fatalf("switch b = %d (%s):\n%s", code, top, stderr)
	}
	if !strings.Contains(liveFileNow(t), "RT-uuid-b") {
		t.Fatalf("the switch did not go ahead:\n%s", liveFileNow(t))
	}
	kept := keptLogins(t)
	if len(kept) != 1 || cclink.LoginIdentity(kept[0].Login) != "refresh:RT-uuid-a-1" {
		t.Fatalf("kept %+v, want the login the switch wrote over", kept)
	}
	if !strings.Contains(stderr, "a copy is kept") {
		t.Errorf("the switch did not say it kept the login it could not name:\n%s", stderr)
	}
	if got := storedRefreshOf(t, "uuid-a"); got != "refresh:RT-uuid-a" {
		t.Fatalf("a stores %q with nobody having named the login", got)
	}

	profileSays(t, "RT-uuid-a-1", "uuid-a")
	if code, _, stderr, top := runRoot(t, "switch", "a@example.com"); code != ExitOK {
		t.Fatalf("switch a = %d (%s):\n%s", code, top, stderr)
	}
	if got := liveFileNow(t); !strings.Contains(got, "RT-uuid-a-1") {
		t.Fatalf("switching back installed something other than the kept login, adopted:\n%s", got)
	}
	if kept := keptLogins(t); len(kept) != 0 {
		t.Errorf("a kept login that was adopted is still kept: %d", len(kept))
	}
}

// A login the endpoint names as nobody's here holds nothing of any managed
// account, so nothing is kept and nothing is said: writing over it is what a
// switch has always done.
func TestSwitchKeepsNothingForALoginThatIsNobodysHere(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	refreshedMachine(t)
	profileSaysNobodyHere(t)

	code, _, stderr, top := runRoot(t, "switch", "b@example.com")
	if code != ExitOK {
		t.Fatalf("switch b = %d (%s):\n%s", code, top, stderr)
	}
	if kept := keptLogins(t); len(kept) != 0 {
		t.Errorf("a login that is nobody's here was kept: %d", len(kept))
	}
	if strings.Contains(stderr, "note:") {
		t.Errorf("writing over a login that is nobody's here was reported:\n%s", stderr)
	}
	if got := storedRefreshOf(t, "uuid-a"); got != "refresh:RT-uuid-a" {
		t.Fatalf("a stores %q: a stranger's login was adopted", got)
	}
}

// `ccdad add --activate` with an API key empties Claude Code's login, which is
// a write over it like a switch: the login Claude Code refreshed is adopted
// first.
func TestAddTokenActivateAdoptsTheLoginItEmpties(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	stubEnvironment(t, false, false)
	refreshedMachine(t)
	profileSays(t, "RT-uuid-a-1", "uuid-a")

	if err, _, stderr := runCmd(t, newAddTokenCmd(), "sk-ant-api03-ABCDEFGHIJKLMNOPQRSTUV", "--activate"); err != nil {
		t.Fatalf("Execute() = %v:\n%s", err, stderr)
	}
	if strings.Contains(liveFileNow(t), "claudeAiOauth") {
		t.Fatalf("the login is still in front of the key:\n%s", liveFileNow(t))
	}
	if got := storedRefreshOf(t, "uuid-a"); got != "refresh:RT-uuid-a-1" {
		t.Fatalf("a stores %q, want the login Claude Code refreshed", got)
	}
}

// A login that can be neither named nor kept is the one case a switch
// refuses: writing over it would throw away what may be the only copy of a
// managed account's login.
func TestSwitchRefusesToWriteOverALoginItCanNeitherNameNorKeep(t *testing.T) {
	isolate(t)
	suppressAutoStart(t)
	refreshedMachine(t)
	profileDown(t)
	home := os.Getenv("CCDAD_HOME")
	if err := os.WriteFile(filepath.Join(home, "unnamed-logins"), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, stderr, _ := runRoot(t, "switch", "b@example.com")
	if code == ExitOK {
		t.Fatalf("the switch went ahead with the login neither named nor kept:\n%s", stderr)
	}
	if got := liveFileNow(t); !strings.Contains(got, "RT-uuid-a-1") {
		t.Fatalf("the login was written over:\n%s", got)
	}
}
