package lease

import "testing"

// GOV-35: an agent spawn from a session holding no agent lease is admitted whatever the table
// holds (serialAgentLocked). These pin the rule and its bound at the level of the table; the
// daemon-level replay of the Earbrief case is cmd/governor/serialagent_test.go.

func agentFor(session string) Request {
	return Request{Session: session, Kind: Agent, Weight: 0.08}
}

// The case: another session's Heavy came in through the first-slot escape under a cut to 1,
// so the table is over budget and the escape is shut. A session holding nothing asks for one
// subagent.
func TestASerialAgentIsAdmittedBesideAnOverBudgetHeavy(t *testing.T) {
	tbl := NewTable(Options{})
	if _, ok := tbl.Acquire(heavyFor("holder", "1"), 1); !ok {
		t.Fatal("the Heavy was not admitted on an empty table")
	}
	if _, ok := tbl.Acquire(agentFor("loop"), 1); !ok {
		t.Fatalf("a serial agent was refused at %.2f/1", tbl.Slots())
	}
	if !tbl.Fits(agentFor("other-loop"), 1) {
		t.Error("the advice and the gate disagree: Fits refused a serial agent Acquire would admit")
	}
}

// The bound: one agent lease per session. Its second concurrent agent is a fan-out and faces
// the full rule, so on an over-budget table it is refused.
func TestASecondConcurrentAgentFacesTheFullRule(t *testing.T) {
	tbl := NewTable(Options{})
	tbl.Acquire(heavyFor("holder", "1"), 1)
	if _, ok := tbl.Acquire(agentFor("loop"), 1); !ok {
		t.Fatal("the first agent was refused")
	}
	if _, ok := tbl.Acquire(agentFor("loop"), 1); ok {
		t.Errorf("a second concurrent agent was admitted at %.2f/1", tbl.Slots())
	}
	if got := tbl.Refusal(agentFor("loop"), 1); got != "capacity" {
		t.Errorf("Refusal = %q, want capacity", got)
	}
}

// A session holding a BUILD is still serial in agents: the build is gated as a build, and the
// subagent's own cost is its 0.08.
func TestASessionHoldingABuildStillGetsItsSerialAgent(t *testing.T) {
	tbl := NewTable(Options{})
	tbl.Acquire(heavyFor("loop", "1"), 1)
	if _, ok := tbl.Acquire(agentFor("loop"), 1); !ok {
		t.Errorf("a session holding its own build was refused its one agent at %.2f/1", tbl.Slots())
	}
}

// A spawn that names no weight contends for a whole slot (normalWeight), the claim of an older
// gate. The rule's safety argument is the 0.08, so it does not extend to that.
func TestAWeightlessSpawnGetsNoSerialPass(t *testing.T) {
	tbl := NewTable(Options{})
	tbl.Acquire(heavyFor("holder", "1"), 1)
	if _, ok := tbl.Acquire(Request{Session: "old-gate", Kind: Agent}, 1); ok {
		t.Errorf("a whole-slot spawn was admitted at %.2f/1 by the serial-agent rule", tbl.Slots())
	}
}

// A build is never a serial agent, whatever it weighs.
func TestABuildIsNeverASerialAgent(t *testing.T) {
	tbl := NewTable(Options{})
	tbl.Acquire(heavyFor("holder", "1"), 1)
	if tbl.SerialAgent(Request{Session: "s", Kind: Build, Weight: 0.08}) {
		t.Error("a build was read as a serial agent")
	}
	if !tbl.SerialAgent(agentFor("s")) {
		t.Error("a session's first sub-slot agent was not read as serial")
	}
}
