package calibrate

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// probeNotice is the line printed before the probe starts.
//
// IT IS PRINTED BEFORE, NOT AFTER, AND THAT IS THE WHOLE REQUIREMENT. "The probe must be
// bounded and polite — a few seconds, clearly announced. An installer that pegs someone's CPU
// without warning is a bad first impression." A notice that appears once the fans have already
// spun up is an explanation, not a warning.
func probeNotice(workers int, total time.Duration) string {
	return fmt.Sprintf("measuring what %d cores actually deliver: about %s of full load, starting now",
		workers, total.Round(100*time.Millisecond))
}

// probeRetryNotice is the line printed before a second attempt: why the first was not used,
// and that the load is about to happen again.
func probeRetryNotice(why string, total time.Duration) string {
	return fmt.Sprintf("not using that measurement (%s); measuring once more: about %s of full load, starting now",
		why, total.Round(100*time.Millisecond))
}

// Provenance is the note recorded in the config beside the calibrated numbers: when this host
// was measured, and from what.
//
// A NUMBER NOBODY CAN TRACE BACK TO A MEASUREMENT GETS TREATED AS ARBITRARY AND EDITED AT
// RANDOM SIX MONTHS LATER — the story's own trap, and the reason this is a required field
// rather than a nicety. It is one line so it survives being read in a JSON file, and it names
// the reading that decided the threshold rather than merely the tool that wrote it, because
// "governor calibrate wrote this" tells a reader nothing they could act on.
func Provenance(m Measurement, o Outcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "governor calibrate %s", m.At.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "; %d cores", m.Cores)
	if m.PerformanceCoresKnown {
		fmt.Fprintf(&b, " (%d performance, %d efficiency)", m.PerformanceCores, m.Cores-m.PerformanceCores)
	} else {
		b.WriteString(" (no performance/efficiency split published by this platform)")
	}
	fmt.Fprintf(&b, "; %.1f GiB RAM", float64(m.MemoryBytes)/(1<<30))
	fmt.Fprintf(&b, "; capacity %.2f cores from %s", m.CPUCapacity, orUnknown(m.CPUCapacitySource))
	fmt.Fprintf(&b, "; ambient run queue %.2f per core (loadavg1 %.2f)", m.AmbientRunQueue, m.LoadAvg1)
	switch {
	case m.Probe.OK:
		fmt.Fprintf(&b, "; probe measured %.2f effective cores of %d (second-highest of %d usable of %d reps, "+
			"%.1f%% from the next, spread %.2f, attempt %d)",
			m.Probe.EffectiveCores, m.Probe.Workers, m.Probe.UsableReps, m.Probe.Reps,
			m.Probe.Disagreement*100, m.Probe.Spread, m.Probe.Attempts)
	case m.Probe.Skipped:
		fmt.Fprintf(&b, "; probe skipped (%s)", m.Probe.Reason)
	case m.Probe.Reason != "":
		fmt.Fprintf(&b, "; probe failed (%s)", m.Probe.Reason)
	default:
		b.WriteString("; probe not run")
	}
	switch {
	case o.BMaxKept:
		fmt.Fprintf(&b, "; b_max %d kept from the calibration of %s, not re-measured", o.BMax, orUnknown(o.KeptFrom))
	case o.BMax == 0:
		b.WriteString("; b_max not calibrated")
	}
	if o.RunQueueMaxKept {
		fmt.Fprintf(&b, "; run-queue cut %.2f kept from the calibration of %s, ambient unreadable",
			o.RunQueueMax, orUnknown(o.KeptFrom))
	} else {
		fmt.Fprintf(&b, "; run-queue cut = ambient + %.2f headroom, floored at the shipped 2.0", BuildHeadroom)
	}
	return b.String()
}

// EffectiveCoresInProvenance reads back the trusted probe reading a provenance note records,
// for a config written before probe_effective_cores existed. It lives beside Provenance so the
// format and its one reader change together.
//
// A note this cannot parse — a probe that failed or was skipped, a b_max kept from an earlier
// run, a format from another version — yields no basis, which is no bound: the probe then
// behaves as it did before GOV-B59, never stricter on a guess.
func EffectiveCoresInProvenance(note string) (float64, bool) {
	_, rest, found := strings.Cut(note, "; probe measured ")
	if !found {
		return 0, false
	}
	num, _, found := strings.Cut(rest, " effective cores")
	if !found {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// Report renders a calibration for a person, which is a different job from Provenance. It is
// what `governor calibrate` prints: what was measured, what was derived, and — the part a
// one-line note cannot carry — what to do about a reading that is not representative.
func Report(m Measurement, o Outcome, prev Prior) string {
	var b strings.Builder

	b.WriteString("measured\n")
	fmt.Fprintf(&b, "  cores              %d\n", m.Cores)
	if m.PerformanceCoresKnown {
		fmt.Fprintf(&b, "  performance cores  %d of %d\n", m.PerformanceCores, m.Cores)
	} else {
		fmt.Fprintf(&b, "  performance cores  not distinguishable on this platform\n")
	}
	fmt.Fprintf(&b, "  memory             %.1f GiB\n", float64(m.MemoryBytes)/(1<<30))
	fmt.Fprintf(&b, "  cpu capacity       %.2f cores (%s)\n", m.CPUCapacity, orUnknown(m.CPUCapacitySource))
	fmt.Fprintf(&b, "  ambient run queue  %.2f per core (loadavg1 %.2f over the last minute)\n",
		m.AmbientRunQueue, m.LoadAvg1)
	switch {
	case m.Probe.OK:
		fmt.Fprintf(&b, "  effective cores    %.2f of %d under parallel load\n",
			m.Probe.EffectiveCores, m.Probe.Workers)
		fmt.Fprintf(&b, "                     (second-highest of %d usable of %d repetitions, %.1f%% from the next)\n",
			m.Probe.UsableReps, m.Probe.Reps, m.Probe.Disagreement*100)
	case m.Probe.Skipped:
		fmt.Fprintf(&b, "  effective cores    not measured: %s\n", m.Probe.Reason)
	case m.Probe.Reason != "":
		fmt.Fprintf(&b, "  effective cores    not trusted, nothing derived from it: %s\n", m.Probe.Reason)
	default:
		fmt.Fprintf(&b, "  effective cores    not measured (--no-probe)\n")
	}
	// Every repetition, trusted or not. GOV-47's one live escape — 6.30 from repetitions that
	// agreed with each other — could not be diagnosed, because only the summary was printed.
	if len(m.Probe.Samples) > 0 {
		fmt.Fprintf(&b, "  repetitions        %s\n", repetitions(m.Probe.Samples))
	}

	b.WriteString("\nderived\n")
	switch {
	case o.RunQueueMaxKept:
		fmt.Fprintf(&b, "  run-queue cut      %.2f per core  (kept: the load average could not be read)\n", o.RunQueueMax)
	case o.RunQueueMax == 0:
		fmt.Fprintf(&b, "  run-queue cut      not calibrated: the load average could not be read\n")
	default:
		fmt.Fprintf(&b, "  run-queue cut      %.2f per core%s\n", o.RunQueueMax, moved(o.RunQueueMax, prev.RunQueueMax))
	}
	switch {
	case o.BMaxKept:
		fmt.Fprintf(&b, "  b_max              %d slots  (kept from %s: this probe was not trusted, so it changes nothing)\n",
			o.BMax, orUnknown(o.KeptFrom))
	case o.BMax == 0:
		fmt.Fprintf(&b, "  b_max              not calibrated: the daemon derives it from the core count until a probe succeeds\n")
	default:
		fmt.Fprintf(&b, "  b_max              %d slots%s\n", o.BMax, movedInt(o.BMax, prev.BMax))
	}

	// THE ADVICE IS PART OF THE OUTPUT, because the limitation it names is the one this
	// measurement genuinely has and the one a reader cannot see from the numbers.
	//
	// IT IS ABOUT THE CUT AND SAYS SO, because it used to be readable as advice about the
	// probe, and the probe has no such limitation: over 53 recorded probes on one host its
	// answer did not track ambient load (correlation -0.05 and -0.02 in two batches, loadavg1
	// 2.1 to 30.7 — docs/calibration.md §8). Telling someone to calibrate "while busy" for the sake of b_max
	// would be advice the evidence does not support, and the second paragraph says the thing
	// that makes the re-run safe: an untrusted probe cannot make b_max worse.
	//
	// SINCE GOV-B73 THERE IS NO RE-RUN TO ADVISE. The paragraph used to end "Re-run `governor
	// calibrate` mid-session to correct it", a manual step most people never took. The daemon
	// now learns the baseline from its own samples and replaces this reading once it has a day
	// of use after it, so what is left to say is that a moment is only a starting point.
	b.WriteString("\nThe run-queue cut is placed above what this machine was doing in the minute\n")
	b.WriteString("before now. That is only a starting point: the daemon learns the baseline from\n")
	b.WriteString("your real use and replaces this reading after a day of it, so there is no need\n")
	b.WriteString("to re-run calibrate while you work.\n")
	b.WriteString("\nb_max does not depend on how busy the machine is, and a probe that does not\n")
	b.WriteString("trust its own answer keeps the stored one.\n")
	return b.String()
}

func moved(now, before float64) string {
	if before == 0 || before == now {
		return ""
	}
	return fmt.Sprintf("  (was %.2f)", before)
}

func movedInt(now, before int) string {
	if before == 0 || before == now {
		return ""
	}
	return fmt.Sprintf("  (was %d)", before)
}

// repetitions renders every repetition in run order: its ratio, with a dagger on one the drift
// check dropped, and a bar between attempts.
func repetitions(samples []RepSample) string {
	var parts []string
	attempt := samples[0].Attempt
	for _, r := range samples {
		if r.Attempt != attempt {
			parts = append(parts, "|")
			attempt = r.Attempt
		}
		mark := ""
		if !r.Usable {
			mark = "†"
		}
		parts = append(parts, fmt.Sprintf("%.2f%s", r.Eff, mark))
	}
	return strings.Join(parts, " ")
}
