package main

import (
	"regexp"
	"strings"
)

// THE PLUGIN-ONLY ROUTE (GOV-B71): THE PLUGIN AS THE WHOLE INSTALL.
//
// `governor install` writes a plugin tree that holds the binary. A marketplace plugin's files
// come from git, and git does not hold the binary (hook-surface.md section 23.2), which is why
// the marketplace entry used to be a command source pointing at the tree install wrote — and
// why that route was brew, then `governor install`, then a terminal approval.
//
// The tree in plugin/ at the repository root is the git copy, and it carries no binary. It
// carries a shim, plugin/bin/governor, that fetches the release binary for this OS and arch
// into ${CLAUDE_PLUGIN_DATA}/bin on SessionStart, verified against the release's
// checksums.txt. Measured on 2.1.335 (hook-surface.md section 31), each fact below is why it is
// shaped as it is:
//
//  1. Claude Code runs every hook command as `/bin/sh -c '<command>'`. So a guard written
//     INTO the command string costs no process: the shell is already there, and `exec`
//     replaces it with the Go binary. The gate's hot path stays Go and only Go — the shim is
//     never on it.
//  2. A child the SessionStart hook detaches survives the hook returning and the session
//     exiting, and it can reach GitHub. The download runs there, outside every hook budget.
//  3. ${CLAUDE_PLUGIN_DATA} is substituted in hook commands and in .mcp.json args, so both
//     can name the downloaded binary directly.
//  4. A plugin's own settings.json cannot set statusLine. This route has no status line
//     unless the user adds one.
//  5. `claude plugin uninstall` deletes ${CLAUDE_PLUGIN_DATA}, binary and all.

// pluginTreeDir is where the git copy of the plugin lives, relative to the repository root.
// The marketplace entry's source names it.
const pluginTreeDir = "plugin"

// shimName is the committed shim's name inside plugin/bin. It is called governor so that
// commands/governor.md, which runs ${CLAUDE_PLUGIN_ROOT}/bin/governor, works unchanged in
// both routes: in the installed tree that path is the binary, in the git copy it is the shim.
const shimName = installedBinaryName

// dataBinary is the downloaded binary, as a hook command names it.
const dataBinary = "${CLAUDE_PLUGIN_DATA}/bin/" + installedBinaryName

// guardedCommand is a hook command that runs the downloaded binary when it is there and
// exits 0 when it is not.
//
// Exit 0, not the `[ -x ]` test's 1: a non-zero exit is shown to the person as a hook error
// (hook-surface.md section 16.1), on every spawn, for exactly the stretch where nothing is
// wrong — the first session, while the binary is still downloading.
func guardedCommand(args string) string {
	return `B="` + dataBinary + `"; [ -x "$B" ] || exit 0; exec "$B" ` + args
}

// guardPattern recognises guardedCommand's output, for doctor. Anything else with shell
// syntax in it stays "not a plain command this can check".
var guardPattern = regexp.MustCompile(`^B="([^"]+)"; \[ -x "\$B" \] \|\| exit 0; exec "\$B" (.+)$`)

// parseGuardedCommand returns the binary and arguments of a guarded hook command.
func parseGuardedCommand(cmd string) (bin, args string, ok bool) {
	m := guardPattern.FindStringSubmatch(strings.TrimSpace(cmd))
	if m == nil {
		return "", "", false
	}
	return m[1], strings.TrimSpace(m[2]), true
}

// shimCommand is the SessionStart hook in the git copy: the shim, which fetches the binary
// and then hands the hook to it. It is the one hook that runs the shim, and SessionStart is
// the one event that is not on the spawn path.
const shimCommand = `"${CLAUDE_PLUGIN_ROOT}/bin/` + shimName + `"`

// treeHooks is plugin/hooks/hooks.json. Generated from wantedHooks, like pluginHooks, so the
// two routes register the same events, matchers, arguments and gate timeout.
func treeHooks() ([]byte, error) {
	hooks := map[string]any{}
	for _, w := range wantedHooks {
		command := guardedCommand(w.args)
		if w.event == "SessionStart" {
			command = shimCommand + " " + w.args
		}
		inner := map[string]any{"type": "command", "command": command}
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

// treeMCP is plugin/.mcp.json. The server runs under /bin/sh for the guard, so a session that
// starts before the binary lands has a server that exits, not one Claude Code cannot spawn.
// The server key is `governor`, as in pluginMCP: it is half of the tool's name.
func treeMCP() ([]byte, error) {
	return marshalSettings(map[string]any{
		"mcpServers": map[string]any{
			"governor": map[string]any{
				"command": "/bin/sh",
				"args":    []any{"-c", guardedCommand("mcp")},
			},
		},
	})
}

// treeManifest is plugin/.claude-plugin/plugin.json. Its version is the release the shim
// downloads, so it is the newest CHANGELOG entry, held there by a test. Claude Code updates
// an installed plugin when this changes.
func treeManifest(version string) ([]byte, error) {
	return marshalSettings(map[string]any{
		"name":        pluginName,
		"version":     version,
		"description": "One CPU budget behind every Claude Code session on this machine.",
	})
}
