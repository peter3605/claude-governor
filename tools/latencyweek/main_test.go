package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// A daemon.log excerpt in the exact shape cmd/governor/latencylog.go writes, with the lines
// this tool must skip around it: an untimestamped start-up line, a budget line, and a cut that
// moves between the two windows.
const fixtureLog = `governor daemon: config /x/config.json: found, calibrated 2026-11-01T19:29:01Z (b_max 3, run-queue cut 4.64)
governor daemon: run-queue threshold 4.64, calibrated for this host (2026-11-01T19:29:01Z)
2026-12-01T00:00:00Z governor daemon: run-queue threshold 2.00, calibrated for this host (2026-12-01T00:00:00Z)
2026-12-01T00:05:00Z budget cut 4->2 cause=run-queue rq=3.10 cut=2.00 ceiling=4
2026-12-01T00:10:00Z governor daemon: latency op=status load=calm n=300 window=10m0s total=0.66/2.10/4.86ms sched=0.01/0.05/0.09ms read=0.02/0.23/0.45ms dispatch=0.66/2.10/4.58ms write=0.02/0.13/0.22ms
2026-12-01T00:10:00Z governor daemon: latency op=acquire load=calm n=4 window=10m0s total=0.16/0.29/0.29ms sched=0.02/0.02/0.02ms read=0.11/0.12/0.12ms dispatch=0.02/0.14/0.14ms write=0.01/0.05/0.05ms
2026-12-01T00:10:00Z governor daemon: latency lock=machine contended=23 window=10m0s wait=0.66/1.58/1.58ms
2026-12-01T00:15:00Z governor daemon: run-queue threshold 8.00, calibrated for this host (2026-12-01T00:15:00Z)
2026-12-01T00:20:00Z governor daemon: latency op=status load=busy n=100 window=10m0s total=3.15/113.72/113.72ms sched=0.04/6.20/6.20ms read=0.11/15.60/15.60ms dispatch=2.62/113.45/113.45ms write=0.08/11.73/11.73ms
2026-12-01T00:20:00Z governor daemon: latency op=acquire load=busy n=2 window=10m0s total=0.50/120.00/120.00ms sched=0.02/0.02/0.02ms read=0.11/0.12/0.12ms dispatch=0.30/119.80/119.80ms write=0.01/0.05/0.05ms
2026-12-01T00:20:00Z governor daemon: latency lock=lease contended=5 window=10m0s wait=1.00/90.00/110.00ms
`

func mustParse(t *testing.T) ([]opLine, []lockLine, []cutAt) {
	t.Helper()
	ops, locks, cuts, err := parseLog(strings.NewReader(fixtureLog))
	if err != nil {
		t.Fatal(err)
	}
	return ops, locks, cuts
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// TestParseLogReadsEveryLatencyLineAndSkipsTheRest pins the parser to the daemon's format.
// A field the regexp silently stopped matching would drop lines, and a week's report built
// from a fraction of the windows reads exactly like a quiet week.
func TestParseLogReadsEveryLatencyLineAndSkipsTheRest(t *testing.T) {
	ops, locks, cuts := mustParse(t)
	if len(ops) != 4 || len(locks) != 2 {
		t.Fatalf("parsed %d op and %d lock lines, want 4 and 2", len(ops), len(locks))
	}
	// Untimestamped lines carry no time to place a cut at, so only the two stamped ones count.
	if len(cuts) != 2 || cuts[0].Cut != 2 || cuts[1].Cut != 8 {
		t.Fatalf("cuts = %+v, want 2.00 then 8.00", cuts)
	}
	s := ops[2]
	if s.Op != "status" || s.Load != "busy" || s.N != 100 || s.Window != 10*time.Minute {
		t.Fatalf("op line = %+v", s)
	}
	want := map[string]stat{
		"total": {3.15, 113.72, 113.72}, "sched": {0.04, 6.20, 6.20}, "read": {0.11, 15.60, 15.60},
		"dispatch": {2.62, 113.45, 113.45}, "write": {0.08, 11.73, 11.73},
	}
	for name, w := range want {
		if s.Phase[name] != w {
			t.Errorf("%s = %+v, want %+v", name, s.Phase[name], w)
		}
	}
	if l := locks[1]; l.Lock != "lease" || l.Contended != 5 || l.Wait != (stat{1, 90, 110}) {
		t.Errorf("lock line = %+v", l)
	}
	if dominant(s) != "dispatch" {
		t.Errorf("dominant = %q, want dispatch", dominant(s))
	}
}

// TestEachSecondIsJudgedAgainstTheCutInForceThen guards the join clause 2 rests on. The cut
// moves when calibration runs; judging a whole window by the cut at its end would call the
// first half of this one loaded against a threshold that did not exist yet.
func TestEachSecondIsJudgedAgainstTheCutInForceThen(t *testing.T) {
	_, _, cuts := mustParse(t)
	if _, ok := cutAtTime(cuts, at("2026-11-30T23:59:59Z")); ok {
		t.Error("a cut was reported before the first one logged")
	}
	trace := dedupe([]sample{
		{at("2026-12-01T00:12:00Z"), 3}, // above 2.00
		{at("2026-12-01T00:14:00Z"), 3}, // above 2.00
		{at("2026-12-01T00:16:00Z"), 3}, // below 8.00
		{at("2026-12-01T00:18:00Z"), 9}, // above 8.00
		{at("2026-12-01T00:18:00Z"), 9}, // the same second from an overlapping rotation
		{at("2026-12-01T00:25:00Z"), 9}, // after the window
	})
	w := windowOf(trace, cuts, at("2026-12-01T00:20:00Z"), 10*time.Minute)
	if w.Seconds != 4 || w.Above != 3 || w.MaxRQ != 9 || w.Cut != 8 {
		t.Fatalf("window = %+v, want 4 seconds, 3 above, max 9, ending under cut 8", w)
	}
}

// TestWeightedMedianFollowsTheExchangesNotTheWindows: a window of 300 status replies must
// outweigh one of 3, or one quiet slow window would set the week's typical p99.
func TestWeightedMedianFollowsTheExchangesNotTheWindows(t *testing.T) {
	if got := weightedMedian([]float64{1, 100}, []int{300, 3}); got != 1 {
		t.Errorf("weighted median = %v, want 1", got)
	}
	if got := weightedMedian(nil, nil); got != 0 {
		t.Errorf("empty weighted median = %v, want 0", got)
	}
}

// TestGateVerdictNamesTheDeadlineMissEvenWhenP99Passes is clause 4's reading. The clause
// judges loaded p99 against 70 ms, and that can pass while one acquire still ran past the
// deadline. The second fact must reach the report rather than hide behind the first.
func TestGateVerdictNamesTheDeadlineMissEvenWhenP99Passes(t *testing.T) {
	ops, _, _ := mustParse(t)
	var acq []opLine
	for _, l := range ops {
		if l.Op == "acquire" {
			acq = append(acq, l)
		}
	}
	calm := summarise(acq[:1])
	got := gateVerdict(calm, acq, 100, 30)
	if !strings.Contains(got, "p99 inside") {
		t.Errorf("verdict on a 0.29 ms p99 is not inside:\n%s", got)
	}
	if !strings.Contains(got, "12-01T00:20Z") || !strings.Contains(got, "120.00 ms") {
		t.Errorf("the 120 ms acquire is not named:\n%s", got)
	}

	got = gateVerdict(summarise(acq), acq, 100, 30)
	if !strings.Contains(got, "p99 OUTSIDE") {
		t.Errorf("a 120 ms loaded p99 is not outside 70 ms:\n%s", got)
	}
}

// TestRunRefusesARangeWithNoLatencyLines: a log from a release before GOV-B67, or a range that
// misses the week, must be an error and not an empty report that reads as no latency at all.
func TestRunRefusesARangeWithNoLatencyLines(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/daemon.log"
	if err := os.WriteFile(log, []byte("2026-12-01T00:00:00Z budget cut 4->2 cause=run-queue rq=3 cut=2 ceiling=4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := run(log, "2026-12-01T00:00:00Z", "", nil, report{loaded: .5, slow: 20, gate: 100, margin: 30}, &out)
	if err != errNoOps {
		t.Fatalf("err = %v, want errNoOps", err)
	}
}
