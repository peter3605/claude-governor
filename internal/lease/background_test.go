package lease

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// GOV-B41: a backgrounded build's holder is its background task, and the task's output file
// is what says whether it is still running (docs/hook-surface.md section 26).

// writeTask lays out a task output file the way Claude Code 2.1.327 does:
// <root>/<cwd slug>/<session>/tasks/<task>.output.
func writeTask(t *testing.T, root, session, task, content string) string {
	t.Helper()
	dir := filepath.Join(root, "-Users-someone-Repos-earbrief", session, "tasks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, task+".output")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func bgLease(session, task string) Lease {
	return Lease{Session: session, Kind: Build, State: Confirmed, BackgroundTask: task}
}

// The status lines below are the measured ones, verbatim, including the blank line Claude Code
// leaves between the command's output and the status line.
func TestABackgroundTaskIsAliveUntilItsOutputFileSaysOtherwise(t *testing.T) {
	const session = "4aabf99f-58e6-4633-97b5-9dbdeb26aca8"
	for _, c := range []struct {
		name    string
		content string
		alive   bool
	}{
		{"running, output so far", "============ test session starts ============\ncollected 412 items\n", true},
		{"running, nothing written yet", "", true},
		{"exited 0", "412 passed in 201.3s\n\n[exited with code 0]\n", false},
		{"exited non-zero", "bg-done\n\n[exited with code 3]\n", false},
		{"killed", "\n[killed]\n", false},
		{"killed, no newline after", "\n[killed]", false},
		// A status line that is not the LAST line is the command's own output, not the end.
		{"status line mid-output", "\n[exited with code 0]\nstill going\n", true},
		{"a test name that merely mentions it", "test_reports_[killed]_state PASSED\n", true},
	} {
		root := t.TempDir()
		writeTask(t, root, session, "bqodkcz89", c.content)
		v := PIDLiveness{taskRoot: root}
		if got := v.Alive(bgLease(session, "bqodkcz89")); got != c.alive {
			t.Errorf("%s: Alive = %v, want %v", c.name, got, c.alive)
		}
	}
}

// Every way of not finding or not trusting the file is "alive", per the Liveness contract: a
// dead lease kept costs a slot until the TTL, a live one reaped over-subscribes the machine.
func TestABackgroundTaskThatCannotBeFoundIsAlive(t *testing.T) {
	const session = "s-1"
	root := t.TempDir()
	v := PIDLiveness{taskRoot: root}
	if !v.Alive(bgLease(session, "bmissing1")) {
		t.Error("a task with no output file was reported dead")
	}

	// Two files for one session and task is a layout nothing measured.
	writeTask(t, root, session, "btwice", "[exited with code 0]\n")
	other := filepath.Join(root, "-another-slug", session, "tasks")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "btwice.output"), []byte("[killed]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !v.Alive(bgLease(session, "btwice")) {
		t.Error("an ambiguous pair of output files was read as an ended task")
	}

	// IDs off the wire that would turn the pattern into something else.
	writeTask(t, root, session, "bdone", "[exited with code 0]\n")
	for _, l := range []Lease{bgLease("*", "bdone"), bgLease(session, "*"), bgLease("../"+session, "bdone"),
		bgLease(session, "b/../bdone")} {
		if !v.Alive(l) {
			t.Errorf("session %q task %q was resolved by pattern and reported dead", l.Session, l.BackgroundTask)
		}
	}
}

// GOV-B66: after /clear the hooks carry the new session ID, while Claude Code keeps writing
// task files under the process's FIRST session ID (hook-surface.md section 30). The scoped
// glob misses; the task ID alone must still find the file, and still only when it is unique.
func TestABackgroundTaskIsFoundAfterClear(t *testing.T) {
	const (
		first   = "746f95dd-dc15-4311-845b-81793c4924ce" // the process's first session: tasks/ lives here
		cleared = "23d252c7-75c4-4d6d-9018-32bffb69a043" // the session the hooks report after /clear
	)
	writeTaskIn := func(t *testing.T, root, slug, session, task, content string) {
		t.Helper()
		dir := filepath.Join(root, slug, session, "tasks")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, task+".output"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("under the lease's own session", func(t *testing.T) {
		root := t.TempDir()
		writeTask(t, root, first, "b4wmnz138", "gov-b66-probe\n\n[exited with code 0]\n")
		// A stray file with the same task ID elsewhere does not matter: the scoped match wins.
		writeTaskIn(t, root, "-elsewhere", "another", "b4wmnz138", "still going\n")
		if (PIDLiveness{taskRoot: root}).Alive(bgLease(first, "b4wmnz138")) {
			t.Error("an ended task under the lease's own session was reported alive")
		}
	})

	t.Run("under the first session after /clear, ended", func(t *testing.T) {
		root := t.TempDir()
		writeTask(t, root, first, "b4wmnz138", "gov-b66-probe\n\n[exited with code 0]\n")
		// The cleared session's own directory exists and holds only its scratchpad.
		if err := os.MkdirAll(filepath.Join(root, "-Users-someone-Repos-earbrief", cleared, "scratchpad"), 0o700); err != nil {
			t.Fatal(err)
		}
		if (PIDLiveness{taskRoot: root}).Alive(bgLease(cleared, "b4wmnz138")) {
			t.Error("an ended task kept under the first session was reported alive for the cleared one")
		}
	})

	t.Run("under the first session after /clear, still running", func(t *testing.T) {
		root := t.TempDir()
		writeTask(t, root, first, "b4wmnz138", "collected 412 items\n")
		if !(PIDLiveness{taskRoot: root}).Alive(bgLease(cleared, "b4wmnz138")) {
			t.Error("a running task found by the fallback was reported dead")
		}
	})

	t.Run("two files with the task ID, neither under the lease's session", func(t *testing.T) {
		root := t.TempDir()
		writeTaskIn(t, root, "-one", "aaaa", "b4wmnz138", "[exited with code 0]\n")
		writeTaskIn(t, root, "-two", "bbbb", "b4wmnz138", "[killed]\n")
		if !(PIDLiveness{taskRoot: root}).Alive(bgLease(cleared, "b4wmnz138")) {
			t.Error("an ambiguous fallback match was read as an ended task")
		}
	})

	t.Run("no file anywhere", func(t *testing.T) {
		root := t.TempDir()
		writeTask(t, root, first, "bother123", "[exited with code 0]\n")
		if !(PIDLiveness{taskRoot: root}).Alive(bgLease(cleared, "b4wmnz138")) {
			t.Error("a task with no output file anywhere was reported dead")
		}
	})
}

// The reaper releases a /clear'd session's backgrounded build when its task ends, with the same
// Why as any other: this is the release daemon.log never once logged before GOV-B66.
func TestTheReaperReturnsAClearedSessionsBackgroundBuild(t *testing.T) {
	const (
		first   = "2a32e720-cc1a-4f85-ad74-555c716a3205"
		cleared = "b961a293-fa14-468d-99c3-6b9a1723103f"
	)
	root := t.TempDir()
	out := writeTask(t, root, first, "baxeeadbi", "collected 412 items\n")
	now := time.Unix(1_800_000_000, 0)
	tbl := NewTable(Options{Liveness: PIDLiveness{taskRoot: root}, Now: func() time.Time { return now }})
	if _, ok := tbl.Acquire(Request{Session: cleared, Kind: Build, Weight: 1, ToolUseID: "toolu_go_test"}, 4); !ok {
		t.Fatal("acquire refused on an empty table")
	}
	if !tbl.MarkBackground(cleared, "toolu_go_test", "baxeeadbi", "") {
		t.Fatal("MarkBackground found no lease")
	}
	if gone := tbl.Reap(); len(gone) != 0 {
		t.Fatalf("the reaper released a build whose task is still running: %+v", gone)
	}
	if err := os.WriteFile(out, []byte("ok\n\n[exited with code 0]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := tbl.Reap()
	if len(gone) != 1 || gone[0].Why != "task-ended" || gone[0].BackgroundTask != "baxeeadbi" {
		t.Fatalf("after the task ended the reaper released %+v, want the one lease, why task-ended", gone)
	}
}

// A foreground build lease still goes by its owner PID, which it never has, so it is alive and
// left to PostToolUse and the TTL exactly as before.
func TestAForegroundBuildIsNotJudgedByAnyTaskFile(t *testing.T) {
	root := t.TempDir()
	writeTask(t, root, "s", "bdone", "[exited with code 0]\n")
	v := PIDLiveness{taskRoot: root}
	if !v.Alive(Lease{Session: "s", Kind: Build, State: Confirmed}) {
		t.Error("a foreground build lease was reported dead")
	}
}

// The reaper collects a subagent's backgrounded build the moment its task ends, and says so in
// the release's Why. This is the earbrief case: all 31 of its backgrounded builds were in
// subagents that lived 434 to 1,302 s, so neither the notification nor SubagentStop could
// return them before the TTL did.
func TestTheReaperReturnsABackgroundBuildWhenItsTaskEnds(t *testing.T) {
	const session = "4aabf99f-58e6-4633-97b5-9dbdeb26aca8"
	root := t.TempDir()
	out := writeTask(t, root, session, "bc5ffqpn4", "collected 412 items\n")
	now := time.Unix(1_800_000_000, 0)
	tbl := NewTable(Options{Liveness: PIDLiveness{taskRoot: root}, Now: func() time.Time { return now }})

	if _, ok := tbl.Acquire(Request{Session: session, Kind: Build, Weight: 1, ToolUseID: "toolu_pytest"}, 4); !ok {
		t.Fatal("acquire refused on an empty table")
	}
	if !tbl.MarkBackground(session, "toolu_pytest", "bc5ffqpn4", "ad08ea6c22cc50ff3") {
		t.Fatal("MarkBackground found no lease")
	}
	if gone := tbl.Reap(); len(gone) != 0 {
		t.Fatalf("the reaper released a build whose task is still running: %+v", gone)
	}

	if err := os.WriteFile(out, []byte("collected 412 items\n412 passed\n\n[exited with code 0]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := tbl.Reap()
	if len(gone) != 1 || gone[0].Why != "task-ended" || gone[0].BackgroundTask != "bc5ffqpn4" {
		t.Fatalf("after the task ended the reaper released %+v, want the one lease, why task-ended", gone)
	}
	if tbl.Slots() != 0 {
		t.Errorf("%.2f slots still held", tbl.Slots())
	}
}

// GOV-B43: a backgrounded build whose task file is FOUND and has no status line is still
// running, and the TTL no longer releases it. Measured case: buqn6b4yz, timeout-backgrounded in
// an edgefinder subagent on 11-23, reaped at 300 s and ran on for about 83 min ungoverned.
//
// Three shapes at the TTL, one test each, on the same table setup.
func bgTable(t *testing.T, root, session, task string, now *time.Time) *Table {
	t.Helper()
	tbl := NewTable(Options{Liveness: PIDLiveness{taskRoot: root}, Now: func() time.Time { return *now }})
	if _, ok := tbl.Acquire(Request{Session: session, Kind: Build, Weight: 1, ToolUseID: "toolu_bg"}, 4); !ok {
		t.Fatal("acquire refused on an empty table")
	}
	if !tbl.MarkBackground(session, "toolu_bg", task, "") {
		t.Fatal("MarkBackground found no lease")
	}
	return tbl
}

func TestABackgroundBuildStillRunningOutlivesTheTTL(t *testing.T) {
	const session = "b961a293-fa14-468d-99c3-6b9a1723103f"
	root := t.TempDir()
	out := writeTask(t, root, session, "buqn6b4yz", "collected 412 items\n")
	now := time.Unix(1_800_000_000, 0)
	tbl := bgTable(t, root, session, "buqn6b4yz", &now)

	// Reap every 2 s, as the daemon does, through 83 minutes.
	for step := 0; step < 83*30; step++ {
		now = now.Add(2 * time.Second)
		if gone := tbl.Reap(); len(gone) != 0 {
			t.Fatalf("at %v the reaper released a build whose task file says it is still running: %+v",
				time.Duration(step+1)*2*time.Second, gone)
		}
	}
	if tbl.Slots() != 1 {
		t.Fatalf("%.2f slots held at 83 min, want 1", tbl.Slots())
	}

	// It ends: the next tick returns it, named as a task end, not as an expiry.
	if err := os.WriteFile(out, []byte("412 passed\n\n[exited with code 0]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	gone := tbl.Reap()
	if len(gone) != 1 || gone[0].Why != "task-ended" {
		t.Fatalf("after its task ended the reaper released %+v, want the one lease, why task-ended", gone)
	}
}

// A task that ends in the same tick its lease reaches the TTL is a task end, not an expiry:
// for a backgrounded build the reaper asks Liveness before it looks at the clock.
func TestABackgroundBuildEndedAtTheTTLIsReapedAsEnded(t *testing.T) {
	const session = "746f95dd-dc15-4311-845b-81793c4924ce"
	root := t.TempDir()
	writeTask(t, root, session, "btdwgxfg0", "collected 9 items\n")
	now := time.Unix(1_800_000_000, 0)
	tbl := bgTable(t, root, session, "btdwgxfg0", &now)

	writeTask(t, root, session, "btdwgxfg0", "ok\n\n[exited with code 0]\n")
	now = now.Add(DefaultBuildTTL + time.Second)
	gone := tbl.Reap()
	if len(gone) != 1 || gone[0].Why != "task-ended" {
		t.Fatalf("the reaper released %+v, want the one lease, why task-ended", gone)
	}
}

// A backgrounded build whose task file is NOT found keeps the 300 s TTL exactly: alive until
// it, expired just after it. Not finding the file costs the old TTL and nothing more, never a
// longer hold.
func TestABackgroundBuildWithNoTaskFileExpiresAtTheTTL(t *testing.T) {
	const session = "9628e7e2-0000-4000-8000-000000000000"
	root := t.TempDir()
	now := time.Unix(1_800_000_000, 0)
	granted := now
	tbl := bgTable(t, root, session, "bkyg2g9t2", &now)

	now = granted.Add(DefaultBuildTTL)
	if gone := tbl.Reap(); len(gone) != 0 {
		t.Fatalf("released at exactly the TTL: %+v", gone)
	}
	now = granted.Add(DefaultBuildTTL + time.Millisecond)
	gone := tbl.Reap()
	if len(gone) != 1 || gone[0].Why != "expired" || gone[0].BackgroundTask != "bkyg2g9t2" {
		t.Fatalf("past the TTL the reaper released %+v, want the one lease, why expired", gone)
	}
}

// The hard ceiling. A task file that never gains a status line, because Claude Code changed
// its layout or a process hung with the file open, cannot hold a slot forever: the lease goes
// at DefaultBackgroundBuildCeiling from its grant, and the release says why.
func TestABackgroundBuildStillRunningIsReleasedAtTheCeiling(t *testing.T) {
	const session = "b961a293-fa14-468d-99c3-6b9a1723103f"
	root := t.TempDir()
	writeTask(t, root, session, "bstuck000", "collected 412 items\n")
	now := time.Unix(1_800_000_000, 0)
	granted := now
	tbl := bgTable(t, root, session, "bstuck000", &now)

	var gone []Released
	for now.Sub(granted) <= DefaultBackgroundBuildCeiling+DefaultBuildTTL {
		now = now.Add(2 * time.Second)
		if gone = tbl.Reap(); len(gone) != 0 {
			break
		}
	}
	if len(gone) != 1 || gone[0].Why != "ceiling" {
		t.Fatalf("the reaper released %+v, want the one lease, why ceiling", gone)
	}
	if held := now.Sub(granted); held <= DefaultBackgroundBuildCeiling || held > DefaultBackgroundBuildCeiling+2*time.Second {
		t.Fatalf("released after %v, want within one tick past the %v ceiling", held, DefaultBackgroundBuildCeiling)
	}
}

// The reorder is for backgrounded builds only. A foreground build that a fake Liveness calls
// working is still reaped at its TTL, as before.
func TestOnlyABackgroundBuildIsRenewedAtTheTTL(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tbl := NewTable(Options{Liveness: workingLiveness{}, Now: func() time.Time { return now }})
	if _, ok := tbl.Acquire(Request{Session: "s", Kind: Build, Weight: 1, ToolUseID: "toolu_fg"}, 4); !ok {
		t.Fatal("acquire refused on an empty table")
	}
	now = now.Add(DefaultBuildTTL + time.Second)
	gone := tbl.Reap()
	if len(gone) != 1 || gone[0].Why != "expired" {
		t.Fatalf("a foreground build at its TTL: released %+v, want why expired", gone)
	}
}

type workingLiveness struct{}

func (workingLiveness) Alive(Lease) bool   { return true }
func (workingLiveness) Working(Lease) bool { return true }

// Working answers for a backgrounded build from the same file Alive reads, with the opposite
// uncertain answer: only a found file with no status line is "working".
func TestWorkingForABackgroundBuildNeedsItsTaskFile(t *testing.T) {
	const session = "s-1"
	root := t.TempDir()
	v := PIDLiveness{taskRoot: root}
	writeTask(t, root, session, "brunning", "collected 412 items\n")
	writeTask(t, root, session, "bended000", "ok\n\n[exited with code 0]\n")
	for _, c := range []struct {
		task string
		want bool
	}{{"brunning", true}, {"bended000", false}, {"bmissing1", false}, {"*", false}} {
		if got := v.Working(bgLease(session, c.task)); got != c.want {
			t.Errorf("task %q: Working = %v, want %v", c.task, got, c.want)
		}
	}
	if v.Working(Lease{Session: session, Kind: Build, State: Confirmed}) {
		t.Error("a foreground build was reported working")
	}
}
