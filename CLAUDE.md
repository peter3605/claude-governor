# claude-governor

A Claude Code plugin that budgets subagent concurrency across every session on this machine
from live CPU and thermal load. One daemon owns the budget; the hooks enforce it; an MCP tool
tells the model how many agents it may run instead of letting it guess.

**The spec is `docs/design.md`.** Read it before writing code. It carries the invariants, the
wire protocol, and — in §10 — four facts about the Claude Code hook surface that are NOT yet
confirmed on this machine. Do not build on an unconfirmed one; confirm it first, then correct
the doc.

---

## Launch Control — work is tracked in Notion

What is left on this repo is tracked on the Launch Control board in Notion, under story IDs
prefixed **`GOV-`**; `.claude/launch-control.json` holds the connection. The `lc` plugin's
commands and session hooks carry the workflow and its rules.

---

## Project rules specific to this repo

- **Go, one static binary.** The gate runs on every subagent spawn inside a hook Claude Code
  is blocked on. Interpreter startup is the thing being avoided, so nothing on the hot path
  may be Node, Python, or a shell script. Do not "temporarily" prototype the gate in Python.
- **Fail open is not negotiable.** Any code path where the gate could hang, crash, or block
  past its deadline without the spawn proceeding is a bug, regardless of what else it does.
  Its test comes before its feature.
- **No `sudo`, ever.** `powermetrics` is off limits; thermal comes from
  `ProcessInfo.thermalState`. A dependency on elevated privileges kills the install story.
- **Never emit `permissionDecision: "allow"`.** It suppresses the user's own permission
  prompts. The grant path is exit 0 with empty stdout.
- **Measure before you control.** Phase 0 (GOV-01/02) is instrumentation only, and its traces
  are what tune the setpoint. Do not skip ahead to the control loop and guess at constants.
- **Install is reversible and idempotent.** Running install twice is a no-op the second time;
  uninstall leaves no file, hook, setting or process behind. Never blind-write the user's
  `settings.json` - read, back up, merge, write atomically, and keep the backup so uninstall
  can restore it exactly. What is being asked of a stranger here is to run a hook on every
  subagent spawn, and the only thing that makes that reasonable is being able to undo it.
- **Seams are one interface with one implementation.** `internal/transport`, `internal/budget`,
  `internal/lease.Liveness`, `internal/signals` and `internal/config` exist so tier two
  (design.md section 12) never has to be retrofitted. Do NOT write a second implementation of
  any of them before tier two actually exists - if a change needs one to compile, it is
  premature. Equally, do not collapse the interface away because there is only one impl.
- **Defaults come from the machine, not from a constant.** `governor calibrate` measures this
  host and writes the numbers. Nothing tuned on Peter's laptop ships as anyone else's default.
- **macOS and Linux, both, from the start.** Anything platform-specific goes behind the
  `Sampler` interface with a `_darwin.go` / `_linux.go` pair. Thermal has no Linux equivalent
  and reports `unknown`, which is treated as nominal - never as a cut trigger.
- **Every protocol message carries `v`.** An unrecognised version is answered, not ignored,
  and the gate treats that answer like an unreachable daemon. During an upgrade there will be
  a daemon of one version and gates of another; ungoverned spawns are acceptable, a stalled
  session is not.
