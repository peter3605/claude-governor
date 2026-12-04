package calibrate

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// feed observes v once a second for n seconds from start, and returns the time after the last.
func feed(b *Baseline, start time.Time, n int, v float64) time.Time {
	for i := 0; i < n; i++ {
		b.Observe(start.Add(time.Duration(i)*time.Second), v)
	}
	return start.Add(time.Duration(n) * time.Second)
}

func TestLearnIsNotOfferedBeforeADayOfUse(t *testing.T) {
	var b Baseline
	feed(&b, t0, LearnMinSamples-1, 0.4)
	if l, ok := b.Learn(time.Time{}); ok {
		t.Fatalf("offered after %d samples: %+v", l.Samples, l)
	}
	b.Observe(t0.Add(48*time.Hour), 0.4)
	l, ok := b.Learn(time.Time{})
	if !ok {
		t.Fatalf("not offered after %d samples", l.Samples)
	}
	if math.Abs(l.Ambient-0.40) > 1e-9 || l.Capped {
		t.Fatalf("ambient %v capped %v, want 0.40", l.Ambient, l.Capped)
	}
}

// A day of use spread over a week of sleeps is still a day of use: the window counts samples,
// not wall clock (the first version did not, and never armed on a laptop that sleeps).
func TestTheWindowIsUseNotWallClock(t *testing.T) {
	var b Baseline
	at := t0
	for day := 0; day < 6; day++ {
		feed(&b, at, 4*3600+1, 0.3)
		at = at.Add(24 * time.Hour)
	}
	l, ok := b.Learn(time.Time{})
	if !ok || l.Samples < LearnMinSamples {
		t.Fatalf("six 4 h days did not arm the learner: %+v ok=%v", l, ok)
	}
}

func TestTheMedianSurvivesLessThanHalfTheWindowUnderLoad(t *testing.T) {
	var b Baseline
	at := feed(&b, t0, 30*3600, 0.35)
	feed(&b, at, 20*3600, 12.0) // a long ungoverned fan-out, under half the samples
	l, _ := b.Learn(time.Time{})
	if l.Capped || math.Abs(l.Ambient-0.35) > 1e-9 {
		t.Fatalf("ambient %v capped %v, want the quiet 0.35", l.Ambient, l.Capped)
	}
}

func TestOldUseLeavesTheWindow(t *testing.T) {
	var b Baseline
	at := feed(&b, t0, LearnWindow, 0.9)
	feed(&b, at, LearnWindow+3600, 0.2)
	l, _ := b.Learn(time.Time{})
	if math.Abs(l.Ambient-0.20) > 1e-9 {
		t.Fatalf("ambient %v after a whole window of 0.2, want 0.20", l.Ambient)
	}
	if l.Samples > LearnWindow+3600 {
		t.Fatalf("window holds %d samples, more than LearnWindow plus an hour", l.Samples)
	}
}

// Done-when clause 4: a calibration is replaced only on a day of use collected after it.
func TestACalibrationIsProtectedForADayOfUseAfterIt(t *testing.T) {
	var b Baseline
	at := feed(&b, t0, 48*3600, 0.4)
	calibrated := at
	at = feed(&b, at, 23*3600, 0.4)
	if l, ok := b.Learn(calibrated); ok {
		t.Fatalf("replaced a calibration after %d samples taken since it", l.SinceSamples)
	}
	feed(&b, at, 3600, 0.4)
	if l, ok := b.Learn(calibrated); !ok {
		t.Fatalf("still protected after %d samples since it", l.SinceSamples)
	}
}

// Done-when clause 3 and the story's trap: a baseline learned through a saturated run must not
// drift up until nothing is cut. This replays the run queue of docs/data/thermal-throttle's
// run A, thirty minutes of sustained saturation recorded on the reference host, over and over
// until the window holds nothing else.
func TestASaturatedRunIsHeldAtTheCap(t *testing.T) {
	rq := readRunQueue(t, "../../docs/data/thermal-throttle/run-A-saturate.tsv")
	var b Baseline
	at := t0
	for n := 0; n < LearnWindow+3600; {
		for _, v := range rq {
			b.Observe(at, v)
			at = at.Add(time.Second)
			n++
		}
	}
	l, ok := b.Learn(time.Time{})
	if !ok || !l.Capped || l.Ambient != LearnCap {
		t.Fatalf("saturated replay learned %+v ok=%v, want held at the %.2f cap", l, ok, LearnCap)
	}
	if got, want := LearnedCut(l), BuildHeadroom+LearnCap; math.Abs(got-want) > 1e-9 {
		t.Fatalf("cut %v, want %v: the most a learned cut can ever be", got, want)
	}
}

func readRunQueue(t *testing.T, path string) []float64 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	col := -1
	var out []float64
	for sc.Scan() {
		fields := strings.Split(sc.Text(), "\t")
		if col < 0 {
			for i, h := range fields {
				if h == "runqueue" {
					col = i
				}
			}
			continue
		}
		if len(fields) <= col {
			continue // the summary lines at the foot of the recording
		}
		v, err := strconv.ParseFloat(fields[col], 64)
		if err == nil {
			out = append(out, v)
		}
	}
	// The run's first minutes are the load average still climbing; what is tested is the
	// saturated stretch, so require that the recording reaches it.
	sat := 0
	for _, v := range out {
		if v >= LearnCap {
			sat++
		}
	}
	if col < 0 || 2*sat < len(out) {
		t.Fatalf("%s: %d of %d samples saturated; not the recording this test is about", path, sat, len(out))
	}
	return out
}

func TestEligible(t *testing.T) {
	now := t0
	cases := []struct {
		name       string
		steady     bool
		lastLoaded time.Time
		want       bool
	}{
		{"quiet for longer than the settle", true, now.Add(-LearnSettle), true},
		{"a build released just now", true, now.Add(-LearnSettle + time.Second), false},
		{"a build still held", true, now.Add(time.Minute), false},
		{"waking from a sleep", false, now.Add(-time.Hour), false},
	}
	for _, c := range cases {
		if got := Eligible(now, c.steady, c.lastLoaded); got != c.want {
			t.Errorf("%s: Eligible = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSupersedes(t *testing.T) {
	cases := []struct {
		learned, inForce float64
		want             bool
	}{
		{4.70, 0, true},
		{4.70, 4.79, true},
		{4.70, 4.75, true},
		{4.70, 4.74, false},
		{4.70, 4.70, false},
		{4.70, 6.59, true},
	}
	for _, c := range cases {
		if got := Supersedes(c.learned, c.inForce); got != c.want {
			t.Errorf("Supersedes(%v, %v) = %v, want %v", c.learned, c.inForce, got, c.want)
		}
	}
}

func TestBaselineRoundTripsThroughJSON(t *testing.T) {
	var b Baseline
	feed(&b, t0, 26*3600, 0.37)
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var back Baseline
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	a, aok := b.Learn(time.Time{})
	c, cok := back.Learn(time.Time{})
	if a != c || aok != cok || back.Schema != BaselineSchema {
		t.Fatalf("round trip changed the answer: %+v/%v -> %+v/%v (schema %d)", a, aok, c, cok, back.Schema)
	}
	if len(raw) > 32<<10 {
		t.Fatalf("a full day is %d bytes on disk", len(raw))
	}
}

func TestObserveIgnoresReadingsThatAreNotOne(t *testing.T) {
	var b Baseline
	for _, v := range []float64{math.NaN(), math.Inf(1), -0.1} {
		b.Observe(t0, v)
	}
	if l, _ := b.Learn(time.Time{}); l.Samples != 0 {
		t.Fatalf("recorded %d samples from non-readings", l.Samples)
	}
}

func TestLearnedProvenanceSaysWhatItWasLearnedFrom(t *testing.T) {
	l := Learned{Ambient: 0.41, Samples: 70 * 3600}
	got := LearnedProvenance(l, t0)
	for _, want := range []string{"2026-12-01T09:00:00Z", "70.0 h of use", "0.41 per core", "ambient + 4.30"} {
		if !strings.Contains(got, want) {
			t.Errorf("provenance %q lacks %q", got, want)
		}
	}
}
