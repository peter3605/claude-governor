# claude-governor — design

**Status:** shipped, and public since v0.1.1 (Homebrew tap and plugin marketplace). The current
release is the newest entry in `CHANGELOG.md`, and this file's last revision is in its git
history. **Owner:** Peter.
**Scope:** tier one (one machine) is built, and is what this document specifies. Tier two is
designed, seamed for, and not built — see section 12.

A machine-wide admission controller for the expensive work Claude Code sessions launch: builds
and test runs first, subagent spawns second. One daemon holds the CPU budget for the whole
laptop, counted in build slots; every gated tool call asks it before it runs, and a session that
wants to plan ahead is told a number instead of guessing one.

This document is the spec a session implements from. Where it says MUST, treat it as an
invariant and write a test for it. The hook surface it builds on is **confirmed** against
Claude Code 2.1.263 — see §10 for the conclusions and
[hook-surface.md](hook-surface.md) for the raw evidence. §10.3 lists what remains unmeasured;
a session that needs one of those MUST measure it first rather than assuming.

---

## 1. Problem

Several Claude Code sessions running at once on a fanless MacBook Air saturate the machine,
and every session degrades together — including the one being watched.

**The load is builds and test runs, not the sessions or their subagents.** This was measured,
not assumed (GOV-03, [phase-0-findings.md](phase-0-findings.md)). Over four days of traces,
47.5% of all Claude-attributable CPU came from child processes — compilers, test binaries,
package managers — and it arrived in 9.1% of the seconds, peaking at 7.8 of 8 cores. Session
and subagent processes are small and steady by comparison: a live subagent adds about a tenth
of a core at the median and a fifth at p99. Many of those builds are *launched* by subagents,
which is why limiting subagents feels like it should help, and why this project first set out
to count them. GOV-03 is what showed that to be the wrong control variable: a budget of four
agents caps under one core, while the quantity that reaches 7.8 cores arrives through `Bash`
and is not capped at all.

**So the rationed quantity is build and test concurrency, counted in slots.** One slot is one
ordinary (Medium) build; a heavier build weighs more than one slot. A `Bash` call takes a lease
only when it is build-shaped (§5.5). Subagent spawns still take a lease, weighted at their
measured cost of about 0.08 slots, so a wide fan-out is still governed without being mistaken
for the thing that saturates the machine (§4, §5.2, `internal/budget/weight.go`).

The obvious fix is a fixed cap, `slots = cores - 2`. Claude Code's own Workflow tool already
does exactly this internally for agents (`min(16, cores - 2)`). It is wrong here in both
directions:

- **Load is bimodal.** In most seconds no build is running at all and a constant is too
  stingy; when three builds start together, each can take several cores and the same
  constant is far too generous.
- **The chassis is fanless.** Sustained multicore load thermally throttles within roughly
  two to four minutes. A cap tuned on a cool machine is the wrong cap on a warm one.

**Therefore:** the budget — how many slots may be held at once, across every session on the
machine — is the output of a feedback controller that reads run-queue depth, not a configured
constant (§5.2). The enforcement layer reads whatever the controller currently says.

### Non-goals

- Not a scheduler. It never reorders, queues, or launches work itself.
- Not a permission system. It has an opinion about *how many*, never about *whether it is safe*.
- Not cross-machine *in v1*. CPU does not aggregate across hosts, so multi-host CPU
  governance is N copies of this design. What a second tier governs is a different resource
  — tokens, spend, rate limit — and section 12 specifies it.
- Never kills running work, build or subagent. A smaller budget only starves new grants. See
  §3, invariant 5.

---

## 2. Architecture

```
  sessions                hook gate                 broker (governord)
  ┌──────────┐         ┌───────────────┐         ┌────────────────────────┐
  │ session A│────────▶│ governor gate │────────▶│  lease table           │
  │ session B│────────▶│               │◀────────│  control loop (AIMD)   │
  │ session C│────────▶│ fails OPEN    │  grant  │  fair-share allocator  │
  └──────────┘         └───────────────┘         └────────────────────────┘
                                                            ▲
                                              ┌─────────────┴─────────────┐
                                              │ sampler, 1 Hz             │
                                              │ cpu · runqueue · thermal  │
                                              │ memory · process-tree cost│
                                              └───────────────────────────┘
```

Four components, one binary.

| Component | Runs as | Lifetime |
|---|---|---|
| `governord` | `governor daemon` | long-lived, one per machine, lazily started by the gate |
| gate | `governor gate` | one process per gated tool call — every `Bash` call and every subagent spawn (§4.1) — milliseconds |
| lifecycle hooks | `governor confirm` · `release` · `finish` · `session` | one process per subagent start or stop, `Bash` completion, or session start or end |
| MCP server | `governor mcp` | stdio child of each Claude Code session |

**Language: Go.** The gate runs on *every* gated tool call — every `Bash` call, not only the
build-shaped ones, plus every subagent spawn — inside a hook Claude Code is blocked on. A Node or Python entry point pays 30–50 ms of interpreter startup per call; a
static Go binary pays about two. Go also cross-compiles to one file with no runtime to
install, which is the whole distribution story. `gopsutil` covers process and CPU
introspection. The single native piece is a small cgo/Swift shim for
`ProcessInfo.thermalState` (§5.3).

---

## 3. Invariants

These are the properties that make the thing usable rather than a liability. Each one gets
a test.

1. **The gate fails open.** If the daemon is unreachable, wedged, or slower than the connect
   deadline, the gate exits 0 and the tool call proceeds ungoverned. A broken governor MUST
   never brick a session. Build and test this before anything else.
2. **Leases expire on their own.** Every lease carries a TTL and an owning PID, and a reaper
   drops both. Assume the stop hooks never fire; leaks are the default outcome, not the edge
   case.
3. **The grant path is silent.** On a grant the gate exits 0 with empty stdout. It MUST NOT
   emit `permissionDecision: "allow"` — that suppresses the user's own permission prompts as
   a side effect, trading a security regression for nothing.
4. **The budget never reaches zero.** `B_min = 1`. A machine under thermal duress still makes
   progress, one build at a time.
5. **Shrinking the budget never kills running work.** Cutting a build or a subagent mid-task
   discards everything it has already spent. Starve new grants; let running ones finish.
6. **Every live session is guaranteed one slot** before any session gets a second.
7. **Install is reversible and idempotent.** Running install twice changes nothing the
   second time; uninstall leaves no file, hook, setting or process behind. Anything the
   installer writes into the user's config is backed up first and restorable exactly.
8. **A version mismatch degrades, it never deadlocks.** Every protocol message carries a
   version. A daemon that does not understand a gate's version says so, and the gate
   treats that reply exactly like an unreachable daemon — it fails open.

---

## 4. The gate

### 4.1 Hook wiring

```jsonc
// hooks/hooks.json
{
  "hooks": {
    "PreToolUse":    [{ "matcher": "Agent|Task|SendMessage|Bash",
                        "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor gate",
                                    "timeout": 30 }] }],
    "PostToolUse":   [{ "matcher": "Bash",
                        "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor finish" }] }],
    "PostToolUseFailure": [{ "matcher": "Bash",
                        "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor finish" }] }],
    "UserPromptSubmit": [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor settle" }] }],
    "SubagentStart": [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor confirm" }] }],
    "SubagentStop":  [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor release" }] }],
    "SessionStart":  [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor session start" }] }],
    "SessionEnd":    [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor session end" }] }],
    "PermissionDenied": [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor refused" }] }],
    "PostToolBatch": [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor refused" }] }],
    "Interrupt":     [{ "hooks": [{ "type": "command",
                                    "command": "${CLAUDE_PLUGIN_ROOT}/bin/governor refused" }] }]
  }
}
```

The matcher covers `Agent` and `Task` because the subagent-spawning tool has been named both
across versions. On 2.1.263 the payload's `tool_name` is **`Agent`**, and a `Task` matcher
fires for it too (§10.1) — keep the regex regardless, it costs nothing and survives the next
rename, but branch on the payload when reading it.

`SendMessage` was added by GOV-28 and is a **second spawn path**, not a second spelling.
Resuming an agent through it puts that subagent back on the CPU with no `PreToolUse(Agent)`
anywhere, so before this the resumed agent ran holding no lease
([hook-surface.md](hook-surface.md) §8.3). A matcher is not enough on its own here: the same
tool addresses teammates and other sessions by name, so the gate leases only when
`tool_input.to` has the shape of an agent id — seventeen lowercase hex characters — and
treats every other recipient as an ordinary message. A resume addressed by *name* is
therefore not governed; that is a stated limit, and it fails open.

`Bash` was added by GOV-15 and is the **second gated tool**, not a third spawn path. It is
matched by name and then gated by *command*: `Bash` fires 184-2,221 times a day against the
spawn path's 0-37, so `internal/classify` decides gate-side, before any I/O, whether the
command is build-shaped (§5.5). Four calls in five are answered and dropped without a socket
ever being opened — which is why the predicate has to be a pure function and not a question
for the daemon.

**`PostToolUse` is the sixth hook, and it exists only to return build leases.** Its matcher is
`Bash` alone, deliberately: giving it the gate's matcher would run a hook on every subagent
spawn to discover there was nothing to return. It takes **no** `timeout`, because it is the
gate that can wait and this one never parks. What it can and cannot be trusted to do is
measured in [hook-surface.md](hook-surface.md) §19 and folded into §4.3 and §5.6 — the short
version is that it is absent when a command fails and arrives early when a command is
backgrounded, so the reaper does more of this job than it does anywhere else.

**`PostToolUseFailure` is the seventh hook, and it is the other half of the sixth (GOV-49).** A
`Bash` call that *errors* raises it instead of `PostToolUse`, with the same `tool_use_id`, so
the same `governor finish` returns the lease exactly ([hook-surface.md](hook-surface.md) §25,
measured on 2.1.316 and 2.1.321). Before it was registered, every failed build held its lease
until the reaper's TTL, and the failing session's own retry was refused against it for up to
five minutes: Day 7 of [dogfooding.md](dogfooding.md) has two refusals that end within two
seconds of the TTL. An unknown event name is ignored by Claude Code without disturbing the
other hooks (same section), so a version that predates the event loses only this release
path, never the gate.

**`UserPromptSubmit` is the eighth hook, and it ends backgrounded builds (GOV-B41).** It runs
`governor settle` and takes no matcher. A `Bash` build moved to the background, by
`run_in_background` or by passing its timeout, is still running when its `PostToolUse` fires,
so that event cannot release it, and before GOV-B41 nothing did until the 300 s TTL. GOV-B33
found that this was 66% of all build slot-seconds in a week. [hook-surface.md](hook-surface.md)
§26 measured what does mark the end. When a main-thread task exits, Claude Code submits a
`<task-notification>` *prompt*, which `UserPromptSubmit` carries along with the original
`tool_use_id`. An ordinary prompt is dropped before any I/O, so the hook costs a process start
and nothing more. It is one of three release paths for a backgrounded build, and the only one
that needs a registration of its own. The other two are `SubagentStop` and the reaper's
task-file check (§4.3, §5.6c). A foreground subagent's background tasks need neither, because
Claude Code kills them at `SubagentStop`, which `release` already handles (§4.3). A background
subagent's run on through its idle stops and end through the task-file check (§5.6g).

**`PermissionDenied`, `PostToolBatch` and `Interrupt` are the ninth to eleventh hooks, and they
return the build lease of a call refused permission (GOV-B94, §5.6h).** `PreToolUse` fires before
the permission decision, so the gate grants a lease for a call that is then refused and never
runs, and no post event follows. Each of the three fires after a refusal of its own kind
([hook-surface.md](hook-surface.md) §33, §33.7), and all three run `governor refused`, which
reads the payload's `hook_event_name`. None takes a matcher: `PostToolBatch` and `Interrupt`
have no tool to match, and `PermissionDenied` filters on `tool_name` in the binary, as `finish`
does, rather than rely on a matcher shape nobody has measured on that event. A batch with no
`Bash` call, and an `Interrupt` for any other reason, are dropped before any I/O. A Claude Code
before 2.1.335 skips the `Interrupt` entry with a debug-log warning and runs the rest.

`timeout` is set explicitly rather than inherited: the default was measured at over 150 s with
no established ceiling (§10.1), which is not a number to build a wait window on. 30 s gives the
20 s `wait_max` headroom. It bounds the *wait*, not the failure path — the 100 ms connect
deadline in §4.4 is what protects the session from a wedged daemon.

### 4.2 Decision table

| Condition | Gate does | Session sees |
|---|---|---|
| Free slot in this session's share | exit 0, silent | nothing; normal permission flow continues |
| A spawn from a session running no other agent (GOV-35, §6.1c) | exit 0, silent, whatever the table holds | nothing; a serial agent loop is never refused for capacity |
| No slot, one likely within `wait_max` | block, then grant | a brief stall, then the spawn proceeds |
| Still no slot at the deadline | `deny` + reason | a refusal it can act on (below) |
| Caller is itself a subagent, and the call is a spawn | `deny`, at once | nested fan-out refused (invariant, §6.3); a subagent's *build* is not covered by this row and is rationed by capacity like any other build |
| Daemon unreachable | exit 0, silent | nothing |

Block-and-wait is preferred over deny wherever the wait fits inside the hook timeout,
because a stall costs no tokens and the model never has to reason about it. Deny is the
fallback, and its reason text matters:

```
Fleet at capacity (6/6 slots, CPU 94%, thermal: fair). Run this task inline
yourself rather than delegating it. Do not retry the Agent call.
```

Name the number, name the cause, and give one concrete instruction. A vague refusal produces
a retry loop.

**Wired in GOV-07 and completed in GOV-08.** A deny is emitted only for a `reason` the gate
recognises — the set is `{capacity, depth}`. A refusal whose reason this binary cannot
interpret is treated exactly like an unreachable daemon and fails open. That is the narrowest opening in invariant 1 that still enforces anything: during
an upgrade there will be a daemon of one version and gates of another, and a gate that
honoured a policy it could not explain to the user would block spawns for a reason nobody
can read. Ungoverned spawns are acceptable in that window; a wrongly blocked one is not.

Every clause of the reason after the slot count is conditional, because a clause stating a
fact the daemon did not send is a fabrication. `cpu` is null until GOV-12 lands the sampler
and `thermal` is `unknown` on Linux by design, so the live text today reads:

```
Fleet at capacity (3/3 slots, thermal: nominal). Run this task inline yourself
rather than delegating it. Do not retry the Agent call.
```

**The wait is acknowledged, and that is what makes it safe** (GOV-08). The gate cannot
simply extend its read deadline to `wait_max` when it asks for a wait: a daemon that accepts
and never answers is indistinguishable from a busy one until it replies, so that gate would
stall *every* spawn on the machine for twenty seconds — the exact hang invariant 1 forbids,
and a silent repeal of §4.4's 120 ms ceiling. So a daemon that parks a request says so
immediately, on the socket, with an interim `{"reason":"waiting","wait_ms":N}` line (§7).
The gate reads that line inside the unchanged 100 ms allowance and only then extends. The
licence to wait comes from the daemon having answered, never from this binary having asked;
a wedged daemon never sends it and fails open exactly as before. The grant path is untouched
— one write, one read — so GOV-07's measured round trip still stands.

Two consequences worth stating because they are easy to get wrong later. The gate holds
**one reader** across both lines: a `bufio.Reader` fills in blocks, so reading the first line
can pull the second in with it, and a fresh reader for the second would block on a socket
with nothing left to send. And a second `waiting` line is refused rather than honoured, or a
daemon could extend the wait indefinitely one line at a time.

**Repeat denials are rate-limited and escalate** (GOV-08). The daemon counts a session's
refusals in a 60 s sliding window and returns the count as `denials`; the gate's text gets
firmer at 2 and names the count from 3 on, because repeating the identical sentence to a
caller that has ignored it three times is not a strategy. Inside a 5 s cool-off a session
that has just been refused is refused again *immediately* rather than parked. That protects
the queue rather than the caller: otherwise a session retrying in a loop takes a place in the
FIFO on every attempt and holds it for the whole of `wait_max`, crowding out sessions that
asked once and are waiting properly.

A parked acquire that ends in a grant is **not** counted as a denial. A session that waited
patiently must not be shouted at on its next refusal.

**A refusal must not state a conclusion its own numbers refute** (GOV-34). The rule above —
name no fact the daemon did not send — was not enough on its own. `Machine at capacity (1/4
build slots)` states only facts the daemon sent and is still unreadable, because the reader can
see that one of four is not capacity and has not been given the third number that reconciles
them: how much the refused request itself weighed. So a capacity refusal now carries `asking`,
and the head sentence depends on what is actually true:

| State | Head |
|---|---|
| held ≥ budget | `Machine at capacity` |
| `cause: share` | `This session is at its fair share` |
| `cause: queue` | `Earlier requests are queued for these slots` |
| held < budget | `Not enough free build slots` |

```
Not enough free build slots (1/4 build slots held, this one needs 4, thermal: nominal).
This command was not run. This is a large build and the slots left free are not enough for
it. Wait a few seconds and run exactly the same command again; do not look for a different
way to build, and do not treat this as a build failure.
```

`cause` is never empty (GOV-B31). `queue` is the request that fits but was kept back by
§6.2's FIFO: a fresh acquire while anyone is waiting, or a parked one that expired behind a
head that does not fit. A parked acquire is pumped once more when its wait expires, before it
is refused, so a request is not refused beside room the queue would have handed it, and the
deny line prints the budget read at that moment, not the one read when it parked.

The instruction half is unchanged across all three heads — wait, then run the same command
again — because the right response does not depend on which of them is true. Only the asserted
fact changes, and a refusal that misstates that is one a reader stops believing. A budget below
this host's ceiling additionally names the signal holding it down (`budget cut from 6 by run
queue`), from the same controller state `governor status` and `governor doctor` read, so the
three surfaces cannot disagree about why a machine is refusing. §6.1a is the incident that
forced all of this.

**A capacity refusal names who holds the slots** (GOV-35). The count says how much is held and
not whose, and `Machine at capacity (4/1 build slots held ...)` read, to a loop that could see
nothing else running, as a fault: the four were another session's backgrounded Heavy build. The
refusal carries `holders`, heaviest first and capped at eight on the wire, and the gate prints
up to four of them after the parenthesis, then the count of the rest:

```
Held by: session 95b77d36's heavy build, background task bqwtuuk6o, 8m38s; session 2cbfeab8's
agent, 2m4s; this session's agent aeca7467, 45s.
```

Session and agent IDs are cut to eight characters; the age is how long the lease has been
held. Additive, like `own`: an older gate ignores it and prints what it always printed.

### 4.3 Lease lifecycle

There are two, because the two gated tools give the governor completely different evidence.

**A subagent lease** — three events, and the middle one is a correlation problem:

```
PreToolUse    → acquire TENTATIVE lease   ttl 30s, keyed by session_id
SubagentStart → CONFIRM lease             bind agent_id + owning pid
                (an agent_id this session already confirmed, with no live lease: a background
                 subagent woken by its own task; lease it again, unadmitted,     GOV-B56, §5.6g)
                (none pending: reinstate a tentative lease lapsed < 10 min ago,   GOV-B55, §5.6f)
SubagentStop  → release   (for a BACKGROUND subagent, every time it goes idle)
SessionEnd    → release all for session
reaper (2s)   → drop leases past ttl, whose SESSION is gone, or whose owning pid is gone
```

**A `Bash` lease** — two events, no correlation problem, and a release signal that cannot be
trusted (§5.6, `hook-surface.md` §19):

```
PreToolUse         → acquire CONFIRMED lease   keyed by tool_use_id, ttl 300s
PostToolUse        → release, IFF tool_response.backgroundTaskId is ABSENT
                     otherwise MARK it background: task id + the subagent's agent_id, if any
PostToolUseFailure → release
UserPromptSubmit   → release, for each <task-notification> naming its tool_use_id   (GOV-B41)
SubagentStop       → release background leases that subagent started                (GOV-B41)
                     except, for a background subagent, those its background_tasks
                     still lists as running                                          (GOV-B56)
SessionEnd         → release all for session
reaper (2s)        → drop leases past ttl, or whose SESSION is gone, or (background
                     leases) whose task's output file ends in its status line        (GOV-B41)
```

Three differences from the agent path, all of them measured rather than chosen:

- **There is no tentative state, because there is nothing to confirm against.** No second
  event announces that the command started. The lease is born confirmed.
- **There is no FIFO correlation.** `PostToolUse` carries the *same* `tool_use_id` as its
  `PreToolUse` — measured in every pairing observed — so the release is keyed exactly. This is
  the one respect in which `Bash` is easier than `Agent`, whose `SubagentStart` carries no
  `tool_use_id` at all.
- **The `backgroundTaskId` guard is not defensive coding.** A `run_in_background` command and
  a command that exceeded its `timeout` both raise `PostToolUse` *while still running* — the
  first within ~50 ms of launch, the second at the timeout, after which the command is
  backgrounded rather than killed. Releasing on those would hand back a slot to a build that
  is still burning CPU, which is the precise failure this governor exists to prevent.
- **A backgrounded build is released by its real end, and each end has its own event
  (GOV-B41, `hook-surface.md` §26).** A main-thread task that exits is announced by a
  `<task-notification>` prompt carrying the original `tool_use_id`, so the release is as exact
  as `PostToolUse`'s. A foreground subagent's tasks are killed when it stops, so `SubagentStop`
  ends them. A **background** subagent's are not: its `SubagentStop` fires each time it goes
  idle, lists itself and its still-running tasks in `background_tasks`, and those tasks run on
  and wake it (`hook-surface.md` §29). Their leases stay, for the task-file check below or a
  later stop that no longer lists them (GOV-B56).
  A subagent task that ends while the subagent works on, and a task killed by `TaskStop`, are
  announced by no hook at all. Both leave `[exited with code N]` or `[killed]` as the last line
  of the task's output file, and the reaper reads that through the existing
  `lease.PIDLiveness`. For a backgrounded build the holder *is* the task, so this is the
  Liveness question, asked of the one implementation. Every way of not finding the file
  answers "alive", so a Claude Code that moves it costs the TTL and nothing more.

> **This lifecycle was briefly believed to be broken in interactive use, and is not.** GOV-09
> read a trace showing 62 `SubagentStop` records against zero `SubagentStart` across 25
> interactive sessions and concluded that `confirm` never runs in ordinary use. GOV-27
> re-measured: those sessions had made three `Agent` tool calls between them, so there was
> almost nothing to confirm. Driven directly — six `Agent` spawns from an ordinary
> interactive session — `SubagentStart` fired for all six, and a live three-agent fan-out
> held exactly three slots with zero reaps. See `hook-surface.md` §8.1, which carries the
> correction and the run.
>
> The gap that measurement *appeared* to find — 63 of 70 `SubagentStop` records with no
> `PreToolUse` the gate could see, blamed on `Skill` — was not a gap. GOV-28 measured it:
> those stops are not subagents at all, and a `Skill` spawns nothing. See §10.1a and
> `hook-surface.md` §8.2. The one real omission it turned up, the `SendMessage` resume, is
> gated as of §4.1.

**The reaper collects three things, not two.** A lease past its TTL; a lease of any state
whose *session* is registered with a PID that is gone; and a confirmed lease whose own owner
is gone. The middle one is what makes a `kill -9` survivable mid-fan-out: `OwnerPID` is bound
at `confirm` and nowhere else, so a **tentative** lease has no owner to ask about and the
third rule cannot see it. Without the session check, a session killed between its spawns
leaves its tentative leases holding slots for the full 30 s while it is already gone. A
session that registered **no** PID is left to its leases' TTLs — the owner walk reports
unknown rather than guessing, and an unknown owner must never be treated as a dead one.

The tentative state exists because `PreToolUse` fires before the spawn and the spawn may
never happen — the user declines the permission prompt, the turn is interrupted, the model
changes its mind. A tentative lease that is not confirmed within its TTL is reclaimed.

**Correlation is per-session FIFO.** This is settled, not a fallback: `SubagentStart` carries
no `tool_use_id` and shares no per-spawn key with `PreToolUse` (§10.1). Confirm binds the
oldest unconfirmed tentative lease for that `session_id`. Measured correct 4/4 against
ground truth under a four-call burst, because `PreToolUse` and `SubagentStart` strictly
interleave — but that ordering is observed, not promised, so the reaper is what makes a
mispairing survivable rather than corrupting.

Two measured hazards the implementation MUST handle:

- `SubagentStart` also fires on **resume** (`SendMessage` to a running agent), so one agent can
  produce several. **Confirm MUST be idempotent per `agent_id`**: a confirm for an `agent_id`
  that already holds a confirmed lease is a no-op, not a second lease and not a FIFO pop.
  `SubagentStop` likewise fires more than once; release MUST tolerate it.
- A `SendMessage` resume is gated (§4.1), and its acquire names the agent it resumes
  (`resume`, §7), so its tentative lease is bound to that agent's `SubagentStart` and FIFO
  passes over it (GOV-B56).
- A **background** subagent is woken by its own background task with a `SubagentStart` and
  **no `PreToolUse` at all**, after an idle `SubagentStop` released its lease
  (`hook-surface.md` §29). The daemon remembers every `agent_id` it confirmed in the session,
  and a confirm for one of them with no live lease mints a lease from its earlier request,
  unadmitted and without popping the FIFO (GOV-B56, §5.6g).
- A confirm for an `agent_id` the daemon never confirmed, with an empty tentative queue and
  nothing lapsed, is still not governed (a daemon restarted under a running subagent, for
  instance). It MUST be dropped quietly rather than treated as an error.

**Where the owning PID comes from** (settled in GOV-07). No lifecycle payload carries one —
§10.1 and `hook-surface.md` §5 — so `confirm` and `session start` resolve it from the hook
process's own ancestry. This is a **walk**, not `getppid()`, and the difference is
load-bearing: Claude Code may run a hook through a shell, and a shell exits the moment the
hook does. Binding a lease to it has `PIDLiveness` report the owner dead on the next reaper
tick two seconds later, so every confirmed lease on the machine is collected while its agent
is still running — the budget silently over-subscribes and the governor looks like it is
doing nothing. The walk therefore climbs until it finds a process whose **argv[0]** is
`claude` (the same rule as §5.1, and for the same measured reason), stops before pid 1, and
reports **unknown** rather than guessing if it finds nothing. An unknown owner leaves the
lease to its TTL; a wrong owner gets it reaped out from under a live agent, and those two
mistakes are not the same size.

A PID is never sent without its start time. PIDs are recycled, and a bare PID would keep a
dead agent's lease alive for as long as some unrelated process held its number.

### 4.4 Performance budget

- Connect deadline: **100 ms**, then fail open.
- Grant round-trip: **p99 < 15 ms**.
- No config file parsing, no JSON schema validation, no DNS on the hot path. Read stdin,
  open the socket, write one line, read one line, exit.

**Re-derived for `Bash`, GOV-15, and the rate that matters is not the one the story asked
for.** GOV-15 clause 4 said to re-derive against a gate firing ~220× more often. GOV-14
corrected that to ~11×, because the classifier removes 81.6% of `Bash` calls before any I/O.
Both numbers are about **daemon round trips**, and re-deriving against either alone would have
missed the thing that actually changed. There are now two rates, not one:

| | per day, this machine | what it costs |
|---|---|---|
| gate **process** runs | 184–2,221 (every `Bash`) + 0–37 spawns | ~6 ms of process start, unavoidable |
| `finish` **process** runs | 184–2,221 (every `Bash`) | ~5 ms of process start, unavoidable |
| **daemon round trips** | 34–409 (the 18.4% that are build-shaped) | ~0.6 ms on top |

The matcher fires on the tool name, so a process starts for *every* `Bash` call whatever the
classifier then decides. Only the socket is filtered. That is the 11× figure's blind spot and
it is the dominant cost by two orders of magnitude.

**Measured on the real binary, macOS/arm64, 2026-09-14**, warm (§4.4's first-exec cost paid),
`GOVERNOR_ENDPOINT` pointed at a live daemon and at an absent one:

| Case | n | p50 | p95 | p99 |
|---|---|---|---|---|
| `gate`, cheap `Bash`, **no daemon contact** | 80 | 5.96 ms | 6.97 ms | 7.30 ms |
| `gate`, build-shaped `Bash`, live daemon | 80 | 6.57 ms | 9.37 ms | 10.92 ms |
| `finish`, live daemon | 80 | 6.72 ms | 8.46 ms | 9.78 ms |
| `gate`, no daemon at all (fails open) | 60 | 5.74 ms | 6.94 ms | 7.20 ms |

Four conclusions, and only one of them is comfortable.

1. **The round trip is not the cost. Starting a process is.** A cheap command, where the
   governor parses one JSON payload and runs a ~5 µs classifier, costs 5.96 ms — within noise
   of doing nothing at all. Contacting the daemon adds ~0.6 ms on top. Every latency argument
   about this hook is really an argument about `fork`+`exec`.
2. **The p99 < 15 ms grant round-trip bound still holds, comfortably**, and is unchanged.
   GOV-07 measured the in-process round trip at 130–170 µs p99 and nothing here moves it: the
   daemon does the same work for a build lease as for a spawn.
3. **The 100 ms connect deadline is not the continuous tax the traps field feared**, because
   the commands that pay it are the 18.4% that are about to run a compiler. A `cat` never
   opens a socket, so it cannot wait on one. `TestACheapCommandNeverContactsTheDaemon`
   asserts exactly that, by failing on any dial rather than on any duration — a latency
   assertion would pass on an implementation that asked the daemon about everything and was
   merely fast about it.
4. **The honest cost is ~11 ms of added latency on every `Bash` call**, gate plus finish, of
   which the governor's own work is a rounding error. Over 2,221 calls that is ~24 s of CPU a
   day, which is nothing in aggregate and perceptible on a single fast command. It is the
   price of governing `Bash` at all with a hook-per-call harness, and it cannot be optimised
   away from inside this binary — only by not registering the hook.

**A refused build is a different event from a refused spawn**, and GOV-15 gave it its own
text. Refusing a spawn means "do not delegate, do the work here": the work still happens.
Refusing a `Bash` means the user's command **did not run**, and there is no inline alternative
— nothing else on the machine can compile that package. So the build refusal says the command
did not run, tells the model to run the *same* command again shortly, and explicitly does not
tell it to find another way. Nor does it escalate into "stop retrying" the way the spawn text
does: a retry is the correct response to a full build queue, and the gate parks a build for up
to `wait_max` before it ever refuses one, so a refusal already means the machine stayed full
for twenty seconds.

The 100 ms is spent as **two nested deadlines**, settled in GOV-05:

| | |
|---|---|
| socket deadline | 90 ms, on the dial *and* on the connection, one clock for both |
| overall budget | 100 ms, enforced around the whole hook body |

**The 100 ms is conditionally extendable, and only by the daemon** (GOV-08). Reading an
interim `waiting` line (§4.2) pushes both deadlines out to cover the wait — the socket first,
the backstop behind it by the same `ioMargin`, so the ordering below is preserved. Nothing
else moves either one, and in particular the gate *asking* for a wait does not: until a reply
has been read, every figure in the table below still applies. That is what keeps the measured
rows underneath honest after block-and-wait landed.

They are not the same number on purpose. The socket deadline is the mechanism; the overall
budget is a backstop for the failures no socket deadline can see — chiefly a read of stdin
that never returns, which happens before there is a socket to put a deadline on. Setting
both to 100 ms makes them race, and a gate that had *lost* its read deadline would still
pass its tests on the backstop, which is precisely the regression the suite exists to catch.
The backstop returns an exit code; it must never be an `os.Exit` armed in a hook body.

The deadline on the connection matters as much as the one on the dial. A daemon that accepts
and then never writes leaves a plain read blocked forever, and by that point a connect-only
deadline has already been satisfied.

Measured on the real binary, macOS, 2026-09-08 — 50 runs with no daemon and 20 against a
daemon that accepts and never answers, exit code 0 and empty stdout on all 70:

| Case | p50 | p95 | max |
|---|---|---|---|
| no daemon (connect refused) | 13.3 ms | 15.7 ms | 19.7 ms |
| daemon accepts, never answers | 105.1 ms | 112.5 ms | 113.1 ms |

The second row is the 90 ms socket deadline plus process start. Process start is ~12 ms and
is outside the gate's control, so the end-to-end ceiling a hook should be held to is 120 ms,
not 100 ms — that is the number the fail-open suite asserts.

**Grant round-trip, measured in GOV-07** against a live daemon on a real socket, macOS,
2026-09-08. The two rows answer different questions and must not be conflated: the first is
the round trip this section bounds at p99 < 15 ms, which is the part the gate controls; the
second additionally carries Go process start, which no work in this repo can reduce.

| Case | n | p50 | p95 | p99 | max |
|---|---|---|---|---|---|
| grant round-trip, in process | 300 | 50–80 µs | 70–100 µs | **130–170 µs** | 830 µs |
| grant end to end, real binary | 50 | 6.1 ms | 7–13 ms | see below | see below |

The round-trip is roughly two orders of magnitude inside its bound, which is the expected
shape: it is one unix write and one read against an in-memory table, and the budget exists
to catch a daemon that has gone wrong rather than to constrain the happy path.

**The first execution of a newly written binary costs ~240 ms**, and every later execution
of that same file costs ~6 ms. Measured directly: six execs of an already-run binary gave
6.4/5.8/5.1/5.4/5.2/5.0 ms, while six execs of a *byte-identical copy at a new path* gave
243.5/12.3/10.4/8.9/7.8/7.4 ms. The cost is keyed to the file rather than to its contents —
macOS validates a Mach-O's signature on first exec and caches the result per file — so it is
paid once per install or upgrade and never again.

Three consequences, none of them a defect in the gate:

- It is **outside** the 100 ms budget, which is enforced inside `main` and so does not start
  until the process is already running. The gate's own accounting is untouched.
- It means the 120 ms end-to-end ceiling above is exceeded exactly once per installed
  binary, on the first gated call that reaches the daemon after an install or upgrade. That is well inside the
  30 s hook timeout in §4.1, so it is a one-off stall rather than a failure.
- §13.4 requires an upgrade to install via `rename(2)` rather than overwriting in place
  (GOV-02). A renamed-in binary is a new file, so it *will* pay this cost on its first gate
  invocation. That is the correct trade: the alternative, overwriting in place, invalidates
  the signature of a running image and the kernel SIGKILLs every later execution.

One platform fact, because it shapes how this is tested rather than how it behaves: on
darwin a unix connect to a listener whose backlog is full is **refused immediately** rather
than blocking (measured: 128 queued, then `ECONNREFUSED`). A hung *connect* therefore cannot
be produced portably from a real socket, and the connect deadline is exercised through the
`transport.Dialer` seam with a dialer that blocks. That is one of the things the seam is for.

The same fact has a consequence on the *daemon* side, confirmed against the real listener in
GOV-06: a fan-out wider than the accept backlog produces `ECONNREFUSED` at some gates even
though the daemon is healthy and listening. Those gates fail open, which is the correct
outcome and needs no handling — but it bounds what the wait queue in section 6.2 can
promise. **Block-and-wait (GOV-08) can only hold gates that got a connection**, so a burst
larger than the backlog is partly ungoverned no matter how long the queue is willing to
wait. Raising the backlog is not a fix worth reaching for; a burst that wide is already past
the point where one more agent matters.

### 4.5 Lazy daemon start

Section 2 has always called the daemon "lazily started by the gate". GOV-11 made that true:
before it, only `governor install` started one, so a daemon that went away — a reboot, a
crash, a `pkill` — left the machine ungoverned until a human noticed the status line. That is
the project's own worst failure mode, because nothing fails: the hooks still pass, sessions
still run, and the budget has simply stopped applying.

A gate that fails to **dial** starts one. The rules are all narrowing:

| | |
|---|---|
| Trigger | the dial itself failed (`errNoDaemon`), never a daemon that answered badly |
| Ordering | the gate has already failed open; the start is for the **next** spawn |
| Waiting | none. Fire, detach, exit — nothing on the hot path waits for a bind |
| Precondition | the state directory already exists, or the governor is not installed |
| Rate limit | `daemon.start`'s mtime, 5 s, recorded **before** the fork, not after |
| Identity | `os.Executable()`'s basename must be `governor`, or it refuses |

Three of those are worth the words:

- **A daemon that accepted the connection is a daemon.** Answering late, answering rubbish,
  or answering in an unknown protocol version all fail open, and all mean there is already a
  process on that socket. Forking at it would lose the bind race and would do so on every
  spawn for as long as the first one stays wedged.
- **The rate limit records the attempt, not the success.** A daemon that cannot start fails
  the fork every time, so a marker written only on success would bound nothing — which is the
  one case the marker exists for.
- **The race between two gates is not defended against, on purpose.** A fan-out against a
  dead daemon puts several gates here at once and each forks. `transport.Listen` already
  probes an existing socket before unlinking it and refuses to bind when something answers,
  so the losers exit into the daemon log rather than stealing the socket. A lock file would
  be a second mechanism that has to agree with the one already doing the work.

The identity check is a safety property rather than a test convenience, though it is both.
The gate spawns *itself* under another subcommand, so whatever it spawns has to be the
governor; executing a program this binary cannot identify is strictly worse than leaving the
machine ungoverned. It also makes the package's own tests safe by construction — under
`go test`, `os.Executable()` is the test binary, and running that with `daemon` would run the
suite again, recursively. That is the same shape as the trap GOV-21 hit when `doctor` ran
`<hooked binary> version` under the test runner.

---

## 5. The control loop

### 5.1 Signals, sampled at 1 Hz

| Signal | Source (macOS, no privileges) | Use |
|---|---|---|
| CPU utilisation | `gopsutil/cpu`, 5 s EWMA | traced and reported; **not** a control input (§5.2) |
| Run-queue depth | `loadavg1 / ncpu` | **the setpoint the loop controls on**, both directions |
| Thermal pressure | `ProcessInfo.thermalState` | hard cut trigger |
| Memory pressure | swap-in rate, 30 s EWMA (§5.3a); free memory is traced only | secondary cut trigger |
| Process-tree cost | CPU across the `claude` tree, roots and children separately | traced and reported; **not** a control input (§5.4) |

**Identifying a session process: match `argv[0]`, not the executable name.** Measured in
GOV-02, and it is the kind of mistake that produces a plausible-looking trace of nothing.
Claude Code installs itself as a version-numbered file — `~/.local/share/claude/versions/2.1.263`
— and launches it with `argv[0]` set to `claude`. `ps -o comm=` therefore says `claude` while
`gopsutil`'s `Process.Name()`, which is the executable's base name, says `2.1.263`. A sampler
keyed on the executable name finds **zero** sessions on a machine running six, and fails
silently: every record still writes and every field still parses, so the trace simply reads as
a permanently idle machine.

The match is exact and case-sensitive, which excludes two neighbours that would otherwise
poison the signal — the Claude **desktop app** (`Claude`, `Claude Helper`, an Electron tree
with its own substantial CPU) and the browser native host, which runs the *same* executable
but with `argv[0]` set to the full versioned path.

**Descendants are counted, and reported separately from the roots.** A build, a test run or a
language server launched by an agent is a child of the session process, not a session process
itself, so root-only accounting measures the harness and misses the work. `signals.Tree`
carries `CPURoots` and `CPU` as two numbers rather than one, because the gap between them is
the answer Phase 0 exists to produce.

**Agent records carry the payload's top-level key names.** `agent_type` is optional (§10.1),
so a record without one is ambiguous: it may be a faithful note that the harness sent no type,
or it may be the hook silently dropping a field — a defect in the instrument rather than a
finding about the system. Real traces produced both-looking records within an hour of
installation. The key list settles it per record, offline, without re-running anything. Names
only, never values: the payload carries the agent's prompt.

**The daemon samples the cheap signals every second and the process tree every fifth.**
GOV-12. The walk is essentially the entire cost of a tick, so paying it at 1 Hz put the
daemon over the 1%-of-a-core bar that story sets. Nothing the loop reads is affected: tree cost
is not a control input (§5.4), and CPU, run queue, thermal and memory — the signals §5.2 acts
on (memory since GOV-B53; until then it was sampled and reported, and nothing read it) — still
tick every second. Samples carry `TreeFresh` so a consumer cannot mistake five
carried-over copies for five readings. Phase 0's own sampler is unchanged and still walks
every tick, because GOV-15 tunes the setpoint against traces collected at that cadence.

**Measured sampler cost.** `GOVERNOR_MEASURE=1 go test ./internal/signals/ -run TestMeasureSamplerCost -v`,
which reports CPU time from `getrusage` rather than wall clock — a percentage of a core is a
claim about CPU consumed, and a sampler blocked on a syscall consumes none.

| Host | Every tick | Tree every 5th tick |
|---|---|---|
| darwin/arm64, 8 cores, ~700 processes | 8.4–17.7 ms/tick — 0.84–1.77% | 1.5–3.4 ms/tick — **0.15–0.34%** |
| linux/arm64 container, `--cpus=2`, ~5 processes | 1.6–1.8 ms/tick — 0.16–0.18% | 0.8–1.1 ms/tick — **0.08–0.11%** |

Ranges, not points, because two runs minutes apart on the same laptop differed by a factor of
two — the walk's cost tracks how many processes are on the machine and how contended it is.
A single figure here would be a snapshot presented as a property.

The two rows are not comparable to each other and should not be read as "Linux is ten times
cheaper": the walk scales with the size of the process table, and a container running one test
binary has almost nothing in it. The darwin row is the load-bearing one, and even its upper
end understates a working machine — the Phase 0 sampler, measured over 46 hours of ordinary
use at full rate, cost **2.30% of one core** (23.0 ms of CPU per tick). Scaling that by the
same ratio puts the daemon's split cadence near 0.5%, still inside the bar.

Note what the full-rate column says: at 1 Hz the walk is at or over the 1% bar on a real
machine. The split cadence is not an optimisation, it is the reason the bar is met.

This is checked by an opt-in measurement and not by a CI assertion, and the variance above is
exactly why: GOV-B04, GOV-B08 and GOV-B10 were each filed to repair a timing guard that
measured the runner instead of the code.

**On Linux the cgroup quota is preferred to the host's core count.** Inside a container, raw
host CPU is not merely imprecise but misleading in the direction that breaks the loop: a quota
of two cores on a 64-core host reads as 97% idle, so the loop would keep increasing the budget
against a container already throttled flat. The run-queue divisor has the same problem —
loadavg is the host's, and the cores to divide it by are the cgroup's. `Sample.CPUCapacity`
carries the effective figure and `CPUCapacitySource` says where it came from, so a two-core
machine and a 64-core machine throttled to two are distinguishable in a trace. Verified
against a real cgroup rather than a fixture: in a `--cpus=2` container the sampler reports
2 cores from `cgroup` while `runtime.NumCPU()` still reports 8. A quota larger than the
machine is clamped to the host, and an unrecognised cgroup layout falls back to the host
figure — the same answer a non-cgroup machine gives.

### 5.2 AIMD

`B` is the budget in build slots, the unit §1 sets out. The constants below are derived
against build slots, and the reasoning for each lives at the constant in
`internal/budget/aimd.go`.

Borrowed from TCP congestion control, and the right shape for the same reason: reclaim
headroom cautiously, give it back immediately.

```
# every tick, after sampling
run_queue = loadavg1 / usable_cores

if thermal is serious or critical:    B = B_min                # hard floor
elif run_queue > 2.0:                 B = max(B_min, B // 2)   # multiplicative decrease
elif clock slow:                      B = max(B_min, B // 2)   # clock cut (GOV-B61, §5.3)
elif clock not yet clear after a cut: B = B                    # clock hysteresis: hold
elif swap_in > SWAP_IN_MAX:           B = max(B_min, B // 2)   # memory cut (GOV-B53, §5.3a)
elif memory clear < 30 ticks:         B = B                    # memory hysteresis: hold
elif run_queue <= 1.5 and demand_waiting:
                                      B = min(B_max, B + 1)    # additive increase
elif run_queue <= 1.5 and idle for 60 ticks:
                                      B = B_max                # idle reset (GOV-46)
else:                                 B = B                    # busy and coping: hold

# before the branches: if B_max rose and B was at the old B_max, B = new B_max  (GOV-46)
# idle = no lease held, nothing waiting, and memory neither pressed nor in its hold
# swap_in = 30 s EWMA of bytes/s swapped back in; an unreadable counter is never pressure,
#           and the 30 ticks after a wake do not read it (§5.3a)
# clock slow = 60-tick median of the busy P-cluster clock < 0.78 of the table top; a wake
#           resets the window to 1.0 and its next 45 ticks contribute 1.0 whatever they read
#           (ClockWakeGraceTicks, GOV-B85, §5.3)

B_min = 1
B_max = floor(usable_cores / 1.2)          # slots, one slot = one Medium build
```

**The loop controls on saturation, not on utilisation, and `util_ewma` is not an input to it.**
That is the one structural change since GOV-15 and it was made in GOV-32 against measurement —
[climb-condition.md](climb-condition.md). The reasoning is below under "the setpoint is a
run-queue setpoint"; the short form is that CPU% saturates at 1.0 from two concurrent builds
onward and therefore cannot tell the states this loop exists to distinguish apart, while a run
queue moving 1.53 → 2.85 → 24.98 across the same states can.

**There are four outcomes and the fourth is a hold.** `2.0` is where the budget is cut and
`1.5` is where it climbs, so between them is a band in which the loop does nothing. That is
where it is meant to sit under build load: the machine busy, the queue shallow, the budget
steady. The two thresholds are one constant and a band — `RunQueueMax` and `RunQueueBand` — so
that moving the cut moves the climb with it and the gap keeps its width.

`demand_waiting` gates the one-slot increase **while leases are held**. In that case a budget
below `B_max` that nobody is asking to exceed is unused, not stranded, and raising it would give
the next arrival room the loop never saw the machine cope with.

**A budget below `B_max` with nothing cutting it is reconciled, not left where it is (GOV-46).**
Until GOV-46 the demand guard applied to every climb, and that set a trap. A low budget admits
fewer builds, so less work queues, so the demand signal the climb needs never arrives. On
2026-11-01 it left an idle machine at budget 1 against a ceiling of 4, and it explains why the
2026-09-23 to 10-31 parks lasted six weeks (docs/dogfooding.md). Two events cause this state,
and each has its own rule; neither waits for demand:

- **The ceiling rose.** A budget that was *at* the old `B_max` was held there by the ceiling
  alone, so it moves up to the new `B_max` on the same tick, before the branches run. A busy
  tick then cuts from the new ceiling. A budget that a signal had cut stays where it is,
  because the ceiling moving says nothing about the load.
- **The cut recovered and the governor went idle.** Once no lease has been held, nothing has
  waited, and the run queue has been at or under the climb level for 60 consecutive ticks (one
  `loadavg1` window), `B` returns to `B_max`. An idle governor is in the same state as a fresh
  daemon, and the loop answers both the same way: begin at the ceiling, cut fast. The 60 ticks
  keep the gap between two builds of the same task from counting as idle.

**The `cut` a status or refusal reports names what holds the budget now.** It is cleared when
its signal recovers, meaning the run queue is back at the climb level or thermal's hysteresis
has ended, not when `B` gets back to `B_max`. Inside the hold band it still names the run
queue, because there the run queue really is what keeps `B` where it is.

**Built and tuned in GOV-15** (`internal/budget/aimd.go`). Every constant is derived from the
312,515-sample Phase 0 trace and the reasoning is written at the constant, not here. Four
things changed against the text above, and each is a finding rather than a preference.

**The setpoint is a run-queue setpoint. Utilisation is not a control input.** This is the
loop's shape, so it is stated normatively rather than as a change log: **`B` is cut when
`loadavg1 / usable_cores` exceeds 2.0, climbed when it is at or under 1.5, and held between
them. Host CPU is sampled, traced and reported, and the controller does not read it.**

Three measurements took utilisation out, in the order they were made.

- **It decided everything under the load that matters.** Over the Phase 0 trace, ordinary use
  is above a 0.75 setpoint on 4.27% of samples and above a 2.0 run-queue threshold on 5.62% —
  the run queue does more of the work. Under a build fan-out it inverts completely: host CPU
  sits at p50 1.00 and is over `setpoint + 0.05` on 72–99% of ticks, so the CPU disjunct
  decided every cut and the run-queue threshold decided none of them. Five values of the
  threshold from 1.2 to 6.0, measured twice under the same ten-way fan-out, produced no
  difference the experiment could detect, because none of them were ever consulted
  ([run-queue-sweep.md](run-queue-sweep.md)).
- **The increase branch could not fire at all.** The climb required CPU below
  `setpoint − 0.10` = 0.65. Counted rather than inferred: **0%** of an ungoverned ten-way
  fan-out's busy ticks, 4% of a governed arm's, and 0 of the replay trace's 471 ticks at
  CPU ≥ 0.99. `B_max` was unreachable whenever any real build was running.
- **The operating point it drove to was not a full machine.** At one build — where the loop
  floored and stayed — this host measures host CPU **0.77** and run queue **1.22 per core**.
  Saturation begins at two. The machine sat 23% idle with nine build requests waiting, which
  makes "the machine is full and one at a time is correct" false here rather than arguable.

Note where 0.77 landed: between the climb at 0.65 and the cut at 0.80. **The loop had converged
on its setpoint** and was behaving exactly as an AIMD controller with a utilisation setpoint of
0.75 is specified to. The defect was never in the mechanism — it was that a utilisation
setpoint of 0.75 asks for a machine three-quarters busy, and asking that of a *build* governor
is asking it to leave a quarter of the machine unused while work is queued.

**Why the run queue can carry both directions when CPU cannot.** CPU% saturates at 1.0 and
stops carrying information; a run queue does not. Across the states this loop must tell apart —
two builds, four builds, eight builds — CPU reads 1.00, 1.00, 1.00 while the run queue reads
1.53, 2.85, 24.98. That is §5.1's argument for the signal, applied to the increase branch and
not only to the cut. The cost is that `loadavg1` is a one-minute decaying average, so the loop
is slower to react to a rising edge than a 5 s EWMA of CPU would be; §5.2's own invariant 5 is
what makes that affordable, since a cut never revokes running work and therefore only ever
affects the *next* admission. [climb-condition.md](climb-condition.md) carries the experiment.

**The CPU constants that survive are reporting thresholds, not control.** `Setpoint` and
`SetpointBand` remain in `internal/budget` because `tools/sweep` draws its CPU column against
them and because the bimodal distribution they were measured from — p50 0.185, p90 0.425, p95
0.728, p99 1.000 — is the reason the loop can afford to ignore utilisation at all. `Headroom`
was read only by the removed climb condition and was deleted rather than left to look live.

**`B_max` could not be carried over, because it counted agents.** `min(2 × performance_cores,
12)` was a statement about how many mostly-idle, I/O-bound things fit beside each other. A
build is neither. The ceiling is now however many Medium builds fit in the cores this process
may actually use — `floor(CPUCapacity / 1.2)`, which is 6 on this 8-core machine and 1 in a
`--cpus=2` container. The old expression would have given 8 slots here, which is 9.6 cores of
expected peak on a machine that has 8. `CPUCapacity` rather than the core count is
load-bearing: a container limited to two cores on a 64-core host would otherwise be handed 53.

**Thermal cuts at `serious` and above, not at any non-nominal state.** §5.3 demoted thermal to
a backstop; GOV-15 was required to decide explicitly rather than inherit, and the decision is
to narrow the trigger. Over 312,515 samples the state read `nominal` 97.15% of the time and
`fair` 2.85%, and `serious` or `critical` **never** — not once in 101 hours including the
busiest seconds on the machine. GOV-13 separately drove ten minutes of saturating 8-core load
with loadavg peaking at 66 without the state leaving `nominal`, corroborated by `pmset -g
therm` reporting no warning level. Flooring the budget on `fair` would throttle this machine
to one slot for nearly three hours in every 101, on a reading that came with no corroborating
evidence of throttling at all — and it would fire hardest during long builds, when it is most
expensive. `signals.Thermal.Severe()` is the narrowed predicate; `Elevated()` is unchanged and
still means what it always did. **It is honest to say this branch is, on this hardware, dead
code carried for a different chassis.** A fanless Air is not a Mac Pro under sustained load,
and a governor that deleted the check would have nothing to say on hardware that does throttle.

**The loop steps at the sample rate — 1 Hz — not the 2 s this section used to say.** The
sampler already ticks every second (§5.1) and a second cadence would be another timer for no
benefit. The practical difference is climb speed: one slot per second, so floor to ceiling
takes six seconds on this machine. Reactivity to noise is set by the EWMA window rather than
by the tick rate.

**The EWMA window stays at 5 s, and the trace says why.** Excursions above the setpoint are
p50 **1 s**, p75 3 s, p90 8 s — but p99 87 s and max 7,709 s. A loop reacting to a raw sample
would cut on the one-second transients, which are not a load problem and which make up most
of the excursions by count; a 5 s window damps those while still reaching a long burst inside
two ticks. The distribution is exactly the shape that justifies smoothing at all.

**The budget starts at `B_max`, not at `B_min`.** The daemon is started lazily *by a gate*, so
the moment it comes up is the moment somebody is trying to do something, and climbing one slot
per tick from the floor would throttle an idle machine for several seconds for nothing.
Starting high and cutting fast is the same asymmetry AIMD is built on.

Replayed against 3,000 contiguous real samples — the window of the trace with the most
setpoint crossings, run queue peaking at 49.6 per core — the budget takes 6 distinct values,
reverses direction on **0.3%** of ticks, and spends **67.7%** of that saturated window at the
floor without becoming stuck there (`internal/budget/aimd_replay_test.go`).

Both figures are re-derived rather than adjusted, and the two changes that moved them are kept
apart — GOV-31 raised the run-queue threshold from 1.2 to 2.0 without re-running this test, so
the figures this section used to carry were two changes out of date, not one.

| | before GOV-31 | at 2.0 (GOV-31) | now |
|---|---|---|---|
| distinct values | 6 | 6 | 6 |
| direction reversals | 1.4% | **2.7%** (81 ticks) | **0.3%** (9 ticks) |
| share at the floor | 76% | 66.8% | 67.7% |

**Reversals rose when the threshold rose and then fell by an order of magnitude here**, and both
movements have the same cause. At 1.2 the run-queue test fired on nearly everything the CPU
test did, so the two agreed; at 2.0 a band of ticks opened up where CPU cut and the run queue
did not, and the budget alternated across it. Removing utilisation closes that band: the loop is
no longer cut by a signal crossing its threshold on one-second transients while the run queue
has not moved at all.

The floor figure holding still is the result to want. **This change was not meant to make the
loop cut less on a genuinely oversubscribed trace, and it did not.** What it changed is that
the budget can leave the floor while builds are still running.

**`in_use` and the budget stopped being the same unit, and the status line says so.** A lease
count and a quantity of budget are different numbers once a subagent weighs 0.08 slots and a
Heavy build 3.75, so the wire carries both — `in_use` is still the count, and an additive
`slots` field is what the status line and the deny text render beside `budget`. Four agents
reading "4/6 slots" on a machine that is 5% full is a number that invites exactly the wrong
response.

**Slot counts are shown whole; only the display rounds (GOV-B32).** The owner saw "3.8/4
slots" — one Heavy build at 3.75 plus one subagent at 0.08 — and asked for whole numbers,
rounded up if anything. Two ways to get there were open: round the *display*, or make the
*weights* integers. The display rounds, and admission keeps its fractional weights, because:

- **Rounding the weights is a control change, and a harsher one than it looks.** A Heavy
  weighed at 4 on a four-slot ceiling is exclusive: the 3.8 the owner saw was a spawn at
  0.08 beside a Heavy at 3.75, which fits (3.83 ≤ 4); at weights 1 + 4 it would not. An agent rounded to 1 would let four subagents
  fill the machine, which is the error GOV-15 exists to correct.
- **The slot scale was re-checked and kept.** GOV-B33 measured slot-time by class and Heavy's
  real cost, and left the scale unchanged (§5.6b), so these display fields sit on a scale that
  has now been measured rather than assumed.

So the daemon sends two additive display fields beside `slots`: `build_slots`, the sum held
by builds, which every surface rounds **up** (a Heavy at 3.75 reads as 4, three Mediums as
3), and `agents`, the count of live agent leases, which is shown *beside* the figure rather
than rounded into it — `4/4 slots - 2 agents`. A machine holding only agents reads
`0/6 slots - 3 agents`: honest about builds, and not empty. The refusal's "this one needs N"
is rounded up the same way and is only stated for builds. A daemon from before this change
sends neither field, and its mixed total is rounded to the nearest slot instead, so its
agents are not rounded up with it.

**Measured against a real fan-out, the loop controls and it over-controls.**
[control-proof.md](control-proof.md) drove ten concurrent `go build -a` runs through a live
daemon and the same load with no hooks at all. Governed, the machine admitted 1 build of 10,
spent 4.8× less CPU on builds, and held the run queue to 4.22 per core against 11.93. Two
things came out of it that belong here:

- **Peak child cores cannot measure this and the acceptance criterion that named it was
  wrong.** It came out *higher* with the governor on — 6.67 against 4.84 — because one build
  alone gets the whole machine and compiles at full width, while ten at once thrash and
  deliver less. The metric tracks how fast the machine is going, not how oversubscribed it is,
  and it is bounded above by the core count. The run queue is the instrument that works, which
  is the same conclusion the trace analysis above reached from the other direction.
- **`RunQueueMax` was diagnosed as the binding constraint. GOV-31 swept it and the diagnosis
  was wrong.** The threshold is now **2.0**, raised from 1.2, but the change is small and the
  reason for it is not the one predicted. One `go build -a` alone measures **1.22** run queue
  per core on a settled machine, not the ~2.9 recorded here — that figure was read off a
  ten-way fan-out arm. So 1.2 was too tight by 2%, not by a factor of two to three. The sweep
  itself found the threshold's value undetectable between 1.2 and 6.0 under build load, because
  the setpoint binds there instead; 2.0 is chosen from the ordinary-use distribution and the
  concurrency curve, and it costs 1.92 points of trace coverage to buy a single Medium build
  that no longer floors the budget. `loadavg1` is also a one-minute average and a build runs
  eight seconds, so this signal cannot see a short build at all — a limit of the instrument
  that no choice of number fixes. [run-queue-sweep.md](run-queue-sweep.md) carries the
  experiment, the daemon logs and the curve.
- **That threshold is now load-bearing for the first time, and it was chosen while it was
  not.** GOV-31 settled on 2.0 from the ordinary-use distribution and the concurrency curve,
  explicitly because its sweep could detect no difference between 1.2 and 6.0 under build
  load — and the reason it could detect none is that the CPU test decided every cut before the
  threshold was consulted. Removing the CPU test removes that shadow. `RunQueueMax` and
  `RunQueueBand` together now set the operating point under exactly the load the sweep could
  not see them under, so the sweep that found nothing is worth re-running against this loop,
  and it would this time be measuring a live constant. **GOV-25 re-ran it, and 2.0 stays the
  compiled-in value — what changed is that it is no longer the only value a host can have.**
  `governor calibrate` raises it above whatever this machine's own ambient run queue is, which
  is the quantity that differs between a developer's laptop and a CI box and the one the
  original constant could not express. §5.2a is the derivation and
  [calibration.md](calibration.md) is the re-sweep.
- **GOV-31 left the loop's shape open, and GOV-32 closed it: it was over-control.** Under
  build load the budget could not climb back at all, because the increase branch required CPU
  below `setpoint − 0.10` = 0.65 and a build never leaves CPU that low, so a fan-out floored
  the budget and pinned it there until the load drained. What settles it is not a throughput
  argument — those are inside this harness's run-to-run variance — but a utilisation one: at
  the floor this host reads CPU **0.77** and run queue **1.22 per core**, so the machine the
  loop had decided was full was 23% idle with work queued. The answer was to control on
  saturation instead, which is what the pseudocode above now specifies.
  [climb-condition.md](climb-condition.md) is the experiment, and it corrects one thing in the
  table above on its way past: `build_test_core_sec` comes from a 1 Hz walk of the process
  tree, and `go build` spawns many short-lived `compile` processes, so it undercounts — and
  undercounts *more* at low concurrency. The wall-clock and host-CPU columns are unaffected,
  and every conclusion drawn here rests on those.

### 5.2a Calibration: where those constants come from on a machine that is not this one

Everything in §5.2 was measured on one 8-core fanless laptop. The project rule is that nothing
tuned there ships as anyone else's default, so `governor calibrate` (GOV-25) measures the host
it is running on and writes two of those constants into `config.json`. Absent config means the
compiled-in values stand, exactly as before — the inert default §13.4 requires of every key.

**The cut threshold is placed a fixed headroom above what the host is *already doing*.**
`RunQueueMax = ambient + 4.30`. The split between the two terms is the design: what differs
between machines is not how much run queue a build produces — that is a property of the build
and the core count, which the existing arithmetic already handles — but what the machine was
doing before the governor saw it.

**The headroom is bounded on both sides by a measured curve, and the first value this story
derived was wrong.** 1.65 came from subtracting the Phase 0 trace's settled run queue (p50
0.352) from GOV-31's 2.0, which has the pleasing property that a host idling where that trace's
host idled calibrates back to 2.0 exactly. It is wrong because GOV-31's concurrency curve is
**under-converged**, as [run-queue-sweep.md](run-queue-sweep.md) §4 Correction 2 says of its own
numbers: one build runs 8.1 s against a one-minute decaying average, so its 1.22 per core "is
mostly the residue of the settle threshold". Re-measured under *sustained* load — builds
relaunched for 180 s, three averaging windows — one build reaches **3.04 p50 and 4.07 peak**,
two reach 5.83, three reach 10.06. So 1.65 put the cut at 2.30 on a host measured idling at
0.65, below what one build produces, and the budget floored with a single build running. The
interval the measurement bounds is `cut > 4.07` (the peak at one build) and `cut ≤ 5.83` (the
median at two, so a second build still trips it); 4.30 is its midpoint less that host's ambient.

**The bound is the peak, not the median, and that is the sweep's real finding.** AIMD halves on
a cut and climbs one slot per tick, so a rare excursion above the threshold is not rare for the
budget: an arm whose threshold sat 0.04 *below* its own peak run queue satisfied the cut
condition on 7% of ticks, the climb condition on 48%, and still ended at the floor. Sorting the
four sweep arms by whether the threshold cleared that arm's own peak orders all four; sorting
them by the threshold's value does not.

A floor at the shipped 2.0 remains, but **no longer binds on any real host** — every
non-negative ambient reading now lands above it. It is kept as a guard on the constant, not on
the reading. **A host whose load average could not be read is not calibrated at all**, rather
than treated as idle: the threshold is placed relative to a baseline, and without one there is
nothing to place it relative to.

**The measurement that matters is the ambient baseline, and it needs no load probe.** This is
where the probe-length trap is resolved rather than fought. `loadavg1` is a one-minute decaying
average, so a bounded probe cannot move it — but *reading it once is already a sixty-second
measurement*, of the preceding minute of the developer's real work, decayed and waiting in the
kernel. The window has elapsed before `calibrate` starts. It costs nothing and perturbs
nothing. Its one limitation is that a moment is not a day: a machine measured at 07:00 idle and
the same machine at 15:00 with Xcode indexing are three run-queue units apart
([climb-condition.md](climb-condition.md) §4.3 measured **2.91 per core** on this host
mid-work, against a settled 0.35). `calibrate` prints the reading and the time and records both
in the provenance. It used to say to re-run it mid-session; the daemon now does that itself.

**The baseline is then learned from real use (GOV-B73).** On the reference host, the
calibrations actually run between 2026-11-03 and 2026-12-01 read ambients from 0.31 to 2.29 per
core, cuts of 4.61 to 6.59, depending on the minute each ran in. The daemon already reads the
run queue every second, so it keeps the readings that are not its own load and learns the
baseline from them. [learned-baseline.md](learned-baseline.md) replays 86 days of real use
through the learner: a learned cut would have stayed between 4.60 and 4.79. The rule, with
each constant's measurement in `internal/calibrate/learn.go`:

- **What it learns from.** Eligible samples only (`calibrate.Eligible`). A tick on which a
  build lease is held or a request is waiting does not count, nor does any tick in the 180 s
  (three load-average time constants) after one. A reading the wake filter (§5.6d) is still
  correcting does not count either. The learner never moves while builds are held or waiting:
  it must not learn the load it is meant to cut.
- **What it reports.** The median of the last **72 hours of use**, counted in samples rather
  than wall clock, because a laptop takes no samples while it sleeps. 72 h is the shortest
  window whose hour-to-hour 95th percentile stays within a third of the tolerance below.
- **When it arms.** After **24 hours of eligible use**. From a cold start, every one of 224
  replayed starts was then within **±0.25 per core** of what a calibration under real work
  reads (the following week's median), the worst 0.23 off. A one-shot calibrate lands there
  83% of the time. ±0.25 is under a third of the cut's own margin: the headroom sits at the
  midpoint of an interval 1.76 wide, so a baseline must be 0.88 off before behaviour changes.
- **Bounds.** At most **1.0 per core**, one runnable thread per core, which is saturation by
  definition. Above that the machine is oversubscribed before any build starts, which is load
  to cut and not a baseline. This keeps a week of heavy ungoverned work from drifting the cut
  up until nothing is cut: the cut is never learned above 5.30. At least zero, so the cut is
  never below 4.30, and the shipped-constant floor above still stands.
- **Where it is written.** Into `config.json`, like a calibration: `run_queue_max`, with
  `run_queue_source: "learned"`, `learned_at` and a `learned_from` note naming the hours of use
  and the median. The daemon writes it on the hour, only when it has moved by **0.05** or more
  (7 writes in the 86 days replayed, against 110 at the cut's own rounding). It merges the
  file the way calibrate does, and never writes over a file that changed since it read it.
  The next tick reloads it like any other change, so the daemon's log names the level in
  force. The window itself persists in `~/.claude/governor/baseline.json` across restarts.
- **A calibration still wins.** `governor calibrate` writes a measured cut and marks it
  `calibrate`. The learner replaces it only once it holds **24 hours of use taken after that
  calibration**, so a deliberate calibration is never overruled on evidence older than itself.
  `install` calibrates on every run, an upgrade included, and so keeps a cut that is already
  learned rather than throwing days of use away for one minute's reading. `GOVERNOR_RUNQUEUE_MAX`
  still beats both. `doctor`'s `calibration` check says which kind of cut is in force, and
  for a calibrated one, how many hours of use the learner has collected since.

Re-running `calibrate` while working is therefore no longer needed for the cut. It is still
the way to measure b_max again after the hardware changes, and to put a reading taken now in
force immediately.

**The probe measures something else entirely: effective cores, for `B_max`.** Throughput is
instantaneous and therefore *is* measurable in seconds, which is what separates it from the
run queue. `runtime.NumCPU()` reports 8 on a machine with four performance and four efficiency
cores; the probe measures parallel throughput over single-worker throughput and reports about
**5.6** on that machine (GOV-47; an earlier "about 6.1" came from the estimator replaced below).
It also catches, without enumerating them, every other reason a core is not a core — SMT
siblings, a noisy cloud neighbour, a quota the cgroup reader missed. A calibrated `B_max` may only **lower** the per-tick
`floor(capacity / 1.2)`, never raise it, because that recomputation exists so a cgroup quota
changed under a running daemon is followed within the second.

**The probe's estimator is the second-highest repetition, and it is checked before it is
used.** Contention can only depress the ratio, which is why this section used to specify the
maximum. But a single-worker baseline that runs slow — on an efficiency core, or behind another thread — shrinks the
denominator and reads *high*, and the maximum selects exactly that repetition. Measured over 30 trials on the reference host
([calibration.md](calibration.md) §8): the winning repetition's median drift was **0.123**
against **0.011** for the rest, the maximum ranged **5.01 to 7.05**, and b_max flipped between 4
and 5 on eleven of the thirty. The second-highest keeps the upper envelope that resists
contention, cannot be won by one inflated repetition, and over the same trials ranged
**4.99 to 5.80**, b_max 4 every time. Validated on 23 further probes it was not fitted to:
**5.18 to 5.78**, b_max 4 every time, where the maximum over the same repetitions would have
written 5 on four of them.

**The probe's answer is trusted only when the repetitions it rests on agree.** The second- and
third-highest usable repetitions must be within **6%** of each other (`ProbeMaxDisagreement`).
That is a different quantity from the in-repetition drift check, which every repetition of the
runs GOV-47 was filed over passed; and it is not the spread, which over the same trials did not
predict a bad answer (+0.12 correlation, against +0.61 for this gap). A disagreeing attempt is
measured once more, and a second disagreement **declines**. In validation two probes of 23 needed
the second attempt and none declined. The check bounds the probe's disagreement with itself, not
its error: one later live run read 6.30 from repetitions that agreed, which is an escape no
comparison between repetitions can catch ([calibration.md](calibration.md) §8.4). `calibrate`
prints every repetition so the next one can be diagnosed. A declined, skipped or failed probe
derives nothing: the stored b_max is kept and the output says so, and where nothing is stored,
b_max is written as uncalibrated (zero) rather than as the raw core count — which on the
reference host would be 6 against a measured 4. The run-queue cut is resolved the same way and
independently: each output is kept or replaced on its own measurement.

**Ambient load does not predict the probe's answer, so `calibrate` gives no advice about it.**
Across both batches, loadavg1 ran from 2.1 to 30.7 where the probe ran, and the answer's
correlation with ambient run queue was −0.05 and −0.02. The advice `calibrate` used to print —
re-run it mid-session — was about the run-queue cut, whose baseline *is* the ambient load. Since
GOV-B73 the daemon learns that baseline itself, and the output says so. The probe is announced before it runs, is about 3.8 s of load per attempt, and declines
outright on a machine already loaded past 4.0 per core, where it would be measuring the other
workload.

**Not calibrated: the setpoint, and the EWMA window.** Both would be numbers no code reads. The
setpoint stopped being a control input when GOV-32 removed utilisation from the loop. The EWMA
window smooths CPU, which after the same change survives only as the diagnostic column `status`
and `tools/sweep` report — and the one alternative, smoothing the run queue instead, is worse
than leaving it alone, because `loadavg1` is already a one-minute average and the loop is
already the slower of the two on a rising edge. Writing either would be the exact failure GOV-32
named when it struck the setpoint from GOV-25's own acceptance criteria.

**A calibration takes effect on the running daemon's next tick, with nothing restarted.** The
daemon stats `config.json` once per sampling tick and reloads it when the file's identity
(existence, mtime, size) changes; a `calibrate` written under it, by hand or by `install`, is
being served within a second (GOV-44, GOV-B22). That is why `install` can start the daemon
before it calibrates — so the measurement sees the machine as the governor will find it — and
still finish on the new numbers. The stat costs about 2 µs a second, against §5.1's
1%-of-a-core bar (`BenchmarkConfigStamp`). The reload keeps both rules above: b_max still only
lowers `MaxSlots(capacity)`, and `GOVERNOR_RUNQUEUE_MAX` still beats the file. A file that has
gone bad — unreadable, malformed, a newer schema — is logged and the daemon **keeps the
calibration it had**, rather than falling to the compiled-in defaults, which are the looser
limit. §13.4 has the rest.

[calibration.md](calibration.md) carries the re-sweep of the threshold against this loop.

### 5.3 Thermal

On Apple silicon this was expected to be the signal that matters most, and it is certainly the
one most likely to be done badly. It has since been measured and demoted to a backstop — see
*Measured, and it did not move* below before you design against it. `powermetrics` gives far
more detail and requires `sudo`, which kills the install
story — it MUST NOT be a dependency. `ProcessInfo.thermalState` is public API, needs no
privileges, and returns `nominal | fair | serious | critical`. A ~20-line Swift or cgo shim
exposes it to Go.

Anything other than `nominal` takes `B` to `B_min` immediately, with hysteresis on the way
back up: require `nominal` for three consecutive ticks before the additive increase resumes,
so the budget does not oscillate against the thermal governor.

> **Superseded as to the trigger by §5.2 (GOV-15):** the floor fires at `serious` and above,
> not at `fair` — `signals.Thermal.Severe()`, which is what the daemon passes the loop. The
> paragraph above is the original rule, kept as written; §5.2 has the measurement that
> narrowed it.

**Built (GOV-13).** The shim is cgo, inline Objective-C in `internal/signals/thermal_darwin.go`
under `//go:build darwin && cgo`, linking `Foundation` and nothing else — no subprocess, no
`sudo`, no third-party dependency. `internal/signals/thermal_other.go` carries the complement
constraint and returns `unknown`, which is what makes "degrades rather than fails to build"
structural rather than aspirational: off darwin the shim is not compiled at all, so no host
needs a C toolchain to build the governor.

`Thermal.Elevated()` is the only place the cut rule is written down. It is true for `fair`,
`serious` and `critical`, and false for `nominal`, for `unknown`, and for any state a future
macOS adds that this version cannot name. Callers ask `Elevated()`; a caller that writes
`thermal != nominal` itself reintroduces exactly the bug §13.5 warns about, and pins every
Linux budget at `B_min` forever.

**Measured, and it did not move (GOV-13).** Ten minutes of saturating 8-core FP load on the
M1 Air (8 cores / 4 P-cores, fanless), loadavg peaking at 66, and `thermalState` never left
`nominal`. Corroborated three ways: an independent Swift read of the same API returned 0, the
raw notify key `com.apple.system.thermalpressurelevel` read 0 throughout, and `pmset -g therm`
recorded no thermal or performance warning level. The shim is not the problem — it agrees
exactly with the platform. The API is simply conservative on Apple silicon.

Injecting a level to force the other states needs privileges, so it was not attempted; the
`fair` / `serious` / `critical` branches are covered by testing the raw-value mapping directly
instead (`thermalFromRaw`), which is why that mapping is split out of the cgo file.

This demotes the opening claim of this section. Thermal is a **backstop, not the controller**:
it is real, it is free to read, and when it fires the budget should floor immediately — but on
this chassis it does not fire under exactly the load this project exists to manage. CPU
utilisation and run-queue depth do the actual work in §5.2, which makes the setpoint tuning in
GOV-15 the thing that determines whether the governor is any good. Do not tune the loop
expecting thermal to intervene, and do not read a steady `nominal` as evidence the machine is
comfortable. One machine, one run — but the direction is clear enough to design against.

**It throttles, and nothing the governor reads can see it (GOV-B54, measured 2026-11-27).**
GOV-13 established that `thermalState` does not move. It did not establish whether the chip
slows down anyway, which is the question that matters for a budget. GOV-B54 answered it with
`powermetrics` run by hand under `sudo` as a **one-off instrument** — never by the product, which
the no-sudo rule still forbids — next to the governor's own 1 Hz trace, on the same fanless M1
Air (4 P-cores at 2988 MHz all-core / 3204 single-core, 4 E-cores capped at 2064).
`tools/throttlecheck` joins the two and calls a throttle when a 60-second median of the busy
P-cluster's frequency stays below 90% of its opening peak. Per-second rows and summaries are
in `docs/data/thermal-throttle/`.

| Run | Load | P-cluster | First under 90% | `thermalState` | `kernel_task` | Budget |
|---|---|---|---|---|---|---|
| Idle | none, 60 s | 7% busy | — | nominal | 28 ms/s | 3 |
| A | GOV-13's 8× FP spin, 30 min | 2988 → **1682 MHz (56%)** | 17 s, confirmed 1 min | nominal for 23m51s, then `fair`; never `serious` | 22–34 ms/s, flat | 3 throughout |
| A2 | the same, repeated with the probe, 30 min | 2988 → **1538 MHz (51%)** | 24 s, confirmed 1 min | nominal for 25m24s, then `fair` | 31 → 39 ms/s | 3 throughout |
| B | 4 workers looping cold `go build` + `go test`, 31 min | bursts dip to ~2550 (84%) and recover | 4m5s | nominal throughout | 55–125 ms/s, follows the bursts | 3 throughout |

What that says:

- **The throttle is real, fast and deep.** Under saturation the P-cluster is below 90% within
  half a minute and at about 1700 MHz by minute seven: the four P-cores deliver roughly 56% of
  their cool throughput for the rest of the run. The E-cluster held 2064 MHz throughout; it is
  the P-cluster that is cut.
- **`thermalState` lags it by ~24 minutes and never reaches the cut level.** `fair` arrived 24–25
  minutes into each saturating run; `serious`, the level §5.2 floors on, never came. The
  archived trace (1.64 M samples, Sep 8 – Nov 1) has 20,185 `fair` samples and zero
  `serious` or `critical` (`fair-excursions.txt`). GOV-03's 150-minute `fair` excursion is the
  same phenomenon, not noise: it sat on two hours of cpu 0.99 and run queue 8–45.
- **It is clock scaling, not stolen CPU.** `kernel_task` did not rise under the saturating runs
  (22–39 ms/s against 28 idle), so the thermal response here is DVFS, not `kernel_task`
  occupying cores. Nothing extra shows up in loadavg or the run queue, and CPU utilisation reads
  0.998 whether a core is at 2988 MHz or 1682: **a throttled core is still a busy core**, so
  none of §5.2's inputs can see the loss. In run A the run queue stayed 1.4–4.6 against a cut at
  5.07, so the budget never moved off 3.
- **A real build fan-out throttles mildly.** Cold builds are bursty (mean CPU 0.40); bursts
  pull the busy P-cluster from ~2970 to ~2550 MHz and it recovers between them. This is the
  load the governor actually manages, and the cost there is about 15% in the bursts, not 45%.

Done-when clause 2 asked for a sudo-free signal to be evaluated against the same run. The
candidate was `tools/clockprobe`: once a second, a user-interactive-QoS thread spins 2 ms to be
moved to a P-core, then times a 3-cycle-per-iteration integer chain in thread CPU time (an
absolute clock reading, immune to scheduling contention) and a 16-lane FP block whose ratio to
the chain says which kind of core ran it (P 0.084, E 0.167, whatever the clock). Against run
A2 it **missed the throttle**:

- **Its readings are right when it lands on a P-core.** The 21 it got during the load ran
  2987 → 2387 → 1943 → 1728 → 1500 MHz, on the M1's actual P-cluster frequency steps, tracking
  `powermetrics` (median error +90 MHz).
- **It almost never lands there under load.** 21 of 1,801 ticks (1%) reached a P-core; the
  rest ran on E-cores and read a flat 2063 MHz. Even idle the spin won only 39% of ticks before
  the load and 13% after it. With eight threads holding the four P-cores the scheduler keeps a
  once-a-second thread on the E-cluster whatever its QoS, and macOS gives unprivileged code no
  affinity call to override it. This is the trap the story named: the probe cannot control its
  placement, so it is blind exactly when it would matter.
- **Cost was within budget** — mean 0.50% of a core, max 0.61%, against the sampler's 1%.

The private IOReport (per-cluster frequency-state residency) and IOHID (die temperature
sensors) interfaces need no sudo and no placement, and were not evaluated by GOV-B54; GOV-B60
evaluated both, below.

**Consequence (as of GOV-B54).** The thermal trigger is unchanged: it still floors at
`serious`, and on this chassis that is effectively never. The governor's budget does not
account for a P-cluster running at half speed after the first minute of sustained load — it
will grant the same concurrency to a machine delivering 56% of its throughput. Reproduce with
`tools/clockprobe`, `sudo powermetrics -i 1000 --samplers cpu_power,thermal,tasks` and
`go run ./tools/throttlecheck -pm … -marks … -run … [-probe …]`.

**IOReport reads the throttle exactly, without sudo (GOV-B60, measured 2026-11-27).**
`tools/clusterwatch` reads what the hardware counts rather than timing anything, so it needs no
P-core:

- **The clock**: IOReport's "CPU Stats" / "CPU Complex Performance States" channels give, per
  cluster, cumulative 24 MHz ticks spent idle and in each DVFS state (`PCPU`: `IDLE` plus 15
  states on the M1). Two samples a second apart, weighted by the frequencies in the IORegistry
  `pmgr` entry's voltage-state tables, give the average active clock — the number powermetrics
  prints as "HW active frequency". The table is matched to the cluster by state count
  (`voltage-states5-sram`: 15 entries, 600–3204 MHz; `voltage-states1-sram`: 5, to 2064), not
  by a hard-coded name, and a chip whose counts match no table or more than one is unknown.
- **The temperature**: the hottest of the IOHID sensors named `pACC MTR Temp Sensor<n>`, the
  P-cluster's own, ignoring readings outside 0–130 °C (some sensors report −21.6 °C
  placeholders).

Both run as an ordinary user with no entitlement. Both are private, so every symbol is
resolved with `dlsym` at run time and every failure — library or symbol missing, no channel,
an unmappable chip, a counter that went backwards, unparseable output — makes that second
`unknown`, never a guess; thirteen such shapes are tested. Against run A3, a repeat of run A
with powermetrics by hand:

| | clockprobe (GOV-B54, run A2) | clusterwatch (run A3) |
|---|---|---|
| Busy seconds with a P-cluster reading | 21 of 1,774 (1%) | **1,773 of 1,773 (100%)** |
| Error against powermetrics | median +90 MHz | **median 0, \|error\| 2 MHz** |
| Correlation with powermetrics | 0.844 (21 s) | **0.995** (1,773 s) |
| Saw the drop | no | **yes** (but read high above the all-core cap; see GOV-B61 below) |
| Cost (of one core) | 0.50% mean | **0.23% mean, 0.38% max** |

clusterwatch's own verdict put the drop at 27 s against powermetrics' 39 s. GOV-B60 called
that a reference artefact; GOV-B61 found it is a reading error, confined to the top of the
range: for the first 21 fully-busy seconds clusterwatch read 3204 MHz where powermetrics read
2988, and the 2 MHz median holds only below that (see *The all-core cap*, below). A3 itself
throttled less than A and A2 (to 1823 MHz, 61%), and `thermalState` stayed nominal for all
thirty minutes.

**Temperature saturates, so it says "at the limit" but not how much.** The P-cluster went
from 62 °C to 95 °C in 21 seconds and then held at 96–99 °C for the rest of the run while the
clock fell from 3131 MHz (10–30 s) to 2381 (1–2 min), 2032 (5–10 min) and 1851 (20–30 min). The
controller pins the die at its limit and pays for it in clock, so temperature correlates with
the clock at only −0.08. It does lead — 95 °C arrived before the clock was 10% down — but a flag
that is either on or off cannot say whether the machine is giving up 10% or 40%.

**Decision: wire the clock, not the temperature.** IOReport frequency residency is the signal:
it is exact against powermetrics, available every second however loaded the P-cores are, and
costs a quarter of the sampler's budget. Temperature adds nothing the clock does not already
show and is not wired. GOV-B61 wires the clock in behind the `Sampler` interface and decides
what the budget does when the busy P-cluster runs slow. This story changes no budget behaviour;
GOV-B61's rule follows.

**The all-core cap: IOReport reports the requested state (GOV-B61, measured 2026-11-27).**
Comparing clusterwatch with powermetrics second by second over A3's opening: for the first 21
fully-busy seconds IOReport put the P-cluster in its top DVFS state, 3204 MHz, while
powermetrics reported 2988 — a steady +216 MHz. The per-core channels (`CPU Core Performance
States`) say the same: all four cores in the top state with all four busy. The M1 delivers
3204 only with one or two P-cores active and caps the cluster at 2988 with more, and IOReport
reports the state requested, not the cap applied. Below the cap they agree: median |error| 3
MHz over seconds 30–120, 2 MHz over the last twenty minutes. No unprivileged source reports the
cap, and the voltage-state table does not mark it. So the sampler's `p_frac` is the clock over
the TABLE TOP (3204, read from the silicon), a cool fully-busy M1 reads 1.00 where the truth is
0.93, and every reading below 0.93 is exact. A throttle is by definition below the cap, so a
cut level set under it is untouched by the error.

**The clock cut (GOV-B61).** When the busy P-cluster runs slow, the budget is cut exactly the
way the run queue cuts it: a new cause, `clock`, in the §5.2 loop.

```
# per tick: the P-cluster's contribution to a 60-tick window
f = p_frac  if p_clock known and p_active >= 0.95
f = 1.0     otherwise            # idle, or unknown: never slow, by construction

clock slow  = median(f over the last 60 ticks) < 0.78     # cut:   B = max(B_min, B // 2)
clock clear = median(f over the last 60 ticks) >= 0.84    # until clear after a cut: hold, no climb
```

The constants are the GOV-B54/B60 runs, not a guess (`docs/data/thermal-throttle/`). Below the
cap IOReport and powermetrics agree, so powermetrics' per-second clock stands in for both.
Holding a 60-second median of the busy clock below each candidate level:

| Cut level | of table top | Run A | Run A2 | Run A3 | Run B (real build fan-out) |
|---|---|---|---|---|---|
| 2689 MHz (GOV-B54's "90% of 2988") | 0.84 | cut at 60 s | 60 s | 69 s | **6 cuts**, 148 s held |
| **2500 MHz** | **0.78** | **60 s** | **70 s** | **90 s** | **never** |
| 2390 MHz | 0.75 | 69 s | 84 s | 115 s | never |

0.78 is the highest level that never cut during the build fan-out, which loses about 15% in
bursts and recovers between them — the governor's ordinary load, which this cut must not
fight. It still catches every saturating run within 90 s and holds through all thirty
minutes. Clearing at 0.84, the old 90%-of-2988 line, is the hysteresis: a clock hovering at the
cut level does not flap the budget.

Why these choices:

- **A cut, not a ceiling scale.** It is the same machinery, wording and AIMD shape as the run
  queue's — `cut clock (ceiling N)` in `governor status`, `cause=clock` in `daemon.log` — and a
  ceiling scale would need the all-core cap, which nothing unprivileged reports. On this Air
  (ceiling 3) both land at one slot within two ticks of a sustained throttle. Decided with
  Peter, 2026-11-27.
- **Composes by OR** with the run queue, swap-in and thermal: any cause cuts, and the budget
  climbs only when none is holding it. The clock sees what those cannot (CPU 0.998 and a run
  queue under its cut throughout run A); it does not replace them.
- **Only a busy cluster counts.** An idle P-cluster clocks itself down to 600–1400 MHz by
  design; counting it would cut an idle machine. Below 95% active, a tick contributes 1.0.
- **Unknown never cuts.** Linux, a CGO_ENABLED=0 build, a macOS without IOReport and every
  failed read contribute 1.0, the way thermal's `unknown` is nominal.
- **Relative to the table top, which comes from the machine.** On another chip the table, and
  so the top, are that chip's own. Whether 0.78 suits a chip with a different multi-core cap is
  unmeasured; on a chip whose tables cannot be mapped the reading is unknown and the cut is off.
- **A wake resets the window and then ignores the clock for 45 ticks (GOV-B48, GOV-B85).**
  The window is refilled with 1.0 at a wake, so a pre-sleep cut does not survive the sleep, and
  for the next `ClockWakeGraceTicks` = 45 ticks every tick contributes 1.0 whatever the cluster
  read — the way memory is not read for 30 ticks after a wake (§5.3a). The reset alone was not
  enough: a just-woken M1 dips its clock under load for up to a minute, and 31 slow ticks move
  the median whatever filled it (the false cuts under GOV-B63 below). 45 covers the dips the
  week recorded and still cuts a throttle that is real from the wake onward by 45 + 31 = 76 s,
  inside the 90 s the saturating runs are held to. Each wake restarts the grace and clears any
  hold, so DarkWakes every few minutes cannot leave the clock held.
- **Both levels can be overridden in `config.json` (GOV-B63)**, the way the run-queue cut can,
  because 0.78 is four runs on one machine. `clock_cut_frac` and `clock_clear_frac` set the cut
  and clear levels as fractions of the table top; either may be set alone and the other keeps
  its built-in value. The pair must satisfy `0 < clock_cut_frac < clock_clear_frac < 1`. A pair
  that does not — an explicit 0, a value at or over 1, a clear level not above the cut, or one
  key set past the other's built-in level — is rejected whole: the daemon runs on **both**
  built-in levels, says why in its log, and `governor doctor` warns on its `clock` line. It
  never crashes. `calibrate` does not write these keys and carries them through unchanged.
  The override takes effect within a second of the file changing, like a calibration, and the
  `cause=clock` log line prints the cut level actually in force (`cut=0.78` by default).
- **A week of real use on this Air (GOV-B63).** Counted from `daemon.log` and the 1 Hz trace,
  2026-11-29 13:06 to 2026-12-06 13:06 EST, under 0.1.10 and then 0.1.13, which carries GOV-B61
  unchanged. Files: `docs/data/thermal-throttle/week-B63/`.

  | | |
  |---|---|
  | Trace | 485,446 samples, 80.3% of the week. The other 33.2 h is sleep: the daemon logged 32.6 h "away" over 211 wakes |
  | `p_mhz` missing | 11 samples, the first 11 s of the week, while the sampler started. No other gap |
  | P-cluster ≥95% busy | 60% of traced seconds |
  | `cause=clock` cut lines | **77, in 43 episodes**: 34 are `4->2` then `2->1` a tick later, and 9 are a single `3->1`. In the same week `cause=run-queue` cut 261 times |
  | Real sustained throttles | **41 episodes, 73 lines.** At every one, the cluster was 100% busy at the median, with 42–60 busy ticks in the 60 s window. The busy clock's median was 2376–2535 MHz (middle 2495). It stayed under the clear level for 36 s to over an hour after the cut (middle 225 s). `thermalState` was `fair` in 8 episodes and `nominal` in the rest |
  | False cuts | **2 episodes, 4 lines**: 2026-12-04 12:27:37 and 13:12:45 EST, each 36–48 s after a wake |

  **The real cuts land on this Air's steady state under ordinary work.** In 36 of the 41 episodes
  the busy clock's 60 s median was 2470–2535 MHz, around the cut level itself (2500). The other
  five were at 2376–2454. The cluster
  rests between the 2388 and 2592 MHz DVFS states for minutes at a time. That is 83% of the 2988
  all-core cap, so it is a real throttle by the definition GOV-B61 used, not a reading error. Over
  this week it cut about six times a day. The work at the time was ordinary sessions: 19–67
  Claude processes, 0.1–2 cores of Claude CPU, and machine CPU 0.43–0.86. In 7 episodes no
  governed lease was held at all. Run B, the build fan-out 0.78 was tuned not to cut, dipped in
  bursts and recovered. A week of mixed sessions holds the cluster busy long enough to settle there
  instead. This does not make 0.78 wrong by its own definition: every one of these cuts was below
  0.78 with the cluster busy. It does mean the default fires on routine sustained load on a
  fanless M1. A user who would rather it fire only on a deep throttle can set
  `clock_cut_frac: 0.75` (2403 MHz) in `config.json`. Replayed on the trace, that would have
  kept one of the 41 episodes (2026-12-04 23:07, 2376 MHz), plus the two false cuts below. The default is unchanged. Changing it is a decision about what the cut is
  for, not a correction.

  **The two false cuts are a post-wake transient, not a threshold problem.** In both, the clock
  read the table top for 3–5 s after the wake. Then, still 100% busy, it fell to 828–956 MHz,
  far below any thermal response a cool chip just out of sleep could produce. It stayed there for
  about 40 s and returned to 3204 MHz under the same load. The wake had reset the clock window to
  1.0 (§5.2, GOV-B48), but 31 slow ticks out of 60 move a median whatever filled the window
  before. Across the week's 214 wakes, 72 had at least one busy-slow tick in their first two
  minutes. Most had fewer than 20, and 5 reached the 31 a cut needs. Lowering the cut level would
  not fix it: these readings were at 30% of the top. **Fixed by a wake grace for the clock
  (GOV-B85), the way memory has one (§5.3a):** for `ClockWakeGraceTicks` = 45 ticks after a wake
  the clock contributes 1.0. In the two traces in `windows.tsv`, 12:27's dip ends 38 s after the
  wake and 13:12's leaves 13 of its 40 slow ticks after 45 s, short of the 31 a cut needs; the
  most any wake had in `summary.txt` is 41. `TestThePostWakeClockDipDoesNotCut` replays that
  shape, and `TestAThrottleFromTheWakeStillCutsAfterTheGrace` holds a real throttle from the wake
  to a cut by tick 76.

**Verified on the M1 Air (GOV-B61, 2026-11-27).** This build's daemon, with this machine's
calibrated config and `GOVERNOR_RUNQUEUE_MAX=1000` so the run-queue cut could not act and any
cut had to be the clock's, in its own state directory beside the installed daemon:

| Phase | P-cluster (busy seconds) | Budget | `daemon.log` |
|---|---|---|---|
| Idle, 5 min | never busy (8–15% active, 1060–1170 MHz) | 3, unchanged | — |
| 8× FP load, 12 min | 2655 MHz (min 1) → 2173 → 1973 → 1777 (min 12), 0.55 of top | **1 from 67 s** | `cut 3->1 cause=clock … ceiling=3` at 67 s |
| After, 3 min | idle | **3 again at 90 s** | `restore 1->3 cause=idle` |

`governor status` read `cut clock (ceiling 3)` and `p-cluster 100% busy at 1813 MHz, 57% of its
3204 MHz top` six minutes in; `thermalState` was nominal throughout and none of 1,204 clock
readings was unknown. The 67 s matches the replay of runs A–A3 (61–92 s). Files:
`docs/data/thermal-throttle/run-C-clockcut/`.

With the run queue left on, as it is in normal use, it would have cut too: an earlier attempt
at the same run recorded the run queue climbing to 26 per core by minute 11, as everything else
on the machine (browser renderers holding a core between them) queued behind a P-cluster at
half speed. The clock is first to see a sustained throttle, at about a minute; the run queue
follows once the work it slows has piled up. Both name the same cut.

**The cgo constraint has a release consequence.** `CGO_ENABLED=0` on darwin builds cleanly and
is thermally blind — it reports `unknown` on a Mac, silently, and looks precisely like a cool
machine. `make cross` builds exactly that binary, because a local cross-compile cannot link
another platform's C toolchain; it is for checking that the four targets still compile, and its
darwin output MUST NOT be shipped. The released darwin binaries are the ones CI builds natively
on a macOS runner with `CGO_ENABLED=1` (GOV-19). `governor status` is the check: on a Mac it
must not say `unknown`.

### 5.3a Memory (GOV-B53, decided 2026-11-23)

§5.1 has listed memory pressure as a secondary cut trigger since the first draft, and GOV-12's
paragraph says §5.2 acts on it. Until GOV-B53 nothing did: the daemon sampled
`MemoryPressure` and `SwapInBytesPerSec`, reported them in `status`, and the controller read
neither. It was found on 2026-11-22 diagnosing a 90%+ CPU reading with `kernel_task` at 200%
and Docker, Xcode, Chrome and VS Code open. That incident's cause was never confirmed, so this
section makes no claim that memory caused it. It closes the gap between spec and code.

**The loop cuts on swap-in rate, smoothed by a 30 s EWMA, at 64 MB/s.** Over that, `B` is halved
like the run-queue cut, and the cut is named `memory` on every surface that names a cut. It
does not climb again until swap-in has been at or under the cut for 30 consecutive ticks. An
unreadable counter is never pressure. For the 30 ticks after a wake, memory is not read, and the
daemon restarts the EWMA across the sleep. The P-cluster clock has the same kind of grace, 45
ticks (`ClockWakeGraceTicks`, §5.3), measured rather than derived: GOV-B63's week recorded the
post-wake clock dip it covers. The branch sits after the run queue in §5.2, so a
tick on which both would cut halves once and names the run queue.

**Two candidates measured useless on this machine, and one silent defect.**

- **Free memory never leaves a narrow high band.** `MemoryPressure = 1 − available/total` over
  74,177 Phase 0 samples (2026-11-22/23): p10 0.80, p50 0.84, p90 0.85, max 0.90, with Docker
  Desktop's 8 GiB VM resident throughout. A threshold on it would either never fire or never
  clear. It is still sampled and traced; the loop does not read it.
- **The kernel's own verdict is erratic.** `kern.memorystatus_vm_pressure_level` (no privileges)
  read 2 ("warn") on every one of 1,799 ordinary ticks. Under a real thrash it moved between 1,
  2 and 4 and sat at 1 ("normal") for the last minute of it, while swap-in was still running at
  tens of MB/s. GOV-13 found the same of `thermalState`: an API that is cheap to read is not
  thereby a signal.
- **Swap-in had never been read on macOS.** gopsutil's darwin `SwapMemory` fills Total, Used and
  Free from `vm.swapusage` and leaves `Sin` at zero, so `SwapInBytesPerSec` read 0 on every Mac
  on every tick. That zero looked exactly like an unpressured machine. `internal/signals/swapin_darwin.go`
  now reads `vm.compressor.swapper.swapins_total` × `vm.pagesize`, a sysctl with no privilege
  and no cgo, and it agrees with `vm_stat`'s Swapins to the page. Linux keeps gopsutil's
  `/proc/vmstat` `pswpin`. `Sample.SwapInKnown` separates "nothing is swapping" from "this
  platform would not say", and only the first is a reading. Trace records carry
  `swap_in_bytes_per_sec` from schema v4, absent rather than zero where it was unknown.

**The measurement, both sides, one machine.** M1 Air, 8 cores, 16 GiB, 22 GiB already in swap,
113 days up. Recorded at 1 Hz from the same counter the sampler reads.

| Window | Raw MB/s p50 / p90 / p99 / max | 30 s EWMA p50 / p90 / p99 / max |
|---|---|---|
| Ordinary use, 35 min: Docker VM up on every tick, other sessions working, a full `go test ./...` inside it | 2.7 / 24.5 / 123.7 / 385.9 | 7.1 / 22.8 / 32.0 / **36.7** |
| Controlled thrash: 6 GiB of incompressible memory swept for 150 s | 44.4 / 242.6 / 395.1 / 448.5 | **80.6** / 142.3 / 170.4 / 172.9 |

Ordinary use is bursty: 112 raw bursts over 20 MB/s, none longer than 8 s, the tallest 386 MB/s
for one second (an app brought back to the front). That is why the window is 30 s and not CPU's
5 s. At 5 s ordinary use reaches 94.9 MB/s and overlaps the thrash; at 30 s it stays under 37.
Against the 30 s series:

| Cut at | Ordinary ticks over | Thrash: first over | Thrash ticks over | Clears after thrash ends |
|---|---|---|---|---|
| 40 MB/s | 0 / 1,799 | +11 s | 93% | 86 s |
| 50 MB/s | 0 / 1,799 | +13 s | 92% | 79 s |
| **64 MB/s** | **0 / 1,799** | **+16 s** | **90%** | **49 s** |
| 75 MB/s | 0 / 1,799 | +17 s | 82% | 44 s |
| 100 MB/s | 0 / 1,799 | +34 s | 25% | 31 s |

**Chosen: 64 MB/s**, 1.74× the ordinary peak. Below 50 the margin over one busy afternoon is too
thin to trust. Above 75 the cut arrives after most of the damage. Clearing 49 s after the probe
ended is not lag. Swap-in continued after it as the sessions it had evicted paged back in, and
that is still pressure.

**Clause 2's own question, answered.** With Docker running, the memory cut fired on **0** of
1,799 ordinary ticks. The trigger does not sit tripped while Docker runs; the level signal and
free memory both would have.

**What is not measured, stated.**

- **A real wake.** No session can sleep this machine on demand. `vm.compressor.swapper.swapins_darkwake`
  read 0 throughout, so DarkWakes are not where swap-in comes from here. The 30-tick grace and
  the EWMA restart are a guard derived from the window, not from a measured wake. A wake whose
  page-in outlasts them would show as `cause=memory` within a minute of a `machine was away`
  line in daemon.log.
- **Any other machine.** The number comes from a 16 GiB machine that lives in swap. On a 64 GiB
  workstation ordinary swap-in is likely to be near zero, which means it would not cut there
  rather than cut too often: the fail-open direction. `governor calibrate` does not measure
  this yet, and `SwapInMax` is a constant, as `RunQueueMax` was before GOV-25.

### 5.4 Attributed cost — measured, and NOT built

**This section used to propose a predictive budget. It was measured in GOV-B03 and the
proposal was dropped; what follows is the negative result, kept because a design that was
tried and rejected is worth more written down than deleted.** The loop is AIMD over build
slots, §5.2, and the cost per slot is the constant `budget.SlotCores`.

The original text, withdrawn rather than edited, so the claim can be read as it was made:

> **5.4 Attributed cost (Phase 2 refinement, not v1).** Raw host CPU% cannot tell a build from
> Chrome. Sum CPU across the `claude` process tree and its children, divide by the count of
> confirmed leases, and you have a live estimate of the marginal cost of one more agent — so
> `B = headroom / cost_per_agent` predicts instead of reacting. Build this only after Phase 0
> shows the per-agent cost is real and measurable.

Two things happened to it. **Phase 0 withdrew its unit**: per-*agent* cost is not measurable on
this instrument at all — the sampler is host-wide and the machine never ran fewer than three
concurrent sessions (phase-0-findings.md §1). GOV-B03 re-scoped the section to cost per *build*,
per cost class, which is measurable. **Then the measurement refused it.** The evidence is
docs/bash-corpus.md §8; the four findings, shortest first:

- **The cost class explains 9% of the variance** in gated build cost (eta-squared 0.090). 91%
  lies within the class.
- **Within-class spread swamps between-class separation**: Heavy's p90 is 4.3x Medium's, but
  Medium's own p99/p50 is 8.0x and its cv is 1.22. The same shape §5.6a found for hold time,
  now confirmed for the quantity the classes exist to predict.
- **Per-class cost is non-stationary and it is not a mix shift.** Medium's mean moved 5.1 sigma
  between halves of the corpus, and the `go` family each moved 1.7–2.6x *on its own*. A finer
  grain does not escape it.
- **Sized correctly it reproduces the constant.** A saturation-protecting loop must size by the
  p90 (§5.5). Medium's measured p90 is 1.086 against `SlotCores` = 1.2 — B=7 against B=6 on
  this host. Sizing by the *mean* instead gives B=11, which is ~12 cores of expected peak on
  8 cores: the overshoot the proposal's own acceptance criteria forbade.

**The general lesson, which outlives this section.** The statistic that makes a predictive
budget look valuable is the mean, and a loop whose job is to avoid saturation cannot size by
the mean. Once it sizes by the tail instead, the live estimate and a well-chosen constant are
the same number, and the constant cannot oscillate. That is an argument against predictive
sizing *for this controller*, not against attribution as an instrument — attribution is what
produced these numbers.

**What survives as a real, smaller question.** Estimation *per command shape* is tractable for
`pytest` (cv 0.53) and, on spread alone, `xcodebuild` (0.40–0.55) — and intractable for
`go test`, which is the most common expensive shape, carries the corpus's 7.4-core maximum, has
a cv of 1.30 and drifted 3.4 sigma. So it is tractable where it is least needed. That is a
per-host correction of `SlotCores`, not a change to the control law, and it is backlog.

### 5.5 Classification: which `Bash` is build-shaped

Phase 0 moved the control variable from agent count to build and test concurrency (§7 of
docs/phase-0-findings.md). That makes `Bash` the gated tool, and `Bash` fires 184–2,221 times a
day against the gate's 0–37. **Leasing per call is not an option, so a predicate is required,
and the predicate is the hard half — pointing the matcher at `Bash` is the easy one.**

`internal/classify` is that predicate. It is a pure function of the command text with no I/O,
called **gate-side before the daemon is contacted**, because the obvious alternative — ask the
daemon about every command and let it answer "not gated" — is a socket round trip on `cat`.

**The measured behaviour, from docs/bash-corpus.md, which is normative for anything built on
top of it:**

| | |
|---|---|
| Catch rate | 53.0% of expensive commands (35.2% held out) |
| False positives | 35.7% of cheap commands (28.8% held out) |
| Gated share | 18.4% of all `Bash` calls |
| Cost captured | 78.6% of measured child core-seconds |
| Cost of classifying | ~5 µs per call |

"Expensive" is **peak child cores ≥ 1.0** during the command. Peak, not mean: a cold
`go test ./...` measures 0.06 cores *mean* over 44 s because compilation is bursty and test
binaries then block on I/O, and a loop protecting against saturation must size work by its
peak.

**The ceiling is the number to design against.** Of 115 expensive commands, 61 name a
recognisable build tool and **all 61 are caught**; 54 name none and **none is caught**. The
misses are ad-hoc `python3` scripts, a pathological `grep` over a 100 MB binary, a `DerivedData`
sweep. No table edit reaches them, and a predicate that tried would have to gate `grep`. If a
later story needs that 47%, the mechanism is reacting to observed load after a command starts —
not a better predicate.

**Cost classes are a prior, not a constant.** `Class.ExpectedPeakCores()` returns 0.1 / 1.2 /
4.5 cores for Light / Medium / Heavy, from measured p90 peaks. They are a floor: the window
under-represents heavy modes. And they cannot be right everywhere, because **the same tool is
not the same cost in two repositories** — `uv run pytest` in one project here is expensive in
0.7% of 148 calls, while `python -m pytest` in another is among the most expensive commands on
the machine. A per-host table keyed on command shape, seeded from these classes and corrected
from what the sampler observes, was the design this pointed at.

**That table was measured and NOT built either. GOV-B14 was dropped on 2026-09-23.** It was the
residue of GOV-B03 (§5.4) and it failed for the same reason one grain finer down.
docs/bash-corpus.md §9 carries the measurement; the short form is that the table would have had
to be sized by the **p90**, and a shape's p90 is *less* stable than its mean, not more:
`go test` moved 3.90x between the corpus's halves with non-overlapping confidence intervals,
against an in-scope correction to `SlotCores` worth **9%** inside a noise band of 156%.

`Class.ExpectedPeakCores()` therefore remains a constant, and the classes remain a prior that is
never corrected from observation. **The one finding worth carrying forward is that `pytest`'s p90
is genuinely stable (1.06x across halves, a 9%-wide interval) and sits 28% below `SlotCores`** —
which cannot be collected by correcting a constant, because `B` is global and one `go test` burst
at ~4 cores a build would saturate a machine sized for pytest. Collecting it needs a lease that
costs what its shape costs, which is a change to this section's arithmetic rather than to its
numbers. **That was GOV-B15, and it was dropped on 2026-11-02**, not because the admission rule
resisted it — leases already carry fractional weights and fair share already sums them — but
because nothing the shipped product records can re-measure a shape's p90 on another host.
docs/bash-corpus.md §10 carries the reasoning.

**18.4% of calls taking a lease is a reduction, not cheapness.** It turns a 220× problem into
roughly an 11× one. §4.4's performance budget was priced for a gate firing a few dozen times a
week and must be re-derived against the 11× figure before `Bash` is actually gated.

### 5.6 How long a `Bash` lease lives, and why the reaper is the primary mechanism

A subagent lease is returned by `SubagentStop`, and the TTL is a backstop for the rare lost
event. A subagent still working at the TTL is renewed rather than reaped (§5.6e). **A `Bash`
lease is not like that.** `hook-surface.md` §19 measured `PostToolUse` on
`Bash` and found it wrong in both directions: absent when the command failed, and present while
the command was still running when it was backgrounded or timed out. Invariant 2's posture —
*assume the stop hooks never fire; leaks are the default outcome* — is, on this path, no longer
a posture. It is the measured behaviour.

**What actually returns a `Bash` lease:**

| Outcome | Returned by | Slot held for |
|---|---|---|
| command succeeds | `PostToolUse` | its real runtime |
| non-zero exit the harness interprets (`grep`, no match) | `PostToolUse` | its real runtime |
| **command errors** — non-zero exit, failed compile, missing binary | `PostToolUseFailure` (GOV-49; hook-surface.md §25) | its real runtime |
| **permission refused** — the call needed approval and did not get it | **the denial's own hook event** (GOV-B94, §5.6h): `PermissionDenied` for the auto-mode classifier, `Interrupt` (`reason: "permission_denied"`) for a main-thread prompt declined by hand, and `PostToolBatch` for every refusal in its batch, subagents included — `PreToolUse` fired and took the lease, then neither post event did (hook-surface.md §25, §32, §33). Logged `by=` the event. Behind them, **the reaper, from the transcript** (GOV-B91), `by=reaper:refused`, for what no event released; a transcript it cannot find or read leaves it to the TTL | from the refusal to its event, tens of ms, or to the end of its batch; at most 2 s by the reaper |
| **`run_in_background: true`** or **`timeout` exceeded**, on the main thread | the `<task-notification>` on `UserPromptSubmit` (GOV-B41; hook-surface.md §26), or the reaper's task-file check, whichever is first | its real runtime, plus at most one foreground tool call or one 2 s reaper tick |
| the same, in a **subagent** | the reaper's task-file check, or `SubagentStop`, which kills the task (GOV-B41) | its real runtime, plus at most one 2 s reaper tick |
| the same, task output file **not found** (e.g. `CLAUDE_CODE_TMPDIR` set) | notification or `SubagentStop` if one comes; otherwise **the reaper, at TTL** | up to the full TTL |
| a backgrounded build **still running at 300 s**, task file found | renewed at each TTL while the file has no status line (GOV-B43, §5.6c); then the task-file check, notification or `SubagentStop` as above | its real runtime, up to the 2 h ceiling from grant |
| the same, still running at the **2 h ceiling** | **the reaper**, logged `by=reaper:ceiling` — released while still running | 2 h, then ungoverned |
| session dies | `SessionEnd`, or the reaper's session check | — |

Until GOV-49 three of six rows were the reaper's TTL, and the third was the failing build, the
*normal* state of a build under development. `PostToolUseFailure` moved that row to an exact
release. Until GOV-B41 the backgrounded build was the next one, and §5.6c is that decision. What
remains at the TTL is a backgrounded build whose task file cannot be found; the
permission-refused call was the other until GOV-B91 (§5.6h). A backgrounded build that outlives the TTL with its file found is
held to its end since GOV-B43, up to a 2 h ceiling.

**The permission-refused call is released by the denial's own event (GOV-B94), and from its
transcript behind that (GOV-B91, §5.6h).** It was the last row the TTL collected for a command
that had ended, or here never started.

**The TTL is therefore a control constant, not a safety margin, and it is set from
measurement.** Over the corpus `tools/bashcorpus` collects — 20,614 `Bash` calls from 498
transcripts, the same instrument and the same attribution GOV-14 used — the runtime of
**foreground** calls the classifier gates:

| | n | p50 | p90 | p99 |
|---|---|---|---|---|
| all foreground `Bash` | 20,261 | 1.7 s | 14.5 s | 227.7 s |
| **gated** foreground | 3,699 | **6.4 s** | **57.5 s** | **360.7 s** |
| gated, class Heavy | 858 | 18.1 s | 140.9 s | 602.0 s |

Background calls are excluded from every row above, and must be: their recorded end is the
launch receipt, not a completion, so their duration is not runtime. There were 353 of them,
87 gated.

The choice the table forces:

| TTL | gated calls that outlive it |
|---|---|
| 30 s (`DefaultTentativeTTL`) | 662 — **17.9%** |
| 60 s | 363 — 9.8% |
| 120 s | 207 — 5.6% |
| **300 s** | **51 — 1.4%** |
| 600 s | 19 — 0.5% |

**300 s.** The two errors are not symmetric and that is what picks the number. A TTL that is
too *short* reaps a lease out from under a build that is still running, so the budget
over-grants against real load — the governor's own failure mode, silent, and worst under
exactly the heavy fan-out it exists to control. A TTL that is too *long* holds a slot after a
failed build for up to five minutes, which costs throughput and is visible in `governor status`
as a slot count that does not match reality.

At 30 s the first error happens to nearly one build in five. At 300 s the second error is
bounded by the failure rate of builds, decays on its own, and covers 98.6% of gated commands
outright. Going further to 600 s buys 0.9 points of coverage for double the leak cost, which is
the wrong side of the trade.

**This does not make the reaper's session check less important — it makes it more.** A five
minute TTL on a session that has been killed would hold slots for five minutes; the session-PID
rule in §4.3 is what collects those in two seconds instead, and it applies to `Bash` leases
exactly as it does to tentative agent ones.

### 5.6a Does the cost class predict how long a slot is held?

**Only weakly, and that is why §6.2's queue does not schedule on it.** GOV-18 clause 4 required
this question to be answered from measurement rather than assumed either way. Re-collected over
22,820 `Bash` calls from 561 transcripts, classified by the shipped `internal/classify` (never
by a script — the reason is in `bash-corpus.md`), hold time by class:

| | n | p50 | p90 | p99 | max |
|---|---|---|---|---|---|
| ungated | 18,732 | 1.38 s | 5.05 s | 148.74 s | 1,898.95 s |
| **gated** | **4,081** | **5.58 s** | **55.85 s** | **326.75 s** | 1,240.38 s |
| gated, Medium | 3,243 | 4.48 s | 35.68 s | 239.88 s | 1,124.57 s |
| gated, Heavy | 838 | 17.82 s | 145.43 s | 602.22 s | 1,240.38 s |

`Light` is by definition everything *not* gated, so it has no row among gated calls.

The class does separate: Heavy's p90 hold is **4.1x** Medium's, in the same order as their
expected peak cores. But the separation is small against the spread *within* each class —
**53.6x** for Medium and **33.8x** for Heavy, p99 over p50 — and **18.5%** of Medium commands
outlast the *median* Heavy. A queue ordered on this would be ordering on a 4x signal buried in
30–50x noise, and would be wrong on nearly a fifth of the simplest comparison it could be asked
to make.

**The operational number, and the one §6.2 quotes as the cost:** **16.8%** of gated commands run
longer than a full 30 s parked wait — 11.4% of Medium, **37.6%** of Heavy. A session queued
behind one of those is refused rather than served, whatever order the queue is in.

Reproduced by `TestClassDurations` in `internal/classify`, which is skipped unless
`GOVERNOR_CORPUS` points at a corpus; the checked-in fixture carries no runtimes, so these rows
cannot be re-derived in CI and are recorded here instead.

### 5.6b Is the slot scale right? (GOV-B33, decided 2026-11-20: unchanged)

**The question.** During GOV-38 the owner saw `3.8/4` so often that it read as a Heavy build
taking most of the machine most of the time, and asked whether the scale should change. That
scale is one slot per 1.2 cores, Heavy at 4.5 expected peak cores = 3.75 slots, a ceiling of 4.
Before GOV-49 and GOV-B30 that impression was plausible: Heavy was 35% of gated builds over
11-03 to 11-09, half of those were `docker compose` calls such as `exec … psql` that GOV-B30
has since stopped classing as Heavy, and failed builds held their slot for 300 s.

**Slot-time by class, measured (clause 1).** Every lease's release is logged with its weight
and hold time (GOV-B29). From 2026-11-14 21:33, when the released 0.1.6 daemon began logging,
to 2026-11-20, which includes the five working days the story asked for:

| Class | Leases | Slot-seconds | Share | p50 hold | p90 hold | Reaper-expired |
|---|---:|---:|---:|---:|---:|---:|
| Medium | 171 | 10,383 | 55.0% | 6.3 s | 300.6 s | 25 |
| Agent | 223 | 7,544 | 39.9% | 298.9 s | 910.8 s | 4 |
| **Heavy** | **9** | **963** | **5.1%** | 2.5 s | 61.1 s | 0 |

Some lease was held for 22.7 h of the window, and some build lease for 2.81 h. **A Heavy lease
was held for 4.3 minutes: 2.5% of build-held time, 0.31% of any-held time.** On this data, the
owner's observation doesn't recur.

Two things limit how far that number travels:

- **The week had no Docker builds.** All 14 Heavy requests (9 granted) were Xcode
  (`xcodebuild test`, `xcodebuild`, `swiftc`). The week before had over 30 Docker-shaped Heavy
  requests. So 5% measures this week's work, not a property of the scale.
- **Medium's slot-time is mostly backgrounded builds.** 7,528 of the 11,346 build slot-seconds
  (66%) are leases the reaper expired at 300 s: `pytest` runs that Claude Code moved to the
  background, which `buildFinish` holds deliberately and nothing ends early. That is GOV-B41,
  and it inflates Medium, not Heavy.

**What Heavy costs while held (clause 2).** docs/bash-corpus.md §12 re-measured the shapes
that make up Heavy here, using the instrument behind 4.5 alongside one that sees the Docker VM
and the iOS Simulator. Measured whole, `docker build`, `docker compose build` and `xcodebuild
test` all peak around **6 cores** on this 8-core host (VM 5.2-5.8, Simulator 5.4-5.9, cold
compile 6.0-6.2) and average about 3 or more. The child-tree instrument scores the Docker shapes
at 0.08-0.11 and a warm `xcodebuild test` at 0.8, because their work runs outside the command's
process tree. 4.5 is not too high for these shapes. If anything it is low.

**Decision: unchanged.** No re-weight, no split, and no new slot unit or ceiling:

- **Lowering Heavy's weight is ruled out by clause 2.** The weight prices cores held, and
  measured whole, Heavy holds more than 4.5, not less.
- **Raising it isn't supported either.** Nothing in this window shows the machine
  oversubscribed while a Heavy lease was held, and a higher weight on a four-slot ceiling makes
  Heavy exclusive, which the 3.75 + 0.08 case above deliberately avoids.
- **Splitting Heavy into container and compile has no basis.** Measured, the two sides peak
  within a core of each other.
- **What does waste slot-time is hold time, not weight.** That is GOV-B41's to fix, and a
  scale change would hide it.

A week dominated by Docker builds would raise Heavy's share. That would be real CPU, correctly
priced, so it would not reopen this decision. What would reopen it is evidence that a Heavy
lease's weight disagrees with what the machine measures while it's held.

**No constant changed (clause 4).** The magnitudes above are one laptop's and are not shipped
as anyone's default.

---

### 5.6c How long a backgrounded build is held (GOV-B41, decided 2026-11-21)

**The question.** A build moved to the background is still running when its `PostToolUse`
fires, so `finish` cannot release it (§4.3). Before GOV-B41 nothing did until the 300 s TTL.
GOV-B33's week of `daemon.log` (2026-11-14 to 11-20) had 25 Medium build leases released by the
reaper at about 301 s, holding 7,528 of 11,346 build slot-seconds (66%). 24 came from one
earbrief session, and that session took 29 bare "Not enough free build slots" refusals.

**What the transcripts say about those builds.** The session's transcripts hold 31
build-shaped `Bash` calls backgrounded in that window: 17 that passed their timeout and 14 run
with `run_in_background`. **All 31 were in subagents; none was on the main thread.** Their
subagents ran for 434 to 1,302 s, so every one outlived the TTL. Their real runtimes, measured
from the call to the task notification in the subagent's own transcript, were 19 to 362 s (one
unknown). 28 of the 30 known ran longer than 120 s, and 4 ran longer than 300 s.

**What ends a backgrounded build, measured on 2.1.327 (hook-surface.md §26):** a
`<task-notification>` prompt on the main thread only, `SubagentStop` (which kills a
foreground subagent's tasks; a background subagent's survive it, §5.6g), and the status line Claude Code appends to the task's output file when the
task ends, by any route. A subagent's task that ends while the subagent works on raises **no
hook at all**: its notification goes into the subagent's context. That is the earbrief case
exactly, and only the output file sees it.

**The options, costed in both directions over those 31 builds.** "Early" is a lease released
while its build is still running: the machine oversubscribes and the governor is silently not
governing. "Late" is slot-seconds held after the build ended: work that would fit is refused.
Held time is capped by the 300 s TTL in every row, because GOV-B41 kept the TTL. GOV-B43 later
lifted that cap for a build whose task file is still running; its own table, with the measured
counts, is below.

| Option | Released early | Held, slot-seconds | Of which held after the build ended |
|---|---|---|---|
| keep the TTL alone (before GOV-B41) | 4 of 31 | 9,300 | 2,341 (25%) |
| a shorter bounded hold, 120 s | **28 of 30** | — | — |
| release on the notification and `SubagentStop` only | 4 of 31 | 9,244 | 2,285 |
| **notification + `SubagentStop` + the task-file check through `lease.Liveness`** | 4 of 31 | ~6,959 | ~0 (one reaper tick, ≤ 2 s) |
| *later, GOV-B43:* the same, plus renewal at the TTL while the file says running, to a 2 h ceiling | 0 of 31, when the file is found | ~6,959 plus the 4 builds' time past 300 s | ~0 |

**Chosen: the last row.** A shorter bounded hold is the wrong side of the asymmetry §5.6 already
settled: it would release 28 of 30 of these builds while they were still running. The hook
signals alone are exact but do not reach this case: the subagents lived past the TTL, so
`SubagentStop` came too late for all but one. The task file is the only signal that does. `Stop`'s
`background_tasks` list was measured too (hook-surface.md §26, consequence 5) and is not used:
the task file already sees a `TaskStop` kill, which was the list's only unique case, and
reading the list would have cost a hook on every turn plus a rule about subagents' tasks that
nothing measured. It
goes through `lease.PIDLiveness`, the existing and only implementation of the seam. For a
backgrounded build the holder is the task, and "is the holder still running" is the question
the seam already asks. No second implementation was written.

**What it rests on, and how it fails.** The file is
`/tmp/claude-<uid>/<cwd slug>/<session>/tasks/<task>.output`. Its last line is
`[exited with code N]` or `[killed]` once the task has ended. That was measured on 8 of 8 probe
tasks and 96 of 99 task files on disk, and the 3 without it were held open by a running
process. It is Claude Code's internal layout, not a hook surface, so every way of not finding
or not recognising the file answers "alive": a file that is missing, ambiguous, or moved by
`CLAUDE_CODE_TMPDIR` costs the old TTL and nothing more. A build whose own output's last line
is literally `[killed]` while it is still running would be released early. No build observed
does that.

**After `/clear`, `<session>` in that path is not the session the hooks report (GOV-B66,
hook-surface.md §30).** The hooks, the transcript and the scratchpad take the new session ID,
but every task file is still written under the process's **first** session ID, however many
`/clear`s deep the session is (measured four deep on 2.1.331). `/compact` and a headless
`--resume` keep the session ID and move nothing. Before GOV-B66 the scoped glob found nothing
for any cleared session, answered "alive", and left its builds to the TTL: `daemon.log` holds no
`task-ended` release in its first four weeks. So when the scoped glob
`<root>/*/<session>/tasks/<task>.output` finds **zero** files, `taskState` tries the task ID
alone, `<root>/*/*/tasks/<task>.output`. It still requires exactly one match: two files with
that ID are "alive", as before. Task IDs are 9 random base36 characters, and none of the 914 on
this machine collided. The wider glob runs only after a miss, once per reaper tick for each
backgrounded build lease, and took about 10 ms over 136 session directories. Following the
transcript's `derived-from` chain back to the first session would reach the same file, but it
needs a transcript path the lease does not carry, and a parse of every transcript in the chain.
The scratchpad directory follows the new ID, so it says nothing about where `tasks/` is.

The notification path stays, even though the file covers the main thread too,
because it is a surface Claude Code presents to hooks and does not depend on the file layout.

**A build still running at the TTL is held past it (GOV-B43, decided 2026-11-29).** GOV-B41
left the TTL unchanged and logged every reaper release of a backgrounded build with
`bg=<task>`, so that `daemon.log` could size the "released early" direction before anything
changed. From the 0.1.8 install (2026-11-23 12:32) to 2026-11-29 there were 13 backgrounded build
releases:

| Release path | n | |
|---|---|---|
| `by=reaper:expired bg=` | **5** | 2 **still running**: buqn6b4yz ran ~83 min, btdwgxfg0 ~18 min (task file found, no status line). 3 held **late**, in a `/clear`'d session whose task files were not found (fixed by GOV-B66) |
| `by=reaper:task-ended bg=` | 1 | the first ever, 11-29 20:28, minutes after the 0.1.11 install that carried GOV-B66 |
| `by=task-notification bg=` | 4 | |
| `by=SubagentStop bg=` | 3 | |

So 2 of 13 backgrounded builds, 15%, ran ungoverned for 78 and 13 minutes after the TTL let
them go. That is §5.6's own failure mode, not a negligible tail, and both would have been held:
btdwgxfg0's file was found at its reap, and buqn6b4yz's is found now that GOV-B66 follows a
`/clear`.

| Option at the TTL | Released early (of the 2 measured) | Held too long |
|---|---|---|
| keep the 300 s TTL | 2 of 2 | nothing beyond 300 s |
| raise the TTL for backgrounded builds | an 83 min build needs a TTL over 83 min | every not-found or lost case holds for the whole TTL |
| **renew while the task file is found and running, up to a ceiling** | **0 of 2** | only a file that never gains a status line, and only to the ceiling |

**Decided: renew, with a ceiling.** When a backgrounded build lease reaches its TTL, the reaper
asks the task file **before** the clock decides, for this lease kind only:

1. the file is found and ended: released as `task-ended`, as on any other tick;
2. the file is found and has no status line, the session is not dead, and the ceiling has not
   been reached: renewed for another `BuildTTL`, never past the ceiling. This is
   `lease.Liveness.Working`, the method §5.6e added for subagents, answered by `PIDLiveness`
   from the same file `Alive` reads. No second implementation;
3. anything else, including a file not found, two files, or an unsafe ID: `expired` at 300 s,
   exactly as before. Not finding the file still costs the TTL and never a longer hold.

Agent leases and foreground builds keep their order, expiry first. `Working` asks for no recent
write, unlike a subagent's, because a quiet test suite writes nothing for minutes and is still
running.

**The ceiling is 2 h from grant** (`DefaultBackgroundBuildCeiling`), and a release there is
logged `by=reaper:ceiling bg=<task>`. It exists because the task file is Claude Code's internal
layout, not a hook surface: holding **past** the TTL on its say-so turns "the layout changed"
from "costs the TTL" into "holds too long". A file that never gains a status line, from a layout
change or a hung process holding it open, costs at most one lease's weight for 2 h. The longest
backgrounded build measured is ~83 min (buqn6b4yz), and GOV-B41's earbrief week topped out at
362 s, so 2 h covers the measured maximum with room. A crashed session is not the ceiling's job:
`SessionEnd` and the session-PID check release it in seconds, and renewal requires the session
alive.

`TestABackgroundBuildStillRunningOutlivesTheTTL` replays buqn6b4yz's 83 min at 2 s reaper ticks.
With the renewal disabled, it fails at 300 s.

**The refusal names the task.** When a session's own backgrounded build is holding slots, the
capacity refusal now says which task (`own_background`, §7), under every head, not only the
all-own one. The earbrief session's 29 refusals were true, but they named nothing, and the
model had no way to know the cause was itself.

### 5.6d Waking up (GOV-B48, decided 2026-11-22)

**The question.** GOV-38 found that every long "overnight hold" of the dogfooding week lines up
with macOS sleep. On 2026-11-21 the budget was cut 4 -> 1 at 01:51:36 (run queue 6.73 per core),
the machine slept at 01:51:40 and hibernated until `Wake from Hibernate` at 13:53:30, and
stepstool was refused at `slots=1.08/1` from 13:53:54 to 13:56:11. The controller resumed from a
pre-sleep cut and judged a just-woken machine on pre-sleep numbers.

**Measured: the load average freezes across sleep and resumes from the frozen value.** macOS
26.4.1 (25E253), Apple silicon, `hibernatemode 3`, no sudo: the 1 Hz trace
(`samples.jsonl`, `loadavg1` and `runqueue`) read against `pmset -g log` for 2026-11-22. The
machine went to sleep at

    2026-11-22 09:13:33 -0500 Sleep  Entering Sleep state due to 'Clamshell Sleep' ... (Charge:80%) 910 secs

then spent the day in Deep Idle with DarkWakes every few minutes (`DarkWake from Deep Idle
[CDNP] ... 45 secs`), and woke at

    2026-11-22 20:31:34 -0500 Wake   DarkWake to FullWake from Deep Idle [CDNVA] : due to UserActivity Assertion

The trace has 99 gaps of more than 30 s between ticks, 9.1 hours in total, the longest 1,078 s.

- **(a) Before sleep, the sleep itself is the spike.** `loadavg1` updates every 5 s and holds
  between, so a 1 Hz sampler reads each value about five times. Before the 09:13:33 clamshell
  sleep it read 3.84, 4.17, 4.16 up to 14:13:27Z, then **51.23** at 14:13:29Z, one update later:
  some 590 runnable threads, the system answering the sleep notification. The last value before
  the gap was 47.85, and that is what froze. The hibernate below shows the same thing: 201.70,
  220.62, 236.51, 240.95 in the final seconds. **So the frozen value is mostly the sleep's own
  storm, not the user's workload.** That is where GOV-38's "40-70 load average" came from.
- **(b) After waking.** On **69 of 99** gaps the first tick after the gap reads the pre-sleep
  value **exactly** (47.85 -> 47.85 across 909 s; 186.68 -> 186.68 across 773 s). On the other 30
  the first tick landed just after a kernel update, and **every one of those moved by at most one
  update's decay**: the smallest ratio is 0.9199 against e^(-5/60) = 0.9200 (118.99 -> 109.46
  across 319 s is exactly one step toward an idle machine). A catch-up for the gap would have
  read e^(-gap/60), 0.585 or less, on every one of them. So the average resumes from where it
  stopped and decays at its ordinary 1-minute time constant: halving takes ~42 s of awake time,
  falling from 6.73 per core under this machine's calibrated cut (5.52) takes ~12 s, and falling
  from the day's 26.3 per core (210.71 / 8) takes ~94 s.
- **The full wake had a real storm on top.** At 20:31:33 the run queue was 1.51 per core
  (decaying DarkWake memory); by 20:31:48 it was 7.77, real runnable work, and it decayed back
  under the climb level by 20:33:22, when the budget was restored. A policy that ignores the run
  queue at wake would have admitted builds into that.
- **DarkWakes are busy too.** Load averages of 20 to 210 during the 45-second maintenance
  wakes, and the controller cut 14 times between 09:13 and 20:31 with nobody at the machine.
- **(c) Hibernate, measured the same night.** The battery was run down under load and the
  machine was woken on the charger:

      2026-11-22 22:02:07 -0500 Sleep  Entering Sleep state due to 'Low Power Sleep':TCPKeepAlive=inactive Using Batt (Charge:1%) 302 secs
      2026-11-22 22:07:09 -0500 Wake   Wake from Hibernate [CDNVA] : due to acattach/UserActivity Assertion Using AC (Charge:2%)

  The trace's gap is 300.96 s (03:02:09Z to 03:07:10Z). Before it, `loadavg1` was 240.95 (30.12
  per core). The first tick after it read **209.91**: a ratio of 0.871. That is **two** updates on
  from the frozen value (two allow 0.846 at the least, one allows 0.920), not the gap's worth
  (e^(-301/60) = 0.0066). So the freeze holds across a restore from the hibernate image too, but
  entering and leaving hibernate spans two kernel updates where a Deep Idle sleep spans at most
  one. The restore then had a large real storm: 283.43 one second later, then 313.82, 334.66,
  379.37, 405.04, 418.89 and a peak of **431.07 (53.9 per core) 32 s after the wake**, decaying
  from there (339.94 at 61 s). Back-solved, the first post-wake update saw over a thousand
  runnable threads: everything thawing at once. The daemon running at the time was the
  pre-GOV-B48 build. It went into the hibernate cut to 1 (21:55:45, run queue 8.30) and stayed
  there, which on this wake was the right answer for the wrong reason.
- **On this hardware there is no other route into hibernate.** `pmset -g log` reports
  `hibmode=3 standbydelaylow=0 standbydelayhigh=0`: a long sleep never becomes a hibernate. Only
  `Low Power Sleep` at 1% does, which is how both 11-21 and this measurement got there.
- **Go's monotonic clock does not count sleep.** go1.26's `runtime.nanotime` is
  `mach_absolute_time` on darwin and `CLOCK_MONOTONIC` on Linux; neither advances during sleep
  or suspend. `time.Since` between two ticks either side of a twelve-hour sleep reads about one
  second.

**Detection.** The sampling tick keeps the previous tick's `time.Time` with its monotonic
reading, and `budget.Away` takes the wall-clock gap minus the monotonic gap. More than
`SleepGap` (30 s) is a sleep. A wall-clock-only test would also fire on an NTP step; a
monotonic-only test sees nothing. Each sleep is one `daemon.log` line:

    governor daemon: machine was away 12h2m0s; frozen run queue 6.73, correcting until it decays

so a long silence between budget lines reads as a sleep, not a hold.

**The options, costed in each direction.** "Refused" is a build turned away on a stale reading.
"Oversubscribed" is a build admitted into a machine that really is busy.

| On wake | Refused on stale numbers | Oversubscribed |
|---|---|---|
| nothing (before GOV-B48) | the pre-sleep cut stands; a pre-sleep run queue over the cut cuts again for 12-94 s of decay; recovery then waits for a parked build or 60 idle ticks with no lease held. 2026-11-21: 3+ minutes | no |
| ignore the run queue for a fixed settle window | no | yes, for the whole window: the 20:31 storm reached 7.77 per core 14 s after wake, and a window long enough to outlast a 26-per-core frozen average (~94 s) admits into all of it |
| reset to the ceiling, raw readings | barely helps: the frozen value cuts it again on the first tick | no |
| **reset a held-down budget to the ceiling; hold until the first kernel update; then remove the pre-sleep memory exactly** | no | only until the first update, at most 5 s. The 20:31 storm was at 2.13 per core 4 s after wake, under the cut |

**Chosen: the last row.** The memory is known exactly. After k updates since wake the kernel
reads `la_k = la_0 * m_k + (1 - m_k) * n̄` with `m_k = e^(-5k/60)`, so
`n̄ = (la_k - la_0 * m_k) / (1 - m_k)` is the load since wake with the pre-sleep part removed and
nothing else. `budget.WakeFilter` counts updates by watching the value change, raises the count
when the result comes out negative (a runnable count cannot be, so that is a missed update:
the hibernate's two-update transition, which a change count reads as one and which would
otherwise have read an idle machine on the first tick after the wake), holds the loop
(`Reading.Stale`: no cut, no climb; thermal still floors) until the first one, gives up waiting
after 7 ticks (an update that leaves the average unchanged means the runnable count equalled
it, so the reading was never stale), and hands raw readings back once the pre-sleep share is
under 0.1 per core. `Reading.Woke` restores a budget held below the ceiling, logged as
`restore 1->4 cause=wake`. A genuine wake storm then cuts from the ceiling on the first fresh
reading, as a freshly started daemon would (`start()`).

**DarkWake.** The restore fires only when something holds the budget below the ceiling, so a
DarkWake that finds it at the ceiling moves nothing and logs only the sleep line. When one
DarkWake's own load cut the budget and the machine slept on that cut, the next wake clears it.
That is the stale cut this section exists to remove. The filter runs on every wake, and it only
makes the reading honest.

**Linux: detection works; correction is a documented no-op.** `CLOCK_MONOTONIC` excludes suspend,
so `Away` and the log line work unchanged, and the pre-sleep cut is cleared. Whether Linux's
`calc_global_load` freezes across suspend or catches up has not been measured, and correcting for
a freeze that does not happen would read a busy machine as idle, which is the oversubscribing
direction. `signals.LoadavgFrozenAcrossSleep` is therefore false off darwin and the run queue
passes through uncorrected, as before GOV-B48.

**Found on the way, not changed: leases outlive a sleep.** Lease TTLs run on the monotonic clock,
so the build lease taken before the 2026-11-21 hibernate was reaped at 13:57:48 with
`held=5m0.732s`, twelve wall-clock hours after it was granted. That lease was the 1.00 in
`slots=1.08/1`. A build suspended by sleep is still running when the machine wakes, so the
monotonic TTL is defensible. With the budget restored to its ceiling it no longer refuses a
build on its own.

### 5.6e How long an agent lease lives (GOV-B50, decided 2026-11-23)

**The question.** GOV-38 (surprise 7) counted agent leases released by the reaper at about
30 min, the confirmed TTL. Each one was either a subagent still running at 30 min, so released
too early and from then on ungoverned, or a subagent that had ended without its `SubagentStop`
reaching the daemon, so a gap in the hooks. The TTL's own comment said an agent's life was
"bounded well under a minute", from 26 Agent calls in 2026-09.

**Measured: every `kind=agent ... by=reaper:expired` line in `daemon.log`, 2026-11-15 to
2026-11-23, matched to its subagent's transcript.** Each subagent has
`projects/<slug>/<session>/subagents/agent-<agent_id>.jsonl`, which records every hook that ran
inside it with the governor's stderr, and a `.meta.json` beside it (hook-surface.md §27). A
release is matched by start time (`release - held`, within 1 s for 19 of them). Where sleep
broke that arithmetic, because `held` is monotonic, it is matched by the subagent that was
running across it. There were 25 releases: 2, 1, 1, 7, 12 and 2 on 11-15, 11-16, 11-19, 11-21,
11-22 and 11-23. GOV-38's count of 8 on 11-22 was taken before the day ended.

| Outcome | n | Evidence |
|---|---|---|
| **still running at the TTL, released too early** | **22** | lived 30.1 to 78.2 min awake (19), or 164 to 257 wall-clock min across a sleep (3). In **22 of 22** its `SubagentStop` fired later and the governor answered `ok=false reason="no_lease"` |
| ended without a `SubagentStop`: **sleep** | 1 | 11-19, `1becacfd`: "Fix round 1 for T-038" started 01:38:50 and ended 04:22 with "API Error: Your computer went to sleep mid-response". No `SubagentStop` in its transcript. Reaped at 10:15:54 after 30 awake minutes |
| ended without a `SubagentStop`: killed session, hook not firing | 0 | — |
| *tentative* TTL (30 s), not this question | 2 | 11-16: `PreToolUse` granted, then the auto-mode classifier errored and the Agent call never ran. Correct. 11-23: an `isolation: worktree` agent's `SubagentStart` came 35 s after its `PreToolUse`, so it confirmed nothing and ran unleased (GOV-B55). The cause was auto mode, not the worktree (§5.6f) |

So the hooks were not the problem. `SubagentStop` fired for every subagent that ended normally,
and the one lost was a subagent killed by sleep. The problem was the TTL. Across all 360
governed subagents on the machine, a subagent's life was p50 6.4 min, p90 30.2 min, p99 223 min,
max 732 min, and **10.3% outlived 30 min**. Most of them were long implementer and tester runs
from a stepstool orchestrator. That is ordinary use, not an edge.

**The three options, and what each costs in each direction:**

| | Live subagent released early (governor not governing) | Dead subagent's lease kept (slot wasted) |
|---|---|---|
| **keep 30 min** | 22 in 8 days, 10% of subagents. Each runs ungoverned for the rest of its life, up to 4 h here | ≤ 30 min × 0.08 slots, once (the 11-19 case) |
| **raise the TTL** | 240 min still loses 0.8%. No TTL covers a 732 min tail | every lost stop holds 0.08 slots for the whole TTL, hours |
| **renew while the transcript shows the subagent alive** | 0 of the 22 measured, provided the files are found (otherwise as today) | a lost stop is still reaped at 30 min, because its meta file says `finished`. A hung subagent that stops writing is renewed at most once more |
| **fix the missed release** | does nothing for the 22: their release was not missed | the 1 case is a subagent killed by sleep, which no hook reports |

**Decided: renew.** At the TTL, the reaper asks `lease.Liveness.Working` about a confirmed Agent
lease. This is a second method on the existing seam, implemented by `PIDLiveness`, with no
second implementation. It renews the lease for another TTL only on positive evidence:

1. the session is not dead;
2. exactly one `agent-<agent_id>.meta.json` exists for the session and agent, parses, and does
   not say `"finished": true`;
3. the subagent's `.jsonl` was modified, on the wall clock, after the lease was granted or last
   renewed.

Every other answer is "not working" and the TTL reaps as before. That covers no file, two
files, another `CLAUDE_CONFIG_DIR`, an unsafe ID, an unparseable file, and no writes since. The
uncertain answer is the opposite of `Alive`'s, for the same reason: `Alive` can only shorten a
life and `Working` can only lengthen one, so each resolves doubt towards what was there before.

Clause 3 is checked on the wall clock deliberately. A subagent's lease clock stops while the
machine sleeps and its transcript's mtime does not, and the 3 sleep cases each wrote before the
sleep and resumed after it. The 30 min TTL is unchanged, and it still collects the one real
lost stop: that subagent's meta file was finished. `Working` is asked only at the TTL, not
every reaper tick. `SubagentStop` was reliable for 22 of 22, so reading `finished` on every
tick would only shorten the 11-19 kind of leak, at the cost of a glob per agent lease every 2 s.

`TestAStillWorkingSubagentKeepsItsLeasePastTheTTL` replays `1becacfd`'s 78 min "Fix round 2
for T-047". With the renewal disabled, it fails at 30m0s with `Why: expired`.

### 5.6f A spawn that starts after its tentative lease lapsed (GOV-B55, decided 2026-11-23)

**The question.** GOV-B50 found an `isolation: worktree` subagent whose `SubagentStart` came
34.9 s after its `PreToolUse`. The 30 s tentative TTL had already reaped the lease, FIFO bound
the burst's other two confirms, and one subagent ran with no lease.

**Measured (`hook-surface.md` §28): it is the permission mode, not the worktree.** In `auto`
mode `PreToolUse` fires as each Agent block finishes streaming, and the tool itself (worktree,
`SubagentStart`, result) waits until the whole message has finished. A batch of three spawns
with ~3.4k-character prompts delayed the first by 18.4 to 20.0 s on Sonnet, with or without
`isolation` (runs G, G2, H, H2). With 4 to 6k on Opus it was 35 s. In the default and
`acceptEdits` modes every spawn of the same batch started within 0.35 s. A worktree on its own
costs 0.25 s with 1 tracked file and 2.4 to 3.5 s with 20,000. The delay is the time to write
the rest of the message, so **no fixed TTL bounds it**. It has happened twice on this machine,
in two of the three multi-Agent messages it has ever seen (the 18:13 and 20:15 bursts of
`b961a293`).

**The options, and what each costs:**

| | Late spawn left unleased | A refused or abandoned spawn's leak (11-16: classifier refused the Agent call after its gate granted) |
|---|---|---|
| **raise `DefaultTentativeTTL`** | any delay past the new TTL. Five Opus spawns would pass a minute | every refused spawn holds its 0.08 slot for the whole new TTL, in every mode |
| **longer TTL from `tool_input.isolation`** | **all of them.** H and H2 had no isolation and were delayed as much as G | as above, for worktree spawns only. Keyed on the wrong field |
| **longer TTL when `permission_mode == "auto"`** | any delay past the new TTL. Still a guess at a bound that does not exist | every refused auto-mode spawn holds its slot for the longer TTL. 11-16 was auto mode |
| **confirm late: a confirm that finds nothing pending reinstates a lapsed lease** | none inside the window (10 min, thirty times the worst measured) | unchanged: the lease is still reaped at 30 s. What waits is a record with **no weight**, swept at 10 min |

**Decided: confirm late.** When the reaper expires a *tentative Agent* lease in a session that
is not dead, it keeps a lapse: the lease's request and when it lapsed, holding no budget. A
confirm that finds no pending lease takes the session's oldest lapse younger than
`lateConfirmWindow` (10 min), mints a lease from it, and confirms that. Admission is not asked
again: the gate admitted this spawn, the spawn has started, and `SubagentStart` cannot refuse
it. The reply says `ok=true reason="late"`, which lands in the subagent's transcript, and
`daemon.log` gets `budget confirm-late session=... lease=... agent=... lapsed=... ago`.

What it keeps:

- **The 30 s tentative TTL still does its job (GOV-09).** A spawn that never happened returns
  its slot at 30 s as before. Only the zero-weight record waits.
- **A confirm with nothing to bind still answers `no_pending_lease` (§4.3)** when nothing is
  pending, nothing is lapsed, and the `agent_id` was never confirmed here. A *woken* subagent,
  whose `agent_id` was, is GOV-B56's case (§5.6g).
- **Lapses are per session.** One session's confirm never claims another's.
- **A lapse goes when its session goes**: SessionEnd, or the reaper finding the session dead.

What it risks, accepted: within a session, a confirm that should have found nothing — a
subagent the daemon never confirmed, or a spawn the classifier refused after its gate granted —
can claim a lapse left by another spawn. (A subagent woken by its own background task was this
section's first example; since GOV-B56 it is matched by its `agent_id` before the lapses are
consulted, §5.6g.) Claiming one governs a subagent that is running and would otherwise run
free. Its `SubagentStop`, or the
confirmed TTL, releases it. The budget can be exceeded by a reinstated lease, by at most one
lease per spawn the gate already admitted, which is what an on-time confirm would have held.

`TestAConfirmLaterThanTheTentativeTTLStillLeasesEverySpawn` replays the 18:13 burst against
the real 30 s TTL with the reaper ticking every 2 s. Before this change, 2 of its 3 subagents
end up leased. `TestALateConfirmReinstatesTheLapsedLease` checks the same over the wire.

### 5.6g A background subagent woken by its own task (GOV-B56, decided 2026-11-23)

**The question.** §28.4 consequence 6 found a subagent whose later `SubagentStart`s were all
answered `no_pending_lease`. GOV-B56 asked what those starts are, what released the lease
before them, and whether the subagent should be governed after them.

**Measured (`hook-surface.md` §29).** A background subagent fires `SubagentStop` every time it
ends a turn. A background task it left running survives that stop, and the task's end wakes it
with a `SubagentStart` for the same `agent_id` and no `PreToolUse`. 17 of the machine's 130
background subagents did this, 36 times, and every one of those wakes ran unleased: 1.5 hours
of subagent work in all, idle gaps of p50 129 s and up to 71 min. None of the 245 foreground
subagents ever did.

**The cause (clause 2): the idle `SubagentStop` released the lease, by `agent_id`.** It was not
the confirmed-TTL reaper and not a new `agent_id`. Confirm was already idempotent per
`agent_id`: a wake that found its lease still live would have been a no-op. In `a3a16c4a` the
release answered `ok=true` at 20:26:55 and the wake 28 s later found nothing.

**The second half: the same stop released the subagent's backgrounded builds.** GOV-B41 drops
them at `SubagentStop` because §26 measured that a subagent's tasks are killed then. That was a
measurement of foreground subagents. A background subagent's tasks run on (S1, S2: 40 of 40
heartbeats), so its builds were being released early, at its first idle stop, while still
burning CPU.

**What a hook can tell apart.** A background subagent lists *itself* in its `SubagentStop`'s
`background_tasks` (`type: "subagent"`, `id` its own `agent_id`); a foreground one does not.
The tasks listed beside it as `running` are the ones that will wake it. Its final stop lists
itself too, so nothing marks a stop as the last one.

**The options for the agent lease, and what each costs:**

| | A woken subagent | An idle subagent | The final stop |
|---|---|---|---|
| **leave it ungoverned, like §4.3's "never confirmed"** | runs unleased, 1.5 h measured | holds nothing (correct) | releases (correct) |
| **keep the lease across a stop that lists a running task** | already leased (correct) | holds 0.08 slot for up to 71 min while using no CPU | releases only when no task is listed. A wake from anything else (a `Monitor`, §29.6) after a stop listing nothing would still be unleased |
| **keep the lease across every background subagent's stop** | already leased | as above | **never releases**: the final stop lists itself like an idle one. Left to the reaper, and §5.6e renews a lease whose subagent is still writing |
| **release at every stop; lease again on a wake of a known `agent_id`** | leased from the wake on, unadmitted | holds nothing (correct) | releases (correct). The record of the `agent_id` holds no weight and goes with the session |

**Decided: release at every stop, and lease a known `agent_id` again on its wake.**

- **The table remembers every `agent_id` it confirmed in a session**, with the request its lease
  was granted on. No weight. It goes when the session goes (SessionEnd, or the reaper finding
  the session dead), as lapses do.
- **Confirm tries, in order:** a live lease for this `agent_id` (the existing no-op); a pending
  lease a `SendMessage` resume took for this `agent_id`; a wake of a known `agent_id`, minted
  from its earlier request; the FIFO; a lapse (§5.6f); nothing.
- **A wake never pops the FIFO.** Every pending lease there was admitted for a spawn that has
  not started yet. Taking one would leave that spawn to start unleased, which is the bug in
  another place. `TestAWakeDoesNotTakeTheLeaseOfASpawnStillToStart` failed on 7b9b169 for
  exactly this.
- **A wake is not admitted again.** `SubagentStart` cannot refuse anything, and the subagent is
  already running. It holds what its first confirm held, so a wake can take the budget over by
  one agent lease (0.08 slot), as a late confirm can.
- **A `SendMessage` resume names its target.** The gate sends `resume: <to>` on that acquire
  (§7). Its tentative lease is bound to that `agent_id`'s confirm, and FIFO passes over it, so
  a resume of a known agent does not leave an orphaned pending lease beside a minted one. An
  older gate sends no `resume`; then a resume of a known agent is minted as a wake, and its
  untargeted pending lease is taken by the next spawn's confirm or lapses at 30 s.
- **The reply says `ok=true reason="wake"`**, which lands in the subagent's transcript, and
  `daemon.log` gets `budget confirm-wake session=... lease=... agent=...`.

**For the backgrounded builds:** the `release` hook reads `background_tasks`. When it lists the
stopping agent itself, it sends `background_agent: true` and the ids listed as `running`, and the
daemon keeps those of the agent's background build leases. They are released by the task-file
check of §5.6c when the task ends, or by a later stop that no longer lists them, or by the TTL.
A foreground subagent's stop sends `background_agent: false`, and its builds are released as
GOV-B41 decided. A stop without `background_tasks` (an older Claude Code) is the foreground case.

**Why not treat a woken subagent like §4.3's ungoverned resume?** That case was never a
choice: a subagent the daemon has no record of offers nothing to bind. A woken one does, its
`agent_id`, and leaving it free would leave the one long-running shape this machine measured
(an agent waiting on its own build, then testing) ungoverned for most of its life.

`TestABackgroundSubagentWokenByItsOwnTaskIsLeasedAgain` replays `a3a16c4a`'s three idle/wake
cycles with the reaper ticking, and fails on 7b9b169 at the first wake.
`TestABackgroundSubagentIsLeasedAgainWhenItsTaskWakesIt` drives the measured S1 payloads
through the real hooks, a backgrounded build included.

### 5.6h A build whose call was refused permission (GOV-B91, decided 2026-12-10)

**The question.** `PreToolUse` fires before the permission decision, so the gate grants a build
lease for a `Bash` call that is then refused, and no `PostToolUse`, `PostToolUseFailure` or
`Stop` follows (hook-surface.md §25, §32). The lease was held to the 300 s TTL for a command
that never ran. What returns it?

**Measured (hook-surface.md §32.6).** Of the 86 build leases `daemon.log` released
`by=reaper:expired` from 2026-11-15 to 12-10, the transcripts put 9 down to a refusal: 8
auto-mode classifier denials, 6 of them in subagents, and 1 human decline. Two of the nine
held the budget over its limit while other spawns asked, for about 52 s of parking across two
sessions and one denial. A classifier denial does not end the turn: the model carries on, so
both of those waits came later in the same turn, before any next prompt.

**What records the refusal.** Only the transcript the call was made in: a `tool_result` for
the call's own `tool_use_id`, `is_error: true`, whose `toolUseResult` is one of five fixed
texts (`User rejected tool use`, `Error: The user doesn't want to proceed with this tool use.`,
the classifier's, the safety check's, and `Error: Permission to use Bash with command … has
been denied.`). A subagent's call is written to the subagent's own transcript, not the
session's.

**Decision: the reaper reads it, through `Liveness.Alive`.** A foreground build lease is not
alive once its transcript holds that result, and the reaper drops it as `refused`, logged
`by=reaper:refused`. Three things follow from where this sits.

- **No hook does any work for it.** The reaper already asks Liveness every 2 s with the table's
  lock released (GOV-B82), and already reads Claude Code's files for a backgrounded build's
  task (§5.6c) and a subagent's meta file (§5.6e). The gate and `settle`, which Claude Code is
  blocked on, are untouched, so nothing here can hold a spawn or a prompt past its deadline.
- **It catches the classifier case in time.** Releasing on the next `UserPromptSubmit`, the fix
  first proposed, would have read the transcript on every prompt in a blocking hook and arrived
  after both measured waits. The reaper sees the result within one pass of its being written.
- **It needs to know whose transcript.** The gate now sends a build's `agent_id` as `caller`
  (§7, additive), and the daemon keeps it only in the measured 17-hex shape.

**The bounds.** A pass reads at most the last 1 MiB of one file, and only when the file has been
written since the grant: a long build in a quiet session costs one `stat` a pass. The match
needs all three of the exact `tool_use_id`, `is_error: true` and a refusal text, because each
alone also describes a call that ran. A failed command reads `Error: Exit code N` and matches
none of them, and a command moved to the background is not an error. Every uncertain answer
is "alive", per the Liveness contract: no transcript, two, an unreadable one, an unsafe ID, a
result further back than the tail, a text not in the list. Each leaves the lease to
`PostToolUse` and the TTL, exactly as before.

**What it does not cover.** An older gate sends no `caller`, so a subagent's refused build keeps
the TTL until the gate is upgraded. A refusal whose text this Claude Code version changes is
not recognised, and keeps the TTL; `TestARefusedBuildIsReleasedByTheReaper` pins the texts.
Whether a hook event fires on the denial itself was GOV-B92, and three do (`hook-surface.md`
§33): `PermissionDenied` for the classifier, `Interrupt` for a hand decline, `PostToolBatch` for
the classifier and a deny rule. GOV-B94 releases on them, below.

**Decision (GOV-B94, 2026-12-11): the denial's own events release first, and this read stays
behind them.** hook-surface.md §33.7 measured the rest: inside a subagent a deny rule, `dontAsk`
and a hand decline each fire `PostToolBatch`, from the subagent, and nothing else; two of those
refusal texts are ones this read did not know; `PostToolBatch` fires only once every
`PostToolUse` hook of its batch has exited; and `PermissionDenied` and `PostToolBatch` are in
every version back to 2.1.150, `Interrupt` from 2.1.335. All three are registered, each running
`governor refused`, which sends the daemon the `refused` op (§7) and decides nothing:

| Event | Sent when | What the daemon releases | Logged |
|---|---|---|---|
| `PermissionDenied` | `tool_name` is `Bash` | the build lease of that `tool_use_id`, if it is still a foreground one | `by=PermissionDenied` |
| `PostToolBatch` | for each `Bash` call of the batch, up to 32, but one whose `tool_response` is a background receipt | the build lease of each `tool_use_id` that is still a foreground one | `by=PostToolBatch` |
| `Interrupt` | `reason` is `permission_denied` | every main-thread (`caller` empty) foreground build lease of the session that the gate took under that `prompt_id` | `by=Interrupt` |

- **`PostToolBatch` releases by structure, not by text.** The batch's event waits for the post
  hooks of its calls, and `finish` waits for the daemon's answer, so by the time it arrives every
  call of the batch that ran has had its lease released (foreground) or marked background
  (§5.6c). A build lease still held in the foreground and named in the batch therefore belongs
  to a call no post event followed: a refused one. Every refusal text, the two §33.7 found and
  any a later version writes, is handled the same. The hook also skips a call whose response is
  a background receipt (`… background with ID …`), for the one case structure cannot see: a
  `finish` that ran out of its 100 ms before the daemon marked the lease. Skipping costs only
  this release, which the reaper and the TTL still make; releasing would have cut a running
  build.
- **`PermissionDenied` stays beside it**, though the batch also names the classifier's refusal,
  because a batch is held until its slowest call ends: a refused build beside a ten-minute test
  waits ten minutes for `PostToolBatch` and tens of milliseconds for `PermissionDenied`.
- **`Interrupt` names no call** (§33.3). A hand decline ends the turn, so every main-thread
  foreground build lease taken under that prompt is over: the refused call's, and any other
  call of the same message, which the decline also stops. The gate now sends the payload's
  `prompt_id` with each build (§7, additive) and the lease keeps it. A subagent's call carries
  its parent prompt's `prompt_id` too (§33.7), so the release also requires an empty `caller`:
  a background subagent outlives the interrupted turn. Backgrounded leases are never touched,
  and any other `reason` releases nothing. A lease from a gate older than the field has no
  `prompt_id` and is left to the reaper.
- **The transcript read stays, behind them**, for: a hook that failed open (no daemon, past its
  deadline, an older daemon that answers `unknown_op`); a Claude Code before 2.1.335, where the
  plugin's `Interrupt` entry is skipped with a debug-log warning only (hook-surface.md §33.7);
  a lease from an older gate; and any refusal no event names. Its list gains the two texts of
  §33.7, `dontAsk`'s and a hand decline inside a subagent's. Whichever path reaches a lease
  first releases it, and the others find it gone, which is the ordinary "no lease" answer.
- **What none of this covers.** Whether `PermissionDenied` fires for a classifier denial inside a
  subagent was not provoked in eleven tries (§33.7); the batch releases that lease either way.
  Nothing new runs on the hot path: `refused` is a lifecycle hook with the 100 ms budget, which
  costs a process start on every `PostToolBatch` and a socket round trip only when the batch
  holds a `Bash` call.

## 6. Allocation

### 6.1 Fair share

Sessions register on `SessionStart` with a weight, default 1. Allocation is max-min fair:
every live session is guaranteed one slot before any gets a second, and unclaimed share is
redistributed to sessions actually asking.

**Built in GOV-18**, in `lease.Table.shareLocked`, as the second half of the admission rule.
Global capacity says whether the *machine* has room; fair share says whether *this session*
may have it. Both must pass, capacity first — capacity is one comparison and share is a walk,
so the walk is skipped whenever the machine is already full.

**Demand is revealed, not declared.** A session's demand is what it holds, and a session that
is *asking* demands more than it holds — unbounded. That second clause is load-bearing rather
than a nicety: reading the asker's demand as "what it holds plus this one request" puts total
demand at `sum(held) + w`, which reaches the budget at exactly the moment the capacity check
already refuses, so the share cap sits permanently in capacity's shadow and never decides
anything. The first implementation did that and its clause-3 test passed with fair share
entirely removed from the table.

A session **refused** within `demandWindow` (30 s, matching `maxParkedWait`) still counts as
contending once it is no longer the caller. Without that, the table only ever sees the demand
of whoever happens to be calling, and a session that frees a slot and immediately asks again
recaptures it before the session it was freed for is ever woken — starvation with a fair-share
rule bolted to the side. The mark decays rather than being cleared on success, because a
session taking slots in a build loop still wants the next one. `Fits` must **never** record
demand: the advisory channel (§8) is called speculatively, and if asking the question counted
as demand a model could inflate its own share just by asking.

**Admission is not preemption, and the guarantee is bounded accordingly.** A session asking
while the machine is idle is entitled to all of it — that *is* the redistribution sentence
above, not a loophole — and nothing claws those slots back when a second session appears. What
is guaranteed is that a session cannot **grow** past its share while another contends, so the
incumbent drains and the newcomer is served from freed slots. Starvation is therefore bounded
by the length of the builds already running, which is what §6.2's clause on duration has to put
a number on.

**Weight governs who refills, not who arrives first.** Two sessions ramping in lockstep from an
idle machine simply fill it first-come until capacity binds; neither has been refused, so
neither has revealed demand beyond what it holds, and there is nothing for a weighted cap to
act on. Weight starts deciding once somebody has been refused.

**One weighting mechanism, more than one trigger.** This sentence used to read "GOV-B02's focus
boost is the only thing that should ever move a session's weight", which GOV-B01 had to
contradict to ship `boost` at all. What it was guarding is worth keeping and is narrower than
what it said: there must be exactly one *mechanism*, `Session.Weight` as read by
`shareLocked`, and no second scheme layered beside it. Triggers may be plural.
`/build-governor:governor boost` (GOV-B01) sets a weight because a person said so; GOV-B02's
focus boost would have set the same field because the window came forward. Neither is a second
mechanism.

**The automatic trigger was measured, and NOT built. GOV-B02 was dropped on 2026-09-23.** The
mechanism keeps exactly one trigger, `governor boost`, and GOV-B01's decision not to defer the
manual trigger to GOV-B02 is retrospectively the right one — it would have deferred it to
something that never shipped.

The story's own bar was a claim about habit: the automatic trigger is worth building only if a
person who knows the watched session is starved fails to type `boost`. That is observable as
`deny ... cause=share` against the foreground session, and across the whole of `daemon.log`
there are **17 denials, every one `cause=capacity`, and zero `cause=share`**. No session's
weight has ever moved from 1.

So **fair share has never bound on this machine.** Every refusal observed so far was the machine
being genuinely full, which is capacity's job — and no weighting could have improved any of
them, because reweighting a full machine moves a refusal from one session to another rather than
removing it. The story was not merely unproven; it was aimed at a condition that has not
occurred. Dropping it also avoids the accessibility permission its own traps flagged as close to
the `sudo` constraint this design otherwise refuses (§5.3).

This is a statement about one 8-core laptop running one person's sessions, not about the idea. If
`cause=share` refusals do start appearing against a foreground session, the mechanism is already
built and only the trigger is missing: refile it then, with the log lines as the evidence.

**A session's FIRST slot is admitted over budget, and that is invariant 6 (GOV-34).** Global
capacity used to be checked before fair share with no knowledge of the guarantee above, so a
session holding *nothing* could be refused while another session held something — which is the
guarantee stated backwards. `lease.fitsLocked` now admits a request that does not fit when the
asking session holds no build **and** the machine still has free room, bounded by two conditions
that each do real work: `t.weight < limit` means the escape cannot fire while an escape is
already outstanding, so at most one lease is over budget at a time and total weight never
exceeds `limit` plus one lease; `heldBuildsLocked(session) == 0` means a session gets one such
admission and its second request faces the full rule. "Holds no build" rather than "holds
nothing" is GOV-B78's correction (§6.1b): a session's own agent leases do not count. Together they deliver invariant 6
*sequentially* — every session eventually gets its first slot, in the order §6.2's FIFO decides
— rather than seating every session at once, which on a four-slot ceiling is a promise the
machine cannot keep. A machine with nothing free is genuinely at capacity and still refuses:
there, waiting is what works, and the FIFO is what serves the waiter.

**A session's only agent is admitted whatever the table holds (GOV-35, §6.1c).** An agent spawn
weighing under a slot, from a session holding no agent lease, is never refused for capacity: its
0.08 is the harness process, and the builds it runs are gated as builds. Its second concurrent
agent faces the rule above.

#### 6.1a The 2026-09-21 false-deny incident (GOV-34)

**Symptom.** From an unrelated session, a `PreToolUse` hook refused a `Bash` command five times
over roughly fifteen minutes with `Machine at capacity (1/4 build slots, thermal: nominal).
This command was not run.` One of four slots is not capacity. `governor status`, run between
two refusals, agreed with the message and not with the decision: budget 4, in use 1, waiting 0,
CPU 0.54, thermal nominal. The blocked session held no lease of its own. The session finished
its work on CI evidence alone because it could not run `docker compose`, `alembic` or `pytest`
locally at all.

**Cause — none of the three that were suspected.** GOV-34 listed an over-aggressive cut, a
lease-accounting error, and ungoverned sessions consuming invisible load. The evidence rules
out all three and identifies a fourth:

- *Not a cut printing the wrong number.* `daemon.acquire` reads one `limit` from `budgetNow`
  and passes that same variable to both `lease.Table.Acquire` and `refuseForCapacity`. There is
  no configured-versus-effective split on that path to get wrong; the budget in the message was
  already the effective one.
- *Not a small budget from a cut.* `~/.claude/governor/config.json` held `b_max: 4`, written by
  `governor calibrate` ("probe measured 5.37 effective cores of 8"), and `daemon.ceiling` takes
  `min(MaxSlots(8) = 6, b_max = 4)`. Four was this host's ceiling, not a throttle.
- *Not lease accounting.* The daemon's own log has the incident intact, and the arithmetic in
  it is correct throughout:

  ```
  23:45:34 budget park session=37045485-… slots=1.00/4 wait=20s
  23:45:54 budget park-expired waited=20.001s
  23:45:54 budget deny session=37045485-… reason=capacity cause=capacity slots=1.00/4 denials=1
  ```

- *The actual cause: the request's own weight, which the refusal never named.* `docker compose`
  classified `Heavy` then (GOV-B30 has since classed compose by subcommand);
  `Heavy.ExpectedPeakCores()` is 4.5; `budget.SlotsFor(4.5)` is 3.75 slots. The admission
  rule is `t.weight + weight > limit`, so `1.00 + 3.75 = 4.75 > 4` refused — correctly,
  by its own arithmetic. **On a four-slot ceiling a Heavy build cannot be admitted
  beside any other lease at all, however small**, and the work-conserving escape only fired on a
  completely *empty* table. The other session held its one slot for ten minutes, so the blocked
  session was not waiting for a queue, it was waiting for a condition that `maxParkedWait` could
  not reach. Every retry restarted the same twenty-second park and hit the same table.

**Two defects, and they are separate.** The scheduling one is fixed by the escape above: a
session holding nothing is admitted while the machine has room. The reporting one is that
`Slots` and `Budget` were on the wire and `Asking` was not, so the renderer had two of the three
numbers the arithmetic needs and printed a sentence that contradicts itself inside its own
parentheses. A capacity refusal now names the weight the request asked for, uses a third head
(`Not enough free build slots`) whenever held is strictly below the budget, and — when the
budget is genuinely below this host's ceiling — names the signal cutting it, from the same
controller state `governor status` and `governor doctor` read. §4.2's rule that a refusal must
not state a fact the daemon did not send needed a companion: a refusal must not state a
*conclusion* the facts it sends do not support.

**Why the default budget was not raised.** Four was the calibrated ceiling for this host and the
binding constraint was never the budget's size — it was that a single request could exceed the
free room and had no path to progress. Raising it would have moved the same cliff to a
different pair of numbers.

#### 6.1b A subagent's build under a cut (GOV-B78)

**Symptom.** On 2026-12-02, with the clock cut (§5.3, GOV-B61) holding the budget at 1, an agent
loop's subagent asked `governor__request_build` about a Heavy simulator build, was told yes, and
was then refused by the gate twice: `Not enough free build slots (0/1 build slots held, 2 agents,
this one needs 4, ... budget cut from 4 by clock)`. The loop stops at a refusal, so it stopped.
daemon.log has it at 18:19:20 to 18:20:06, session `440ddf15`, `slots=0.16/1`, denials 1 and 2,
each after a 20 s park; the same shape recurred on 2026-12-03 at 05:12 (session `2831be00`, four
denials at `0.16/1`).

**Cause.** The first-slot escape required `heldLocked(session) == 0`, and `heldLocked` counted
every lease the session held, agent leases included. A subagent's Bash call carries the parent's
`session_id` (hook-surface.md §2, probe payload) and the gate keys its build to that session at
depth 0 (GOV-B35), so a build run inside a subagent always arrives from a session holding at least
that subagent's ~0.08-slot Agent lease. Of the "2 agents" at 18:19, one was the asking session's
own (its SubagentStop came at 18:20:17, 1m08s after it started) and the other was another
session's; the asking session's own 0.08 was enough. A Heavy build weighs 3.75 and never fits 1,
so the escape was the only way in, and it could not open until the machine cooled fully and the
budget climbed back. That is a deadlock, not a wait. An agent loop runs its builds inside
subagents by construction, so every build it needed was refused exactly when it was busiest.

**Why the advice and the gate disagreed.** Both call `fitsLocked`, read the limit from
`budgetNow` (no cut or climb line falls between 18:14 and 18:34), and weigh the command with the
same classifier. They differed in the **session**: `advise` sends none, because no session ID is
measured in the MCP server's environment (hook-surface.md §20.1), and `heldLocked("")` is always
0, so the escape fired for the advice and not for the gate. The fix below makes them agree for
this shape (`TestAdviceAndGateAgreeOnASubagentsBuildUnderACut`). They could still disagree where the
asking session held a **build**: the advice could not see that and said yes, and the gate refused
the second escape. **GOV-B79 closed that.** The MCP server now names its session from the harness's
session registry, keyed by its own parent PID (hook-surface.md §20.8; §8 below), so `advise` reads
the escape and fair share for the real asker
(`TestAdviceAndGateAgreeForASessionAlreadyHoldingABuild`). Where the registry cannot name one, the
advice still asks with no session and gives the old answer, so this divergence remains only there.

**What "holds nothing" means: the options, and what each costs.**

- **Count only build leases (chosen).** `heldBuildsLocked` skips `Kind == Agent`. A session whose
  only holdings are its subagents can take one over-budget build. Cost: an agent spawn can now
  also take the escape when the table is within one agent's weight of the limit, overshooting by
  at most ~0.08 — still one over-budget lease, still bounded by `t.weight < limit`. Fair share
  and the refusal text keep reading `heldLocked`, because an agent lease is real load there.
- **A tolerance on `heldLocked`** (say, under one slot). Cost: a new constant with no measurement
  behind it, and a loop with a dozen subagents deadlocks again at 0.98.
- **Exempt only the asking subagent's own lease**, matched by `agent_id`. Cost: the build path
  would have to carry `agent_id` to the table and the advice has neither session nor agent, so
  the two would disagree by construction; and a loop with one busy and one idle subagent is
  still refused.
- **Exempt builds from the cut, raise B_min or drop the clock signal.** Rejected. The cut is
  right that a throttled fanless machine should run one big thing at a time; what was wrong is
  that the one thing could never start.

**The bound does not change.** At most one lease is over budget at a time (`t.weight < limit`),
and a session holding a build has had its first slot and faces the full rule
(`TestASessionHoldingABuildStillGetsNoSecondEscape`). A full budget still refuses a session of
agents (`TestAFullBudgetStillShutsTheEscapeForASessionOfAgents`).

**A refused request is not demand.** The §5.2 climb reads `DemandWaiting` from the wait queue,
so a request counts only while it is parked, not once it has been refused; and the idle reset
needs nothing held, which a live agent lease prevents. Before this fix that stretched the
deadlock past the cooling time for a loop that had stopped asking. With the build admitted on
its first ask it no longer matters for this shape, so it is recorded rather than changed.

#### 6.1c A serial agent loop under a cut (GOV-35)

**Symptom.** The Earbrief agent loop runs exactly one subagent at a time, and its rules forbid
doing a role's work inline, so a refused Agent call ends the run. Twice the gate refused its one
Agent call with `Machine at capacity (4/1 build slots held ...). Run this task inline yourself
rather than delegating it. Do not retry the Agent call.`, with load about 4.5 and, as far as the
loop could see, nothing else running. The installed binary was 0.1.15, after GOV-34 and GOV-B78,
so neither of those fixes was missing.

**Cause, from daemon.log.** The holder was not stale and not invisible: it was another session's
**backgrounded Heavy build**, alive and doing real work, under the clock cut holding the budget
at 1.

```
2026-12-02T13:51:07 budget deny session=440ddf15-… reason=capacity cause=capacity slots=3.91/1 denials=1
2026-12-02T13:51:24 budget release session=11ec9b04-… kind=build class=heavy weight=3.75 held=59.712s by=task-notification
2026-12-05T12:04:12 budget deny session=0a4c2e5b-… reason=capacity cause=capacity slots=3.83/1 denials=1
2026-12-05T12:10:52 budget release session=95b77d36-… kind=build class=heavy weight=3.75 held=7m52.773s by=task-notification
```

That Heavy came in through the first-slot escape (§6.1), which is correct and leaves the table
over budget, so `t.weight < limit` is false and the escape is shut for every other session until
it ends. The loop held nothing and asked for 0.08 of a slot, and the only thing the rule could
do with it was park it for `wait_max` and refuse it. Parking could not help: these builds ran 4
to 9 minutes. "4/1" read as nonsense because the refusal named neither the build nor its owner.

**The rule: a session's only agent is admitted** (`lease.serialAgentLocked`). An agent spawn
from a session holding no agent lease, tentative or confirmed, and weighing less than one slot,
is admitted whatever the table holds, and is not put behind the wait queue either (§6.2). Fair
share is skipped with it.

**Why that is safe.** A subagent's own cost is its harness process, which is its 0.08
(`budget.AgentWeight`, §5.2). What loads the machine is the builds it runs, and every one of those
still goes through the gate as a build keyed to the session (GOV-B35), facing the full rule and the
escape like any other. Gating the spawn itself protected nothing that a serial loop could do, and
refused the loop outright.

**The bound.** One agent lease per session over budget, 0.08 slot each. A session's second
concurrent agent is a fan-out and faces the full rule (`TestGOV35ASecondConcurrentAgentIsStillRefused`).
A spawn that names no weight, which an older gate sends, contends for a whole slot and does not
get the pass, because the argument above is the 0.08. The escape's `t.weight < limit` still
counts agent leases, a serial agent's included, so the build overshoot stays at one lease. The
cost is that a serial agent can shut the escape on a table within 0.08 of the limit, as any agent
lease could before.

**Options rejected.** *Parking the loop until a slot frees*: `maxParkedWait` is 20 s, the Heavy
builds ran minutes, and the harness blocks a foreground `sleep`, so an agent cannot wait and retry
either. *Exempting agents from the budget entirely*: a fan-out of twelve is real load and the
reason the budget governs spawns at all. *Letting the escape fire beside an over-budget lease*:
that is the unbounded escape §6.1 exists to prevent.

**Reclaimed before a decision.** The reaper runs every 2 s, so a holder that ended since its last
tick still counted against the request in front of it. An acquire that the table would refuse now
runs the reaper once, hands anything freed to the queue, and asks again. A parked acquire does the
same when its wait expires, before it is refused. Only the refusal path pays for it; the
uncontended grant does not. The log line is `reaped N lease(s) before a decision`.

### 6.2 Wait queue

FIFO across sessions. The next freed slot goes to whoever has waited longest, so a noisy
session cannot starve a quiet one.

**Built in GOV-08.** One queue for the whole daemon, not one per session, and the walk is
strict: it stops at the first waiter it cannot satisfy rather than skipping to one it can,
because skipping is how a session asking in a tight loop overtakes a session that has been
waiting. Waiters are woken on release, on session end, and on the reaper tick — the last
unconditionally, as a backstop, so a lost wake-up costs latency rather than a full `wait_max`
spent beside a free slot. The queue decides *order*; max-min fair share (§6.1) decides who may
join it.

**A fresh acquire may not jump the queue (GOV-18).** Because the pump stops at the first waiter
it cannot satisfy, a non-empty queue is always one whose *head does not fit* — so a caller
asking for less than the head would be granted immediately every time. An agent at 0.08 slots
would sail past a Heavy build at 3.75 on every attempt. That is the same starvation the strict
walk exists to prevent, arriving by the other door, so the fast path is closed whenever the
queue is non-empty. The uncontended case — an empty queue — falls straight through and pays
one mutex-guarded length read.

**The one exception is a serial agent** (GOV-35, §6.1c). A session asking for an agent while it
holds none is admitted by the table whatever it holds, and queueing it behind a Heavy at the head
would refuse it for exactly the wait that rule removes. It takes 0.08, and the head is a request
that does not fit; 0.08 stands between the head and its room only on a table within 0.08 of
the limit. A session's second concurrent agent is not serial and queues as before.

**The queue does not model duration, deliberately.** GOV-18 clause 4 offered the choice of
scheduling on GOV-14's cost classes or saying plainly that it does not. It does not, because
the classes predict *cost*, not *time*, and measuring them against the corpus says they predict
time only weakly — see §5.6a. Ordering a queue on a 4.1x signal buried in 33–54x within-class
noise would trade away the strict FIFO, which provably prevents starvation, for a guess that is
wrong on 18.5% of the simplest comparison.

**What that costs a starved session, measured:** 16.8% of gated commands run longer than a full
30 s parked wait (37.6% of Heavy ones). A session queued behind one of those is refused for
capacity rather than served, and retries under the deny cooloff. The exposure is bounded by
`maxParkedWait` and by nothing else. That is acceptable only because §6.1 caps what the
long-building session can hold in the first place: a long build occupies its own session's
share, not the machine.

**That bound did not hold for a session's first slot, and §6.1a is what it cost** (GOV-34).
"Starvation is bounded by the length of the builds already running" is true of the table and
false of what the session experiences: the gate refuses at `maxParkedWait` and tells the model
not to start further builds, so a session whose request is larger than the free room retries
into the same table until it gives up. Admitting a session's first slot over budget is what
puts a bound back on the case the queue could not reach.

A waiter that times out at the same instant as the pump grants it a lease keeps the lease
rather than being refused beside it — the removal and the hand-over happen under one lock, so
a granted lease always has exactly one owner. A client that disconnects before it can even be
told it is waiting has its slot handed straight back, rather than left to a 30 s TTL.

### 6.3 Depth

Only depth-0 fan-out consumes leases: **a spawn requested by a subagent is denied outright.**
This is the simplest correct answer to the nested-deadlock failure (all slots held by agents
themselves waiting for slots), and nested fan-out is rarely what was wanted.

**Depth is read from the presence of a top-level `agent_id` in the `PreToolUse` payload**
(absent ⇒ depth 0, present ⇒ the caller is itself a subagent). There is no depth field, and
Claude Code does **not** refuse nested spawns on its own — measured `max_depth: 2`,
`refused.depth_limit: 0` (§10.1). This invariant is entirely the governor's to enforce.

**Corrected in GOV-08.** This section and the §4.2 table both used to say "depth > 1 is
denied", which was unenforceable as written and denied nothing. The `depth` field on the wire
is the *caller's* depth, fixed by the paragraph above at exactly two distinguishable values —
0 for the main session and 1 for a subagent — so it is never greater than 1 and the rule
never fired. The enforceable rule is the single test §10.1 already names: `agent_id` present
means nested, and nested is refused. The daemon therefore denies at depth ≥ 1.

**Spawns only (corrected in GOV-B35).** The rule covers a spawn (`Agent`, `Task`, an empty
`tool_name`, a `SendMessage` resume — whatever the gate governs as a spawn). It does **not**
cover a build. A build holds its lease and finishes; it never waits on a slot for a child, so
it cannot cause the nested deadlock above. Many builds are launched by subagents (§1), and
build concurrency is exactly what is rationed, so **a subagent's builds are rationed by
capacity like any other build**: granted, parked, or refused for capacity, never for depth.
The gate sends `depth: 0` with every build, and the daemon ignores `depth` on a request whose
`kind` is `build` — both, because during an upgrade an older gate still sends `depth: 1` with
a subagent's build and an older daemon still refuses one. A request with no `kind` is an older
gate's spawn and stays subject to the rule. The `request_build` tool asks only about
builds, so it never relays a depth refusal: a `depth` answer to it is read as unrecognised.

The depth refusal is decided **before** the budget is consulted and is never parked. A nested
spawn is not short of a slot, it is not allowed one, and holding it for twenty seconds to
reach an answer that was already known would stall a session for nothing. Its reason text
deliberately names no slot count, because a count invites a retry once the count moves, and
for this caller it never will.

---

## 7. Wire protocol

The endpoint is a URL, not a path: `unix:///Users/you/.claude/governor/sock` in v1, and
nothing in the gate or the daemon assumes the scheme. Newline-delimited JSON, one request
per connection. Deliberately boring — this is a hot path.

```jsonc
// Every message carries "v" (protocol major) and, on requests, "principal".
// principal is single-user in v1 and always resolves locally - it exists so that a
// second tier never has to retrofit identity into an already-shipped wire format.
// It is no longer merely carried: GOV-26 plumbed it from the gate through the daemon
// into every budget source, because a source governing an account rather than a host
// has no answer without it. The local source ignores it, as it should.

// -> acquire
{"v":1,"op":"acquire","principal":{"user":"peter","team":null},
 "session":"abc123","tool_use_id":"toolu_01...","depth":0,"wait_ms":20000}
// -> acquire for a SendMessage resume (GOV-B56, §5.6g). `resume` is the agent_id it targets,
//    so the lease is bound to that agent's confirm and FIFO passes over it. Sent only for a
//    SendMessage whose `to` has the agent_id shape. Additive: an older daemon ignores it and
//    binds FIFO; a daemon reading an older gate gets "" and binds FIFO.
{"v":1,"op":"acquire","principal":{"user":"peter","team":null},
 "session":"abc123","tool_use_id":"toolu_01...","depth":0,"wait_ms":20000,"tool":"SendMessage",
 "kind":"agent","slots":0.08,"resume":"ab6d25847dc0e2b9f"}
// -> acquire for a build from inside a subagent (GOV-B91, §5.6h). `caller` is the payload's
//    agent_id, so the reaper reads the subagent's own transcript for a refused call. Sent
//    only on a build. Additive: an older daemon ignores it; a daemon reading an older gate
//    gets "" and a refused subagent build keeps the TTL.
{"v":1,"op":"acquire","principal":{"user":"peter","team":null},
 "session":"abc123","tool_use_id":"toolu_01...","depth":0,"wait_ms":20000,"tool":"Bash",
 "kind":"build","class":"medium","slots":1,"caller":"aca0c17642a96d305"}
// -> acquire for a build, with the prompt it was made under (GOV-B94, §5.6h). `prompt_id` is
//    the PreToolUse payload's, kept on the lease so an Interrupt for a hand decline can release
//    the main-thread builds of that prompt. Sent only on a build. Additive: an older daemon
//    ignores it; a daemon reading an older gate gets "" and leaves that lease to the reaper.
{"v":1,"op":"acquire","principal":{"user":"peter","team":null},
 "session":"abc123","tool_use_id":"toolu_01...","depth":0,"wait_ms":20000,"tool":"Bash",
 "kind":"build","class":"medium","slots":1,"prompt_id":"c123b215-d6c3-455f-9ba9-61ee2616d1bb"}
// <- granted
{"v":1,"ok":true,"lease":"L-0d41","budget":6,"in_use":4,"share":2,"source":"local"}
// <- waiting (GOV-08: interim, sent immediately when the daemon parks the request;
//    exactly one grant or refusal then follows on the same connection)
{"v":1,"ok":false,"reason":"waiting","wait_ms":20000,"budget":6,"in_use":6}
// <- refused, machine genuinely full
{"v":1,"ok":false,"reason":"capacity","budget":6,"in_use":6,"cpu":0.94,
 "thermal":"fair","source":"local","denials":1,"cause":"capacity"}
// <- refused by FAIR SHARE (§6.1): the machine had room, it belongs to another session
{"v":1,"ok":false,"reason":"capacity","budget":6,"in_use":3,"slots":3,"cpu":0.51,
 "thermal":"nominal","source":"local","denials":1,"cause":"share"}
// <- refused, the machine had room and this request is bigger than what is left (§6.1a).
//    `asking` is the weight the admission rule used, and without it the message contradicts
//    itself; `ceiling` and `cut` say why the budget is below what this host could allow, and
//    are omitted when it is not. All three are additive — an older gate ignores them.
{"v":1,"ok":false,"reason":"capacity","budget":4,"in_use":1,"slots":1,"asking":3.75,
 "cpu":null,"thermal":"nominal","source":"local","denials":1,"cause":"capacity",
 "ceiling":6,"cut":"run queue"}
// <- refused, and some of what is held is this session's own backgrounded build (GOV-B41).
//    `own` (GOV-49) is how much of `slots` the session holds; `own_background` names its
//    background tasks, so the refusal can say which earlier command is holding the slots.
//    Both additive: an older gate ignores them.
{"v":1,"ok":false,"reason":"capacity","budget":1,"in_use":1,"slots":1,"asking":1,
 "cpu":null,"thermal":"nominal","source":"local","denials":1,"cause":"capacity",
 "own":1,"own_background":["bqodkcz89"]}
// <- refused, naming who holds the slots, heaviest first, at most eight (GOV-35, §4.2).
//    `own` marks the refused session's own lease; `agent` is a confirmed agent lease's
//    subagent, `task` a backgrounded build's task. Additive: an older gate ignores it.
{"v":1,"ok":false,"reason":"capacity","budget":1,"in_use":3,"slots":3.91,"asking":0.08,
 "cpu":null,"thermal":"nominal","source":"local","denials":1,"cause":"capacity",
 "holders":[{"session":"95b77d36-…","kind":"build","class":"heavy","task":"bqwtuuk6o","age_s":518},
 {"session":"2cbfeab8-…","kind":"agent","age_s":124},
 {"session":"0a4c2e5b-…","own":true,"kind":"agent","agent":"aeca74670b501a296","age_s":45}]}
// <- refused, nested fan-out (§6.3); never preceded by a "waiting" line
{"v":1,"ok":false,"reason":"depth","budget":6,"in_use":4,"cpu":null,
 "thermal":"nominal","source":"local"}
// <- version rejected (the gate treats this exactly like an unreachable daemon)
{"v":1,"ok":false,"reason":"unsupported_version","supported":[1]}

// -> confirm
{"v":1,"op":"confirm","session":"abc123","lease":"L-0d41","agent_id":"ag_77",
 "pid":48213,"pid_started_at":1757212800}
// <- confirmed. `reason` is "" on time, "late" for a reinstated lapse (§5.6f), "wake" for a
//    subagent this session already governed, woken after an idle stop released it (§5.6g).
//    Nothing to bind answers ok=false reason="no_pending_lease".
{"v":1,"ok":true,"reason":"wake","lease":"L-0d42","in_use":2}
// -> release
{"v":1,"op":"release","session":"abc123","agent_id":"ag_77"}
// -> release from a BACKGROUND subagent's SubagentStop (GOV-B56, §5.6g). `background_agent`
//    says its background_tasks listed the agent itself; `running` is the task ids listed
//    running beside it, whose background build leases are kept. Both additive: an older hook
//    sends neither and every background build of the agent is released, as before.
{"v":1,"op":"release","session":"abc123","agent_id":"ag_77","background_agent":true,
 "running":["br8i8xjdp"]}
// -> finish (a Build lease, keyed by the tool_use_id its acquire carried). `hook_event` is
//    PostToolUse or PostToolUseFailure, for the daemon's release log only (GOV-B29): never
//    acted on, read from a closed set, and absent from an older hook, which is logged as
//    PostToolUse. Additive; no protocol bump. It is not `hook_event_name`, the PAYLOAD's key,
//    so that one name does not mean two things on either side of the hook.
{"v":1,"op":"finish","session":"abc123","tool_use_id":"toolu_01...","hook_event":"PostToolUseFailure"}
// -> background (GOV-B41). Sent by `finish` INSTEAD of releasing, when PostToolUse carries
//    tool_response.backgroundTaskId: the command is still running. It releases nothing; it
//    names the lease so its real end can find it. `agent_id` is the subagent that ran the
//    command, absent on the main thread. `task_id` must be 1-32 lowercase letters and digits,
//    because it is written into the release log; anything else is answered "bad_task_id" and
//    the lease simply keeps its TTL. An older daemon answers "unknown_op", with the same result.
{"v":1,"op":"background","session":"abc123","tool_use_id":"toolu_01...","task_id":"bqodkcz89",
 "agent_id":"ad08ea6c22cc50ff3"}
// -> settle (GOV-B41). Sent by `settle` on UserPromptSubmit when the prompt is a
//    <task-notification>. `ended` is every <tool-use-id> in it; each is released exactly as
//    finish would. A list because one prompt may carry more than one notification.
{"v":1,"op":"settle","session":"abc123","hook_event":"UserPromptSubmit","ended":["toolu_01..."]}
// -> refused (GOV-B94, §5.6h). Sent by `refused` on PermissionDenied, PostToolBatch and
//    Interrupt. `hook_event` names which, from a closed set, and is logged as the release's
//    `by=`. `refused` is the tool_use_ids of the Bash calls the event names (one for
//    PermissionDenied, up to 32 for a batch); each one's build lease is released only while it
//    is still in the foreground, never once `background` has marked it. `prompt_id` is sent by
//    Interrupt only, and releases the main-thread foreground build leases the gate took under
//    it. `refused` and `prompt_id` are new keys, checked against every other message on this
//    connection. An older daemon answers "unknown_op", and the reaper releases from the
//    transcript as before.
{"v":1,"op":"refused","session":"abc123","hook_event":"PostToolBatch","refused":["toolu_01..."]}
{"v":1,"op":"refused","session":"abc123","hook_event":"Interrupt","prompt_id":"c123b215-d6c3-455f-9ba9-61ee2616d1bb"}
// -> session
{"v":1,"op":"session","action":"start","session":"abc123","pid":48001,"weight":1}
// -> status (statusline, doctor, /governor). `client` (GOV-B49) is "statusline", "doctor" or
//    "install": the three send otherwise identical requests. For the daemon's log only.
{"v":1,"op":"status","client":"statusline","deadline_ms":1795408010811}
{"v":1,"budget":6,"in_use":4,"waiting":1,"cpu":0.61,"thermal":"nominal",
 "binary_version":"1.2.0","build":"9f2c…","sources":[{"name":"local","budget":6}],"sessions":[...],
 "pinned":false,"paused":false}
// -> control (the manual overrides of section 9.1). `control` and `limit` are NEW KEYS and
//    had to be: this connection's decode struct already carries `action` (the session verb)
//    and `slots` (the gate's lease weight, a FLOAT), so reusing either would have made every
//    `limit` decode as something else entirely. Third instance of the trap below.
{"v":1,"op":"control","principal":{"user":"peter","team":null},
 "session":"abc123","control":"limit","limit":2,"for_ms":1800000}
// <- the resulting state, not an acknowledgement: `resume` with nothing pinned and `limit`
//    against a daemon already at that number both succeed, and only the state tells them apart.
{"v":1,"ok":true,"budget":2,"source_budget":6,"pinned":true,
 "pinned_until":"2026-09-20T23:53:17Z","in_use":0}
// <- from a daemon that PREDATES this operation: the ordinary unknown-op ack. The client MUST
//    read it as "no answer" and say so, never as a refusal — during an upgrade there is a
//    daemon of one version and a command of another, and a person told "refused" goes looking
//    for the policy that refused them instead of restarting the daemon.
{"v":1,"ok":false,"reason":"unknown_op","in_use":4}

// -> advise (MCP request_build, section 8). READ-ONLY: it takes no lease, holds nothing
//    and changes no state, so a session may ask as often as it likes. The gate's own
//    acquire is the only thing that consumes budget.
{"v":1,"op":"advise","session":"abc123","kind":"build","class":"heavy","slots":2.5}
// <- the answer. `granted` is a BOOLEAN, not a count: the question is about one specific
//    command, so "3 of the 5 you wanted" has nothing to be the answer to.
{"v":1,"granted":false,"wait_hint_ms":20000,"reason":"capacity","budget":6,"in_use":6}
// <- from a daemon that PREDATES this operation. It is the ordinary unknown-op ack, in a
//    version the client speaks, and the client MUST read it as "no answer" rather than as
//    "no" — see the closed set of honoured reasons in section 8.
{"v":1,"ok":false,"reason":"unknown_op","in_use":4}
```

`source` and `sources` are plural because the budget is modelled as a *set* of sources
reduced by `min()`, with exactly one entry in v1. That plural is the entire cost of the
seam in section 12.

`binary_version` is the build running the daemon, and it answers a question `v` cannot: two
builds can both speak protocol v1 and still be different binaries. `governor install` reads
it to tell a current daemon from a stale one (section 13.4). It is additive — an older
reader ignores it — and it is absent from a daemon that predates it, which install reads as
"not this binary" rather than as "unknown".

`build` is the sha256 of the executable the daemon was started from, taken once at start-up
before the socket is bound (GOV-43). `binary_version` cannot tell builds apart when both call
themselves `0.0.0-dev`, or when a local build follows a release; `build` can. It is the same
digest `install` uses to decide whether it has anything to copy, so "same build" means one thing
everywhere. It is taken at start-up and never later on purpose: §13.4 installs by `rename(2)`,
which leaves the daemon on the old inode while its path names the new file, so a digest taken
lazily after an upgrade would describe the new binary and report the stale daemon as current.
`"unknown"` means the daemon could not read itself, and every reader treats that as no evidence.
**Absent** means a daemon older than the field, which is older than any binary able to ask, and
every reader treats that as stale. Additive; no protocol bump.

`deadline_ms` (GOV-B49) is on **every** request that goes through `dialAndSend`: the gate, every
hook, the status line, doctor, control and the MCP server. It is the wall-clock instant, in Unix
milliseconds, at which the sender's socket gives up. It is spliced into the encoded object
(`encodeRequest`) rather than declared on each request type, so no client can leave it out. The
daemon reads it only when a reply cannot be written. A sender past its own deadline has already
failed open (or rendered from cache), so that hang-up is an ordinary `reply undelivered ...
cause=deadline` line, not an error. The daemon cannot tell this from its own clock, because a
client's budget starts at process start, and on a loaded machine start-up alone can use most of
the status line's 50 ms. An absolute instant is sent rather than a remaining duration because
both ends share one host clock, while a duration would be stretched by however long the request
sat unread. A reply cut off across a sleep (the wall clock more than 1 s ahead of the monotonic
clock over the exchange, or a wake seen in the last 2 s) is `cause=sleep`. Anything else is
still the `write reply:` error line, with the same `op=`, `client=`, `reply=`, `took=` and
`left=` fields. Additive in both directions: an older daemon ignores both keys, and an older
client's hang-up is logged with `deadline=unknown`. Neither key is acted on. `took=` runs
from the moment `Accept` returned (GOV-B67; before that, from the handler starting), so it
includes time the daemon spent waiting for a CPU.

Every exchange, delivered or not, is also timed (GOV-B67, `cmd/governor/latencylog.go`).
Every 10 minutes the daemon writes one `latency op=<op> load=calm|busy n=<count> ...` line per
op that saw traffic. The line gives p50/p99/max in milliseconds for `total`, `sched` (Accept
to handler start: CPU starvation), `read` (the request line, including the client's own
write), `dispatch` (the handler, lock waits included) and `write`. After those come one
`latency lock=<name> contended=<count> wait=...` line per daemon lock that anyone waited on.
`load=busy` means the run queue was above the controller's cut at the last tick. An
exchange ends at its first reply line, so a parked acquire's wait is not counted. Recording
is lock-free and allocates nothing (`internal/latency`). A quiet window writes nothing.
Nothing reads these lines but people. They exist to say where a slow reply's time went.

The `waiting` line is the one message that is not the end of an exchange, and it is
**compatible in both directions** — which is what let it be added without a version bump. A
gate that cannot wait sends `wait_ms: 0`, is never parked, and never sees it; that is what
GOV-07's gate does and what any older binary still does. A new gate against an older daemon
is refused immediately for capacity and never waits. A daemon sends it only when it has
decided to park, and always follows it with exactly one grant or refusal. A client that reads
a *second* `waiting` line MUST treat the daemon as unreachable and fail open, or the wait can
be extended indefinitely one line at a time.

`denials` is how many times that session has been refused inside a 60 s window, counting the
current refusal. It is counted at the daemon because every gate is a separate process that
remembers nothing.

`cause` (GOV-18) says which half of the admission rule refused: `capacity` when the machine is
full, `share` when it had room belonging to another session. The `reason` stays `capacity` in
both cases **on purpose** — it is the closed set the gate honours (§4.2), and a new `reason`
value would be one an older gate must treat as an unreachable daemon and fail open, silently
ungoverning every share refusal for the length of an upgrade. Additive, so an older gate
ignores it and prints the sentence it always printed; a current one stops saying "Machine at
capacity" on a machine that is half empty.

**It is deliberately not called `share`.** The grant reply already sends `"share": 2` as an
*integer*, and the gate decodes grants and refusals into one struct — a boolean of the same
name makes every **grant** fail to decode, and a gate that cannot decode a reply fails open.
This is the same trap the acquire's `slots` key documents against `weight`. A key is only free
if no other message on this connection already uses it with a different type.

**GOV-B01 is the third instance, and it is why `control` does not reuse `action` or `slots`.**
The obvious names for "pin the budget to N" were `action: "limit"` and `slots: 2` — and the
daemon decodes every operation on this connection into ONE struct, where `action` is already
the session verb with a disjoint vocabulary and `slots` is already the gate's lease weight as a
**float**. A `limit` sent that way decodes as a lease request for 2 slots, which is not an error
anything reports. Three times now, so it is a rule rather than an anecdote: **a key is free only
after checking every other message on this connection, and a new field is guilty until then.**

**A `confirm` from a session the daemon has never seen registers it (GOV-48).** The session
table lives in memory, so a daemon that replaced another one starts out knowing nobody. That
happens on every upgrade. `session start` fires once per session and never again, so before
this change a replaced daemon could never learn about a session that predated it. Fair share
(§6.1) was then split across a list missing exactly the long-running sessions, and `status`
called a session holding a lease "ungoverned". A confirm carries the session's `pid` and
`pid_started_at`, and it can only come from a session whose hooks are loaded, so it is
sufficient evidence to register on. The rules:

- **Only an unknown session is registered.** A confirm carries no weight, so it never updates
  a session that `session start` registered. Updating one would silently reset a
  `governor boost`.
- **A confirm with no `pid` registers nothing.** The reaper skips sessions with no PID, so
  such an entry would stay for the rest of the daemon's life.
- **It is done on confirm, not acquire.** The gate sends no PID, and finding one means walking
  the process table on the path every spawn waits on. The confirm hook already does that walk.
- **The cost is accepted:** a boost set before the restart does not survive it, and the
  re-registered session starts again at weight 1. A boost is temporary by design (§9.1).
- **No protocol change.** It uses fields the confirm already sends.

`status` reports each live session through the same classifier as `doctor` and the status
line. A session that never loaded the hooks is `ungoverned (<reason>)` and must be restarted.
A session not in the table that started before this daemon is `registered with a daemon that
has since been replaced` and needs nothing. A session holding a lease is never called
ungoverned, because the lease itself proves its gate ran.


The daemon MUST tolerate a malformed line by closing that connection only. One bad client
never takes down the broker.

---

## 8. Advisory channel

The enforcement hook alone produces a bad experience: the model starts a build, gets refused,
and burns tokens learning what it could have been told. So the plugin also ships a stdio MCP
server with one tool:

```
governor__request_build(command: string, why: string)
  → { granted: bool, wait_hint_ms: int, reason: string }
```

**The ask is per COMMAND, not per batch, and that is not a cosmetic change from the original
`request_agents(wanted)`.** Phase 0 moved the controlled variable from agent count to build
concurrency (§5.5), and the two questions have different answers in shape, not just in value.
"How many agents may I run" is answered by a smaller number. "May I run `cargo build
--release`" cannot be: there is no fractional build, so the useful answer is usually *not
now, in about twenty seconds*. `wait_hint_ms` carries that and is the field a model can
actually act on.

**One classifier, one answer.** The tool classifies with `internal/classify` — the same pure
function the gate calls, in the same process image — so a command the tool calls cheap is a
command the gate will not lease, by construction rather than by agreement. A session told
"go ahead" and then parked by the gate would be worse than no advice at all, because it
would teach the model to stop asking.

**A cheap command costs no round trip.** 81.6% of `Bash` calls are not build-shaped (§5.5),
and the classifier answers those with no socket, exactly as the gate does. A tool that is
slow on `ls` is a tool that gets worked around.

**It degrades open, for the gate's reason.** With the daemon unreachable — no socket, no
listener, a listener that never answers, a reply this binary cannot read, a protocol version
it does not speak — the tool answers `granted: true`. Invariant 1 is not weaker here than on
the hot path: advice that fails closed would stall a session that was trying to cooperate.

**The set of refusals it honours is closed**, exactly as the gate's is (§4.2), and for a
failure that is not hypothetical: a daemon from before this operation existed answers
`{"ok":false,"reason":"unknown_op"}` — healthy, in protocol v1, and indistinguishable from a
refusal to anything that does not check the reason. Read as a "no" it refuses *every* build
for the length of an upgrade, silently, while the machine is in fact idle. So only `capacity`
and `depth` become a refusal; every other reason is treated as an unreachable daemon. This
was caught by pointing the finished server at the daemon actually running on the development
machine, which is why it is written here rather than discovered by a user mid-upgrade.

**It asks as the session that is asking (GOV-B79).** The admission rule reads who is asking: the
first-slot escape is one per session, and fair share is per session. The server is not a hook and
never sees a `session_id`, so until GOV-B79 it asked with none, and told a session already
holding a build "yes" to a second one the gate then refused (§6.1b). It now reads
`~/.claude/sessions/<getppid()>.json` on every governed call and sends that file's `sessionId`.
Claude Code starts the server as a direct child of the session's `claude` process, and a
subagent's call reaches the same server, so this is the session the gate keys the build to,
including a subagent's (hook-surface.md §20.8). The file is read on every call because `/clear`
changes the session under a running server. `CLAUDE_CODE_SESSION_ID`, which is in the server's
environment, is not read: it is fixed when the server is spawned and goes stale on `/clear`.
Anything the registry cannot answer (no file, another PID, a recycled PID, a parent that has
gone) sends no session, which is the old question with the old answer. Reading a file takes
nothing, so the advice stays side-effect free.

**Advice steers; the hook enforces.** The advisory channel exists to make the common case
pleasant, not to be trusted — a model that *can* ask will sometimes forget, so the budget is
enforced underneath it regardless. Note that the server is a stdio child of the session and
is therefore inside `claude_cpu`, unlike the servers measured in phase-0-findings.md §5, and
that it is started at session start whether or not it is ever called
(hook-surface.md §20.4). It stays cheap: no sampler, no polling, no goroutine that outlives
a call.

The name a session actually sees is
`mcp__plugin_build-governor_governor__governor__request_build` — Claude Code prefixes
`mcp__plugin_<plugin>_<server>__` onto the tool's own name rather than replacing it, so
`governor` appears three times. That is measured, not composed (hook-surface.md §20.5); the
obvious guess is wrong and produces a permission denial that reads like a broken server.

**Three channels carry the advice, and they are not interchangeable.** The tool above is
useless to a session that does not know it exists, and what a session knows *before* it decides
to run a build is not the same as what it can go and read afterwards. Measured in
[hook-surface.md](hook-surface.md) §16.1 and §21.2:

| Channel | When the model sees it | What belongs there |
|---|---|---|
| `SessionStart` `additionalContext` | every session, unconditionally | the standing instruction: call the tool before an expensive build, and **not** before ordinary shell work |
| the bundled skill's `description` | resident, from session start | one line saying the skill exists and when to reach for it |
| the bundled skill's **body** | only after the skill is invoked | the detail — how to read `wait_hint_ms`, what to do on a refusal |

**A standing instruction cannot live in the skill body.** §21.2 measured progressive
disclosure directly: a marker in the frontmatter description was in context with no tools
available, and a marker in the body was invisible until the model invoked the skill. A model
that has to invoke a skill to learn it should have asked has already run the build.

The skill's name as a session sees it is `build-governor:heavy-build` — colon-separated, and
prefixed with the **manifest `name`** rather than the directory name, which is a different rule
from the MCP tool's underscores above (§21.2, answer 4). Neither name can be composed from the
other; both are measured.

**All three shipped with GOV-17** — `sessionStartAdvice` in `cmd/governor/advice.go`, and
`skills/heavy-build/SKILL.md` written by install from `pluginSkill`. The instruction says what
*not* to ask about as plainly as what to ask about, makes "unsure" resolve to not asking (the
gate is underneath either way), and says the answer decides **when** a build or test runs and
never **whether** — the counter-metric below, written into the advice itself.

**They ship as a convenience, not as a proven saving.** The success metric this section
proposed — denials per hour falling with the budget unchanged — was measured and could not be
scored on this machine: denials, the peak and finally `p99` child cores each failed the
pre-registered halves test, the last by twice its bar over a 32-day baseline. GOV-17 closed
clause 2 as unscoreable on 2026-10-24 rather than run an after-window that could only say
"cannot tell"; [advice.md](advice.md) carries the figures. Nothing here is evidence that the
advice lowers load, and nothing here is evidence that it does not.

**And a counter-metric, which is not optional.** Denials per hour falls to zero if sessions
stop building at all, and that is a worse machine, not a better one — the metric above would
report it as a complete success. So the gate records every gated build and what became of it
(`trace.Build`, record schema v3), including the ones that RAN, which `daemon.log` deliberately
does not: it writes only when the budget moves or binds, and a session that quietly stops
running its tests moves nothing. Test-suite runs are counted from the build records and a drop
in them falsifies the story regardless of what denials do.

The instrument, its known defects and the reading rule fixed in advance are in
[advice.md](advice.md). The rule is written before the window opens, for the reason
[dogfooding.md](dogfooding.md) gives: a week of impressions is not the evidence this repo
accepts anywhere else.

**The instrument is strictly downstream of enforcement.** The build record is written after any
refusal has reached stdout, never before, because `trace.Append` opens a file and an open can
block — and a write ordered ahead of the deny would turn a wedged disk into a governor that
silently grants everything. The accepted cost of that ordering is that a gate whose budget
expires mid-write loses the line, so a window's build count is a floor rather than an exact
figure. Measured cost of the write: 29.5 us, against a 100 ms budget, on the 18.4% of `Bash`
calls that are gated and already pay a round trip.

---

## 9. Package

```
claude-governor/                  the repo
├── install.sh                    curl-able bootstrap: fetch binary, then `governor install`
├── cmd/governor/                 one static binary
│   ├── daemon gate confirm release session status mcp statusline
│   ├── install uninstall doctor calibrate version
│   └── trace                     the measurement log: Phase 0 traces, and GOV-17's builds
├── internal/
│   ├── transport/                endpoint URL → net.Conn. unix:// in v1, tcp:// later
│   ├── budget/                   Source interface; LocalSource in v1; reduced by min()
│   ├── lease/                    table, TTL, Liveness interface (PID+starttime in v1)
│   ├── signals/                  Sampler interface; sampler_darwin.go, sampler_linux.go
│   └── config/                   versioned schema, migration, atomic write
├── skills/heavy-build/SKILL.md   the advice's detail (sections 8, 21.2) — GOV-17 clause 1
└── commands/governor.md          status | limit N | pause | resume | boost (section 9.1)

~/.claude/skills/build-governor/ the installed plugin, written by `governor install`
├── .claude-plugin/plugin.json    name, version, description
├── hooks/hooks.json              the eleven hooks in section 4.1
├── .mcp.json                     the advisory server in section 8
├── skills/heavy-build/SKILL.md   the bundled skill (section 8)
├── commands/governor.md          the slash command (section 9.1)
└── bin/governor                  the binary those hooks run

state  → ~/.claude/governor/      sock, daemon.pid, daemon.log, daemon.log.1, daemon.start, statusline.json,
                                  statusline.json.*, rate_limits.json, rate_limits.json.*,
                                  statusline-wrapped.json, statusline-wrapped.json.*,
                                  onboarded, surface.json, surface.json.tmp,
                                  hooks-history.json, hooks-history.json.tmp,
                                  upgrade-source.json, upgrade-source.json.*,
                                  config.json, baseline.json, baseline.json.tmp,
                                  samples.jsonl, samples.jsonl.1,
                                  samples.pre-bound-<ts>.jsonl, samples.week-<ts>.jsonl.gz,
                                  samples.week-<ts>.jsonl, samples.week.link, samples.week.tmp,
                                  sampler.lock, sampler.log
config → the state directory's config.json, always (GOV-44; §13.3a)
```

**The installed tree is SIX files**: `.claude-plugin/plugin.json`, `hooks/hooks.json`, `.mcp.json`,
`commands/governor.md`, `skills/heavy-build/SKILL.md` and `bin/governor`. It was five until GOV-17
shipped the skill on 2026-10-24, and until then this section carried a `NOT YET SHIPPED` marker
on that line, because a layout diagram had already once drifted ahead of the code (§13.3,
2026-09-23). GOV-35 asserts this list against a real install in a clean container,
which is what stops a layout diagram from being the only thing that knows.

**That assertion is `scripts/clean-install-test.sh`, run by CI on every push** against
`debian:stable-slim` (glibc, coreutils) and `alpine:3` (musl, busybox). It builds both linux
artefacts from the working tree and serves them over TLS through `install.sh`'s own
`GOVERNOR_BASE_URL`, so what is installed is the commit under test rather than the last release,
and `curl --proto '=https'` is never relaxed to make a test pass. In the container it asserts
the six installed paths, that `skills/` holds nothing but the one skill, that `doctor` reports a named set
of `ok` checks and **exactly** `sessions` and `spawn` as unverified, that a reinstall over a
running daemon does not kill it (§13.4), and that `uninstall` leaves `$HOME` byte-identical.

Three things it found that no test on the developer's machine could:

- **A fresh machine has no `settings.json`, so install CREATES one** — the mirror image of the
  merge-and-back-up path §13.3 describes. Uninstall must then *remove* that file rather than
  restore a backup of something that never existed. It does, and now that is proven rather than
  assumed.
- **`doctor` has TWO unverifiable checks where there is no Claude Code, not one.** `spawn` was
  expected; `sessions` is the second, because the session registry is filled by `SessionStart`
  hooks firing in real sessions and a container has none. The set is asserted by name rather
  than by count, because GOV-30's hole was a check that could not verify being counted as fine.
- **A digest that cannot see the disk reports success.** The first version listed directories
  with `find -printf`, which busybox rejects, with the error swallowed — so on alpine the
  directory half was empty and a leftover directory would have compared equal. The script now
  uses only POSIX `find`, and checks its own instrument: the digest taken after install MUST
  differ from the one before it, or the byte-identical comparison at the end is meaningless.

**§13.3's table is the normative list of paths; the state line above is a summary of the part
of it under `~/.claude/governor/`.** GOV-B09 found it naming five of nine — `daemon.start`
(GOV-11), `onboarded` (GOV-22) and the sampler's lock and log (GOV-02) had each been added to
§13.3 without this line following, which is the same drift as the status line a few
paragraphs down and in the same section. `TestSectionNineNamesEveryStateFile` holds the two
together now, because a summary nobody can check is how the first one survived. Adding a path
means adding it to §13.3, as §13.3 already requires; the summary then has to follow or the
suite is red.

**The installed plugin goes in `~/.claude/skills/`, not `~/.claude/plugins/`.** GOV-21
measured why ([hook-surface.md](hook-surface.md) §15): `~/.claude/plugins` holds a marketplace
cache and its bookkeeping, and a directory dropped beside them is loaded by nothing.
`~/.claude/skills/<name>/` auto-loads as `<name>@skills-dir` with no `settings.json` entry at
all, its `hooks/hooks.json` fires for a *matched* `PreToolUse`, and `${CLAUDE_PLUGIN_ROOT}`
and `${CLAUDE_PLUGIN_DATA}` both expand. Registering the gate in the other directory would
have been the silent never-fires failure §10.1 exists to prevent, arriving by a different
door.

The binary lives **inside** the plugin. One copy, so there is nothing for an upgrade to leave
skewed, and `${CLAUDE_PLUGIN_ROOT}/bin/governor` is one string on every platform — the release
artefacts are `governor-darwin-arm64` and friends and are renamed on the way in.

`.mcp.json` sits at the plugin root and registers `governor mcp` as a stdio server (section
8). That a **skills-dir** plugin loads it at all was measured for GOV-16 rather than assumed
— hook-surface.md §20 — because a plugin's MCP registration is a different component from its
hooks, and §15 had only ever measured hooks. The server it names is
`${CLAUDE_PLUGIN_ROOT}/bin/governor mcp`: the same one binary, which is what makes a server
started at every session start (§20.4) affordable.

`governor trace` is Phase 0 (GOV-02) and is deliberately not part of the surface above it.
It is `trace agent` (the `SubagentStart`/`SubagentStop` hook body), `trace sample` (the 1 Hz
sampler), `trace ensure` (the `SessionStart` hook that lazily starts the sampler), and its own
`trace install`/`trace uninstall` pair. It gates nothing and decides nothing; it only records
to `samples.jsonl`.

**`samples.jsonl` is not only Phase 0's (GOV-B26).** Since GOV-17 the gate appends a `build`
record for every gated command, so every install writes to it whether or not `trace` was ever
installed, and `doctor --report` reads it back. It is **bounded**: when the live file reaches
16 MiB (`trace.MaxBytes`) it is renamed to `samples.jsonl.1`, replacing the previous one, so
on a stock install the log never takes more than about 32 MiB. The number was chosen against both writers. Build
records arrive at about 50 KB a day on a heavily used machine, so each file holds about a year
of them. The Phase 0 sampler writes 556 bytes a second (30,152 records in 16,777,218 bytes,
2026-12-21), about 48 MB for a day awake, so a file holds 8 to 10 hours of it, and the sampler
keeps its own week, below. Before the bound one machine reached 699 MB in six weeks.

**While the sampler runs, it keeps its last seven days (GOV-B95).** Ten hours was too short for
anything measured over a week, and three analyses lost their trace to rotation. Raising the
bound would have charged every install for one instrument, so the sampler does it instead
(`internal/trace/keep.go`). It hard-links each new `samples.jsonl.1` to
`samples.week-<ts>.jsonl`, where `<ts>` is the time of the last record in it, and compresses
that to `.jsonl.gz` in the background. It removes a kept file once its newest record is over
seven days old (`trace.KeepFor`), checking at each rotation and every hour. **The bound is
128 MiB for the kept files together** (`trace.KeepMaxBytes`): past it the oldest go first,
whatever their age. A generation compresses from 16.8 MB to 3.0 MB, so the fullest possible
week is about 60 MB and the cap is a backstop. With the sampler gone, nothing adds to the kept
files and nothing removes them: they stay until `uninstall --purge` or a person deletes them.

- **None of it is on the gate's path.** The gate never links, compresses or lists anything.
- **A rotation never replaces a `.1` written to in the last minute** (`rotateGrace`). Otherwise
  two rotations close together would drop a generation the sampler had not linked yet. The live
  file runs over the bound until the minute has passed, and the next write tries again. This
  costs the gate one `stat`, and only when the log is full.
- **A killed sampler loses nothing it had linked.** The plain file is readable as it is, and the
  next sampler compresses it.

Three details of the rotation itself are decisions:

- **The check costs one `fstat` on a descriptor already open, after the write.** On the gate
  that is after the decision is on stdout, so buildlog.go's ordering argument stands, and
  `BenchmarkAppendBuild` measured no difference outside noise (27–34 µs per record either way,
  darwin/arm64, 2026-11-02). The rename runs under a non-blocking `flock` and only while the
  path still names the full file, so two appenders racing at the line cannot rotate twice and
  discard a generation.
- **A file over twice the bound is never rotated away.** No bounded binary can write one, so
  it predates the bound, and it is renamed aside as `samples.pre-bound-<ts>.jsonl` and left
  alone. Rotating it to `.1` would have the next rotation delete it, and bounding what is
  written from now on must not quietly decide to delete what was written before.
- **The sampler's long-lived writer follows the path, not its descriptor.** After every
  record it checks the path still names its file and reopens if not. Without that, a person
  compressing the log by hand leaves the sampler appending to a nameless inode that nothing
  can read or delete until the process exits, and on 2026-11-02 one was found holding 724 MB
  that way.

It is a separate command family rather than a temporary meaning for `gate`, `confirm` and
`release` on purpose: giving those a second definition now would leave the stories that
implement them properly (GOV-05, GOV-07) guessing which one they are replacing. `internal/trace`
and the whole `trace` family are deleted when Phase 1 lands, and `governor install` (GOV-21)
supersedes `trace install`.

The five `internal/` packages are not architecture astronautics: each is one interface with
exactly one implementation in v1, and each is a seam section 12 names. If a package needs a
second implementation before tier two exists, it was premature.

The statusline earns its place: `3/5 slots - cpu 61% - thermal ok` in every session turns an
invisible policy into something watchable, which is most of what makes a governor
trustworthy. Ship it in Phase 1, not as polish.

GOV-29 added one more line it can render, and it replaces the slot count rather than joining
it: `governor: ungoverned - restart to enable`, in a session whose hooks never loaded. Such a
session holds no leases, so it rendered `0/4 slots` — true, and identical to what a fully
governed idle session shows. A person watched that line read zero while two subagents ran and
concluded the governor was working. The count was the thing being misread, so the count is
what goes; and this is the one state where what a reader needs is not a number but an
instruction.

GOV-43 added a clause that joins the count rather than replacing it: `1/4 slots - stale
daemon: governor upgrade` (it named `governor install` until GOV-B72), when the daemon's `build` (§7) differs from the binary rendering the
line, or is absent. The old daemon is still governing, so the count is true. What is false is
the belief that the installed version is the one doing it, and on 2026-10-31 that belief had
been false for 40 days. The clause comes second so a narrow terminal drops cpu and thermal
first. The status line hashes its own executable on a cache miss and keeps the digest in
`statusline.json`, keyed by path, size and mtime, so the hash is paid once per binary rather
than once per second.

**It reports and never restarts, and that was a decision.** A restart-on-mismatch rule would
interact with the lazy-start cooldown, and with two installs coexisting (a dev build in
`~/.local/bin` and the plugin's) it would have each session's line kill the other's daemon in
turn, dropping every live lease each time. A rule that flips between two builds is worse than
saying so.

**A restart from the gate was, until GOV-44, a restart without calibration — and that reason
is now gone; the decision stands on the others.** The only way a hook can start a daemon is
`lazystart.go`, and a daemon started that way inherits `CLAUDE_PLUGIN_DATA` from the hook.
`config.Path()` honoured that variable and `transport.DefaultEndpoint()` did not, so the daemon
bound the right socket but read `$CLAUDE_PLUGIN_DATA/config.json` rather than the file `governor
calibrate` wrote. Measured 2026-10-31 (docs/dogfooding.md): install's daemon at 19:06Z logged
`run-queue threshold 6.08` from the calibration then on disk; a lazy-started one at 19:24Z logged
no calibration line and served ceiling 6 against a calibrated `b_max` of 4. GOV-44 made
`config.Path()` ignore the plugin variable (§13.3a), so a gate-started daemon now loads the same
file a terminal-started one does, and every daemon reloads `config.json` when it changes. A
restart from a hook would therefore no longer trade a stale calibrated daemon for a current
uncalibrated one. **That does not reopen report-never-restart.** The two reasons above it — the
lazy-start cooldown interaction, and two coexisting installs killing each other's daemon in
turn — are untouched by GOV-44, and either alone is enough. If the decision is revisited, it is
on those grounds, and this paragraph should say so when it is.

**GOV-B72 revisited it on those grounds, and the status line still only reports.** What changed
is that the DAEMON now follows one upgrade route on its own: after `brew upgrade` it runs brew's
`governor install` itself (§13.4). Neither reason applies to that:

- **No two installs take turns.** The daemon follows exactly one path, recorded by the install
  that ran last, and only when that install ran from a Homebrew keg; every other install removes
  the record. A dev build in `~/.local/bin` installed over brew therefore stops the following,
  and nothing flips back, because the follower only ever moves toward the recorded build and
  after it has run the two digests are equal.
- **No lazy start is involved.** The install it runs stops the old daemon and starts the new one
  itself (`startDaemon`); the gate and `lazystart.go` play no part.

The status line and the gate are unchanged: neither restarts anything. The clause now names
`governor upgrade`, the one command that upgrades by whichever route installed the governor. The gate is not involved either: hashing a binary on every spawn is hot-path cost,
and the gate's only channel to a person is a deny.

GOV-B07 added the other half of that. Claude Code runs a status line on events — an assistant
message, a compact, a permission-mode change, a settings change — and on nothing else unless
`statusLine.refreshInterval` is set (hook-surface.md §14.2). A session that has spawned a
fan-out and is waiting for it produces no assistant message until the fan-out ends, so the
line displayed whatever it captured before the spawns, for the entire duration of the one
thing it exists to make watchable. Install now writes `refreshInterval: 2`, in seconds.

Two seconds is argued rather than picked, and the measurement that decides it is not the one
expected. One invocation costs 4.32 ms of CPU on this host, of which the socket round trip to
the daemon is 0.6 ms: nine tenths of the cost is starting a process. So the interval cannot be
justified by what it saves the daemon, and `statusline.json` does not do what §13.3 below
originally claimed for it. What is left is affordable at any interval — S sessions at N
seconds cost S/N × 4.32 ms of CPU per second, so twenty sessions at two seconds is 0.5% of
this eight-core machine — which means the number has to come from what the line is for. Two
things fix it: it must be strictly longer than the one-second cache, or a lone session's timer
fires exactly at expiry and whether it reads the daemon or a stale entry is a race; and the
worst case from a lease changing to the line showing it is the interval plus a 300 ms debounce
plus up to a second of cache, which at two seconds is 3.3 s — inside the tens of seconds a
fan-out worth watching lasts.

**The 50 ms budget is adequate for the round trip, and GOV-B17 measured it under load rather
than assuming it.** The 0.6 ms above is an idle figure, and the question the budget actually
has to survive is a busy machine, because that is when a person looks at the line. 300 real
dial-plus-reply round trips to a live daemon over a unix socket, on this eight-core host:

| | p50 | p90 | p99 | max | over the 50 ms budget |
|---|---|---|---|---|---|
| idle | 177 µs | 208 µs | 297 µs | 2.14 ms | 0 of 300 |
| under a concurrent `-race` suite | 434 µs | 1.14 ms | 3.69 ms | 11.78 ms | 0 of 300 |

Loaded, the p99 is still **13.5x inside** the budget and the worst single observation is 4x
inside it, so the wire is not what spends the 50 ms. What does, when it is spent, is the
statusline process not being scheduled at all — the same starvation GOV-B10 measured from the
other side, where under `GOMAXPROCS=1` with four spinners a 50 ms sleep took 68 ms. That
distinction matters because the two have opposite fixes: a slow daemon would be a reason to
raise the budget, whereas a starved process is a reason not to, since a machine that cannot
give this command 50 ms of wall clock will not reliably give it 500 either.

The consequence is honest and worth stating: on a machine that starved, the line reads
`governor: daemon not running - spawns ungoverned` while the daemon is in fact running and
governing. That is the fail-open direction and it is the right one — the alternative is
printing a slot count nobody measured — but it is a misleading sentence, and if it is ever
seen in practice rather than in a test, the fix is the wording, not the budget.

GOV-10 shipped it, and the line above is what it actually renders. Two departures from what
this section originally illustrated, both deliberate. There is no leading spinner glyph,
because an animated one would have to come from somewhere and the statusline is stateless,
and the separator is the plain hyphen above rather than a middle dot. And every clause after
the slot count is conditional: `cpu` is absent until GOV-12 lands the sampler, and `thermal`
is absent on any host reporting `unknown`, which is every Linux host by design. A clause
naming a fact the daemon did not send would be a fabricated reading on the one surface whose
value is being trusted at a glance.

**GOV-B09 deleted the superseded illustration and pinned the ones that remain.** It outlived
its own correction because prose is not compiled: GOV-10 fixed the line this section leads
with and left the old one standing a paragraph below as history, GOV-22 then corrected §13's
account of the same line, and a reader arriving cold met two halves of one document
disagreeing about the single surface they would look at every day. The illustration stays
prose — moving it into the code would file it where nobody reading the design would find it —
so a test reaches into the prose instead.
`TestTheDocsIllustrateTheStatusLineThatActuallyRenders` extracts every status-line-shaped
span from this file and from README.md and requires that set to equal, exactly, the set of
lines `render` produces for the views it enumerates. An illustration that stops rendering is
red, an undocumented new one is red, and so is deleting them all — which is the failure a
one-directional check would have passed.

### 9.1 The slash command

`/build-governor:governor` is the manual override, and design.md carried it for a long time
as `/governor status | limit N | pause | boost` without anything having been measured. GOV-B01
measured it ([hook-surface.md](hook-surface.md) §22) and three of those words were wrong.

**The name is `/build-governor:governor`.** A plugin command is advertised as `<manifest
name>:<file basename>`, so the bare `/governor` this document illustrated for months is not a
name that exists. It is not a choice — shortening it means renaming the plugin, which moves the
installed path, `${CLAUDE_PLUGIN_DATA}` and every §13.3 row for a cosmetic win.

**It is a prompt, not an entry point.** A command file is expanded into the model's context; it
cannot *be* the implementation. So every verb below is a real subcommand of the binary, and the
command file's job is to run it and show the result. That division is what keeps the override
usable from a script and from `governor` directly, not only from inside a session.

| Verb | Subcommand | Does |
|---|---|---|
| `status` | `governor status` | budget, in use, waiting, CPU, thermal, per-session shares |
| `limit N` | `governor limit N [for D]` | pin the budget at N slots until it expires or is released |
| `pause` | `governor pause [for D]` | stop gating without stopping the daemon |
| `resume` | `governor resume` | release a pin or a pause early |
| `boost` | `governor boost [for D]` | double this session's weight (§6.1) |

**Every override expires.** A pinned limit and a pause both carry a deadline, default one hour,
and the status line says which is in force and how long is left. This is the whole of GOV-B01's
trap and it is not a nicety: a manual override that silently outlives the reason it was set is
how a governor stops being trusted, and the person who set it is by then in a different
context and has no way to know it is still on. Nothing persists across a daemon restart either
— the override lives in memory beside the lease table, for the reason §12.2 gives for the
leases themselves.

**Every reader sees the override (GOV-B34).** A pin is the budget for acquire, for the
wait-queue pump, for `advise`, and for the deny line alike — one number, read through one
function. Pinning up admits callers already parked behind the old budget at once rather than
leaving them to time out; pinning down holds them back. A pause admits the parked callers too:
pause means the cap is off, a caller that asked a moment before it is asking the same question
as one that asks a moment after, and making the first wait out a cap that no longer exists
would answer the two differently. `advise` answers granted under a pause for the same reason.

**The status line says so while an override holds,** and that is the half of this story that
makes the other half safe. A pinned budget is otherwise indistinguishable from one the control
loop chose — the same number in the same place — so the line gains a clause:

`2/2 slots - pinned`

a boosted session says so too, because it is the override that changes nothing anyone can see
— only who wins when two sessions contend, which is invisible from inside either of them:

`1/6 slots - boosted`

and a pause replaces the slot count entirely, for GOV-29's reason and not a new one:

`governor: gating paused`

The count is what would be misread during a pause — it reads `2/4` on a machine that will admit
a fifth and a hundredth — so the count is what goes. Both clauses carry the time remaining when
there is one — the word pinned followed by how long is left — which is deliberately not quoted
here, because a countdown is not a thing a document can illustrate without going stale on the
next tick. `TestTheOverrideClausesNameWhenTheyEnd` holds that part instead.

**The command body uses `$ARGUMENTS`, never `$N`, and its `!`-lines start at column zero.**
Both are §22 findings rather than style: `$N` resolves to the (N+1)th word and leaks the
literal text `$N` when out of range, and a `` !`…` `` that does not begin its line is passed to
the model uninterpreted — which in one probe produced a model reporting the text of a command
as that command's output. On a surface whose entire value is that its numbers are real, that is
the failure worth engineering against, and it is why the command declares `allowed-tools`
covering its own binary: an uncovered pre-execution is refused visibly and substitutes nothing,
leaving the model with an error rather than with something shaped like an answer.

---

---

## 10. Hook surface — confirmed

**Confirmed against `claude --version` = `2.1.263 (Claude Code)` on macOS/arm64, 2026-09-07
(GOV-01), and RE-CONFIRMED against `2.1.270` on macOS/arm64, 2026-09-13 (GOV-30,
[hook-surface.md](hook-surface.md) section 18).** All four facts below were re-measured on
2.1.270 by GOV-01's own method and none of them moved; section 18 records what did change,
none of it load-bearing for the gate. **The `Bash` half of the surface — which GOV-15 gates —
was measured separately on `2.1.270`, 2026-09-14, in [hook-surface.md](hook-surface.md)
section 19**, and its conclusions are in §4.3 and §5.6 rather than below, because they are
about release rather than about spawning. Raw payloads are in
[hook-surface.md](hook-surface.md); this section is the conclusion only. Nothing below is
inferred from documentation. A session that needs a detail not stated here MUST measure it
and extend both files, not guess.

**That version stamp is no longer what `governor doctor` judges by.** GOV-30 found that
comparing the measured-against version to the running one can only ever report that a
measurement is old — it cannot tell a stale-but-still-correct matcher from one that has
stopped firing altogether, and those two are exactly what had to be told apart. Doctor now
asks a ledger of the tool names the gate has actually been seen to catch, per Claude Code
version (§10.4). This section stays the written record, and a test binds the two: the matcher
may not name a tool that no measured payload in hook-surface.md carries.

### 10.1 The four answers

**1. Tool name — `Agent`, and a `Task` matcher also fires.**
`tool_name` on the wire is `Agent`. A hook registered with `matcher: "Task"` fired for it
anyway; `Task` is carried as an alias. Both spellings are live *within this one version* —
the same run reported the same tool as `Task` in its `permission_denials`. So: keep the
both spellings in §4.1's regex, and match on the **payload** value in code. Registering only
`Task` would have worked by luck; relying on the payload saying `Task` would not. §4.1's
matcher also carries `SendMessage`, for the separate reason given in 1a.

**1a. What the gate is gated on — the decision GOV-28 was filed to make.**

The premise GOV-28 carried was that the gate saw about 4% of subagent spawns, because 63 of
70 `SubagentStop` records had no matching `PreToolUse` and correlated with `Skill`. Measured,
both halves are wrong ([hook-surface.md](hook-surface.md) §8.2). A `Skill` runs **inline** and
spawns nothing. The unmatched stops are not subagents: they are `Stop` events that the harness
relabels `SubagentStop` when the execution context that finished is not the main conversation
— overwhelmingly its own away-summary generation, which fires ~183 s after a turn ends. They
have no start, no tools, no transcript, and **no `PreToolUse` under any tool name**, confirmed
with a catch-all matcher watching every tool in every live session.

**So the gate already sees every spawn**, and GOV-14 and GOV-15 need no correction: over
a 25 h window the number of agents the gate leased and the number of subagents that actually
ran were the same nine. What changed instead is one genuine omission — the `SendMessage`
resume path of §4.1, now gated.

Two rules follow, and both are load-bearing:

- **`SubagentStop` is not a spawn counter.** Anything deriving a count of agents from it is
  measuring the harness's bookkeeping as well as its subagents. `release` is safe because it
  keys off `byAgent`, which only `confirm` populates, so a non-agent stop is a `no_lease`
  no-op; nothing else may assume more.
- **`agent_type` present-but-empty on a `SubagentStop` marks a non-agent context**, cleanly
  separating the two populations across every record in the trace. It is a discriminator, not
  a missing field — which is what §4's GOV-02 addendum saw and could not explain.

**2. `tool_input` shape — `{description, prompt, subagent_type?, run_in_background}`.**
`subagent_type` carries the agent type but is **optional** — it was absent on a nested spawn.
`run_in_background` is a bool and background subagents cost the same CPU, so they take a
lease like any other. **There is no depth field.**

**Depth comes from the top-level `agent_id`, not from `tool_input`.** A `PreToolUse` whose
payload has no top-level `agent_id` was issued by the main session (depth 0). One that has it
was issued by a subagent (depth ≥ 1), and the value names the *parent*. That single test is
all §6.3 needs. It also matters that Claude Code does **not** refuse nested spawns itself —
measured `max_depth: 2`, `spawned_by_subagents: 1`, `refused.depth_limit: 0` — so the depth
invariant is entirely the governor's to enforce.

**3. `SubagentStart` — cannot be correlated by ID, and does not fire once per spawn.**

`SubagentStart` carries `{session_id, transcript_path, cwd, prompt_id, agent_id, agent_type,
hook_event_name}`. It carries **no `tool_use_id`**, and shares no other field with
`PreToolUse` that is unique to one spawn (`prompt_id` is per turn, not per spawn). The
`tool_use_id → agentId` binding does exist, but only in the `Agent` tool's **`PostToolUse`**
`tool_response`, which for a foreground spawn arrives *after the agent has finished*.

**Therefore §4.3's per-session FIFO fallback is the design, not a contingency.** It was
validated, not merely assumed: forcing four `Agent` calls into a single assistant message and
popping the oldest unconfirmed `tool_use_id` on each `SubagentStart` reproduced the
`PostToolUse` ground-truth pairing 4/4, in both foreground and background runs. `PreToolUse`
and `SubagentStart` strictly interleave — each `SubagentStart` lands 35–60 ms after its own
`PreToolUse` and before the next one, even in a four-call burst. This ordering is *observed
and unpromised*; the reaper (invariant 2) is what keeps a mispairing survivable.

Worse than the missing ID, and the thing to design against:

- **`SubagentStart` is a start-*or*-resume signal.** One spawn produced **two**
  `SubagentStart` events with the same `agent_id` (and two `SubagentStop`s) — the second when
  `SendMessage` resumed the agent. Confirm MUST be idempotent per `agent_id`, and release
  MUST tolerate firing twice.
- **`SendMessage` resumes a subagent with no `PreToolUse(Agent)` anywhere.** That is a live
  subagent burning CPU that the gate never sees. v1 cannot govern it; the daemon should at
  least not be confused by the confirm that follows. Do not claim the budget is airtight.

Release keys off `agent_id`, which `SubagentStop` does carry — no correlation needed there.

**4. Timeout ceiling — the configured `timeout` is honoured, in seconds, precisely.**
Measured on one spawn with three competing hooks: `timeout: 120` was killed at **119.1 s**;
`timeout: 900` and an unset timeout both ran a full 150 s uncut, and Claude Code *blocked on
them the whole time* (run `duration_ms: 169493`, spawn then proceeded). A `deny` emitted after
20 s was honoured, and so was one emitted after **75 s** with `timeout: 900`.

**20 s block-and-wait is safe with room to spare.** Two riders: §4.1 MUST set `timeout`
explicitly on the gate hook rather than inherit the default — the default was not cut at 60 s
and its real ceiling was not established, so it is not a number to build on. And the ceiling
bounds only the *wait*; the 100 ms connect deadline in §4.4 is unchanged and is what actually
protects the session.

### 10.2 Consequences already folded into this document

§4.1 gains an explicit `timeout`. §4.3 states FIFO as the mechanism. §6.3 states that depth is
read from `agent_id` and that the harness enforces nothing. §7 gains no new fields — the
`tool_use_id` in `acquire` is still what the daemon keys a tentative lease on; it is simply
never echoed back by `SubagentStart`.

The status line is not a hook, but it runs through the same executor and its kill behaviour is
measured in [hook-surface.md](hook-surface.md) §14.4 (GOV-B58, `2.1.331`). A run still alive
when the next refresh starts gets `SIGTERM` to its process group, then `SIGKILL` 1.5 s later,
and its output is discarded. §13.3 (under `statusline.json`) records what `governor statusline` does about it. The hooks
share that executor, but whether a hook is ever aborted the same way mid-run was not
measured.

### 10.3 Still unmeasured

Named so they are not mistaken for settled:

- The default hook timeout's true ceiling (only that it exceeds 150 s).
- Whether interactive `default` mode, `plan` or `dontAsk` hold a message's tools until it
  ends, as `auto` does (`hook-surface.md` §28.6). Confirm-late covers it either way.
- Whether a background subagent can be woken by something other than a background task's
  end (a `Monitor` event, say) after a `SubagentStop` that listed no running task
  (`hook-surface.md` §29.6). Such a wake is still leased if its `agent_id` was confirmed
  before (§5.6g); only its builds' handling at the stop before it would be wrong.
- Whether a background subagent's `background_tasks` can list another agent's tasks. Every
  probe ran one subagent. `release` keeps only tasks of leases the stopping agent started, so
  a foreign id in the list keeps nothing.
- Whether `SubagentStart` fires for a subagent restored by session resume.
- What `PostToolUseFailure` does for a command the user **interrupts** (`is_interrupt: true`).
  `finish` releases on it, which is correct only if an interrupted command is also killed.
- Whether the `backgroundTaskId` discriminator of §19.3 holds for tools other than `Bash`.
- Whether `SubagentStop` kills the background tasks of a **foreground** agent that is later
  resumed with `SendMessage` (§26 measured only agents that were never resumed). For a
  *background* agent it does not (`hook-surface.md` §29), and §5.6g keeps those leases.
- Several `<task-notification>`s in one prompt. Every one observed arrived alone; `settle`
  reads every `<tool-use-id>` regardless.
- A background task's output-file layout anywhere but `/tmp/claude-<uid>`, and on Linux at all.
- Where an **interactive** `--resume` or `/resume` keeps task files (`hook-surface.md` §30.4; only
  a headless `--resume` was measured, and it keeps the session ID), and what removes task files
  from disk, and when. Either way a file not found is "alive", and the cost is the TTL.
- The status line's `rate_limits` on a Team/Enterprise account (documented to send none) or an
  Ultra account (documented to send `seven_day` only), and the moment a window is dropped after
  its `resets_at`. Only this machine's account was captured (`hook-surface.md` §14.3, GOV-B57);
  the export treats every window as optional either way.
  The task-file check reads "not found" as "alive", so the cost of being wrong is the TTL.
- A subagent's `meta.json` for a **nested** subagent (`spawnDepth` 2 or more), and for one
  resumed with `SendMessage` (hook-surface.md §27.4). All 370 on this machine are depth 1.
  `Working` reads "not found" as "not working", so the cost of being wrong is today's TTL.
- Whether `PermissionDenied` fires for an auto-mode classifier denial **inside a subagent**
  (`hook-surface.md` §33.7, eleven tries, not provoked: the subagent model skips the step before
  the classifier is asked, or the classifier allows it). A deny rule, `dontAsk` and a hand
  decline inside a subagent were measured for GOV-B94: each fires `PostToolBatch` from the
  subagent, carrying its `agent_id`, and nothing else; §5.6h releases on that, so this question
  no longer decides anything. Also open: a hand decline inside a **foreground** subagent (only a
  background one was measured).
- Linux: every measurement above is macOS. Re-run the probe on Linux before trusting §10 there.

**No longer on this list, measured 2026-12-11 on 2.1.345 (headless and interactive) for
GOV-B92** (`hook-surface.md` §33): **whether any hook event fires on a permission denial
itself, after the decision. One does for every refusal measured, and none of them is one the
governor registers.** With all 35 event names this version accepts registered (the list taken
from the binary's own warning for an unknown name), an **auto-mode classifier denial** fires
`PermissionDenied`, carrying the call's `tool_use_id` and the classifier's `reason`
(`[Undermining Oversight]`), 53 ms to 3.45 s after `PreToolUse`, then `PostToolBatch` with the
refusal text as that call's `tool_response`. A **permission prompt declined by hand** fires
`Interrupt` (`source: "user"`, `reason: "permission_denied"`) and nothing else: no
`PermissionDenied`, no `PostToolBatch`, no `Stop`. It carries `session_id` and `prompt_id`, not
the `tool_use_id`; **No** and **Esc** are identical. A **deny rule** fires `PostToolBatch` only.
None fires `PostToolUse` or `PostToolUseFailure`. `PermissionRequest` still fires before the
decision and carries no `tool_use_id`. Still open: all of it inside a subagent, the built-in
safety check's refusal, and "No, and tell Claude what to do differently". GOV-B94 weighs
releasing the build lease on these events in place of §5.6h's transcript read.

**No longer on this list, measured 2026-12-10 on 2.1.345 (interactive) for GOV-B90**
(`hook-surface.md` §32): a user **declining the permission prompt interactively** behaves like
the headless refusal of §25. The gate's `PreToolUse` grants the build lease, the decline raises
no `PostToolUse`, no `PostToolUseFailure` and no `Stop`, and the reaper collects the lease at
the TTL (`held=5m0.998s by=reaper:expired`). §6's permission-refused row covers both. An
**auto-mode classifier denial** does the same, measured afterwards from eight on 2.1.325 to
2.1.337 (`hook-surface.md` §32.6). Since GOV-B91 the reaper releases such a lease from the call's
transcript (§5.6h). Still open: whether "No, and tell Claude what to do differently" differs
from the decline measured. Esc does not, and an event does fire on the denial itself (GOV-B92,
below).

**No longer on this list, measured 2026-11-29 on 2.1.331 (interactive) and 2.1.332 (headless
`--resume`) for GOV-B66** (`hook-surface.md` §30): a background task's output file after
`/clear`. The hooks' `session_id`, the transcript and the scratchpad directory take the new
session ID. `tasks/` stays under the process's first session ID through any number of
`/clear`s (four measured). `/compact` and a headless `--resume` keep the session ID. The
transcript records each link in a `derived-from` record (`via` `clear`, `compact` or
`subprocess`). §5.6c's task-file check falls back to the task ID alone when the session-scoped
glob misses.

**No longer on this list, measured 2026-11-23 on 2.1.331 (probes) and 2.1.316 to 2.1.330
(transcripts) for GOV-B56** (`hook-surface.md` §29): a subagent woken by its own background task
is a **background** subagent (`run_in_background: true` on its `Agent` call). It fires
`SubagentStop` each time it ends a turn; its background tasks survive that stop; and a task's end
wakes it with a `SubagentStart` for the same `agent_id`, a new `prompt_id`, and no `PreToolUse`.
Its `SubagentStop` lists the agent itself in `background_tasks`, idle or final; a foreground
subagent's never does. 36 of 37 wakes on this machine were of this kind, all unleased before
§5.6g. None of 245 foreground subagents was ever woken. In `-p` with no held-open stdin the wake
never happens.

**No longer on this list, measured 2026-11-23 on 2.1.331 for GOV-B55** (`hook-surface.md`
§28): the `PreToolUse`/`SubagentStart` interleaving does not hold in `auto` permission mode.
Every `PreToolUse` of a multi-Agent message comes first, as its blocks stream, and every
`SubagentStart` comes after the message ends. In the default and `acceptEdits` modes they
interleave as GOV-01 measured.

**No longer on this list, measured 2026-11-23 on 2.1.310 to 2.1.330 for GOV-B50**
(`hook-surface.md` §27): `SubagentStop` fires for a subagent that ends normally however long
it ran (22 of 22 that outlived the TTL, up to 257 min). It does not fire for a subagent killed
by the machine sleeping mid-response (1 of 1). Each subagent's `meta.json` gains
`"finished": true` when it ends, never before `SubagentStop`, and also when no `SubagentStop`
fires.

**No longer on this list, measured 2026-11-20 on 2.1.327 for GOV-B41** (`hook-surface.md` §26):
§19's "a background task's completion raises no event of any kind" was true only of the events
§19 registered. A main-thread background task that exits, completed or failed, is announced by a
`<task-notification>` submitted as a prompt, so `UserPromptSubmit` fires carrying the original
`tool_use_id`. The notification is delivered at the next turn boundary, so it can be late by one
foreground tool call, never early. A subagent's background task that ends while the subagent
runs is announced to the subagent's context and fires no hook. A subagent's background tasks
are killed when it stops. A task killed by `TaskStop` is announced by nothing. `TaskCompleted`
and `TaskCreated` belong to the task-list tools and never fired for a shell task. Every ended
task's output file ends in `[exited with code N]` or `[killed]`. `Stop` and `SubagentStop` list
live tasks in `background_tasks`, and nothing here relies on that list. A notification also
arrived in an *interactive* session (this story's own background test run), though whether
`UserPromptSubmit` fired for it there was not captured.

**No longer on this list, measured 2026-11-10 on 2.1.316 and 2.1.321 for GOV-49**
(`hook-surface.md` §25): a `Bash` call that errors (`exit 7`, a failed `go build`, a missing
binary) raises `PostToolUseFailure`, carrying the same `tool_use_id` as its `PreToolUse`, the
`session_id`, `error` (`"Exit code N"` and the stderr) and `is_interrupt`. Claude Code ignores
an unknown hook event name and runs the rest. §19's "a failing command raises no event" is
still true of `PostToolUse` itself. It was never true that nothing fires.

**No longer on this list, measured 2026-12-03 on 2.1.333 for GOV-B79** (`hook-surface.md`
§20.8): how the advisory MCP server learns its session. Its parent PID's registry file
`~/.claude/sessions/<ppid>.json` names the live session, follows `/clear`, and names the parent
session for a subagent's call too. `_meta.claudecode/toolUseId` was present on every observed
`tools/call`. The server's `CLAUDE_CODE_SESSION_ID` goes stale on `/clear`, so it is not used.

**No longer on this list, measured 2026-09-16 on 2.1.273 for GOV-17** (`hook-surface.md` §21):
a skills-dir plugin's bundled `SKILL.md` **is** surfaced to the model; its frontmatter
`description` is resident in context from session start while its **body** loads only on
invocation; and the name a session sees is `<manifest name>:<skill name>`, colon-separated and
taken from `.claude-plugin/plugin.json`'s `name` rather than from the directory. §8's channel
table is the consequence.

**No longer on this list, measured 2026-09-14 on 2.1.270 for GOV-15** (`hook-surface.md` §19):
`PostToolUse` on `Bash` carries the same `tool_use_id` as its `PreToolUse`; it does **not** fire
when the command errors; it fires as a launch receipt within ~50 ms for `run_in_background`; a
command that exceeds its `timeout` is backgrounded rather than killed and its `PostToolUse`
carries `timedOutAfterMs` beside `backgroundTaskId`; and a background task's completion raises
none of the events that probe registered. GOV-B41 (above) found the ones it had not.

### 10.4 The surface is re-confirmed continuously, not re-asserted

The gate runs **only because** the PreToolUse matcher fired. Every acquire the daemon receives
is therefore a real payload the matcher caught, and the `tool_name` on it is what the harness
actually emitted — not what this repo believes it emits. GOV-30 turned that into the check:

- The gate forwards the payload's `tool_name` on the acquire (`tool`, additive, **no protocol
  bump** — an older daemon ignores it and an older gate omits it, and in both cases the
  machine keeps governing spawns while the ledger simply stays empty).
- The daemon records `(Claude Code version, tool name)` in `~/.claude/governor/surface.json`,
  off the acquire path, and only when the pair is new. On a settled machine that is one write
  per Claude Code upgrade.
- `governor doctor` passes the `spawn` check only when every Claude Code version running here
  has a recorded sighting **of a tool that starts a subagent**. Otherwise it is `unknown` —
  never `ok`, and never a failure.

**Only `Agent` and `Task` confirm; `SendMessage` does not.** The matcher covers three names but
only two of them start a subagent — `SendMessage` *resumes* one (§8.3 path 2). A rename of the
spawn tool would stop `Agent` matching while `SendMessage` kept matching, kept reaching the
gate and kept landing sightings on the new version; confirming on any sighting at all would let
the tool that still works cover for the one that broke, and print `ok` over an ungoverned
machine. The confirming set is therefore deliberately narrower than the matched set.

**Silence is the signal.** A Claude Code that renames the spawn tool does not announce it: the
matcher stops matching, the gate is never invoked, and every other check stays green because
the daemon is healthy and the matcher on disk is exactly the one this binary asks for. The
absence of a sighting on the running version is the only evidence available, so the check is
built to speak on it.

**What this must never become is a wider matcher.** Nothing in the ledger feeds
`spawnToolNames`. A matcher extended to catch every plausible name is not safer — it is
untested in a new way, and it would hide the very drift this exists to detect.

---

## 11. Prior art

None of this is novel, which is the good news.

- **GNU Make's POSIX jobserver** (1994) is this exact design — a token pipe shared across
  cooperating processes, with the same leak problem and the same fail-open answer. The
  README line is "a jobserver for Claude Code subagents".
- **Ninja `-l`** limits by load average. **Bazel `--local_cpu_resources`** budgets by core.
- **Kubernetes admission controllers** are the same shape at cluster scale.
- **TCP congestion control** is where AIMD comes from.

Read the jobserver before writing the lease table.

---

## 12. Scale posture

**Two tiers, and only the first gets built.**

| | Tier one — the local governor | Tier two — the shared broker |
|---|---|---|
| Governs | CPU, run queue, thermal, memory | tokens, spend, API rate limit |
| Scope | one machine | an account or a team |
| Deployment | one daemon per host | one service |
| Status | this document | designed here, not built |

The reason this is two tiers rather than one bigger one: **CPU does not aggregate.** Summing
utilisation across ten laptops tells you nothing about whether any one of them can take
another agent, so "multi-host CPU governance" is just N copies of tier one — which you
already get by installing the plugin N times. The resources that genuinely *are* shared
across machines are the ones a second tier governs, and they are different resources.

The gate asks every configured budget source and takes the **minimum**. In v1 the set has
one member. That is the whole integration.

### 12.1 Seam inventory

Each seam is one interface with exactly one implementation today. The cost of each is a
type signature, not a subsystem.

| Seam | v1 | Tier two | Lives in |
|---|---|---|---|
| Transport | `unix://` endpoint URL | `tcp://` + TLS | `internal/transport` |
| Identity | `principal{user, team:null}`, carried and handed to every budget source | resolved against an account | `internal/identity`, protocol field from v1 |
| Budget source | one `LocalSource` | `min(local, remote)` over a slice | `internal/budget` |
| Liveness | PID + process start time | heartbeat | `internal/lease.Liveness` |
| Signals | `Sampler`, darwin + linux impls | unchanged | `internal/signals` |
| Config | versioned schema, migration on read | new keys migrate forward | `internal/config` |

### 12.2 Deliberately not built

Durable or replicated lease state, service discovery, authentication, consensus. Each is
justified only by tier two, and each is expensive. In-memory leases plus a reaper are
*correct* for one machine: a restart loses everything and the reaper cleans up in seconds.

The rule for a future session: **a change that only makes sense for tier two goes behind an
interface with one implementation. If it needs a second implementation to compile, it is
premature.** GOV-26 exists to prove the seams hold, by pointing a real gate at a stub remote
budget source — once, as a test, not as a shipped feature.

### 12.3 What proving the seams found

GOV-26 ran the experiment: `cmd/governor/tierseam_test.go` stands up a stub broker on
`tcp://`, adds it to the daemon's source slice, and drives the whole path with a real gate.
Everything in that file is behind the `_test.go` suffix, so the compiler is what keeps it
out of the released binary rather than a reviewer's memory.

**Two of the six seams did not hold.** Both were invisible while every source answered from
memory, which is the case the rule in 12.2 is least able to protect against: an interface
with one implementation abstracts whatever that implementation happens to do.

1. **Identity was a field, not a path.** `principal` had been on the wire since v1 and
   `gate.go` said outright that nothing read it. That was true the whole way down — the
   daemon decoded `request.Principal` and never referred to it again, and `budget.Source`'s
   only method took a context and nothing else, so there was no parameter a principal could
   have travelled in. A remote source governing an account's tokens or spend cannot answer
   "how much budget" without being told "for whom", so the seam was one type signature short
   of useless. `Source.Quota` now takes the asking principal; the local source ignores it,
   because this host's CPU is not divided by who wants it. The type moved to
   `internal/identity` so a package below `cmd/governor` can name it, and `cmd/governor`
   aliases it rather than converting — one definition of the wire shape, no conversion to
   forget.

2. **"A slow source is skipped, never waited on" rested on a deadline nobody set.**
   `budget.Source`'s doc comment promised it; all four `budget.Min` call sites in the daemon
   passed `context.Background()`, which carries no deadline at all. A broker that refuses a
   connection was always survivable — `Min` skips an erroring source, and that path worked.
   A broker that *accepts and then goes quiet* would have hung the daemon forever, on the
   hot path, with no timeout anywhere between the gate's 100 ms budget and the heat death of
   the universe. `Min` now imposes `budget.MaxWait` (50 ms) as a ceiling when the caller has
   named no tighter deadline of its own. Defending inside `Min` rather than at four call
   sites means a fifth call site added later cannot reintroduce it.

   The worst instance was `pump`, which read the budget **inside** its walk over the wait
   queue while holding that queue's lock — and every fresh acquire consults the same queue
   (6.2). A silent remote would therefore have been dialled once per waiter, under the lock,
   blocking admission for the whole machine in the one path whose job is to unblock it. The
   budget is now read once per pump and outside the lock.

**The other four held.** `transport.Dialer` is `(ctx, endpoint string) -> net.Conn` and a
`tcp://` implementation drops straight in with nothing above it changing, which is the
question that seam existed to answer. The budget slice, the `Liveness` interface, `Sampler`
and the config schema all took the second source without alteration. Notably, adding the
remote source really is the one line 12.1 promises: `d.sources = append(d.sources, ...)`.

**What was NOT built, and must not be:** no config key for a remote endpoint, no `tcp://` in
the shipped `transport.Dial`, no second `Dialer` outside a test. `TestTheStubShipsInNothing`
asserts the first two directly. Tier two is not justified until the local governor has been
in daily use and the token and spend problem is actually felt.

---

## 13. Install, onboarding and upgrade

Packagability is a v1 requirement, not a release chore. A stranger must be able to install
this in one command and — more importantly — remove it in one command, because what is
being asked of them is to run a hook on every `Bash` call and every subagent spawn.

### 13.1 Principles

- **One command in, one command out, and uninstall leaves nothing.** No stray hook, no
  edited setting, no running daemon, no directory.
- **Idempotent.** Running install twice is a no-op the second time, never a duplicate hook.
- **Never blind-write the user's config.** Read, back up, merge, write atomically, and keep
  the backup so uninstall can restore byte-for-byte.
- **`doctor` diagnoses, it does not describe.** It is the first thing a confused user runs,
  and every check it fails must name the fix.
- **Defaults come from the machine.** `calibrate` measures this host and writes real numbers;
  no constant compiled in from Peter's laptop ships as anyone else's default. It runs at the
  end of `install` and can be re-run by hand — and re-running it *while actually working* is
  the documented advice, because the quantity it measures is what the machine is already
  doing. See §5.2a.

### 13.2 Command surface

| Command | Does |
|---|---|
| `install.sh` | curl-able bootstrap: detect OS/arch, fetch the matching binary and the same release's `checksums.txt`, refuse a binary whose sha256 is not the listed one, hand off to `governor install` |
| `governor install` | write the plugin (manifest, hooks, binary), merge the statusline into settings (after backup), start the daemon, then run `doctor` and exit non-zero if it fails. By default it ends on a short summary (below); with `--verbose` it prints exactly what it touched, the calibration report and doctor's full report |
| `governor uninstall` | reverse all of it, restore the settings backup, stop the daemon, remove state on `--purge` |
| `governor plugin-path` | print the installed plugin tree and exit 0, or exit non-zero with nothing on stdout when there is none. It is what the marketplace entry runs (below); it stats two files and does nothing else, because Claude Code runs it on every session start |
| `governor doctor` | daemon reachable? hooks registered? matcher matches the real tool name? **are the sessions running right now actually governed?** binary and plugin versions agree? config schema current? each failure names its fix. `--report` prints the same checks inside one block that is safe to paste into a public issue (GOV-40, below) |
| `governor calibrate` | measure cores, performance cores, RAM, this host's ambient run queue and a short load probe; write the run-queue cut threshold and B_max for *this* machine, with a provenance note |
| `governor version` | binary version, protocol version, config schema version |
| `governor limit N` / `pause` / `resume` / `boost` | the manual overrides of §9.1, each expiring on its own |

**`install` prints a summary by default, and `--verbose` prints everything (GOV-B77).** A
successful install used to print every path with created, updated or unchanged, then the
calibration report, then all twenty-odd doctor checks, and the one instruction that mattered,
restart the sessions already open, came at the end of forty lines. The default now ends on a
summary read in one look: the version installed; `Next:`, the sessions to restart, counted and
named (doctor's list from GOV-B70, or install's open-sessions line when doctor names none, never
both); `Check: governor doctor`; `Remove: governor uninstall`. What a person must see is printed
in either mode: errors on stderr, the load probe's announcement before it runs, and every doctor
finding that is a warning or a failure, with its fix line, so a failing install needs no flag to
be diagnosed. Checks that could not verify are named on one line, since on a fresh install the
spawn check always is one. **"Print exactly what it touched" is a promise of `--verbose`**, which
prints what install printed before this change; the paths themselves are the ones §13.3 lists,
and `--dry-run` always prints the full list, because the list is what it is for. `install.sh`
passes its arguments through, so the one-liner takes the flag as `| sh -s -- --verbose`.

**`install.sh` runs nothing it has not checked (GOV-B74).** It downloads `checksums.txt` from
the release the binary came from, through the same `GOVERNOR_BASE_URL`, and compares the binary's
sha256 (`sha256sum`, or `shasum -a 256` on macOS) with the listed one before it makes the file
executable, so before even its own "does it run" check. A mismatch, a missing `checksums.txt`, a
file with no line for the artefact, or a machine with neither hashing tool each stops it with one
line saying which; with no hashing tool it says what to install. The documented one-liner
fetches the script from `releases/latest/download/install.sh`, an asset of the release itself,
so the script a stranger pipes into `sh` changes only when a release does. `release.yml` writes
that release's tag into the asset's `VERSION` default, so the script, the binary and
`checksums.txt` all belong to one release and no release landing between two downloads can mix
them. The copy on `main` still works and still says `latest`; for it that race is accepted and
named in the script: it fails as a checksum mismatch, never as a wrong binary run, and a rerun
fixes it. The script itself is not in `checksums.txt`, since it is what reads that file; the
README gives a download, read, then run form beside the pipe.

**`doctor --report` is the bug report (GOV-40).** It prints one block holding everything a
maintainer needs to diagnose a refusal without a follow-up question: version and install route,
OS, architecture and core count, thermal source, the Claude Code versions of live sessions, the
budget, doctor's findings exactly as the plain command prints them, the last 30 daemon log lines
and the last 20 gated builds from `samples.jsonl` with their outcome, class, shapes and reason —
reading `samples.jsonl.1` too when the live file holds fewer, because the log rotates.
It exits with doctor's own code. The block is safe to post in public, and two layers keep it
that way (`cmd/governor/report.go`). The first is structure: a build record contributes only
named fields, never its `cwd` or any field added later. The second is a scrubber that every line
passes through. The state directory becomes `<state>`, the §13.3 install paths are kept
home-relative, every other path becomes `<path>`, uuids are cut to their first segment and
anything shaped like a credential becomes `<redacted>`. `TestTheReportIsSafeToPasteInPublic`
plants secrets, home paths and command text in every source and requires that none of them
come out and that the safe fields do. The report reads files that already exist and writes
nothing, so it adds no §13.3 row. Spawn decisions are not recorded on disk, so the report says
so and the issue template asks for the refusal text instead. Nothing is uploaded: the report
reaches a maintainer only when the user pastes it.

GOV-20 shipped `doctor`, and it reports eleven findings rather than the six checks this table
lists — `binary`, `protocol` and `config` are the three halves of "versions agree", split
because they have three different fixes and a line carrying three fixes is a line nobody acts
on; `strays` is GOV-B11's, below. Six details are worth stating because they are decisions
rather than implementation:

- **`binary` compares bytes, not just version numbers**, because on a development build the
  numbers are the same for every build ever made. GOV-B13; §13.4 has the reasoning, what the
  omission cost, and the one case the check cannot answer.
- **`build` compares the RUNNING DAEMON with the binary the hooks run**, which neither `binary`
  (two files on disk) nor `protocol` (the wire version) does. GOV-43: a daemon 40 days older
  than the install passed every other check. It fails on a different digest and on an absent
  one, since a daemon with no `build` field is older than the field. Its fix is `governor
  install`, which replaces exactly that daemon (§13.4), spelled with doctor's own absolute path
  unless bare `governor` on `PATH` is doctor itself: a bare `governor` can be the hooked copy
  or an older brew release. The same rule covers every fix line doctor prints (GOV-46). A daemon reporting `"unknown"` is
  `unknown`, not a failure.

- **A finding can be `skip`.** With the daemon down there is no protocol version to compare
  and no lease table to read, and reporting those as further *failures* would print four
  problems and four fixes for one cause. A skip is only ever reachable downstream of a check
  that already failed and already named its fix, and it does not move the exit code.
- **A finding can be `warn`,** and the summary line may not round one off. GOV-B11 added a
  fourth state for a finding that is real, worth printing, and not a defect in this
  installation. It does not move the exit code — a warning that fails the command is a
  failure wearing a different label — but a run containing one says "N checks, M passing and
  K to look at" rather than "all passing". The claim "all passing" may only be made when it
  is true, which is the whole of what GOV-B11 was filed about.
- **A finding can be `unknown`,** printed when a check could not answer its own question —
  not "looked and it is fine", not "looked and it is broken", but "could not look". GOV-30
  added it after finding the spawn check reporting `ok` on a line that said, in its own
  detail, that it had not re-checked anything; the summary underneath then said "10 checks,
  all passing". **It is not a failure** — nothing is known to be broken — and it does not
  print as one. **It does move the exit code**, to `3`, because a report that cannot be
  trusted must not script as success, and because `1` already means "broken, here are the
  fixes". Two checks reach it today: `spawn`, until the gate has been seen to catch a real
  spawn on the Claude Code version running here, and `sessions`, when the harness keeps no
  session registry this daemon can read.

  **`governor install` treats exit 3 as success** and says why. A freshly installed machine
  has not spawned anything yet, so `spawn` is legitimately unconfirmed at the moment install
  finishes; failing there would put a red line in front of every first run, which is how a red
  line comes to mean nothing.

  **Nor does a session that was open before the gate existed fail an install** (GOV-B70).
  Most people install with Claude Code open, and every such session is ungoverned and stays
  so until restarted — but it could not have loaded hooks that did not exist yet, so it is
  not a fault in the install. Measured 2026-12-02 in a scratch HOME with one session open:
  install printed `FAIL sessions`, "this machine is not governing anything yet", and exited
  1, and so did `install.sh`, which execs it. Install's own report now shows that finding as
  a **warning** naming each such session, ends with "The install is complete" and the one
  instruction (restart them), and exits 0 when that was the only failure. It applies only
  when every ungoverned session is one that started before the hooks history's unseeded
  first entry; a session whose SessionStart should have arrived and did not still FAILs,
  install included, and so does any other failing check. **`governor doctor` run on its own
  is unchanged**: it still FAILs and exits 1 while any such session runs, because that is
  GOV-29's whole finding.
- **It reads every file that can hold one.** `~/.claude/settings.json`,
  `~/.claude/skills/claude-governor/hooks/hooks.json` — where GOV-21's installer actually
  writes them — and `~/.claude/plugins/claude-governor/hooks/hooks.json`, the directory 13.3
  named before that story measured it to be inert. The third is still read because a machine
  installed by an earlier build has hooks sitting in it, and a diagnostic that could not see
  them would report "not registered" for a file it is looking straight at, which is worse than
  the original mistake. It expands `${CLAUDE_PLUGIN_ROOT}` for the same reason — §4.1
  registers the hooks through that variable, and stat'ing the command verbatim would report
  "not an executable file" for every correctly installed plugin there is.
- **A matcher of exactly `Task` fails.** It fires on 2.1.263 by way of the alias in §10.1,
  which is precisely why: that section says registering only `Task` "would have worked by
  luck", and a diagnostic that passes something for working by luck will pass it on the
  version where the luck runs out. The matcher must cover `Agent`, `Task` and `SendMessage`.

GOV-29 added the two findings that make the rest of them mean anything, because every check
above reads a file, a socket or a version and **all of them pass on a machine where not one
spawn is being governed**. That is not hypothetical: on 2026-09-09 this machine ran six
sessions, four of them ungoverned for twenty-nine hours, and doctor reported 8 of 8.

- **`sessions` compares what is running against what has registered.** Hooks bind at session
  start (hook-surface.md §17), so a session already open at install time never loads the gate
  and never will. The live set comes from the harness's own registry and is joined to the
  daemon's session table on `session_id`. It FAILS naming each session by its directory,
  because the fix is a person restarting a particular window and a bare uuid is not something
  anyone can act on.
  - It must not blame a **daemon restart**. The session table is in memory and `install`
    restarts the daemon, so straight after any upgrade every live session is missing from it,
    including governed ones. A session that started before this daemon did is treated as
    having registered with a previous one, which is the ordinary state and not a fault. The
    check has three inputs for this reason — the registered set, the daemon's start time, and
    the hook file's mtime — and only the last of those is decisive on its own.
  - It must not blame an **upgrade that rewrote the hooks** (GOV-B52). The hook file's mtime
    is its *last* write, not the first install, so after every upgrade that changes
    `hooks.json` every older session predates it — including ones whose gate has run for
    days. Measured 2026-11-23: after the 0.1.8 upgrade doctor FAILed earbrief as "started
    before the hooks were installed"; it started 2026-11-15 16:38 UTC under the 0.1.6 hooks
    (written 03:11 UTC that day), had build release lines in `daemon.log` on 11-21, and lacked
    only the `UserPromptSubmit settle` hook that 0.1.7 added at 06:11 UTC on 11-22. The
    evidence that tells these apart is **`hooks-history.json`** in the state directory, which
    `install` — the only writer of `hooks.json` — keeps: one entry per write of the gate's
    hooks file, with its mtime and the hooks it held from then on. The daemon reports it in
    status as `hook_history` (additive, no protocol bump), and `classifyGovernance` reads a
    session that started before the latest write by the history's **first** entry:
    - before an **unseeded** first entry — written by an install that found no gate
      anywhere — no gate existed when it started: **ungoverned**, FAIL, restart it;
    - before a **seeded** first entry: unknown. An install over hooks this history never saw
      written (an upgrade from a build before GOV-B52, or a gate in `settings.json` or the
      pre-rename tree) records what it finds, marked seeded, because the gate has existed *at
      least* since then and the history cannot say what came before;
    - at or after the first entry: it loaded the set in force at its start. **Governed on
      older hooks**: a WARN, not a FAIL, naming what it lacks (the newest entry's hooks less
      that set) and saying a restart picks it up. `governor status` and install's closing
      notice use the same rule and the same words.

    No history, or one that cannot be parsed, is unknown — never ungoverned. The mtime is
    *not* held still across a rewrite instead: a session that predates a hooks change really
    is missing the new hook (GOV-B41's backgrounded builds in such sessions end only by the
    reaper), and it should be told so, just not that it is ungoverned.
  - Where the registry cannot be read it reports **"not verified"**, as a pass that states its
    own limit rather than a skip. A skip in this command means "downstream of a check that
    already failed and already named its fix", and nothing has failed here. The wording leads
    with "not verified" because this is the one line where `ok` would otherwise be read as
    "checked and fine", which is the exact misreading being removed.
- **`spawn` dates the tool names against the version actually running.** `matcher` reads the
  matcher off disk and tests it against `spawnToolNames`, which catches a hand-edited or stale
  matcher — but `install` writes that matcher *from* the same list, so on a stock install the
  two agree by construction and a rename in Claude Code would leave both agreeing while
  nothing was governed. This finding cannot detect a rename either, and does not claim to. It
  states the version the names were last measured on, so that "the matcher is correct" becomes
  "the matcher was correct as of 2.1.267" — a claim that expires. It is deliberately **not** a
  failure when a newer Claude Code is running: that is routine, is not fixable by anyone who
  is not maintaining this program, and a red line after every upgrade teaches people that a
  red line means nothing.

Neither finding writes anything. `~/.claude/sessions/` is read-only to the governor and adds
no row to §13.3. The hooks history they read is written by `install` and has its rows there.

GOV-B11 added `strays`, which is the only finding that reports on the **machine** rather than
on this installation, and the first that could be a `warn`.

GOV-B26 added `tracelog`. It names every file of the trace log with its size on every run,
and **warns** when one is over twice the bound (32 MiB). No bounded binary can write such a
file, so a bounded log never trips the warning, and a log from before the bound always does.
The fix names the file and says it is the user's to keep, compress or delete, and that
`--purge` removes it. It is a check rather than only a sentence in the guide because the guide
is read once and doctor is read whenever someone asks if the machine is healthy. The old log
was the largest thing the governor put on a machine, and it was found only by listing the
state directory after an uninstall. It writes nothing and adds no row to §13.3.

- **`strays` names every long-lived governor daemon that is not this one**, with its pid,
  path, age and the socket it holds. It exists because four governor-shaped processes — two
  daemons on scratch sockets, aged three days each, and two abandoned `go run` binaries aged
  twenty and twenty-eight days — were found running on the dev machine while doctor reported
  ten checks all passing, with the daemon check showing nothing in use and nothing waiting.
  Each held a socket of its own, so nothing was double-leased and no existing check could have
  seen them. Harmless and invisible, and
  the invisibility is the half worth fixing: the blind spot that hid four idle daemons would
  equally hide one that was busy, and a stray daemon's CPU is invisible to the Phase 0
  sampler too, because it is not a descendant of any `claude` process.
- **It is scoped on two axes, and widening either is a mistake.** The process must have a
  `daemon` argv — which is what structurally excludes the Phase 0 sampler (`governor trace
  sample`), rather than a special case that can go stale — and must be older than
  `strayMinimumAge` (ten minutes). Matching "any process named governor" would fire on a
  developer's own `go run ./cmd/governor` during ordinary work on this repo, and a check that
  fires during normal work is a check that gets silenced.
- **The socket comes from `lsof`,** bounded like every other subprocess doctor runs. gopsutil
  cannot supply it on darwin: `OpenFiles` and `Environ` both return "not implemented yet" and
  `Connections` returns nothing for a process holding a unix socket. The path comes from
  `argv[0]` resolved against the process's working directory, **not** from `Exe()`, which
  fails outright for a process whose binary has been deleted — the state both scratch daemons
  on the dev machine were in, and exactly the case worth reporting.
- It writes nothing, and adds no row to §13.3.

GOV-B42 added `trace`, for Phase 0 instrumentation that has outlived the build it came from.
On 2026-11-20 this machine's `settings.json` still registered the five trace hooks a
September install had written, all naming that September binary at
`~/.local/share/claude-governor/bin/governor`, while the governor's own hooks ran the 0.1.6
plugin copy. The sampler the old `trace ensure` kept restarting predated GOV-B26's log
rotation, so once the 0.1.6 gate rotated `samples.jsonl`, it went on writing to the replaced
inode: 1.17 GB nothing could read, and the 1 Hz samples that would have explained three nights
of load averages of 40 to 70. Doctor passed 18 of 18 throughout. Fixing the sampler could not
reach that machine, because its hooks named a different binary.

- **What it compares.** Every trace hook in `settings.json` (read, never written), and every
  running `governor trace sample` that holds a log in this install's state directory, against
  the binary the governor hooks run. "Same build" means the same file or byte-identical
  contents, not the same `version` output, because every development build reports
  `0.0.0-dev` and two of those are exactly the case that went unseen. A Homebrew `governor`
  beside the plugin's copy of it is the same build and passes.
- **What it reads on each sampler** is the descriptor, not the name. A descriptor reports its
  file's *current* name, so a rotated-away log shows as `samples.jsonl.1` and an unlinked one
  keeps its last name with a link count of 0 (measured with `lsof +L` on darwin, 2026-11-21).
  The check takes every `samples.jsonl*` descriptor in the live log's directory and fails it
  if its link count is 0 or its inode is not the live path's. Linux reads `/proc/<pid>/fd`;
  darwin runs `lsof` on the user's own process, as `strays` does, without sudo.
- **A dead descriptor is a `FAIL`; a different build is a `warn`.** A sampler writing to a file
  no longer on disk is losing data and growing an invisible file now. A trace hook or sampler
  from another build is the condition that produces that at the next rotation. That is worth
  acting on, but nothing is broken yet, and it must not fail `governor install`'s own
  verification.
- **Samplers are scoped to this state directory.** A sampler writing another
  `GOVERNOR_STATE_DIR`'s log is another install's business, and comparing its inode with this
  install's live log would call a healthy file "replaced". The first draft did exactly that and
  the install tests caught it: their doctor runs as a subprocess against a temporary state
  directory, on a machine whose real sampler writes `~/.claude/governor`.

**The way out is `trace install` from the current binary, or `trace uninstall`, and nothing
does it unprompted.** Since GOV-B42, `trace install` *re-points*: it removes any trace hook
that names another binary, then adds what is missing, through the same backup-first, atomic,
surgical write as before. Before that it added an entry only when its exact command was
missing, so running it from a new binary put five hooks **beside** the five stale ones. Both
sets then fired, which made "re-install" a trap rather than a fix. The sampler the old build
started still holds `sampler.lock`, so the next `trace ensure` defers to it rather than
starting the new one, and the fix line therefore ends with the PID to stop.

Neither `install` nor an upgrade touches trace hooks on its own, and that is decided rather than
left out:

- `governor install` promises that the only key it touches in `settings.json` is `statusLine`
  (§13.3, and the README says so to every user). Trace hooks are a separate family with their
  own installer and uninstaller, and reaching into them from `install` would break that promise
  to fix a state only Phase 0 users can be in.
- Trace is opt-in measurement. Re-pointing it changes which binary observes every session, and
  removing it stops a data collection the person chose to run. Either is that person's call,
  and doctor's job is to put it in front of them with the command to type, not to make it.

It writes nothing, and adds no row to §13.3.

"Stranded" is also a precise thing rather than a feeling. The reaper collects a lease three
ways — its TTL expires, its session's process is gone, or `Liveness` says its owner is gone —
and the last two need an owning PID, bound at `session start` and at `confirm`. A lease held
under a session with **no** PID has neither available to it and holds its slot for a full
TTL, half an hour for a confirmed one. That is what a full budget on an idle machine actually
looks like, and the status line reports it as `4/4 slots` either way.

### 13.2a The marketplace route, and why the plugin is `build-governor`

Measured in [hook-surface.md](hook-surface.md) §23 and §31; this is what follows from it.

**The plugin is the whole install (GOV-B71).** The marketplace entry in
`.claude-plugin/marketplace.json` is a relative path, `./plugin`, so `claude plugin marketplace
add peter3605/claude-governor` then `claude plugin install build-governor@claude-governor` copies
the committed `plugin/` tree from git. Nothing is run beforehand and nothing waits for a person
to accept a command in a terminal: a copy source installs from inside a session (§31.3). That
tree carries no binary, since `bin/governor` is a build artefact in no repository (§23.2). It
carries a shim at `plugin/bin/governor` instead:

- **On SessionStart** the shim makes sure `${CLAUDE_PLUGIN_DATA}/bin/governor` is the release
  binary for the version in the tree's `plugin.json`, which is the newest CHANGELOG entry (a test
  holds the two together). When it is missing or older, a detached child downloads
  `governor-<os>-<arch>` and that release's `checksums.txt` from GitHub, checks the digest,
  renames the file into place and runs `calibrate --no-probe`. The hook itself returns at once
  and tells the person, through `systemMessage`, that this session is not governed and the
  next one will be, or why the last download failed. The child survives the hook and the
  session (§31.2), so the download sits outside every hook budget.
- **Every other hook, and the MCP server, run the downloaded binary directly**, through a guard
  written into the command string: `B="${CLAUDE_PLUGIN_DATA}/bin/governor"; [ -x "$B" ] || exit
  0; exec "$B" gate`. Claude Code already runs every hook as `/bin/sh -c` (§31.1), so the guard
  starts no process and `exec` replaces the shell with the Go binary. The gate's hot path is
  Go and only Go, as it is on the install route. With no binary, or a partial one, every hook
  exits 0 with nothing on stdout or stderr: ungoverned, never stalled, and no hook error shown
  on every spawn. `TestGateFailsOpen` runs both shapes from the committed `hooks.json`.
- **The slash command needs no second copy.** `commands/governor.md` runs
  `${CLAUDE_PLUGIN_ROOT}/bin/governor`, which is the binary in the installed tree and the shim
  in the git copy. The shim passes anything but `session start` to the binary.
- **Upgrade** is a new `plugin.json` version. Claude Code updates the copy, the next SessionStart
  downloads the new binary and renames it over the old one, and a daemon running from a file in
  the data directory exits when that file is replaced (`binarywatch.go`). The next spawn's gate
  starts the new build (§13.4's versioned protocol covers the overlap: ungoverned, never stalled).

**What the route gives up.** There is no status line, because a plugin's own `settings.json`
cannot set `statusLine` (§31.4, measured) and this route writes nothing into the user's
`settings.json`. The README gives the one entry to add by hand. `doctor`, `calibrate` and the
rest are run as `~/.claude/plugins/data/build-governor-claude-governor/bin/governor <cmd>`, since
nothing is put on `PATH`. The slash command covers status and the overrides.

**The install route is unchanged, and the two coexist.** `install.sh` or Homebrew, then
`governor install`, still writes `~/.claude/skills/build-governor/` with the binary in it and
merges the status line. When that tree is present, the shim does not download anything: it links
`${CLAUDE_PLUGIN_DATA}/bin/governor` to the installed binary, so the hooks, the daemon and the
status line run one binary that `governor install` keeps current. The marketplace copy takes
precedence over the skills-dir tree (§23.1), so its hooks are the ones that run and the tree's
are listed "Not loaded". `doctor` reads the copy's `hooks.json` in place of the tree's and counts
the gate once. A machine that accepted the old command source keeps running `governor
plugin-path` until its marketplace updates, which is why that subcommand stays.

**Both registrations cannot double-load, and that rests on one name.** Claude Code loads one
plugin per manifest name: the marketplace copy takes precedence and the skills-dir copy is
listed "Not loaded". Our own copy runs the installed binary through the shim's link, so the
shadowed row is cosmetic. A copy from any OTHER marketplace would take the hooks away from the
tree with a binary nobody manages, so `doctor` fails the hooks check on any
`build-governor@<marketplace>` that is neither our git copy nor a link to the installed tree, and
names the `claude plugin uninstall` that removes it.

**The rename.** Claude Code reserves the `claude-` prefix for plugin names (§23.5), so the plugin
is `build-governor`. The repository, the binary, the project and the marketplace keep their
names. Because precedence is keyed on the name, a machine still carrying
`~/.claude/skills/claude-governor/` would load both plugins — §23.6 saw it happen — so install
removes that tree, uninstall removes it, and `doctor` fails while the gate is registered in more
than one file. The old tree is removed only when it is provably ours: its manifest says
`claude-governor` and it holds a governor binary.

**The marketplace registration is not ours to remove.** It lives in Claude Code's own files
(`installed_plugins.json`, `settings.json`'s `enabledPlugins` and `extraKnownMarketplaces`, the
plugin cache). `governor uninstall` names it and the command that removes it rather than
editing those files, and the byte-identical uninstall guarantee is stated for the `install.sh`
route. Left behind, the registration is not inert any more: the git copy's shim downloads its
own binary at the next session start and governs from it. `governor uninstall` says so.

### 13.3 What touches the user's machine

Uninstall is only verifiable if this list is exhaustive, so it is normative.

| Path | Written by | Removed by |
|---|---|---|
| `~/.claude/skills/build-governor/.claude-plugin/plugin.json` | install | uninstall |
| `~/.claude/skills/build-governor/hooks/hooks.json` (the eleven hooks, GOV-B94 adding `PermissionDenied`, `PostToolBatch` and `Interrupt`) | install | uninstall |
| `~/.claude/skills/build-governor/.mcp.json` (the advisory server, section 8) | install | uninstall |
| `~/.claude/skills/build-governor/commands/governor.md` (the slash command, section 9.1) | install | uninstall |
| `~/.claude/skills/build-governor/skills/heavy-build/SKILL.md` (the advice's detail, section 8) | install | uninstall |
| `~/.claude/skills/build-governor/bin/governor` | install, copied from the running binary | uninstall |
| `~/.claude/skills/` | install, only if absent | uninstall, only if it empties |
| `~/.claude/settings.json` (`statusLine` key only) | install, merged: a status line of the user's is **wrapped**, not replaced (GOV-B69, below); `--no-statusline` leaves the key untouched | uninstall, previous value restored from backup |
| `~/.claude/settings.json.governor-backup-<ts>` | install, only when a settings file existed | uninstall, unless `--keep-backup` |
| `~/.local/bin/governor` | install, **only if `~/.local/bin` already exists**, nothing else is at that name, **and no other `governor` is on `PATH`** (GOV-45); a link of ours found while another one is on `PATH` is removed by install | uninstall, only if it still links to our binary |
| `~/.claude/governor/sock` | daemon | uninstall |
| `~/.claude/governor/daemon.pid` | daemon | uninstall |
| `~/.claude/governor/daemon.log` | install, when it starts the daemon | uninstall |
| `~/.claude/governor/daemon.log.1` | daemon, rotating the file above at 4 MiB (GOV-B29) | uninstall |
| `~/.claude/governor/statusline.json` | `statusline`, when the directory already exists | uninstall |
| `~/.claude/governor/statusline.json.*` | `statusline`, staging the file above before the rename | uninstall, **by pattern** — see below |
| `~/.claude/governor/rate_limits.json` | `statusline`, after the line is printed, when the payload carried `rate_limits` and the directory already exists (GOV-B57) | uninstall |
| `~/.claude/governor/rate_limits.json.*` | `statusline`, staging the file above before the rename | uninstall, **by pattern** |
| `~/.claude/governor/statusline-wrapped.json` | `statusline --wrap`, after the line is printed, when the directory already exists: each session's last output from the user's own status line, at most 32 sessions (GOV-B69) | uninstall |
| `~/.claude/governor/statusline-wrapped.json.*` | `statusline --wrap`, staging the file above before the rename | uninstall, **by pattern** |
| `~/.claude/governor/upgrade-source.json` | install, only when it runs from a Homebrew keg: brew's `opt/governor/bin/governor` and the install flags to repeat (GOV-B72, §13.4). Any other install removes it | uninstall |
| `~/.claude/governor/upgrade-source.json.*` | install, staging the file above before the rename | uninstall, **by pattern** |
| `~/.claude/governor/daemon.start` | the gate, when it lazily starts a daemon and the directory already exists | uninstall |
| `~/.claude/governor/onboarded` | `session start`, only in the fallback below, and only when the directory already exists | uninstall |
| `~/.claude/governor/surface.json` | daemon, when it first sees a spawn tool name it has not recorded for that Claude Code version (GOV-30) | uninstall |
| `~/.claude/governor/surface.json.tmp` | daemon, staging the file above before the rename | uninstall |
| `~/.claude/governor/hooks-history.json` | install, when it writes the gate's hooks file or first finds one it has no history for (GOV-B52, §13.2 `sessions`) | uninstall |
| `~/.claude/governor/hooks-history.json.tmp` | install, staging the file above before the rename (a fixed name, for `surface.json.tmp`'s reason) | uninstall |
| `~/.claude/governor/config.json` | `calibrate` (and `install`, which runs it), always — whatever `${CLAUDE_PLUGIN_DATA}` says (GOV-44, §13.3a); the daemon, when it writes a learned run-queue cut (GOV-B73, §5.2a) | uninstall |
| `~/.claude/governor/baseline.json` | daemon, on the hour: the run-queue learner's window, hourly histograms of eligible samples (GOV-B73, §5.2a) | uninstall |
| `~/.claude/governor/baseline.json.tmp` | daemon, staging the file above before the rename (a fixed name, for `surface.json.tmp`'s reason) | uninstall |
| `~/.claude/governor/samples.jsonl` | the gate, one `build` record per gated command (§8); `trace agent` and `trace sample` too while Phase 0 is installed | uninstall `--purge` only — plain uninstall keeps it and names it with its size, see below |
| `~/.claude/governor/samples.jsonl.1` | rotation of the file above at 16 MiB (GOV-B26) | uninstall `--purge` only |
| `~/.claude/governor/samples.pre-bound-<ts>.jsonl` | rotation, setting aside a log written before the bound existed (GOV-B26) | uninstall `--purge` only |
| `~/.claude/governor/samples.week-<ts>.jsonl.gz` | `trace sample` only, never a stock install: the sampler's last seven days, at most 128 MiB together (GOV-B95) | `trace sample`, at seven days or past the cap; uninstall `--purge` |
| `~/.claude/governor/samples.week-<ts>.jsonl` | `trace sample`: the same file until it is compressed, normally under a second | `trace sample`, once compressed; uninstall `--purge` |
| `~/.claude/governor/samples.week.link` | `trace sample`, staging the row above (a fixed name, for `surface.json.tmp`'s reason) | `trace sample`; uninstall `--purge` |
| `~/.claude/governor/samples.week.tmp` | `trace sample`, staging the compressed file (a fixed name, for the same reason) | `trace sample`; uninstall `--purge` |
| `~/.claude/governor/` | daemon (`transport.Listen`) | uninstall, only once it is empty; `--purge` regardless |
| `~/.claude/plugins/data/build-governor-skills-dir/` (`${CLAUDE_PLUGIN_DATA}`: the onboarding marker) | Claude Code creates it; the governor writes `onboarded`. Builds before GOV-44 could resolve `config.json` here, though no writer of it ran in a plugin context | uninstall `--purge` only |
| `~/.claude/plugins/data/build-governor-claude-governor/` (`${CLAUDE_PLUGIN_DATA}` when the plugin loaded through the marketplace entry) | Claude Code creates it; the governor writes `onboarded`; on the plugin-only route the shim writes the five rows below | `claude plugin uninstall` (unless `--keep-data`); uninstall `--purge` |
| `…/build-governor-claude-governor/bin/governor` (plugin-only route, §13.2a) | the shim, on SessionStart: the release binary for the plugin's version, verified against that release's `checksums.txt` and renamed into place. A **symlink** to `~/.claude/skills/build-governor/bin/governor` instead when that exists | `claude plugin uninstall`; the shim replaces it on an upgrade and removes a dangling link |
| `…/build-governor-claude-governor/bin/VERSION` | the shim: the version it downloaded, or `linked <path>` | as above |
| `…/build-governor-claude-governor/bin/.governor.<pid>`, `.checksums.<pid>`, `.link.<pid>` | the shim, staging the two rows above | the shim, on every ending of a download; `claude plugin uninstall` |
| `…/build-governor-claude-governor/fetch.lock/` | the shim, while one download runs | the download, on every ending; a lock older than ten minutes is taken over |
| `…/build-governor-claude-governor/fetch.err` | the shim: why the last download failed, shown at the next session start and by `doctor` | the next download that succeeds; `claude plugin uninstall` |
| `~/.claude/plugins/cache/claude-governor/build-governor/<version>/` (the git copy of `plugin/`, plugin-only route) | Claude Code, `claude plugin install` | Claude Code, `claude plugin uninstall` (it leaves the directory with an `.orphaned_at` marker; that is Claude Code's cache) |
| `~/.claude/plugins/data/claude-governor-skills-dir/` (`${CLAUDE_PLUGIN_DATA}` under the plugin's name before the rename) | an install from before GOV-19 | uninstall `--purge` only |
| `~/.claude/skills/claude-governor/` (the whole tree an install from before the rename wrote) | an install from before GOV-19 | **install**, and uninstall — only when its manifest is named `claude-governor` and it holds a governor binary |

**The skill's row was removed on 2026-09-23 and restored on 2026-10-24, and both halves are
worth keeping.** It was removed because nothing wrote it — left over from planning GOV-17's
clause 1 — and a phantom row makes this table unusable as the oracle a clean-machine uninstall
proof (GOV-35) checks against, exactly as an omission does. It came back in the same change
that made install write the file, which is this document's standing rule for every path.
`TestSectionThirteenThreeNamesTheSkill` now holds the row to the installer, and
`scripts/clean-install-in-container.sh` asserts it against a real install.

**The plugin-only route (GOV-B71) is removed by Claude Code, not by `governor uninstall`.**
`claude plugin uninstall build-governor@claude-governor` deletes the copy and
`${CLAUDE_PLUGIN_DATA}`, binary included (hook-surface.md §31.5). The daemon a gate started from
that binary notices within ten seconds that its executable is gone and exits, removing `sock`
and `daemon.pid` on the way (`binarywatch.go`, measured: 9 s). What is left is the state
directory `~/.claude/governor/`: `config.json`, `daemon.log` and `daemon.start` at least, and the
trace log if a build was gated. The README names the one command that removes it:
`rm -rf ~/.claude/governor`. Nothing on this route touches `~/.claude/settings.json`.

Four rows carry a condition, and each condition is the difference between "removes everything
it added" and "removes things it did not":

- **`~/.local/bin/governor` is a convenience, never a requirement.** install does not create
  `~/.local/bin`; conjuring a standard PATH directory into someone's home would leave uninstall
  deciding whether to remove it. When it is absent, install says so and names the full path,
  which works. Something else already at that name is left strictly alone in both directions —
  far more likely another tool than a stale link of ours, and the cost of guessing wrong is
  deleting a binary somebody depends on.
- **The link is never written over a `governor` that is already on `PATH`** (GOV-45, the
  decision rule in `installLink`). The link exists for the `install.sh` route, whose binary runs
  from a temp directory that is gone a moment later. On the brew route `governor` is already on
  `PATH`, and a link in `~/.local/bin` (earlier on `PATH` than `/opt/homebrew/bin` on most
  machines) only shadows it, so that after `brew upgrade` the bare `governor install` runs the
  OLD hooked copy and upgrades nothing (§13.4, measured on v0.1.2). The rule, in order:
  1. `~/.local/bin` absent: **skip**, and name the full path instead.
  2. Another executable `governor` anywhere on `PATH` (an absolute entry, not our link, not
     the hooked binary by file identity): **skip**. If the name holds exactly our link (a
     symlink to the hooked binary, the one uninstall would remove), **remove** it: an install
     from before this rule wrote it, and it is what does the shadowing. Anything else at the
     name is left alone, as above.
  3. Otherwise **write** it, or leave it if it is already ours.

  The link is skipped rather than **retargeted** at the brew binary on purpose. Retargeting
  keeps `~/.local/bin` ahead of brew on `PATH` for no gain, and makes the PATH copy and the
  hooked copy two different files by design, which doctor's `binary` check would then have to
  explain on every machine rather than just after an upgrade. Uninstall is unaffected: it
  removes the name only when it links to the hooked binary, so a link install did not write
  is never touched, and a machine whose old link install retired comes back exactly as it was
  before the first install. `TestABrewInstallRetiresTheLinkThatShadowedIt` holds that.
- **`~/.claude/skills/` and `~/.claude/governor/` are removed only if empty.** `os.Remove`
  refuses a non-empty directory, which is exactly the test: a machine with other skills-dir
  plugins, or with `samples.jsonl` still in it, keeps the directory and loses only our files.
- **`surface.json.tmp` has a FIXED name, not a random one.** It is written by a goroutine
  nothing waits for, so a `SIGTERM` between staging and rename can leave it behind — and
  uninstall removes files it can name. A `CreateTemp`-style random suffix would be exactly the
  residue that keeps `~/.claude/governor/` from emptying, which is the one difference between
  "removes everything it added" and "removes most of it". Safe only because the ledger
  serialises its writers; see `surfaceLedger.writeMu`.
- **`statusline.json.*` IS that residue, and it happened.** The bullet above describes the
  hazard in the abstract; the statusline walked into it. `writeCache` staged through
  `os.CreateTemp`, and because the statusline enforces its budget by *abandoning* its worker
  goroutine, a process could exit between `CreateTemp` and `Rename` — at which point the
  `defer os.Remove` in that goroutine never runs. One machine accumulated **133** of them over
  six days, and `~/.claude/governor/` could not empty for as long as they sat there. GOV-33
  fixed the cause by moving the write off the abandonable path (§9), and added `stateGlobs`
  so uninstall sweeps by pattern as well as by name. **Both halves ship, deliberately.**
  Uninstall is the promise that makes running a hook on every `Bash` call and every subagent
  spawn a reasonable ask,
  and it must not rest on every writer having been correct for the life of the install — a
  machine that accrued residue under the old binary still has to come clean under the new one.
  A new random-suffixed path therefore goes in `stateGlobs` and in this table, not in
  `stateFiles`. **It happened once more after GOV-33**: one 0-byte stray on 2026-11-22. That
  time the cause was Claude Code `SIGTERM`ing the status line process mid-write, not an
  abandoned goroutine. GOV-B58 guards the write against the signal, and a later run sweeps
  anything older than a minute (below, under `statusline.json`).
- **The trace log survives a plain uninstall, and uninstall says so by name and size.** GOV-B26
  re-decided this once Phase 0 closed (2026-09-12) and kept it. The old reason was that the
  file was the Phase 0 measurement. The reason now is that it is the user's only record of
  what the gate decided for every gated build, and on a machine that ran Phase 0 it is still
  the measurement the setpoint came from. Neither can be rebuilt. Keeping it used to be an
  unbounded cost and now costs at most about 32 MiB. Deleting a user's history belongs to
  `--purge`, the command that says it deletes. Plain uninstall prints `Trace log kept:` with
  each file and its size, and the state directory stays until the user removes the log.
- **GOV-43's build check adds no row.** The daemon digests its own executable in memory and
  reports it in `status`. `doctor` digests the hooked binary and records nothing. The status
  line keeps its own digest in a field of `statusline.json`, a file already in the table.
- **GOV-B13's staleness check adds no row.** `doctor` now digests
  `~/.claude/skills/build-governor/bin/governor` and the binary running the check, and
  writes neither — no cache, no stamp, no recorded digest. The row above is unchanged and
  uninstall has nothing further to remove. It is stated rather than left silent because this
  table is what makes uninstall verifiable: "a check was added and this list did not change"
  is a fact a reader has to be able to confirm without re-reading the check.
- **An existing status line is kept, under ours (GOV-B69).** There is only one `statusLine`
  key, so before GOV-B69 install *replaced* whatever was there and the user lost their own line
  for as long as the governor was installed. Install now rewrites theirs as
  `<binary> statusline [--wrap-every N] --wrap '<their command>'`. That runs their command
  through `/bin/sh -c`, as Claude Code does (hook-surface.md §14.5), with the same stdin, and
  prints its output above the governor's line. Their other keys (`padding` and the like) are
  kept. `refreshInterval` becomes ours, and theirs is carried as `--wrap-every`.
  - **Their command is not run on every governor refresh.** Its output is cached per session in
    `statusline-wrapped.json`, and it runs again only when the payload changes, ignoring
    `cost.total_duration_ms`, the one field an idle refresh moves (§14.5), or once their own
    `refreshInterval` has passed. So it runs about as often as it did before install.
  - **It cannot cost the governor's line.** It gets 1 s, half our refresh interval and under
    Claude Code's abort at the next refresh (§14.4), in its own process group, which is killed
    on a timeout or when Claude Code stops us. A command that fails or prints something that is
    not a status line (not UTF-8, a NUL, more than 16 KiB) shows nothing. One that times out
    shows its last cached output. Either way the governor's line is printed.
  - **What is not wrapped.** A status line in the exec form (`args`), or with a `shell` other
    than bash, is not a string `/bin/sh -c` can run as Claude Code would. Install replaces it as
    before and says so.
  - **An upgrade re-wraps.** On a machine where an older install replaced the user's line, theirs
    is found in the newest backup whose `statusLine` is not ours, and is wrapped back in.
  - **A wrapped script that calls `governor statusline` itself shows one governor line.** That
    is the `--no-statusline` recipe below, and an upgrade re-wraps such a script like any other.
    Install sees only the script's path, so the wrapper runs their command with
    `GOVERNOR_STATUSLINE_WRAPPED=1` set, and a `governor statusline` that finds it prints nothing.
  - **`--no-statusline`** leaves the key exactly as it is. `governor statusline` prints only the
    governor's line, so a user can call it from their own script, passing on the stdin it got.
- **The `statusLine` value is restored, not deleted.** Uninstall's job is to undo a wrap or a
  replacement. The previous value comes from the newest backup whose `statusLine` is not the
  governor's, since an upgrade that rewrote only our own entry also leaves a backup, and
  restoring that one would put back a line pointing at a deleted binary. A backup with no
  `statusLine` means there was none, and the key goes. With no backup left at all, a wrapped
  entry gives back the user's command from its own text. When install found no settings file at all
  it writes no backup — and uninstall then removes the file it created rather than leaving an
  empty `{}` behind.

`governor uninstall` removes our `statusLine` **surgically** rather than restoring the backup
wholesale, for the same reason `trace uninstall` does: a wholesale restore would destroy
anything the user added to `settings.json` since install. It then compares the result against
the backup and, when nothing else changed, writes the backup's original bytes — so the
ordinary case is byte-identical, formatting and key order included, not merely equivalent.
There is a test that asserts this over a recursive digest of the whole home directory rather
than over this table, because this table being exhaustive is the thing under test.

`config.json` lives in the state directory, beside the socket, and nowhere else. Until GOV-44 it
followed `${CLAUDE_PLUGIN_DATA}` when that was set, which meant a terminal (where `calibrate`
runs) and a hook-started daemon resolved two different files; §13.3a records that and the rule
that replaced it. One directory holds all of the governor's state, and a second home for the
config was a path uninstall could silently stop covering — and, as it turned out, a path the
writer and the reader did not agree on.

**So a plain uninstall removes `config.json`**, and the next install recalibrates — which install
does on every run anyway, so nothing a person did is lost.

GOV-25 is why the state-directory row exists. Before it, `install` wrote no config at all, so the state-
directory path was reachable only by running `calibrate` by hand and its absence from
`stateFiles` cost nothing. The moment install started calibrating, an uninstall left
`config.json` behind and `~/.claude/governor/` could never empty — and every existing test
stayed green, because `TestUninstallLeavesTheMachineByteIdentical` digests the home directory
and that fixture keeps the state directory outside it. `TestUninstallEmptiesTheStateDirectory`
is the one that now covers it, asserted against a listing rather than against `stateFiles`, so
a file missing from both cannot pass.

`onboarded` is the record that the first-run notice has been shown (GOV-22). It is the one file
that still follows `${CLAUDE_PLUGIN_DATA}`, and §13.3a's rule is why that is allowed: it is
written and read by the SessionStart hook and by nothing else, so both ends always resolve it in
the same environment. In a plugin context it is therefore in `${CLAUDE_PLUGIN_DATA}`, so a plain uninstall **keeps** it and only `--purge` removes it —
which is the behaviour the notice wants. Reinstalling after an ordinary uninstall is the same
machine and the same person, and re-showing a notice they have already read and acted on is
nagging; `--purge` says "forget everything about me", and a genuine fresh start should be
greeted like one. Outside a plugin context it falls back to the state directory and is removed
by a plain uninstall along with everything else there.

It follows the same never-create-the-directory rule as the two files below, and one
consequence is worth stating: where the directory is absent the notice is not shown at all,
rather than shown and unrecorded. A notice that cannot record itself is a notice that repeats
every session forever, which is the failure this file exists to prevent.

`daemon.start` is the rate limit on lazy daemon starts (GOV-11), and it follows the same
rule as `statusline.json` for the same reason: it is written only when the state directory
already exists, because a gate that recreated the directory would put a file back moments
after uninstall removed it. Its modification time is the whole of its meaning — the timestamp
inside it is for a person reading the directory, not for the code. Both files are named
relative to the socket the gate actually failed to reach rather than to the default state
directory, so a second governor on `GOVERNOR_ENDPOINT` rate-limits beside its own socket
instead of over the first one's.

`rate_limits.json` is the account's usage windows, exported (GOV-B57). Claude Code gives the
status line `rate_limits` (the 5-hour and weekly usage percentages) and gives no hook any of it,
so on a machine where the governor owns the `statusLine` slot it is the only process that sees
them. It writes them down for another plugin to read; the format is fixed by headroom's
`docs/design.md` §5.1, which is the source of truth, and the governor does not render the figures.
It follows `statusline.json`'s rules exactly: written only after the line is printed, never on the
abandonable path, never creating the directory. A window the payload did not send is absent from
the file, never 0. An unchanged export under 30 s old is left alone, so twenty sessions on a 2 s
refresh do not rewrite it ten times a second. Its staging name is random, because every session
writes it, and so it is swept by pattern.

**Each write merges with the file it replaces (GOV-B80).** An idle session re-sends the
`rate_limits` it last received, so a plain overwrite let a stale value replace a fresh one: headroom
saw this export read 9 to 22 while the account was at 25, and lagged it by up to 3 points for up to
17 minutes. Before writing, the export is read back and merged window by window by §5.1's merge rule
(amended 2026-12-04, with its reset-time bound of 2026-12-05): the same `resets_at` and a lower
`used_pct` keeps the file's value, an older `resets_at` keeps the file's window, a newer one
replaces it, and a window the capture lacks or sends as `null` is kept while its `resets_at` is in
the future. A `resets_at` further ahead than the window's length (5 h, or 7 days) plus 60 s is not
real and is ignored; exactly that length plus 60 s is still possible. That bound is the only
exception to "older keeps the file's window": an older `resets_at` that is still in the future is
not taken for an account switch, because idle sessions on the old account keep re-sending theirs and
the window would flip back and forth. Freshness is never judged by `captured_at`, which a stale session stamps fresh.
The 30 s rule compares the merged object with the file, so a stale session's write usually changes
nothing and is skipped. Read, merge and rename are not atomic across sessions, and take no lock: a
value lost to that race returns with the next fresh capture, and readers already treat a lower value
as stale.

`statusline.json` is a one-second cache of the last status reply (GOV-10). The statusline is
run on every assistant message in every session, and since GOV-B07 on a two-second timer as
well, so without it the busiest thing the governor does is answering its own status line. It
is written only when the state directory already exists — the statusline never creates it —
because a command that ran on every message and recreated the directory would put a file back
moments after uninstall removed it.

**It is written after the line is printed, not while it is being rendered, and that ordering
is load-bearing (GOV-33).** The budget in this section is enforced by returning while the
worker goroutine is still running; the process then exits, and a goroutine abandoned that way
never runs its deferred cleanup. Staging a temp file inside it therefore leaked one file per
cut-off invocation — 133 on one machine in six days, each of them a reason
`~/.claude/governor/` could not empty on uninstall. So the renderer now touches no file at
all: it returns the reply to cache, and the command writes it once the line is out. The
invariant to preserve is not "clean up the temp file" but **nothing on the abandonable path
opens a file**, because only that holds no matter which line the process is killed on. It
also puts the disk after the reader, the same ordering `trace.Append` takes on the gate's hot
path and for the same reason: a wedged disk must not delay the thing the user is waiting for.
The cost is that the cache write is outside the budget, which is acceptable precisely because
the render is already finished when it starts.

**The process is abandonable too, not just the goroutine (GOV-B58).** GOV-33 assumed a process
that had printed would live until its writes finished. It does not have to. Claude Code
`SIGTERM`s the process group of a status line still running when the next refresh starts, and
`SIGKILL`s it 1.5 s later ([hook-surface.md](hook-surface.md) §14.4). A TERM between
`CreateTemp` and `Rename` stranded a 0-byte `statusline.json.<random>` on 2026-11-22, on a
binary with GOV-33's fix. Two layers, because one signal can be caught and the other cannot:

- `governor statusline` handles `SIGTERM`, `SIGHUP` and `SIGINT`. A signal that arrives
  during a post-print write waits for that write (`statuslineWriting`), then exits. One that
  arrives at any other time exits at once, as before, so the guard never keeps alive a status
  line that is not writing. It can delay an exit by at most one write, and the `SIGKILL`
  1.5 s behind the TERM bounds even a wedged disk. It is installed in `main`, only for the
  `statusline` subcommand, and never in `runStatusline`, which tests call in-process. A
  test binary with the handler exits on any later signal, which is how the first version broke
  CI. `SIGPIPE` is left out on purpose: Go ignores it on sockets, and catching it would let a
  broken daemon socket end the status line before it prints.
- A run that writes the cache removes any `statusline.json.*` or `rate_limits.json.*` older
  than a minute. That covers `SIGKILL`, a power cut, and strays from before this fix. A live
  writer holds its staging file for milliseconds, and no writer outlives its TERM by more
  than 1.5 s, so a minute-old staging file has no owner. The sweep runs after the print and
  only on a cache write, at most once a second machine-wide.

`stateGlobs` still sweeps both patterns at uninstall. That stays, for the reason the residue
bullet above gives.

What the cache actually buys was measured for GOV-B07 and is narrower than the paragraph above
assumed. A cache hit costs 5.1 ms at p50 and a miss 5.7 ms, so it saves 0.6 ms of a 5.7 ms
call — the daemon round trip is a tenth of the cost and process startup is the rest. It is
still worth keeping, but for a different reason than per-call cost: it bounds *daemon* round
trips at one per second machine-wide however many sessions are open, which is what stops the
daemon from being the thing that scales with session count. Process spawns it cannot bound,
and those are what §9's refresh interval is chosen against.

Phase 0 (GOV-02, extended by GOV-27) adds the rows below. They are listed here rather than in a story note
because this table is what makes uninstall verifiable, and a path that is touched but not
listed is a path uninstall silently stops covering. All of them go when Phase 1 replaces the
`trace` family.

| Path | Written by | Removed by |
|---|---|---|
| `~/.claude/settings.json` (five `trace` hooks) | `trace install`, merged after backup | `trace uninstall`, surgically |
| `~/.claude/settings.json.governor-trace-backup-<ts>` | `trace install` | `trace uninstall` |
| `~/.claude/governor/samples.jsonl` (its rotated `.1`, and the sampler's `samples.week*` files) | `trace agent`, `trace sample` — and the gate, so it is in the main table above too | `uninstall --purge`, or by hand; `trace uninstall` leaves it (GOV-B26) |
| `~/.claude/governor/sampler.lock` | `trace sample` | by hand |
| `~/.claude/governor/sampler.log` | `trace sample` | by hand |
| `bin/governor` in the repo, staged by hand in Phase 0 | by hand | by hand — GOV-21's `governor install` supersedes it, and installs into the plugin instead |

`~/.local/share/claude-governor/bin/governor` is **not** a row, and that is decided (GOV-B42).
Phase 0 staged a binary there by hand (`hook-surface.md` §13 records the `cp`); this table
listed it until GOV-21 retired the row, and no shipped command has written it since. Only a
machine that ran Phase 0 from source has one, and the trace hooks are what name it. Removing
those with `trace uninstall` (or re-pointing them with `trace install`) is what makes the file
inert. Teaching `uninstall` to delete a file it never wrote, at a path a person chose by hand,
would be the blind removal this section exists to prevent. Doctor's `trace` finding names it
while anything still runs it.

The five hooks are `SubagentStart`, `SubagentStop`, `SessionStart`, and — added by GOV-27 to
settle whether either fires interactively — `PostToolUse` and `Stop`. `PostToolUse` is
registered with an `Agent|Task` matcher and that matcher is load-bearing rather than tidy:
unmatched, it would run this binary on every tool call in every session.

`trace install` **re-points** rather than adds (GOV-B42): a trace hook naming another binary is
removed in the same write that adds this binary's, so a second install from a newer build
leaves five hooks, not ten. `trace uninstall` removes our hook entries **surgically** rather than restoring the backup
wholesale, because a wholesale restore would destroy anything the user added to
`settings.json` in the meantime. It then compares the result against the backup and, when
nothing else changed, writes the backup's original bytes — so the ordinary case is
byte-identical, formatting and key order included, not merely equivalent. There is a test for
exactly that.

One consequence worth stating: while the hooks are installed, `settings.json` carries Go's
map key ordering rather than the user's. No value is altered, and uninstall restores the
original bytes.

### 13.3a Paths resolved from the environment

**The rule (GOV-44): a gate-started process and a terminal-started one must resolve every path
that decides behaviour identically.** Nothing a daemon reads to decide behaviour may depend on a
variable that only one of those environments has. A path may follow such a variable only when
every reader and every writer of it runs in that same environment.

It is a rule because breaking it failed silently. The daemon resolved its socket through
`GOVERNOR_ENDPOINT` → `GOVERNOR_STATE_DIR` → `HOME` and its config through `CLAUDE_PLUGIN_DATA` →
the state directory. A daemon a gate started — a hook's child, carrying `CLAUDE_PLUGIN_DATA` —
bound the right socket and read the wrong config **in the same process**, so everything that
talks to the daemon worked and nothing looked broken. A missing config was not logged either.
Measured on 2026-10-31: docs/dogfooding.md, "Three daemons, one config".

Who has what. Claude Code sets `CLAUDE_PLUGIN_DATA` for the plugin's hooks, and so for their
children, which includes a daemon `lazystart.go` forks from a gate (it passes its whole
environment on, deliberately, so that `GOVERNOR_ENDPOINT` and `GOVERNOR_STATE_DIR` carry
through). The Bash tool's shell is not one of those processes: `echo $CLAUDE_PLUGIN_DATA` there
prints nothing (measured 2026-10-31). A terminal has neither variable. The hook's value was
confirmed on this machine by what the hooks wrote, not just inferred from the code:
`~/.claude/plugins/data/build-governor-skills-dir/onboarded`, stamped `2026-10-31T19:17:16Z`, can
only have been put there by the SessionStart hook resolving `${CLAUDE_PLUGIN_DATA}` to that
directory. Hooks receiving it as an environment variable, not only as a `${…}` expansion, was
measured earlier (hook-surface.md §23), and so was the MCP server (§20.3). The status line is run
by `settings.json`, not by the plugin, and whether it gets the variable is **unmeasured**. Nothing
the status line reads depends on it.

| Variable | Set by | Inherited by | What reads it | Gate-started vs terminal-started daemon |
|---|---|---|---|---|
| `GOVERNOR_STATE_DIR` | a person or a test, never Claude Code | every child, gate-forked daemon included | `transport.StateDir` → socket, pid file, log, **config** (since GOV-44), `trace.StateDir` → samples | **Same.** Both inherit whatever the person's environment had, and in normal use neither has it set |
| `GOVERNOR_ENDPOINT` | a person or a test, never Claude Code | the same | `transport.DefaultEndpoint` → the socket | **Same**, for the same reason |
| `HOME` | the login session | everything | the fallback under both of the above | **Same** |
| `CLAUDE_PLUGIN_DATA` | Claude Code, for plugin processes | hooks and the MCP server (measured, hook-surface.md §23, §20.3) and a gate-forked daemon. **Not** a terminal or the Bash tool's shell (measured, §24) | the onboarding marker (`onboardPath`); doctor's hook-command expansion. **Until GOV-44, `config.Path`** | **Different, and now harmless.** No longer consulted by anything a daemon reads. The marker's only reader and writer is the SessionStart hook, which always has the variable |
| `CLAUDE_PLUGIN_ROOT` | Claude Code, for plugin processes | hooks — it expands in their command strings (§13.3, hook-surface.md) | doctor's hook-command expansion, falling back to the plugin tree it found | Not read by the daemon at all |
| `GOVERNOR_RUNQUEUE_MAX` | `tools/sweep` only | every child | the daemon's run-queue threshold, ahead of the config | **Same** unless set in Claude Code's own environment, which nothing does; reported in `status` as `run_queue_override` so a daemon running one is not called stale |
| `CLAUDE_SESSION_ID` | Claude Code | the processes it starts | `boost`, to know which session is asking | Not read by the daemon |

**Before GOV-44, two rows differed and nothing said so.** The socket row agreed and the config
row did not. The test that keeps them agreeing is
`TestACalibrationReachesADaemonTheGateStarted`: the real binary calibrates from an environment
with no plugin variable, a real gate holding the plugin variable starts the daemon, and the two
must report the same `b_max` and `run_queue_max`.

**A same-family failure the audit turned up: install calibrated under its own daemon.**
`install` starts the daemon and then runs `calibrate`, on purpose, so the probe measures the
machine as the governor will actually find it. But the daemon read `config.json` only at
startup, so every install left it serving the calibration from *before* the install. On
2026-10-31 the live daemon was cutting at 4.81 while disk said 5.02. The daemon now re-reads the
file when its mtime or size changes, and install waits for that to land before its doctor runs.
Replacing the daemon instead would have broken the rule that a second install is a no-op:
every calibration differs at least in `calibrated_at`.

### 13.4 Config and upgrade

Config is `<state dir>/config.json` — `~/.claude/governor/config.json` by default — carrying `"schema": 1`. A daemon reads it at startup, logs the path it resolved and what it found there, re-reads it when it changes (once per sampling tick, never on the hot path), and reports what it loaded in `status`, where `doctor`'s `loaded` check compares it with the file (GOV-44). So a calibration needs no restart, and `install` leaving a healthy daemon alone does not leave it on stale numbers. A config that cannot be used is handled differently at the two points it is read: at startup the daemon falls back to the built-in defaults, because it has nothing else; on a reload it keeps the values it was already serving and logs why (GOV-B22), so a corrupt or newer-schema file written mid-run never loosens a running governor. The gate reads none of this — it asks the daemon. Unknown keys warn and
are preserved, never crash — a config written by a newer version must not brick an older
binary. Migration happens on read; the write is atomic (temp file, rename).

Unknown keys are preserved **byte for byte**. Decoding them through a generic value would
round every number through `float64`, so a newer version's large integer would come back
mangled — preserved in name and corrupted in value, which is worse than dropping it because
nothing reports it. `config.Config.Unknown` therefore holds raw JSON.

Three states are refused rather than guessed at, and `doctor` reports each the same way the
store treats it. **A missing file is not one of them**: a machine that has never run
`calibrate` has no config and runs on built-in defaults, which is a state and not a fault, so
`Load` returns the zero config and writes nothing.

- **A schema from the future.** This binary does not know what changed, so it can neither
  read the file nor safely rewrite it. Refusing beats saving a truncated version of someone
  else's settings over the original.
- **No `"schema"` key at all.** Assuming schema 1 would mean migrating a document of unknown
  provenance and writing the result back over it.
- **A gap in the migration chain.** Migrating 1 to 3 by way of nothing would hand schema-1
  keys to schema-3 code, which is the corruption the version number exists to prevent.

Every config key ships with a default that leaves its feature **inert**. An upgraded binary
reading an old config must behave exactly as it did before until the user opts in, which is
what makes an upgrade a non-event rather than a change of behaviour nobody asked for.

The keys, and who owns each:

| Key | Written by | Read by | Absent means |
|---|---|---|---|
| `schema` | every write | `Load`, `doctor` | refused — nothing can tell which version wrote it |
| `endpoint` | the user, by hand | — | the default endpoint |
| `run_queue_max` | `calibrate`; the daemon, when it learns one (§5.2a) | the daemon, into `budget.Controller` | the compiled-in `RunQueueMax` |
| `run_queue_source` | `calibrate` (`"calibrate"`), the daemon (`"learned"`) | the daemon, to protect a calibration for a day of use; `install`, to keep a learned cut; `doctor` | `"calibrate"` wherever `calibrated_at` is set |
| `learned_at` | the daemon, with a learned cut | `doctor` | no learned cut has been written |
| `learned_from` | the daemon, with a learned cut | a person reading the file | as above |
| `b_max` | `calibrate` | the daemon, as a **cap** on `floor(capacity / 1.2)` | the per-tick derivation alone |
| `calibrated_at` | `calibrate` | `doctor` | this host has never been measured |
| `calibrated_from` | `calibrate` | `doctor`, `calibrate` (the basis below, on a config that predates its key), and a person reading the file | as above |
| `probe_effective_cores` | `calibrate`, on a trusted probe only | `calibrate`, as the basis a new probe is checked against (calibration.md §8.7) | read from `calibrated_from`; failing that, no bound |
| `setpoint` | nothing | nothing | — |
| `wait_max_ms` | the user, by hand | — | the compiled-in wait budget |

`setpoint` is in that table with two dashes on purpose. It is no longer written and no longer
read, and the key is kept only so a config written before GOV-32 still round-trips instead of
being reported as unrecognised. §5.2a has the reasoning.

**The daemon reads this file once, at start-up, and the gate never reads it at all.** The
gate's whole cost is process start — ~6 ms against ~0.6 ms of round trip — so a file read on
every `Bash` call to look up a constant the daemon already holds would spend the one budget
that matters. Every failure to read resolves to "this host was never calibrated" and the
compiled-in defaults: a daemon that refused to start over an unreadable tuning file would take
the machine ungoverned to protect a number that has a working default.

**Never overwrite the binary in place.** Measured in GOV-02, on macOS: `cp` onto the existing
`bin/governor` invalidates its code signature, and the kernel then **SIGKILLs** every
subsequent execution — `exit=137`, no output, no error message anywhere. That defeats the one
guarantee the hooks make, because a process killed by a signal cannot exit 0 no matter how
carefully it is written; the failure is external to the program. During an in-place upgrade
this would land on every hook of every live session at once. Upgrade MUST write the new
binary to a temporary name in the same directory and `rename(2)` it over the old one, exactly
as the config write does — a rename swaps the directory entry and leaves running processes on
the old inode, so nothing in flight is signed wrong.

GOV-21's `governor install` does exactly that: it writes the binary to a sibling temp name in
the plugin's `bin/` and renames it over the old one, and it skips the copy entirely when the
digests already match. That skip is what makes a second install a no-op rather than a
needless rewrite of a file every live hook may be executing.

**The version is stamped at release, not left at `0.0.0-dev`.** The release workflow builds
with `-ldflags -X main.binaryVersion=<tag>`, which is why `binaryVersion` is a var. `doctor`
compares the version the hooks run against the version running the check, and two different
builds that both call themselves `0.0.0-dev` compare equal — so an upgrade that left stale
hooks behind would pass the one check that exists to catch it.

**That happened, and the check now compares the bytes as well as the numbers.** The paragraph
above stood here as a hypothetical and was not one: on 2026-09-20 the installed hook binary
was four merged PRs behind main — GOV-33, GOV-18, GOV-26, GOV-B01 — and `doctor` reported
`ok binary — the hooks run this binary (0.0.0-dev)` throughout, twelve of thirteen checks
passing. GOV-18 changes max-min fair build slots and the queue's back door, which is park and
deny behaviour, which was the very metric the measurement window about to open would score.
A baseline taken on that binary against an after-window on a newer one would have differed by
GOV-18 as well as by the thing under test, with no way to separate them afterwards.

So `checkBinary` digests both files (GOV-B13). The comparison is deliberately the **same
predicate `install` uses to decide whether it has anything to copy**, read from the other end:
if `install` would replace the binary, `doctor` says the install is stale, and if it would
not, `doctor` says it is current. They cannot drift apart, because there is one rule. Identical
bytes also settle the question before the `version` subprocess runs — two files holding the
same bytes are the same build whatever they call themselves, so there is nothing to ask.

**The check cannot see staleness when it IS the installed binary, and says so.** Any check of
this shape compares the binary running the check against the binary the hooks run; invoked
through the install — the ordinary way — those are one file and there is no second build to
compare against. That case reports `ok` with `staleness unchecked` in its own detail line and
names the fresh build as how to get the answer. It stays a pass rather than `unknown` because
nothing is known to be wrong and `unknown` is exit `3`, which would land on every ordinary
`doctor` run and on `install`'s own verification — the "red line in front of every user" cost
that state was careful to avoid when GOV-30 introduced it. **A check whose blind spot is
undocumented is how the hole above survived being written down, so it is documented in both
places a reader might look: here, and in the report itself.**

Release builds were never affected, which is why this was a chore and not a launch blocker —
a published version carries a real tag and the version comparison alone is enough. The broken
case was exclusively the dogfooding path, which is also the path every finding in this
project's backlog is produced on.

**After `brew upgrade`, the daemon follows on its own (GOV-B72).** The table above made an
upgrade two steps on the brew route, and the second, `$(brew --prefix)/bin/governor install` by
full path, is the one people miss. Two ways to remove it were open, and only one works:

- **The formula cannot do it. Measured 2026-12-03, Homebrew 7.0.18, macOS 26.4,** with a
  throwaway formula in a local tap whose `post_install` tried what an upgrade needs. Homebrew
  runs `post_install` with `HOME` set to a temporary directory
  (`/private/tmp/s-…/govprobe-postinstall-…`), so `~/.claude` there is not the user's. With the
  real home read from the password database instead, the sandbox refused both a write under
  `~/.claude` and a `connect(2)` to `~/.claude/governor/sock` (`EPERM: Operation not
  permitted`). A detached child did start; that it runs under the same sandbox is how macOS
  sandboxing is documented to work, and was not separately measured. The same
  run warned that `post_install` is deprecated in favour of `post_install_steps`. So no formula
  change can replace the hooked binary or the daemon.
- **The daemon does it.** `governor install`, run from a keg binary
  (`<prefix>/Cellar/governor/<version>/bin/governor`, whatever name it was invoked by), records
  brew's stable link `<prefix>/opt/governor/bin/governor` and the install flags that must be
  repeated (`--no-statusline`) in `upgrade-source.json` in the state directory. The versioned
  keg is never recorded: `brew upgrade` deletes it. Any install that is not from a keg removes
  the record. The daemon reads the record every 10 s. When the recorded file's sha256 differs
  from the daemon's own build on two reads in a row (a link caught mid-way is not acted on), and
  the daemon is idle, it runs `<opt path> install --no-probe <recorded flags>` detached, output
  to `daemon.log`. That install renames the new binary over the hooked one and replaces the
  daemon exactly as a typed one does. It is started once per build: an install that fails is
  logged and not retried every tick; `governor upgrade` retries it.

**Idle means nothing would be lost**: no lease held, no acquire parked, and no pin, pause or
boost in force. Overrides are waited out rather than carried over or dropped. None survives a
restart by design (§9.1), and all expire, so waiting is the only option that never ends one
early without telling the person who set it. `--no-probe` because nobody asked this install to
load the CPU: the probe measures `b_max`, which does not depend on the binary, and the stored
value is kept.

**The stated time:** on an idle machine, the hooks and the daemon run the new build within
**30 seconds** of `brew upgrade` finishing: up to 20 s for two reads 10 s apart, then an
install without the probe. While leases are held, acquires wait, or an override is in force,
it waits for them and logs the reason once. `TestABrewUpgradeNeedsNothingElse` runs it over a
real daemon with the interval shortened.

**The plugin route waits for idle as well.** GOV-B71's daemon, started from
`${CLAUDE_PLUGIN_DATA}`, leaves when its binary is replaced, and the next spawn starts the new
one. It now leaves only once idle, by the same rule. A **removed** binary (an uninstall) still
leaves at once: the user asked for the governor to be gone.

**`governor upgrade` is the one command on every route**, and the stale-daemon status line and
`doctor`'s `build` check name it. With a brew record it runs brew's binary's `install`. On the
plugin route it stops the daemon, so the next spawn starts the plugin's binary. Run from a
binary other than the hooked one, or from a development build, it installs that binary. On the
`install.sh` route it reruns the install one-liner, which remains a complete upgrade by itself.
`doctor`'s `binary` check keeps naming `install`: it compares the binary running doctor with the
hooked one, and the fix it means is "install this binary", which on a brew machine `upgrade`
would not do.

**The first upgrade onto this release still takes the full-path install once.** The daemon
doing the following is the one already running, and a daemon from before GOV-B72 has no
follower. Every upgrade after that one is `brew upgrade governor` alone.

Every protocol message carries `"v"`. A daemon that does not support a gate's version replies
`unsupported_version`, and the gate treats that reply exactly like an unreachable daemon: it
fails open. A gate that cannot parse a reply at all does the same. The rejection is answered
rather than ignored because silence costs every spawn its full budget before failing open,
and it is never retried, because a version mismatch is permanent for the life of the daemon
and a retry only moves the stall. This is what makes upgrade safe — during an upgrade there
will be a live daemon of one version and gates of another, and the only acceptable outcome is
ungoverned spawns, never a stalled session.

**`install` replaces a daemon that is not this binary.** The rename above deliberately leaves
the running daemon on the old inode, so immediately after an upgrade the process holding the
socket is still the old one. If it were left there, a protocol change would make every gate on
the machine fail open for as long as that process lived — silently, behind an install that
looked complete. So install brings up a daemon of the binary it just wrote.

It decides on two independent signals, and needs both:

- **The digest.** Install already knows whether it renamed new bytes in, because it skips the
  copy when the digests match. This is the only signal that catches an upgrade between two
  builds that call themselves the same version — which is every development build, since they
  all report `0.0.0-dev`.
- **What the daemon says it is.** Install asks the running daemon for `status` and compares
  `binary_version` and `v`. This is the only signal that catches a daemon left stale by an
  *earlier* install, where the binary on disk is already correct and unchanged, so no number
  of re-installs would ever copy anything again.

A daemon matching on both is left alone: restarting a healthy one drops every live lease for
nothing, and a second install of the same binary must remain a no-op. Every ambiguous answer
— unparseable, silent, or from a daemon too old to carry `binary_version` — counts as *not*
current, because a needless restart costs reservations while a missed one costs governance for
the life of the process.

**The second signal compared a version string, and that was not enough (GOV-43).** Two builds
that both report `0.0.0-dev`, or a local build made after a release, answered "current" to the
interrogation. Where the binary on disk was already current, so the digest signal did not fire
either, the old daemon stayed. The interrogation now also compares the daemon's `build` (§7)
with the digest of the installed binary. An absent `build` means a daemon older than the field
and is not current. `"unknown"` is not current either, by the same "ambiguous resolves to
restart" rule. `TestInstallReplacesADaemonOfAnotherBuildWhoseBinaryIsAlreadyCurrent` stages
exactly this, with a rebuilt same-version daemon on the socket and a correct binary on disk,
and fails with the build comparison removed.

**Only `governor install` replaces a daemon. No other route did, until GOV-B72.** Recorded per
route for GOV-43 clause 1, as it stood before GOV-B72; the section after the observations below
says what changed:

| Route | What an upgrade changes | Replaces the running daemon? |
|---|---|---|
| `governor install` (and `install.sh`, which ends in it) | renames the new binary into `bin/`, rewrites the plugin tree | **yes**: on a new digest, or on a daemon whose version or build differs |
| `brew upgrade governor` | replaces `/opt/homebrew/bin/governor` only. The formula is `bin.install` with no `post_install`, and its caveat tells the user to run `governor install` | **no**. Neither the hooked binary in `~/.claude/skills/build-governor/bin/` nor the daemon changes until the user runs `$(brew --prefix)/bin/governor install`. The bare name is shadowed (below) |
| marketplace (`claude plugin update build-governor@claude-governor`) | re-runs the command source, `governor plugin-path`, which prints the tree install wrote. That source is in `.claude-plugin/marketplace.json`; `runPluginPath` stats two files and writes nothing | **no**. It copies no binary and touches no daemon. The update is only as new as the last `governor install` |

**Observed on the v0.1.2 upgrade, 2026-10-31.** Before/after snapshots were taken of the daemon
pid, the digests of the hooked and brew binaries, and `governor version`.

- **`brew upgrade governor` (0.1.1 → 0.1.2):** the only change was `/opt/homebrew/bin/governor`
  (`8b2429c6…` → `c2b90e01…`). The daemon pid and the hooked binary were unchanged.
  `/opt/homebrew/bin/governor doctor` failed `binary` ("binary 0.1.1 vs 0.1.2") and `build` ("the
  running daemon (0.1.1, up since 2026-10-31T19:36:31Z) predates build reporting").
- **Marketplace** (`claude plugin marketplace add`, `claude plugin install
  build-governor@claude-governor`, accepted in the terminal, then `claude plugin marketplace
  update` and `claude plugin update`): no change in any snapshot field. `update` reported
  "already at the latest version (0.1.1-54a79d5d92e2)". The plugin's version is the one
  `install` wrote into the tree, so the marketplace route can never report a newer version than
  the last `governor install`.
- **Then `governor install` upgraded nothing, and that was the real finding.** Brew warned
  that `/opt/homebrew/bin/governor` is shadowed by `~/.local/bin/governor`. That path is
  install's own link to the hooked binary (`installLink`), written whenever `~/.local/bin`
  exists, even when install was launched from brew. So bare `governor install` ran 0.1.1, found
  every path "unchanged", saw a daemon that matched its own version, and left everything as it
  was. Doctor, run from 0.1.1 again, went green with `staleness unchecked`.

- **`/opt/homebrew/bin/governor install` replaced it.** Run by absolute path at 18:32:48 local, it
  renamed 0.1.2 over the hooked binary (mtime 18:32:48) and started a new daemon. The log reads
  `listening on … (budget 4, 0.1.2 build c2b90e01746f)` and the 0.1.1 daemon is gone. A second
  run reported every path `unchanged` and `daemon already running`. `doctor` then passed all 15
  checks, including `ok build — the daemon is running the hooked binary (build c2b90e01746f)`. The
  new daemon logged the run-queue threshold from *before* that install recalibrated, because
  install starts the daemon and calibrates afterwards. That is GOV-B22, not this.

Two fixes followed in GOV-43. When doctor is a different file from the hooked binary, a stale
`binary` or `build` finding names doctor's own path (`/opt/homebrew/bin/governor install`)
rather than the bare name. The formula's caveat spells the command `#{opt_bin}/governor
install` and says to run it after every upgrade. The link that causes the shadowing is a design
question for install and uninstall (§13.3), so it was filed as its own story rather than
patched here.

**GOV-45 removed the shadowing.** install no longer writes `~/.local/bin/governor` when another
`governor` is on `PATH`, and retires the link of ours that an earlier install left there (the
rule is in §13.3). On a brew machine bare `governor` therefore resolves to the brew binary, and
`TestABrewUpgradeIsActuallyInstalled` replays this upgrade end to end: `<brew bin>/governor
install`, the brew symlink repointed at a different build, then bare `governor install`, which
ends with the new build hooked and the new build's digest in the daemon's `build`. Run against
the installer from before the change, it fails at "bare governor resolves to
~/.local/bin/governor".

**Both GOV-43 mitigations are KEPT, full path and all.** They are not redundant with the fix.
A machine upgrades from a release that predates GOV-45, and that release's link stays on disk
until the first brew-route install of a newer one runs and retires it. Until then, bare
`governor` is still the hooked copy, so a caveat or fix line saying `governor install` would
send the person to run the old build again, which is the exact failure being fixed. The full
path is correct on every machine, before or after the link is gone. The caveat costs one longer
line, and a bare-name line that sometimes does nothing costs an upgrade.

**GOV-46 made the rule about the bare name, not about the hooked binary.** GOV-43 kept the bare
name whenever doctor *was* the hooked binary, on the reasoning that nothing newer existed to
name. GOV-45 broke that reasoning. With the `~/.local/bin` link retired, bare `governor` on a
brew machine is the brew binary, which can be older than the hooked one. The budget check's
`kill … && governor install` would then have reinstalled an older release. So every governor
command doctor prints now goes through one helper, `governorCommand`. It uses the bare name only
when `exec.LookPath("governor")` is the very file running doctor, and doctor's absolute path
otherwise. `TestEveryDoctorFixLineNamesABinaryThatWorks` reads every string literal in doctor.go
and fails on a bare `governor install`, `calibrate`, `doctor` or `uninstall`.

**Why pid 23289 survived 40 days.** It was started on 2026-09-20 from the pre-rename tree
`~/.claude/skills/claude-governor/bin/governor`, a 0.0.0-dev build. On 2026-10-31, v0.1.1 arrived
by `brew install` at 13:37 (Cellar timestamp), which by the table above touches no daemon. Every
protocol-1 hook found that daemon healthy until `governor install` rewrote the plugin tree at
15:06 and the daemon log shows a new `listening` line. No version-string check had flagged
it before then, because nothing was comparing the running daemon with anything. With GOV-43 the first status line rendered by an installed v0.1.1 hook binary reads
`stale daemon: governor install`, because that daemon sends no `build`. `doctor`'s `build`
check fails with the same fix, and that `governor install` replaces it, whatever version
either side reports.

In-flight leases are lost across the replacement, and that is correct rather than merely
tolerated: a lease is a reservation, not something a running agent holds, so no agent is
harmed. The reaper collects what the restart orphans. Gates firing in the window between the
old daemon releasing the socket and the new one binding it find nothing listening and fail
open on their own 100 ms budget — a spawn loses its governance, never a session its
responsiveness.

### 13.5 Platforms

macOS and Linux, arm64 and amd64. Linux is not padding: it is where a tier-two broker would
run, and where cgroup limits are a better signal than raw CPU sampling. Thermal state has no
Linux equivalent and reports `unknown`, which section 5.3 already requires be treated as
nominal. Windows is out of scope — named pipes and different process introspection roughly
double the surface for no current user.
