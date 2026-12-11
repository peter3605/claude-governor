package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/lease"
	"github.com/peter3605/claude-governor/internal/transport"
)

// GOV-B94: a call refused permission never runs and raises no post event, so the gate's build
// lease is released by the event Claude Code fires after the refusal (design.md section 5.6h):
// PermissionDenied, PostToolBatch, or Interrupt with reason permission_denied. Every payload
// here is replayed verbatim from docs/data/permission-denial-hooks (hook-surface.md sections 33
// and 33.7).

const denialData = "../../docs/data/permission-denial-hooks"

// recorded is one captured hook payload, verbatim.
func recorded(t *testing.T, dir, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(denialData, dir, file))
	if err != nil {
		t.Fatalf("recorded payload: %v", err)
	}
	return string(raw)
}

// payloadField reads one top-level string field of a recorded payload.
func payloadField(t *testing.T, payload, key string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("payload does not parse: %v", err)
	}
	s, _ := m[key].(string)
	return s
}

// refusalDaemon is a one-slot daemon whose release log the test reads. CLAUDE_CONFIG_DIR is
// moved to an empty directory, so the reaper's transcript read (GOV-B91) finds nothing and the
// release a test sees is the event's own: these sessions' real transcripts are on this machine.
func refusalDaemon(t *testing.T) (string, *daemon, *lockedBuffer) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var log lockedBuffer
	endpoint, d := startTestDaemonConfigured(t, 1, lease.Options{}, func(d *daemon) {
		d.diag = newDaemonLog(&log)
	})
	t.Setenv(transport.EndpointEnv, endpoint)
	return endpoint, d, &log
}

// gateGrants runs the real gate on a recorded PreToolUse and requires a build grant.
func gateGrants(t *testing.T, endpoint, preToolUse string) {
	t.Helper()
	if diag := runGateFor(t, endpoint, preToolUse, transport.Dial{}); !strings.Contains(diag, "granted lease") {
		t.Fatalf("the gate did not grant the recorded build: %q", diag)
	}
}

// waitForLog waits for a release line naming by, since a release is logged after its reply.
func waitForLog(log *lockedBuffer, want string) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(log.String(), want) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// TestARefusalEventReleasesTheBuildLease is clause 3: every refusal recorded, through the real
// gate, the registered hook and the daemon. The gate grants the one slot; the event fires; the
// lease is gone, logged by= the event, and the session's next build is admitted.
func TestARefusalEventReleasesTheBuildLease(t *testing.T) {
	cases := []struct {
		name, dir, pre, event, eventFile string
	}{
		{"classifier, PermissionDenied", "classifier-gated", "1796958047.726077-PreToolUse.json",
			"PermissionDenied", "1796958050.097535-PermissionDenied.json"},
		{"classifier, PostToolBatch", "classifier-gated", "1796958047.726077-PreToolUse.json",
			"PostToolBatch", "1796958050.149681-PostToolBatch.json"},
		{"deny rule, PostToolBatch", "deny-rule", "1796958064.727828-PreToolUse.json",
			"PostToolBatch", "1796958064.766661-PostToolBatch.json"},
		{"declined by hand with No, Interrupt", "hand-decline", "1796958740.649028-PreToolUse.json",
			"Interrupt", "1796958742.741582-Interrupt.json"},
		{"declined by hand with Esc, Interrupt", "hand-decline", "1796958762.500611-PreToolUse.json",
			"Interrupt", "1796958764.212890-Interrupt.json"},
		{"deny rule in a subagent, PostToolBatch", "subagent-deny-rule", "1796960084.218469-PreToolUse.json",
			"PostToolBatch", "1796960084.253638-PostToolBatch.json"},
		{"dontAsk in a subagent, PostToolBatch", "subagent-dontask", "1796960084.226294-PreToolUse.json",
			"PostToolBatch", "1796960084.258215-PostToolBatch.json"},
		{"declined by hand in a subagent, PostToolBatch", "subagent-hand-decline", "1796960364.057909-PreToolUse.json",
			"PostToolBatch", "1796960365.954069-PostToolBatch.json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			endpoint, d, log := refusalDaemon(t)
			pre := recorded(t, c.dir, c.pre)
			gateGrants(t, endpoint, pre)
			if got := d.table.Slots(); got != 1 {
				t.Fatalf("after the grant %.2f slots are held, want 1", got)
			}

			mustFire(t, c.event, payloadField(t, recorded(t, c.dir, c.eventFile), "tool_name"),
				recorded(t, c.dir, c.eventFile))
			if got := d.table.Slots(); got != 0 {
				t.Fatalf("%.2f slots still held after %s: the refused build is left to the reaper", got, c.event)
			}
			if !waitForLog(log, "kind=build class=medium weight=1.00") || !waitForLog(log, "by="+c.event) {
				t.Errorf("the release is not logged by=%s:\n%s", c.event, log.String())
			}
			if strings.Contains(log.String(), "by=reaper") {
				t.Errorf("the reaper released it, not the event:\n%s", log.String())
			}
			session := payloadField(t, pre, "session_id")
			if r := acquireMedium(t, endpoint, session, "toolu_next"); !r.OK {
				t.Errorf("the build asked for after the refusal was refused (slots=%.2f/%d)", r.Slots, r.Budget)
			}
		})
	}
}

// TestPostToolBatchDoesNotReleaseABuildThatRan is clause 4. A batch lists every call that ran
// as well as the refused ones, and fires only after their post hooks (hook-surface.md section
// 33.7). A completed call, a failed one and a background launch each keep exactly the release
// they have without this hook.
func TestPostToolBatchDoesNotReleaseABuildThatRan(t *testing.T) {
	t.Run("completed, and a background launch", func(t *testing.T) {
		// Section 33.7's ordering run: a foreground go build, a run_in_background launch.
		const dir = "batch-waits-for-post"
		endpoint, d, log := refusalDaemon(t)
		fg := recorded(t, dir, "1796960443.086126-PreToolUse.json")
		gateGrants(t, endpoint, fg)
		session := payloadField(t, fg, "session_id")
		// The launch in that run was `sleep 20`, which is not build-shaped. Its lease is taken
		// directly under the recorded tool_use_id, as a backgrounded `go test` would hold one.
		d.table.Take(lease.Request{Session: session, Kind: lease.Build, Weight: 1,
			ToolUseID: "toolu_01KCKJcgxvtY2g1kUXBQsYPJ", Class: "medium"})

		mustFire(t, "PostToolUse", "Bash", recorded(t, dir, "1796960444.417977-PostToolUse.json"))
		mustFire(t, "PostToolUse", "Bash", recorded(t, dir, "1796960447.513369-PostToolUse.json"))
		if !waitForLog(log, "by=PostToolUse") {
			t.Fatalf("the completed build was not released by its PostToolUse:\n%s", log.String())
		}
		if got := d.table.Slots(); got != 1 {
			t.Fatalf("%.2f slots held before the batch, want the background launch's 1", got)
		}

		mustFire(t, "PostToolBatch", "", recorded(t, dir, "1796960450.585072-PostToolBatch.json"))
		if got := d.table.Slots(); got != 1 {
			t.Fatalf("the batch left %.2f slots held, want 1: it cut a background build that is still running", got)
		}
		if strings.Contains(log.String(), "by=PostToolBatch") {
			t.Errorf("the batch released something:\n%s", log.String())
		}
		// And the launch still ends the way it always did: by its task notification.
		mustFire(t, "UserPromptSubmit", "", notificationPayload(session, "toolu_01KCKJcgxvtY2g1kUXBQsYPJ",
			"bwzxi5ofi", "completed"))
		if got := d.table.Slots(); got != 0 || !waitForLog(log, "by=task-notification") {
			t.Errorf("the background build was not released by its notification (%.2f slots):\n%s", got, log.String())
		}
	})

	t.Run("failed, in a batch with refused calls", func(t *testing.T) {
		// Section 33.3's from-file run: two classifier refusals and a go build that failed.
		const dir = "classifier-from-file"
		endpoint, d, log := refusalDaemon(t)
		gateGrants(t, endpoint, recorded(t, dir, "1796958018.776028-PreToolUse.json"))
		mustFire(t, "PostToolUseFailure", "Bash", recorded(t, dir, "1796958018.978889-PostToolUseFailure.json"))
		if got := d.table.Slots(); got != 0 || !waitForLog(log, "by=PostToolUseFailure") {
			t.Fatalf("the failed build was not released by PostToolUseFailure (%.2f slots):\n%s", got, log.String())
		}
		mustFire(t, "PostToolBatch", "", recorded(t, dir, "1796958019.012327-PostToolBatch.json"))
		if n := strings.Count(log.String(), "release session="); n != 1 {
			t.Errorf("%d releases logged, want the failure's one:\n%s", n, log.String())
		}
	})

	t.Run("a marked background build whose batch text is not a receipt", func(t *testing.T) {
		// The structural rule on its own: a later version that words the receipt differently
		// gets past the hook's text check, and the daemon must still keep a marked launch.
		const dir = "batch-waits-for-post"
		_, d, log := refusalDaemon(t)
		session := payloadField(t, recorded(t, dir, "1796960443.086126-PreToolUse.json"), "session_id")
		d.table.Take(lease.Request{Session: session, Kind: lease.Build, Weight: 1,
			ToolUseID: "toolu_01KCKJcgxvtY2g1kUXBQsYPJ", Class: "medium"})
		mustFire(t, "PostToolUse", "Bash", recorded(t, dir, "1796960447.513369-PostToolUse.json"))
		batch := recorded(t, dir, "1796960450.585072-PostToolBatch.json")
		reworded := strings.Replace(batch, "Command running in background with ID: bwzxi5ofi.", "Started bwzxi5ofi.", 1)
		if reworded == batch {
			t.Fatal("the receipt was not reworded; the test proves nothing")
		}
		mustFire(t, "PostToolBatch", "", reworded)
		if got := d.table.Slots(); got != 1 || strings.Contains(log.String(), "by=PostToolBatch") {
			t.Errorf("the batch released a background build the daemon had marked (%.2f slots):\n%s", got, log.String())
		}
	})

	t.Run("a background receipt whose mark never arrived", func(t *testing.T) {
		// finish ran out of its deadline before the daemon marked the launch: the batch's own
		// receipt text keeps it.
		_, d, log := refusalDaemon(t)
		const dir = "batch-waits-for-post"
		session := payloadField(t, recorded(t, dir, "1796960443.086126-PreToolUse.json"), "session_id")
		d.table.Take(lease.Request{Session: session, Kind: lease.Build, Weight: 1,
			ToolUseID: "toolu_01KCKJcgxvtY2g1kUXBQsYPJ", Class: "medium"})
		mustFire(t, "PostToolBatch", "", recorded(t, dir, "1796960450.585072-PostToolBatch.json"))
		if got := d.table.Slots(); got != 1 || strings.Contains(log.String(), "by=PostToolBatch") {
			t.Errorf("the batch released an unmarked background launch (%.2f slots):\n%s", got, log.String())
		}
	})
}

// TestAnInterruptForAnotherReasonReleasesNothing is clause 5. Only a declined permission
// prompt ends a turn whose builds never ran.
func TestAnInterruptForAnotherReasonReleasesNothing(t *testing.T) {
	declined := recorded(t, "hand-decline", "1796958742.741582-Interrupt.json")
	for _, reason := range []string{"user_cancel", "escape", "", "PERMISSION_DENIED"} {
		t.Run("reason "+reason, func(t *testing.T) {
			endpoint, d, log := refusalDaemon(t)
			gateGrants(t, endpoint, recorded(t, "hand-decline", "1796958740.649028-PreToolUse.json"))
			other := strings.Replace(declined, `"reason":"permission_denied"`, `"reason":"`+reason+`"`, 1)
			if reason == "" {
				other = strings.Replace(declined, `,"reason":"permission_denied"`, "", 1)
			}
			if other == declined {
				t.Fatal("the payload was not rewritten; the test proves nothing")
			}
			mustFire(t, "Interrupt", "", other)
			if got := d.table.Slots(); got != 1 {
				t.Errorf("an Interrupt with reason %q released the build (%.2f slots held)", reason, got)
			}
			if strings.Contains(log.String(), "by=Interrupt") {
				t.Errorf("released by=Interrupt:\n%s", log.String())
			}
		})
	}
}

// TestTheRefusedHookFailsOpen is the rest of clause 3: the hook Claude Code waits on exits 0
// inside its deadline whatever the daemon does, and whatever the payload is.
func TestTheRefusedHookFailsOpen(t *testing.T) {
	cases := []struct {
		name     string
		endpoint func(t *testing.T) string
	}{
		{"no socket at all", func(t *testing.T) string {
			return "unix://" + filepath.Join(sockDir(t), "absent")
		}},
		{"accepts and never replies", func(t *testing.T) string {
			return listenerFunc(t, func(c net.Conn, _ []byte) { select {} })
		}},
		{"answers with rubbish", func(t *testing.T) string {
			return listenerFunc(t, func(c net.Conn, _ []byte) { c.Write([]byte("not json at all\n")) })
		}},
		{"answers an unknown protocol version", func(t *testing.T) string {
			return listenerFunc(t, func(c net.Conn, _ []byte) {
				c.Write([]byte(`{"v":2,"ok":false,"reason":"unsupported_version","supported":[2]}` + "\n"))
			})
		}},
	}
	payloads := []struct{ name, payload string }{
		{"PermissionDenied", recorded(t, "classifier-gated", "1796958050.097535-PermissionDenied.json")},
		{"PostToolBatch", recorded(t, "deny-rule", "1796958064.766661-PostToolBatch.json")},
		{"Interrupt", recorded(t, "hand-decline", "1796958742.741582-Interrupt.json")},
	}
	for _, p := range payloads {
		for _, tc := range cases {
			t.Run(p.name+"/"+tc.name, func(t *testing.T) {
				t.Setenv(transport.EndpointEnv, tc.endpoint(t))
				var stderr strings.Builder
				var code int
				took := timed(func() {
					code = lifecycleHook(strings.NewReader(p.payload), &stderr, transport.Dial{}, hookBudget, buildRefused)
				})
				if code != 0 {
					t.Errorf("exit code = %d, want 0", code)
				}
				if took.exceeds(failOpenCeiling) {
					t.Errorf("took %v, want under %v", took, failOpenCeiling)
				}
			})
		}
	}

	t.Run("malformed payloads", func(t *testing.T) {
		endpoint, d, _ := refusalDaemon(t)
		gateGrants(t, endpoint, recorded(t, "deny-rule", "1796958064.727828-PreToolUse.json"))
		for _, bad := range []string{``, `{"session_id":`, `[]`, `{"hook_event_name":"PostToolBatch","tool_calls":"x"}`,
			`{"hook_event_name":"PostToolBatch","tool_calls":[{"tool_name":"Bash","tool_use_id":7}]}`,
			`{"hook_event_name":"Interrupt","reason":"permission_denied"}`} {
			var code int
			took := timed(func() {
				code = lifecycleHook(strings.NewReader(bad), &strings.Builder{}, transport.Dial{}, hookBudget, buildRefused)
			})
			if code != 0 || took.exceeds(failOpenCeiling) {
				t.Errorf("payload %q: exit %d in %v", bad, code, took)
			}
		}
		if got := d.table.Slots(); got != 1 {
			t.Errorf("a malformed payload released the build (%.2f slots held)", got)
		}
	})
}

// TestRefusedSendsNoSocketForWhatIsNotARefusal: a batch with no Bash call, a denial of another
// tool and an Interrupt for another reason are answered before any I/O. PostToolBatch fires
// after every batch of every session.
func TestRefusedSendsNoSocketForWhatIsNotARefusal(t *testing.T) {
	for _, p := range []string{
		`{"session_id":"s","hook_event_name":"PostToolBatch","tool_calls":[{"tool_name":"Read","tool_use_id":"toolu_r","tool_response":"x"}]}`,
		`{"session_id":"s","hook_event_name":"PermissionDenied","tool_name":"Edit","tool_use_id":"toolu_e"}`,
		`{"session_id":"s","hook_event_name":"Interrupt","source":"user","reason":"user_cancel","prompt_id":"p"}`,
		`{"session_id":"s","hook_event_name":"Stop"}`,
	} {
		if req, ok := buildRefused(decodeForTest(t, p), &strings.Builder{}); ok {
			t.Errorf("payload %s would send %+v", p, req)
		}
	}
}

func decodeForTest(t *testing.T, payload string) lifecyclePayload {
	t.Helper()
	var p lifecyclePayload
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestTheGateSendsThePromptOfABuild: a build carries its prompt_id so an Interrupt can find it;
// a spawn does not, having its own release.
func TestTheGateSendsThePromptOfABuild(t *testing.T) {
	build := recorded(t, "hand-decline", "1796958740.649028-PreToolUse.json")
	spawn := `{"session_id":"s","prompt_id":"c123b215-d6c3-455f-9ba9-61ee2616d1bb","hook_event_name":"PreToolUse",` +
		`"tool_name":"Agent","tool_input":{"description":"d","prompt":"p"},"tool_use_id":"toolu_spawn"}`
	for _, c := range []struct{ name, payload, want string }{
		{"build", build, "c123b215-d6c3-455f-9ba9-61ee2616d1bb"},
		{"spawn", spawn, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := make(chan acquireRequest, 1)
			endpoint := listenerFunc(t, func(conn net.Conn, raw []byte) {
				var req acquireRequest
				json.Unmarshal(raw, &req)
				got <- req
				conn.Write([]byte(`{"v":1,"ok":true}` + "\n"))
			})
			runGateFor(t, endpoint, c.payload, transport.Dial{})
			select {
			case req := <-got:
				if req.PromptID != c.want {
					t.Errorf("prompt_id = %q, want %q", req.PromptID, c.want)
				}
			case <-time.After(time.Second):
				t.Fatal("the gate never contacted the daemon")
			}
		})
	}
}

// TestTheDaemonKeepsABoundedPromptOnABuild: the prompt_id is kept on a build lease only, and
// only in a bounded shape, because it came off the wire.
func TestTheDaemonKeepsABoundedPromptOnABuild(t *testing.T) {
	for _, c := range []struct{ kind, prompt, want string }{
		{"build", "c123b215-d6c3-455f-9ba9-61ee2616d1bb", "c123b215-d6c3-455f-9ba9-61ee2616d1bb"},
		{"build", "../../etc", ""},
		{"build", strings.Repeat("a", 65), ""},
		{"", "c123b215-d6c3-455f-9ba9-61ee2616d1bb", ""},
	} {
		if got := leaseRequestFor(request{Kind: c.kind, PromptID: c.prompt, ToolUseID: "toolu_x"}); got.PromptID != c.want {
			t.Errorf("kind %q prompt %q: lease prompt %q, want %q", c.kind, c.prompt, got.PromptID, c.want)
		}
	}
}

// TestTheRefusedOpNamesOnlyItsOwnEvents: the event becomes the release's by= in daemon.log,
// which is pasted into public issues, so anything else is answered and releases nothing.
func TestTheRefusedOpNamesOnlyItsOwnEvents(t *testing.T) {
	endpoint, d, log := refusalDaemon(t)
	if r := acquireMedium(t, endpoint, "s", "toolu_a"); !r.OK {
		t.Fatal("acquire refused")
	}
	line, err := callRaw(t, endpoint, `{"v":1,"op":"refused","session":"s","hook_event":"rm -rf","refused":["toolu_a"]}`+"\n")
	if err != nil || !strings.Contains(line, `"unknown_event"`) {
		t.Errorf("an unknown event was answered %q (%v), want unknown_event", line, err)
	}
	if got := d.table.Slots(); got != 1 || strings.Contains(log.String(), "rm -rf") {
		t.Errorf("an unknown event released the build (%.2f slots):\n%s", got, log.String())
	}
}
