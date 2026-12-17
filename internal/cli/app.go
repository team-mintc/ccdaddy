package cli

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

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
func planApp(goos string, mini, desktopOn bool, desktopReason string, lookPath func(string) (string, error)) appLaunch {
	if !desktopOn {
		return appLaunch{kind: appRefuse, reason: "ccdad app needs a desktop session: desktop " + desktopReason}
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
				linuxDesktopName + " package for this release and put it on PATH"}
		}
		argv := []string{path}
		if mini {
			argv = append(argv, miniFlag)
		}
		return appLaunch{kind: appExec, argv: argv}
	}
	return appLaunch{kind: appRefuse, reason: "ccdad app has no window on " + goos}
}

func newAppCmd() *cobra.Command {
	var mini bool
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
			on, reason := appDesktopVerdict()
			return runApp(cmd, planApp(runtime.GOOS, mini, on, reason, exec.LookPath), mini)
		},
	}
	cmd.Flags().BoolVar(&mini, strings.TrimPrefix(miniFlag, "--"), false, "open the small always-on-top window")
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

func runApp(cmd *cobra.Command, plan appLaunch, mini bool) error {
	switch plan.kind {
	case appWindow:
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
		URL:          func() (string, error) { return appURL(cmd, mini) },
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

// appURL is the address the window loads, from `ccdad app-url`, the one
// entry every shell uses. It runs this same executable rather than a
// function so that the Windows window and the shells on the other platforms
// read the address through exactly the same door.
func appURL(cmd *cobra.Command, mini bool) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	args := []string{"app-url"}
	if mini {
		args = append(args, miniFlag)
	}
	var stderr bytes.Buffer
	c := exec.CommandContext(cmd.Context(), self, args...)
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("ccdad app-url failed: %s", cmp.Or(strings.TrimSpace(stderr.String()), err.Error()))
	}
	return strings.TrimSpace(string(out)), nil
}
