package lease

import (
	"testing"
	"time"
)

// GOV-B78: under a cut, a build run inside a subagent could never take GOV-34's first-slot
// escape, because the session's own agent leases counted as "holding".
//
// The measured shape, from StepStool's agent loop on 2026-12-02: the clock cut had halved the
// budget to 1, the session held confirmed Agent leases for the subagents doing its work (0/1
// build slots held, 2 agents), and one of those subagents asked for a Heavy build. A subagent's
// Bash call carries the parent's session_id (docs/hook-surface.md §2, probe payload), so the
// build and the agent leases belong to the same session. A Heavy build weighs 3.75 and never
// fits 1, so the escape is the only way in, and it was shut by the session's own ~0.16 of
// agents. Nothing but the machine cooling fully could change the answer: a deadlock.

// agentSlots is one subagent spawn: budget.AgentWeight, ~0.08 slots. Spelled out for the same
// reason heavy is: internal/lease keeps no dependency on internal/budget.
const agentSlots = 0.08

// confirmedAgent takes and confirms one Agent lease for session, as SubagentStart would.
func confirmedAgent(t *testing.T, tbl *Table, session, agentID string, limit int) {
	t.Helper()
	l, ok := tbl.Acquire(Request{Session: session, Kind: Agent, Weight: agentSlots}, limit)
	if !ok {
		t.Fatalf("agent %s for %s was refused; the test proves nothing", agentID, session)
	}
	if _, ok := tbl.Confirm(session, l.ID, agentID, 0, time.Time{}); !ok {
		t.Fatalf("agent %s for %s could not be confirmed", agentID, session)
	}
}

// The incident, at the level of the rule. Fits is asserted beside Acquire because the advisory
// tool and the gate both read fitsLocked, and they must give the same answer (GOV-16).
func TestASessionHoldingOnlyItsSubagentsTakesItsFirstBuildUnderACut(t *testing.T) {
	const cut = 1
	tbl := NewTable(Options{})
	confirmedAgent(t, tbl, "loop", "ag_1", cut)
	confirmedAgent(t, tbl, "loop", "ag_2", cut)

	req := heavyFor("loop", "1")
	if !tbl.Fits(req, cut) {
		t.Error("Fits refused a Heavy build for a session holding only its own subagents' agent leases")
	}
	if r := tbl.Refusal(req, cut); r != "" {
		t.Errorf("Refusal = %q for the same request; want admitted", r)
	}
	if _, ok := tbl.Acquire(req, cut); !ok {
		t.Fatalf("a session holding no build was refused its first build under a cut to %d, "+
			"because its own subagents' agent leases (%.2f slots) counted as holding: the GOV-B78 deadlock",
			cut, 2*agentSlots)
	}
}

// The first trap: whose were the "2 agents"? If one belonged to another session, the asking
// session still held its own subagent's lease, and the answer must be the same.
func TestTheEscapeIgnoresAgentLeasesWhoeverHoldsThem(t *testing.T) {
	const cut = 1
	tbl := NewTable(Options{})
	confirmedAgent(t, tbl, "loop", "ag_1", cut)
	confirmedAgent(t, tbl, "other", "ag_2", cut)

	if _, ok := tbl.Acquire(heavyFor("loop", "1"), cut); !ok {
		t.Error("a session holding one subagent and no build was refused its first build under a cut")
	}
}

// The bound, unchanged. A session that already holds a BUILD has had its first slot, so its
// second faces the full rule — agents or no agents.
func TestASessionHoldingABuildStillGetsNoSecondEscape(t *testing.T) {
	const cut = 1
	tbl := NewTable(Options{})
	confirmedAgent(t, tbl, "loop", "ag_1", cut)
	if _, ok := tbl.Acquire(heavyFor("loop", "1"), cut); !ok {
		t.Fatal("the first escape was refused; the rest of this test is meaningless")
	}
	if _, ok := tbl.Acquire(heavyFor("loop", "2"), cut); ok {
		t.Error("a session holding a build took a second over-budget build: one escape per session")
	}
	if _, ok := tbl.Acquire(heavyFor("another", "1"), cut); ok {
		t.Error("a second session escaped while one escape was outstanding: one over-budget lease at a time")
	}
}

// The `t.weight < limit` half, unchanged. A budget that is already full leaves no room, and
// waiting genuinely works there, so the escape must not fire for a session whose holdings are
// only agents any more than for one holding nothing at all.
func TestAFullBudgetStillShutsTheEscapeForASessionOfAgents(t *testing.T) {
	const cut = 1
	tbl := NewTable(Options{})
	if _, ok := tbl.Acquire(buildFor("holder", "1"), cut); !ok {
		t.Fatal("the holder could not take the one slot")
	}
	confirmedAgent(t, tbl, "loop", "ag_1", 4) // spawned before the cut, so it fit then
	if _, ok := tbl.Acquire(heavyFor("loop", "1"), cut); ok {
		t.Errorf("a build escaped onto a table at %.2f of %d: the escape needs headroom", tbl.Slots(), cut)
	}
}
