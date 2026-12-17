package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/desktop"
	"github.com/team-mintc/ccdaddy/internal/desktop/autostart"
)

// `ccdad desktop` answers the one question every desktop surface asks, and
// manages the one thing an installer adds on a desktop: the tray's login
// item. Both installers ask the binary they have just installed rather than
// re-deriving the answer in shell or PowerShell, so the rules, their
// precedence (CCDAD_DESKTOP, then desktop.mode, then detection) and the
// login item's location each have one spelling, here in Go.

// newLoginItem is this machine's login item. A package var so the suite can
// put an in-memory one in its place: the real one on Windows is a value in the
// HKCU Run key of whoever runs the tests.
var newLoginItem = func() (autostart.Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return autostart.NewSystem(os.Getenv, home)
}

func newDesktopCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "desktop",
		Short: "Say whether this is a desktop session, and manage the tray's login item",
		Long: "status reports whether the desktop surfaces may start here, and why: the\n" +
			desktop.EnvVar + " environment variable, then desktop.mode, then detection.\n" +
			"autostart registers `ccdad tray` to start at login on Windows and Linux.\n\n" +
			"Exit codes: status is 0 on, 5 off. autostart with no argument is 0 registered,\n" +
			"5 not; `on` and `off` are 0 done, 3 nothing to do, 4 refused.",
		Args:          usageArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(*cobra.Command, []string) error {
			return UsageError("desktop needs a subcommand: one of status, autostart")
		},
	}
	cmd.AddCommand(newDesktopStatusCmd(), newDesktopAutostartCmd())
	return cmd
}

func newDesktopStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:           "status",
		Short:         "Say whether the desktop surfaces may start here, and why",
		Args:          usageArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			on, reason := desktopVerdict(os.Getenv, desktop.Probe)
			if !on {
				fmt.Fprintf(cmd.OutOrStdout(), "off: %s\n", reason)
				return WithCode(errSilent, ExitProbeNegative)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "on: %s\n", reason)
			return nil
		},
	}
}

func newDesktopAutostartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "autostart [on|off]",
		Short: "Start `ccdad tray` at login, or stop doing so (Windows and Linux)",
		Long: "With no argument, says whether `ccdad tray` starts at login. `on` registers it\n" +
			"for this user (an XDG autostart entry on Linux, an HKCU Run value on Windows)\n" +
			"and is refused when the desktop is off; `off` removes it. On macOS Ccdad.app\n" +
			"registers its own login item.",
		Args:          usageArgs(cobra.MaximumNArgs(1)),
		ValidArgs:     []string{"on", "off"},
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			verb := ""
			if len(args) == 1 {
				verb = args[0]
			}
			return runDesktopAutostart(cmd, verb)
		},
	}
}

// autostartVerbs is what each argument does with the login item. The bare
// query is the empty verb.
var autostartVerbs = map[string]func(cmd *cobra.Command, item autostart.Manager) error{
	"":    autostartQuery,
	"on":  autostartOn,
	"off": autostartOff,
}

// autostartUnsupported is each verb's exit code where there is no login item
// at all: refused for `on`, and for the other two the true answer, since
// nothing is registered and nothing can be.
var autostartUnsupported = map[string]ExitCode{"": ExitProbeNegative, "on": ExitBlocked, "off": ExitNothingToDo}

func runDesktopAutostart(cmd *cobra.Command, verb string) error {
	run, ok := autostartVerbs[verb]
	if !ok {
		return UsageError("autostart takes on or off, not %q", verb)
	}
	if verb == "on" {
		// The same refusal `ccdad tray` makes, made before anything is
		// written: a login item for a tray that will refuse to start is a
		// broken entry in the user's session.
		if on, reason := desktopVerdict(os.Getenv, desktop.Probe); !on {
			fmt.Fprintf(cmd.ErrOrStderr(), "ccdad desktop autostart: not registering, the desktop is off: %s\n", reason)
			return WithCode(errSilent, ExitBlocked)
		}
	}
	item, err := newLoginItem()
	if errors.Is(err, autostart.ErrUnsupported) {
		fmt.Fprintf(cmd.ErrOrStderr(), "ccdad desktop autostart: %v\n", err)
		return WithCode(errSilent, autostartUnsupported[verb])
	}
	if err != nil {
		return fmt.Errorf("finding the login item: %w", err)
	}
	return run(cmd, item)
}

func autostartQuery(cmd *cobra.Command, item autostart.Manager) error {
	on, err := item.Registered()
	if err != nil {
		return fmt.Errorf("reading %s: %w", item.Where(), err)
	}
	if !on {
		fmt.Fprintf(cmd.OutOrStdout(), "not registered: %s\n", item.Where())
		return WithCode(errSilent, ExitProbeNegative)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "registered: %s\n", item.Where())
	return nil
}

func autostartOn(cmd *cobra.Command, item autostart.Manager) error {
	exe, err := executablePath()
	if err != nil {
		return fmt.Errorf("locating the ccdad binary: %w", err)
	}
	changed, err := item.Enable(exe)
	if err != nil {
		return fmt.Errorf("writing %s: %w", item.Where(), err)
	}
	if !changed {
		fmt.Fprintf(cmd.ErrOrStderr(), "ccdad tray already starts at login (%s).\n", item.Where())
		return WithCode(errSilent, ExitNothingToDo)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "ccdad tray will start at login (%s).\n", item.Where())
	return nil
}

func autostartOff(cmd *cobra.Command, item autostart.Manager) error {
	changed, err := item.Disable()
	if err != nil {
		return fmt.Errorf("removing %s: %w", item.Where(), err)
	}
	if !changed {
		fmt.Fprintf(cmd.ErrOrStderr(), "ccdad tray does not start at login; nothing to remove (%s).\n", item.Where())
		return WithCode(errSilent, ExitNothingToDo)
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "ccdad tray will no longer start at login (%s).\n", item.Where())
	return nil
}
