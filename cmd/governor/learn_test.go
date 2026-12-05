package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/calibrate"
	"github.com/peter3605/claude-governor/internal/config"
	"github.com/peter3605/claude-governor/internal/transport"
)

// GOV-B73: the daemon learns the run-queue baseline from real use. The rule itself is tested in
// internal/calibrate/learn_test.go; these test the daemon's side of it.

var learnT0 = time.Date(2026, 12, 1, 9, 0, 30, 0, time.UTC)

func newTestLearner(t *testing.T) (*learner, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(transport.StateDirEnv, dir)
	var diag bytes.Buffer
	path := filepath.Join(dir, config.File)
	return newLearner(dir, path, &diag, learnT0.Add(-time.Hour)), path, &diag
}

// learnFill gives the learner n hours of eligible use at rq, one sample a second, from start.
func learnFill(l *learner, start time.Time, hours int, rq float64) time.Time {
	for i := 0; i < hours*3600; i++ {
		l.base.Observe(start.Add(time.Duration(i)*time.Second), rq)
	}
	return start.Add(time.Duration(hours) * time.Hour)
}

func loadConfig(t *testing.T, path string) config.Config {
	t.Helper()
	c, err := (&config.FileStore{Path: path}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Done-when clause 3: the learned value never moves while builds are held or waiting, nor for
// LearnSettle after, nor on a reading the wake filter is still correcting.
func TestTheLearnerDoesNotLearnTheLoadItIsMeantToCut(t *testing.T) {
	l, _, _ := newTestLearner(t)
	at := learnT0
	step := func(n int, rq float64, steady, loaded bool) {
		for i := 0; i < n; i++ {
			l.tick(at, rq, steady, loaded)
			at = at.Add(time.Second)
		}
	}
	samples := func() int { got, _ := l.base.Learn(time.Time{}); return got.Samples }

	step(600, 9.0, true, true) // a build held, or a request parked
	if n := samples(); n != 0 {
		t.Fatalf("learned %d samples while a build was held", n)
	}
	step(int(calibrate.LearnSettle.Seconds())-1, 3.0, true, false) // the load average decaying
	if n := samples(); n != 0 {
		t.Fatalf("learned %d samples inside the settle after a build", n)
	}
	step(60, 9.0, false, false) // waking: the frozen pre-sleep reading
	if n := samples(); n != 0 {
		t.Fatalf("learned %d samples while the wake filter was correcting", n)
	}
	step(1, 0.4, true, false)
	step(10, 0.4, true, false)
	if n := samples(); n != 11 {
		t.Fatalf("learned %d samples once quiet, want 11", n)
	}
}

// Done-when clauses 2 and 3: with a day of use, the learned cut is written into config.json,
// with when and from what, beside everything else in the file untouched.
func TestALearnedCutIsRecordedLikeACalibration(t *testing.T) {
	l, path, diag := newTestLearner(t)
	writeConfig(t, path, map[string]any{
		"schema": config.Schema, "b_max": 4, "run_queue_max": 4.40,
		"calibrated_at": "2026-11-20T08:00:00Z", "calibrated_from": "governor calibrate, idle",
		"a_key_from_v2": "kept",
	})
	now := learnFill(l, learnT0, 30, 0.45)
	l.apply(now)

	c := loadConfig(t, path)
	if c.RunQueueSource != config.SourceLearned || c.RunQueueMax != 4.75 {
		t.Fatalf("config holds cut %v from %q, want 4.75 learned", c.RunQueueMax, c.RunQueueSource)
	}
	if c.LearnedAt != now.UTC().Format(time.RFC3339) || !strings.Contains(c.LearnedFrom, "0.45 per core") {
		t.Fatalf("learned provenance %q at %q does not say when or from what", c.LearnedFrom, c.LearnedAt)
	}
	if c.BMax != 4 || c.CalibratedAt != "2026-11-20T08:00:00Z" || c.CalibratedFrom != "governor calibrate, idle" {
		t.Fatalf("the calibration's own record was disturbed: %+v", c)
	}
	if string(c.Unknown["a_key_from_v2"].(json.RawMessage)) != `"kept"` {
		t.Fatalf("an unknown key did not survive: %v", c.Unknown)
	}
	if !strings.Contains(diag.String(), "run-queue cut learned 4.75 (was 4.40, calibrated)") {
		t.Fatalf("no log line for the learned cut:\n%s", diag)
	}
}

// Done-when clause 4: a calibration wins until a day of use has been collected after it.
func TestACalibrationIsNotOverwrittenBeforeADayOfUseAfterIt(t *testing.T) {
	l, path, _ := newTestLearner(t)
	now := learnFill(l, learnT0, 48, 0.45)
	calibrated := now.Add(-23 * time.Hour).UTC().Format(time.RFC3339)
	writeConfig(t, path, map[string]any{
		"schema": config.Schema, "b_max": 4, "run_queue_max": 5.52,
		"calibrated_at": calibrated, "run_queue_source": "calibrate",
	})
	l.apply(now)
	if c := loadConfig(t, path); c.RunQueueMax != 5.52 || c.CutLearned() {
		t.Fatalf("overwrote a calibration 23 h of use after it: %+v", c)
	}
	now = learnFill(l, now, 2, 0.45)
	l.apply(now)
	if c := loadConfig(t, path); c.RunQueueMax != 4.75 || !c.CutLearned() {
		t.Fatalf("still on the calibration after a day of use since it: %+v", c)
	}
}

func TestALearnedCutIsRewrittenOnlyWhenItMoves(t *testing.T) {
	l, path, _ := newTestLearner(t)
	writeConfig(t, path, map[string]any{
		"schema": config.Schema, "run_queue_max": 4.72, "run_queue_source": "learned",
		"learned_at": "2026-11-30T00:00:00Z", "learned_from": "before",
	})
	now := learnFill(l, learnT0, 30, 0.45) // learns 4.75: inside the deadband of 4.72
	l.apply(now)
	if c := loadConfig(t, path); c.LearnedFrom != "before" {
		t.Fatalf("rewrote the config for a 0.03 move: %+v", c)
	}
	now = learnFill(l, now, 72, 0.60)
	l.apply(now)
	if c := loadConfig(t, path); c.RunQueueMax != 4.90 {
		t.Fatalf("did not follow a 0.18 move: %+v", c)
	}
}

func TestNoLearnedCutIsWrittenBeforeADayOfUse(t *testing.T) {
	l, path, _ := newTestLearner(t)
	l.apply(learnFill(l, learnT0, 23, 0.45))
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("wrote a config after 23 h of use (stat: %v)", err)
	}
}

func TestTheWindowSurvivesARestart(t *testing.T) {
	l, path, _ := newTestLearner(t)
	dir := filepath.Dir(path)
	learnFill(l, learnT0, 25, 0.37)
	l.save()
	if _, err := os.Stat(filepath.Join(dir, baselineTempFile)); !os.IsNotExist(err) {
		t.Fatalf("left the staging file behind (stat: %v)", err)
	}
	again := newLearner(dir, path, &bytes.Buffer{}, learnT0)
	a, aok := l.base.Learn(time.Time{})
	b, bok := again.base.Learn(time.Time{})
	if a != b || !aok || !bok {
		t.Fatalf("restart changed the window: %+v/%v -> %+v/%v", a, aok, b, bok)
	}
}

func TestAnUnreadableWindowStartsAgainRatherThanFailing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, baselineFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var diag bytes.Buffer
	l := newLearner(dir, filepath.Join(dir, config.File), &diag, learnT0)
	if got, _ := l.base.Learn(time.Time{}); got.Samples != 0 {
		t.Fatalf("kept %d samples from a corrupt window", got.Samples)
	}
	if !strings.Contains(diag.String(), "starting a new one") {
		t.Fatalf("discarded the window without saying so:\n%s", diag.String())
	}
}

// The hour boundary is where the window is saved and the config considered, and nowhere else.
func TestTheLearnerActsOnTheHour(t *testing.T) {
	l, path, _ := newTestLearner(t)
	learnFill(l, learnT0.Add(-30*time.Hour), 30, 0.45)
	l.hour = learnT0.Unix() / 3600
	l.tick(learnT0.Add(time.Minute), 0.45, true, false)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("acted inside the hour")
	}
	l.tick(learnT0.Add(time.Hour), 0.45, true, false)
	if c := loadConfig(t, path); !c.CutLearned() {
		t.Fatalf("did not act on the hour: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), baselineFile)); err != nil {
		t.Fatalf("did not save the window on the hour: %v", err)
	}
}

// Done-when clause 4: `governor calibrate` replaces a learned cut and says it is a calibration;
// install's calibrate keeps it.
func TestAManualCalibrateReplacesALearnedCutAndInstallKeepsIt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(transport.StateDirEnv, dir)
	path := filepath.Join(dir, config.File)
	learned := map[string]any{
		"schema": config.Schema, "run_queue_max": 4.71, "run_queue_source": "learned",
		"learned_at": "2026-12-01T00:00:00Z", "learned_from": "learned by the daemon",
	}

	writeConfig(t, path, learned)
	var stdout, stderr bytes.Buffer
	if code := calibrateCommand([]string{"--no-probe"}, &stdout, &stdout, &stderr, false, true); code != 0 {
		t.Fatalf("install's calibrate exit %d: %s", code, stderr.String())
	}
	if c := loadConfig(t, path); c.RunQueueMax != 4.71 || !c.CutLearned() || c.LearnedFrom != "learned by the daemon" {
		t.Fatalf("install's calibrate replaced a learned cut: %+v", c)
	}
	if !strings.Contains(stdout.String(), "kept: learned by the daemon") {
		t.Fatalf("install did not say it kept the learned cut:\n%s", stdout.String())
	}

	writeConfig(t, path, learned)
	stdout.Reset()
	if code := runCalibrate([]string{"--no-probe", "--quiet"}, &stdout, &stderr); code != 0 {
		t.Fatalf("calibrate exit %d: %s", code, stderr.String())
	}
	c := loadConfig(t, path)
	if c.RunQueueMax == 0 {
		t.Skip("this runner's load average could not be read, so calibrate measured no cut")
	}
	if c.CutLearned() || c.RunQueueSource != config.SourceCalibrate || c.LearnedAt != "" || c.LearnedFrom != "" {
		t.Fatalf("a manual calibrate left the cut marked learned: %+v", c)
	}
}

// Done-when clause 4: doctor's calibration check says which kind of cut is in force.
func TestDoctorSaysWhichKindOfCutIsInForce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(transport.StateDirEnv, dir)
	path := filepath.Join(dir, config.File)
	from := "governor calibrate; " + strconv.Itoa(runtime.NumCPU()) + " cores"

	writeConfig(t, path, map[string]any{
		"schema": config.Schema, "b_max": 4, "run_queue_max": 4.71,
		"calibrated_at": "2026-11-20T08:00:00Z", "calibrated_from": from,
		"run_queue_source": "learned", "learned_at": "2026-12-01T00:00:00Z",
	})
	d := &diagnosis{}
	d.checkCalibration()
	if got := d.findings[len(d.findings)-1].detail; !strings.Contains(got, "learned 2026-12-01T00:00:00Z from real use") {
		t.Fatalf("learned cut reported as %q", got)
	}

	writeConfig(t, path, map[string]any{
		"schema": config.Schema, "b_max": 4, "run_queue_max": 4.79,
		"calibrated_at": "2026-11-20T08:00:00Z", "calibrated_from": from,
	})
	d = &diagnosis{}
	d.checkCalibration()
	if got := d.findings[len(d.findings)-1].detail; !strings.Contains(got, "calibrated at one moment") {
		t.Fatalf("calibrated cut reported as %q", got)
	}
}
