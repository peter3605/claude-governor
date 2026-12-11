package lease

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// A REFUSED CALL IS A BUILD THAT NEVER RAN (GOV-B91). PreToolUse fires before the permission
// decision, so the gate grants a build lease for a Bash call that is then refused: declined by
// hand at the prompt, denied by the auto-mode classifier, by a deny rule or by Claude Code's
// own safety check. No PostToolUse, PostToolUseFailure or Stop follows (hook-surface.md
// sections 25 and 32), so before this the lease was held to the 300 s TTL for a command that
// was never started. The one place the refusal is recorded is the session's transcript: a
// tool_result for the call's own tool_use_id, is_error true, with a fixed text in its
// toolUseResult. That is what refused reads.
//
// It is the reaper that reads it, through Alive, with the table's lock released, and never a
// hook: the gate and settle are blocked on by Claude Code, the reaper is not.
//
// SINCE GOV-B94 IT IS THE FALLBACK. The denial's own hook events (PermissionDenied,
// PostToolBatch, Interrupt) release first, by structure rather than by these texts (design.md
// section 5.6h); this read covers what they miss: a hook that failed open, a Claude Code
// without Interrupt, a lease from an older gate.

// refusalTail bounds how much of the end of a transcript is read on one reaper pass. The
// refusal is written within seconds of the grant, and the reaper looks every two; a call's
// result is far nearer the end than this unless more than a megabyte of other output landed
// in those seconds, in which case the lease keeps its TTL, as before.
const refusalTail = 1 << 20

// refusalTexts are the toolUseResult strings Claude Code writes for a Bash call that was
// refused and never ran, as measured in this machine's transcripts (hook-surface.md sections
// 32.6 and 33.7). Each is matched as a prefix of the whole string. A command that ran and failed
// reads "Error: Exit code N", which none of these can match.
var refusalTexts = []string{
	// Declined by hand at the permission prompt (section 32.2).
	"User rejected tool use",
	// Declined with "No, and tell Claude what to do differently". The text is measured; the
	// form of the decline that writes it, on Bash, is not (section 32.5).
	"Error: The user doesn't want to proceed with this tool use.",
	// The auto-mode classifier.
	"Error: Permission for this action was denied by the Claude Code auto mode classifier.",
	// Claude Code's built-in check on destructive removals.
	"Error: Permission for this command was denied by a built-in Claude Code safety check",
	// A deny rule, or a headless session with no one to ask. Completed by " has been denied."
	"Error: Permission to use Bash with command ",
	// dontAsk mode, measured inside a subagent (GOV-B94, section 33.7).
	"Error: Permission to use Bash has been denied because Claude Code is running in don't ask mode.",
	// A permission prompt declined by hand inside a (background) subagent, No and Esc alike
	// (GOV-B94, section 33.7). Not the main thread's text, which is the first in this list.
	"Error: Permission for this tool use was denied. The tool use was rejected",
}

// isRefusal reports whether a tool_result's toolUseResult says its call was refused.
func isRefusal(s string) bool {
	for _, p := range refusalTexts {
		if !strings.HasPrefix(s, p) {
			continue
		}
		if p == "User rejected tool use" {
			return s == p
		}
		if p == "Error: Permission to use Bash with command " {
			return strings.HasSuffix(s, " has been denied.")
		}
		return true
	}
	return false
}

// refused reports whether foreground build lease l's call is recorded in its transcript as
// refused. Every uncertain answer is false, which Alive turns into "alive": no tool_use_id, an
// unsafe ID, no transcript or more than one, nothing written since the grant, an unreadable
// file, a result that is not a refusal, or no result at all. Each of those leaves the lease
// to PostToolUse and the TTL, exactly as before this existed.
//
// The transcript is <projects>/<cwd slug>/<session>.jsonl for the main thread, and
// <projects>/<cwd slug>/<session>/subagents/agent-<caller>.jsonl for a subagent's call
// (hook-surface.md section 27). It is found by pattern for the reason taskState gives: the
// slug is the session's starting directory, which nothing this daemon receives states.
func (v PIDLiveness) refused(l Lease) bool {
	if l.ToolUseID == "" || !pathSafe.MatchString(l.ToolUseID) || !pathSafe.MatchString(l.Session) {
		return false
	}
	root := v.projectsRoot
	if root == "" {
		if root = claudeProjectsDir(); root == "" {
			return false
		}
	}
	pattern := filepath.Join(root, "*", l.Session+".jsonl")
	if l.Caller != "" {
		if !pathSafe.MatchString(l.Caller) {
			return false
		}
		pattern = filepath.Join(root, "*", l.Session, "subagents", "agent-"+l.Caller+".jsonl")
	}
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) != 1 {
		return false
	}
	f, err := os.Open(matches[0])
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	// The call's tool_use was written before PreToolUse fired, so a file not written since
	// the grant cannot hold its result. This is what keeps a long build in a quiet session
	// to one stat per pass. Wall clock on both sides, as in Working.
	if !fi.ModTime().After(l.GrantedAt.Round(0)) {
		return false
	}
	off := fi.Size() - refusalTail
	if off < 0 {
		off = 0
	}
	buf := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return false
	}
	return transcriptRefuses(buf, off > 0, l.ToolUseID)
}

// transcriptRefuses scans transcript lines for a tool_result for toolUseID that records a
// refusal. partial says buf starts mid-file, so its first line may be cut and is skipped.
func transcriptRefuses(buf []byte, partial bool, toolUseID string) bool {
	if partial {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return false
		}
		buf = buf[i+1:]
	}
	id := []byte(toolUseID)
	for len(buf) > 0 {
		line := buf
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			line, buf = buf[:i], buf[i+1:]
		} else {
			buf = nil
		}
		// Most lines are not about this call: the byte test keeps decoding to the one or two
		// that are, its tool_use and its result.
		if !bytes.Contains(line, id) || !bytes.Contains(line, []byte(`"tool_result"`)) {
			continue
		}
		if lineRefuses(line, toolUseID) {
			return true
		}
	}
	return false
}

// transcriptLine is the part of a transcript record a refusal is read from.
type transcriptLine struct {
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type contentBlock struct {
	Type      string `json:"type"`
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
}

// lineRefuses reports whether one transcript record is the refused result of toolUseID: a
// tool_result block for exactly that ID, is_error true, and a toolUseResult string that is a
// refusal text. All three, because each alone also describes a call that ran.
func lineRefuses(line []byte, toolUseID string) bool {
	var rec transcriptLine
	if json.Unmarshal(line, &rec) != nil {
		return false
	}
	var blocks []contentBlock
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return false
	}
	hit := false
	for _, b := range blocks {
		if b.Type == "tool_result" && b.ToolUseID == toolUseID && b.IsError {
			hit = true
			break
		}
	}
	if !hit {
		return false
	}
	var result string
	if json.Unmarshal(rec.ToolUseResult, &result) != nil {
		return false
	}
	return isRefusal(result)
}
