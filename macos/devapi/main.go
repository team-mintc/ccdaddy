// Command devapi serves the real local API from a throwaway store, with a
// made-up status document, so Ccdad.app (or any desktop shell) can be run
// and looked at without a daemon and without the user's own store.
//
//	go run ./macos/devapi -store "$(mktemp -d)"
//
// Run it from the repository root: the screen it serves beside the made-up
// status document is the embedded screen's own fixture,
// internal/webui/testdata/view.json, which is a real view.Screen output.
//
// It writes <store>/api.json exactly as a daemon would and removes it on
// exit. Point a debug build of the app (macos/build.sh --debug) at that file:
//
//	dist/Ccdad.app/Contents/MacOS/CcdadMenuBar --api-json <store>/api.json --show-popover
//
// With -switch-every the live account alternates between the first two
// accounts, so the menu-bar icon's switching state can be seen too. The
// popover's screen does not follow: it is the fixture's.
//
// It refuses the default store (~/.ccdad, or $CCDAD_HOME when set) and any
// store that already holds an api.json, so it cannot stand in for, or take
// the discovery file from under, a real daemon.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/team-mintc/ccdaddy/internal/ccpath"
	"github.com/team-mintc/ccdaddy/internal/localapi"
)

func main() {
	store := flag.String("store", "", "directory to use as the ccdad store (required; created if missing)")
	switchEvery := flag.Duration("switch-every", 0, "move the live account this often (0 never)")
	screenFile := flag.String("screen", filepath.Join("internal", "webui", "testdata", "view.json"), "a /v1/view document whose screen to serve")
	flag.Parse()
	if *store == "" {
		fmt.Fprintln(os.Stderr, "devapi: -store is required, and must not be your real store")
		os.Exit(2)
	}
	abs, err := filepath.Abs(*store)
	if err != nil {
		fail(err)
	}
	if real, err := ccpath.StoreHome(); err == nil && sameDir(real, abs) {
		fail(fmt.Errorf("%s is the real store; give a throwaway directory", abs))
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		fail(err)
	}
	if _, err := os.Stat(filepath.Join(abs, localapi.FileName)); err == nil {
		fail(fmt.Errorf("%s already holds %s; a daemon may be serving from it", abs, localapi.FileName))
	}
	if err := os.Setenv("CCDAD_HOME", abs); err != nil {
		fail(err)
	}

	screen, err := readScreen(*screenFile)
	if err != nil {
		fail(err)
	}

	var live atomic.Int32
	srv, err := localapi.Start(localapi.Config{
		View: func(context.Context) (localapi.View, error) {
			b, err := json.Marshal(document(time.Now(), int(live.Load())))
			return localapi.View{Status: b, Screen: screen, Notices: []string{}}, err
		},
		Logf: func(format string, a ...any) { fmt.Fprintf(os.Stderr, "devapi: "+format+"\n", a...) },
	})
	if err != nil {
		fail(err)
	}
	fmt.Printf("%s\n", filepath.Join(abs, localapi.FileName))
	fmt.Fprintf(os.Stderr, "devapi: serving on 127.0.0.1:%d, pid %d\n", srv.Port(), os.Getpid())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *switchEvery > 0 {
		go func() {
			t := time.NewTicker(*switchEvery)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					live.Store((live.Load() + 1) % 2)
				}
			}
		}()
	}
	if err := srv.Serve(ctx); err != nil {
		fail(err)
	}
}

// sameDir reports whether two paths name one directory. os.SameFile sees
// through links and through a case-insensitive volume's spellings.
func sameDir(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(fa, fb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// readScreen takes the screen out of a /v1/view document.
func readScreen(path string) (json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the screen fixture (run from the repository root, or pass -screen): %w", err)
	}
	var doc struct {
		Screen json.RawMessage `json:"screen"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Screen) == 0 {
		return nil, fmt.Errorf("%s has no screen", path)
	}
	return doc.Screen, nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "devapi:", err)
	os.Exit(1)
}

// document is a status document in the shape `ccdad status --json` prints,
// with three made-up accounts. live picks which of the first two is live.
func document(now time.Time, live int) map[string]any {
	uuids := []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"}
	window := func(pct float64, reset time.Duration) map[string]any {
		return map[string]any{"utilizationPct": pct, "resetsAt": now.Add(reset).UTC().Truncate(time.Second)}
	}
	usage := func(binding string, headroom, slack float64, windows map[string]any) map[string]any {
		return map[string]any{
			"fetchedAt":       now.Add(-40 * time.Second).UTC(),
			"ageSeconds":      40,
			"headroomPct":     headroom,
			"slack":           slack,
			"windowThreshold": 100 - headroom + slack,
			"bindingWindow":   binding,
			"windows":         windows,
		}
	}
	accounts := []map[string]any{
		{
			"uuid": uuids[0], "idx": 1, "ref": "1", "email": "first@example.com", "alias": "personal",
			"kind": "subscription", "provider": "claude",
			"usage": usage("five_hour", 36, 28, map[string]any{
				"five_hour": window(64, 2*time.Hour+10*time.Minute),
				"seven_day": window(41, 3*24*time.Hour),
			}),
		},
		{
			"uuid": uuids[1], "idx": 2, "ref": "2", "email": "second@example.com", "alias": "work",
			"kind": "subscription", "provider": "claude",
			"usage": usage("seven_day", 72, 64, map[string]any{
				"five_hour": window(12, 4*time.Hour),
				"seven_day": window(28, 5*24*time.Hour),
			}),
		},
		{
			"uuid": uuids[2], "idx": 3, "ref": "3", "email": "third@example.com",
			"kind": "subscription", "provider": "claude",
			"usage": usage("seven_day", 9, -3, map[string]any{
				"five_hour": window(40, 1*time.Hour),
				"seven_day": window(91, 26*time.Hour),
			}),
		},
	}
	for i, a := range accounts {
		a["active"] = i == live
		state := "candidate"
		if i == live {
			state = "active"
		} else if i == 2 {
			state = "exhausted"
		}
		a["engine"] = map[string]any{"state": state, "lastPollAt": now.Add(-40 * time.Second).UTC(), "nextPollAt": now.Add(80 * time.Second).UTC()}
	}
	return map[string]any{
		"schemaVersion": 1,
		"daemon": map[string]any{
			"state": "running", "pid": os.Getpid(), "schemaVersion": 1,
			"generatedAt": now.UTC(), "startedAt": now.Add(-3 * time.Hour).UTC(),
		},
		"accounts":   accounts,
		"activeUuid": uuids[live],
		"strategy":   "hover",
		"mode":       "headroom",
		"hover":      true,
	}
}
