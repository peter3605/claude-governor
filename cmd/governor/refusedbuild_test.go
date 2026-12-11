package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/lease"
	"github.com/peter3605/claude-governor/internal/transport"
)

// GOV-B91: a build whose Bash call is refused permission never runs and raises no post event
// (hook-surface.md section 32). The reaper releases its lease from the transcript instead of
// holding it to the 300 s TTL.

const (
	refusedSession = "ad0e9d80-c715-4d5f-aafc-dab2947815c7"
	refusedCall    = "toolu_01LW4XEAoePYroYsvYbRHQuE"
)

// refusedPreToolUse is section 32's PreToolUse for `go build ./...`, from the main thread or,
// with agentID set, from inside a subagent.
func refusedPreToolUse(agentID string) string {
	agent := ""
	if agentID != "" {
		agent = `"agent_id":"` + agentID + `","agent_type":"general-purpose",`
	}
	return `{"session_id":"` + refusedSession + `","transcript_path":"/t.jsonl","cwd":"/w",` +
		`"permission_mode":"default",` + agent + `"hook_event_name":"PreToolUse","tool_name":"Bash",` +
		`"tool_input":{"command":"go build ./..."},"tool_use_id":"` + refusedCall + `"}`
}

// refusedRecords are the transcript lines of section 32.2: the call, then its declined result.
func refusedRecords() string {
	use, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{
		"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": refusedCall,
			"name": "Bash", "input": map[string]any{"command": "go build ./..."}}}}})
	res, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{
		"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": refusedCall,
			"is_error": true, "content": "The user doesn't want to proceed with this tool use. The tool use " +
				"was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP " +
				"what you are doing and wait for the user to tell you how to proceed."}}},
		"toolUseResult": "User rejected tool use"})
	return string(use) + "\n" + string(res) + "\n"
}

func plainPrompt(session string) string {
	return `{"session_id":"` + session + `","transcript_path":"/t.jsonl","cwd":"/w",` +
		`"hook_event_name":"UserPromptSubmit","prompt":"run it again"}`
}

// TestADeclinedBuildIsReleasedBeforeTheNextPrompt replays section 32 through the real gate, the
// daemon and its reaper, and the registered UserPromptSubmit hook, from the main thread and
// from a subagent. The gate grants; the call is declined and its result written; the lease is
// released by the reaper, logged by=reaper:refused, before the person's next prompt; and the
// next build is admitted into the one slot the refused one held.
func TestADeclinedBuildIsReleasedBeforeTheNextPrompt(t *testing.T) {
	for _, agent := range []string{"", "aca0c17642a96d305"} {
		name := "main thread"
		if agent != "" {
			name = "subagent"
		}
		t.Run(name, func(t *testing.T) {
			projects := filepath.Join(t.TempDir(), "projects")
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(projects))
			var log lockedBuffer
			endpoint, d := startTestDaemonConfigured(t, 1, lease.Options{}, func(d *daemon) {
				d.diag = newDaemonLog(&log)
			})
			t.Setenv(transport.EndpointEnv, endpoint)

			if diag := runGateFor(t, endpoint, refusedPreToolUse(agent), transport.Dial{}); !strings.Contains(diag, "granted lease") {
				t.Fatalf("the gate did not grant the build: %q", diag)
			}
			if got := d.table.Slots(); got != 1 {
				t.Fatalf("after the grant %.2f slots are held, want 1", got)
			}

			// Declined: Claude Code writes the result where the call was made.
			dir := filepath.Join(projects, "-w")
			file := filepath.Join(dir, refusedSession+".jsonl")
			if agent != "" {
				dir = filepath.Join(dir, refusedSession, "subagents")
				file = filepath.Join(dir, "agent-"+agent+".jsonl")
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(refusedRecords()), 0o600); err != nil {
				t.Fatal(err)
			}
			later := time.Now().Add(time.Second)
			os.Chtimes(file, later, later)

			// The reaper's own tick, not a call from the test: within one pass.
			deadline := time.Now().Add(3 * reapInterval)
			for d.table.Slots() != 0 && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
			if got := d.table.Slots(); got != 0 {
				t.Fatalf("%.2f slots still held %s after the decline was written: the refused build "+
					"is left to the TTL", got, 3*reapInterval)
			}
			for time.Now().Before(deadline) && !strings.Contains(log.String(), "by=reaper:refused") {
				time.Sleep(20 * time.Millisecond)
			}
			if !strings.Contains(log.String(), "kind=build class=medium weight=1.00") ||
				!strings.Contains(log.String(), "by=reaper:refused") {
				t.Errorf("the release is not logged as a refusal:\n%s", log.String())
			}

			mustFire(t, "UserPromptSubmit", "", plainPrompt(refusedSession))
			if r := acquireMedium(t, endpoint, refusedSession, "toolu_retry"); !r.OK {
				t.Fatalf("the build asked for after the decline was refused (slots=%.2f/%d)", r.Slots, r.Budget)
			}
		})
	}
}

// TestTheGateNamesTheCallerOfABuild: a subagent's build carries its agent_id as caller, and
// a main-thread build and every spawn carry none. A spawn's agent_id is its parent's.
func TestTheGateNamesTheCallerOfABuild(t *testing.T) {
	cases := []struct{ name, payload, want string }{
		{"subagent build", refusedPreToolUse("aca0c17642a96d305"), "aca0c17642a96d305"},
		{"main-thread build", refusedPreToolUse(""), ""},
		{"spawn from a subagent", `{"session_id":"s","agent_id":"aca0c17642a96d305","hook_event_name":"PreToolUse",` +
			`"tool_name":"Agent","tool_input":{"description":"d","prompt":"p"},"tool_use_id":"toolu_spawn"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := make(chan acquireRequest, 1)
			endpoint := listenerFunc(t, func(conn net.Conn, raw []byte) {
				var req acquireRequest
				json.Unmarshal(raw, &req)
				got <- req
				conn.Write([]byte(`{"v":1,"ok":true}` + "\n"))
			})
			runGateFor(t, endpoint, c.payload, transport.Dial{})
			select {
			case req := <-got:
				if req.Caller != c.want {
					t.Errorf("caller = %q, want %q", req.Caller, c.want)
				}
			case <-time.After(time.Second):
				t.Fatal("the gate never contacted the daemon")
			}
		})
	}
}

// TestTheDaemonTakesOnlyAnAgentShapedCaller: the caller becomes a path element in the reaper,
// so the daemon keeps it only in the measured agent_id shape, and only on a build.
func TestTheDaemonTakesOnlyAnAgentShapedCaller(t *testing.T) {
	for _, c := range []struct {
		kind, caller, want string
	}{
		{"build", "aca0c17642a96d305", "aca0c17642a96d305"},
		{"build", "../../etc", ""},
		{"build", "teammate-name", ""},
		{"", "aca0c17642a96d305", ""},
	} {
		got := leaseRequestFor(request{Kind: c.kind, Caller: c.caller, ToolUseID: "toolu_x"})
		if got.Caller != c.want {
			t.Errorf("kind %q caller %q: lease caller %q, want %q", c.kind, c.caller, got.Caller, c.want)
		}
	}
}
