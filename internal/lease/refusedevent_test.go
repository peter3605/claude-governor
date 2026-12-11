package lease

import (
	"sort"
	"testing"
)

// GOV-B94: a refused call's build lease is released by the denial's own hook event
// (design.md section 5.6h). These hold the two table operations that does to what they may
// touch: a FOREGROUND build lease, never one a backgrounded command still holds.

func refusableBuild(session, toolUseID, caller, promptID string) Request {
	return Request{Session: session, Kind: Build, Weight: 1, ToolUseID: toolUseID,
		Caller: caller, PromptID: promptID}
}

func mustAcquire(t *testing.T, tbl *Table, r Request) Lease {
	t.Helper()
	l, ok := tbl.Acquire(r, 100)
	if !ok {
		t.Fatalf("acquire %s was refused; the test proves nothing", r.ToolUseID)
	}
	return l
}

func TestReleaseRefusedDropsAForegroundBuild(t *testing.T) {
	tbl := NewTable(Options{})
	mustAcquire(t, tbl, refusableBuild("s", "toolu_a", "", ""))

	gone, ok := tbl.ReleaseRefused("s", "toolu_a")
	if !ok || gone.ToolUseID != "toolu_a" {
		t.Fatalf("ReleaseRefused = %+v, %v; want the lease of toolu_a", gone, ok)
	}
	if got := tbl.Slots(); got != 0 {
		t.Errorf("%.2f slots held after the release, want 0", got)
	}
	if _, ok := tbl.ReleaseRefused("s", "toolu_a"); ok {
		t.Error("a second release of the same call found a lease: whichever path is first must be the only one")
	}
}

// A command moved to the background is still running, and its lease is §5.6c's to end. A
// refusal event naming its call (a batch lists the launch beside the refused call) must not cut
// it.
func TestReleaseRefusedKeepsABackgroundedBuild(t *testing.T) {
	tbl := NewTable(Options{})
	mustAcquire(t, tbl, refusableBuild("s", "toolu_bg", "", ""))
	if !tbl.MarkBackground("s", "toolu_bg", "bwzxi5ofi", "") {
		t.Fatal("could not mark the lease background")
	}
	if _, ok := tbl.ReleaseRefused("s", "toolu_bg"); ok {
		t.Fatal("ReleaseRefused released a backgrounded build that is still running")
	}
	if got := tbl.Slots(); got != 1 {
		t.Errorf("%.2f slots held, want the background build's 1", got)
	}
}

func TestReleaseRefusedChecksTheSession(t *testing.T) {
	tbl := NewTable(Options{})
	mustAcquire(t, tbl, refusableBuild("s", "toolu_a", "", ""))
	if _, ok := tbl.ReleaseRefused("other", "toolu_a"); ok {
		t.Error("another session's event released this session's lease")
	}
	if _, ok := tbl.ReleaseRefused("s", "toolu_unknown"); ok {
		t.Error("an unknown call released something")
	}
}

// The hand decline's Interrupt names a prompt, not a call (hook-surface.md section 33.3).
// Exactly the main thread's foreground builds of that prompt go.
func TestReleasePromptDropsOnlyTheMainThreadsForegroundBuildsOfThatPrompt(t *testing.T) {
	const p, q = "c123b215-d6c3-455f-9ba9-61ee2616d1bb", "24f4ddaa-bee9-47bc-b252-6b25163f0476"
	tbl := NewTable(Options{})
	mustAcquire(t, tbl, refusableBuild("s", "toolu_refused", "", p))
	mustAcquire(t, tbl, refusableBuild("s", "toolu_sibling", "", p))
	mustAcquire(t, tbl, refusableBuild("s", "toolu_older_prompt", "", q))
	// A subagent's call carries its parent prompt's prompt_id (section 33.7), and a background
	// subagent outlives the interrupted turn.
	mustAcquire(t, tbl, refusableBuild("s", "toolu_subagent", "abbfc13c81ac880af", p))
	mustAcquire(t, tbl, refusableBuild("s", "toolu_bg", "", p))
	tbl.MarkBackground("s", "toolu_bg", "bwzxi5ofi", "")
	// From a gate older than the field.
	mustAcquire(t, tbl, refusableBuild("s", "toolu_no_prompt", "", ""))
	mustAcquire(t, tbl, refusableBuild("other", "toolu_other_session", "", p))
	// An agent lease is never a build, whatever its session.
	if _, ok := tbl.Acquire(Request{Session: "s", Kind: Agent, Weight: 0.08}, 100); !ok {
		t.Fatal("agent refused")
	}

	gone := tbl.ReleasePrompt("s", p)
	var ids []string
	for _, r := range gone {
		ids = append(ids, r.ToolUseID)
	}
	sort.Strings(ids)
	if len(ids) != 2 || ids[0] != "toolu_refused" || ids[1] != "toolu_sibling" {
		t.Fatalf("ReleasePrompt released %v; want exactly [toolu_refused toolu_sibling]", ids)
	}
	if got := tbl.ReleasePrompt("s", ""); len(got) != 0 {
		t.Errorf("an empty prompt_id released %d leases; it must match nothing", len(got))
	}
}
