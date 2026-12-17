package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	desktopassets "github.com/team-mintc/ccdaddy/assets/desktop"
	"github.com/team-mintc/ccdaddy/internal/desktop"
	"github.com/team-mintc/ccdaddy/internal/desktop/tray"
	"github.com/team-mintc/ccdaddy/internal/localapi/client"
)

// trayEnv is everything `ccdad tray` reaches outside itself, so a test can
// stand in for the session, the tray host and the window launcher.
type trayEnv struct {
	getenv     func(string) string
	probe      func() desktop.Input
	icons      fs.FS
	newBackend func(fs.FS) (tray.Backend, error)
	open       func(mini bool) error
	watch      func(context.Context) <-chan client.Update
	// detach lets go of a console the tray was given only because it is a
	// console program. See detachLaunchConsole.
	detach func()
}

func defaultTrayEnv() trayEnv {
	return trayEnv{
		getenv:     os.Getenv,
		probe:      desktop.Probe,
		icons:      desktopassets.Tray,
		newBackend: tray.NewBackend,
		open:       openAppWindow,
		watch: func(ctx context.Context) <-chan client.Update {
			return client.Watch(ctx, client.WatchOptions{})
		},
		detach: detachLaunchConsole,
	}
}

func newTrayCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "tray",
		Short: "Show ccdad in the notification area (Windows and Linux desktops)",
		Long: `Show ccdad in the notification area: an icon that follows the fleet's
state, a tooltip naming the live account, and a menu with one row per account
and the actions that open the dashboard.

The tray is a reader of the daemon's local API, which a daemon started in a
desktop session serves. It runs until "Quit tray" is picked. It refuses to
start when the desktop is off (see desktop.mode). On macOS the menu bar is
provided by Ccdad.app instead.`,
		Args:          usageArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runTray(ctx, cmd, defaultTrayEnv())
		},
	}
}

// runTray decides whether a tray may start, puts it up, and runs it.
func runTray(ctx context.Context, cmd *cobra.Command, env trayEnv) error {
	stderr := cmd.ErrOrStderr()
	on, reason := desktopVerdict(env.getenv, env.probe)
	if !on {
		fmt.Fprintf(stderr, "ccdad tray: not starting, the desktop is off: %s\n", reason)
		return WithCode(errSilent, ExitBlocked)
	}
	backend, err := env.newBackend(env.icons)
	switch {
	case errors.Is(err, tray.ErrNoHost):
		// Stock GNOME: a session bus, a display, and nothing that draws
		// StatusNotifierItems. Opening the window once is the most a tray
		// can do there; exiting non-zero would make a login item look broken
		// on every logon for a choice the desktop made.
		fmt.Fprintln(stderr, "ccdad tray: this desktop shows no tray icons (on GNOME, the AppIndicator extension adds them); opening the ccdad window instead.")
		if err := env.open(false); err != nil {
			return fmt.Errorf("opening the ccdad window: %w", err)
		}
		return nil
	case errors.Is(err, tray.ErrUnsupported):
		fmt.Fprintf(stderr, "ccdad tray: %v\n", err)
		return WithCode(errSilent, ExitBlocked)
	case err != nil:
		return fmt.Errorf("starting the tray: %w", err)
	}
	// Only once the icon is up: every refusal above is still printed to
	// whatever console there is.
	env.detach()
	return tray.Run(ctx, tray.Options{
		Backend: backend,
		Updates: env.watch(ctx),
		Open:    env.open,
		Logf: func(format string, a ...any) {
			fmt.Fprintf(stderr, format+"\n", a...)
		},
	})
}

// ownsConsoleAlone reports that the calling process is the only one attached
// to its console, from GetConsoleProcessList's count. Zero is no console, or
// an answer the call could not give, and neither is one to let go of.
func ownsConsoleAlone(attached uint32) bool { return attached == 1 }

// appWindowArgs is the command line that opens the dashboard window.
func appWindowArgs(mini bool) []string {
	if mini {
		return []string{"app", "--mini"}
	}
	return []string{"app"}
}

// appEarlyExit is how long openAppWindow watches the window process for an
// immediate failure. `ccdad app` that cannot open anything (no window backend,
// an unknown command on an older binary) refuses within milliseconds; one
// still running after this has opened, or is opening, its window.
const appEarlyExit = 3 * time.Second

// openAppWindow runs `ccdad app` from this same binary and reports a failure
// that shows up at once, with the child's own words. The window is its own
// process: it outlives a tray that quits, and a window that fails does not
// take the tray with it. A child still running after appEarlyExit is left to
// run and reaped in the background, so it never lingers as a zombie under a
// long-running tray.
func openAppWindow(mini bool) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating the ccdad binary: %w", err)
	}
	c := exec.Command(exe, appWindowArgs(mini)...)
	c.SysProcAttr = appWindowAttrs()
	if err := startWatchingEarlyExit(c, appEarlyExit); err != nil {
		return fmt.Errorf("`ccdad %s` failed: %w", strings.Join(appWindowArgs(mini), " "), err)
	}
	return nil
}

// startWatchingEarlyExit starts c and waits up to early for it to fail. A
// failure carries what c wrote to stderr; a c still running, or one that
// exited 0, is success.
func startWatchingEarlyExit(c *exec.Cmd, early time.Duration) error {
	var stderr limitedBuffer
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()
	select {
	case err := <-exited:
		if err == nil {
			return nil
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return errors.New(msg)
		}
		return err
	case <-time.After(early):
		return nil
	}
}

// limitedBuffer keeps the first few KiB a child writes to stderr: enough for
// its refusal, and bounded for a window process that keeps logging for hours.
type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

const limitedBufferMax = 4 << 10

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := limitedBufferMax - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
