package cli

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	desktopassets "github.com/team-mintc/ccdaddy/assets/desktop"
	"github.com/team-mintc/ccdaddy/internal/browser"
	"github.com/team-mintc/ccdaddy/internal/ccpath"
	"github.com/team-mintc/ccdaddy/internal/config"
	"github.com/team-mintc/ccdaddy/internal/desktop"
	appwindow "github.com/team-mintc/ccdaddy/internal/desktop/window"
)

// miniFlag is the one spelling of the compact layout, on `ccdad app`, on
// `ccdad app-url`, and on the Linux shell `app` hands the request to; Ccdad.app
// gets it as macOpenURL's mode instead.
const miniFlag = "--mini"

// The platform shells `ccdad app` starts outside Windows.
const (
	macAppName       = "Ccdad"
	linuxDesktopName = "ccdad-desktop"
)

// macOpenURL is how `ccdad app` asks Ccdad.app for a screen. A URL reaches
// the app whether it is starting or already running; `open --args` reaches
// only a starting one. The app accepts exactly these two URLs
// (macos/CcdadKit OpenRequest), so the spelling is pinned on both sides.
func macOpenURL(mini bool) string {
	if mini {
		return "ccdad://open?mode=mini"
	}
	return "ccdad://open?mode=full"
}

// appKind is how `ccdad app` opens the window on this machine.
type appKind int

const (
	// appRefuse opens nothing and says why.
	appRefuse appKind = iota
	// appWindow is the native window, in this process (Windows).
	appWindow
	// appOpen runs a launcher that returns once it has asked the app to
	// come forward (macOS `open`).
	appOpen
	// appExec replaces this process with the platform's window (Linux).
	appExec
)

// appLaunch is planApp's answer: what to run, or why not.
type appLaunch struct {
	kind   appKind
	argv   []string
	reason string
}

// planApp decides what `ccdad app` does. It is pure: the desktop verdict and
// the PATH lookup are handed in, so every platform's answer is pinned by a
// table test on every platform.
//
// The headless refusal comes first and holds everywhere: a machine with no
// desktop session gets no window, by the same desktop.Enabled every desktop
// surface asks.
//
// A smoke run (--smoke) checks the window this binary opens itself, which is
// the Windows one; elsewhere the window is another program with checks of
// its own, and --smoke is refused rather than quietly opening a real one.
func planApp(goos string, mini, smoke, desktopOn bool, desktopReason string, lookPath func(string) (string, error)) appLaunch {
	if !desktopOn {
		return appLaunch{kind: appRefuse, reason: "ccdad app needs a desktop session: desktop " + desktopReason}
	}
	if smoke && goos != "windows" {
		return appLaunch{kind: appRefuse, reason: "ccdad app --" + smokeFlag + " checks the Windows window; on Linux run " +
			linuxDesktopName + " --" + smokeFlag + ", and Ccdad.app on macOS is checked by its own tests"}
	}
	switch goos {
	case "windows":
		return appLaunch{kind: appWindow}
	case "darwin":
		// -a names the app, so no other handler of the scheme can answer.
		return appLaunch{kind: appOpen, argv: []string{"open", "-a", macAppName, macOpenURL(mini)}}
	case "linux":
		path, err := lookPath(linuxDesktopName)
		if err != nil {
			return appLaunch{kind: appRefuse, reason: linuxDesktopName + " is not installed: on Linux the app window is a " +
				"separate program, because it links WebKitGTK and ccdad itself links nothing. Install the " +
				linuxDesktopName + " package for this release, beside ccdad or on PATH"}
		}
		argv := []string{path}
		if mini {
			argv = append(argv, miniFlag)
		}
		return appLaunch{kind: appExec, argv: argv}
	}
	return appLaunch{kind: appRefuse, reason: "ccdad app has no window on " + goos}
}

// besideThenPath finds a companion program in the directory this ccdad runs
// from before it asks PATH. install.sh puts ccdad-desktop beside ccdad, and a
// tray started at login runs with the session's PATH, which holds
// ~/.local/bin only when a login profile put it there; the program next to
// the binary that is running is the one that release installed.
func besideThenPath(exe func() (string, error), lookPath func(string) (string, error)) func(string) (string, error) {
	return func(name string) (string, error) {
		if self, err := exe(); err == nil {
			candidate := filepath.Join(filepath.Dir(self), name)
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				return candidate, nil
			}
		}
		return lookPath(name)
	}
}

func newAppCmd() *cobra.Command {
	var mini bool
	var smoke, smokeServe string
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Open the desktop app window",
		Long: "Open the dashboard in a desktop window: a native window on Windows, Ccdad.app on macOS,\n" +
			"and " + linuxDesktopName + " on Linux. --mini opens the small always-on-top window instead.\n" +
			"A machine without a desktop session is refused; see desktop.mode.",
		Args:          usageArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed(smokeServeFlag) {
				if cmd.Flags().Changed(smokeFlag) {
					return UsageError("--%s and --%s are two different runs; give one", smokeFlag, smokeServeFlag)
				}
				kind, err := parseSmokeCase(smokeServe)
				if err != nil {
					return err
				}
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
				defer stop()
				return serveAppSmoke(ctx, cmd.OutOrStdout(), kind, mini)
			}
			// Changed, not a non-empty value: --smoke= is a smoke run with no
			// case, refused, never a real launch that CI cannot dismiss.
			var kind smokeCase
			if cmd.Flags().Changed(smokeFlag) {
				var err error
				if kind, err = parseSmokeCase(smoke); err != nil {
					return err
				}
			}
			on, reason := appDesktopVerdict()
			return runApp(cmd, planApp(runtime.GOOS, mini, kind != "", on, reason, besideThenPath(executablePath, exec.LookPath)), mini, kind)
		},
	}
	cmd.Flags().BoolVar(&mini, strings.TrimPrefix(miniFlag, "--"), false, "open the small always-on-top window")
	cmd.Flags().StringVar(&smoke, smokeFlag, "", "open the window on a stub page, report whether it loaded, and exit (Windows, for CI); =moved, =fragment or =errorpage runs a reopen case")
	cmd.Flags().Lookup(smokeFlag).NoOptDefVal = string(smokePage)
	_ = cmd.Flags().MarkHidden(smokeFlag)
	cmd.Flags().StringVar(&smokeServe, smokeServeFlag, "", "serve a smoke case's stub daemon, print where it hands out URLs, and serve until stopped (for the Linux window's smoke)")
	cmd.Flags().Lookup(smokeServeFlag).NoOptDefVal = string(smokePage)
	_ = cmd.Flags().MarkHidden(smokeServeFlag)
	return cmd
}

// appDesktopVerdict is desktop.Enabled for this process. An unreadable config
// reads as the defaults, as doctor reads it: the user asked for a window by
// name, and detection still guards a headless machine.
func appDesktopVerdict() (bool, string) {
	cfg, err := config.Load()
	if err != nil {
		cfg = config.Defaults()
	}
	return desktop.Enabled(cfg.DesktopMode, os.Getenv, desktop.Probe)
}

// runApp carries out plan. smoke is the smoke case, empty for a real launch.
func runApp(cmd *cobra.Command, plan appLaunch, mini bool, smoke smokeCase) error {
	switch plan.kind {
	case appWindow:
		if smoke != "" {
			return runAppSmoke(cmd, smoke, mini, appwindow.Run)
		}
		return runAppWindow(cmd, mini)
	case appOpen:
		var stderr bytes.Buffer
		c := exec.CommandContext(cmd.Context(), plan.argv[0], plan.argv[1:]...)
		c.Stderr = &stderr
		if err := c.Run(); err != nil {
			return WithCode(fmt.Errorf("%s.app could not be opened (%s): it is the macOS desktop app, "+
				"installed separately from this binary", macAppName, cmp.Or(strings.TrimSpace(stderr.String()), err.Error())), ExitBlocked)
		}
		return nil
	case appExec:
		return execReplace(plan.argv)
	}
	return WithCode(errors.New(plan.reason), ExitBlocked)
}

func runAppWindow(cmd *cobra.Command, mini bool) error {
	dir, err := ccpath.StoreHome()
	if err != nil {
		return err
	}
	err = appwindow.Run(appwindow.Options{
		// The window lives in this process, so it asks the function `ccdad
		// app-url` prints from rather than running that command; the shells
		// that are programs of their own run it.
		URL:          func() (string, error) { return screenURL(cmd.Context(), mini) },
		Mini:         mini,
		StateDir:     dir,
		Icon:         desktopassets.AppICO,
		OpenExternal: browser.Open,
	})
	if errors.Is(err, appwindow.ErrNoRuntime) {
		return WithCode(err, ExitBlocked)
	}
	return err
}
