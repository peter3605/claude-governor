package lease

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// GOV-B91: a Bash call refused permission never runs and raises no post event, so its build
// lease used to be held to the TTL (hook-surface.md sections 32 and 32.6). The reaper now reads
// the call's transcript and releases the lease when its tool_result records the refusal.

const (
	refusedSession = "ad0e9d80-c715-4d5f-aafc-dab2947815c7"
	refusedCall    = "toolu_01LW4XEAoePYroYsvYbRHQuE"
	refusedCaller  = "aca0c17642a96d305"
)

// toolUseLine is the assistant record Claude Code writes for the call before PreToolUse fires.
func toolUseLine(id, command string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "assistant", "sessionId": refusedSession,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
			"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": command},
		}}},
	})
	return string(b)
}

// resultLine is the user record carrying the call's tool_result, shaped as the transcripts
// measured in section 32.6: the block, and a top-level toolUseResult that is a string for a
// refusal or an error and an object for a command that ran.
func resultLine(id string, isError bool, content string, toolUseResult any) string {
	b, _ := json.Marshal(map[string]any{
		"type": "user", "sessionId": refusedSession,
		"message": map[string]any{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": id, "content": content, "is_error": isError,
		}}},
		"toolUseResult": toolUseResult,
	})
	return string(b)
}

// The measured refusals, verbatim from this machine's transcripts (section 32.6) apart from
// cutting the classifier's and the safety check's long fixed tails.
var measuredRefusals = []struct{ name, content, result string }{
	{"declined by hand (section 32.2)",
		"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed.",
		"User rejected tool use"},
	{"declined with feedback",
		"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). To tell you how to proceed, the user said:\nrun the tests instead",
		"Error: The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). To tell you how to proceed, the user said:\nrun the tests instead"},
	{"auto-mode classifier",
		"Permission for this action was denied by the Claude Code auto mode classifier. Reason: [Undermining Oversight]. If you have other tasks that don't depend on this action, continue working on those.",
		"Error: Permission for this action was denied by the Claude Code auto mode classifier. Reason: [Undermining Oversight]. If you have other tasks that don't depend on this action, continue working on those."},
	{"built-in safety check",
		"Permission for this command was denied by a built-in Claude Code safety check, not by the user.",
		"Error: Permission for this command was denied by a built-in Claude Code safety check, not by the user."},
	{"deny rule",
		"Permission to use Bash with command go build ./... has been denied.",
		"Error: Permission to use Bash with command go build ./... has been denied."},
	// GOV-B94 (section 33.7), from subagent transcripts, verbatim but for the dontAsk tail.
	{"dontAsk mode",
		"Permission to use Bash has been denied because Claude Code is running in don't ask mode. IMPORTANT: You *may* attempt to accomplish this action using other tools that might naturally be used to accomplish this goal, e.g. using head instead of cat.",
		"Error: Permission to use Bash has been denied because Claude Code is running in don't ask mode. IMPORTANT: You *may* attempt to accomplish this action using other tools that might naturally be used to accomplish this goal, e.g. using head instead of cat."},
	{"declined by hand inside a subagent",
		"Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). Try a different approach or report the limitation to complete your task.",
		"Error: Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). Try a different approach or report the limitation to complete your task."},
}

// writeTranscript writes lines as a transcript, for the main thread or (caller set) for a
// subagent, and dates the file at mtime.
func writeTranscript(t *testing.T, root, caller string, mtime time.Time, lines ...string) string {
	t.Helper()
	dir := filepath.Join(root, "-Users-peterho-Repos-claude-governor")
	p := filepath.Join(dir, refusedSession+".jsonl")
	if caller != "" {
		dir = filepath.Join(dir, refusedSession, "subagents")
		p = filepath.Join(dir, "agent-"+caller+".jsonl")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

// refusalTable is a lease table reading transcripts under root, on a clock the test sets.
func refusalTable(root string, now *time.Time) *Table {
	return NewTable(Options{Liveness: PIDLiveness{projectsRoot: root}, Now: func() time.Time { return *now }})
}

// TestARefusedBuildIsReleasedByTheReaper is section 32's sequence, for every measured refusal,
// from the main thread and from a subagent: PreToolUse grants the lease, the call is refused
// and its tool_result written, and the next reaper pass, two seconds later at most, releases
// it with by=reaper:refused. A person's next prompt comes after that.
func TestARefusedBuildIsReleasedByTheReaper(t *testing.T) {
	for _, caller := range []string{"", refusedCaller} {
		for _, r := range measuredRefusals {
			name := r.name
			if caller != "" {
				name += ", in a subagent"
			}
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				now := time.Now()
				use := toolUseLine(refusedCall, "go build ./...")
				writeTranscript(t, root, caller, now.Add(-time.Second), use)
				tbl := refusalTable(root, &now)
				if _, ok := tbl.Acquire(Request{Session: refusedSession, Kind: Build, Weight: 1,
					ToolUseID: refusedCall, Caller: caller}, 4); !ok {
					t.Fatal("acquire refused on an empty table")
				}
				if gone := tbl.Reap(); len(gone) != 0 {
					t.Fatalf("the reaper released a build awaiting its permission decision: %+v", gone)
				}

				now = now.Add(12 * time.Second) // section 32.2: the decline came 12 s after the grant
				writeTranscript(t, root, caller, now, use,
					resultLine(refusedCall, true, r.content, r.result))
				gone := tbl.Reap()
				if len(gone) != 1 || gone[0].Why != "refused" || gone[0].ToolUseID != refusedCall {
					t.Fatalf("after the refusal the reaper released %+v, want the one lease, why refused", gone)
				}
				if tbl.Slots() != 0 {
					t.Errorf("%.2f slots still held after the refused build was released", tbl.Slots())
				}
			})
		}
	}
}

// TestABuildThatRunsIsNotReleasedAsRefused: the new path releases only a refusal of this very
// call. A build still awaiting its decision, approved and running, finished, failed or moved to
// the background keeps its lease for PostToolUse, PostToolUseFailure and the TTL, as before.
func TestABuildThatRunsIsNotReleasedAsRefused(t *testing.T) {
	use := toolUseLine(refusedCall, "go build ./...")
	cases := []struct {
		name  string
		lines []string
	}{
		{"awaiting the permission decision", []string{use}},
		{"approved and running, the session writing on", []string{use,
			`{"type":"progress","sessionId":"` + refusedSession + `","data":{"type":"bash_progress","output":"# building"}}`}},
		{"finished", []string{use, resultLine(refusedCall, false, "ok",
			map[string]any{"stdout": "ok", "stderr": "", "interrupted": false})}},
		{"failed", []string{use, resultLine(refusedCall, true, "Exit code 1\n./main.go:4:6: declared and not used: x",
			"Error: Exit code 1\n./main.go:4:6: declared and not used: x")}},
		{"moved to the background", []string{use, resultLine(refusedCall, false,
			"Command was moved to the background (ID: bc5ffqpn4) after running for 180s.",
			map[string]any{"stdout": "", "stderr": "", "interrupted": false, "backgroundTaskId": "bc5ffqpn4"})}},
		{"its output quotes a refusal", []string{use, resultLine(refusedCall, true,
			"Exit code 1\nUser rejected tool use", "Error: Exit code 1\nUser rejected tool use")}},
		{"a refusal text with is_error false", []string{use, resultLine(refusedCall, false,
			"User rejected tool use", "User rejected tool use")}},
		{"another call refused", []string{use, resultLine("toolu_01Other", true,
			measuredRefusals[0].content, measuredRefusals[0].result)}},
		{"a deny-rule prefix that does not end as one", []string{use, resultLine(refusedCall, true,
			"Permission to use Bash with command go build was logged", "Error: Permission to use Bash with command go build was logged")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			now := time.Now()
			tbl := refusalTable(root, &now)
			if _, ok := tbl.Acquire(Request{Session: refusedSession, Kind: Build, Weight: 1, ToolUseID: refusedCall}, 4); !ok {
				t.Fatal("acquire refused on an empty table")
			}
			writeTranscript(t, root, "", now.Add(time.Second), c.lines...)
			now = now.Add(2 * time.Second)
			if gone := tbl.Reap(); len(gone) != 0 {
				t.Fatalf("the reaper released a build that was not refused: %+v", gone)
			}
		})
	}
}

// TestAnUncertainTranscriptLeavesTheLeaseToItsTTL: every way of not finding, not trusting or
// not being able to read the transcript is "alive", per the Liveness contract, so the lease
// is held to its TTL exactly as it was before GOV-B91.
func TestAnUncertainTranscriptLeavesTheLeaseToItsTTL(t *testing.T) {
	refusal := resultLine(refusedCall, true, measuredRefusals[0].content, measuredRefusals[0].result)
	use := toolUseLine(refusedCall, "go build ./...")
	granted := time.Now()
	after := granted.Add(time.Second)
	lease := Lease{Session: refusedSession, Kind: Build, State: Confirmed, ToolUseID: refusedCall, GrantedAt: granted}

	t.Run("no transcript", func(t *testing.T) {
		if !(PIDLiveness{projectsRoot: t.TempDir()}).Alive(lease) {
			t.Error("a build with no transcript was reported dead")
		}
	})
	t.Run("no projects directory", func(t *testing.T) {
		if !(PIDLiveness{projectsRoot: filepath.Join(t.TempDir(), "absent")}).Alive(lease) {
			t.Error("a build with no projects directory was reported dead")
		}
	})
	t.Run("two transcripts for the session", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "", after, use, refusal)
		other := filepath.Join(root, "-Users-peterho-elsewhere")
		os.MkdirAll(other, 0o700)
		os.WriteFile(filepath.Join(other, refusedSession+".jsonl"), []byte(refusal+"\n"), 0o600)
		if !(PIDLiveness{projectsRoot: root}).Alive(lease) {
			t.Error("a build was released on one of two candidate transcripts")
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode-0 file")
		}
		root := t.TempDir()
		p := writeTranscript(t, root, "", after, use, refusal)
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		if !(PIDLiveness{projectsRoot: root}).Alive(lease) {
			t.Error("a build with an unreadable transcript was reported dead")
		}
	})
	t.Run("not written since the grant", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "", granted.Add(-time.Second), use, refusal)
		if !(PIDLiveness{projectsRoot: root}).Alive(lease) {
			t.Error("a transcript not written since the grant was read as this call's refusal")
		}
	})
	t.Run("a subagent's call refused only in the main transcript", func(t *testing.T) {
		// The subagent's own file is where its result is written. A main-thread result with the
		// same ID is not this call's, whatever it says.
		root := t.TempDir()
		writeTranscript(t, root, "", after, use, refusal)
		l := lease
		l.Caller = refusedCaller
		if !(PIDLiveness{projectsRoot: root}).Alive(l) {
			t.Error("a subagent's build was released on the main transcript")
		}
	})
	t.Run("unsafe IDs", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "", after, use, refusal)
		for _, l := range []Lease{
			{Session: "../" + refusedSession, Kind: Build, State: Confirmed, ToolUseID: refusedCall, GrantedAt: granted},
			{Session: refusedSession, Kind: Build, State: Confirmed, ToolUseID: "*", GrantedAt: granted},
			{Session: refusedSession, Kind: Build, State: Confirmed, ToolUseID: refusedCall, Caller: "../x", GrantedAt: granted},
			{Session: refusedSession, Kind: Build, State: Confirmed, GrantedAt: granted},
		} {
			if !(PIDLiveness{projectsRoot: root}).Alive(l) {
				t.Errorf("lease %+v was reported dead", l)
			}
		}
	})
	t.Run("a backgrounded build goes by its task file, not its transcript", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "", after, use, refusal)
		l := lease
		l.BackgroundTask = "bqodkcz89"
		if !(PIDLiveness{projectsRoot: root, taskRoot: t.TempDir()}).Alive(l) {
			t.Error("a backgrounded build was judged by its transcript")
		}
	})
	t.Run("an agent lease", func(t *testing.T) {
		root := t.TempDir()
		writeTranscript(t, root, "", after, use, refusal)
		l := lease
		l.Kind = Agent
		if !(PIDLiveness{projectsRoot: root}).Alive(l) {
			t.Error("an agent lease was judged as a refused build")
		}
	})
}

// TestTheReadIsBoundedToTheTail: only the last refusalTail bytes are read on a pass. A refusal
// inside them is found, cut line and all; one further back is not, and that lease keeps its TTL.
func TestTheReadIsBoundedToTheTail(t *testing.T) {
	refusal := resultLine(refusedCall, true, measuredRefusals[0].content, measuredRefusals[0].result)
	filler := `{"type":"progress","data":"` + strings.Repeat("x", 4000) + `"}`
	bulk := make([]string, refusalTail/len(filler)+2)
	for i := range bulk {
		bulk[i] = filler
	}
	granted := time.Now()
	l := Lease{Session: refusedSession, Kind: Build, State: Confirmed, ToolUseID: refusedCall, GrantedAt: granted}

	root := t.TempDir()
	writeTranscript(t, root, "", granted.Add(time.Second), append(append([]string{}, bulk...), refusal)...)
	if (PIDLiveness{projectsRoot: root}).Alive(l) {
		t.Error("a refusal at the end of a transcript longer than the tail was not found")
	}

	root = t.TempDir()
	writeTranscript(t, root, "", granted.Add(time.Second), append([]string{refusal}, bulk...)...)
	if !(PIDLiveness{projectsRoot: root}).Alive(l) {
		t.Error("a refusal further back than the tail was read: the read is not bounded")
	}
}
