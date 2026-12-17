package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
)

// The window never builds its own URL. `ccdad app-url` is the one place that
// knows where the local API listens and how a shell authenticates to it, and
// every desktop shell asks it, so a change to that contract is a change in the
// core alone.

// resolveCcdad names the ccdad binary to ask. The sibling of this executable
// comes first: a package installs the two side by side and they are built
// from the same commit, so the sibling is the one whose app-url contract this
// window was built against. PATH is the fallback for a window installed on its
// own.
func resolveCcdad(exe string, isExecutable func(string) bool, lookPath func(string) (string, error)) (string, error) {
	if exe != "" {
		sibling := filepath.Join(filepath.Dir(exe), "ccdad")
		if isExecutable(sibling) {
			return sibling, nil
		}
	}
	p, err := lookPath("ccdad")
	if err != nil {
		return "", fmt.Errorf("ccdad is neither next to this program nor on PATH: %w", err)
	}
	return p, nil
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// appURLArgs is the argv after the ccdad binary.
func appURLArgs(mini bool) []string {
	if mini {
		return []string{"app-url", "--mini"}
	}
	return []string{"app-url"}
}

// fetchAppURL runs `ccdad app-url` and returns the URL it printed, once
// shellpolicy.CheckAppURL accepts it. ccdad's own stderr is passed through
// untouched, because when there is no URL to give (no daemon, desktop mode
// off) that is where it says why. This program is not ccdad, so unlike the
// Windows window, which lives in ccdad's own process, it cannot call the
// function behind the command.
func fetchAppURL(ctx context.Context, ccdad string, mini bool) (*url.URL, error) {
	cmd := exec.CommandContext(ctx, ccdad, appURLArgs(mini)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", ccdad, strings.Join(appURLArgs(mini), " "), err)
	}
	return shellpolicy.CheckAppURL(string(out))
}
