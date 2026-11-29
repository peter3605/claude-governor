package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peter3605/claude-governor/internal/budget"
	"github.com/peter3605/claude-governor/internal/config"
	"github.com/peter3605/claude-governor/internal/transport"
)

func ptr(v float64) *float64 { return &v }

// GOV-B63 clause 2: default, override and rejection, as the daemon resolves them. Every
// rejection falls back to BOTH built-in levels and says why; none panics.
func TestClockThresholdsDefaultOverrideAndRejection(t *testing.T) {
	for _, tc := range []struct {
		name            string
		cut, clear      *float64
		wantCut, wantCl float64
		overridden      bool
		rejected        bool
	}{
		{name: "neither key: built-in", wantCut: budget.ClockCutFrac, wantCl: budget.ClockClearFrac},
		{name: "both keys valid", cut: ptr(0.72), clear: ptr(0.80), wantCut: 0.72, wantCl: 0.80, overridden: true},
		{name: "cut alone, under the built-in clear", cut: ptr(0.70), wantCut: 0.70, wantCl: budget.ClockClearFrac, overridden: true},
		{name: "clear alone, over the built-in cut", clear: ptr(0.90), wantCut: budget.ClockCutFrac, wantCl: 0.90, overridden: true},
		{name: "cut of zero", cut: ptr(0), clear: ptr(0.84), overridden: true, rejected: true},
		{name: "negative cut", cut: ptr(-0.5), overridden: true, rejected: true},
		{name: "cut of one", cut: ptr(1), clear: ptr(1.1), overridden: true, rejected: true},
		{name: "clear of one", cut: ptr(0.78), clear: ptr(1), overridden: true, rejected: true},
		{name: "clear equal to cut", cut: ptr(0.80), clear: ptr(0.80), overridden: true, rejected: true},
		{name: "clear under cut", cut: ptr(0.84), clear: ptr(0.78), overridden: true, rejected: true},
		{name: "cut alone, over the built-in clear", cut: ptr(0.86), overridden: true, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := config.Config{ClockCutFrac: tc.cut, ClockClearFrac: tc.clear}
			wantCut, wantCl := tc.wantCut, tc.wantCl
			if tc.rejected {
				wantCut, wantCl = budget.ClockCutFrac, budget.ClockClearFrac
			}
			cut, clear, overridden, err := clockThresholds(c)
			if cut != wantCut || clear != wantCl || overridden != tc.overridden || (err != nil) != tc.rejected {
				t.Fatalf("clockThresholds = %g, %g, overridden %v, err %v; want %g, %g, overridden %v, rejected %v",
					cut, clear, overridden, err, wantCut, wantCl, tc.overridden, tc.rejected)
			}

			var diag bytes.Buffer
			cut, clear = resolveClockThresholds(c, &diag)
			if cut != wantCut || clear != wantCl {
				t.Fatalf("resolveClockThresholds = %g, %g; want %g, %g", cut, clear, wantCut, wantCl)
			}
			log := diag.String()
			switch {
			case tc.rejected && !strings.Contains(log, "ignoring the config's clock thresholds"):
				t.Errorf("a rejected pair logged %q, want it named as ignored", log)
			case tc.overridden && !tc.rejected && !strings.Contains(log, "from the config"):
				t.Errorf("an applied override logged %q", log)
			case !tc.overridden && log != "":
				t.Errorf("the built-in levels logged %q, want nothing", log)
			}
		})
	}
}

// The clock cut's log line prints the level in force, an override's included, unrounded.
func TestAClockCutLogsTheOverriddenLevel(t *testing.T) {
	c := &budget.Controller{Max: 3, ClockCutFrac: 0.825, ClockClearFrac: 0.9}
	from := c.Budget()
	for i := 0; i < 40 && c.Moved() != budget.MovedClock; i++ {
		c.Step(budget.Reading{RunQueue: 0.2, InUse: true, PClockKnown: true, PClockActive: 1, PClockFrac: 0.8})
	}
	if c.Moved() != budget.MovedClock {
		t.Fatal("a sustained 0.80 never cut under an override of 0.825")
	}
	line := budgetLine(from, c.Budget(), c.Moved(), c, 0.2, "nominal", 3)
	if !strings.Contains(line, "cause=clock") || !strings.Contains(line, "cut=0.825 ceiling=3") {
		t.Errorf("clock cut logged as %q, want cut=0.825", line)
	}
}

// A config edit under a running daemon moves the controller's clock levels on the next tick,
// and a rejected edit puts it back on the built-in levels rather than keeping a stale override.
func TestARunningDaemonPicksUpClockThresholds(t *testing.T) {
	state := t.TempDir()
	t.Setenv(transport.StateDirEnv, state)
	path := filepath.Join(state, config.File)

	var diag bytes.Buffer
	d := &daemon{diag: &diag, loop: &budget.Controller{Max: 6}}
	_, loaded := loadCalibration(&diag)
	d.loaded, d.configStamp = &loaded, stampOf(path)

	writeConfig(t, path, map[string]any{"schema": config.Schema, "clock_cut_frac": 0.7, "clock_clear_frac": 0.8})
	d.reloadConfig()
	if d.loop.ClockCutAt() != 0.7 || d.loop.ClockClearAt() != 0.8 {
		t.Fatalf("after the override the loop cuts at %g, clears at %g", d.loop.ClockCutAt(), d.loop.ClockClearAt())
	}

	writeConfig(t, path, map[string]any{"schema": config.Schema, "clock_cut_frac": 0.9, "clock_clear_frac": 0.8, "b_max": 3})
	d.reloadConfig()
	if d.loop.ClockCutAt() != budget.ClockCutFrac || d.loop.ClockClearAt() != budget.ClockClearFrac {
		t.Fatalf("after a rejected override the loop cuts at %g, clears at %g; want the built-in levels",
			d.loop.ClockCutAt(), d.loop.ClockClearAt())
	}
}

// doctor reports the built-in levels, an applied override, and a rejected one as a warning
// that names its fix.
func TestDoctorReportsTheClockThresholds(t *testing.T) {
	for _, tc := range []struct {
		name, body, state, detail string
	}{
		{name: "no config", state: "ok", detail: "(built-in)"},
		{name: "valid override", body: `{"schema": 1, "clock_cut_frac": 0.72, "clock_clear_frac": 0.8}`, state: "ok", detail: "clock cut 0.72, clear 0.8, overridden"},
		{name: "rejected override", body: `{"schema": 1, "clock_cut_frac": 0.9, "clock_clear_frac": 0.8}`, state: "warn", detail: "rejected"},
		{name: "explicit zero", body: `{"schema": 1, "clock_cut_frac": 0}`, state: "warn", detail: "not inside (0,1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			if tc.body != "" {
				w.writeConfig(tc.body)
			}
			_, found, out := doctor(t)
			got := want(t, found, "clock", tc.state, out)
			if !strings.Contains(got.detail, tc.detail) {
				t.Errorf("clock: %q, want it to mention %q", got.detail, tc.detail)
			}
			if tc.state == "warn" && !strings.Contains(got.fix, "clock_cut_frac") {
				t.Errorf("the warning's fix %q does not name the keys to edit", got.fix)
			}
		})
	}
}
