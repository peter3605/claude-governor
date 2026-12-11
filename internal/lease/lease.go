// Package lease holds the lease table: one entry per subagent slot, tentative until the
// spawn is confirmed, reclaimed by TTL or by the death of its owner.
//
// The seam (design.md section 12.1) is Liveness. v1 answers "is the holder still alive?"
// from the owning PID and its start time, which is correct and free on one machine. A
// tier-two broker cannot see another host's processes and would answer from a heartbeat
// instead, behind this same interface.
package lease

import "time"

// State is where a lease is in the lifecycle of section 4.3.
type State int

const (
	// Tentative is a lease granted at PreToolUse, before the spawn has happened. It may
	// never be confirmed: the user can decline the permission prompt or interrupt the turn.
	Tentative State = iota
	// Confirmed is a lease bound to a live agent at SubagentStart.
	Confirmed
)

// Kind is what a lease was taken for, and it decides the whole of its lifecycle.
//
// The two are not variations on one thing. An Agent lease is tentative until SubagentStart
// confirms it and is released by SubagentStop, correlated per-session FIFO because
// SubagentStart carries no key. A Build lease is born confirmed — nothing announces that a
// command started — is keyed exactly by tool_use_id, and is released by a PostToolUse that
// may never arrive (design.md section 5.6, hook-surface.md section 19).
type Kind int

const (
	// Agent is a subagent spawn: the Agent, Task or SendMessage path.
	Agent Kind = iota
	// Build is a build-shaped Bash command, as decided gate-side by internal/classify.
	Build
)

func (k Kind) String() string {
	if k == Build {
		return "build"
	}
	return "agent"
}

// Lease is one holding against the budget.
//
// WEIGHT IS WHY THIS IS NOT A COUNT. Phase 0 measured a subagent's marginal cost at +0.098
// cores median while a Heavy build peaks at 4.5, and a table that counted both as "one slot"
// would be repeating the exact error the pivot exists to correct (design.md section 5.2).
// So the budget is an integer number of SLOTS, one slot being one Medium build, and a lease
// carries a fractional weight against it. See budget.WeightOf.
type Lease struct {
	ID      string
	Session string
	Kind    Kind
	State   State
	Depth   int
	// Weight is how much of the budget this lease holds, in slots.
	Weight float64
	// Class is the gate's cost class for a Build lease ("medium", "heavy"), carried only so
	// a release can be logged against it (GOV-B29). Nothing decides anything on it; Weight
	// is what admission reads. Empty on an Agent lease and from a gate that sends none.
	Class string
	// ToolUseID is the PreToolUse key a Build lease is released by. Empty on an Agent
	// lease, whose SubagentStart carries no such key and must be correlated FIFO instead.
	ToolUseID string
	// Caller is the subagent whose Bash call took this Build lease, or empty when the main
	// thread did (GOV-B91). It names which transcript the call's tool_result is written to:
	// a subagent's calls land in its own file, not the session's. Liveness reads it there to
	// see a refused command, one that never ran and raises no post event (hook-surface.md
	// section 32). It is NOT AgentID, for BackgroundAgent's reason: a build is not an agent.
	// Empty on every Agent lease.
	Caller string
	// PromptID is the prompt_id of the PreToolUse that took this Build lease (GOV-B94), or
	// empty from a gate that predates the field. A hand-declined permission prompt fires an
	// Interrupt that names the prompt and no call (hook-surface.md section 33.3), and the
	// decline ends that prompt's turn, so ReleasePrompt finds the main thread's foreground
	// builds by it. A subagent's call carries its parent prompt's prompt_id too (section
	// 33.7), which is why Caller is checked beside it. Empty on every Agent lease.
	PromptID string
	// BackgroundTask is the harness's task ID for a Build lease whose command was moved to
	// the background, either by run_in_background or by passing its timeout (GOV-B41). It is
	// set by MarkBackground from the PostToolUse that carried tool_response.backgroundTaskId,
	// and it is what the reaper's Liveness and a refusal find the lease by. Empty while the
	// command runs in the foreground, and on every Agent lease.
	BackgroundTask string
	// BackgroundAgent is the subagent that backgrounded the command, or empty when the main
	// thread did. It is NOT AgentID: that field indexes an Agent lease for SubagentStop's
	// release, and a build is not an agent. It is kept apart because the two end differently.
	// A foreground subagent's background tasks are killed when it stops (hook-surface.md
	// section 26), a background subagent's run on through its idle stops (section 29), and
	// the main thread's are reported by a task notification.
	BackgroundAgent string
	GrantedAt       time.Time
	// RenewedAt is when the reaper last renewed this Agent lease at its TTL because its
	// subagent was still working (GOV-B50), or zero if it never has been. Liveness.Working
	// asks for transcript activity since this, or since GrantedAt before the first renewal,
	// so a subagent that has stopped writing stops being renewed. On a backgrounded Build
	// lease it is when the reaper last renewed it because its task was still running
	// (GOV-B43); nothing reads it there except to name a release at the ceiling.
	RenewedAt time.Time
	// LapsedAt is set on an Agent lease that Confirm reinstated after its tentative lease had
	// already been reaped (GOV-B55, design.md section 5.6f): it is when that tentative lease
	// lapsed. Zero on every lease confirmed on time. Carried so the daemon can say so.
	LapsedAt time.Time
	// Resume is the agent_id a SendMessage resume targets, set on the tentative lease the
	// gate took for it (GOV-B56, design.md section 5.6g). Confirm binds such a lease to that
	// agent's SubagentStart and to nothing else, and FIFO passes over it, because it was
	// admitted for one particular subagent. Empty on every Agent-tool spawn, and from a gate
	// that predates the field.
	Resume string
	// Woken is set on an Agent lease that Confirm minted for a subagent this table had
	// already governed and whose lease was gone: a background subagent woken by its own task
	// after its SubagentStop released it (GOV-B56, design.md section 5.6g). Carried so the
	// daemon can say so.
	Woken        bool
	ExpiresAt    time.Time
	AgentID      string
	OwnerPID     int
	OwnerStarted time.Time
}

// Liveness answers whether the holder of a lease is still running.
//
// It is consulted by the reaper, never by the gate, so it may be slower than the hot path
// allows. An implementation that cannot tell MUST report alive: reaping a live agent's
// lease double-counts the budget, while keeping a dead one costs a slot for one TTL.
type Liveness interface {
	Alive(l Lease) bool
	// Working reports POSITIVE evidence that a confirmed Agent lease's subagent is still
	// running, and is asked only when that lease reaches its TTL (GOV-B50, design.md section
	// 5.6e). A true answer renews the lease for another TTL; anything else lets the TTL reap
	// it exactly as before.
	//
	// ITS UNCERTAIN ANSWER IS THE OPPOSITE OF ALIVE'S, and for the same reason. Alive can only
	// shorten a lease's life, so doubt resolves to "alive"; Working can only lengthen it, so
	// doubt resolves to "not working". Either way, not knowing costs what it cost before.
	Working(l Lease) bool
}

// Released is a lease that has just left the table, and when and why.
//
// IT EXISTS SO THE DAEMON CAN LOG A RELEASE (GOV-B29). Every path that removes a lease
// returns one, rather than the table logging itself: the table holds its lock while it
// drops, and the log is a file write that belongs after the reply, outside any lock.
type Released struct {
	Lease
	// At is when the table dropped it, on the table's own clock, so that held time is
	// At - GrantedAt with both ends from the same source.
	At time.Time
	// Why is set by the reaper only: "expired", "ceiling" (a backgrounded build renewed while
	// its task ran, until DefaultBackgroundBuildCeiling), "session-dead", "owner-dead" or
	// "task-ended" or "refused" (a foreground build whose call was refused permission, so it
	// never ran: GOV-B91). The other
	// paths are named by their caller, which knows which hook it is answering.
	Why string
}

// Held is how long the lease was held.
func (r Released) Held() time.Duration { return r.At.Sub(r.GrantedAt) }
