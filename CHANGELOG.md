# Changelog

What changed in each release of `governor`, written for the person running it. Each entry
covers what you will notice: a behaviour, a command, an install or upgrade step. It does not
list commit subjects; the pull requests are linked for anyone who wants the detail.

## Format

This file follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Each release
has its own `## [X.Y.Z] - YYYY-MM-DD` heading, newest first, and its changes are grouped
under `Added`, `Changed`, `Fixed` and `Removed`. **There is no `Unreleased` section.** The
entry for a release is written in the pull request that prepares it, and that PR merges
before the tag is pushed.

**The text of an entry is the GitHub release's notes, word for word.** `release.yml` runs
`tools/changelog` against the tag being built and publishes what it prints as the release
body. A tag with no entry here, or with an empty entry, fails before anything is built or
published. Write the entry first.

## Versioning

The version number is [semver](https://semver.org/spec/v2.0.0.html), with the usual 0.x
caveat: **before 1.0.0, a minor release may break things, and a patch release never does.**

For this project, a **breaking change** is anything that makes a working install stop
working, or behave differently, until you take a manual step. Examples: a config key that is
read differently, a removed command or flag, a hook that has to be re-registered, or an
upgrade that needs anything beyond `governor install`. A breaking change is called out at the
top of its entry, together with the step you need to take.

`governor version` prints three numbers, and they move independently:

```
governor 0.1.2       the release: this file, and the tag
protocol 1           the "v" field on every message between the hooks and the daemon
config schema 1      the "schema" key in ~/.claude/governor/config.json
```

- **Protocol.** A protocol bump is never shipped as a patch release, and its entry says so.
  A protocol bump is not breaking by itself. During an upgrade, a gate that meets a daemon
  of the other protocol treats it as unreachable and lets the spawn through ungoverned until
  `governor install` replaces the daemon. A protocol change that meant anything worse than
  that would be breaking.
- **Config schema.** A schema bump migrates `config.json` forward when the file is read, and
  its entry says so. An older binary refuses a newer schema and runs on its built-in
  defaults rather than rewriting a file it does not understand. So a schema bump is
  breaking only if you downgrade afterwards, and the entry says that too.

## Upgrading

Each entry's first paragraph says what an upgrade takes. **From the release that carries
GOV-B72 on, the standard sentence is:** "Upgrading takes the usual step only: rerun the install
one-liner, or `brew upgrade governor`." On the brew route the daemon notices the new binary
and replaces itself within about 30 seconds once nothing is held or waiting. `governor
upgrade` does it at once, on any route. That release's own entry also says that upgrading
**onto** it from 0.1.13 or earlier still needs `$(brew --prefix)/opt/governor/bin/governor
install` once, because the daemon being replaced predates the follower. Entries for earlier
releases keep the two-step sentence, which is what those releases needed.

Releases are fixed by a new patch version and never by moving a tag. [0.1.1](#011---2026-10-29)
is the first example.

## [0.1.22] - 2026-12-21

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`). **This release adds
three hooks** to the plugin: `PermissionDenied`, `PostToolBatch` and `Interrupt`. Upgrading takes
the usual step: rerun the install one-liner, or run `brew upgrade governor` and then
`governor upgrade`. Claude Code sessions that are already open stay governed as they were, but
they load hooks only when they start, so restart them when convenient to get the first change
below. `governor doctor` lists the sessions that still need it.

### Changed

- **A build that is refused permission gives its slot back at once.**
  0.1.21 found refusals by reading the session's transcript every two seconds and matching the
  wording, so a refusal worded in a way it did not know still held a slot for five minutes. The
  governor now also listens for the events Claude Code sends after a refusal: auto mode's
  classifier, a deny rule, or a prompt you decline. In a subagent, a deny rule and a declined
  prompt are covered the same way. In a live test the slot came back in 26 ms. The transcript
  check stays as a fallback for the rest. The new
  `PostToolBatch` hook runs once after each batch of tool calls and took about 7 ms each time on
  an M1 MacBook Air. It never blocks or answers a permission prompt. Claude Code before 2.1.335
  does not know the `Interrupt` event: it skips that one hook and runs the rest.
  ([#172](https://github.com/peter3605/claude-governor/pull/172))
- **The trace sampler keeps its last seven days.** This matters only if you ran
  `governor trace install`. The sampler fills the 16 MiB trace log in about ten hours, so
  anything older than a day was gone. It now keeps seven days beside the log, compressed, as
  `samples.week-<date>.jsonl.gz`: usually up to about 60 MB, and never more than 128 MiB.
  `governor doctor` shows the total and `governor uninstall --purge` removes them. A sampler that
  is already running is still the old one: `governor doctor` names its process id and how to
  replace it. Without the sampler, the log keeps its old limit of about 32 MiB.
  ([#175](https://github.com/peter3605/claude-governor/pull/175))

## [0.1.21] - 2026-12-10

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting.

### Fixed

- **A build that is refused permission gives its slot back within seconds.** Claude Code asks
  the governor for a build slot before it asks you for permission. So a `go build` or test run
  that never ran still held a slot for five minutes: one you declined at the prompt, or one
  refused by auto mode's classifier, a deny rule or Claude Code's built-in safety check. Other
  sessions' builds and subagents could wait behind it. The daemon now finds the refusal in the
  session's transcript and releases the slot within two seconds, logged in `daemon.log` as
  `by=reaper:refused`. Only a refused call's slot is released this way: a build that runs keeps
  its slot until it ends. If the daemon cannot find or read the transcript, the slot is held for
  five minutes as before.
  ([#169](https://github.com/peter3605/claude-governor/pull/169))

## [0.1.20] - 2026-12-09

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting. The `governor` binary behaves exactly as 0.1.18 does.

**0.1.19 was never published.** It was the first release checked before publishing, and its
clean-macOS check failed: the binary installed, passed doctor and uninstalled cleanly, but the
check's own local test server did not start in time on a loaded machine. So the release stayed an
unpublished draft, which is what the new order is for, and this release replaces it. Nothing in
it changes for you, and `brew upgrade` goes straight from 0.1.18 to this release.

### Changed

- **A release is checked on clean machines before it is published, not after.** Each release
  is now created as a draft, its install script and Homebrew formula are tested on fresh macOS
  machines against the draft's own files, and it is published only when both checks pass. A
  release that fails them never reaches the install one-liner or Homebrew.
  ([#160](https://github.com/peter3605/claude-governor/pull/160))

### Fixed

- **The release check's local test servers wait longer and say why they failed.** They now
  wait up to 30 seconds instead of 10, and print their own error if they do not start.
  ([#162](https://github.com/peter3605/claude-governor/pull/162))

## [0.1.19] - 2026-12-09

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting. The `governor` binary behaves exactly as 0.1.18 does.

### Changed

- **A release is checked on clean machines before it is published, not after.** Each release
  is now created as a draft, its install script and Homebrew formula are tested on fresh macOS
  machines against the draft's own files, and it is published only when both checks pass. A
  release that fails them never reaches the install one-liner or Homebrew, so a gap like
  0.1.16's cannot recur. This is the first release to go out that way.
  ([#160](https://github.com/peter3605/claude-governor/pull/160))

## [0.1.18] - 2026-12-09

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting.

### Fixed

- **The status line no longer stalls while the daemon reads the session list.** Every status
  request used to re-read this machine's Claude Code sessions once its one-second cache had
  expired, and the reply waited for the read; under load that took a reply past 250 ms. The
  daemon now answers from the last reading at once and refreshes it in the background. A
  daemon that nobody asks does no reading at all.
  ([#158](https://github.com/peter3605/claude-governor/pull/158))
- **Waking a Mac no longer cuts the budget for a clock dip that is not a throttle.** For about
  a minute after a wake, the CPU clock can sit far below its top speed while fully busy, and the
  daemon read that as thermal throttling. The clock cut now ignores the first 45 seconds after a
  wake. A throttle that is real from the moment of waking is still cut, about 76 seconds in.
  ([#157](https://github.com/peter3605/claude-governor/pull/157))

## [0.1.17] - 2026-12-09

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting.

**0.1.16 was never added to the Homebrew tap.** After it was published, its clean-macOS release
check failed. Its binaries were sound: the check asserted a full budget 10 seconds after install,
and on that runner install's calibration probe had just cut the budget for under a minute. So
`brew upgrade` goes straight from 0.1.15 to this release. This release carries everything listed
under [0.1.16](https://github.com/peter3605/claude-governor/releases/tag/v0.1.16), and nothing else changes for you.

### Fixed

- **The clean-macOS release check waits for a budget that the calibration probe cut.** If doctor
  reports the budget still climbing back right after install, the check waits out the 60 second
  idle reset and then requires a full budget. A budget that never returns still fails it.
  ([#155](https://github.com/peter3605/claude-governor/pull/155))

## [0.1.16] - 2026-12-09

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting.

### Changed

- **`governor install` ends on a short summary.** It prints the installed version, which open
  sessions to restart, `governor doctor` to check it, and `governor uninstall` to remove it.
  Warnings and failing checks are still printed in full, with their fix. `--verbose` prints
  everything install printed before: every path it touched, the calibration report and the
  doctor report. With the one-liner, use `| sh -s -- --verbose`.
  ([#148](https://github.com/peter3605/claude-governor/pull/148))

### Fixed

- **A session that runs one subagent at a time is no longer refused for capacity.** An agent
  spawn from a session that holds no agent lease is admitted even when another session's
  build has taken the machine over budget. A second agent running at the same time still
  faces the full rule. Before refusing, the daemon now reclaims slots held by sessions and
  agents that have ended. A refusal now names who holds each slot, for example
  `Held by: session 95b77d36's heavy build, background task bqwtuuk6o, 8m38s`.
  ([#149](https://github.com/peter3605/claude-governor/pull/149))
- **A gate is no longer kept waiting while the daemon checks which processes are alive.** Every
  2 seconds the daemon checks whether each session and agent is still running. It used to hold
  the lease table locked for the whole check, so on a saturated machine a spawn could wait
  seconds for its answer. The check now runs with the table unlocked.
  ([#153](https://github.com/peter3605/claude-governor/pull/153))
- **`~/.claude/governor/rate_limits.json` no longer goes backwards.** An idle session could
  overwrite the file with an older, lower usage figure for the same window. The status line now
  merges with what the file already holds: within one window the higher usage stays, and a reset
  replaces it. A window the latest capture lacks is kept until its reset time has passed.
  ([#145](https://github.com/peter3605/claude-governor/pull/145),
  [#146](https://github.com/peter3605/claude-governor/pull/146))

## [0.1.15] - 2026-12-05

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. Open Claude Code sessions do not need
restarting.

### Fixed

- **The status line no longer shows the governor's line twice.** If your own status line is a
  script that calls `governor statusline` itself, an upgrade to 0.1.14 wrapped that script and
  put the governor's line under it, so the line appeared twice. The script's own call now
  prints nothing when the governor is wrapping it, and you see one governor line under the rest
  of your output. Nothing in your script or `settings.json` needs to change.
  ([#143](https://github.com/peter3605/claude-governor/pull/143))

## [0.1.14] - 2026-12-04

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added to or removed from what `governor install` writes. Upgrading takes the usual step only:
rerun the install one-liner, or `brew upgrade governor`. **Upgrading onto this release from
0.1.13 or earlier on the brew route still needs `$(brew --prefix)/opt/governor/bin/governor
install` once**, because the daemon being replaced predates the follower described below. Open
Claude Code sessions do not need restarting.

**The install one-liner has moved** to
`curl -fsSL https://github.com/peter3605/claude-governor/releases/latest/download/install.sh | sh`.
The old `raw.githubusercontent.com/.../main/install.sh` address still works.

### Added

- **The Claude Code marketplace is a complete install on its own.** `claude plugin marketplace
  add peter3605/claude-governor` and `claude plugin install build-governor@claude-governor`
  install everything, with nothing to run in a terminal first. The first session downloads the
  release binary for your OS and architecture, checks it against the release's
  `checksums.txt`, and says it is not governed yet; the next session is. `claude plugin
  uninstall` removes it, and the daemon exits by itself. A plugin cannot set a status line, so
  this route has none; the README gives the line to add.
  ([#137](https://github.com/peter3605/claude-governor/pull/137))
- **`governor upgrade`**, one command that upgrades on whichever route you installed by. On
  the brew route the daemon now follows `brew upgrade` by itself, replacing itself within about
  30 seconds once nothing is held or waiting. The status line says `stale daemon: governor
  upgrade` when the running daemon is older than the installed binary.
  ([#140](https://github.com/peter3605/claude-governor/pull/140))
- **The daemon learns your machine's normal load from use.** It keeps the median run queue of
  the last 72 hours of ordinary work and, once it has 24 hours, sets the cut from that instead
  of from one moment at install. Time with a build running or a request waiting is left out.
  You no longer need to re-run `governor calibrate` while working; a manual calibrate still
  wins for 24 hours after you run it. `governor doctor` says whether the cut in force is
  learned or calibrated.
  ([#141](https://github.com/peter3605/claude-governor/pull/141))

### Changed

- **Install keeps your own status line.** A `statusLine` you already had is now run first, with
  the governor's line printed under it, instead of being replaced until uninstall. Your command
  has one second; if it fails or hangs, only its part is lost. `--no-statusline` leaves the key
  alone, and uninstall restores your original.
  ([#135](https://github.com/peter3605/claude-governor/pull/135))
- **Installing with Claude Code open succeeds.** Install used to fail, and exit 1, when sessions
  started before it were still running. It now finishes, exits 0, and names the sessions to
  restart. `governor doctor` on its own still fails until they are restarted.
  ([#136](https://github.com/peter3605/claude-governor/pull/136))
- **`install.sh` checks the binary before running it.** It downloads the release's
  `checksums.txt` and refuses, in one line, a binary whose sha256 is not the listed one, a
  release without the file, or a machine with neither `sha256sum` nor `shasum`. The script is
  now an asset of each release, pinned to that release, so the script, the binary and the
  checksums always come from the same one. The README also gives a download, read, then run
  form. ([#142](https://github.com/peter3605/claude-governor/pull/142))

### Fixed

- **A build inside a subagent can take the first-slot escape again.** Under a cut to one slot,
  a session whose subagent ran a build was always refused, because the subagent's own small
  lease counted as the session already holding something.
  ([#138](https://github.com/peter3605/claude-governor/pull/138))
- **The advisory tool answers for the session that asks.** It used to ask as a session holding
  nothing, so it could say yes to a build the gate then refused.
  ([#139](https://github.com/peter3605/claude-governor/pull/139))

## [0.1.13] - 2026-11-30

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added or removed. Upgrading takes the usual step only: rerun the install one-liner, or
`brew upgrade governor` followed by `$(brew --prefix)/opt/governor/bin/governor install`.
Open Claude Code sessions do not need restarting.

### Added

- **`daemon.log` says how long the daemon takes to answer, and where the time goes.** Every
  10 minutes the daemon writes one `latency op=... load=calm|busy ...` line for each kind of
  request it answered. The line gives the median, 99th percentile and maximum reply time,
  split into waiting for a CPU, reading the request, handling it and writing the reply. It
  also writes a `latency lock=...` line for any internal lock that a request had to wait for.
  `load=busy` means the machine's run queue was above the governor's cut at the time. A
  quiet 10 minutes writes nothing, and the lines add under 200 KB a day to a log that keeps
  4 MiB. Nothing acts on them: they exist to find out why some replies have been slow under
  load. ([#133](https://github.com/peter3605/claude-governor/pull/133))

### Changed

- **`took=` on `reply undelivered` and `write reply:` lines now counts from when the daemon
  accepted the connection**, not from when it started handling it, so it includes any time
  the daemon spent waiting for a CPU. On a loaded machine, expect these numbers to be
  somewhat larger than 0.1.12's for the same event.
  ([#133](https://github.com/peter3605/claude-governor/pull/133))

## [0.1.12] - 2026-11-29

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added or removed. Upgrading takes the usual step only: rerun the install one-liner, or
`brew upgrade governor` followed by `$(brew --prefix)/opt/governor/bin/governor install`.
Open Claude Code sessions do not need restarting.

### Fixed

- **A background build that is still running keeps its slot past five minutes.** When Claude
  Code moved a build to the background, the governor released its slot after 5 minutes
  whether or not the build had finished, so a long test suite went on running ungoverned and
  other sessions were let in on top of it. It now reads the build's task output file at that
  point: if the build is still running, the slot is kept until it ends, up to a limit of two
  hours from when it started. If the file cannot be found, the 5-minute timeout applies as
  before. A release at the two-hour limit is logged as `by=reaper:ceiling` in `daemon.log`.
  ([#129](https://github.com/peter3605/claude-governor/pull/129))

## [0.1.11] - 2026-11-29

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added or removed. Upgrading takes the usual step only: rerun the install one-liner, or
`brew upgrade governor` followed by `$(brew --prefix)/opt/governor/bin/governor install`.
Open Claude Code sessions do not need restarting.

### Added

- **`config.json` can override the clock cut.** `clock_cut_frac` and `clock_clear_frac` set
  the levels at which a throttled performance-core clock cuts the budget and lets it recover,
  as fractions of the top speed (built in: 0.78 and 0.84). Either may be set alone. The pair
  must satisfy `0 < clock_cut_frac < clock_clear_frac < 1`. A pair that does not is rejected
  whole: the daemon keeps both built-in levels and logs why. `governor doctor` gains a `clock`
  line that says which levels are in force and what to fix when your pair was rejected. An edit
  takes effect within a second, with no restart. Existing config files are read exactly as
  before. ([#125](https://github.com/peter3605/claude-governor/pull/125))

### Fixed

- **A finished background build is released after `/clear`.** Claude Code keeps writing a
  background task's output file under the session it started as, even after `/clear` gives
  the session a new ID. The governor looked for the file under the new ID, never found it, and
  held the build's slot until the 5-minute timeout, even when the build had finished minutes
  earlier. It now finds the file, so the slot frees within about two seconds of the build
  ending. ([#127](https://github.com/peter3605/claude-governor/pull/127))
- **`governor doctor` catches a trace sampler left running an old binary after an upgrade.**
  `brew upgrade` replaces the file at the sampler's path, so a sampler started before the
  upgrade could pass doctor's check while still running the old build. Doctor now checks which
  file the running process actually loaded, and also warns when the newest trace sample is an
  older record version. Either way it tells you which process to kill.
  ([#126](https://github.com/peter3605/claude-governor/pull/126))

## [0.1.10] - 2026-11-29

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added or removed. Upgrading takes the usual step only: rerun the install one-liner, or
`brew upgrade governor` followed by `$(brew --prefix)/opt/governor/bin/governor install`.
Open Claude Code sessions do not need restarting.

### Added

- **The budget now sees a throttled Mac.** A fanless Apple Silicon Mac under sustained load
  slows its performance cores to about half speed within a minute or two. Through all of that,
  macOS keeps reporting the thermal state as nominal, and CPU use and the run queue look the
  same as on a cool machine. On an M1 Air that took about 24 minutes, and it never got past
  `fair`. The governor now reads the performance cores' actual clock speed every second,
  without `sudo`. When they have been fully busy and below 78% of their top speed for most of
  a minute, the budget is halved, and it stays down until the clock is back above 84%. On the
  M1 Air that line is 2500 MHz. A sustained throttle cut the budget 67 seconds into the load,
  and a real build fan-out never tripped it. An idle core running slowly to save power never
  counts. `governor status` shows the performance cores' clock as a new `p-cluster` line, and a
  cut it causes is logged as `cause=clock`. Linux, Intel Macs and any Mac where the reading
  fails show `unknown`, which never cuts.
  ([#123](https://github.com/peter3605/claude-governor/pull/123))
- **`governor calibrate --accept-lower`.** Calibrate now refuses to lower your build budget on
  a reading that falls well below what it measured on this machine before. A busy machine gives
  consistently low readings that agree with each other, and three calibrations in the field had
  lowered the budget that way. If your machine really has become slower, this flag accepts the
  lower figure, and the refusal message tells you about it.
  ([#120](https://github.com/peter3605/claude-governor/pull/120))

### Changed

- **`trace.jsonl` records are now version 5.** Each sample gains `p_mhz`, `p_active`, `p_frac`
  and `p_top_mhz`. They are left out when the clock could not be read, never written as 0.
  ([#123](https://github.com/peter3605/claude-governor/pull/123))

### Fixed

- **The status line no longer leaves empty `statusline.json.*` files behind.** Claude Code
  stops a status line that is still running when the next refresh starts. If that happened
  partway through the status line writing its cache, a 0-byte staging file was left in
  `~/.claude/governor/`. The status line now finishes the write before it exits. Any staging
  file left more than a minute ago is swept up on the next write, which also cleans up files
  stranded by older versions.
  ([#119](https://github.com/peter3605/claude-governor/pull/119))

## [0.1.9] - 2026-11-24

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added or removed. Upgrading takes the usual step only: rerun the install one-liner, or
`brew upgrade governor` followed by `$(brew --prefix)/opt/governor/bin/governor install`.
Open Claude Code sessions do not need restarting.

### Added

- **The status line exports your account's usage windows.** Claude Code gives the status
  line your 5-hour and weekly usage, and gives no hook any of it. The governor now writes those
  figures to `~/.claude/governor/rate_limits.json` after printing the line, so another plugin
  can read them; it does not show them in its own line. A window your plan does not report is
  left out, never written as 0. An unchanged file is rewritten at most every 30 seconds, and
  uninstall removes it. ([#117](https://github.com/peter3605/claude-governor/pull/117))
- **Memory pressure now cuts the budget.** When the machine starts swapping in hard, the
  budget is halved and held until swap-in has stayed low for 30 seconds. `governor status`,
  `governor doctor` and a refused build all name `memory` as the cause. On macOS the swap-in
  rate was never actually read before; it now comes from a sysctl that needs no privileges.
  Ordinary use with Docker Desktop running did not trip it in a 35-minute measurement.
  ([#114](https://github.com/peter3605/claude-governor/pull/114))

### Fixed

- **Long-running subagents keep their slot.** An agent lease expired after 30 minutes even
  while the subagent was still working, so the budget undercounted what was running. It is
  now renewed at the 30-minute mark when the subagent's transcript shows it is still active,
  and expires as before when there is no such evidence.
  ([#112](https://github.com/peter3605/claude-governor/pull/112))
- **Subagents spawned in auto permission mode are no longer left unleased.** In auto mode
  Claude Code starts a message's subagents only once the whole message has been written, which
  could be more than the 30 seconds a spawn's lease is held for. A subagent that starts late
  now picks its lease back up. ([#115](https://github.com/peter3605/claude-governor/pull/115))
- **A background subagent woken by its own background task is leased again.** It used to run
  ungoverned after its first idle stop, and the builds it had left running were released early.
  Both are fixed, and a subagent resumed with `SendMessage` is now matched to the right lease.
  ([#116](https://github.com/peter3605/claude-governor/pull/116))
- **`governor doctor` no longer calls a session "ungoverned" just because it loaded an older
  set of the governor's hooks.** Such a session is governed. Doctor now warns instead of
  failing, names the hooks it lacks, and says a restart picks them up. A session that started
  before any hook was installed is still reported as ungoverned.
  ([#113](https://github.com/peter3605/claude-governor/pull/113))

## [0.1.8] - 2026-11-23

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`), and no hook is
added or removed. Upgrading takes the usual step only: rerun the install one-liner, or
`brew upgrade governor` followed by `$(brew --prefix)/opt/governor/bin/governor install`.
Open Claude Code sessions do not need restarting.

### Fixed

- **Builds are no longer refused just after your Mac wakes.** macOS freezes the load average
  across sleep, often at the spike sleep itself causes. On waking, the governor resumed on that
  stale reading, so a budget cut before sleep stayed cut and the first builds of the morning
  were refused on an idle machine. The daemon now notices that the machine was away, puts a
  pre-sleep cut back to the ceiling, and removes the frozen value from the reading. A machine
  that really is busy at wake is still cut on the first fresh reading. Each sleep is one
  `daemon.log` line saying how long the machine was away. On Linux the sleep is detected and
  the cut cleared, but the reading is not corrected, because the freeze has not been measured
  there. ([#109](https://github.com/peter3605/claude-governor/pull/109))
- **`governor doctor` names the right file when a hook is missing.** It used to say the hook
  was missing from `~/.claude/settings.json`, although install writes hooks to the plugin's
  `hooks/hooks.json`. The line now names the file the other hooks were found in.
  ([#107](https://github.com/peter3605/claude-governor/pull/107))

### Changed

- **`daemon.log` says who hung up.** The `write reply: ... broken pipe` lines carried no
  detail, and there were often dozens a day. A reply the daemon could not deliver is now
  logged with the request it answered (`op=`, and `client=statusline`, `doctor` or `install`
  for a status request), how long it took, and a cause. A client that had already given up at
  its own deadline, or a reply cut off by sleep, is now an ordinary `reply undelivered` line.
  Anything else is still a `write reply:` error. Requests now carry the sender's deadline for
  this purpose. An older daemon ignores it.
  ([#110](https://github.com/peter3605/claude-governor/pull/110))

## [0.1.7] - 2026-11-22

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`). Upgrading takes
no extra step beyond the usual one: rerun the install one-liner, or `brew upgrade governor`
followed by `$(brew --prefix)/opt/governor/bin/governor install`. That install registers an
eighth hook (below), and until you run it, a backgrounded build keeps its slot the old way.
Restart open Claude Code sessions afterwards, because a session binds its hooks when it starts.

### Added

- **`governor doctor` has a `trace` check.** It finds Phase 0 instrumentation left behind
  by an older binary: `governor trace` hooks in `~/.claude/settings.json` that run a
  different build from your governor hooks, and a `governor trace sample` process from
  another build or one still writing to a log file that was rotated or deleted. A sampler
  writing to a deleted file grows without limit and nothing else would show it, so that
  case is a failure. The fix line names the command to run.
  ([#103](https://github.com/peter3605/claude-governor/pull/103))

### Changed

- **`governor trace install` replaces trace hooks from another binary.** Before, it added
  its own hooks next to the old ones. Now it removes any trace hooks that name a different
  binary in the same backed-up write. `governor install` and `brew upgrade` still never
  touch trace hooks, because tracing is opt-in.
  ([#103](https://github.com/peter3605/claude-governor/pull/103))

### Fixed

- **A build Claude Code moves to the background gives its slot back when it really ends.**
  This covers a build that passes its Bash timeout and a build run with
  `run_in_background`. Before, such a build held its slot for the full five-minute limit,
  however soon it finished, and the same session's next build was refused with the bare
  "Not enough free build slots". The slot is now released when Claude Code announces that
  the task ended, when the subagent that started it stops, or when the task's output file
  shows it exited. Until then, a refusal caused by it names the background task. A
  backgrounded build still running at five minutes is released at that point, as before.
  The new hook is a `UserPromptSubmit` registration.
  ([#102](https://github.com/peter3605/claude-governor/pull/102))

## [0.1.6] - 2026-11-14

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`). Upgrading takes
no extra step beyond the usual one: rerun the install one-liner, or `brew upgrade governor`
followed by `$(brew --prefix)/opt/governor/bin/governor install`. That install registers a
seventh hook (below), so until you run it, a failed build keeps its slot the old way. Restart
open Claude Code sessions afterwards; a session binds its hooks when it starts.

### Added

- **`governor --version`** prints the same three lines as `governor version`. Before, it
  answered `unknown command "--version"`.
  ([#89](https://github.com/peter3605/claude-governor/pull/89))
- **The daemon log records what the budget did and why.** Every cut, climb and restore is
  a line naming its cause and the reading against its threshold, for example
  `budget cut 4->1 cause=run-queue rq=7.10 cut=6.59`. Every released slot is a line saying
  which session held it, for how long, and what released it. Every line now starts with a
  timestamp. `~/.claude/governor/daemon.log` rotates at 4 MiB to `daemon.log.1` and keeps
  that one older file. `governor uninstall` removes both.
  ([#90](https://github.com/peter3605/claude-governor/pull/90))

### Changed

- **Slot counts are whole numbers, and agents are counted beside them.** The status line,
  `governor status`, refusals and the `request_build` tool used to show figures like `3.8/4`.
  They now show `4/4 slots · 1 agent`: a build's share rounds up, and subagents are listed
  separately rather than rounded up to a slot each. Admission itself is unchanged; only the
  display rounds. ([#93](https://github.com/peter3605/claude-governor/pull/93))
- **`docker compose` is classified by its subcommand.** Before, every `docker compose`
  call was gated as a heavy build, including `docker compose exec app psql`, `logs` and `ps`.
  Now `build`, `watch` and anything with `--build` stay heavy, `up`, `run` and `create` are
  medium, and the control-plane subcommands are not gated at all. `exec` and `run` are
  classified by the command they run, so `docker compose exec app pytest` is still a test run.
  ([#91](https://github.com/peter3605/claude-governor/pull/91))

### Fixed

- **A failed build releases its slot at once.** A command that exits non-zero raises a
  different hook event from one that succeeds, and the governor was not listening for it. So
  every failed build kept its slot for five minutes, and the retry from the same session was
  refused as if another session held it. The new hook releases it immediately, and a refusal
  that is caused by the session's own earlier build now says so.
  ([#88](https://github.com/peter3605/claude-governor/pull/88))
- **A subagent can run builds and tests.** A `go test` or `make` from inside a subagent was
  refused with the message meant for a subagent spawning further subagents. A subagent's
  builds now wait for a slot like any other build. Subagents still cannot spawn subagents.
  ([#95](https://github.com/peter3605/claude-governor/pull/95))
- **A waiting build is no longer refused while there is room for it**, and no refusal has an
  empty cause any more. A build that had waited its full time was refused even when the
  budget had room by then, and the log line said `cause=` with nothing after it. It now gets
  one last look before it is refused, and every refusal names its reason.
  ([#92](https://github.com/peter3605/claude-governor/pull/92))
- **`governor limit` and `governor pause` hold for waiting requests.** A pin set with
  `governor limit` applied to new requests but not to ones already waiting, nor to the
  `request_build` tool's advice. Both now use the pinned budget, and requests already waiting
  when you `pause` are let through, the same as new ones.
  ([#94](https://github.com/peter3605/claude-governor/pull/94))

## [0.1.5] - 2026-11-02

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`). From 0.1.3 or
0.1.4, upgrading takes no extra step: rerun the install one-liner, or `brew upgrade governor`.
From 0.1.2 or earlier with Homebrew, follow
[0.1.3's upgrade step](https://github.com/peter3605/claude-governor/releases/tag/v0.1.3).

### Added

- **`governor doctor` has a `tracelog` check.** It lists each trace log file with its size.
  It warns only about a file over 32 MiB, which means a log set aside from before this
  release. ([#84](https://github.com/peter3605/claude-governor/pull/84))

### Changed

- **`governor uninstall` names the trace log it keeps.** A plain uninstall still leaves the
  log, because it is your record of every gated build, but it now prints each file it kept
  and its size. `governor uninstall --purge` removes them, including any set-aside file.
  ([#84](https://github.com/peter3605/claude-governor/pull/84))

### Fixed

- **The trace log no longer grows without limit.** `~/.claude/governor/samples.jsonl` records
  every gated build, and before this release nothing ever trimmed it. On one machine it
  reached 699 MB in six weeks. It now rotates at 16 MiB to `samples.jsonl.1` and keeps that
  one older file, so it never takes more than about 32 MiB.
  ([#84](https://github.com/peter3605/claude-governor/pull/84))

  If your log is already over 32 MiB, the first write after you upgrade does not delete it.
  It renames it to `samples.pre-bound-<date>.jsonl` and leaves it alone. Nothing reads that
  file, so you can keep it, compress it or delete it.

## [0.1.4] - 2026-11-02

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`).

**This is v0.1.3 for Homebrew users.** The governor itself is the same code as v0.1.3, so
everything in [0.1.3's release notes](https://github.com/peter3605/claude-governor/releases/tag/v0.1.3) applies, including its upgrade step: after
`brew upgrade governor`, run `$(brew --prefix)/opt/governor/bin/governor install`, using the
full path.

### Fixed

- **v0.1.3 never reached the Homebrew tap.** Its formula was sound and passed its own
  Homebrew check. The release's clean-macOS install check failed, so the formula was held
  back. That check required doctor to report `ok calibration`, but on a busy machine install
  skips the calibration probe and doctor correctly warns `b_max was not measured`. The check
  now accepts that one warning and still fails on anything else.
  ([#81](https://github.com/peter3605/claude-governor/pull/81))

  v0.1.3 was left published rather than re-tagged. The install one-liner served it, and it
  works.

## [0.1.3] - 2026-11-02

Protocol and config schema are unchanged (`protocol 1`, `config schema 1`).

**Upgrading from 0.1.2 or earlier with Homebrew:** after `brew upgrade governor`, run
`$(brew --prefix)/opt/governor/bin/governor install`, using the full path. On those versions
a bare `governor` can still resolve to install's own `~/.local/bin` link to the old binary,
which reinstalls the old version over itself. That full-path install removes the link, and
a bare `governor install` works from then on.

### Added

- **`governor doctor --report`** prints one block you can paste into a public issue: the
  version, install route, thermal source, Claude Code version, budget, doctor's findings,
  the daemon log tail and the last few gated builds. Paths, IDs and anything shaped like a
  credential are scrubbed out, and command text and working directories are never included.
  The new issue templates ask for it first.
  ([#78](https://github.com/peter3605/claude-governor/pull/78))
- **`governor doctor` has a `loaded` check.** It fails when the running daemon is serving a
  different calibration from the one in `config.json`.
  ([#68](https://github.com/peter3605/claude-governor/pull/68))
- [CHANGELOG.md](https://github.com/peter3605/claude-governor/blob/main/CHANGELOG.md) (this
  file) and
  [CONTRIBUTING.md](https://github.com/peter3605/claude-governor/blob/main/CONTRIBUTING.md).
  From this release on, the GitHub release notes are this file's entry, word for word.
  ([#77](https://github.com/peter3605/claude-governor/pull/77),
  [#70](https://github.com/peter3605/claude-governor/pull/70))

### Changed

- **A calibration takes effect without a restart.** The daemon re-reads `config.json` on
  the tick after it changes. That covers both `governor calibrate` and the calibration
  `governor install` writes. If the file goes bad while the daemon is running (unreadable,
  malformed, or from a newer schema), the daemon keeps the values it was serving and logs
  the problem once. It no longer falls back to the looser built-in defaults.
  ([#68](https://github.com/peter3605/claude-governor/pull/68),
  [#76](https://github.com/peter3605/claude-governor/pull/76))
- **The budget recovers by itself.** A budget that has been cut climbs back to the ceiling
  once the machine has been idle for about a minute: no slot held, nothing waiting, and the
  run queue low. Before this release it waited for demand, which a low budget suppresses, so
  a budget could stay at 1 on an idle machine. A raised ceiling now takes effect on the same
  tick. ([#71](https://github.com/peter3605/claude-governor/pull/71))
- **`governor calibrate` gives steadier answers.** It now uses a probe result only when its
  repetitions agree. It prints every repetition. When it cannot get a trustworthy answer, it
  keeps the ceiling it already had and says so, instead of writing a new one.
  ([#72](https://github.com/peter3605/claude-governor/pull/72))

### Fixed

- **A brew upgrade really upgrades.** On the Homebrew route, `governor install` no longer
  creates a `~/.local/bin/governor` link that shadows the brew binary, and it removes the
  link an earlier version left there. Wherever doctor's fix lines and the brew caveat name a
  command, they now name the binary that will actually do the upgrade.
  ([#67](https://github.com/peter3605/claude-governor/pull/67),
  [#69](https://github.com/peter3605/claude-governor/pull/69),
  [#71](https://github.com/peter3605/claude-governor/pull/71))
- **A daemon started by a hook read a different `config.json`** from the one `calibrate`
  wrote, and silently ran on the built-in ceiling. Every part of the tool now reads the
  same file. ([#68](https://github.com/peter3605/claude-governor/pull/68))
- **`governor status` called a session ungoverned while it held a slot** after a daemon
  restart. It now uses the same wording as doctor and the status line. A replaced daemon
  also learns about sessions that were already running, so fair share counts them again.
  ([#74](https://github.com/peter3605/claude-governor/pull/74))

## [0.1.2] - 2026-10-31

### Added

- The daemon now reports which build it is, and every other part of the tool checks it. A
  daemon left running from an older binary used to go on serving every session after an
  upgrade, with nothing to tell you. Now:
  - the status line reads `stale daemon: governor install`;
  - `governor doctor` fails its new `build` check;
  - `governor install` replaces that daemon, even when both report the same version number.

  `brew upgrade` and a marketplace update do not restart the daemon. Run `governor install`
  after either one. ([#66](https://github.com/peter3605/claude-governor/pull/66))
- User documentation:
  - [the guide](https://github.com/peter3605/claude-governor/blob/main/docs/guide.md) to living with the governor: the status line, refusals,
    overrides, troubleshooting by symptom, and uninstalling;
  - [how it works](https://github.com/peter3605/claude-governor/blob/main/docs/how-it-works.md);
  - an index of `docs/`.

  ([#64](https://github.com/peter3605/claude-governor/pull/64))

### Fixed

- A freshly started daemon served a budget of 1 until its first sample landed, so the
  session that started it was throttled hardest. It now starts at this machine's ceiling.
  ([#65](https://github.com/peter3605/claude-governor/pull/65))

## [0.1.1] - 2026-10-29

### Fixed

- **v0.1.0 could not be installed with Homebrew.** Its `governor.rb` carried a `version`
  line that Homebrew already reads from the download URL, and `brew audit --strict` rejects
  that. The release's own clean-macOS check failed on it, so v0.1.0's formula was never
  copied into the tap. v0.1.1 is the same code as v0.1.0 with that line removed
  ([#62](https://github.com/peter3605/claude-governor/pull/62)). It is the first version
  available from `brew install peter3605/claude-governor/governor`.

  v0.1.0 was left published rather than re-tagged, because a tag that changes under people
  who already downloaded it is worse than a bad release. The install one-liner was never
  affected: it fetches the binaries, which were sound.

## [0.1.0] - 2026-10-29

The first release.

### Added

- **One budget for every Claude Code session on the machine.** A small daemon watches the
  run queue and, on a Mac, the thermal state. Every subagent spawn and every expensive build
  asks it for a slot first. The budget climbs while the machine has room, halves when the
  machine is oversubscribed, and drops to the floor on a `serious` or `critical` thermal
  state. It never needs `sudo`.
- **It fails open.** If the daemon is down, slow, the wrong version or anything else goes
  wrong, the spawn or build goes ahead ungoverned. A broken governor never stalls a session.
- **Install by any of three routes**, all ending in the same single plugin,
  `build-governor`:
  - the `install.sh` one-liner;
  - `brew install` followed by `governor install` (from 0.1.1; see above);
  - the Claude Code plugin marketplace.

  Install backs up and merges `settings.json` rather than overwriting it, and running it
  twice changes nothing. ([#17](https://github.com/peter3605/claude-governor/pull/17),
  [#61](https://github.com/peter3605/claude-governor/pull/61))
- **`governor uninstall`** removes the plugin and stops the daemon. It puts `settings.json`
  back byte for byte.
- **A status line** showing the live slot count. It says so when a session is ungoverned
  and why: started before install, no daemon, or paused.
  ([#15](https://github.com/peter3605/claude-governor/pull/15))
- **`governor doctor`**, which checks the install end to end and names the command that
  fixes each failure. ([#16](https://github.com/peter3605/claude-governor/pull/16))
- **`governor calibrate`**, which measures this machine and writes its own setpoint and
  ceiling into `config.json`, instead of shipping numbers tuned on someone else's laptop.
  ([#37](https://github.com/peter3605/claude-governor/pull/37))
- **The `governor__request_build` tool.** It lets the model ask whether there is room
  before it starts a build, and wait a few seconds if there isn't, rather than being
  refused. ([#38](https://github.com/peter3605/claude-governor/pull/38))
- **Overrides**: `governor limit N`, `pause`, `resume` and `boost`, also available as the
  `/build-governor:governor` slash command.
  ([#44](https://github.com/peter3605/claude-governor/pull/44))
