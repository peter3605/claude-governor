package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/lease"
)

// GOV-35: a serial agent loop is refused for capacity with "4/1 build slots held" and, as far
// as it can tell, nothing else running.
//
// THE CASE, FROM daemon.log. On 2026-12-05 at 12:04:12 the Earbrief loop's session 0a4c2e5b
// asked for its one subagent and was refused at slots=3.83/1: the budget was cut to 1, and
// session 95b77d36's backgrounded Heavy build (task bqwtuuk6o, 3.75 slots, released at
// 11:43:06 after 8m38s, and its next one at 12:10:52 after 7m52s) held the rest beside one
// other agent lease. The Heavy came in through the first-slot escape, which left the table over
// budget, so `t.weight < limit` shut the escape for every other session. The same shape is at
// 2026-12-02 13:51:07 (session 440ddf15, 3.91/1, behind session 11ec9b04's background Heavy).
// The loop runs one agent at a time and may not do a role's work inline, so each refusal ended
// the run.

const (
	earbriefLoop = "0a4c2e5b-480f-4af3-952a-6fe5bf7bbe07"
	heavyHolder  = "95b77d36-4837-4ffa-9aa7-1c95e6fcad89"
	otherAgents  = "2cbfeab8-5de6-434f-84b8-37fa7dbb0948"
)

func spawnFrom(session string, waitMS int) request {
	return request{V: protocolVersion, Session: session, Op: "acquire", Kind: "agent", Slots: 0.08, WaitMS: waitMS}
}

// earbriefDaemon is a daemon whose holders are all still running. The default PIDLiveness
// would find no task file for the backgrounded Heavy and, since GOV-35, reclaim it before the
// very decision under test.
func earbriefDaemon(buf *bytes.Buffer) *daemon {
	return newDaemonWithLeases(1, buf, lease.Options{Liveness: endedLiveness{}})
}

// earbriefTable builds the 12:04:12 table on a budget of 1: another session's backgrounded
// Heavy, admitted alone, and a third session's running subagent.
func earbriefTable(t *testing.T, d *daemon) {
	t.Helper()
	if _, ok := d.acquire(request{V: protocolVersion, Session: heavyHolder, Op: "acquire", Kind: "build",
		Class: "heavy", Slots: 3.75, ToolUseID: "toolu_heavy"}).(grantReply); !ok {
		t.Fatal("the Heavy was not admitted on an empty table; the replay proves nothing")
	}
	if !d.table.MarkBackground(heavyHolder, "toolu_heavy", "bqwtuuk6o", "") {
		t.Fatal("could not move the Heavy to the background")
	}
	d.table.Take(lease.Request{Session: otherAgents, Kind: lease.Agent, Weight: 0.08})
	if got := d.table.Slots(); got < 3.82 || got > 3.84 {
		t.Fatalf("table holds %.2f slots, want the log's 3.83", got)
	}
}

// Clause 3, the case itself: the loop's one Agent call is granted at once, not parked and not
// refused, and so is every later one as long as it still runs them one at a time.
func TestGOV35TheEarbriefLoopsSerialSpawnIsGranted(t *testing.T) {
	var buf bytes.Buffer
	d := earbriefDaemon(&buf)
	earbriefTable(t, d)

	for i := range 3 {
		reply := d.acquire(spawnFrom(earbriefLoop, 20000))
		g, ok := reply.(grantReply)
		if !ok {
			t.Fatalf("spawn %d of a serial loop was not granted at once beside another session's Heavy under a cut to 1: %T %+v\n%s",
				i+1, reply, reply, buf.String())
		}
		// Its subagent finishes before the loop asks for the next.
		if _, ok := d.table.Drop(g.Lease); !ok {
			t.Fatalf("spawn %d's lease %s is not in the table", i+1, g.Lease)
		}
	}
	if strings.Contains(buf.String(), "deny session="+earbriefLoop) {
		t.Errorf("the serial loop was refused:\n%s", buf.String())
	}
}

// The bound: the loop's SECOND concurrent agent is a fan-out and faces the full rule. Without
// this the rule would be "agents are never governed", not "a serial loop is never refused".
func TestGOV35ASecondConcurrentAgentIsStillRefused(t *testing.T) {
	var buf bytes.Buffer
	d := earbriefDaemon(&buf)
	earbriefTable(t, d)

	if _, ok := d.acquire(spawnFrom(earbriefLoop, 0)).(grantReply); !ok {
		t.Fatal("the loop's first agent was not granted")
	}
	if r, ok := d.acquire(spawnFrom(earbriefLoop, 0)).(refuseReply); !ok {
		t.Errorf("a second concurrent agent was admitted on a table over budget at %.2f/1", d.table.Slots())
	} else if r.Reason != "capacity" {
		t.Errorf("refused with reason %q, want capacity", r.Reason)
	}
}

// A serial agent is not put behind a waiter it would otherwise have to outlast. The head is a
// Heavy that does not fit; parking the loop's 0.08 behind it for wait_max and then refusing it
// is the refusal clause 3 removes, by the other door.
func TestGOV35ASerialSpawnIsNotQueuedBehindAHeavy(t *testing.T) {
	var buf bytes.Buffer
	d := newDaemon(4, &buf)
	d.table.Acquire(lease.Request{Session: "holder", Kind: lease.Build, Weight: 3.5, ToolUseID: "holder-1"}, 4)
	d.table.Acquire(lease.Request{Session: "big", Kind: lease.Build, Weight: 0.08, ToolUseID: "big-0"}, 4)
	big := &waiter{session: "big", req: lease.Request{Session: "big", Kind: lease.Build, Weight: 3.75, ToolUseID: "big-1"}, granted: make(chan lease.Lease, 1)}
	d.waits.enqueue(big)
	d.pump()
	if len(big.granted) != 0 {
		t.Fatal("the head waiter fitted; there is no queue to test against")
	}

	if _, ok := d.acquire(spawnFrom(earbriefLoop, 20000)).(grantReply); !ok {
		t.Errorf("a serial spawn was held behind a Heavy at the head of the queue:\n%s", buf.String())
	}
}

// endedLiveness reports the sessions in dead as ended and everything else as running.
type endedLiveness struct{ dead map[string]bool }

func (e endedLiveness) Alive(l lease.Lease) bool   { return !e.dead[l.Session] }
func (e endedLiveness) Working(l lease.Lease) bool { return false }

// Clause 2: a slot held by a session that has ended is reclaimed BEFORE the decision, not on
// the reaper's next tick. The asker is a build, not an agent, so the serial-agent rule cannot
// be what admits it: only the reclaim can.
func TestGOV35AStaleHolderIsReclaimedBeforeADecision(t *testing.T) {
	var buf bytes.Buffer
	live := endedLiveness{dead: map[string]bool{}}
	d := newDaemonWithLeases(1, &buf, lease.Options{Liveness: live})
	d.table.StartSession(lease.Session{ID: heavyHolder, PID: 4242, StartedAt: time.Now()})
	if _, ok := d.acquire(request{V: protocolVersion, Session: heavyHolder, Op: "acquire", Kind: "build",
		Class: "heavy", Slots: 3.75, ToolUseID: "toolu_heavy"}).(grantReply); !ok {
		t.Fatal("the Heavy was not admitted on an empty table")
	}
	// Its session dies between reaper ticks: no SessionEnd, no PostToolUse.
	live.dead[heavyHolder] = true

	reply := d.acquire(request{V: protocolVersion, Session: earbriefLoop, Op: "acquire", Kind: "build",
		Class: "medium", Slots: 1, ToolUseID: "toolu_medium", WaitMS: 20000})
	if _, ok := reply.(grantReply); !ok {
		t.Fatalf("a build was decided against a dead session's 3.75 slots: %T %+v\n%s", reply, reply, buf.String())
	}
	if !strings.Contains(buf.String(), "before a decision") || !strings.Contains(buf.String(), "by=reaper:session-dead") {
		t.Errorf("the reclaim is not in the daemon log:\n%s", buf.String())
	}
}

// And a live holder is not reclaimed: the refusal still happens, and still says who.
func TestGOV35ALiveHolderIsNotReclaimed(t *testing.T) {
	var buf bytes.Buffer
	d := newDaemonWithLeases(1, &buf, lease.Options{Liveness: endedLiveness{dead: map[string]bool{}}})
	d.table.StartSession(lease.Session{ID: heavyHolder, PID: 4242, StartedAt: time.Now()})
	d.acquire(request{V: protocolVersion, Session: heavyHolder, Op: "acquire", Kind: "build",
		Class: "heavy", Slots: 3.75, ToolUseID: "toolu_heavy"})

	if _, ok := d.acquire(request{V: protocolVersion, Session: earbriefLoop, Op: "acquire", Kind: "build",
		Class: "medium", Slots: 1, ToolUseID: "toolu_medium"}).(refuseReply); !ok {
		t.Error("a build was admitted beside a live session's over-budget Heavy")
	}
	if strings.Contains(buf.String(), "before a decision") {
		t.Errorf("a live holder was reaped:\n%s", buf.String())
	}
}

// Clause 1: the reason text names who holds each slot — session, what, and for how long — as
// the gate decodes it off the wire.
func TestGOV35TheRefusalNamesWhoHoldsTheSlots(t *testing.T) {
	var buf bytes.Buffer
	d := earbriefDaemon(&buf)
	earbriefTable(t, d)
	d.table.Take(lease.Request{Session: earbriefLoop, Kind: lease.Agent, Weight: 0.08})

	r, ok := d.acquire(spawnFrom(earbriefLoop, 0)).(refuseReply)
	if !ok {
		t.Fatal("a fan-out beside an over-budget table was not refused")
	}
	if len(r.Holders) != 3 {
		t.Fatalf("the refusal names %d holders, want the 3 the table holds: %+v", len(r.Holders), r.Holders)
	}
	if h := r.Holders[0]; h.Session != heavyHolder || h.Kind != "build" || h.Class != "heavy" || h.Task != "bqwtuuk6o" || h.Own {
		t.Errorf("the heaviest holder is %+v, want session 95b77d36's background Heavy", h)
	}

	wire, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var resp acquireResponse
	if err := json.Unmarshal(wire, &resp); err != nil {
		t.Fatal(err)
	}
	text := denyReason(resp, intent{kind: "spawn"})
	for _, want := range []string{
		"Held by: session 95b77d36's heavy build, background task bqwtuuk6o, 0s",
		"session 2cbfeab8's agent, 0s",
		"this session's agent, 0s",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the refusal does not say %q:\n%s", want, text)
		}
	}
}

// The phrase for each holder shape, and the cap on how many a refusal prints.
func TestGOV35HolderPhrases(t *testing.T) {
	for _, c := range []struct {
		h    holderInfo
		want string
	}{
		{holderInfo{Session: heavyHolder, Kind: "build", Class: "heavy", Task: "bqwtuuk6o", AgeS: 518},
			"session 95b77d36's heavy build, background task bqwtuuk6o, 8m38s"},
		{holderInfo{Session: earbriefLoop, Own: true, Kind: "agent", Agent: "aeca74670b501a296", AgeS: 45},
			"this session's agent aeca7467, 45s"},
		{holderInfo{Session: "", Kind: "build", AgeS: 3},
			"session unknown's build, 3s"},
	} {
		if got := holderPhrase(c.h); got != c.want {
			t.Errorf("holderPhrase(%+v) = %q, want %q", c.h, got, c.want)
		}
	}

	if holdersClause(nil) != "" {
		t.Error("a refusal with no holders named some")
	}
	many := make([]holderInfo, 7)
	for i := range many {
		many[i] = holderInfo{Session: otherAgents, Kind: "agent"}
	}
	if got := holdersClause(many); !strings.HasSuffix(got, "; 3 more. ") {
		t.Errorf("seven holders render as %q, want four named and \"3 more\"", got)
	}
}
