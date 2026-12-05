package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/transport"
)

// Tests for a user's own status line running under the governor's (GOV-B69).

// The command install writes survives a real /bin/sh and comes back as the same spec, for the
// commands people actually write: quotes of both kinds, pipes, $vars, a subshell, a newline.
// It is run through sh rather than checked against a parser of our own, because sh is what
// splits it in production.
func TestWrappedCommandSurvivesTheShell(t *testing.T) {
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	// A stand-in binary that writes each argument it was given, NUL-terminated.
	writeFileT(t, filepath.Join(dir, "governor"), "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done > "+argv+"\n")
	if err := os.Chmod(filepath.Join(dir, "governor"), 0o755); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "governor")

	for _, w := range []wrapSpec{
		{Command: "~/bin/my-own-statusline.sh"},
		{Command: `input=$(cat); echo "$(echo "$input" | jq -r '.model.display_name') in $PWD"`, Every: 10},
		{Command: `printf 'it'"'"'s; a | b & c # d'`},
		{Command: "echo one\necho two"},
		{Command: `bash -c 'echo \'nested\''`, Every: 1},
	} {
		cmd := wrappedStatuslineCommand(binary, w)

		got, wrapped, ours := parseGovernorStatusline(cmd, binary)
		if !ours || !wrapped || got != w {
			t.Errorf("parseGovernorStatusline(%q) = %+v wrapped=%v ours=%v, want %+v", cmd, got, wrapped, ours, w)
		}

		if out, err := exec.Command("/bin/sh", "-c", cmd).CombinedOutput(); err != nil {
			t.Fatalf("sh -c %q: %v\n%s", cmd, err, out)
		}
		raw, err := os.ReadFile(argv)
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		if len(args) == 0 || args[0] != "statusline" {
			t.Fatalf("the shell passed %q, want statusline first", args)
		}
		got, ok := parseWrapArgs(args[1:])
		if !ok || got != w {
			t.Errorf("after the shell, %q parsed as %+v (ok=%v), want %+v", args[1:], got, ok, w)
		}
	}
}

// Ours is still recognised as ours in every form install writes, and nothing else is.
func TestGovernorStatuslineRecognition(t *testing.T) {
	const bin = "/x/.claude/skills/build-governor/bin/governor"
	for _, tc := range []struct {
		cmd           string
		ours, wrapped bool
	}{
		{bin + " statusline", true, false},
		{bin + " statusline --wrap 'my.sh'", true, true},
		{bin + " statusline --wrap-every 5 --wrap 'my.sh'", true, true},
		{"/opt/homebrew/bin/governor statusline --wrap 'a'\\''b'", true, true},
		{"my.sh", false, false},
		{"my.sh; " + bin + " statusline", false, false},
		{bin + " statusline --wrap my.sh", false, false},         // not our quoting
		{bin + " statusline --wrap 'my.sh' extra", false, false}, // trailing text
		{bin + " statusline --wrap ''", false, false},            // nothing to run
		{bin + " statusline --verbose", false, false},            // a flag we never write
		{"/usr/bin/other statusline --wrap 'x'", false, false},   // another program
	} {
		_, wrapped, ours := parseGovernorStatusline(tc.cmd, bin)
		if ours != tc.ours || wrapped != tc.wrapped {
			t.Errorf("%q: ours=%v wrapped=%v, want ours=%v wrapped=%v", tc.cmd, ours, wrapped, tc.ours, tc.wrapped)
		}
	}
}

// runWrapped drives one wrapped status line against a scripted daemon and returns its lines.
func runWrapped(t *testing.T, endpoint string, w wrapSpec, payload string, theirBudget time.Duration) ([]string, time.Duration, string) {
	t.Helper()
	t.Setenv(transport.EndpointEnv, endpoint)
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := wrappedStatuslineCommandRun(strings.NewReader(payload), &stdout, &stderr, w, transport.Dial{}, statuslineContentBudget, theirBudget, 0)
	took := time.Since(start)
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	out := strings.TrimSuffix(stdout.String(), "\n")
	return strings.Split(out, "\n"), took, stderr.String()
}

const oursLine = "3/5 slots - cpu 61% - thermal ok"

func wrapDaemon(t *testing.T) string {
	t.Helper()
	endpoint, _, _ := statusDaemon(t, statusReply{
		V: protocolVersion, Budget: 5, InUse: 3, Slots: 3, CPU: f64(0.61), Thermal: "nominal",
	})
	return endpoint
}

// Theirs first, with exactly the stdin Claude Code sent; ours last.
func TestWrappedStatuslinePrintsTheirsThenOurs(t *testing.T) {
	isolateState(t)
	endpoint := wrapDaemon(t)
	got := filepath.Join(t.TempDir(), "stdin")

	lines, _, stderr := runWrapped(t, endpoint,
		wrapSpec{Command: "cat > " + shQuote(got) + "; echo; echo 'mine 1'; echo '  '; echo 'mine 2'"},
		sampleStatusLinePayload, time.Second)

	want := []string{"mine 1", "mine 2", oursLine}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("printed %q, want %q (stderr: %s)", lines, want, stderr)
	}
	if b, _ := os.ReadFile(got); string(b) != sampleStatusLinePayload {
		t.Errorf("their command got stdin %q, want the payload unchanged", b)
	}
}

// Whatever their command does, the governor's line is printed, alone, and on time.
func TestWrappedStatuslineSurvivesEveryFailure(t *testing.T) {
	endpoint := wrapDaemon(t)
	const budget = 300 * time.Millisecond
	for _, tc := range []struct{ name, cmd string }{
		{"exits non-zero", "echo mine; exit 3"},
		{"not found", "/nonexistent/statusline.sh"},
		{"hangs", "echo mine; sleep 30"},
		{"hangs in a child holding stdout", "(sleep 30; echo late) & echo mine; wait"},
		{"prints binary", `printf 'mine\000\377\376'`},
		{"prints too much", "head -c 100000 /dev/zero | tr '\\000' x"},
		{"prints nothing", "true"},
		{"reads no stdin", "exec 0<&-; echo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateState(t)
			lines, took, stderr := runWrapped(t, endpoint, wrapSpec{Command: tc.cmd}, sampleStatusLinePayload, budget)
			if len(lines) != 1 || lines[0] != oursLine {
				t.Errorf("printed %q, want only the governor's line (stderr: %s)", lines, stderr)
			}
			if took > budget+time.Second {
				t.Errorf("took %v with a %v budget for their command", took, budget)
			}
		})
	}
}

// A hung command's children are killed with it, not left running.
func TestWrappedStatuslineKillsWhatItStarted(t *testing.T) {
	isolateState(t)
	endpoint := wrapDaemon(t)
	marker := filepath.Join(t.TempDir(), "survived")
	runWrapped(t, endpoint, wrapSpec{Command: "(sleep 1; touch " + shQuote(marker) + ") & sleep 30"},
		sampleStatusLinePayload, 200*time.Millisecond)
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a child of the timed-out command was still running a second later")
	}
}

// Their command runs as often as it did before install, not on every governor refresh.
func TestWrappedStatuslineRunsTheirsOnlyWhenSomethingChanged(t *testing.T) {
	isolateState(t)
	endpoint := wrapDaemon(t)
	count := filepath.Join(t.TempDir(), "runs")
	w := wrapSpec{Command: "echo x >> " + shQuote(count) + "; echo \"run $(wc -l < " + shQuote(count) + " | tr -d ' ')\""}
	runs := func() int {
		b, _ := os.ReadFile(count)
		return strings.Count(string(b), "\n")
	}
	payload := func(session string, durationMS int, model string) string {
		b, _ := json.Marshal(map[string]any{
			"session_id": session,
			"model":      map[string]any{"id": model},
			"cost":       map[string]any{"total_cost_usd": 0.5, "total_duration_ms": durationMS},
		})
		return string(b)
	}

	lines, _, _ := runWrapped(t, endpoint, w, payload("s1", 1000, "a"), time.Second)
	if lines[0] != "run 1" || runs() != 1 {
		t.Fatalf("first refresh printed %q after %d runs, want run 1", lines, runs())
	}
	// An idle timer refresh: only the duration moved. Cached.
	lines, _, _ = runWrapped(t, endpoint, w, payload("s1", 3000, "a"), time.Second)
	if lines[0] != "run 1" || runs() != 1 {
		t.Errorf("an idle refresh printed %q after %d runs, want the cached run 1", lines, runs())
	}
	// Something real changed. Run again.
	lines, _, _ = runWrapped(t, endpoint, w, payload("s1", 3000, "b"), time.Second)
	if lines[0] != "run 2" || runs() != 2 {
		t.Errorf("a changed payload printed %q after %d runs, want run 2", lines, runs())
	}
	// Another session has its own entry.
	lines, _, _ = runWrapped(t, endpoint, w, payload("s2", 3000, "b"), time.Second)
	if lines[0] != "run 3" || runs() != 3 {
		t.Errorf("a second session printed %q after %d runs, want run 3", lines, runs())
	}
	// With their own refreshInterval, an unchanged payload runs again once that has passed.
	every := w
	every.Every = 1
	runWrapped(t, endpoint, every, payload("s3", 0, "b"), time.Second)
	before := runs()
	runWrapped(t, endpoint, every, payload("s3", 0, "b"), time.Second)
	if runs() != before {
		t.Errorf("ran again inside its own refreshInterval")
	}
	time.Sleep(1100 * time.Millisecond)
	runWrapped(t, endpoint, every, payload("s3", 0, "b"), time.Second)
	if runs() != before+1 {
		t.Errorf("did not run again after its own refreshInterval had passed")
	}
}

// A command that times out shows its last good output rather than nothing.
func TestWrappedStatuslineShowsTheLastOutputOnATimeout(t *testing.T) {
	isolateState(t)
	endpoint := wrapDaemon(t)
	slow := filepath.Join(t.TempDir(), "slow")
	w := wrapSpec{Command: "if [ -e " + shQuote(slow) + " ]; then sleep 30; fi; echo fast", Every: 1}
	p := `{"session_id":"s1"}`

	runWrapped(t, endpoint, w, p, time.Second)
	writeFileT(t, slow, "")
	time.Sleep(1100 * time.Millisecond)
	lines, _, _ := runWrapped(t, endpoint, w, p, 200*time.Millisecond)
	if len(lines) != 2 || lines[0] != "fast" {
		t.Errorf("printed %q on a timeout, want the last output then ours", lines)
	}
}

// The cache stays bounded however many sessions come and go.
func TestWrappedCacheIsBounded(t *testing.T) {
	dir := isolateState(t)
	for i := 0; i < wrappedCacheSessions+10; i++ {
		writeWrappedCache(os.Stderr, wrappedStore{
			Session: "s" + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Entry:   wrappedEntry{Key: "k", Output: "o", At: time.Now().Add(time.Duration(i) * time.Second)},
		})
	}
	if n := len(readWrappedCache().Sessions); n != wrappedCacheSessions {
		t.Errorf("cache holds %d sessions, want %d", n, wrappedCacheSessions)
	}
	if left := strays(t, dir); len(left) > 0 {
		t.Errorf("left staging files: %v", left)
	}
}

// A script that already calls `governor statusline` itself — the --no-statusline recipe — and is
// then wrapped by an upgrade must not show the governor's line twice. The wrapper marks the
// command's environment, and the nested call prints nothing.
func TestWrappedScriptThatCallsTheGovernorShowsOneLine(t *testing.T) {
	isolateState(t)
	endpoint := wrapDaemon(t)
	lines, _, stderr := runWrapped(t, endpoint,
		wrapSpec{Command: `echo "mine ${` + wrappedEnv + `:-unset}"`}, sampleStatusLinePayload, time.Second)
	want := []string{"mine 1", oursLine}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("printed %q, want %q: the command must see %s (stderr: %s)", lines, want, wrappedEnv, stderr)
	}

	t.Setenv(wrappedEnv, "1")
	t.Setenv(transport.EndpointEnv, endpoint)
	var stdout, errOut bytes.Buffer
	if code := runStatusline(nil, &stdout, &errOut); code != 0 {
		t.Errorf("nested statusline exit %d, want 0", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("nested statusline printed %q, want nothing: the wrapper prints the governor's line", stdout.String())
	}
}
