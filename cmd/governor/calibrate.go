package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"runtime"
	"time"

	"github.com/peter3605/claude-governor/internal/calibrate"
	"github.com/peter3605/claude-governor/internal/config"
	"github.com/peter3605/claude-governor/internal/transport"
)

// calibrateBudget bounds the whole command.
//
// The probe is bounded by construction and the ambient read is a second, so this is a backstop
// rather than the mechanism — it is here because `calibrate` runs at the end of `install`, and
// an install that hangs on a reading is an install that gets killed halfway through. Every
// stage below degrades to "not measured" on a cancelled context rather than failing, so the
// deadline expiring costs precision and never the command.
const calibrateBudget = 30 * time.Second

// runCalibrate measures this host and writes its constants into the config.
//
// WHY THE COMMAND EXISTS AT ALL, since every number it writes has a compiled-in default that
// works: because those defaults were measured on one 8-core fanless laptop, and the project
// rule is that nothing tuned on Peter's machine ships as anyone else's default. What this
// writes is not a better guess — it is the same derivation applied to the machine it is
// actually running on.
//
// IT WRITES TWO NUMBERS AND A NOTE. The run-queue cut threshold, which after GOV-32 is the
// only control input the loop has; B_max, capped to what the cores here actually deliver; and
// the provenance line that says when this host was measured and from what. It deliberately
// does NOT write a setpoint or an EWMA window — both would be numbers no code reads, and the
// reasoning for each is recorded in internal/calibrate's package comment.
func runCalibrate(args []string, stdout, stderr io.Writer) int {
	return calibrateCommand(args, stdout, stdout, stderr, true, false)
}

// calibrateCommand is runCalibrate with two switches, both of which install turns the other
// way.
//
// checkDaemon is whether to check the running daemon afterwards. install turns it off because
// install replaces a drifted daemon itself (refreshDaemonConfig), and telling someone
// mid-install to run the command they are already running is noise.
//
// keepLearned keeps a run-queue cut the daemon learned (GOV-B73) rather than replacing it with
// this run's one-minute reading. install turns it on: it calibrates on every run, an upgrade
// included, and a reinstall that threw away days of use for the minute it happened to run in
// would put back exactly the problem the learner exists to remove. A person who runs
// `governor calibrate` is asking for a measurement now, and gets one (Done-when clause 4).
//
// detail is where the report goes: the measurements, what was kept and where it was written.
// stdout keeps what a person must see whatever else is hidden, which is the probe's
// announcement before it loads the machine and a b_max that was not lowered. The command
// passes stdout for both; install passes io.Discard unless --verbose (GOV-B77), because its
// short summary is read in one look and the calibration report is not part of it.
func calibrateCommand(args []string, stdout, detail, stderr io.Writer, checkDaemon, keepLearned bool) int {
	fs := flag.NewFlagSet("governor calibrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "measure and print, but write nothing")
	noProbe := fs.Bool("no-probe", false, "skip the load probe; b_max keeps its stored value")
	acceptLower := fs.Bool("accept-lower", false,
		"accept a probe reading far below this host's last one: for a machine that really is slower now")
	quiet := fs.Bool("quiet", false, "print only what changed")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	path, err := config.Path()
	if err != nil {
		fmt.Fprintf(stderr, "governor calibrate: %v\n", err)
		return 1
	}
	store := &config.FileStore{Path: path, Warn: func(s string) { fmt.Fprintln(stderr, s) }}

	ctx, cancel := context.WithTimeout(context.Background(), calibrateBudget)
	defer cancel()

	// READ FIRST, AND FAIL ON AN UNREADABLE CONFIG RATHER THAN OVERWRITING IT. The store
	// refuses a schema from the future and a file with no schema key at all, and both of
	// those refusals exist so that this command cannot save a truncated version of someone
	// else's settings over the original (design.md §13.4). Honouring them means not
	// proceeding to Save.
	before, err := store.Load(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "governor calibrate: %v\n", err)
		fmt.Fprintln(stderr, "Refusing to write over it. Move that file aside and run this again.")
		return 1
	}

	opts := calibrate.Options{NoProbe: *noProbe, Basis: probeBasis(before), Repetition: stagedRepetition}
	opts.Basis.Waived = *acceptLower
	if !*quiet {
		opts.Announce = func(s string) { fmt.Fprintf(stdout, "%s\n", s) }
	}

	m, err := calibrate.Measure(ctx, opts)
	if err != nil {
		fmt.Fprintf(stderr, "governor calibrate: %v\n", err)
		return 1
	}
	prev := calibrate.Prior{RunQueueMax: before.RunQueueMax, BMax: before.BMax, At: before.CalibratedAt}
	o := calibrate.Resolve(calibrate.Derive(m), prev)

	if !*quiet {
		fmt.Fprint(detail, calibrate.Report(m, o, prev))
	}
	if m.Probe.BelowBasis {
		// Printed even with --quiet: it is the one way a machine that really has become
		// slower gets a lower ceiling, and an install may scroll the report past.
		fmt.Fprintf(stdout, "\nb_max was not lowered on one reading. If this machine really is slower now "+
			"(different hardware, a degraded battery, a thermal fault), accept the lower figure with:\n  %s\n",
			governorCommand("calibrate --accept-lower"))
	}

	if *dryRun {
		fmt.Fprintf(stdout, "\nnothing written (--dry-run). Would write %s\n", path)
		return 0
	}

	// Everything not calibrated is carried through unchanged, Unknown keys included. This is
	// a merge into the user's config, not a replacement of it: `calibrate` owns three fields
	// and has no business resetting a hand-edited endpoint or a wait timeout.
	after := before
	switch {
	case keepLearned && before.CutLearned() && before.RunQueueMax > 0:
		// Kept: the learned cut and its record stand, and the report says so.
		fmt.Fprintf(detail, "\nrun-queue cut %.2f per core kept: learned by the daemon %s from real use. "+
			"`%s` replaces it with a reading taken now.\n",
			before.RunQueueMax, before.LearnedAt, governorCommand("calibrate"))
	case !o.RunQueueMaxKept && o.RunQueueMax > 0:
		after.RunQueueMax = o.RunQueueMax
		after.RunQueueSource = config.SourceCalibrate
		after.LearnedAt, after.LearnedFrom = "", ""
	default:
		// Not measured this run: whatever was in force, learned or calibrated, stands with
		// its own record.
		after.RunQueueMax = o.RunQueueMax
	}
	after.BMax = o.BMax
	after.CalibratedAt = m.At.UTC().Format(time.RFC3339)
	after.CalibratedFrom = calibrate.Provenance(m, o)
	if m.Probe.OK {
		// The basis the next calibration is checked against. Only a trusted reading replaces
		// it; a kept b_max keeps the reading it was derived from.
		after.ProbeEffectiveCores = m.Probe.EffectiveCores
	}

	if err := store.Save(ctx, after); err != nil {
		fmt.Fprintf(stderr, "governor calibrate: %v\n", err)
		return 1
	}
	if *quiet {
		fmt.Fprintf(stdout, "calibrated: run-queue cut %s, b_max %s%s\n", quietCut(o.RunQueueMax), quietBMax(o.BMax), keptNote(o))
	} else {
		fmt.Fprintf(detail, "\nwritten to %s\n", path)
	}
	if checkDaemon {
		noteDaemonDrift(stdout)
	}
	return 0
}

// noteDaemonDrift says so when the running daemon has not picked up the config just written.
//
// A daemon of this build reloads config.json on its next sampling tick, so this waits for that
// and says nothing when it lands — the ordinary case. What is left is a daemon that cannot
// reload: one older than GOV-44, or one reading another path. Before GOV-44 every calibration
// written under a running daemon silently did not apply until something restarted it.
//
// It REPORTS rather than restarts, the rule GOV-43 chose for every surface that is not
// install: replacing the process that holds the socket is install's job, and the line names
// the install that does it.
func noteDaemonDrift(stdout io.Writer) {
	deadline := time.Now().Add(configReloadWait)
	why := ""
	for {
		c := query(io.Discard, transport.Dial{}, time.Now().Add(statusBudget))
		if c.Down {
			return
		}
		if c.Reply.Config == nil {
			why = "it is older than config reporting, so it cannot reload a calibration"
		} else {
			path, disk, found, err := readDiskConfig()
			if err != nil {
				return
			}
			why = calibrationDrift(c.Reply.Config, c.Reply.Ceiling, path, disk, found)
		}
		if why == "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if why != "" {
		fmt.Fprintf(stdout, "\nThe running daemon is still on its old numbers: %s.\n", why)
		fmt.Fprintf(stdout, "They take effect when it is replaced: %s\n", calibrateFix())
	}
}

// calibrateFix is the install that replaces the daemon, spelled by governorCommand so that it
// runs this binary rather than whatever bare `governor` resolves to (GOV-43/GOV-45/GOV-46).
func calibrateFix() string {
	return governorCommand("install")
}

// stagedRepetition replaces the probe's measurement in a test. Nil, the real probe, outside one.
var stagedRepetition func(ctx context.Context, workers int, d time.Duration) (eff, drift float64, ok bool)

// probeBasis is what this host measured before, for the probe's answer to be checked against
// (GOV-B59).
//
// The recorded key first, then the provenance note of a config written before the key existed
// — which is every config on the first calibrate after an upgrade, and that is the run install
// makes unattended. A note from a machine with a different core count is not this host's
// history and yields no basis: a different machine is the one case where a far lower reading
// is expected, and it should not need --accept-lower to be believed.
func probeBasis(c config.Config) calibrate.Basis {
	if cores, ok := coresInProvenance(c.CalibratedFrom); ok && cores != runtime.NumCPU() {
		return calibrate.Basis{}
	}
	eff := c.ProbeEffectiveCores
	if eff <= 0 {
		eff, _ = calibrate.EffectiveCoresInProvenance(c.CalibratedFrom)
	}
	if eff <= 0 {
		return calibrate.Basis{}
	}
	return calibrate.Basis{EffectiveCores: eff, At: c.CalibratedAt}
}

// keptNote is the --quiet line's admission that a number was carried forward, not measured.
func keptNote(o calibrate.Outcome) string {
	switch {
	case o.BMaxKept && o.RunQueueMaxKept:
		return " (both kept from the previous calibration)"
	case o.BMaxKept:
		return " (b_max kept: the probe was not trusted)"
	case o.RunQueueMaxKept:
		return " (run-queue cut kept: the load average could not be read)"
	}
	return ""
}

func quietCut(v float64) string {
	if v == 0 {
		return "uncalibrated"
	}
	return fmt.Sprintf("%.2f per core", v)
}

func quietBMax(n int) string {
	if n == 0 {
		return "uncalibrated"
	}
	return fmt.Sprintf("%d slots", n)
}
