package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/lease"
	"github.com/peter3605/claude-governor/internal/transport"
)

// TestAdviceAndGateAgreeOnASubagentsBuildUnderACut is GOV-B78's third clause, end to end.
//
// The measured shape, from daemon.log on 2026-12-02 18:19: the budget cut to 1 by the clock,
// the asking session holding one confirmed Agent lease of its own (the subagent running the
// build) and another session holding one more, and that subagent asking for a Heavy build.
// governor__request_build said yes and the gate refused the same command twice. They read the
// same budget (no cut or climb between them) and the same classifier weight; what differed is
// the SESSION. advise sends none (mcp.go: no session is measured in the MCP process's
// environment), so the escape read heldLocked("") == 0 and fired; the gate sent the real
// session, whose own agent lease counted as holding, and refused. Since GOV-B78 the escape
// counts only build leases, so both say yes.
//
// The gate payload carries agent_id, as a subagent's Bash call does (docs/hook-surface.md §2),
// so this goes down GOV-B35's "rationed by capacity" path, not the depth rule.
func TestAdviceAndGateAgreeOnASubagentsBuildUnderACut(t *testing.T) {
	const (
		cut     = 1
		session = "agent-loop"
		command = "xcodebuild -scheme App test"
	)
	endpoint, d := startTestDaemon(t, cut)
	for _, held := range []struct{ session, agent string }{
		{session, "aea85543de5e198e4"}, // the subagent asking
		{"other-session", "a4a02d4f1e7cb1783"},
	} {
		l, ok := d.table.Acquire(lease.Request{Session: held.session, Kind: lease.Agent, Weight: 0.08}, 4)
		if !ok {
			t.Fatalf("could not seat %s's agent", held.session)
		}
		if _, ok := d.table.Confirm(held.session, l.ID, held.agent, 0, time.Time{}); !ok {
			t.Fatalf("could not confirm %s's agent", held.session)
		}
	}
	if in := decide(bashPayload(command)); in.class != "heavy" {
		t.Fatalf("%q classifies as %q, want heavy: the test no longer drives the incident's weight", command, in.class)
	}

	toolSays, _ := askFor(t, endpoint, command, transport.Dial{})
	gateSays := subagentGateAllows(t, endpoint, session, "aea85543de5e198e4", command)

	if !toolSays.Granted {
		t.Errorf("the advisory tool refused: %s", toolSays.Reason)
	}
	if !gateSays {
		t.Errorf("the gate refused a Heavy build from a subagent whose session holds no build, "+
			"under a cut to %d with %.2f slots held: the GOV-B78 deadlock", cut, d.table.Slots())
	}
}

// subagentGateAllows runs the real gate on a Bash payload from a subagent of session.
func subagentGateAllows(t *testing.T, endpoint, session, agentID, command string) bool {
	t.Helper()
	t.Setenv(transport.EndpointEnv, endpoint)
	payload, err := json.Marshal(map[string]any{
		"session_id":      session,
		"agent_id":        agentID,
		"agent_type":      "general-purpose",
		"hook_event_name": "PreToolUse",
		"tool_name":       buildToolName,
		"tool_input":      map[string]any{"command": command},
		"tool_use_id":     "toolu_subagent_build",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	restore := gateWaitMax
	gateWaitMax = 0
	defer func() { gateWaitMax = restore }()

	var stdout, stderr bytes.Buffer
	if code := gate(bytes.NewReader(payload), &stdout, &stderr, transport.Dial{}, gateBudget, protocolVersion); code != 0 {
		t.Fatalf("gate exit = %d, want 0", code)
	}
	return stdout.Len() == 0
}
