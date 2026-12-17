// Command ccdad-desktop shows ccdad's app screen in a native WebKitGTK window
// on a Linux desktop.
//
// It is a module of its own so that the core ccdad binary never links GTK or
// WebKit: the root module builds with CGO_ENABLED=0 for every release target,
// and nothing under this directory is part of that build. This program owns
// no state about accounts; it asks `ccdad app-url` for a URL and shows it, and
// asks again when the page says its session is over. What it decides the way
// every desktop shell does (which URL, which navigation, which size and
// place, when to reopen) is internal/desktop/shellpolicy's.
//
//	ccdad-desktop            the full window
//	ccdad-desktop --mini     a small undecorated window kept above the others
//	ccdad-desktop --smoke    load the page, report whether it loaded, and exit
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"time"

	"github.com/team-mintc/ccdaddy/internal/buildinfo"
	"github.com/team-mintc/ccdaddy/internal/ccpath"
	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
)

const (
	// smokeTimeout bounds a --smoke run. A page that never fires its load
	// event is a failure, not a hang.
	smokeTimeout = 30 * time.Second

	// fetchTimeout bounds one `ccdad app-url`.
	fetchTimeout = 15 * time.Second
)

// windowSpec is everything the native window needs, decided before GTK starts.
type windowSpec struct {
	URL    *url.URL
	Mini   bool
	Smoke  bool
	Width  int
	Height int
	// Backend, when set, is the only GDK backend this process may use.
	Backend string
	// Fetch asks `ccdad app-url` for a fresh URL, when the page asks to be
	// reopened. The window calls it off the GTK thread.
	Fetch func() (*url.URL, error)
}

// windowResult is what the native window reports back once its loop ends:
// the outcome of a --smoke run.
type windowResult struct {
	Loaded  bool
	Title   string
	LoadErr string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ccdad-desktop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mini := fs.Bool("mini", false, "show the compact window, undecorated and kept above")
	smoke := fs.Bool("smoke", false, "load the page, print whether it loaded, and exit")
	version := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "ccdad-desktop: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *version {
		fmt.Fprintln(stdout, "ccdad-desktop", buildinfo.String())
		return 0
	}

	exe, _ := os.Executable()
	ccdad, err := resolveCcdad(exe, isExecutableFile, exec.LookPath)
	if err != nil {
		fmt.Fprintln(stderr, "ccdad-desktop:", err)
		return 1
	}
	fetch := func() (*url.URL, error) {
		ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
		defer cancel()
		return fetchAppURL(ctx, ccdad, *mini)
	}
	u, err := fetch()
	if err != nil {
		fmt.Fprintln(stderr, "ccdad-desktop:", err)
		return 1
	}

	// The position lives where the Windows window keeps it, in the store;
	// a --smoke run neither reads nor writes it.
	var stateDir string
	if !*smoke {
		stateDir = positionStore(stderr)
	}

	w, h := shellpolicy.Size(*mini)
	spec := windowSpec{URL: u, Mini: *mini, Smoke: *smoke, Width: w, Height: h, Fetch: fetch}
	// Not GDK_BACKEND in the environment: that would also reach the browser
	// this window launches for an outside link.
	spec.Backend, _ = miniBackend(*mini, os.Getenv)

	res, err := runWindow(spec, func(work []shellpolicy.Rect) *shellpolicy.Position {
		if stateDir == "" {
			return nil
		}
		p, ok := shellpolicy.LoadPosition(stateDir, *mini)
		if !ok || !shellpolicy.Restorable(p, w, h, work) {
			return nil
		}
		return &p
	}, func(p shellpolicy.Position) {
		if stateDir == "" {
			return
		}
		if err := shellpolicy.SavePosition(stateDir, *mini, p); err != nil {
			fmt.Fprintln(stderr, "ccdad-desktop: could not remember the window position:", err)
		}
	})
	if err != nil {
		fmt.Fprintln(stderr, "ccdad-desktop:", err)
		return 1
	}
	if *smoke {
		return reportSmoke(res, stdout, stderr)
	}
	return 0
}

// positionStore is the store directory the window's position is kept in,
// after moving in the position an older ccdad-desktop kept under
// $XDG_STATE_HOME. With no store there is no position, and the window opens
// where the desktop puts it.
func positionStore(stderr io.Writer) string {
	dir, err := ccpath.StoreHome()
	if err != nil {
		return ""
	}
	home, _ := os.UserHomeDir()
	if err := shellpolicy.MigrateLegacyMini(dir, shellpolicy.LegacyMiniPath(os.Getenv, home)); err != nil {
		fmt.Fprintln(stderr, "ccdad-desktop: could not move the remembered mini window position into the store:", err)
	}
	return dir
}

// reportSmoke prints the outcome of a --smoke run. The URL is never printed:
// it carries a session token.
func reportSmoke(res windowResult, stdout, stderr io.Writer) int {
	if !res.Loaded {
		msg := res.LoadErr
		if msg == "" {
			msg = "the page did not finish loading"
		}
		fmt.Fprintln(stderr, "ccdad-desktop: smoke: FAIL:", msg)
		return 1
	}
	fmt.Fprintf(stdout, "ccdad-desktop: smoke: ok: loaded %q\n", res.Title)
	return 0
}
