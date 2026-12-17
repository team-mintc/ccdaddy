package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/team-mintc/ccdaddy/internal/config"
	"github.com/team-mintc/ccdaddy/internal/daemon"
	"github.com/team-mintc/ccdaddy/internal/desktop"
	"github.com/team-mintc/ccdaddy/internal/localapi"
)

// daemonOptions is what the hidden daemon entrypoint runs: the engine, plus the
// local API hook. The hook is composed HERE, in the package that owns the
// status document, because /v1/view serves that document and package daemon
// may not import this one.
func daemonOptions() daemon.Options {
	o := daemon.EngineOptions()
	o.StartLocalAPI = localAPIStarter(os.Getenv, desktop.Probe)
	return o
}

// localAPIStarter is the daemon's StartLocalAPI hook. The desktop decision is
// made once, when the daemon starts, from the same desktop.Enabled every
// desktop surface asks; a change to desktop.mode takes effect on the next
// daemon. Off -- the headless case -- binds nothing and writes nothing.
//
// The decision is the DAEMON's process's, and a daemon started from an SSH
// session therefore runs without the API even when somebody is sitting at the
// machine. That is the detection's own rule, not a second one: the session the
// daemon inherited is not a desktop.
func localAPIStarter(getenv func(string) string, probe func() desktop.Input) func(func(string, ...any)) (daemon.LocalAPI, error) {
	return func(logf func(string, ...any)) (daemon.LocalAPI, error) {
		on, reason := desktopVerdict(getenv, probe)
		if !on {
			logf("the local API is off: desktop %s", reason)
			return nil, nil
		}
		logf("the desktop is on: %s", reason)
		srv, err := localapi.Start(localapi.Config{View: viewDocument, Logf: logf})
		if err != nil {
			return nil, err
		}
		return srv, nil
	}
}

// desktopVerdict is the desktop decision a desktop process of this binary
// makes about its own session: the daemon before it opens the local API, and
// `ccdad tray` before it puts an icon up. Both ask it here, so the two cannot
// read the same machine two ways.
//
// An unreadable config file fails CLOSED, unlike the dashboard's fall-back to
// defaults: a file that says desktop.mode = off and cannot be parsed for some
// other key must not open a port or draw an icon. The environment variable
// still outranks it, as it outranks the file, and the reason names the file's
// error either way.
func desktopVerdict(getenv func(string) string, probe func() desktop.Input) (bool, string) {
	cfg, cerr := config.Load()
	if cerr != nil {
		on, reason := desktop.Enabled(string(desktop.ModeOff), getenv, probe)
		return on, fmt.Sprintf("%s (the config file cannot be read: %v)", reason, cerr)
	}
	return desktop.Enabled(cfg.DesktopMode, getenv, probe)
}

// viewDocument is what /v1/view serves: the document `ccdad status --json`
// prints, the dashboard screen, and the notices that command writes beside
// them. All three come from loadSnapshot -- the read the terminal dashboard's
// Load makes and the MCP status tool runs -- the document from
// writeStatusJSON, runStatus's --json branch, and the screen from
// view.Snapshot.Screen, which words every cell with the functions the terminal
// dashboard draws them with. So there is one computation of the dashboard
// model, and the API is one more reader of it, not a second author.
//
// The notices are Snapshot.Notices, the copy the full-screen dashboard draws,
// and not the stderr stream: some of them (a stored login held back) are said
// nowhere else, and a desktop surface needs them as much as the terminal does.
//
// refresh is false, always: the API never spends a request against the usage
// endpoint; only the daemon's own poller does.
func viewDocument(ctx context.Context) (localapi.View, error) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	snap, probeErr, err := loadSnapshot(cmd, timeNow(), false)
	if err != nil {
		return localapi.View{}, err
	}
	if err := writeStatusJSON(cmd, snap, probeErr); err != nil {
		return localapi.View{}, err
	}
	screen, err := json.Marshal(snap.Screen())
	if err != nil {
		return localapi.View{}, err
	}
	notices := make([]string, 0, len(snap.Notices))
	for _, n := range snap.Notices {
		notices = append(notices, strings.TrimRight(n, "\n"))
	}
	return localapi.View{Status: out.Bytes(), Screen: screen, Notices: notices,
		Incomplete: snap.LiveUnreadable != nil}, nil
}

// probeLocalAPI is localapi.Probe, as a seam for the doctor row.
var probeLocalAPI = localapi.Probe

// checkLocalAPI is doctor's one line about the local API. It is never warn or
// fail, for checkDesktop's reason: a machine without the API is ordinary.
//
// A present api.json is not taken at its word. Its pid is never liveness
// evidence, so the row asks the recorded port with the recorded token, the way
// every client must, and reports listening only on an answer.
//
// desktopOn and desktopReason are this process's desktop verdict, the one the
// desktop row prints. It is the reason given for an absent file only when it
// says off; the daemon made its own decision in its own session.
func checkLocalAPI(desktopOn bool, desktopReason string) check {
	const name = "local-api"
	d, ok, err := localapi.ReadDiscovery()
	if err != nil {
		return check{name, levelSkipped, fmt.Sprintf("%s cannot be read: %v", localapi.FileName, err)}
	}
	if !ok {
		if !desktopOn {
			return check{name, levelSkipped, "off: desktop " + desktopReason}
		}
		return check{name, levelSkipped, "not listening: no running daemon has published " + localapi.FileName +
			"; the daemon starts the local API only when it was itself started in a desktop session"}
	}
	if _, perr := probeLocalAPI(context.Background(), d); perr != nil {
		return check{name, levelSkipped, fmt.Sprintf("not listening: %s is stale (%v); "+
			"a daemon that stopped without shutting down leaves it, and the next one replaces it", localapi.FileName, perr)}
	}
	return check{name, levelOK, fmt.Sprintf("listening on 127.0.0.1:%d (daemon pid %d)", d.Port, d.PID)}
}
