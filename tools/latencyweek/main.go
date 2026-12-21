// Command latencyweek reads a week of GOV-B67's reply-latency summaries against the trace.
//
// Clause 2 of GOV-B67 asks for every op's p50/p99/max over a week of real use, overall and
// while the machine was loaded, with "loaded" taken from samples.jsonl at the same timestamps
// rather than from daemon.log's rq=, which is only written at a cut or a climb. Clause 3 asks
// which phase the slow replies spent their time in, and clause 4 whether acquire's tail leaves
// the gate its headroom. This lines up three records of the same week:
//
//   - daemon.log's `latency op=...` and `latency lock=...` lines, one per op/load and per
//     contended lock every ten minutes (cmd/governor/latencylog.go);
//
//   - daemon.log's timestamped `run-queue threshold X` lines, which say what the cut was at
//     each moment, because calibration moves it;
//
//   - samples.jsonl, its rotation and the sampler's kept week (plain or gzipped, in any
//     order), the 1 Hz trace.
//
//     go run ./tools/latencyweek -log ~/.claude/governor/daemon.log \
//     -from 2026-12-01T02:43:43Z -to 2026-12-08T02:43:43Z \
//     ~/.claude/governor/samples.week-* ~/.claude/governor/samples.jsonl{,.1}
//
// The trace is optional (GOV-B95). It is kept for seven days and daemon.log for much longer, so
// a week read late may have none. Every op and lock is still reported then; what cannot be said
// is which windows were loaded by the trace, so acquire is judged over all of them, which can
// only overstate the loaded figure.
//
// WHAT A WEEK'S PERCENTILE IS HERE. The daemon writes p50/p99/max per ten-minute window, not
// raw samples, so a week's p99 cannot be recomputed exactly. The tool reports, for each op,
// the exact count and maximum, the n-weighted median of the window p50s and of the window p99s
// (a typical window), and the worst window's p99, which is an upper bound on the week's p99.
// A clause judged against a threshold is judged against the worst window, never the typical one.
//
// LOADED, TWO WAYS. Every exchange is already labelled load=busy or load=calm by the daemon,
// from the run queue at its last tick against the cut: that is per exchange and the primary
// split. The trace gives an independent one per window: the fraction of its seconds whose run
// queue was above the cut in force. The tool reports both and how far they agree, so a label
// that drifted from the trace would show rather than be trusted.
package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// phases is the order the daemon logs them in. total first, as it is the one judged.
var phases = []string{"total", "sched", "read", "dispatch", "write"}

// stat is one p50/p99/max triple, in milliseconds.
type stat struct{ P50, P99, Max float64 }

// opLine is one `latency op=` line: one op and load over one window.
type opLine struct {
	End    time.Time
	Window time.Duration
	Op     string
	Load   string // busy or calm, the daemon's own label
	N      int
	Phase  map[string]stat
}

// lockLine is one `latency lock=` line.
type lockLine struct {
	End       time.Time
	Window    time.Duration
	Lock      string
	Contended int
	Wait      stat
}

// cutAt is the run-queue cut in force from At on.
type cutAt struct {
	At  time.Time
	Cut float64
}

// sample is one trace second.
type sample struct {
	At time.Time
	RQ float64
}

var (
	reStamp  = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[^ ]*) governor daemon: (.*)$`)
	reOp     = regexp.MustCompile(`^latency op=(\S+) load=(\S+) n=(\d+) window=(\S+) (.*)$`)
	reLock   = regexp.MustCompile(`^latency lock=(\S+) contended=(\d+) window=(\S+) wait=(\S+)$`)
	reCut    = regexp.MustCompile(`^run-queue threshold ([\d.]+),`)
	rePhase  = regexp.MustCompile(`(\w+)=([\d.]+)/([\d.]+)/([\d.]+)ms`)
	errNoOps = errors.New("no latency op= lines in the range: wrong log, wrong range, or a release without GOV-B67")
)

// parseStat reads "0.66/2.10/4.86ms".
func parseStat(s string) (stat, error) {
	s = strings.TrimSuffix(s, "ms")
	f := strings.Split(s, "/")
	if len(f) != 3 {
		return stat{}, fmt.Errorf("stat %q: want p50/p99/max", s)
	}
	var v [3]float64
	for i, x := range f {
		n, err := strconv.ParseFloat(x, 64)
		if err != nil {
			return stat{}, fmt.Errorf("stat %q: %w", s, err)
		}
		v[i] = n
	}
	return stat{v[0], v[1], v[2]}, nil
}

// parseLog reads daemon.log. Lines without a timestamp predate timestamped logging and are
// skipped: none of them can carry a latency summary, which shipped after timestamps did.
func parseLog(r io.Reader) (ops []opLine, locks []lockLine, cuts []cutAt, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		m := reStamp.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		at, perr := time.Parse(time.RFC3339, m[1])
		if perr != nil {
			continue
		}
		body := m[2]
		switch {
		case reOp.MatchString(body):
			o := reOp.FindStringSubmatch(body)
			n, _ := strconv.Atoi(o[3])
			w, werr := time.ParseDuration(o[4])
			if werr != nil {
				return nil, nil, nil, fmt.Errorf("%s: window: %w", m[1], werr)
			}
			l := opLine{End: at, Window: w, Op: o[1], Load: o[2], N: n, Phase: map[string]stat{}}
			for _, p := range rePhase.FindAllStringSubmatch(o[5], -1) {
				st, serr := parseStat(p[2] + "/" + p[3] + "/" + p[4])
				if serr != nil {
					return nil, nil, nil, fmt.Errorf("%s: %w", m[1], serr)
				}
				l.Phase[p[1]] = st
			}
			if _, ok := l.Phase["total"]; !ok {
				return nil, nil, nil, fmt.Errorf("%s: op line without total: %q", m[1], body)
			}
			ops = append(ops, l)
		case reLock.MatchString(body):
			o := reLock.FindStringSubmatch(body)
			c, _ := strconv.Atoi(o[2])
			w, werr := time.ParseDuration(o[3])
			if werr != nil {
				return nil, nil, nil, fmt.Errorf("%s: window: %w", m[1], werr)
			}
			st, serr := parseStat(o[4])
			if serr != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", m[1], serr)
			}
			locks = append(locks, lockLine{End: at, Window: w, Lock: o[1], Contended: c, Wait: st})
		case reCut.MatchString(body):
			v, _ := strconv.ParseFloat(reCut.FindStringSubmatch(body)[1], 64)
			cuts = append(cuts, cutAt{At: at, Cut: v})
		}
	}
	return ops, locks, cuts, sc.Err()
}

// cutAtTime is the cut in force at t: the last one logged at or before it. Before the first,
// there is none known, and ok is false.
func cutAtTime(cuts []cutAt, t time.Time) (float64, bool) {
	i := sort.Search(len(cuts), func(i int) bool { return cuts[i].At.After(t) })
	if i == 0 {
		return 0, false
	}
	return cuts[i-1].Cut, true
}

// readSamples reads one trace file, gzipped or not, keeping only sample records in [from, to).
func readSamples(path string, from, to time.Time) ([]sample, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, gerr := gzip.NewReader(f)
		if gerr != nil {
			return nil, fmt.Errorf("%s: %w", path, gerr)
		}
		defer gz.Close()
		r = gz
	}
	var out []sample
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var rec struct {
			TS     time.Time `json:"ts"`
			Kind   string    `json:"kind"`
			Sample *struct {
				RunQueue float64 `json:"runqueue"`
			} `json:"sample"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.Kind != "sample" || rec.Sample == nil {
			continue
		}
		if rec.TS.Before(from) || !rec.TS.Before(to) {
			continue
		}
		out = append(out, sample{At: rec.TS, RQ: rec.Sample.RunQueue})
	}
	return out, sc.Err()
}

// dedupe sorts samples and drops any second read twice (overlapping rotations, or the same
// file named twice on the command line).
func dedupe(s []sample) []sample {
	sort.Slice(s, func(i, j int) bool { return s[i].At.Before(s[j].At) })
	out := s[:0]
	for i, x := range s {
		if i > 0 && x.At.Equal(out[len(out)-1].At) {
			continue
		}
		out = append(out, x)
	}
	return out
}

// traceWindow is what the trace says about one summary window.
type traceWindow struct {
	Seconds, Above int
	MaxRQ, Cut     float64
	CutKnown       bool
}

// Frac is the share of the window's sampled seconds above the cut.
func (w traceWindow) Frac() float64 {
	if w.Seconds == 0 {
		return 0
	}
	return float64(w.Above) / float64(w.Seconds)
}

// windowOf reads the trace over (end-window, end], judging each second against the cut in
// force at that second.
func windowOf(s []sample, cuts []cutAt, end time.Time, window time.Duration) traceWindow {
	start := end.Add(-window)
	i := sort.Search(len(s), func(i int) bool { return s[i].At.After(start) })
	var w traceWindow
	for ; i < len(s) && !s[i].At.After(end); i++ {
		cut, ok := cutAtTime(cuts, s[i].At)
		if !ok {
			continue
		}
		w.CutKnown, w.Cut = true, cut
		w.Seconds++
		if s[i].RQ > cut {
			w.Above++
		}
		if s[i].RQ > w.MaxRQ {
			w.MaxRQ = s[i].RQ
		}
	}
	return w
}

// weightedMedian is the n-weighted median of vals: the value below which half the exchanges'
// windows sit. Zero for no weight.
func weightedMedian(vals []float64, weights []int) float64 {
	type vw struct {
		v float64
		w int
	}
	xs := make([]vw, len(vals))
	total := 0
	for i := range vals {
		xs[i] = vw{vals[i], weights[i]}
		total += weights[i]
	}
	if total == 0 {
		return 0
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i].v < xs[j].v })
	acc := 0
	for _, x := range xs {
		acc += x.w
		if 2*acc >= total {
			return x.v
		}
	}
	return xs[len(xs)-1].v
}

// summary is one op's week under one selection.
type summary struct {
	Windows, N              int
	P50, P99, WorstP99, Max float64
	WorstAt                 time.Time
	PhaseWorstP99, PhaseMax map[string]float64
}

// summarise folds lines into a summary.
func summarise(lines []opLine) summary {
	s := summary{PhaseWorstP99: map[string]float64{}, PhaseMax: map[string]float64{}}
	var p50s, p99s []float64
	var ws []int
	for _, l := range lines {
		t := l.Phase["total"]
		s.Windows++
		s.N += l.N
		p50s, p99s, ws = append(p50s, t.P50), append(p99s, t.P99), append(ws, l.N)
		if t.P99 > s.WorstP99 {
			s.WorstP99, s.WorstAt = t.P99, l.End
		}
		if t.Max > s.Max {
			s.Max = t.Max
		}
		for name, st := range l.Phase {
			if st.P99 > s.PhaseWorstP99[name] {
				s.PhaseWorstP99[name] = st.P99
			}
			if st.Max > s.PhaseMax[name] {
				s.PhaseMax[name] = st.Max
			}
		}
	}
	s.P50, s.P99 = weightedMedian(p50s, ws), weightedMedian(p99s, ws)
	return s
}

// dominant is the phase other than total holding the most of a slow line's tail: the one
// whose p99 is largest. The line does not say which phase the single slowest exchange spent
// its time in, so this attributes by the tail of each phase, not by the max.
func dominant(l opLine) string {
	best, bv := "", -1.0
	for _, p := range phases[1:] {
		if v := l.Phase[p].P99; v > bv {
			best, bv = p, v
		}
	}
	return best
}

type report struct {
	ops    []opLine
	locks  []lockLine
	cuts   []cutAt
	trace  []sample
	from   time.Time
	to     time.Time
	loaded float64 // share of a window's seconds above the cut for the trace to call it loaded
	slow   float64 // ms; a window whose total p99 reaches this is a slow window
	gate   float64 // ms; the gate's deadline
	margin float64 // ms; the headroom clause 4 requires inside it
}

func (r report) write(w io.Writer) {
	fmt.Fprintf(w, "range %s to %s\n", r.from.Format(time.RFC3339), r.to.Format(time.RFC3339))
	in := 0
	for _, s := range r.trace {
		if s.At.After(r.from) && !s.At.After(r.to) {
			in++
		}
	}
	traced := in > 0
	span := r.to.Sub(r.from).Seconds()
	if traced {
		fmt.Fprintf(w, "trace: %d seconds sampled of %.0f in the range (%.1f%%; the rest is the machine asleep or off)\n",
			in, span, 100*float64(in)/span)
	} else {
		fmt.Fprintln(w, "trace: no samples in the range, so loaded-by-trace is unavailable; "+
			"everything below is from daemon.log alone")
	}
	fmt.Fprintf(w, "cuts in force:")
	for _, c := range r.cuts {
		if !c.At.After(r.to) {
			fmt.Fprintf(w, " %s=%.2f", c.At.UTC().Format("01-02T15:04Z"), c.Cut)
		}
	}
	fmt.Fprintln(w)

	// One trace reading per distinct window end, shared by every op line at that end.
	tw := map[time.Time]traceWindow{}
	for _, l := range r.ops {
		if _, ok := tw[l.End]; !ok {
			tw[l.End] = windowOf(r.trace, r.cuts, l.End, l.Window)
		}
	}

	// Label against trace. A busy label in a window where no traced second was above the cut is
	// a disagreement; so is a window the trace calls loaded with only calm traffic.
	var busyLines, busyNoTrace, untraced int
	ends := map[time.Time]bool{}
	for _, l := range r.ops {
		t := tw[l.End]
		if t.Seconds == 0 {
			untraced++
		}
		if l.Load == "busy" {
			busyLines++
			if t.Seconds > 0 && t.Above == 0 {
				busyNoTrace++
			}
		}
		ends[l.End] = true
	}
	var tracedLoaded, loadedNoBusy int
	for end := range ends {
		t := tw[end]
		if t.Seconds == 0 || t.Frac() < r.loaded {
			continue
		}
		tracedLoaded++
		hasBusy := false
		for _, l := range r.ops {
			if l.End.Equal(end) && l.Load == "busy" {
				hasBusy = true
				break
			}
		}
		if !hasBusy {
			loadedNoBusy++
		}
	}
	if traced {
		fmt.Fprintf(w, "windows: %d with traffic, %d op lines, %d without any traced second\n", len(ends), len(r.ops), untraced)
		fmt.Fprintf(w, "label vs trace: %d busy lines, %d of them in a window with no traced second above the cut; "+
			"%d windows traced >=%.0f%% loaded, %d of them with no busy line\n",
			busyLines, busyNoTrace, tracedLoaded, 100*r.loaded, loadedNoBusy)
	} else {
		fmt.Fprintf(w, "windows: %d with traffic, %d op lines, %d of them labelled busy\n", len(ends), len(r.ops), busyLines)
	}

	byOp := map[string][]opLine{}
	var names []string
	for _, l := range r.ops {
		if _, ok := byOp[l.Op]; !ok {
			names = append(names, l.Op)
		}
		byOp[l.Op] = append(byOp[l.Op], l)
	}
	sort.Strings(names)

	fmt.Fprintf(w, "\nper op, total ms. p50 and p99 are the n-weighted median window's; worst p99 bounds the week's p99; max is exact.\n")
	fmt.Fprintf(w, "%-10s %-14s %5s %7s %7s %7s %9s %9s  %s\n", "op", "selection", "wins", "n", "p50", "p99", "worstp99", "max", "worst window")
	sel := []struct {
		name string
		keep func(opLine) bool
	}{
		{"all", func(opLine) bool { return true }},
		{"busy (label)", func(l opLine) bool { return l.Load == "busy" }},
		{"calm (label)", func(l opLine) bool { return l.Load == "calm" }},
		{"loaded(trace)", func(l opLine) bool { t := tw[l.End]; return t.Seconds > 0 && t.Frac() >= r.loaded }},
		{"touched(trace)", func(l opLine) bool { return tw[l.End].Above > 0 }},
	}
	for _, op := range names {
		for _, s := range sel {
			var keep []opLine
			for _, l := range byOp[op] {
				if s.keep(l) {
					keep = append(keep, l)
				}
			}
			if len(keep) == 0 {
				continue
			}
			m := summarise(keep)
			fmt.Fprintf(w, "%-10s %-14s %5d %7d %7.2f %7.2f %9.2f %9.2f  %s\n", op, s.name, m.Windows, m.N,
				m.P50, m.P99, m.WorstP99, m.Max, m.WorstAt.UTC().Format("01-02T15:04Z"))
		}
	}

	fmt.Fprintf(w, "\nper op, by phase, all windows: worst window p99 / max (ms)\n")
	fmt.Fprintf(w, "%-10s", "op")
	for _, p := range phases {
		fmt.Fprintf(w, " %19s", p)
	}
	fmt.Fprintln(w)
	for _, op := range names {
		m := summarise(byOp[op])
		fmt.Fprintf(w, "%-10s", op)
		for _, p := range phases {
			fmt.Fprintf(w, " %9.2f/%9.2f", m.PhaseWorstP99[p], m.PhaseMax[p])
		}
		fmt.Fprintln(w)
	}

	// Slow windows: which phase held the tail, and whether a lock was waited on long in it.
	lockAt := map[time.Time][]lockLine{}
	for _, l := range r.locks {
		lockAt[l.End] = append(lockAt[l.End], l)
	}
	fmt.Fprintf(w, "\nslow windows (total p99 >= %.0f ms): dominant phase by p99\n", r.slow)
	for _, op := range names {
		count := map[string]int{}
		n := 0
		for _, l := range byOp[op] {
			if l.Phase["total"].P99 >= r.slow {
				count[dominant(l)]++
				n++
			}
		}
		if n == 0 {
			continue
		}
		fmt.Fprintf(w, "%-10s %3d windows:", op, n)
		for _, p := range phases[1:] {
			if count[p] > 0 {
				fmt.Fprintf(w, " %s=%d", p, count[p])
			}
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "\nlocks: contended acquisitions and wait (ms) over the range\n")
	byLock := map[string][]lockLine{}
	var lnames []string
	for _, l := range r.locks {
		if _, ok := byLock[l.Lock]; !ok {
			lnames = append(lnames, l.Lock)
		}
		byLock[l.Lock] = append(byLock[l.Lock], l)
	}
	sort.Strings(lnames)
	fmt.Fprintf(w, "%-10s %5s %10s %9s %9s %9s\n", "lock", "wins", "contended", "p99", "worstp99", "max")
	for _, name := range lnames {
		var c int
		var p99s []float64
		var ws []int
		var worst, max float64
		for _, l := range byLock[name] {
			c += l.Contended
			p99s, ws = append(p99s, l.Wait.P99), append(ws, l.Contended)
			if l.Wait.P99 > worst {
				worst = l.Wait.P99
			}
			if l.Wait.Max > max {
				max = l.Wait.Max
			}
		}
		fmt.Fprintf(w, "%-10s %5d %10d %9.2f %9.2f %9.2f\n", name, len(byLock[name]), c, weightedMedian(p99s, ws), worst, max)
	}

	// Lock wait against dispatch in the slow status windows: the lock lines are per lock, not
	// per op, so the attribution is by window. A slow dispatch whose window's longest lock wait
	// is a small fraction of it was not waiting on a lock.
	fmt.Fprintf(w, "\nslow status windows: dispatch max vs the longest lock wait in the same window\n")
	var covered, slowN int
	for _, l := range byOp["status"] {
		d := l.Phase["dispatch"]
		if d.Max < r.slow {
			continue
		}
		slowN++
		var lw float64
		var ln string
		for _, k := range lockAt[l.End] {
			if k.Wait.Max > lw {
				lw, ln = k.Wait.Max, k.Lock
			}
		}
		if lw >= d.Max/2 {
			covered++
		}
		t := tw[l.End]
		fmt.Fprintf(w, "  %s %-4s n=%-4d dispatch p99/max=%7.2f/%7.2f  lock %-8s max=%7.2f",
			l.End.UTC().Format("01-02T15:04Z"), l.Load, l.N, d.P99, d.Max, ln, lw)
		if t.Seconds > 0 {
			fmt.Fprintf(w, "  rq max %.2f cut %.2f (%.0f%% above)", t.MaxRQ, t.Cut, 100*t.Frac())
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  %d of %d slow status windows have a lock wait at least half the slowest dispatch\n", covered, slowN)

	// Clause 4. acquire is the op the gate is blocked on. Loaded is the widest reading: the
	// daemon's label, or any traced second above the cut in the window, so that an acquire the
	// label called calm in a window that was not is still judged as loaded. With no trace that
	// second half is missing, and the label alone could understate, so every window is judged.
	selection := "acquire while loaded (label busy, or any traced second above the cut)"
	if !traced {
		selection = "acquire over ALL windows (no trace: an upper bound on loaded acquire)"
	}
	var busyAcq []opLine
	for _, l := range byOp["acquire"] {
		if !traced || l.Load == "busy" || tw[l.End].Above > 0 {
			busyAcq = append(busyAcq, l)
		}
	}
	fmt.Fprintf(w, "\n%s\n", gateVerdict(selection, summarise(busyAcq), byOp["acquire"], r.gate, r.margin))
}

// gateVerdict is clause 4's reading: the judged windows' worst acquire p99 against the deadline
// less the headroom, with selection saying which windows those are, and, separately, any acquire at all that reached the deadline itself.
// The second is not the clause's test, but an exchange that long is one the gate gave up on
// and let through ungoverned, and the line says so rather than leaving it to a reader.
//
// A window's line gives only its max, so what is counted is windows holding at least one such
// acquire: a lower bound on how many there were.
func gateVerdict(selection string, judged summary, all []opLine, gate, margin float64) string {
	limit := gate - margin
	verdict := "inside"
	if judged.WorstP99 > limit {
		verdict = "OUTSIDE"
	}
	s := fmt.Sprintf("gate: %s: %d windows, n=%d, "+
		"worst p99 %.2f ms; limit %.0f ms (%.0f deadline - %.0f headroom): p99 %s",
		selection, judged.Windows, judged.N, judged.WorstP99, limit, gate, margin, verdict)
	for _, l := range all {
		if t := l.Phase["total"]; t.Max >= gate {
			s += fmt.Sprintf("\ngate: but the window ending %s (load=%s, n=%d) held an acquire of %.2f ms, "+
				"at or past the %.0f ms deadline on daemon time alone",
				l.End.UTC().Format("01-02T15:04Z"), l.Load, l.N, t.Max, gate)
		}
	}
	return s
}

func main() {
	logPath := flag.String("log", os.ExpandEnv("$HOME/.claude/governor/daemon.log"), "daemon.log")
	fromS := flag.String("from", "", "start of the range, RFC3339 (required)")
	toS := flag.String("to", "", "end of the range, RFC3339 (default: from + 7 days)")
	loaded := flag.Float64("loaded", 0.5, "share of a window's traced seconds above the cut for the trace to call it loaded")
	slow := flag.Float64("slow", 20, "ms; a window whose p99 reaches this is listed as slow")
	gate := flag.Float64("gate", 100, "ms; the gate's deadline")
	margin := flag.Float64("margin", 30, "ms; the headroom clause 4 requires inside the deadline")
	flag.Parse()

	if err := run(*logPath, *fromS, *toS, flag.Args(), report{loaded: *loaded, slow: *slow, gate: *gate, margin: *margin}, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "latencyweek:", err)
		os.Exit(1)
	}
}

func run(logPath, fromS, toS string, traces []string, r report, out io.Writer) error {
	if fromS == "" {
		return errors.New("-from is required")
	}
	from, err := time.Parse(time.RFC3339, fromS)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	to := from.Add(7 * 24 * time.Hour)
	if toS != "" {
		if to, err = time.Parse(time.RFC3339, toS); err != nil {
			return fmt.Errorf("-to: %w", err)
		}
	}
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	ops, locks, cuts, err := parseLog(f)
	f.Close()
	if err != nil {
		return err
	}
	inRange := func(t time.Time) bool { return t.After(from) && !t.After(to) }
	for _, o := range ops {
		if inRange(o.End) {
			r.ops = append(r.ops, o)
		}
	}
	for _, l := range locks {
		if inRange(l.End) {
			r.locks = append(r.locks, l)
		}
	}
	if len(r.ops) == 0 {
		return errNoOps
	}
	r.cuts, r.from, r.to = cuts, from, to
	// A window ending just after from reaches back before it; read the trace from there.
	for _, p := range traces {
		s, err := readSamples(p, from.Add(-time.Hour), to)
		if err != nil {
			return err
		}
		r.trace = append(r.trace, s...)
	}
	r.trace = dedupe(r.trace)
	r.write(out)
	return nil
}
