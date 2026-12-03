package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/peter3605/claude-governor/internal/lease"
	"github.com/peter3605/claude-governor/internal/transport"
)

// TestAdviceAndGateAgreeForASessionAlreadyHoldingABuild is GOV-B79's third clause: the case
// GOV-B78 left open (design.md §6.1b). A session that already holds a build has had its first
// slot, and the gate refuses it a second over-budget escape. Before GOV-B79 the advisory tool
// sent no session, read heldBuildsLocked("") == 0, offered the escape, and said yes.
//
// THE CUT IS TO 2, NOT 1. Under a cut to 1 any held build (at least 1 slot) fills the table,
// and both refuse on `t.weight < limit` regardless of who asks, so a test there passes before
// the change and proves nothing. At 2 the table has headroom (1 of 2), a Heavy build (3.75)
// can only get in by the escape, and whether the escape opens depends on the asker alone.
func TestAdviceAndGateAgreeForASessionAlreadyHoldingABuild(t *testing.T) {
	const (
		cut     = 2
		session = "holds-a-build"
		command = "xcodebuild -scheme App test"
	)
	endpoint, d := startTestDaemon(t, cut)
	if _, ok := d.table.Acquire(lease.Request{Session: session, Kind: lease.Build, Class: "medium",
		Weight: 1, ToolUseID: "toolu_held"}, cut); !ok {
		t.Fatal("could not seat the session's first build")
	}
	if in := decide(bashPayload(command)); in.class != "heavy" {
		t.Fatalf("%q classifies as %q, want heavy: the test no longer needs the escape", command, in.class)
	}

	restore := askingSession
	defer func() { askingSession = restore }()
	askingSession = func() string { return session }

	toolSays, _ := askFor(t, endpoint, command, transport.Dial{})
	gateSays := gateAllowsFor(t, endpoint, session, command)

	if gateSays {
		t.Fatalf("the gate admitted a second over-budget build for %s: the rule this test "+
			"compares against has changed", session)
	}
	if toolSays.Granted {
		t.Errorf("the advisory tool said yes to a Heavy build the gate refuses, for a session "+
			"already holding a build under a cut to %d: %s", cut, toolSays.Reason)
	}

	// CLAUSE 4. A session the server cannot resolve still gets an answer, and it is the answer
	// asked for no session — today's — never an error or a refusal invented for the occasion.
	askingSession = func() string { return "" }
	if unresolved, _ := askFor(t, endpoint, command, transport.Dial{}); !unresolved.Granted {
		t.Errorf("an unresolved asker was refused (%s): with no session the escape is open, and "+
			"the advice must degrade to that, not to a refusal", unresolved.Reason)
	}
}

// Resolving the asker must not touch the table: the advice stays side-effect free
// (design.md §8) now that it names a session, the same as when it named none.
func TestAdviceForANamedSessionRecordsNothing(t *testing.T) {
	const session = "asks-politely"
	endpoint, d := startTestDaemon(t, 1)
	if _, ok := d.table.Acquire(lease.Request{Session: "holder", Kind: lease.Build, Class: "medium",
		Weight: 1, ToolUseID: "toolu_holder"}, 1); !ok {
		t.Fatal("could not fill the budget")
	}
	restore := askingSession
	defer func() { askingSession = restore }()
	askingSession = func() string { return session }

	for i := 0; i < 3; i++ {
		if a, _ := askFor(t, endpoint, "make -j8", transport.Dial{}); a.Granted {
			t.Fatalf("ask %d granted on a full budget: the rest of this test is meaningless", i)
		}
	}
	if got := d.table.Held(session); got != 0 {
		t.Errorf("asking took %.2f slots for %s", got, session)
	}
	if got := d.denials.record(session); got != 1 {
		t.Errorf("three advisory refusals counted as %d denials against %s, want 0 before this one", got-1, session)
	}
}

// gateAllowsFor runs the real gate on a main-thread Bash payload from session.
func gateAllowsFor(t *testing.T, endpoint, session, command string) bool {
	t.Helper()
	t.Setenv(transport.EndpointEnv, endpoint)
	payload, err := json.Marshal(map[string]any{
		"session_id":      session,
		"hook_event_name": "PreToolUse",
		"tool_name":       buildToolName,
		"tool_input":      map[string]any{"command": command},
		"tool_use_id":     "toolu_second_build",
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
