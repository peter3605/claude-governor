package trace

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sampleAt is the sampler's record for one moment, numbered so a test can look for it.
func sampleAt(at time.Time, i int) Record {
	return Record{
		TS: at.UTC().Format(time.RFC3339Nano), Kind: KindSample,
		Sample: &Sample{Cores: 8, ClaudeProcs: i, Thermal: "nominal"},
	}
}

// newKeeper is a Keeper on a clock the test owns, failing the test on any reported error.
func newKeeper(t *testing.T, now *time.Time) *Keeper {
	t.Helper()
	k, err := NewKeeper(func(err error) { t.Errorf("keeper: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	k.now = func() time.Time { return *now }
	t.Cleanup(k.Close)
	return k
}

// readable is every sample number a reader of the whole log can find.
func readable(t *testing.T) map[int]bool {
	t.Helper()
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f.Path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f.Path, ".gz") {
			gz, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				t.Fatalf("%s: %v", f.Path, err)
			}
			if b, err = io.ReadAll(gz); err != nil {
				t.Fatalf("%s: %v", f.Path, err)
			}
		}
		for _, l := range strings.Split(string(b), "\n") {
			var n int
			if i := strings.Index(l, `"claude_procs":`); i >= 0 {
				fmt.Sscanf(l[i:], `"claude_procs":%d`, &n)
				seen[n] = true
			}
		}
	}
	return seen
}

func weekNames(dir string) []string {
	var out []string
	for _, f := range weekFiles(dir) {
		out = append(out, filepath.Base(f.Path))
	}
	return out
}

// TestTheSamplerKeepsItsLastWeek runs the sampler's own loop, write then Tick, over twenty days
// at one sample every ten minutes, with a bound that rotates about every eight hours.
func TestTheSamplerKeepsItsLastWeek(t *testing.T) {
	dir := stateDir(t)
	boundAt(t, 10<<10)
	const step = 10 * time.Minute
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := start

	w, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	k := newKeeper(t, &now)
	n := int(20 * 24 * time.Hour / step)
	for i := 1; i <= n; i++ {
		now = start.Add(time.Duration(i) * step)
		if err := w.Write(sampleAt(now, i)); err != nil {
			t.Fatal(err)
		}
		k.Tick()
		k.Close() // the clock here outruns any goroutine; let each sweep finish
	}

	files := weekFiles(dir)
	if len(files) < 5 {
		t.Fatalf("only %d kept files; the run did not cross several rotations", len(files))
	}
	seen := readable(t)
	for i := 1; i <= n; i++ {
		if at := start.Add(time.Duration(i) * step); !at.Before(now.Add(-KeepFor)) && !seen[i] {
			t.Fatalf("the sample from %s, inside the last %s, is gone", at, KeepFor)
		}
	}
	// Whole generations are removed, so what is left may reach back one generation further.
	for i := 1; i <= n/2; i++ {
		if seen[i] {
			t.Fatalf("sample %d, over %s old, is still kept", i, now.Sub(start.Add(time.Duration(i)*step)))
		}
	}
	for _, f := range files {
		if f.at.Before(now.Add(-KeepFor - sweepEvery)) {
			t.Errorf("%s ended over a week ago and was not removed", f.Path)
		}
		if !strings.HasSuffix(f.Path, ".gz") {
			t.Errorf("%s was never compressed", f.Path)
		}
	}
	for _, tmp := range []string{weekLinkTemp, weekGzipTemp} {
		if _, err := os.Lstat(filepath.Join(dir, tmp)); err == nil {
			t.Errorf("staging file %s left behind", tmp)
		}
	}
}

// The cap holds whatever the age, takes the oldest first, and never takes a file whose name
// this package did not write.
func TestTheKeptWeekIsCapped(t *testing.T) {
	dir := stateDir(t)
	old := KeepMaxBytes
	KeepMaxBytes = 250
	t.Cleanup(func() { KeepMaxBytes = old })

	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	var names []string
	for h := 5; h >= 1; h-- {
		name := weekPrefix + now.Add(-time.Duration(h)*time.Hour).Format(weekStamp) + ".jsonl.gz"
		names = append(names, name)
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, 100), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	theirs := []string{"samples.week-mine.jsonl.gz", "samples.jsonl.gz"}
	for _, name := range theirs {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, 1000), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k := newKeeper(t, &now)
	k.Tick()
	k.Close()

	if got, want := fmt.Sprint(weekNames(dir)), fmt.Sprint(names[3:]); got != want {
		t.Errorf("kept %s, want the newest two, %s", got, want)
	}
	for _, name := range theirs {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("pruned a file that is not ours: %v", err)
		}
	}
}

// Two rotations close together must not replace a generation the sampler has not linked yet.
// The gate is the writer here, and the sampler gets no turn until both would have happened.
func TestCloseRotationsDoNotLoseAGeneration(t *testing.T) {
	dir := stateDir(t)
	boundAt(t, 2<<10)
	rotateGrace = time.Minute // boundAt restores it

	now := time.Now()
	const n = 30 // about three bounds' worth
	for i := 1; i <= n; i++ {
		if err := Append(sampleAt(now, i)); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(filepath.Join(dir, "samples.jsonl")); err == nil && fi.Size() > MaxBytes+1<<10 {
			break // well past the bound and still not rotated: the grace held
		}
	}
	if seen := readable(t); !seen[1] {
		t.Fatal("the first generation was replaced before the sampler could link it")
	}

	// The sampler takes its turn, the grace passes, and the held-back rotation happens.
	k := newKeeper(t, &now)
	k.Tick()
	k.Close()
	past := time.Now().Add(-2 * rotateGrace)
	if err := os.Chtimes(filepath.Join(dir, "samples.jsonl"+RotatedSuffix), past, past); err != nil {
		t.Fatal(err)
	}
	if err := Append(sampleAt(now, n+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "samples.jsonl")); err == nil {
		t.Fatal("the full live file was not rotated once the grace had passed")
	}
	if seen := readable(t); !seen[1] || !seen[n+1] {
		t.Error("a generation was lost across the two rotations")
	}
}

// A sampler killed between the link and the compression leaves a plain file; the next one
// compresses it, and does not keep the .1 it finds there a second time.
func TestARestartedSamplerFinishesAndDoesNotDuplicate(t *testing.T) {
	dir := stateDir(t)
	now := time.Now()
	if err := Append(sampleAt(now, 1)); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "samples.jsonl")
	if err := os.Rename(live, live+RotatedSuffix); err != nil { // a rotation
		t.Fatal(err)
	}
	if err := newKeeper(t, &now).link(); err != nil {
		t.Fatal(err)
	}
	if got := weekNames(dir); len(got) != 1 || strings.HasSuffix(got[0], ".gz") {
		t.Fatalf("after the link: %v, want one plain file", got)
	}
	for i := 0; i < 2; i++ {
		k := newKeeper(t, &now)
		k.Tick()
		k.Close()
		if got := weekNames(dir); len(got) != 1 || !strings.HasSuffix(got[0], ".gz") {
			t.Fatalf("restart %d: %v, want one compressed file", i+1, got)
		}
	}
	if !readable(t)[1] {
		t.Error("the record did not survive")
	}
}
