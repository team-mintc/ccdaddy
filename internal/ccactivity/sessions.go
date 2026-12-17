package ccactivity

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ErrSessionsUnknown is a process table that could not be read, or a platform
// this does not read it on. A caller deciding whether a session may still hold
// a login must read it as one that may.
var ErrSessionsUnknown = errors.New("which Claude Code sessions are running cannot be told here")

// listProcesses is the process table as `ps -A -o etime= -o args=` prints it,
// as a var so a test can describe a machine's sessions without one.
var listProcesses = func() ([]byte, error) {
	if runtime.GOOS == "windows" {
		return nil, ErrSessionsUnknown
	}
	// -A is every process on both macOS and Linux (macOS reads -e as "show
	// the environment"); etime is elapsed time, which needs no locale to
	// parse, unlike lstart.
	return exec.Command("ps", "-A", "-o", "etime=", "-o", "args=").Output()
}

// StartedBefore reports whether a Claude Code process that started before t
// is still running, as of now.
//
// It is what tells whether a Claude Code that was running when a login was
// kept may still be where that login's grant is spent. Not through its
// memory: a session reads the store again at its refresh window and on a
// 401, and acts on what it holds then (tokens.Source.AccessToken has the
// measurement). Through what ccdad cannot read from here: the stores of a
// Claude Code home other than the one this process reads, which may still
// hold the login if the switch that kept it wrote over a different home or
// failed before writing; and a refresh that session already made, whose
// result was named before the login was kept, so nothing marked the kept
// one as carried on (liveowner.carryKept). A process that started after t
// made no refresh before the keep; one in another home could still read a
// login left there, which this does not see.
//
// A process is Claude Code's when its command line names claude in lower
// case: the native launcher's versions/ path, the npm package's
// @anthropic-ai/claude-code, a bare `claude`. That reads a few unrelated
// processes as sessions too -- a path under ~/.claude in an argument -- and
// that is the direction to be wrong in: a session read as running only delays
// what waits for it.
func StartedBefore(t, now time.Time) (bool, error) {
	out, err := listProcesses()
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrSessionsUnknown, err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		etime, args, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.Contains(args, "claude") {
			continue
		}
		elapsed, err := parseElapsed(etime)
		if err != nil {
			// A line this cannot read may be a session: it cannot be ruled
			// out.
			return false, fmt.Errorf("%w: %v", ErrSessionsUnknown, err)
		}
		if now.Add(-elapsed).Before(t) {
			return true, nil
		}
	}
	return false, nil
}

// parseElapsed reads ps's etime, [[dd-]hh:]mm:ss.
func parseElapsed(s string) (time.Duration, error) {
	var days int
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, fmt.Errorf("elapsed time %q", s)
		}
		days, s = n, rest
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, fmt.Errorf("elapsed time %q", s)
	}
	total := time.Duration(days) * 24 * time.Hour
	unit := []time.Duration{time.Second, time.Minute, time.Hour}
	for i := range parts {
		n, err := strconv.Atoi(parts[len(parts)-1-i])
		if err != nil || n < 0 {
			return 0, fmt.Errorf("elapsed time %q", s)
		}
		total += time.Duration(n) * unit[i]
	}
	return total, nil
}

// SetProcessesForTest replaces the process table StartedBefore reads, until
// restore.
func SetProcessesForTest(f func() ([]byte, error)) (restore func()) {
	saved := listProcesses
	listProcesses = f
	return func() { listProcesses = saved }
}
