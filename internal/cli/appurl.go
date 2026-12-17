package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/desktop"
	"github.com/team-mintc/ccdaddy/internal/localapi"
)

// newAppURLCmd is the one way a desktop shell finds the screen. The macOS app,
// the Windows and Linux windows and anything after them run this and open
// what it prints; none of them reads api.json or builds the URL itself.
//
// The URL carries the bearer token in its FRAGMENT (#t=...), which a web view
// never sends to a server: the page trades it for a session cookie and then
// removes it from the address. So the printed line is a credential, as the
// token in api.json is, and it goes to stdout for the shell that asked and to
// nothing else.
func newAppURLCmd() *cobra.Command {
	var mini bool
	cmd := &cobra.Command{
		Use:   "app-url",
		Short: "Print the URL of the desktop screen (5 if the local API is not running)",
		Long: "app-url prints the address desktop shells open to show ccdad's screen:\n" +
			"the daemon's local API on 127.0.0.1, with this session's token in the\n" +
			"fragment. It checks first that the daemon which published the address\n" +
			"is the one answering there.\n\n" +
			"It exits 5 when there is no local API to point at: the daemon is not\n" +
			"running, or it was not started in a desktop session (see desktop.mode\n" +
			"and `ccdad doctor`).",
		Args:          usageArgs(cobra.NoArgs),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, err := screenURL(cmd.Context(), mini)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), url)
			return nil
		},
	}
	cmd.Flags().BoolVar(&mini, "mini", false, "the compact layout, for a menu-bar popover or a widget-sized window")
	return cmd
}

// screenURL is the screen's address, after proving the recorded daemon answers.
func screenURL(ctx context.Context, mini bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	d, ok, err := localapi.ReadDiscovery()
	if err != nil {
		return "", fmt.Errorf("cannot tell whether the local API is running: %w", err)
	}
	if !ok {
		return "", WithCode(fmt.Errorf("the local API is not running: no daemon has published %s. "+
			"The daemon starts it only when it was itself started in a desktop session "+
			"(desktop.mode, %s); 'ccdad doctor' says which", localapi.FileName, desktop.EnvVar), ExitProbeNegative)
	}
	if _, err := probeLocalAPI(ctx, d); err != nil {
		return "", WithCode(fmt.Errorf("the local API is not running: %s is left over from a daemon that stopped (%v). "+
			"Start the daemon again with 'ccdad daemon start'", localapi.FileName, err), ExitProbeNegative)
	}
	layout := "full"
	if mini {
		layout = "mini"
	}
	return d.BaseURL() + "/app/?mode=" + layout + "#t=" + d.Token, nil
}
