package calibrate

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/peter3605/claude-governor/internal/budget"
)

// Learning the ambient run queue from real use (GOV-B73, design.md section 5.2a).
//
// WHY. The run-queue cut is placed BuildHeadroom above what the machine is already doing, and
// `calibrate` reads that baseline once: the one-minute load average at the moment it runs.
// On the reference host the calibrations actually written between 2026-11-03 and 2026-12-01
// read ambients from 0.31 to 2.29 per core, cuts of 4.61 to 6.59, depending on the minute
// they happened to run in, and the advice to re-run it "while you are actually working" was a
// manual step most people never take. The daemon already reads the run queue every second.
// The baseline is learned from those readings instead.
//
// EVERY CONSTANT BELOW IS A MEASUREMENT, the trap the story named: a learning rule has
// constants of its own and each needs a measurement behind it or it is the same problem moved.
// The replay is tools/baselinereplay over 2,013,568 one-second samples of real use between
// 2026-09-08 and 2026-12-04 on the reference host; its output is docs/data/learned-baseline/.

// LearnWindow is how much use the learned median covers: the most recent 72 hours of eligible
// one-second samples, however much wall clock they span.
//
// 72 HOURS IS THE SHORTEST WINDOW THAT HOLDS STILL TO A THIRD OF LearnTolerance. Replayed hour
// by hour, the 95th percentile of the learned value's distance from the whole trace's median
// was 0.47 per core for 1 h of use, 0.19 for 12 h, 0.16 for 24 h, 0.07 for 72 h and 0.03 for a
// week. A week would be steadier still, but a week of use is three or four weeks of calendar
// for someone who closes the laptop at night, which is too slow to follow a workload that
// changed; three days of use is about a working week.
//
// USE, NOT WALL CLOCK, AND THE FIRST VERSION GOT THIS WRONG. A laptop that sleeps most of the
// day takes no samples while it sleeps, and a 72-hour wall-clock window on the reference host
// held fewer than LearnMinSamples on 30 of the 56 days replayed, so the learner would never
// have armed for anyone who works a normal day on a machine they close.
const LearnWindow = 72 * 60 * 60

// LearnMinSamples is how many eligible one-second samples the window must hold before a
// learned value is offered at all: 24 hours of use, not of wall clock.
//
// IT IS WHERE THE COLD-START REPLAY STOPPED MISSING. Starting a fresh learner every six hours
// across the trace (224 starts) and comparing its median to the median of the following week's
// working seconds: after 4 h of samples, 98.7% landed within LearnTolerance but the worst
// missed by 0.66; after 8 h, the worst was 0.29; after 24 h every start landed inside it, the
// worst at 0.23. A calibrate run at a random working second, for comparison, lands inside it
// 83.0% of the time.
//
// It is also the period a manual calibration is protected for (see Learn's since): the
// learned value never replaces one on less evidence than this collected after it.
const LearnMinSamples = 24 * 60 * 60

// LearnTolerance is how close, in run queue per core, a learned baseline is held to be to what
// a calibration run under real work would read. It is the tolerance LearnMinSamples was
// measured against.
//
// UNDER A THIRD OF THE CUT'S OWN MARGIN. BuildHeadroom puts the cut at the midpoint of an interval
// 1.76 wide (section 5.2a: above one build's 4.07 peak, at or under two builds' 5.83 median),
// so a baseline can be 0.88 off before one build trips the cut or two stop tripping it. 0.25
// keeps a learned baseline well inside that margin.
const LearnTolerance = 0.25

// LearnCap is the most ambient run queue, per core, a learned baseline may report.
//
// ONE RUNNABLE THREAD PER CORE IS SATURATION BY DEFINITION, not a tuned number. Above it the
// machine is oversubscribed before any build starts, which is load the governor exists to cut,
// not a baseline to raise the cut over. Without it, a week of heavy ungoverned work would drift
// the cut up until nothing was ever cut: the trace begins saturated (2026-09-08), and the median
// of its first 4 h of use is 7.10 per core, of its first hour 30.41. With the cap, the cut can
// never be learned above BuildHeadroom + 1.0. Over the replay the 72 h median never exceeded
// 0.49, so the cap is a guard and not a value real use reaches.
const LearnCap = 1.0

// LearnSettle is how long after a build was held or a request was waiting before a sample is
// eligible again: three time constants of the kernel's one-minute load average, after which
// what that load left in the average has decayed to e^-3, 5%.
const LearnSettle = 3 * budget.LoadavgTau

// LearnDeadband is how far the learned cut must move from the one in force before the daemon
// writes it. Each write is a reload and two log lines. Replayed over 86 days, a 0.01 deadband
// (the cut's own rounding) would have written 110 times and 0.05, a fifth of LearnTolerance, 7.
const LearnDeadband = 0.05

// learnBucket is the histogram's resolution in run queue per core, and learnBuckets covers
// 0 up to LearnCap, the last bucket holding everything at or above it.
const (
	learnBucket  = 0.01
	learnBuckets = int(LearnCap/learnBucket) + 1
)

// BaselineSchema is the on-disk schema of a Baseline. A file at any other schema is discarded:
// what it holds costs a day of use to reacquire, which is not worth a migration path.
const BaselineSchema = 1

// Baseline is the learner's state: one histogram of eligible run-queue samples per hour,
// covering the most recent LearnWindow of them. It is a plain value with no clock and no I/O, so a replay can drive it
// over a recorded trace exactly as the daemon drives it live, and it serialises as is.
//
// What is ELIGIBLE is the caller's decision, because only the daemon knows what it is holding
// (Eligible states the rule). Observe records whatever it is given.
type Baseline struct {
	Schema int    `json:"schema"`
	Hours  []Hour `json:"hours"`
}

// Hour is one hour's histogram. Start is the hour's first second, Unix time. Counts[i] is how
// many samples read i × learnBucket per core, to the nearest bucket; the last counts every
// reading at or above LearnCap.
type Hour struct {
	Start  int64    `json:"start"`
	Counts []uint32 `json:"counts"`
}

// Eligible is the rule for which samples the baseline learns from.
//
// steady is a reading the wake filter is not correcting (budget.WakeFilter): a load average
// read straight after a sleep carries the minute before it. lastLoaded is the last tick on
// which a build lease was held or a request was waiting. A baseline that learned from those
// would learn the load it is meant to cut (Done-when clause 3), so neither counts, nor the
// LearnSettle after them while that load is still in the average.
func Eligible(now time.Time, steady bool, lastLoaded time.Time) bool {
	return steady && now.Sub(lastLoaded) >= LearnSettle
}

// Observe adds one eligible sample taken at at, in run queue per core.
func (b *Baseline) Observe(at time.Time, rqPerCore float64) {
	if math.IsNaN(rqPerCore) || math.IsInf(rqPerCore, 0) || rqPerCore < 0 {
		return
	}
	b.Schema = BaselineSchema
	// Rounded to the nearest bucket, so bucket i stands for i × learnBucket exactly and the
	// median reads back as the value it is, not half a bucket off it.
	i := int(math.Round(rqPerCore / learnBucket))
	if i >= learnBuckets-1 {
		i = learnBuckets - 1
	}
	start := hourOf(at)
	n := len(b.Hours)
	if n == 0 || b.Hours[n-1].Start != start {
		// Samples arrive in time order; one from an earlier hour (a clock stepped backwards)
		// goes into the hour it names, wherever that is.
		k := sort.Search(n, func(k int) bool { return b.Hours[k].Start >= start })
		if k == n || b.Hours[k].Start != start {
			b.Hours = append(b.Hours, Hour{})
			copy(b.Hours[k+1:], b.Hours[k:])
			b.Hours[k] = Hour{Start: start}
			b.prune()
			k = sort.Search(len(b.Hours), func(j int) bool { return b.Hours[j].Start >= start })
		}
		n = k + 1
	}
	h := &b.Hours[n-1]
	if len(h.Counts) <= i {
		h.Counts = append(h.Counts, make([]uint32, i+1-len(h.Counts))...)
	}
	h.Counts[i]++
}

// prune drops the oldest hours while what is left still covers LearnWindow, so the window is
// always at least LearnWindow samples once it has that many, and never more than an hour over.
func (b *Baseline) prune() {
	total := 0
	for _, h := range b.Hours {
		total += h.total()
	}
	k := 0
	for k < len(b.Hours)-1 && total-b.Hours[k].total() >= LearnWindow {
		total -= b.Hours[k].total()
		k++
	}
	if k > 0 {
		b.Hours = append(b.Hours[:0], b.Hours[k:]...)
	}
}

func (h Hour) total() int {
	n := 0
	for _, c := range h.Counts {
		n += int(c)
	}
	return n
}

// Learned is what the window holds.
type Learned struct {
	// Ambient is the median eligible run queue per core over the window, at most LearnCap.
	Ambient float64
	// Capped is whether the median reached LearnCap and was held there.
	Capped bool
	// Samples is how many eligible samples the window holds, and Hours how many hours it
	// spans with at least one.
	Samples int
	Hours   int
	// SinceSamples is how many of them were taken in hours that began at or after the since
	// Learn was given.
	SinceSamples int
}

// Learn reports the median of the window.
//
// ok is false until the window holds LearnMinSamples, and also until LearnMinSamples were
// taken after since: a calibration's time when the cut in force is one, and the zero time when
// it was learned. That is the protection Done-when clause 4 asks for — a learned value
// replaces a calibration only on at least 24 h of use collected after it. An hour that began
// before since is not counted towards it, even in part.
func (b *Baseline) Learn(since time.Time) (l Learned, ok bool) {
	b.prune()
	var hist [learnBuckets]int
	for _, h := range b.Hours {
		n := 0
		for i, c := range h.Counts {
			hist[i] += int(c)
			n += int(c)
		}
		if n > 0 {
			l.Hours++
		}
		l.Samples += n
		if since.IsZero() || h.Start >= since.Unix() {
			l.SinceSamples += n
		}
	}
	if l.Samples == 0 {
		return l, false
	}
	half := (l.Samples + 1) / 2
	seen := 0
	for i, c := range hist {
		seen += c
		if seen >= half {
			if i == learnBuckets-1 {
				l.Ambient, l.Capped = LearnCap, true
			} else {
				l.Ambient = math.Round(float64(i)*learnBucket*100) / 100
			}
			break
		}
	}
	return l, l.Samples >= LearnMinSamples && l.SinceSamples >= LearnMinSamples
}

// LearnedCut is the run-queue cut a learned baseline puts in force: the same derivation a
// calibration applies to its one reading, applied to the median of the window.
func LearnedCut(l Learned) float64 { return deriveRunQueueMax(l.Ambient) }

// Supersedes reports whether a learned cut should be written over the one in force: when
// nothing is in force, or when it has moved by at least LearnDeadband.
func Supersedes(learned, inForce float64) bool {
	if inForce <= 0 {
		return true
	}
	return math.Abs(learned-inForce) >= LearnDeadband-1e-9
}

// LearnedProvenance is the one-line note written beside a learned cut, so the number can be
// traced back to what produced it the way a calibration's can (Done-when clause 3).
func LearnedProvenance(l Learned, now time.Time) string {
	capped := ""
	if l.Capped {
		capped = fmt.Sprintf(", held at the %.2f cap", LearnCap)
	}
	return fmt.Sprintf("learned by the daemon %s from the last %.1f h of use (window %d h): "+
		"median ambient run queue %.2f per core%s, excluding build holds, waits, wakes and %ds after each; "+
		"run-queue cut = ambient + %.2f headroom",
		now.UTC().Format(time.RFC3339), float64(l.Samples)/3600, LearnWindow/3600,
		l.Ambient, capped, int(LearnSettle.Seconds()), BuildHeadroom)
}

func hourOf(t time.Time) int64 {
	u := t.Unix()
	return u - u%3600
}
