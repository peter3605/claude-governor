package signals

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestSessionOfNamesTheSessionWhoseProcessIsThePID is GOV-B79's resolver: given the claude
// process's PID, the advisory MCP server learns the session_id the hooks carry. Every case
// that is not exactly that must come back "", because the caller degrades to asking with no
// session, and naming the WRONG session is worse than naming none.
func TestSessionOfNamesTheSessionWhoseProcessIsThePID(t *testing.T) {
	self := os.Getpid()
	now := time.Now()
	other := distractorPIDs(t, 4242)[0]

	for _, tc := range []struct {
		name  string
		write func(t *testing.T, dir string)
		pid   int
		want  string
	}{
		{"the live session's own file", func(t *testing.T, dir string) {
			writeEntry(t, dir, self, map[string]any{
				"pid": self, "sessionId": "after-clear", "startedAt": now.UnixMilli(),
				"procStart": selfProcStart(t),
			})
		}, self, "after-clear"},
		{"no file for that PID", func(t *testing.T, dir string) {}, self, ""},
		{"a file whose pid field names another process", func(t *testing.T, dir string) {
			writeEntry(t, dir, self, map[string]any{
				"pid": other, "sessionId": "someone-else", "procStart": selfProcStart(t),
			})
		}, self, ""},
		{"a recycled PID: the file's process started at another time", func(t *testing.T, dir string) {
			writeEntry(t, dir, self, map[string]any{
				"pid": self, "sessionId": "stale", "startedAt": now.UnixMilli(),
				"procStart": now.UTC().Add(-72 * time.Hour).Format(procStartLayout),
			})
		}, self, ""},
		{"no sessionId", func(t *testing.T, dir string) {
			writeEntry(t, dir, self, map[string]any{"pid": self, "procStart": selfProcStart(t)})
		}, self, ""},
		{"unparseable", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(self)+".json"), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, self, ""},
		// getppid() is 1 once the parent has exited and the server has been reparented.
		{"reparented to init", func(t *testing.T, dir string) {
			writeEntry(t, dir, 1, map[string]any{"pid": 1, "sessionId": "init", "procStart": ""})
		}, 1, ""},
		{"no PID", func(t *testing.T, dir string) {}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.write(t, dir)
			if got := SessionOf(dir, tc.pid); got != tc.want {
				t.Errorf("SessionOf(pid %d) = %q, want %q", tc.pid, got, tc.want)
			}
		})
	}
}

// The registry is read on every call, never cached: /clear gives a running claude process a
// new session_id and rewrites its registry file (docs/hook-surface.md §20.8), and the next
// advice must be for the new session.
func TestSessionOfFollowsClear(t *testing.T) {
	self := os.Getpid()
	dir := t.TempDir()
	for _, id := range []string{"before-clear", "after-clear"} {
		writeEntry(t, dir, self, map[string]any{
			"pid": self, "sessionId": id, "startedAt": time.Now().UnixMilli(),
			"procStart": selfProcStart(t),
		})
		if got := SessionOf(dir, self); got != id {
			t.Fatalf("SessionOf = %q, want %q", got, id)
		}
	}
}
