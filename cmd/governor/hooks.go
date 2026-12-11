package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peter3605/claude-governor/internal/signals"
	"github.com/peter3605/claude-governor/internal/transport"
)

// The lifecycle hooks (GOV-07, design.md sections 4.1 and 4.3).
//
// confirm, release and session are the other three quarters of the gate's job. The gate
// takes a tentative lease before a spawn; these bind it to the agent that resulted, return
// it when that agent stops, and tell the daemon when a whole session comes and goes.
//
// They are held to the same contract as the gate, because they run in the same place: a
// hook Claude Code is blocked on. Every path exits 0 inside the budget. A confirm that hangs
// is a session that hangs, and the fact that it would fail "safely" from the budget's point
// of view — the lease stays tentative and is reaped in 30 s — is no comfort to a user whose
// session has stopped.
//
// What is deliberately NOT here: any decision. Only the gate speaks to the model, and only
// to refuse. confirm and release say nothing on stdout at all; the diagnostics of all three
// go to stderr, which the user sees only when a hook fails (docs/hook-surface.md section 16).
//
// `session start` is the one exception, and it is narrow: on the first session after an
// install it prints a `systemMessage` object, which Claude Code renders to the PERSON and
// does not put in the model's context (GOV-22, section 16). That is still not a decision, and
// it happens exactly once per install — every later session start is silent again.

// hookBudget is the wall-clock allowance for one lifecycle hook, matching the gate's
// (design.md section 4.4).
//
// The gate's 100 ms is set by what a user will tolerate on a spawn, and nothing about these
// three makes a person more patient. Sharing the number also means one story cannot quietly
// regress the other's latency: the fail-open suite's ceiling covers all four commands.
const hookBudget = 100 * time.Millisecond

// hookRequest is the confirm, release and session messages of design.md section 7.
//
// One struct for three operations because they overlap almost entirely and the fields an
// operation does not use are simply omitted. The tags match section 7 exactly; the daemon
// decodes all three into its own loose request struct.
type hookRequest struct {
	V         int       `json:"v"`
	Op        string    `json:"op"`
	Principal principal `json:"principal"`
	Session   string    `json:"session"`

	// finish
	ToolUseID string `json:"tool_use_id,omitempty"`
	// HookEvent is PostToolUse or PostToolUseFailure, for the daemon's release log only
	// (GOV-B29, request.HookEvent).
	HookEvent string `json:"hook_event,omitempty"`

	// background, settle (GOV-B41): see the daemon's request struct for what each means.
	TaskID string   `json:"task_id,omitempty"`
	Ended  []string `json:"ended,omitempty"`

	// refused (GOV-B94): see the daemon's request struct.
	Refused  []string `json:"refused,omitempty"`
	PromptID string   `json:"prompt_id,omitempty"`

	// confirm
	Lease string `json:"lease,omitempty"`

	// confirm, release, background
	AgentID string `json:"agent_id,omitempty"`

	// release (GOV-B56): see the daemon's request struct.
	BackgroundAgent bool     `json:"background_agent,omitempty"`
	Running         []string `json:"running,omitempty"`

	// confirm, session start
	PID          int   `json:"pid,omitempty"`
	PIDStartedAt int64 `json:"pid_started_at,omitempty"`

	// session
	Action string `json:"action,omitempty"`
	Weight int    `json:"weight,omitempty"`
}

// hookAck is as much of a confirm, release or session reply as a hook needs to tell a
// daemon that acted from one that merely closed the connection. Nothing is acted on.
type hookAck struct {
	V      int    `json:"v"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason"`
	Lease  string `json:"lease"`
	InUse  int    `json:"in_use"`
}

// lifecyclePayload is the union of the SubagentStart, SubagentStop, SessionStart and
// SessionEnd payloads, as measured in docs/hook-surface.md sections 3, 4 and 5.
//
// Decoded loosely, like the gate's: a harness upgrade that renames a field must degrade to
// a thinner request, never to a failed hook.
type lifecyclePayload struct {
	SessionID string `json:"session_id"`
	// ToolUseID keys a Build lease. PostToolUse and PostToolUseFailure carry the SAME one
	// their PreToolUse did, measured in every pairing observed (docs/hook-surface.md sections
	// 19 and 25), so the release needs no correlation. The agent path differs: SubagentStart
	// carries no key.
	ToolUseID string `json:"tool_use_id"`
	// ToolName is read so that a PostToolUse for some other tool costs nothing.
	ToolName string `json:"tool_name"`
	// ToolResponse is decoded for one field. BackgroundTaskID is what separates a command
	// that FINISHED from one that is merely no longer being waited for, and it is the whole
	// reason this hook cannot simply release on every PostToolUse — see buildFinish.
	ToolResponse struct {
		BackgroundTaskID string `json:"backgroundTaskId"`
	} `json:"tool_response"`
	// AgentID is the agent being started or stopped — on these events it names the new
	// agent, not the caller as it does on PreToolUse (docs/hook-surface.md section 3).
	AgentID string `json:"agent_id"`
	// HookEventName is the fallback for which session action this is, when the subcommand
	// was invoked without one.
	HookEventName string `json:"hook_event_name"`
	// Prompt is UserPromptSubmit's text. It is read for one shape only: the
	// <task-notification> Claude Code submits when a main-thread background task ends
	// (hook-surface.md section 26).
	Prompt string `json:"prompt"`
	// BackgroundTasks is SubagentStop's list of live work (hook-surface.md sections 26 and
	// 29), decoded for three fields. It is read by release for one decision: whether the
	// stopping subagent is a BACKGROUND one, which lists itself here as type "subagent" and
	// whose tasks run on through the stop, or a foreground one, which does not and whose
	// tasks are killed (GOV-B56).
	BackgroundTasks []backgroundTask `json:"background_tasks"`
	// PromptID, Reason and ToolCalls are read by `refused` alone (GOV-B94, hook-surface.md
	// section 33). Interrupt carries the first two and names no call; PostToolBatch carries
	// the third, every call of the batch with its tool_use_id and its result.
	PromptID  string      `json:"prompt_id"`
	Reason    string      `json:"reason"`
	ToolCalls []batchCall `json:"tool_calls"`
}

// batchCall is one entry of a PostToolBatch payload's tool_calls. The response is kept raw: it
// is a string in every batch measured (hook-surface.md section 33.7), and decoding it as one
// would fail the whole payload on the day a version sends an object.
type batchCall struct {
	ToolName     string          `json:"tool_name"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolResponse json.RawMessage `json:"tool_response"`
}

// backgroundTask is one entry of a Stop or SubagentStop payload's background_tasks.
type backgroundTask struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

func runConfirm(_ []string, _ io.Writer, stderr io.Writer) int {
	return lifecycleHook(os.Stdin, stderr, transport.Dial{}, hookBudget, buildConfirm)
}

func runRelease(_ []string, _ io.Writer, stderr io.Writer) int {
	return lifecycleHook(os.Stdin, stderr, transport.Dial{}, hookBudget, buildRelease)
}

func runFinish(_ []string, _ io.Writer, stderr io.Writer) int {
	return lifecycleHook(os.Stdin, stderr, transport.Dial{}, hookBudget, buildFinish)
}

func runSettle(_ []string, _ io.Writer, stderr io.Writer) int {
	return lifecycleHook(os.Stdin, stderr, transport.Dial{}, hookBudget, buildSettle)
}

func runRefused(_ []string, _ io.Writer, stderr io.Writer) int {
	return lifecycleHook(os.Stdin, stderr, transport.Dial{}, hookBudget, buildRefused)
}

func runSession(args []string, stdout io.Writer, stderr io.Writer) int {
	action := ""
	if len(args) > 0 {
		action = args[0]
	}
	// The one-time notice (GOV-22) and the standing instruction (GOV-17) ride the SessionStart
	// registration that already exists rather than adding a hook, because a second
	// registration on the same event is a second thing to install, to diagnose and to remove
	// for a paragraph of text.
	//
	// It is gated on the explicit argument and not on the payload's hook_event_name, unlike
	// buildSession's fallback below. The two disagree on purpose: guessing the action wrong
	// there registers a session at its end and never drops it, which is a stranded lease,
	// whereas guessing wrong here shows a person a notice at the wrong moment. The stakes
	// are not the same, and reading stdin here would consume the payload the hook still
	// needs. install always writes the argument, and doctor checks that it did.
	if action == "start" {
		emitSessionStart(stdout, stderr)
	}
	return lifecycleHook(os.Stdin, stderr, transport.Dial{}, hookBudget, buildSession(action))
}

// builder turns a decoded hook payload into the request to send, or reports that there is
// nothing to send at all.
type builder func(p lifecyclePayload, diag io.Writer) (hookRequest, bool)

// buildConfirm binds a tentative lease to the agent that SubagentStart announced.
//
// It sends no lease ID because there is none to send: SubagentStart carries no tool_use_id
// and shares no per-spawn key with PreToolUse (docs/hook-surface.md section 3), so the
// daemon pairs this with the oldest unconfirmed tentative lease for the session. That is
// the design, not a fallback (design.md section 4.3).
//
// The two hazards this hook has to survive are both the daemon's to handle and both are
// measured facts rather than defensive coding — a resumed agent produces a second
// SubagentStart for an agent_id that already holds a lease, and a resumed subagent produces
// a confirm with no tentative lease waiting at all. Sending the same well-formed request
// either way is what lets the daemon be the single place those are decided.
func buildConfirm(p lifecyclePayload, diag io.Writer) (hookRequest, bool) {
	req := hookRequest{
		V: protocolVersion, Op: "confirm",
		Principal: localPrincipal(),
		Session:   p.SessionID,
		AgentID:   p.AgentID,
	}
	req.PID, req.PIDStartedAt = owningSessionPID(diag)
	return req, true
}

// buildRelease returns a lease at SubagentStop. It keys off agent_id, which that payload
// always carries, so it needs no correlation.
func buildRelease(p lifecyclePayload, _ io.Writer) (hookRequest, bool) {
	r := hookRequest{
		V: protocolVersion, Op: "release",
		Principal: localPrincipal(),
		Session:   p.SessionID,
		AgentID:   p.AgentID,
	}
	// A background subagent's SubagentStop lists the subagent itself among the session's
	// live tasks, and its own tasks beside it, still running: it has gone idle, and those
	// tasks will wake it (hook-surface.md section 29). A foreground subagent's does not list
	// itself, and its tasks are killed a moment later (section 26). The release still drops
	// the agent's own lease either way; what this decides is whether its backgrounded builds
	// go too (GOV-B56).
	for _, bt := range p.BackgroundTasks {
		switch {
		case bt.Type == "subagent" && bt.ID != "" && bt.ID == p.AgentID:
			r.BackgroundAgent = true
		case bt.Type != "subagent" && bt.Status == "running" && taskIDShaped(bt.ID):
			r.Running = append(r.Running, bt.ID)
		}
	}
	return r, true
}

// buildFinish returns a Build lease at PostToolUse, IF the command has actually finished.
//
// THE backgroundTaskId GUARD IS THE WHOLE FUNCTION, and it is a measured fact rather than
// caution. docs/hook-surface.md section 19 found PostToolUse on `Bash` wrong in both
// directions:
//
//   - ABSENT when the command errors. A failing `go build` — the normal state of a build
//     under development — emits no PostToolUse at all. It emits PostToolUseFailure instead,
//     with the same tool_use_id and no tool_response (hook-surface.md section 25), and this
//     same function handles it: install registers `finish` on both events (GOV-49). Before
//     that, the reaper collected every failed build at DefaultBuildTTL, and the session's own
//     retry was refused against its own leaked lease for up to five minutes. A failed command
//     has ended, so there is no backgroundTaskId to hold it for.
//   - PRESENT WHILE THE COMMAND IS STILL RUNNING when it was backgrounded (a launch receipt
//     ~50 ms in) or when it exceeded its timeout, after which the harness backgrounds it
//     rather than killing it. Both carry a backgroundTaskId. Section 19 found nothing that
//     fires when the work behind one ends. Section 26 (GOV-B41) re-measured with every
//     event registered and found what that probe had not listened for: a
//     <task-notification> prompt on the main thread, and SubagentStop killing a subagent's
//     tasks. buildSettle and the daemon's release handle those.
//
// So releasing on every PostToolUse would hand a slot back to a build that is still burning
// CPU, which is precisely the failure this governor exists to prevent. A lease held too long
// costs throughput and expires on its own; one released too early is the governor silently
// not governing. Those are not the same size of mistake. A backgrounded build is therefore
// only MARKED here (the `background` op), and released by its real end.
func buildFinish(p lifecyclePayload, diag io.Writer) (hookRequest, bool) {
	if p.ToolName != buildToolName {
		// The matcher should have kept these out, but a matcher is configuration and
		// configuration drifts. Answering here costs nothing and a stray registration on
		// every tool call must not put a socket round trip on every Read and Edit.
		return hookRequest{}, false
	}
	if p.ToolUseID == "" {
		event := p.HookEventName
		if event == "" {
			event = "PostToolUse"
		}
		fmt.Fprintf(diag, "governor finish: %s carried no tool_use_id; the lease will rely on its TTL\n", event)
		return hookRequest{}, false
	}
	if id := p.ToolResponse.BackgroundTaskID; id != "" {
		// Still running, so still held. What changes since GOV-B41 is that the lease is told
		// its task's name, so the end of that task can find it: see buildSettle.
		fmt.Fprintf(diag, "governor finish: %s is still running as background task %s; holding the lease\n",
			p.ToolUseID, id)
		return hookRequest{
			V: protocolVersion, Op: "background",
			Principal: localPrincipal(),
			Session:   p.SessionID,
			ToolUseID: p.ToolUseID,
			TaskID:    id,
			AgentID:   p.AgentID,
		}, true
	}
	return hookRequest{
		V: protocolVersion, Op: "finish",
		Principal: localPrincipal(),
		Session:   p.SessionID,
		ToolUseID: p.ToolUseID,
		HookEvent: p.HookEventName,
	}, true
}

// buildRefused reports a call refused permission, from the event Claude Code fires after the
// refusal (GOV-B94, design.md section 5.6h, hook-surface.md sections 33 and 33.7).
//
// PreToolUse fires before the permission decision, so the gate grants a build lease for a call
// that is then refused and never runs, and no post event follows. Three events do follow, one
// per kind of refusal, and this one hook is registered on all three:
//
//   - PermissionDenied, for the auto-mode classifier: the call's own tool_use_id.
//   - PostToolBatch, for every refusal in its batch, in a subagent too: each Bash call's
//     tool_use_id. The batch also lists calls that RAN, and that is safe because it fires only
//     once every PostToolUse hook of the batch has exited (section 33.7): the daemon releases
//     only a lease still in the foreground, which a call that ran no longer holds.
//   - Interrupt with reason permission_denied, for a main-thread prompt declined by hand: no
//     call at all, only the prompt_id the gate recorded on the leases of that prompt.
//
// It decides nothing and prints nothing on stdout. Everything that is not one of those three
// shapes is answered here, before any socket: a batch of Reads, an Interrupt for any other
// reason, a denial of some other tool.
func buildRefused(p lifecyclePayload, diag io.Writer) (hookRequest, bool) {
	req := hookRequest{
		V: protocolVersion, Op: "refused",
		Principal: localPrincipal(),
		Session:   p.SessionID,
		HookEvent: p.HookEventName,
	}
	switch p.HookEventName {
	case "PermissionDenied":
		if p.ToolName != buildToolName || p.ToolUseID == "" {
			return hookRequest{}, false
		}
		req.Refused = []string{p.ToolUseID}
	case "PostToolBatch":
		for _, c := range p.ToolCalls {
			if c.ToolName != buildToolName || c.ToolUseID == "" || backgroundReceipt(c.ToolResponse) {
				continue
			}
			if len(req.Refused) == maxEndedPerPrompt {
				break
			}
			req.Refused = append(req.Refused, c.ToolUseID)
		}
		if len(req.Refused) == 0 {
			return hookRequest{}, false
		}
	case "Interrupt":
		// Only a declined permission prompt ends a turn whose builds never ran. An Interrupt
		// for anything else, such as Esc while a build runs, is a command PostToolUseFailure
		// already reports.
		if p.Reason != "permission_denied" || p.PromptID == "" {
			return hookRequest{}, false
		}
		req.PromptID = p.PromptID
	default:
		fmt.Fprintf(diag, "governor refused: not registered for %q; nothing sent\n", p.HookEventName)
		return hookRequest{}, false
	}
	return req, true
}

// backgroundReceipt reports whether a batch call's response is a background launch's receipt,
// "Command running in background with ID: …" or a command moved there past its timeout.
//
// It is the belt to the daemon's braces. A launch's lease is marked background by finish before
// the batch fires, and then the daemon will not release it. The one case that order cannot
// cover is a finish that ran out of its 100 ms before the daemon marked the lease: this keeps
// the batch from cutting that running build. Skipping costs only this release, which the
// reaper and the TTL still make.
func backgroundReceipt(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.Contains(text, "in background with ID") || strings.Contains(text, "moved to the background")
	}
	var obj struct {
		BackgroundTaskID string `json:"backgroundTaskId"`
	}
	return json.Unmarshal(raw, &obj) == nil && obj.BackgroundTaskID != ""
}

// notificationTag opens the prompt Claude Code submits when a background task ends.
const notificationTag = "<task-notification>"

// maxEndedPerPrompt bounds how many tool_use_ids one prompt can release. Every notification
// measured arrived alone. The bound is there so that a pasted wall of text cannot become a
// request larger than the daemon's read limit.
const maxEndedPerPrompt = 32

// buildSettle reports main-thread background tasks that have ended, from UserPromptSubmit
// (GOV-B41, hook-surface.md section 26).
//
// When a main-thread background task exits, completed or failed, Claude Code submits a
// <task-notification> as a prompt, and UserPromptSubmit fires with it. The notification
// carries the ORIGINAL tool_use_id, which keys the lease exactly as PostToolUse does, so the
// release needs no correlation.
//
// It is one of three ways a backgrounded build ends, and the only one that needs a hook of
// its own. A subagent's tasks are killed at SubagentStop, which `release` already handles. Any
// task that has ended, by any route, also leaves a status line in its output file, which the
// reaper reads through lease.PIDLiveness. That file is the only signal for a subagent task
// that ends while the subagent works on, because its notification fires no hook. This hook
// remains because the notification is a surface Claude Code presents to hooks, and the file
// layout is not: the hook still works when CLAUDE_CODE_TMPDIR moves the files.
//
// Every other prompt is the common case and costs no socket round trip. A prompt is only a
// notification if it STARTS with the tag: a person quoting one in the middle of a message
// is not a task ending, and the daemon checks the session either way.
func buildSettle(p lifecyclePayload, diag io.Writer) (hookRequest, bool) {
	ended := notifiedToolUseIDs(p.Prompt)
	if len(ended) == 0 {
		return hookRequest{}, false
	}
	fmt.Fprintf(diag, "governor settle: task notification for %s\n", strings.Join(ended, ","))
	return hookRequest{
		V: protocolVersion, Op: "settle",
		Principal: localPrincipal(),
		Session:   p.SessionID,
		HookEvent: "UserPromptSubmit",
		Ended:     ended,
	}, true
}

// notifiedToolUseIDs returns the <tool-use-id> of every task notification in prompt, or nil
// when the prompt is not one. The format is hook-surface.md section 26.2's, verbatim:
//
//	<task-notification>
//	<task-id>bu0tx3h7t</task-id>
//	<tool-use-id>toolu_012EoxuPWZFQrYGYxjfBjMAH</tool-use-id>
//	...
func notifiedToolUseIDs(prompt string) []string {
	if !strings.HasPrefix(strings.TrimSpace(prompt), notificationTag) {
		return nil
	}
	const open, closing = "<tool-use-id>", "</tool-use-id>"
	var ids []string
	rest := prompt
	for len(ids) < maxEndedPerPrompt {
		i := strings.Index(rest, open)
		if i < 0 {
			break
		}
		rest = rest[i+len(open):]
		j := strings.Index(rest, closing)
		if j < 0 {
			break
		}
		if id := strings.TrimSpace(rest[:j]); id != "" && len(id) <= 128 {
			ids = append(ids, id)
		}
		rest = rest[j+len(closing):]
	}
	return ids
}

// buildSession registers or drops a whole session.
//
// The action comes from the command line, because that is how design.md section 4.1 wires
// it — `governor session start` and `governor session end` are two hooks pointing at one
// subcommand. The payload's hook_event_name is the fallback for an install that wired it
// without the argument, which is a real possibility once anyone edits their own settings:
// guessing wrong here would register a session at its end and never drop it.
func buildSession(action string) builder {
	return func(p lifecyclePayload, diag io.Writer) (hookRequest, bool) {
		if action == "" {
			switch p.HookEventName {
			case "SessionStart":
				action = "start"
			case "SessionEnd":
				action = "end"
			}
		}
		if action != "start" && action != "end" {
			fmt.Fprintf(diag, "governor session: no action (arg %q, hook_event_name %q)\n",
				action, p.HookEventName)
			return hookRequest{}, false
		}
		req := hookRequest{
			V: protocolVersion, Op: "session",
			Principal: localPrincipal(),
			Session:   p.SessionID,
			Action:    action,
		}
		if action == "start" {
			req.PID, req.PIDStartedAt = owningSessionPID(diag)
			// Every session's share is equal until max-min fair allocation lands
			// (design.md section 6.1). The field is carried now because a weight that
			// arrives after the wire format has shipped costs far more than one sent from
			// the start.
			req.Weight = 1
		}
		return req, true
	}
}

// owningSessionPID resolves the session process this hook belongs to, for the reaper.
//
// A zero PID means "unknown", and that is a deliberate answer rather than a failure: the
// daemon's PIDLiveness treats a lease with no owner as always alive and leaves it to its
// TTL, whereas a *wrong* owner — the shell that ran the hook, say — is reported dead within
// two seconds and takes a live agent's lease with it. Guessing is the expensive direction,
// so this never guesses.
func owningSessionPID(diag io.Writer) (int, int64) {
	// Bounded: this is a per-spawn path, and the walk reads the process table.
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()

	pid, started, ok := signals.OwningSession(ctx)
	if !ok {
		fmt.Fprintf(diag, "governor: no %s ancestor found; lease will rely on its TTL\n",
			signals.ClaudeProcessName)
		return 0, 0
	}
	if started.IsZero() {
		return pid, 0
	}
	return pid, started.Unix()
}

// lifecycleHook is the body of confirm, release and session.
//
// It is the gate's shape without the decision: same budget, same backstop, same silence on
// stdout. It returns the process exit code, which is always 0.
func lifecycleHook(stdin io.Reader, stderr io.Writer, dialer transport.Dialer, budget time.Duration, build builder) int {
	return withBudget(stderr, budget, func(diag io.Writer, clock *budgetClock) {
		var p lifecyclePayload
		if !decodePayload(stdin, diag, &p) {
			return
		}
		req, ok := build(p, diag)
		if !ok {
			return
		}
		var ack hookAck
		if !exchange(diag, dialer, clock.Deadline(), req, &ack) {
			return
		}
		if ack.V != protocolVersion {
			fmt.Fprintf(diag, "governor %s: daemon speaks protocol v%d, this binary speaks v%d\n",
				req.Op, ack.V, protocolVersion)
			return
		}
		fmt.Fprintf(diag, "governor %s: ok=%v reason=%q lease=%q in_use=%d\n",
			req.Op, ack.OK, ack.Reason, ack.Lease, ack.InUse)
	})
}

// budgetClock is the hook's wall-clock allowance, and the only thing in a hook body that is
// allowed to move.
//
// It moves for exactly one reason (GOV-08): the daemon has told the gate, on the socket,
// that it is parking the request and will answer within wait_ms. Until that line arrives
// the allowance is the 100 ms of design.md section 4.4, so every failure that does not
// involve a live daemon — no socket, no listener, a listener that accepts and never
// answers — still fails open on the same ceiling it always did. The extension is licensed
// by evidence, never by intent: asking for a wait does not buy one.
type budgetClock struct {
	mu       sync.Mutex
	deadline time.Time
	// moved carries one token per extension. Buffered and non-blocking, so an extension
	// never blocks the worker on the watchdog reading it.
	moved chan struct{}
}

func newBudgetClock(deadline time.Time) *budgetClock {
	return &budgetClock{deadline: deadline, moved: make(chan struct{}, 1)}
}

// Deadline is the instant the allowance currently expires.
func (b *budgetClock) Deadline() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deadline
}

// ExtendTo pushes the deadline out to t. It never pulls it in: a clock that could be
// shortened would be a second way to fail a spawn.
func (b *budgetClock) ExtendTo(t time.Time) {
	b.mu.Lock()
	if !t.After(b.deadline) {
		b.mu.Unlock()
		return
	}
	b.deadline = t
	b.mu.Unlock()
	select {
	case b.moved <- struct{}{}:
	default:
	}
}

// withBudget runs fn under a wall-clock budget and returns 0 whatever happens.
//
// This is invariant 1 made reusable. The work runs in a goroutine and the budget is
// enforced by the select rather than by fn's own deadlines: those are the real mechanism
// and cover every failure that has been thought of, while this covers the ones that have
// not, including the one nothing else can — a read of stdin that never returns because the
// harness did not close it, which happens before there is a socket to put a deadline on.
//
// There is deliberately no os.Exit here. An armed exit that a test forgets to disarm
// reports a pass for every test that never ran, which is a mistake this repo has already
// made once (GOV-02).
func withBudget(stderr io.Writer, budget time.Duration, fn func(diag io.Writer, clock *budgetClock)) int {
	start := time.Now()
	clock := newBudgetClock(start.Add(budget))

	// Diagnostics go through a writer that can be switched off, so that work still in
	// flight when the budget expires cannot write to stderr after this function has
	// returned and the caller has started reading it.
	diag := &cutoffWriter{w: stderr}
	defer diag.off()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			// A panic on the hot path is still a spawn that must proceed.
			if r := recover(); r != nil {
				fmt.Fprintf(diag, "governor: recovered: %v\n", r)
			}
		}()
		fn(diag, clock)
	}()

	for {
		deadline := clock.Deadline()
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-done:
			timer.Stop()
			return 0
		case <-clock.moved:
			// The daemon is parking the request. Re-arm on the new deadline.
			timer.Stop()
		case <-timer.C:
			// Re-read rather than trusting the fired timer: an extension racing the
			// expiry must win, because the alternative is failing open on a request the
			// daemon has already promised to answer.
			if clock.Deadline().After(deadline) {
				continue
			}
			// The allowance reported is the one that actually expired, which is the
			// original budget unless the daemon bought an extension by parking.
			fmt.Fprintf(diag, "governor: budget of %v expired, failing open\n",
				deadline.Sub(start).Round(time.Millisecond))
			return 0
		}
	}
}

// decodePayload reads one bounded hook payload from stdin into v.
func decodePayload(stdin io.Reader, diag io.Writer, v any) bool {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxPayload))
	if err != nil {
		fmt.Fprintf(diag, "governor: read stdin: %v\n", err)
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		fmt.Fprintf(diag, "governor: parse payload: %v\n", err)
		return false
	}
	return true
}

// exchange sends one request to the daemon and decodes one reply into out.
//
// Everything on the socket shares one deadline set inside the overall budget — one clock,
// because the session is blocked for the total rather than for any one step of it. The
// deadline goes on the connection as well as on the dial: a daemon that accepts and then
// never writes leaves a plain read blocked forever, and by then a connect-only deadline has
// already been satisfied.
//
// Every failure means the same thing to every caller — fail open — so they are reported to
// stderr and reduced to a single false.
func exchange(diag io.Writer, dialer transport.Dialer, deadline time.Time, req any, out any) bool {
	conn, r, err := dialAndSend(dialer, deadline, req)
	if err != nil {
		fmt.Fprintf(diag, "governor: %v\n", err)
		return false
	}
	defer conn.Close()
	if err := readLineInto(r, out); err != nil {
		fmt.Fprintf(diag, "governor: read response: %v\n", err)
		return false
	}
	return true
}

// dialAndSend opens the socket, writes one request, and returns the connection with the
// reader to take replies from. The connection deadline is set to the same instant as the
// dial's, and the caller closes the connection.
//
// It is split out of exchange for the gate alone (GOV-08): a parked acquire is answered
// twice, and only the gate has a reason to read a second line.
//
// The reader is returned rather than made per read, and that is load-bearing rather than
// tidy. A bufio.Reader fills from the socket in blocks, so reading the first line can
// easily pull the second into the buffer with it — the daemon's two writes are two syscalls
// but not necessarily two reads. A fresh reader for the second line would find that buffer
// discarded and block on a socket with nothing left to send, and the gate would sit there
// until its grace expired and then fail open. The failure is invisible in any test where
// the daemon is slow enough to send the lines separately, which is most of them.
//
// It returns an error rather than a bool because one of its failures is different from the
// others: errNoDaemon means nothing was listening, which is the only one a lazy start can
// do anything about (GOV-11). Every caller still treats them all the same way — fail open —
// and only the gate looks at which one it got.
func dialAndSend(dialer transport.Dialer, deadline time.Time, req any) (net.Conn, *bufio.Reader, error) {
	endpoint, err := transport.DefaultEndpoint()
	if err != nil {
		return nil, nil, fmt.Errorf("resolve endpoint: %w", err)
	}

	ioDeadline := deadline.Add(-ioMargin)

	ctx, cancel := context.WithDeadline(context.Background(), ioDeadline)
	defer cancel()

	conn, err := dialer.Dial(ctx, endpoint)
	if err != nil {
		// Wrapped, not replaced: the underlying error says whether the socket was absent,
		// refused or timed out, and that is what a person reads in the log.
		return nil, nil, fmt.Errorf("%w: dial %s: %v", errNoDaemon, endpoint, err)
	}

	if err := conn.SetDeadline(ioDeadline); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("set deadline: %w", err)
	}

	line, err := encodeRequest(req, ioDeadline)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("encode request: %w", err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("write request: %w", err)
	}
	return conn, bufio.NewReaderSize(io.LimitReader(conn, maxResponse), 4096), nil
}

// encodeRequest marshals one request and stamps it with deadline_ms, the wall-clock instant
// (Unix milliseconds) at which this client's socket gives up (GOV-B49).
//
// It exists for the daemon's log and nothing else. When a reply cannot be written because the
// client has hung up, the daemon can say whether the client had already passed its own
// deadline. If it had, the client has already failed open and the hang-up is expected. If it
// had not, the line is unexplained. The daemon cannot work this out from its own clock: a
// client's budget starts when its process starts, and on a loaded machine process start-up
// alone can spend most of the status line's 50 ms before the connection exists. An absolute
// instant is sent rather than a remaining duration because the two ends share one host clock
// (the endpoint is a local socket), and a duration would be stretched by however long the
// request sat unread.
//
// It is spliced into the marshalled object rather than declared on every request struct, so
// every client that goes through dialAndSend carries it and a new request type cannot forget
// it. Additive: an older daemon ignores the key, and nothing in a decision reads it.
func encodeRequest(req any, deadline time.Time) ([]byte, error) {
	line, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	n := len(line)
	if n < 2 || line[0] != '{' || line[n-1] != '}' {
		return line, nil
	}
	stamp := fmt.Sprintf(`"deadline_ms":%d}`, deadline.UnixMilli())
	if n == 2 {
		return append(line[:1], stamp...), nil
	}
	return append(append(line[:n-1], ','), stamp...), nil
}

// errNoDaemon reports that nothing was listening on the endpoint.
//
// It is deliberately narrow. A daemon that accepted the connection and then behaved badly —
// answered late, answered rubbish, answered in a protocol this binary does not speak — is
// NOT this error, because there is a daemon and starting a second one would be wrong. Only
// a failed dial says the socket has nobody behind it.
var errNoDaemon = errors.New("no daemon on the endpoint")

// readLineInto reads exactly one newline-terminated JSON line, bounded in both time (the
// connection deadline, set by the caller) and size (the limited reader it was built over).
//
// The reader is passed in rather than made here so that a caller reading two lines reads
// them from the same buffer. See dialAndSend.
func readLineInto(r *bufio.Reader, out any) error {
	line, err := r.ReadString('\n')
	if err != nil {
		// A reply with no trailing newline is still a reply if the daemon then closed the
		// connection; anything else — a deadline, a reset — is a failure.
		if err != io.EOF || len(line) == 0 {
			return err
		}
	}
	if err := json.Unmarshal([]byte(line), out); err != nil {
		return fmt.Errorf("malformed reply: %w", err)
	}
	return nil
}

// localPrincipal resolves who is asking, cheaply. USER, then the numeric uid — never
// user.Current(), which can reach a directory service, and nothing on this path may resolve
// a name (design.md section 4.4).
func localPrincipal() principal {
	u := os.Getenv("USER")
	if u == "" {
		u = strconv.Itoa(os.Getuid())
	}
	return principal{User: u}
}

// cutoffWriter forwards writes until off is called, then discards them.
//
// It exists so the fail-open path is race-free rather than merely fast: when the budget
// expires the hook returns while its worker may still be mid-write, and without this the
// worker would be writing to stderr as the caller reads it.
type cutoffWriter struct {
	mu   sync.Mutex
	w    io.Writer
	done bool
}

func (c *cutoffWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return len(p), nil
	}
	return c.w.Write(p)
}

func (c *cutoffWriter) off() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = true
}
