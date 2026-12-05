package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/peter3605/claude-governor/internal/config"
	"github.com/peter3605/claude-governor/internal/signals"
	"github.com/peter3605/claude-governor/internal/transport"
)

// `governor install` and `governor uninstall` (GOV-21, design.md section 13).
//
// One command in, one command out. What is being asked of a stranger here is to run our
// binary inside a hook on every subagent spawn, and the only thing that makes that a
// reasonable ask is being able to prove it comes out clean — so the test that matters in
// install_test.go is not that install works, it is that uninstall leaves the machine
// byte-identical to before it ran.
//
// WHERE THE HOOKS GO, AND WHY IT IS NOT WHERE design.md ORIGINALLY SAID.
//
// §13.3 named ~/.claude/plugins/claude-governor/ as the plugin directory. Measured on
// 2.1.265 (docs/hook-surface.md section 15) that path is INERT: ~/.claude/plugins holds
// marketplace caches, an installed_plugins.json and a data/ directory, and a directory
// dropped beside them is loaded by nothing. Registering the gate there would have been the
// exact failure GOV-01 exists to prevent — nothing errors, the install looks complete, and
// no spawn is ever governed.
//
// What does load, with no settings.json entry at all, is ~/.claude/skills/<name>/. It
// auto-loads as <name>@skills-dir, its hooks/hooks.json fires for PreToolUse WITH a matcher,
// and ${CLAUDE_PLUGIN_ROOT} and ${CLAUDE_PLUGIN_DATA} both expand inside the command string.
// All three were verified end to end before a line of this file was written; the write-up
// is hook-surface.md section 15 and design.md sections 9 and 13.3 are corrected to match.
//
// The consequence for this file is the good one: the eight hooks live in a file we own
// entirely, so the only thing merged into the user's settings.json is the statusLine key.
// Everything else is a directory that either exists or does not.

// pluginName is the plugin's directory name and its name in `claude plugin list`.
const pluginName = "build-governor"

// installedBinaryName is what the binary is called inside the plugin.
//
// The release artefacts are governor-darwin-arm64 and friends, and install.sh downloads one
// of those. It is renamed on the way in so that ${CLAUDE_PLUGIN_ROOT}/bin/governor is one
// string on every platform rather than four.
const installedBinaryName = "governor"

// daemonStartTimeout is how long install waits for a daemon it just started to answer.
//
// A daemon that has not bound its socket by then has failed for a reason the log will
// carry, and install says so rather than claiming a start it cannot see.
const daemonStartTimeout = 3 * time.Second

// daemonStopTimeout is how long uninstall waits for a signalled daemon to go away.
const daemonStopTimeout = 5 * time.Second

// paths is every location install touches, resolved once.
//
// It is a struct rather than a set of functions because design.md section 13.3 is
// normative: uninstall is only verifiable if the list of paths is exhaustive, and a list
// that is assembled in two places drifts. Everything install writes and everything
// uninstall removes comes from here.
type paths struct {
	home     string
	plugin   string // ~/.claude/skills/build-governor
	manifest string // <plugin>/.claude-plugin/plugin.json
	hooks    string // <plugin>/hooks/hooks.json
	mcp      string // <plugin>/.mcp.json
	command  string // <plugin>/commands/governor.md
	skill    string // <plugin>/skills/heavy-build/SKILL.md
	binary   string // <plugin>/bin/governor
	settings string // ~/.claude/settings.json
	// link is a convenience symlink onto the user's PATH. It is only ever written when its
	// parent directory ALREADY exists — see linkDir.
	link string
	// state is the governor's own directory: socket, pid file, daemon log, status cache.
	state string
	// data is ${CLAUDE_PLUGIN_DATA} for this plugin, which Claude Code creates and names.
	// Only `uninstall --purge` touches it.
	data string
}

func resolvePaths() (paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return paths{}, err
	}
	state, err := transport.StateDir()
	if err != nil {
		return paths{}, err
	}
	plugin := filepath.Join(home, ".claude", "skills", pluginName)
	return paths{
		home:     home,
		plugin:   plugin,
		manifest: filepath.Join(plugin, ".claude-plugin", "plugin.json"),
		hooks:    filepath.Join(plugin, "hooks", "hooks.json"),
		mcp:      filepath.Join(plugin, ".mcp.json"),
		command:  filepath.Join(plugin, "commands", commandFileName),
		skill:    filepath.Join(plugin, "skills", skillName, skillFileName),
		binary:   filepath.Join(plugin, "bin", installedBinaryName),
		settings: filepath.Join(home, ".claude", "settings.json"),
		link:     filepath.Join(home, ".local", "bin", installedBinaryName),
		state:    state,
		// Claude Code derives this from the plugin's name and the marketplace it came
		// from; a skills-dir plugin's marketplace is the literal string "skills-dir"
		// (hook-surface.md section 15).
		data: filepath.Join(home, ".claude", "plugins", "data", pluginName+"-skills-dir"),
	}, nil
}

// stateFiles are the files inside the state directory that uninstall removes.
//
// Named individually rather than removing the directory wholesale, because design.md
// section 13.3 says a plain uninstall KEEPS the trace log (samples.jsonl, its rotated .1, and
// any samples.pre-bound-*.jsonl): it is the user's record of every gated build and, on a
// machine that ran Phase 0, the measurement the setpoint came from — neither is
// reconstructable, and since GOV-B26 it is bounded, so keeping it costs at most about
// 2 x trace.MaxBytes. --purge removes it with the rest of the state. The directory itself is
// removed only once it is empty, so a machine that still has its log keeps it and everything
// else goes.
// stateFiles is every file the governor writes into the state directory, and it is the list
// uninstall removes. design.md section 13.3 is the normative version; this must agree with it.
//
// config.File AND onboardMarker ARE BOTH IN THIS LIST. config.json always lives in the state
// directory (GOV-44; config.Path says why it no longer follows ${CLAUDE_PLUGIN_DATA}), so a
// plain uninstall removes it and the next install recalibrates — which install does anyway.
// The onboarding marker lives in ${CLAUDE_PLUGIN_DATA} when a hook wrote it there, where only
// --purge removes it, so reinstalling does not re-show a notice already read; it falls back
// to the state directory otherwise and is removed here, which is also what stops the state
// directory from failing to empty.
//
// GOV-25 ADDED config.File AND IT LEAKED UNTIL IT DID. `install` did not write a config before
// GOV-25, so nothing in the state directory needed removing and its absence from this list
// cost nothing. The moment install started calibrating, an uninstall left config.json behind
// and ~/.claude/governor/ could never empty — the one piece of residue a user cannot see in a
// directory listing they were told would be gone.
//
// daemonLogFile + daemonLogRotatedSuffix is the daemon log's one kept generation (GOV-B29).
// It is diagnostics, not measurement: unlike samples.jsonl it is removed by a plain
// uninstall, as daemon.log always has been.
var stateFiles = []string{"sock", "statusline.json", daemonPIDFile, daemonLogFile, daemonLogFile + daemonLogRotatedSuffix,
	daemonStartFile, onboardMarker, surfaceFile, surfaceTempFile, config.File, hookHistoryFile, hookHistoryTempFile, rateLimitsFile,
	wrappedCacheFile, upgradeSourceFile, baselineFile, baselineTempFile}

// stateGlobs are patterns rather than names, for the residue whose name is not known in
// advance. They are matched inside the state directory only, and never recursively.
//
// GOV-33 ADDED THIS AND THE REASON IT IS A SEPARATE MECHANISM MATTERS. stateFiles is a list
// of exact names, so every file whose name carries a random component was invisible to
// uninstall by construction — and os.Remove on the directory then refuses, because a
// directory holding 133 statusline.json.<random> files is not empty. That is the same defect
// GOV-25 hit with config.json, arriving by a different road: there the path was simply
// forgotten, here no fixed path could have covered it.
//
// This sweep is kept EVEN THOUGH GOV-33 also stopped the statusline creating those files in
// the first place, and the redundancy is deliberate. Uninstall is the promise that makes
// running a hook on every subagent spawn a reasonable thing to ask of a stranger, and it
// should not rest on every writer on the machine having been perfect for the life of the
// install. A machine that already accumulated residue under the old code still has to come
// clean under the new.
//
// rate_limits.json.* (GOV-B57) is the usage export's staging name. Its writer follows GOV-33's
// rule and cannot be abandoned mid-write, so nothing should ever match it; it is listed for
// the reason above, and because every session writes that file, a fixed staging name was not
// an option.
var stateGlobs = []string{"statusline.json.*", rateLimitsFile + ".*", wrappedCacheFile + ".*", upgradeSourceFile + ".*"}

// ---------------------------------------------------------------------------
// the plugin's files
// ---------------------------------------------------------------------------

// pluginManifest is .claude-plugin/plugin.json, the file that makes the directory a plugin.
func pluginManifest() ([]byte, error) {
	return marshalSettings(map[string]any{
		"name":        pluginName,
		"version":     binaryVersion,
		"description": "One CPU budget behind every Claude Code session on this machine.",
	})
}

// pluginHooks is hooks/hooks.json: the eight hooks of design.md section 4.1.
//
// Generated from wantedHooks rather than written out, so that install and doctor cannot
// disagree about what a correct install looks like. doctor's whole job is to tell you
// whether this file is right, and a diagnostic checking against its own private copy of the
// answer is a diagnostic that passes a broken install.
//
// Each matcher is its own hook's `covers` joined, and the two are deliberately different
// expressions. The gate covers every spawn name — the tool answers to Agent and Task within
// one version, and SendMessage is a second spawn path (section 10.1) — plus Bash, which
// GOV-15 gates by command text. The two finish hooks, on PostToolUse and PostToolUseFailure,
// cover Bash alone, because they return build leases and nothing else. Giving them the gate's
// matcher would run a hook on every subagent spawn to discover there was nothing to return.
//
// Only the gate gets a timeout. It is the one that can WAIT (section 4.2); finish never
// parks, so the 30 s ceiling would be describing a case it does not have.
func pluginHooks() ([]byte, error) {
	hooks := map[string]any{}
	for _, w := range wantedHooks {
		inner := map[string]any{
			"type":    "command",
			"command": "${CLAUDE_PLUGIN_ROOT}/bin/" + installedBinaryName + " " + w.args,
		}
		// Set explicitly on the gate rather than inherited. Section 10.1 measured the
		// default at over 150 s with no established ceiling, which is not a number to
		// build a 20 s wait window on.
		if w.event == "PreToolUse" {
			inner["timeout"] = gateHookTimeout
		}
		entry := map[string]any{"hooks": []any{inner}}
		if w.matched() {
			entry["matcher"] = strings.Join(w.covers, "|")
		}
		hooks[w.event] = []any{entry}
	}
	return marshalSettings(map[string]any{"hooks": hooks})
}

// pluginMCP is .mcp.json: the advisory channel of design.md section 8, registered as a
// stdio server on the same one binary everything else runs from.
//
// THAT A SKILLS-DIR PLUGIN LOADS THIS FILE AT ALL WAS MEASURED, not assumed
// (hook-surface.md section 20). A plugin's MCP registration is a different component from
// its hooks, and section 15 had only ever measured hooks — so writing this on the strength
// of the two being "both plugin files" would have been the silent never-loads failure that
// section 10.1 exists to prevent, arriving by a third door.
//
// The server key is `governor`, and it is half of the tool's name in a session: Claude Code
// composes `mcp__plugin_<plugin>_<server>__` from the plugin name and this key and PREFIXES
// it onto the tool's own name, giving
// `mcp__plugin_build-governor_governor__governor__request_build` — measured in
// hook-surface.md section 20.5, stutter and all. Renaming either the plugin or this key
// renames the tool, and anything that allowlists it then breaks silently: the model simply
// reports it lacks permission, which reads like a server that failed to start.
func pluginMCP() ([]byte, error) {
	return marshalSettings(map[string]any{
		"mcpServers": map[string]any{
			"governor": map[string]any{
				"command": "${CLAUDE_PLUGIN_ROOT}/bin/" + installedBinaryName,
				"args":    []any{"mcp"},
			},
		},
	})
}

// commandFileName is the slash command's file, and its basename is HALF THE COMMAND'S NAME.
//
// Claude Code advertises a plugin command as `<manifest name>:<file basename>`, measured in
// hook-surface.md section 22.2 — so this file being called governor.md is what makes the
// command `/build-governor:governor`. Renaming it renames the command, silently, for everyone
// who has learned the old name.
const commandFileName = "governor.md"

// pluginCommand is commands/governor.md: the manual override surface of design.md section 9.1.
//
// IT IS A PROMPT, NOT AN ENTRY POINT. A command file is expanded into the model's context and
// cannot itself be the implementation, so every verb it names is a real subcommand of this
// binary and this file's job is only to run the right one. That is also what keeps the
// overrides usable from a script and from a second terminal, which is when a person most wants
// them.
//
// THREE THINGS IN IT ARE MEASURED RATHER THAN STYLISTIC, and each was wrong in the first draft
// of design.md section 9 (hook-surface.md section 22):
//
//   - `$ARGUMENTS`, never `$1`. Positional substitution is off by one — `$1` is the SECOND
//     word — and an out-of-range `$N` is left in the prompt as the literal text `$N`. A body
//     reading `$1` as the verb and `$2` as the number gets the number and the string "$2".
//   - The `!`-line starts at column zero. Inline, the construct is NOT executed and reaches
//     the model as literal backticked text — which in the probe produced a model reporting the
//     text of a command as that command's output. On the one surface whose value is that its
//     numbers are real, that is the failure worth engineering against.
//   - `allowed-tools` covers this binary, because without it the pre-execution is refused. The
//     refusal is the safe shape — the model is handed an error where the output would have
//     been, so it has nothing to invent from — but a `/governor status` that could never show
//     a status would be a command with no reason to exist.
//
// The bytes are a Go string rather than an embed because the file they mirror lives at the
// repository root, outside this package, and go:embed cannot reach up out of its own
// directory. TestTheShippedCommandMatchesTheRepository holds the two together, in the same way
// TestSectionNineNamesEveryStateFile holds section 9 to section 13.3: a copy nobody can check
// is how the first drift survives.
func pluginCommand() []byte { return []byte(commandMarkdown) }

// skillName is the bundled skill's directory, and the second half of the name a session sees:
// `build-governor:heavy-build`, prefixed with the MANIFEST name rather than the directory
// name and colon-separated (hook-surface.md section 21.2, answer 4).
const skillName = "heavy-build"

// skillFileName is fixed by Claude Code: a skill is a directory holding a SKILL.md.
const skillFileName = "SKILL.md"

// pluginSkill is skills/heavy-build/SKILL.md: the detail half of GOV-17's advice (design.md
// section 8).
//
// THE DESCRIPTION IS RESIDENT AND THE BODY IS NOT, measured in hook-surface.md section 21.2,
// and that is what decides what goes where. The body is read only after the model invokes the
// skill — after it has already decided to build — so it carries how to act on an answer, never
// the instruction to ask. The standing instruction is sessionStartAdvice, on SessionStart.
//
// A Go string mirroring a file at the repository root, for pluginCommand's reason; held equal to
// it by TestTheShippedSkillMatchesTheRepository.
func pluginSkill() []byte { return []byte(skillMarkdown) }

// gateHookTimeout bounds the gate hook, in seconds (design.md section 4.1).
//
// 30 s gives the 20 s wait_max headroom. It bounds the WAIT and not the failure path — the
// 100 ms connect deadline in section 4.4 is what protects a session from a wedged daemon.
const gateHookTimeout = 30

// statuslineRefreshInterval re-runs the status line on a timer, in seconds (GOV-B07).
//
// WHY THERE HAS TO BE ONE. Without this key Claude Code invokes the status line on events
// only — a new assistant message, a compact, a permission-mode change, a settings change.
// A session that has spawned a fan-out and is waiting for it produces no assistant message
// for as long as the fan-out lasts, so the command never runs and the line keeps showing
// what it captured BEFORE the spawns. On 2026-09-09 that rendered `0/4 slots` beside two
// subagents visibly running for the better part of a minute. The leases were correct and
// the daemon had counted them; the line simply had not been asked. A counter that goes
// blank during precisely the parallel stretches worth watching does not deliver what
// design.md section 9 claims for it.
//
// MEASURED, on this host (Claude Code 2.1.267, macOS/arm64, 8 logical cores, 2026-09-09,
// against a live daemon):
//
//	one invocation      4.32 ms CPU (2.53 user + 1.79 sys), 5.3 ms wall, 10.9 MB peak RSS
//	cache hit           p50 5.1 ms, p99 6.4 ms
//	cache miss          p50 5.7 ms, p99 6.7 ms  (full socket round trip to the daemon)
//
// WHAT THAT MEASUREMENT CHANGES. The socket round trip is ~0.6 ms of a ~5.7 ms call: nine
// tenths of the cost is starting a process at all. So statusline.json is not, as its own
// comment supposed, what makes a high call rate affordable — it barely dents the per-call
// cost. What it does is bound DAEMON round trips at one per second machine-wide however
// many sessions are open. Process spawns it cannot bound, and spawns are the cost, so the
// interval is what has to bound them, and it is chosen against spawns rather than against
// the round trip.
//
// WHY 2 SECONDS. Cost does not decide it. At N seconds and S sessions the machine pays
// S/N × 4.32 ms of CPU per second, forever, because the timer is a plain repeating
// setTimeout that idle sessions run too: at N=2 that is 2.2 ms/s per session, so twenty
// open sessions cost 4% of one core, 0.5% of this machine. Every interval from 1 s upward
// is affordable, which means the number has to be argued from what the line is for.
//
// Two things decide it. First, the cache TTL: at N=1 a lone session's timer fires exactly
// at the one-second expiry, so the cache alternates between hit and miss on a race and its
// behaviour is not stateable. The smallest interval strictly greater than the TTL makes it
// definite — a single session always reads through to the daemon, and concurrent sessions
// coalesce onto at most one round trip per second. Second, staleness as a person
// experiences it: worst case from a lease changing to the line showing it is the interval,
// plus Claude Code's 300 ms debounce, plus up to a second of cache, so 3.3 s at N=2. A
// fan-out worth watching lasts tens of seconds; being right within about three of them is
// watchable, and the next step up buys nothing for a second more of lag.
//
// WHY THIS IS A CONSTANT AND NOT CALIBRATED. GOV-25 has defaults come from the machine,
// and the measurement above is how that principle was applied here: it says the cost term
// does not bind. What binds is the one-second cache and human perception, and neither is a
// property of the host. A host where this stopped being true is a specific and checkable
// one — a spawn costing tens of milliseconds of CPU rather than four — so if `calibrate`
// ever measures the statusline, that is the threshold at which it should lengthen this
// rather than a reason to make every host carry a tuned number today.
const statuslineRefreshInterval = 2

// statusLineSetting is the settings.json value that wires up the status line.
func statusLineSetting(binary string) map[string]any {
	return map[string]any{
		"type":            "command",
		"command":         binary + " statusline",
		"refreshInterval": statuslineRefreshInterval,
	}
}

// ---------------------------------------------------------------------------
// install
// ---------------------------------------------------------------------------

// step is one thing install did or would do, for the report at the end.
//
// design.md section 13.2 requires install to "print exactly what it touched", and the
// distinction between touched and already-correct is the whole of idempotency: a second run
// prints the same lines with "unchanged" against every one of them and changes no bytes.
type step struct {
	path    string
	action  string // "created", "updated", "unchanged", "skipped"
	comment string
}

type installer struct {
	p     paths
	steps []step
	// changed is whether anything on disk actually moved. It gates the settings backup:
	// a backup written on a no-op run is a file the second run left behind, which is
	// exactly the idempotency failure this command is tested against.
	changed bool
	// binaryReplaced is whether this run renamed a NEW binary over the installed one.
	//
	// It is what tells an upgrade from a re-install, and it is taken from the digest rather
	// than from a version string on purpose: two development builds both call themselves
	// 0.0.0-dev and compare equal, so a version check alone would leave the old daemon
	// running for exactly the audience most likely to be upgrading — the person building it.
	binaryReplaced bool
	// statusNote says what install did with a status line it did not write (GOV-B69), for the
	// report. noStatusline is --no-statusline.
	statusNote   string
	noStatusline bool
}

func (in *installer) recordPair(path string, f func() (string, string)) {
	action, comment := f()
	in.record(path, action, comment)
}

func (in *installer) record(path, action, comment string) {
	in.steps = append(in.steps, step{path: path, action: action, comment: comment})
	if action != "unchanged" && action != "skipped" {
		in.changed = true
	}
}

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("governor install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "print what would change and write nothing")
	noDaemon := fs.Bool("no-daemon", false, "install the files but do not start the daemon")
	noProbe := fs.Bool("no-probe", false, "calibrate without the load probe; b_max keeps its stored value")
	noStatusline := fs.Bool("no-statusline", false, "leave settings.json's statusLine alone; embed `governor statusline` in your own instead")
	verbose := fs.Bool("verbose", false, "print every path touched, the calibration report and the full doctor report")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// detail is where everything only --verbose prints goes (GOV-B77). A successful install
	// used to print every path, a calibration report and a full doctor report: forty-odd lines
	// in which the one instruction that mattered, restart your open sessions, was easy to
	// miss. The default is now a summary read in one look. Errors still go to stderr in full,
	// the probe is still announced before it runs, and doctor's warnings and failures are
	// printed whatever the mode. --dry-run always prints the full list: it is what it is for.
	detail := io.Writer(io.Discard)
	if *verbose {
		detail = stdout
	}

	p, err := resolvePaths()
	if err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	in := &installer{p: p}

	// Read the settings file FIRST and refuse on anything unparseable, before creating a
	// single directory. Half an install is worse than none: it leaves files behind that the
	// user did not ask for and did not get told about, and uninstall is the only thing that
	// knows they are there.
	original, settings, err := loadSettings(p.settings)
	if err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		fmt.Fprintln(stderr, "Refusing to write. Fix or move that file and run this again.")
		return 1
	}

	self, err := selfPath()
	if err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}

	manifest, err := pluginManifest()
	if err != nil {
		fmt.Fprintf(stderr, "governor install: manifest: %v\n", err)
		return 1
	}
	hooks, err := pluginHooks()
	if err != nil {
		fmt.Fprintf(stderr, "governor install: hooks: %v\n", err)
		return 1
	}
	command := pluginCommand()
	skill := pluginSkill()
	mcp, err := pluginMCP()
	if err != nil {
		fmt.Fprintf(stderr, "governor install: mcp: %v\n", err)
		return 1
	}

	// Settings are merged into an in-memory copy first, so that --dry-run can report the
	// change without any of the write path running.
	//
	// --no-statusline leaves the key exactly as it is, ours or theirs (GOV-B69): the person
	// running it has said they will place the governor's segment themselves.
	settingsChanged, statusNote := false, ""
	if !*noStatusline {
		settingsChanged, statusNote = mergeStatusLine(settings, p.binary, func() (map[string]any, string) {
			prev, path, _ := previousStatusLine(p.settings, p.binary)
			m, _ := prev.(map[string]any)
			return m, path
		})
	}
	in.statusNote, in.noStatusline = statusNote, *noStatusline
	var settingsOut []byte
	if settingsChanged {
		if settingsOut, err = marshalSettings(settings); err != nil {
			fmt.Fprintf(stderr, "governor install: marshal settings: %v\n", err)
			return 1
		}
	}

	if *dryRun {
		in.planFile(p.manifest, manifest)
		in.planFile(p.hooks, hooks)
		in.planFile(p.mcp, mcp)
		in.planFile(p.command, command)
		in.planFile(p.skill, skill)
		in.planBinary(self)
		in.planSettings(settingsChanged)
		in.planLink()
		in.removeLegacyTree(true)
		in.report(stdout, "would")
		if settingsChanged {
			fmt.Fprintf(stdout, "\n--- %s ---\n", p.settings)
			stdout.Write(settingsOut)
		}
		return 0
	}

	if err := in.writeFile(p.manifest, manifest); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	// Seen BEFORE the hooks file is written, so the history can tell a first install from
	// an upgrade (GOV-B52, hookhistory.go).
	hooksBefore := observeHookFileBefore(p.hooks, p.plugin)
	if err := in.writeFile(p.hooks, hooks); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	// Never fatal: see recordHookHistory.
	if wrote, err := recordHookHistory(p.state, p.hooks, p.plugin, hooksBefore); err != nil {
		fmt.Fprintf(stderr, "governor install: hooks history (doctor will report affected sessions as unknown): %v\n", err)
	} else if wrote {
		in.record(filepath.Join(p.state, hookHistoryFile), "updated", "when each set of hooks was installed")
	}
	if err := in.writeFile(p.command, command); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	if err := in.writeFile(p.skill, skill); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	if err := in.writeFile(p.mcp, mcp); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	if err := in.installBinary(self); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}
	// Which route this install came from, so the daemon can follow brew upgrade (GOV-B72).
	in.recordUpgradeSource(self, *noStatusline)
	// After the new tree is complete, so there is no moment with neither. Removing the old
	// binary does not disturb a daemon running from it: the inode outlives the name, and the
	// replace path below restarts the daemon from the new one.
	in.removeLegacyTree(false)
	if settingsChanged {
		// Back up before touching it, and only when there is something to back up. The
		// backup is timestamped so that a second install after a manual edit cannot
		// silently overwrite the record of what was there first.
		if len(original) > 0 {
			backup := backupName(p.settings, time.Now())
			if err := os.WriteFile(backup, original, 0o600); err != nil {
				fmt.Fprintf(stderr, "governor install: write backup: %v\n", err)
				return 1
			}
			in.record(backup, "created", "backup of your settings, restored by uninstall")
		}
		if err := writeAtomic(p.settings, settingsOut); err != nil {
			fmt.Fprintf(stderr, "governor install: write settings: %v\n", err)
			return 1
		}
		in.record(p.settings, "updated", in.statusComment())
	} else {
		in.recordPair(p.settings, in.unchangedSettings)
	}
	if err := in.installLink(); err != nil {
		fmt.Fprintf(stderr, "governor install: %v\n", err)
		return 1
	}

	in.report(detail, "")

	if *noDaemon {
		fmt.Fprintln(detail, "\ndaemon not started (--no-daemon)")
	} else {
		// A daemon that would not start is not hidden by this: doctor's daemon check fails on
		// it, and failures print in either mode.
		startDaemon(p, in.binaryReplaced, detail, stderr)
	}

	// CALIBRATE BEFORE DOCTOR, NOT AFTER, so that the verification at the end of install sees
	// the config this install wrote rather than the absence of one. It is also the last thing
	// that touches the machine, which is what "runs automatically at the end of install"
	// means: every file is in place and the daemon is up, so a calibration measuring this
	// host measures the machine as the governor will actually find it.
	calibrateDuringInstall(*noProbe, stdout, detail, stderr)
	if !*noDaemon {
		// The daemon above loaded whatever config was on disk BEFORE that calibration. Before
		// GOV-44 it read the file only at startup, so every install left it serving the
		// previous calibration — on 2026-10-31, run-queue cut 4.81 with 5.02 on disk. It now
		// reloads on its next tick; this confirms it did before doctor looks.
		refreshDaemonConfig(p, detail, stderr)
	}

	// The hooks are read when a session starts, so a session already running is not
	// governed yet. Saying so is the difference between "it does not work" and "restart".
	//
	// In the short summary this line and doctor's restart line would say the same thing
	// twice, so only one of them is printed: doctor's, which names the sessions it found
	// ungoverned, whenever doctor runs; this one under --no-daemon, where doctor does not.
	hist, _ := readHookHistory(p.state)
	notice := openSessionsNoticeFrom(hist, gateHooksInstalledAt(), signals.LiveSessions)

	if *verbose {
		fmt.Fprintln(stdout, "\nRemove it with: governor uninstall")
		fmt.Fprintln(stdout, notice)
	}

	if *noDaemon {
		// Not verified, and saying so beats printing a report whose daemon-dependent
		// checks were always going to fail. --no-daemon asks for half an install on
		// purpose, and doctor cannot tell that apart from a broken one.
		if *verbose {
			fmt.Fprintln(stdout, "\nNot verified, because the daemon was not started. Check it with: governor doctor")
			return 0
		}
		fmt.Fprintf(stdout, "\ngovernor %s installed. The daemon was not started (--no-daemon).\n", binaryVersion)
		fmt.Fprintln(stdout, notice)
		fmt.Fprintln(stdout, "\nNot verified, because the daemon was not started. Check it with: governor doctor")
		fmt.Fprintln(stdout, "Remove it with: governor uninstall")
		return 0
	}
	if *verbose {
		return verifyInstall(stdout, stderr)
	}
	return verifyInstallShort(stdout, notice)
}

// calibrateDuringInstall measures this host and writes its constants, as part of install.
//
// IT CANNOT FAIL THE INSTALL, and that is the whole of its error handling. Every number it
// writes has a compiled-in default that works — that is the rule design.md section 13.4 states
// for every config key, and it is what makes an upgrade a non-event. So a calibration that
// cannot run leaves a governor that runs on the shipped constants, which is strictly better
// than an install that refuses to complete because a load average was unreadable. The exit
// code is deliberately discarded rather than propagated.
//
// The banner is printed first because the probe is about four seconds of full load and the
// story's trap is explicit that an installer which pegs someone's CPU without warning is a bad
// first impression. `calibrate` announces the probe itself as well; this line is what explains
// why an install is suddenly busy.
//
// THE ANNOUNCEMENT IS PRINTED IN BOTH MODES (GOV-B77). Only the report after it is --verbose:
// the banner and calibrate's own line before the probe go to stdout whatever detail is.
func calibrateDuringInstall(noProbe bool, stdout, detail, stderr io.Writer) {
	fmt.Fprintln(stdout)
	fmt.Fprintln(detail, "--- governor calibrate ---")
	fmt.Fprintln(stdout, "Measuring this machine so its limits come from your hardware, not from ours.")
	var args []string
	if noProbe {
		args = []string{"--no-probe"}
	}
	calibrateCommand(args, stdout, detail, stderr, false, true)
}

// verifyInstall ends the install by running doctor and printing its findings (GOV-22).
//
// An install that wrote every file and started a daemon can still be a machine that governs
// nothing: a stale binary earlier on the PATH, a matcher that does not cover the real tool
// name, a socket owned by another user. Every one of those is a check doctor already makes,
// and the cost of not making it here is that the first evidence is an ungoverned fan-out,
// hours later, in a session where nobody is reading an installer's output.
//
// The exit code is doctor's, so install.sh — and anything else scripting this — fails on a
// bad install instead of reporting success and leaving it to be found later. It is not
// reached under --no-daemon, which is the one case where a failing daemon check means the
// user got what they asked for.
func verifyInstall(stdout, stderr io.Writer) int {
	fmt.Fprintln(stdout, "\n--- governor doctor ---")
	d := &diagnosis{}
	d.run()
	open := d.acceptSessionsOpenBeforeInstall()
	code := d.report(stdout)
	// restart is said last, after every other closing line, because it is the one thing left
	// for the person to do and the last line is the one that gets read.
	restart := func() {
		if len(open) > 0 {
			fmt.Fprintf(stdout, "\nRestart %s to govern %s.\n"+
				"Hooks are bound when a session starts, so an open session never picks them up;\n"+
				"nothing else needs fixing.\n",
				pluralSessions(open), pronounFor(open))
		}
	}
	if code == 0 {
		if len(open) > 0 {
			fmt.Fprintln(stdout, "\nThe install is complete.")
			restart()
		}
		return 0
	}
	// A check that could not verify is not a failed install, and install must not exit
	// non-zero for one (GOV-30). It is the EXPECTED state of a fresh install: the spawn
	// surface is confirmed by watching a real spawn go past the gate, and nothing has spawned
	// anything yet at the moment install finishes. Failing here would make every first run of
	// install.sh report a broken machine, which is how a red line comes to mean nothing.
	if code == doctorExitUnverified {
		fmt.Fprintln(stdout, "\nThe install is complete. One or more checks above could not confirm")
		fmt.Fprintln(stdout, "themselves — each says what it could not see and what, if anything, to do")
		fmt.Fprintln(stdout, "about it. On most machines the spawn check settles the first time you")
		fmt.Fprintln(stdout, "run a subagent. Re-run: governor doctor")
		restart()
		return 0
	}
	fmt.Fprintln(stdout, "\nThe files are installed, but this machine is not governing anything yet.")
	fmt.Fprintln(stdout, "Fix what is named above, then run: governor doctor")
	return code
}

// verifyInstallShort is verifyInstall for the default summary (GOV-B77): the same diagnosis
// and the same exit code, printed as what a person reads in one look.
//
// Passing checks are not printed. Anything that needs a person is, in doctor's own format and
// with its fix: a warning, a check that could not verify, and above all a failure, which is
// why a broken install needs no --verbose to be diagnosed. The sessions finding that
// acceptSessionsOpenBeforeInstall turned into a warning is left out of that list, because the
// Next line names the same sessions with the same fix, and saying it twice is the noise this
// story exists to remove. notice is install's open-sessions line, printed as Next only when
// doctor named nothing to restart, so the summary carries one of the two and never both.
func verifyInstallShort(stdout io.Writer, notice string) int {
	d := &diagnosis{}
	d.run()
	open := d.acceptSessionsOpenBeforeInstall()
	code := d.report(io.Discard)
	// Unverified checks are named on one line rather than printed in full: on a fresh install
	// the spawn check is always one of them (GOV-30), so in full they would be the same lines
	// on every install, and doctor prints each with its reason. Warnings and failures print
	// in full.
	var problems []finding
	var unconfirmed []string
	for _, f := range d.findings {
		switch {
		case len(open) > 0 && f.name == "sessions":
		case f.state == unverified:
			unconfirmed = append(unconfirmed, f.name)
		case f.state == warn || f.state == fail:
			problems = append(problems, f)
		}
	}
	printProblems := func() {
		if len(problems) > 0 {
			fmt.Fprintln(stdout)
			for _, f := range problems {
				printFinding(stdout, f)
			}
		}
		if len(unconfirmed) > 0 {
			fmt.Fprintf(stdout, "\nNot confirmed yet: %s. That is normal on a fresh install;\n"+
				"governor doctor says what each is waiting for.\n", joinClauses(unconfirmed))
		}
	}
	if code != 0 && code != doctorExitUnverified {
		fmt.Fprintf(stdout, "\ngovernor %s: the files are installed, but this machine is not governing anything yet.\n", binaryVersion)
		printProblems()
		fmt.Fprintln(stdout, "\nFix what is named above, then run: governor doctor")
		fmt.Fprintln(stdout, "Remove it with: governor uninstall")
		fmt.Fprintln(stdout, "Every check and every path touched: governor install --verbose")
		return code
	}
	fmt.Fprintf(stdout, "\ngovernor %s installed.\n", binaryVersion)
	printProblems()
	fmt.Fprintln(stdout)
	if len(open) > 0 {
		// Counted as well as named, so two sessions in one directory still read as two.
		who := pluralSessions(open)
		if len(open) > 1 {
			who = fmt.Sprintf("the %d%s", len(open), strings.TrimPrefix(who, "the"))
		}
		fmt.Fprintf(stdout, "Next:     restart %s to govern %s (hooks load when a session starts).\n",
			who, pronounFor(open))
	} else {
		// doctor named no session to restart, which is not the same as every session being
		// governed: on a host with no session registry it cannot see them at all. The notice
		// is then the one source with something to say, so it is the one printed.
		fmt.Fprintln(stdout, "Next:     "+strings.ReplaceAll(notice, "\n", "\n          "))
	}
	fmt.Fprintln(stdout, "Check:    governor doctor")
	fmt.Fprintln(stdout, "Remove:   governor uninstall")
	fmt.Fprintln(stdout, "Details:  governor install --verbose lists every path touched and both reports")
	// A check that could not verify is not a failed install (GOV-30): exit 0, as verifyInstall.
	return 0
}

// acceptSessionsOpenBeforeInstall restates the sessions check's failure as a warning when
// every session it failed on was already open before the gate existed on this machine, and
// returns those sessions. It returns nil, and changes nothing, otherwise.
//
// GOV-B70. Most people install with Claude Code open, and every session open at that moment
// started before the hooks did. doctor fails on such a session, and standalone it is right
// to: the session is ungoverned and a restart is the fix (GOV-29). But straight after install
// it is not a fault in the install. Those sessions could not have loaded hooks that did not
// exist yet, so install, and install.sh which execs it, exiting 1 told every such person
// that "this machine is not governing anything yet" over a working install. Measured
// 2026-12-02 in a scratch HOME with one session open: exit 1.
//
// Only govNeverLoaded qualifies. A session that started after the hooks and never
// registered (govHookNeverArrived) is a hook that should have fired and did not, which is a
// real fault on any run, install included, and keeps the failure. So does any other failing
// check: this touches the sessions finding and nothing else, so a broken install still exits
// non-zero, with the pre-install sessions shown as the warning they now are.
//
// The rest of the diagnosis is not loosened. doctor run on its own never calls this.
func (d *diagnosis) acceptSessionsOpenBeforeInstall() []sessionVerdict {
	if len(d.ungoverned) == 0 {
		return nil
	}
	for _, v := range d.ungoverned {
		if v.gov != govNeverLoaded {
			return nil
		}
	}
	for i := range d.findings {
		f := &d.findings[i]
		if f.name != "sessions" || f.state != fail {
			continue
		}
		f.state = warn
		f.fix = fmt.Sprintf("restart %s to govern %s — %s opened before this install, so %s could not have loaded the hooks",
			pluralSessions(d.ungoverned), pronounFor(d.ungoverned), wasWere(d.ungoverned), pronounFor(d.ungoverned))
		return d.ungoverned
	}
	return nil
}

func pronounFor(v []sessionVerdict) string {
	if len(v) == 1 {
		return "it"
	}
	return "them"
}

func wasWere(v []sessionVerdict) string {
	if len(v) == 1 {
		return "it was"
	}
	return "they were"
}

// planFile records what writeFile would do, without doing it.
func (in *installer) planFile(path string, want []byte) {
	if same, _ := fileHasContent(path, want); same {
		in.record(path, "unchanged", "")
		return
	}
	if _, err := os.Stat(path); err == nil {
		in.record(path, "updated", "")
		return
	}
	in.record(path, "created", "")
}

func (in *installer) planBinary(self string) {
	if same, _ := sameContent(self, in.p.binary); same {
		in.record(in.p.binary, "unchanged", "")
		return
	}
	in.record(in.p.binary, "created", "copy of "+self)
}

func (in *installer) planSettings(changed bool) {
	if !changed {
		in.recordPair(in.p.settings, in.unchangedSettings)
		return
	}
	if _, err := os.Stat(in.p.settings); err == nil {
		in.record(backupName(in.p.settings, time.Now()), "created", "backup of your settings")
	}
	in.record(in.p.settings, "updated", in.statusComment())
}

// statusComment is the report's line for a statusLine install changed. It says when a status
// line of the user's was kept, because that is the change a person would otherwise not expect.
func (in *installer) statusComment() string {
	if in.statusNote != "" {
		return "statusLine: " + in.statusNote
	}
	return "statusLine"
}

// unchangedSettings is the report's line for a settings file install did not touch.
func (in *installer) unchangedSettings() (string, string) {
	if in.noStatusline {
		return "skipped", "statusLine left as it is (--no-statusline)"
	}
	return "unchanged", "statusLine already points here"
}

func (in *installer) planLink() {
	dir := filepath.Dir(in.p.link)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		in.record(in.p.link, "skipped", dir+" does not exist")
		return
	}
	if other := in.otherGovernorOnPath(); other != "" {
		if target, err := os.Readlink(in.p.link); err == nil && target == in.p.binary {
			in.record(in.p.link, "removed", "it shadowed "+other+", which is already on your PATH")
			return
		}
		in.record(in.p.link, "skipped", "`governor` is already on your PATH at "+other)
		return
	}
	if target, err := os.Readlink(in.p.link); err == nil && target == in.p.binary {
		in.record(in.p.link, "unchanged", "")
		return
	}
	if _, err := os.Lstat(in.p.link); err == nil {
		in.record(in.p.link, "skipped", "something else is already there")
		return
	}
	in.record(in.p.link, "created", "→ "+in.p.binary)
}

// writeFile writes want to path, and does nothing at all when the bytes already match.
//
// Doing nothing is the point. Rewriting a file with identical content still changes its
// mtime, and "install twice changes nothing the second time" is a promise about the machine
// rather than about the file's contents.
func (in *installer) writeFile(path string, want []byte) error {
	if same, err := fileHasContent(path, want); err != nil {
		return err
	} else if same {
		in.record(path, "unchanged", "")
		return nil
	}
	existed := false
	if _, err := os.Stat(path); err == nil {
		existed = true
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := writeAtomic(path, want); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if existed {
		in.record(path, "updated", "")
	} else {
		in.record(path, "created", "")
	}
	return nil
}

// installBinary copies the running executable into the plugin.
//
// NEVER a copy onto the existing file. design.md section 13.4 measured this: on macOS, `cp`
// over a running binary invalidates its code signature and the kernel then SIGKILLs every
// subsequent execution — exit 137, no output, no error anywhere. During an upgrade that
// would land on every hook of every live session at once, and a process killed by a signal
// cannot exit 0 however carefully it is written, so the fail-open guarantee goes with it.
// Writing a sibling and renaming over the old name swaps a directory entry and leaves
// running processes on the old inode.
func (in *installer) installBinary(self string) error {
	if same, err := sameContent(self, in.p.binary); err != nil {
		return err
	} else if same {
		in.record(in.p.binary, "unchanged", "")
		return nil
	}
	if self == in.p.binary {
		// Nothing to copy and nothing to compare: this IS the installed binary, being run
		// from its final home. sameContent only reported otherwise if it could not read it.
		in.record(in.p.binary, "unchanged", "")
		return nil
	}

	src, err := os.Open(self)
	if err != nil {
		return fmt.Errorf("open %s: %w", self, err)
	}
	defer src.Close()

	dir := filepath.Dir(in.p.binary)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, installedBinaryName+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp binary: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)

	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return fmt.Errorf("copy binary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close binary: %w", err)
	}
	if err := os.Chmod(name, 0o755); err != nil {
		return fmt.Errorf("chmod binary: %w", err)
	}
	if err := os.Rename(name, in.p.binary); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	// A new binary is on disk, so any daemon still running is the OLD one. The rename left
	// it on the old inode by design (section 13.4) — it keeps running, correctly signed, and
	// keeps the socket. Replacing it is startDaemon's job and this is how it is told.
	in.binaryReplaced = true
	in.record(in.p.binary, "created", "copy of "+self)
	return nil
}

// installLink puts `governor` on the user's PATH, when there is somewhere obvious to put it.
//
// ~/.local/bin is created by nothing here. A directory conjured into a user's home so that
// our symlink has somewhere to live is a directory uninstall would have to decide whether to
// remove, and removing a standard PATH directory because we made it is worse than the
// convenience is worth. When it is absent the report says so and names the full path
// instead, which still works.
//
// Something else already at that name is left strictly alone. It is far more likely to be
// another tool than a stale link of ours, and the failure mode of guessing wrong is
// deleting a binary the user depends on.
//
// THE LINK IS WRITTEN ONLY WHEN NO OTHER `governor` IS ON PATH (GOV-45). It exists to put
// the command on PATH for the install.sh route, whose binary runs from a temp directory and
// is gone a moment later. On the brew route `governor` is already on PATH, and a link in
// ~/.local/bin — earlier on PATH than /opt/homebrew/bin on most machines — shadows it. That is
// what the real v0.1.2 upgrade hit (design.md section 13.4): `brew upgrade` replaced the brew
// binary, bare `governor install` resolved to the link, ran the OLD hooked copy, reported
// every path unchanged and left the old daemon running. A convenience that makes upgrades
// silently do nothing is not a convenience.
//
// So when another `governor` is on PATH the link is not written, and a link that is exactly
// ours (pointing at the hooked binary, the one uninstall would remove) is retired: an earlier
// install wrote it, and it is the thing doing the shadowing. Anything else at the name is
// still left strictly alone.
func (in *installer) installLink() error {
	dir := filepath.Dir(in.p.link)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		in.record(in.p.link, "skipped", dir+" does not exist, so `governor` is not on your PATH")
		return nil
	}
	if other := in.otherGovernorOnPath(); other != "" {
		if target, err := os.Readlink(in.p.link); err == nil && target == in.p.binary {
			if err := os.Remove(in.p.link); err != nil {
				return fmt.Errorf("remove %s: %w", in.p.link, err)
			}
			in.record(in.p.link, "removed", "it shadowed "+other+", which is already on your PATH")
			return nil
		}
		in.record(in.p.link, "skipped", "`governor` is already on your PATH at "+other)
		return nil
	}
	if target, err := os.Readlink(in.p.link); err == nil {
		if target == in.p.binary {
			in.record(in.p.link, "unchanged", "")
			return nil
		}
		if !strings.Contains(filepath.Base(target), "governor") {
			in.record(in.p.link, "skipped", "already links to "+target)
			return nil
		}
		// Ours, pointing somewhere stale — an install that moved. Replace it.
		if err := os.Remove(in.p.link); err != nil {
			return fmt.Errorf("replace %s: %w", in.p.link, err)
		}
	} else if _, err := os.Lstat(in.p.link); err == nil {
		in.record(in.p.link, "skipped", "something else is already at that name")
		return nil
	}
	if err := os.Symlink(in.p.binary, in.p.link); err != nil {
		return fmt.Errorf("link %s: %w", in.p.link, err)
	}
	in.record(in.p.link, "created", "→ "+in.p.binary)
	return nil
}

// otherGovernorOnPath is the first executable `governor` on PATH that is neither our link nor
// the hooked binary itself, or "" when there is none.
//
// Our link is excluded by name, and by resolving to the hooked binary, so a PATH that spells
// ~/.local/bin two ways still finds nothing. The hooked binary is excluded by file identity, NOT by
// content: right after a brew install the hooked copy has exactly the brew binary's bytes,
// and it is the brew binary that must be found.
func (in *installer) otherGovernorOnPath() string {
	link := filepath.Clean(in.p.link)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || !filepath.IsAbs(dir) {
			// A relative PATH entry depends on the directory install happened to be run
			// from, which is no basis for a decision about the user's machine.
			continue
		}
		cand := filepath.Join(dir, "governor")
		if filepath.Clean(cand) == link || sameFile(cand, in.p.binary) {
			continue
		}
		fi, err := os.Stat(cand)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			continue
		}
		return cand
	}
	return ""
}

// report prints one line per path, aligned, with verb prefixed for --dry-run.
func (in *installer) report(w io.Writer, verb string) {
	labels := make([]string, len(in.steps))
	width := 0
	for i, s := range in.steps {
		labels[i] = s.action
		if verb != "" {
			labels[i] = verb + " " + s.action
		}
		if n := len(labels[i]); n > width {
			width = n
		}
	}
	for i, s := range in.steps {
		fmt.Fprintf(w, "%-*s  %s", width, labels[i], short(s.path))
		if s.comment != "" {
			fmt.Fprintf(w, "  (%s)", s.comment)
		}
		fmt.Fprintln(w)
	}
}

// startDaemon brings up a daemon of THIS binary, replacing a stale one if it has to.
//
// A failure to start is reported and is NOT fatal to the install. Every hook fails open
// against an unreachable daemon (invariant 8), so the machine is ungoverned rather than
// broken, and telling someone their install failed when the files are correctly in place
// would send them to undo the wrong thing. doctor is what reports it afterwards.
//
// THE REPLACE PATH IS THE UPGRADE PATH, and leaving it out is how an upgrade half-lands.
// section 13.4 requires the new binary to arrive by rename(2), which deliberately leaves the
// running daemon on the old inode — so after an upgrade the process holding the socket is
// still the old one, and it stays that way until something stops it. If that daemon speaks a
// different protocol version, every gate on the machine then fails open for as long as it
// lives: ungoverned, silently, with a correct-looking install behind it.
//
// So "a daemon is answering" is not the question. The question is whether the daemon
// answering is THIS one, and there are two independent ways to be sure it is not: install
// just wrote a new binary (replaced), or the daemon says it is something else (inspect).
// Neither subsumes the other — the digest catches an upgrade between two builds that call
// themselves the same version, and the interrogation catches a stale daemon left behind by
// an EARLIER install, where the binary on disk is already correct and unchanged.
//
// Idempotency survives this. A second install of the same binary finds a daemon that matches
// on both counts and leaves it alone, which is what TestInstallTwiceChangesNothingTheSecondTime
// requires: replacing a healthy daemon would drop every live lease for no reason.
// refreshDaemonConfig makes sure the running daemon is on the config install just wrote.
//
// It WAITS rather than restarts, because a daemon of this build reloads config.json on its
// next sampling tick (daemon.reloadConfig) — so the ordinary outcome is that it catches up
// within a second and nothing is replaced, which keeps a second install a no-op for the
// daemon. Only a daemon that is still not running the config on disk after configReloadWait
// is replaced, and the reason is printed: that is a daemon that cannot reload, and leaving it
// would leave install's own doctor reporting a stale calibration.
func refreshDaemonConfig(p paths, stdout, stderr io.Writer) {
	endpoint, err := transport.DefaultEndpoint()
	if err != nil || !daemonAnswers(endpoint) {
		return
	}
	deadline := time.Now().Add(configReloadWait)
	for {
		if inspectDaemon(endpoint, p.binary).current {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	startDaemon(p, false, stdout, stderr)
}

// configReloadWait is how long install and calibrate give a running daemon to pick up a new
// config.json: three sampling ticks, so one slow tick does not cost a restart.
const configReloadWait = 3 * sampleInterval

func startDaemon(p paths, replaced bool, stdout, stderr io.Writer) {
	endpoint, err := transport.DefaultEndpoint()
	if err != nil {
		fmt.Fprintf(stderr, "governor install: resolve endpoint: %v\n", err)
		return
	}
	if daemonAnswers(endpoint) {
		state := inspectDaemon(endpoint, p.binary)
		if !replaced && state.current {
			fmt.Fprintf(stdout, "\ndaemon already running on %s\n", endpoint)
			return
		}
		why := state.why
		if replaced {
			// The digest is the stronger evidence and it is worth saying so: it is true even
			// when the daemon reports the very same version this binary does.
			why = "a new binary was installed"
		}
		fmt.Fprintf(stdout, "\nreplacing the running daemon on %s (%s)\n", endpoint, why)
		// In-flight leases are lost, and that is correct rather than merely tolerable: a
		// lease is a reservation, not a resource the agent holds, so no running agent is
		// harmed by losing one. The reaper collects what the restart orphans, and every gate
		// that meets the gap fails open.
		stopDaemon(p, "install", stdout, stderr)
		if daemonAnswers(endpoint) {
			// It would not let go. Starting a second daemon now would either fail to bind or,
			// worse, race the old one for the socket — so this stops and says so, leaving a
			// working older daemon in place rather than two half-bound ones.
			fmt.Fprintf(stderr, "governor install: the daemon on %s did not stop; "+
				"the old version is still running. Stop it by hand and re-run: governor install\n", endpoint)
			return
		}
	}
	if err := os.MkdirAll(p.state, 0o700); err != nil {
		fmt.Fprintf(stderr, "governor install: create %s: %v\n", p.state, err)
		return
	}
	logPath := filepath.Join(p.state, daemonLogFile)
	logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(stderr, "governor install: open %s: %v\n", logPath, err)
		return
	}
	defer logFile.Close()

	cmd := exec.Command(p.binary, "daemon")
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Setsid detaches it from this process group, so that closing the terminal that ran
	// install does not signal the daemon. It is a long-lived process that outlives the
	// command that started it, which is the whole point of starting it here.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "governor install: start daemon: %v\n", err)
		return
	}
	_ = cmd.Process.Release()

	deadline := time.Now().Add(daemonStartTimeout)
	for time.Now().Before(deadline) {
		if daemonAnswers(endpoint) {
			fmt.Fprintf(stdout, "\nstarted the daemon on %s (log: %s)\n", endpoint, logPath)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Not a claim that it failed — only that it has not answered yet, which is what was
	// actually observed. The log is where the reason is.
	fmt.Fprintf(stdout, "\ndaemon started but has not answered on %s within %s; see %s\n",
		endpoint, daemonStartTimeout, logPath)
}

// daemonState is what install could learn about the daemon holding the socket.
type daemonState struct {
	// current is true only on positive proof that the daemon is this binary at this
	// protocol version. Every uncertainty resolves to false.
	current bool
	// why states what it is instead, in the words the install report prints. Empty when
	// current.
	why string
}

// inspectDaemon asks the daemon on the endpoint what it is.
//
// It fails toward "not current" in every ambiguous case, which is the opposite of the
// direction the gate fails and is right for the same underlying reason. The gate's mistake
// costs an ungoverned spawn; this one costs a daemon restart, and a restart is cheap — it
// drops reservations, not work. Guessing the other way leaves a stale daemon on the socket
// for the rest of its life, which is the defect this whole path exists to close.
//
// installed is the binary install would start a daemon from. Its digest is compared with the
// build the daemon reports (GOV-43): the version comparison alone passed a daemon of another
// build reporting the same version, which is every pair of development builds and every
// local build made after a release.
func inspectDaemon(endpoint, installed string) daemonState {
	ctx, cancel := context.WithTimeout(context.Background(), daemonInspectTimeout)
	defer cancel()

	conn, err := transport.Dial{}.Dial(ctx, endpoint)
	if err != nil {
		return daemonState{why: "it is not answering"}
	}
	defer conn.Close()
	inspectDeadline := time.Now().Add(daemonInspectTimeout)
	_ = conn.SetDeadline(inspectDeadline)

	req, err := encodeRequest(statusRequest{V: protocolVersion, Op: "status", Principal: localPrincipal(), Client: "install"}, inspectDeadline)
	if err != nil {
		return daemonState{why: "its version could not be read"}
	}
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return daemonState{why: "its version could not be read"}
	}

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return daemonState{why: "it did not answer a status request"}
	}
	var reply struct {
		V             int           `json:"v"`
		Reason        string        `json:"reason"`
		BinaryVersion string        `json:"binary_version"`
		Build         string        `json:"build"`
		Ceiling       int           `json:"ceiling"`
		Config        *loadedConfig `json:"config"`
	}
	if err := json.Unmarshal([]byte(line), &reply); err != nil {
		return daemonState{why: "its answer could not be parsed"}
	}
	if reply.V != protocolVersion || reply.Reason == "unsupported_version" {
		// Either half of this is the upgrade case: a daemon of another version answers in
		// its own "v", and one that recognises the mismatch says so outright.
		return daemonState{why: fmt.Sprintf("it speaks protocol v%d, this binary speaks v%d", reply.V, protocolVersion)}
	}
	if reply.BinaryVersion == "" {
		// No binary_version at all: a daemon older than the field itself, so certainly not
		// this binary however its protocol compares.
		return daemonState{why: "it predates this binary"}
	}
	if reply.BinaryVersion != binaryVersion {
		return daemonState{why: fmt.Sprintf("it is version %s, this binary is %s", reply.BinaryVersion, binaryVersion)}
	}
	if reply.Build == "" {
		// Same version string, no build field: a daemon from before GOV-43, which is older
		// than this binary whatever version it calls itself. This is the 2026-10-31 case —
		// a 0.0.0-dev daemon 40 days old answering exactly like a current one.
		return daemonState{why: "it predates build reporting, so it is an older build"}
	}
	if reply.Build == buildUnknown {
		return daemonState{why: "it could not say which build it is"}
	}
	want, err := digest(installed)
	if err != nil {
		return daemonState{why: fmt.Sprintf("the installed binary could not be read (%v)", err)}
	}
	if reply.Build != want {
		return daemonState{why: fmt.Sprintf("it is build %s, the installed binary is build %s",
			shortBuild(reply.Build), shortBuild(want))}
	}
	// The same binary can still be running the wrong numbers: a daemon that read its config
	// from another path, or one that has not (yet) reloaded what calibrate wrote (GOV-44).
	// The predicate is doctor's, so the "fix: governor install" that doctor prints for a
	// drifted daemon is one this clears. A same-build daemon always reports its config, so
	// a nil here is not a case to judge.
	if reply.Config != nil {
		if path, disk, found, err := readDiskConfig(); err == nil {
			if why := calibrationDrift(reply.Config, reply.Ceiling, path, disk, found); why != "" {
				return daemonState{why: why}
			}
		}
	}
	return daemonState{current: true}
}

// daemonInspectTimeout bounds the whole status exchange above.
//
// Short, because a daemon too busy to answer within it is one an install should replace
// anyway, and because install must not hang on a wedged daemon any more than a gate must.
const daemonInspectTimeout = 2 * time.Second

// daemonAnswers reports whether something is listening on the endpoint.
//
// A connect and an immediate close. It does not ask for status: this is called in a poll
// loop and the question is whether the socket is bound, not whether the answer is good —
// doctor is the command that judges the answer.
func daemonAnswers(endpoint string) bool {
	path := strings.TrimPrefix(endpoint, "unix://")
	c, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// ---------------------------------------------------------------------------
// uninstall
// ---------------------------------------------------------------------------

func runUninstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("governor uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	purge := fs.Bool("purge", false, "also remove the governor's state: config, samples and the plugin data directory")
	keepBackup := fs.Bool("keep-backup", false, "leave the settings backup file in place")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	p, err := resolvePaths()
	if err != nil {
		fmt.Fprintf(stderr, "governor uninstall: %v\n", err)
		return 1
	}
	un := &installer{p: p}

	// The daemon first. It holds the socket and would rewrite the pid file underneath the
	// removal that follows, and a daemon left running after uninstall is the one piece of
	// residue a user cannot see in a directory listing.
	stopDaemon(p, "uninstall", stdout, stderr)

	if err := un.restoreSettings(*keepBackup); err != nil {
		fmt.Fprintf(stderr, "governor uninstall: %v\n", err)
		return 1
	}
	un.removeLink()
	un.removeTree(p.plugin)
	un.removeLegacyTree(false)
	un.removeStateFiles()
	// ~/.claude/skills exists only because install put a plugin in it, and on a machine
	// that had no settings file ~/.claude exists only because install wrote one. Both are
	// removed ONLY if they are empty — os.Remove refuses otherwise, which is exactly the
	// test and is why this cannot take a directory the user is using.
	un.pruneEmpty(filepath.Dir(p.plugin), filepath.Dir(p.settings))
	if *purge {
		un.removeTree(p.state)
		un.removeTree(p.data)
		// ${CLAUDE_PLUGIN_DATA} is named after the route the plugin loaded by, so a machine
		// that also used the marketplace entry has its config and marker in a second place.
		un.removeTree(marketplaceDataDir(p.home))
		un.removeTree(legacyDataDir(p.home))
	}

	un.report(stdout, "")
	// The marketplace registration is Claude Code's, in files this does not own, so it is
	// named rather than removed. The old command source is inert once the tree is gone —
	// plugin-path finds nothing and exits non-zero — but the git copy (GOV-B71) is not: its
	// shim downloads its own binary at the next session start and keeps governing, so a
	// person who meant to remove the governor has to be told that in so many words.
	if regs, err := pluginRegistrations(p.home); err == nil {
		for _, r := range regs {
			fmt.Fprintf(stdout, "\nStill registered with Claude Code: %s. Remove it with: claude plugin uninstall %s\n",
				r.id, r.id)
			if r.isOurGitCopy() {
				fmt.Fprintln(stdout, "Until you do, that plugin downloads its own governor binary at the next session start and keeps governing.")
			}
		}
	}
	if !*purge {
		fmt.Fprintf(stdout, "\nState kept: %s and %s. Remove them too with: governor uninstall --purge\n",
			short(p.state), short(p.data))
		// The trace log by name and size, because "state" undersells it: it is the one file
		// here that can be large, and an uninstall is the moment people look (GOV-B26).
		if kept := keptTraceLog(); kept != "" {
			fmt.Fprintf(stdout, "Trace log kept: %s.\n", kept)
		}
	}
	return 0
}

// restoreSettings takes the statusLine key back out.
//
// Surgically rather than by restoring the backup wholesale, because a wholesale restore
// would destroy anything the user added to settings.json since install. It then compares
// the result against the backup and, when nothing else changed, writes the backup's
// original bytes — so the ordinary case is byte-identical, formatting and key order
// included, and not merely equivalent. Go's json encoder reorders map keys, so without this
// an install-then-uninstall would leave a file that parses the same and reads differently.
func (un *installer) restoreSettings(keepBackup bool) error {
	current, settings, err := loadSettings(un.p.settings)
	if err != nil {
		return err
	}
	// Read the backup before the deletion loop below can remove it. It is what a replaced
	// statusLine is restored FROM, so losing it here would turn "put theirs back" into
	// "delete ours and theirs".
	//
	// The backup a statusLine comes back from is the newest one whose statusLine is not ours,
	// not simply the newest: an upgrade that rewrote our own entry (GOV-B07 added
	// refreshInterval, GOV-B69 wraps) left a newer backup holding the governor's line.
	backupPath, backup := previousStatusLineBackup(un.p.settings, un.p.binary)
	if backup == nil {
		backupPath, backup = newestGovernorBackup(un.p.settings)
	}

	switch {
	case current == nil:
		un.record(un.p.settings, "unchanged", "no settings file")
	case !restoreStatusLine(settings, un.p.settings, un.p.binary):
		un.record(un.p.settings, "unchanged", "no governor statusLine in it")
	case len(settings) == 0 && backup == nil:
		// Nothing left in the file, and no backup — which means install found no settings
		// file and created this one. Leaving an empty `{}` behind would be residue from a
		// command whose whole promise is that it leaves none. The absent backup is what
		// makes this safe to conclude: install writes one whenever there was a file.
		if err := os.Remove(un.p.settings); err != nil {
			return fmt.Errorf("remove %s: %w", un.p.settings, err)
		}
		un.record(un.p.settings, "removed", "install created it; nothing else was in it")
	default:
		out, err := marshalSettings(settings)
		if err != nil {
			return fmt.Errorf("marshal settings: %w", err)
		}
		comment := "statusLine restored"
		// If the result parses to exactly what the backup holds, prefer the backup's BYTES:
		// same content, but the user's own formatting and key order rather than Go's. Without
		// this an install-then-uninstall leaves a file that parses the same and reads
		// differently, which is not what "byte-identical" means.
		if backup != nil && jsonEqual(backup, out) {
			out = backup
			comment = "statusLine restored, original formatting from " + filepath.Base(backupPath)
		}
		if err := writeAtomic(un.p.settings, out); err != nil {
			return fmt.Errorf("write settings: %w", err)
		}
		un.record(un.p.settings, "updated", comment)
	}

	if keepBackup {
		return nil
	}
	matches, _ := filepath.Glob(un.p.settings + governorBackupGlob)
	sort.Strings(matches)
	for _, m := range matches {
		if err := os.Remove(m); err != nil {
			return fmt.Errorf("remove %s: %w", m, err)
		}
		un.record(m, "removed", "")
	}
	return nil
}

// restoreStatusLine puts back whatever statusLine was there before install, and reports
// whether it changed anything.
//
// Install wraps or replaces the user's status line, so uninstall's job is not to delete a key
// but to undo that. The previous value comes from the newest backup whose statusLine is not
// the governor's (previousStatusLine). A backup with no statusLine means there was none, and
// the key goes. With no backup at all, a wrapped entry still carries the user's command in its
// own text (GOV-B69), and that is put back rather than lost.
//
// Only ours is touched. A statusLine pointing at some other program was configured after
// install, or install's entry was later edited by hand, and either way removing it would
// delete something we did not write. The symptom of getting this wrong — a status line that
// silently stopped working — is one nobody would connect back to an uninstall.
func restoreStatusLine(settings map[string]any, settingsPath, binary string) bool {
	existing, ok := settings["statusLine"].(map[string]any)
	if !ok {
		return false
	}
	cmd, _ := existing["command"].(string)
	w, wrapped, ours := parseGovernorStatusline(cmd, binary)
	if !ours {
		return false
	}
	prev, from, _ := previousStatusLine(settingsPath, binary)
	switch {
	case prev != nil:
		settings["statusLine"] = prev
	case from == "" && wrapped:
		settings["statusLine"] = unwrappedStatusLine(existing, w)
	default:
		delete(settings, "statusLine")
	}
	return true
}

// unwrappedStatusLine rebuilds the user's statusLine from our wrapped entry, for when no backup
// survives to restore it from.
func unwrappedStatusLine(existing map[string]any, w wrapSpec) map[string]any {
	out := map[string]any{}
	for k, v := range existing {
		out[k] = v
	}
	out["type"] = "command"
	out["command"] = w.Command
	delete(out, "refreshInterval")
	if w.Every > 0 {
		out["refreshInterval"] = w.Every
	}
	return out
}

// previousStatusLine finds the user's own statusLine in the settings backups.
//
// It walks them newest first and skips every one whose statusLine is the governor's, because
// an install that only rewrote our own entry (an upgrade) also leaves a backup. The first
// backup with a statusLine that is not ours holds theirs, and it is returned with its path and
// bytes, as it was. The first backup with no statusLine at all means they had none: nil, with that path.
// No backup, or none readable: nil and "".
func previousStatusLine(settingsPath, binary string) (any, string, []byte) {
	matches, err := filepath.Glob(settingsPath + governorBackupGlob)
	if err != nil {
		return nil, "", nil
	}
	sort.Strings(matches)
	for i := len(matches) - 1; i >= 0; i-- {
		raw, err := os.ReadFile(matches[i])
		if err != nil {
			continue
		}
		var m map[string]any
		if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &m) != nil {
			continue
		}
		sl, has := m["statusLine"]
		if !has {
			return nil, matches[i], raw
		}
		if slm, ok := sl.(map[string]any); ok {
			cmd, _ := slm["command"].(string)
			if _, _, ours := parseGovernorStatusline(cmd, binary); ours {
				continue
			}
		}
		// Not ours, object or not: theirs, given back as it was.
		return sl, matches[i], raw
	}
	return nil, "", nil
}

// previousStatusLineBackup is the path and bytes of the backup previousStatusLine settles on.
func previousStatusLineBackup(settingsPath, binary string) (string, []byte) {
	_, path, raw := previousStatusLine(settingsPath, binary)
	return path, raw
}

// removeLink removes the PATH symlink, and only when it is ours.
//
// "Ours" means it is a symlink and it points at the binary we installed. A regular file at
// that name, or a link to something else, belongs to somebody else and is left alone —
// deleting a stranger's `governor` because it shares our name is precisely the residue
// problem in reverse.
func (un *installer) removeLink() {
	target, err := os.Readlink(un.p.link)
	if err != nil {
		if _, err := os.Lstat(un.p.link); err == nil {
			un.record(un.p.link, "skipped", "not a symlink we made")
		}
		return
	}
	if target != un.p.binary {
		un.record(un.p.link, "skipped", "links to "+target+", not ours")
		return
	}
	if err := os.Remove(un.p.link); err != nil {
		un.record(un.p.link, "skipped", err.Error())
		return
	}
	un.record(un.p.link, "removed", "")
}

// pruneEmpty removes each directory, deepest first, and only while it is empty.
//
// It reports nothing when there is nothing to do: a directory that is still in use is the
// normal case and not an event, and a line saying "skipped ~/.claude" on every uninstall
// would be noise on the one report that has to be readable.
func (un *installer) pruneEmpty(dirs ...string) {
	for _, dir := range dirs {
		if err := os.Remove(dir); err == nil {
			un.record(dir, "removed", "left empty")
		}
	}
}

func (un *installer) removeTree(path string) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return
	}
	if err := os.RemoveAll(path); err != nil {
		un.record(path, "skipped", err.Error())
		return
	}
	un.record(path, "removed", "")
}

// removeStateFiles removes the governor's runtime files but keeps the trace log.
//
// design.md section 13.3 is explicit that a plain uninstall leaves samples.jsonl and its
// rotated and set-aside siblings, and --purge removes them: they are the record of every gated
// build, and deleting a user's history is the louder of the two commands' jobs. So the files
// are named and the directory goes only if it empties.
//
// Named, or matched: stateGlobs covers the residue whose name is not fixed. Both lists are
// normative in design.md section 13.3, and a path in neither is a path uninstall leaves.
func (un *installer) removeStateFiles() {
	for _, name := range un.stateEntries() {
		path := filepath.Join(un.p.state, name)
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		if err := os.Remove(path); err != nil {
			un.record(path, "skipped", err.Error())
			continue
		}
		un.record(path, "removed", "")
	}
	// Removes the directory only when it is empty; Remove refuses otherwise, which is
	// exactly the test wanted and cheaper than listing it first.
	if err := os.Remove(un.p.state); err == nil {
		un.record(un.p.state, "removed", "")
	}
}

// stateEntries is every name in the state directory this uninstall should remove: the fixed
// list, plus whatever the patterns match right now.
//
// The state directory is never created to look inside it — a Glob against a directory that
// is not there matches nothing and returns no error, which is the behaviour wanted. A
// malformed pattern is the only error Glob reports, and that is a bug in stateGlobs rather
// than a condition on this machine, so it is ignored here and caught by the test that walks
// the patterns.
func (un *installer) stateEntries() []string {
	names := append([]string(nil), stateFiles...)
	for _, pattern := range stateGlobs {
		matches, err := filepath.Glob(filepath.Join(un.p.state, pattern))
		if err != nil {
			continue
		}
		for _, m := range matches {
			names = append(names, filepath.Base(m))
		}
	}
	return names
}

// stopDaemon signals the running daemon and waits for it to let go of the socket.
//
// SIGTERM rather than SIGKILL: the daemon installs a signal handler that closes the
// listener and drains, and killing it outright would leave the socket file behind for the
// next Listen to have to decide about.
func stopDaemon(p paths, cmdName string, stdout, stderr io.Writer) {
	endpoint, err := transport.DefaultEndpoint()
	if err != nil {
		return
	}
	pid, err := readDaemonPID(p.state)
	if err != nil {
		if daemonAnswers(endpoint) {
			// Something is on the socket and nothing says what it is. Reporting it is the
			// honest answer; killing whatever holds a path is not.
			fmt.Fprintf(stderr, "governor %s: a daemon is answering on %s but there is no pid file; stop it by hand\n", cmdName, endpoint)
		}
		return
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			// Already gone; the pid file is stale and removeStateFiles collects it.
			return
		}
		fmt.Fprintf(stderr, "governor %s: signal daemon %d: %v\n", cmdName, pid, err)
		return
	}
	deadline := time.Now().Add(daemonStopTimeout)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			fmt.Fprintf(stdout, "stopped the daemon (pid %d)\n", pid)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Fprintf(stderr, "governor %s: daemon %d did not exit within %s; stop it by hand\n",
		cmdName, pid, daemonStopTimeout)
}

// ---------------------------------------------------------------------------
// settings
// ---------------------------------------------------------------------------

// governorBackupGlob matches the backups this command writes.
//
// Distinct from the Phase 0 trace installer's `.governor-trace-backup-*`. Two families of
// backup, two suffixes, and neither uninstall removes the other's — a `governor uninstall`
// that swept away the trace backup would leave `trace uninstall` with nothing to restore
// the user's formatting from.
const governorBackupGlob = ".governor-backup-*"

func backupName(settings string, at time.Time) string {
	return fmt.Sprintf("%s.governor-backup-%s", settings, at.UTC().Format("20060102T150405Z"))
}

// loadSettings reads and parses settings.json. A missing file is not an error — it is a
// machine that has never been configured, and install writes one.
func loadSettings(path string) ([]byte, map[string]any, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, map[string]any{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	settings := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil {
			return nil, nil, fmt.Errorf("%s is not valid JSON (%v)", path, err)
		}
	}
	return raw, settings, nil
}

// mergeStatusLine sets the statusLine key and reports whether anything changed, with a note for
// the report when a status line of the user's was kept.
//
// A statusLine that belongs to someone else is WRAPPED, not replaced (GOV-B69): install writes
// `<binary> statusline --wrap '<their command>'`, which runs theirs and prints the governor's
// line under it (statusline_wrap.go). Their other keys (padding and the like) are kept; the
// refreshInterval becomes ours, and theirs is carried in the command as --wrap-every, so their
// command still runs no more often than it did.
//
// One that cannot be run that way, because it is not a plain shell command, is replaced as
// before, and the note says so. Uninstall puts it back from the backup either way.
//
// AN UPGRADE RE-WRAPS. A governor from before this story replaced the user's line outright, so
// on those machines the statusLine is our plain entry and theirs survives only in a settings
// backup. previous finds it there, and it is wrapped back in: the person who installed then
// lost their line is the person this story is for. Someone who later chose the governor's line
// alone can say so with --no-statusline, or by editing the key, which install then leaves be.
func mergeStatusLine(settings map[string]any, binary string, previous func() (map[string]any, string)) (bool, string) {
	want := statusLineSetting(binary)
	note := ""
	existing, isMap := settings["statusLine"].(map[string]any)
	var theirs map[string]any
	if isMap {
		cmd, _ := existing["command"].(string)
		w, wrapped, ours := parseGovernorStatusline(cmd, binary)
		switch {
		case ours && wrapped:
			want = wrappedStatusLineSetting(binary, w, existing)
		case ours:
			if prev, from := previous(); prev != nil {
				if pcmd, _ := prev["command"].(string); strings.TrimSpace(pcmd) != "" {
					theirs = prev
					note = "your previous status line, from " + filepath.Base(from) + ", now runs above the governor's"
				}
			}
		default:
			theirs = existing
			note = "yours is kept and runs above the governor's"
		}
	} else if _, present := settings["statusLine"]; present {
		note = "replaced a statusLine that is not an object; uninstall restores it"
	}
	if theirs != nil {
		if w, ok := wrapSpecFrom(theirs); ok {
			want = wrappedStatusLineSetting(binary, w, theirs)
		} else {
			note = "replaced yours, which is not a plain shell command and cannot run under the governor's; uninstall restores it"
		}
	}
	if isMap && sameStatusLine(existing, want) {
		return false, ""
	}
	settings["statusLine"] = want
	return true, note
}

// wrapSpecFrom reads a user's statusLine as something the governor can run. It must be a plain
// shell command: Claude Code also accepts an exec form ("args") and a choice of shell, and
// neither is a string /bin/sh -c can run as Claude Code would have.
func wrapSpecFrom(sl map[string]any) (wrapSpec, bool) {
	if t, ok := sl["type"]; ok && t != "command" {
		return wrapSpec{}, false
	}
	if _, ok := sl["args"]; ok {
		return wrapSpec{}, false
	}
	if sh, ok := sl["shell"]; ok && sh != "bash" {
		return wrapSpec{}, false
	}
	cmd, _ := sl["command"].(string)
	if strings.TrimSpace(cmd) == "" {
		return wrapSpec{}, false
	}
	w := wrapSpec{Command: cmd}
	if f, ok := sl["refreshInterval"].(float64); ok && f > 0 {
		w.Every = int(math.Ceil(f))
	}
	return w, true
}

// wrappedStatusLineSetting is the statusLine install writes for a wrapped user status line:
// ours, with every key of theirs that is not about what runs or how often.
func wrappedStatusLineSetting(binary string, w wrapSpec, theirs map[string]any) map[string]any {
	out := statusLineSetting(binary)
	for k, v := range theirs {
		switch k {
		case "type", "command", "refreshInterval", "shell", "args":
			continue
		}
		out[k] = v
	}
	out["command"] = wrappedStatuslineCommand(binary, w)
	return out
}

// sameStatusLine reports whether a statusLine already in settings.json is the one install
// would write.
//
// EVERY key we write is compared, and that is what makes an upgrade work. A governor from
// before GOV-B07 wrote type and command and no refreshInterval; comparing only the two keys
// it happened to write would find that entry equal to this one, report "unchanged", and
// leave every machine that already had the plugin installed on the event-only status line
// this story exists to fix — with install printing a line saying it had checked.
//
// Compared through fmt.Sprint because the two sides come from different worlds: `want` holds
// Go's own types, `existing` was decoded from JSON, where every number is a float64. The
// literal 2 and the decoded 2.0 are the same setting and must not read as a difference, or
// install rewrites the key on every run and idempotency is gone.
func sameStatusLine(existing, want map[string]any) bool {
	for key, value := range want {
		if fmt.Sprint(existing[key]) != fmt.Sprint(value) {
			return false
		}
	}
	return true
}

// isGovernorStatuslineCommand reports whether a statusLine command is one install wrote.
func isGovernorStatuslineCommand(cmd, binary string) bool {
	_, _, ours := parseGovernorStatusline(cmd, binary)
	return ours
}

// parseGovernorStatusline reads a statusLine command: whether install wrote it, and if it wraps
// a user's status line (GOV-B69), what that is.
//
// Keyed on the binary's NAME plus the subcommand rather than on an exact path, for the
// reason trace_install.go gives at isTraceCommand: the path is not stable across release
// artefacts, a relocated install or a test build, and a match on one exact string leaves a
// statusLine permanently unremovable — which is the residue a reversible install exists to
// prevent. The wrapped form is read strictly, quoting included (parseWrapTail): an entry
// install did not write in exactly that shape is not ours.
func parseGovernorStatusline(cmd, binary string) (w wrapSpec, wrapped, ours bool) {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return wrapSpec{}, false, false
	}
	i := strings.Index(cmd, " statusline")
	if i < 0 {
		return wrapSpec{}, false, false
	}
	prefix, tail := strings.TrimSpace(cmd[:i]), cmd[i+len(" statusline"):]
	if tail != "" {
		if w, wrapped = parseWrapTail(tail); !wrapped {
			return wrapSpec{}, false, false
		}
	}
	if prefix == strings.TrimSpace(binary) {
		return w, wrapped, true
	}
	// A compound shell command that merely mentions our subcommand is not our entry, and
	// deleting it would be deleting something that works.
	if prefix == "" || strings.ContainsAny(prefix, "#;&|") {
		return wrapSpec{}, false, false
	}
	if !isGovernorBinary(prefix) {
		return wrapSpec{}, false, false
	}
	return w, wrapped, true
}

// newestGovernorBackup returns the path and bytes of the most recent backup, or nil.
// The names are timestamped in a sortable format, so lexical order is chronological.
func newestGovernorBackup(settings string) (string, []byte) {
	matches, err := filepath.Glob(settings + governorBackupGlob)
	if err != nil || len(matches) == 0 {
		return "", nil
	}
	sort.Strings(matches)
	newest := matches[len(matches)-1]
	b, err := os.ReadFile(newest)
	if err != nil {
		return "", nil
	}
	return newest, b
}

// ---------------------------------------------------------------------------
// small helpers
// ---------------------------------------------------------------------------

// selfPath is the absolute path of the running executable.
func selfPath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate this executable: %w", err)
	}
	abs, err := filepath.Abs(self)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", self, err)
	}
	return abs, nil
}

// fileHasContent reports whether path already holds exactly these bytes.
func fileHasContent(path string, want []byte) (bool, error) {
	got, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return bytes.Equal(got, want), nil
}

// sameContent reports whether two files hold identical bytes.
//
// By digest rather than by size and mtime: a rebuild of the same source produces a binary
// of the same size at a different time, and both of the wrong answers here are bad — a
// needless copy on every install, or a stale binary left in place after an upgrade.
func sameContent(a, b string) (bool, error) {
	ha, err := digest(a)
	if err != nil {
		return false, err
	}
	hb, err := digest(b)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, nil
	}
	return ha == hb, nil
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// readDaemonPID reads the daemon's pid file.
func readDaemonPID(state string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(state, daemonPIDFile))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("pid file does not hold a pid")
	}
	return pid, nil
}

// openSessionsNotice is the line install ends on about sessions that are already running.
//
// GOV-29. The line this replaced said "Sessions already running pick the hooks up when they
// next start", which is true and reads as reassurance — as though it will happen by itself.
// It will not: hooks are bound at session start, so every session open right now stays
// ungoverned until a person restarts it, and on a machine running five or six of them that
// is most of the fleet. The install that produced the story printed that sentence and left
// four sessions ungoverned for twenty-nine hours with every instrument reporting healthy.
//
// It counts only sessions that predate the hook file, so a reinstall that changed nothing
// does not tell someone to restart sessions that are already governed — installer.writeFile
// leaves a file whose content already matches alone, so its mtime survives a no-op install.
func openSessionsNotice(hooksAt time.Time, enumerate func(string) ([]signals.LiveSession, error)) string {
	// Without a history this is a first install at hooksAt, which is the case GOV-29 wrote
	// it for.
	var h []hookEpoch
	if !hooksAt.IsZero() {
		h = []hookEpoch{{At: hooksAt.UTC().Format(time.RFC3339)}}
	}
	return openSessionsNoticeFrom(h, hooksAt, enumerate)
}

// openSessionsNoticeFrom is openSessionsNotice read against the hooks history (GOV-B52).
//
// AN UPGRADE IS NOT AN INSTALL. Every session older than an upgrade that rewrote hooks.json
// predates the hooks file's mtime, and this used to tell the user all of them would "stay
// UNGOVERNED" — about sessions whose gate had been running for days. Those keep the hooks they
// loaded until restarted, which is worth saying, in different words. Only a session older than
// the first gate this machine had is told it is ungoverned, through the same rule doctor uses.
func openSessionsNoticeFrom(h []hookEpoch, hooksAt time.Time, enumerate func(string) ([]signals.LiveSession, error)) string {
	live, err := enumerate("")
	if err != nil {
		// No registry to read: say the thing that is true on every machine rather than a
		// count that would be a guess.
		return "Sessions already running are NOT governed until you restart them."
	}
	reply := statusResponse{HookHistory: h, HookHistoryKnown: len(h) > 0}
	var stale, older []string
	for _, s := range live {
		// Interactive only, for the reason doctor filters the same way: restarting is the
		// only fix, and it is not one a headless run can be given.
		if s.Kind != "" && s.Kind != "interactive" {
			continue
		}
		if hooksAt.IsZero() || s.Started.IsZero() {
			stale = append(stale, liveSessionLabel(s))
			continue
		}
		if !s.Started.Before(hooksAt) {
			continue
		}
		if beforeLatestHooks(reply, s.Started) == govNeverLoaded {
			stale = append(stale, liveSessionLabel(s))
		} else {
			older = append(older, liveSessionLabel(s))
		}
	}
	if len(stale) == 0 && len(older) == 0 {
		return "Every Claude Code session now running started after these hooks, so all of them are governed."
	}
	sort.Strings(stale)
	sort.Strings(older)
	var lines []string
	if len(stale) > 0 {
		lines = append(lines, fmt.Sprintf("%d Claude Code session(s) are running now and will stay UNGOVERNED until restarted: %s",
			len(stale), strings.Join(stale, ", ")))
	}
	if len(older) > 0 {
		lines = append(lines, fmt.Sprintf("%d Claude Code session(s) started before these hooks and keep the ones they loaded until restarted: %s",
			len(older), strings.Join(older, ", ")))
	}
	return strings.Join(lines, "\n")
}

// liveSessionLabel names a session the way a person would find it: by its directory. It is
// distinct from doctor's sessionLabel, which shortens a bare uuid for a lease report and has
// no directory to work with.
func liveSessionLabel(s signals.LiveSession) string {
	if s.CWD != "" {
		return filepath.Base(s.CWD)
	}
	if len(s.ID) > 8 {
		return s.ID[:8]
	}
	return s.ID
}
