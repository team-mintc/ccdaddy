package ccactivity

import (
	"errors"
	"testing"
	"time"
)

// A Claude Code process that started before the moment asked about is one
// that may have read what was live then; one started after never did. Only a
// command line naming claude counts, and a table that cannot be read, or a
// line that cannot be, is a session that cannot be ruled out.
func TestStartedBeforeReadsTheProcessTable(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	keptAt := now.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name  string
		table string
		err   error
		want  bool
		fails bool
	}{
		{"a native session older than the keep", "  03:00:00 /Users/u/.local/share/claude/versions/2.1.348 --resume\n", nil, true, false},
		{"an npm session days old", "1-00:00:01 node /usr/lib/node_modules/@anthropic-ai/claude-code/cli.js\n", nil, true, false},
		{"a session started after the keep", "    59:59 claude\n", nil, false, false},
		{"no Claude Code at all", "  10:00:00 /usr/sbin/sshd -D\n 05:00:00 /Applications/Claude.app/Contents/MacOS/Claude\n", nil, false, false},
		{"an unreadable line", "  ab:cd claude\n", nil, false, true},
		{"an unreadable table", "", errors.New("no ps"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer SetProcessesForTest(func() ([]byte, error) { return []byte(tc.table), tc.err })()
			got, err := StartedBefore(keptAt, now)
			if (err != nil) != tc.fails || got != tc.want {
				t.Fatalf("StartedBefore = (%v, %v), want (%v, error %v)", got, err, tc.want, tc.fails)
			}
			if err != nil && !errors.Is(err, ErrSessionsUnknown) {
				t.Errorf("the error is not ErrSessionsUnknown: %v", err)
			}
		})
	}
}
