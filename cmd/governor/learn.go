package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/peter3605/claude-governor/internal/calibrate"
	"github.com/peter3605/claude-governor/internal/config"
)

// The daemon learns this host's ambient run queue from its own one-second samples and writes
// the cut that follows from it into config.json (GOV-B73, design.md section 5.2a). The rule
// and every constant in it live in internal/calibrate/learn.go, beside the derivation a
// calibration uses; this file is the daemon's side: which ticks are eligible, where the
// window is kept across restarts, and when config.json is written.

// baselineFile is the learner's window inside the state directory, and baselineTempFile the
// fixed name it is staged under before the rename. Both are listed in design.md section 13.3
// and removed by uninstall; the temp name is fixed for surfaceTempFile's reason, and only the
// sampling goroutine writes it.
const (
	baselineFile     = "baseline.json"
	baselineTempFile = "baseline.json.tmp"
)

// learner is the daemon's run-queue learner. Only the sampling goroutine touches it, so it
// has no lock of its own.
type learner struct {
	// window is where the baseline is persisted, and configPath the config.json the learned
	// cut is written into.
	window     string
	configPath string
	diag       io.Writer

	base calibrate.Baseline
	// lastLoaded is the last tick on which a build lease was held or a request was waiting.
	// It starts at the daemon's start, because a daemon is started by a gate that is about to
	// hold something, and the load average already carries whatever came before it.
	lastLoaded time.Time
	// hour is the wall-clock hour the learner last evaluated in; a tick in a new one saves the
	// window and considers the config.
	hour int64
}

// newLearner loads the persisted window, or starts an empty one. A window that cannot be read
// is discarded with a line in the log, never a failure: it holds observations that cost a day
// of use to reacquire, and the cut in force is unaffected either way.
func newLearner(stateDir, configPath string, diag io.Writer, now time.Time) *learner {
	l := &learner{
		window:     filepath.Join(stateDir, baselineFile),
		configPath: configPath,
		diag:       diag,
		lastLoaded: now,
		hour:       now.Unix() / 3600,
	}
	raw, err := os.ReadFile(l.window)
	switch {
	case os.IsNotExist(err):
	case err != nil:
		fmt.Fprintf(diag, "governor daemon: learned baseline %s: %v; starting a new one\n", l.window, err)
	default:
		var b calibrate.Baseline
		if err := json.Unmarshal(raw, &b); err != nil || b.Schema != calibrate.BaselineSchema {
			fmt.Fprintf(diag, "governor daemon: learned baseline %s is unreadable or from another version; starting a new one\n", l.window)
		} else {
			l.base = b
		}
	}
	return l
}

// tick is one sampling tick. rq is the run queue per core the loop acted on, steady whether
// the wake filter trusted it, and loaded whether a build lease was held or a request waiting.
func (l *learner) tick(now time.Time, rq float64, steady, loaded bool) {
	if loaded {
		l.lastLoaded = now
	}
	if calibrate.Eligible(now, steady, l.lastLoaded) {
		l.base.Observe(now, rq)
	}
	if h := now.Unix() / 3600; h != l.hour {
		l.hour = h
		l.save()
		l.apply(now)
	}
}

// save writes the window atomically. A failure is logged and costs nothing but persistence:
// the window in memory carries on.
func (l *learner) save() {
	raw, err := json.Marshal(l.base)
	if err != nil {
		return
	}
	tmp := filepath.Join(filepath.Dir(l.window), baselineTempFile)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		fmt.Fprintf(l.diag, "governor daemon: save learned baseline: %v\n", err)
		return
	}
	if err := os.Rename(tmp, l.window); err != nil {
		fmt.Fprintf(l.diag, "governor daemon: save learned baseline: %v\n", err)
	}
}

// apply writes the learned cut into config.json when the window has earned it and it has
// moved, and does nothing otherwise. The daemon's next tick reloads the file like any other
// change to it, so the log's "run-queue threshold" line names the level actually in force.
//
// A CALIBRATION IS PROTECTED FOR A DAY OF USE AFTER IT (Done-when clause 4): while the cut in
// force came from `governor calibrate`, the learned one replaces it only once LearnMinSamples
// were taken after that calibration. A learned cut has no such protection from the next.
//
// THE FILE IS MERGED, NEVER REPLACED, the rule `calibrate` follows: only the run-queue cut and
// its provenance are written, and every other key, unknown ones included, round-trips. A
// config that cannot be read is left alone, and so is one that changed between this read and
// the write — someone calibrating at that moment wins, and the next hour tries again.
func (l *learner) apply(now time.Time) {
	before := stampOf(l.configPath)
	store := &config.FileStore{Path: l.configPath}
	c, err := store.Load(context.Background())
	if err != nil {
		fmt.Fprintf(l.diag, "governor daemon: learned run-queue cut not written: %v\n", err)
		return
	}
	var since time.Time
	if !c.CutLearned() && c.CalibratedAt != "" {
		if at, err := time.Parse(time.RFC3339, c.CalibratedAt); err == nil {
			since = at
		}
	}
	learned, ok := l.base.Learn(since)
	if !ok {
		return
	}
	cut := calibrate.LearnedCut(learned)
	if !calibrate.Supersedes(cut, c.RunQueueMax) {
		return
	}
	was, from := c.RunQueueMax, "calibrated"
	if c.CutLearned() {
		from = "learned"
	}
	c.RunQueueMax = cut
	c.RunQueueSource = config.SourceLearned
	c.LearnedAt = now.UTC().Format(time.RFC3339)
	c.LearnedFrom = calibrate.LearnedProvenance(learned, now)
	if stampOf(l.configPath) != before {
		return
	}
	if err := store.Save(context.Background(), c); err != nil {
		fmt.Fprintf(l.diag, "governor daemon: learned run-queue cut not written: %v\n", err)
		return
	}
	if was > 0 {
		fmt.Fprintf(l.diag, "governor daemon: run-queue cut learned %.2f (was %.2f, %s), median ambient %.2f per core over %.1f h of use\n",
			cut, was, from, learned.Ambient, float64(learned.Samples)/3600)
	} else {
		fmt.Fprintf(l.diag, "governor daemon: run-queue cut learned %.2f (was the built-in), median ambient %.2f per core over %.1f h of use\n",
			cut, learned.Ambient, float64(learned.Samples)/3600)
	}
}
