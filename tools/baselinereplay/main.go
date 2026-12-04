// Command baselinereplay replays recorded run-queue samples through the daemon's own learner
// (internal/calibrate.Baseline) and reports the figures GOV-B73's learning rule was chosen
// from: how stable a learned baseline is for each window, how much use a fresh one needs, what
// it would have put in force against the calibrations that actually were, and how often it
// would have rewritten config.json.
//
//	go run ./tools/baselinereplay -log ~/.claude/governor/daemon.log \
//	    ~/.claude/governor/samples.jsonl.gz ~/governor-b63-archive/*.gz ~/.claude/governor/samples.jsonl*
//
// ELIGIBILITY FOLLOWS THE DAEMON'S RULE (calibrate.Eligible) AS FAR AS A TRACE CAN STATE IT.
// Build holds come from daemon.log's `budget release ... kind=build ... held=` lines and waits
// from `park-granted` / `park-expired` (`waited=`), each extended by LearnSettle. The daemon's
// wake filter is not in the trace, so a gap of more than budget.SleepGap between samples stands
// for a sleep and the LearnSettle after it is excluded. Samples older than the log have no hold
// record at all, so before 2026-11-14 this is an upper bound on contamination, not a measure of
// the daemon's: builds then are in the baseline and the median has to survive them.
package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peter3605/claude-governor/internal/budget"
	"github.com/peter3605/claude-governor/internal/calibrate"
)

type sample struct {
	at     time.Time
	rq     float64
	claude int
}

type interval struct{ from, to time.Time }

type thresholdAt struct {
	at  time.Time
	cut float64
}

func main() {
	logPath := flag.String("log", "", "daemon.log, for build holds, waits and the calibrated cut in force")
	hourlyPath := flag.String("hourly", "", "also write one CSV row per hour of eligible samples: count and quartiles")
	flag.Parse()
	samples, err := readSamples(flag.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var holds []interval
	var inForce []thresholdAt
	if *logPath != "" {
		holds, inForce, err = readLog(*logPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	report(os.Stdout, samples, holds, inForce)
	if *hourlyPath != "" {
		if err := writeHourly(*hourlyPath, samples, eligible(samples, holds)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

// writeHourly is the evidence behind the report at a size a repository can hold: per hour, how
// many samples there were, how many were eligible, and the quartiles of the eligible ones.
func writeHourly(path string, samples []sample, ok []bool) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	fmt.Fprintln(bw, "hour_utc,samples,eligible,p25,p50,p75")
	flush := func(h int64, n int, rq []float64) {
		if n == 0 {
			return
		}
		if len(rq) == 0 {
			fmt.Fprintf(bw, "%s,%d,0,,,\n", time.Unix(h*3600, 0).UTC().Format("2006-01-02T15"), n)
			return
		}
		fmt.Fprintf(bw, "%s,%d,%d,%.2f,%.2f,%.2f\n", time.Unix(h*3600, 0).UTC().Format("2006-01-02T15"),
			n, len(rq), pct(rq, .25), pct(rq, .5), pct(rq, .75))
	}
	cur, n := int64(-1), 0
	var rq []float64
	for i, s := range samples {
		if h := s.at.Unix() / 3600; h != cur {
			flush(cur, n, rq)
			cur, n, rq = h, 0, rq[:0]
		}
		n++
		if ok[i] {
			rq = append(rq, s.rq)
		}
	}
	flush(cur, n, rq)
	if err := bw.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// readSamples reads every sample record from the files given, deduplicated by timestamp
// (rotated copies overlap) and sorted.
func readSamples(paths []string) ([]sample, error) {
	seen := map[int64]bool{}
	var out []sample
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		var r io.Reader = f
		if strings.HasSuffix(p, ".gz") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				f.Close()
				return nil, fmt.Errorf("%s: %w", p, err)
			}
			r = gz
		}
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			line := sc.Bytes()
			if !strings.Contains(string(line[:min(len(line), 80)]), `"kind":"sample"`) {
				continue
			}
			var rec struct {
				TS     time.Time `json:"ts"`
				Sample struct {
					RunQueue    float64 `json:"runqueue"`
					ClaudeRoots int     `json:"claude_roots"`
				} `json:"sample"`
			}
			if json.Unmarshal(line, &rec) != nil {
				continue
			}
			k := rec.TS.UnixNano()
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, sample{at: rec.TS, rq: rec.Sample.RunQueue, claude: rec.Sample.ClaudeRoots})
		}
		f.Close()
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out, nil
}

var (
	logLine   = regexp.MustCompile(`^(\S+) (?:budget (\S+) (.*)|governor daemon: run-queue threshold ([\d.]+),)`)
	heldRe    = regexp.MustCompile(`held=(\S+)`)
	waitedRe  = regexp.MustCompile(`waited=(\S+)`)
	durationR = regexp.MustCompile(`([\d.]+)(h|ms|µs|us|m|s)`)
)

// readLog extracts build holds, waits, and every run-queue threshold the daemon put in force.
func readLog(path string) ([]interval, []thresholdAt, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var holds []interval
	var cuts []thresholdAt
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := logLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, m[1])
		if err != nil {
			continue
		}
		if m[4] != "" {
			v, _ := strconv.ParseFloat(m[4], 64)
			cuts = append(cuts, thresholdAt{at, v})
			continue
		}
		var d time.Duration
		switch {
		case m[2] == "release" && strings.Contains(m[3], "kind=build"):
			d = logDuration(heldRe, m[3])
		case m[2] == "park-granted" || m[2] == "park-expired":
			d = logDuration(waitedRe, m[3])
		default:
			continue
		}
		holds = append(holds, interval{at.Add(-d), at})
	}
	sort.Slice(holds, func(i, j int) bool { return holds[i].from.Before(holds[j].from) })
	return holds, cuts, sc.Err()
}

func logDuration(re *regexp.Regexp, s string) time.Duration {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	var total float64
	for _, p := range durationR.FindAllStringSubmatch(m[1], -1) {
		v, _ := strconv.ParseFloat(p[1], 64)
		total += v * map[string]float64{"h": 3600, "m": 60, "s": 1, "ms": 1e-3, "µs": 1e-6, "us": 1e-6}[p[2]]
	}
	return time.Duration(total * float64(time.Second))
}

// eligible marks each sample by the daemon's rule: no build held and nothing waiting within
// LearnSettle, and no sleep within LearnSettle.
func eligible(samples []sample, holds []interval) []bool {
	out := make([]bool, len(samples))
	h := 0
	var lastLoaded time.Time
	for i, s := range samples {
		// An interval that has begun counts as loaded until its end, which may be after this
		// sample: Eligible then sees a negative age and refuses it, as it should.
		for h < len(holds) && !holds[h].from.After(s.at) {
			if holds[h].to.After(lastLoaded) {
				lastLoaded = holds[h].to
			}
			h++
		}
		if i > 0 && s.at.Sub(samples[i-1].at) > budget.SleepGap && s.at.After(lastLoaded) {
			lastLoaded = s.at
		}
		out[i] = calibrate.Eligible(s.at, true, lastLoaded)
	}
	return out
}

func report(w io.Writer, samples []sample, holds []interval, inForce []thresholdAt) {
	if len(samples) == 0 {
		fmt.Fprintln(w, "no samples")
		return
	}
	ok := eligible(samples, holds)
	var elig, working []float64
	for i, s := range samples {
		if ok[i] {
			elig = append(elig, s.rq)
			if s.claude > 0 {
				working = append(working, s.rq)
			}
		}
	}
	fmt.Fprintf(w, "samples %d, %s to %s; eligible %d (%.1f%%); hold/wait intervals from the log %d\n\n",
		len(samples), samples[0].at.UTC().Format(time.RFC3339), samples[len(samples)-1].at.UTC().Format(time.RFC3339),
		len(elig), 100*float64(len(elig))/float64(len(samples)), len(holds))

	fmt.Fprintf(w, "ONE-SHOT: what a calibrate reads at a random eligible second, run queue per core\n")
	fmt.Fprintf(w, "  p5 %.2f  p25 %.2f  p50 %.2f  p75 %.2f  p95 %.2f\n\n",
		pct(elig, .05), pct(elig, .25), pct(elig, .5), pct(elig, .75), pct(elig, .95))

	hours := hourly(samples, ok)
	whole := pct(elig, .5)
	fmt.Fprintf(w, "WINDOW: the median of the last N hours of eligible samples (use, not wall clock), evaluated every hour of wall clock\n")
	for _, win := range []int{1, 4, 12, 24, 72, 168} {
		vals := rolling(hours, win)
		var dev []float64
		for _, v := range vals {
			dev = append(dev, math.Abs(v-whole))
		}
		fmt.Fprintf(w, "  %4dh  learned p5 %.2f p50 %.2f p95 %.2f max %.2f   |learned - trace median| p95 %.2f\n",
			win, pct(vals, .05), pct(vals, .5), pct(vals, .95), pct(vals, 1), pct(dev, .95))
	}
	fmt.Fprintln(w)

	coldStart(w, samples, ok)
	inForceReport(w, samples, ok, inForce)
}

// eligibleSeries is the eligible samples in order, with the index of the first one in each
// wall-clock hour that has any.
type eligibleSeries struct {
	rq        []float64
	hourStart []int
}

func hourly(samples []sample, ok []bool) eligibleSeries {
	var e eligibleSeries
	last := int64(-1)
	for i, s := range samples {
		if !ok[i] {
			continue
		}
		if h := s.at.Unix() / 3600; h != last {
			last = h
			e.hourStart = append(e.hourStart, len(e.rq))
		}
		e.rq = append(e.rq, s.rq)
	}
	return e
}

// rolling is, at the end of each hour, the median of the last win hours of eligible samples,
// once that many have been taken.
func rolling(e eligibleSeries, win int) []float64 {
	var out []float64
	for k := 1; k <= len(e.hourStart); k++ {
		end := len(e.rq)
		if k < len(e.hourStart) {
			end = e.hourStart[k]
		}
		from := end - win*3600
		if from < 0 {
			continue
		}
		out = append(out, pct(e.rq[from:end], .5))
	}
	return out
}

// coldStart starts a fresh learner every six hours and asks how far its answer, after N hours
// of eligible samples, sits from the median of the following week's working seconds — what a
// calibrate run under real work would read, taken over enough of it to be the answer rather
// than one draw. Starts with less than a day of following working samples are skipped.
func coldStart(w io.Writer, samples []sample, ok []bool) {
	var et []time.Time
	var er []float64
	var wt []time.Time
	var wr []float64
	for i, s := range samples {
		if ok[i] {
			et, er = append(et, s.at), append(er, s.rq)
			if s.claude > 0 {
				wt, wr = append(wt, s.at), append(wr, s.rq)
			}
		}
	}
	type start struct {
		i   int
		ref float64
	}
	var starts []start
	for t := et[0]; t.Before(et[len(et)-1]); t = t.Add(6 * time.Hour) {
		i := sort.Search(len(et), func(k int) bool { return !et[k].Before(t) })
		a := sort.Search(len(wt), func(k int) bool { return !wt[k].Before(t) })
		b := sort.Search(len(wt), func(k int) bool { return !wt[k].Before(t.Add(7 * 24 * time.Hour)) })
		if b-a < 86400 {
			continue
		}
		starts = append(starts, start{i, pct(wr[a:b], .5)})
	}
	var oneIn, oneN int
	for _, s := range starts {
		for k := s.i; k < len(er) && k < s.i+7*86400; k += 997 {
			oneN++
			if math.Abs(er[k]-s.ref) <= calibrate.LearnTolerance {
				oneIn++
			}
		}
	}
	fmt.Fprintf(w, "COLD START: %d starts, tolerance ±%.2f per core around the following week's working median\n",
		len(starts), calibrate.LearnTolerance)
	fmt.Fprintf(w, "  one-shot calibrate at a random second   within %.1f%%\n", 100*float64(oneIn)/float64(max(oneN, 1)))
	for _, hrs := range []int{1, 2, 4, 8, 12, 24} {
		in, n, worst := 0, 0, 0.0
		for _, s := range starts {
			if s.i+hrs*3600 > len(er) {
				continue
			}
			var b calibrate.Baseline
			for k := s.i; k < s.i+hrs*3600; k++ {
				// Observed at a synthetic clock one second apart, so the window is the samples'
				// count and not the gaps between them: this asks how many SAMPLES are enough.
				b.Observe(et[s.i].Add(time.Duration(k-s.i)*time.Second), er[k])
			}
			l, _ := b.Learn(time.Time{})
			d := math.Abs(l.Ambient - s.ref)
			n++
			if d <= calibrate.LearnTolerance {
				in++
			}
			worst = math.Max(worst, d)
		}
		fmt.Fprintf(w, "  learned after %2dh of eligible samples   within %5.1f%%  worst %.2f  (n=%d)\n",
			hrs, 100*float64(in)/float64(max(n, 1)), worst, n)
	}
	fmt.Fprintln(w)
}

// inForceReport drives a learner over the trace exactly as the daemon would, hour by hour, and
// prints per day the cut it would have put in force beside the calibrated one that was, then
// counts the config writes each deadband would have made.
func inForceReport(w io.Writer, samples []sample, ok []bool, inForce []thresholdAt) {
	var b calibrate.Baseline
	type point struct {
		at  time.Time
		l   calibrate.Learned
		ok  bool
		cut float64
	}
	var points []point
	lastHour := int64(-1)
	for i, s := range samples {
		if ok[i] {
			b.Observe(s.at, s.rq)
		}
		if h := s.at.Unix() / 3600; h != lastHour {
			lastHour = h
			l, good := b.Learn(time.Time{})
			points = append(points, point{s.at, l, good, calibrate.LearnedCut(l)})
		}
	}
	calibrated := func(t time.Time) float64 {
		v := 0.0
		for _, c := range inForce {
			if c.at.After(t) {
				break
			}
			v = c.cut
		}
		return v
	}
	fmt.Fprintf(w, "IN FORCE: per day at 23:00 local, the learned cut (last 72 h of use, armed at 24 h) beside the calibrated cut the daemon logged\n")
	fmt.Fprintf(w, "  day         learned-ambient  hours-of-use  learned-cut  calibrated-cut\n")
	for _, p := range points {
		if p.at.Local().Hour() != 23 {
			continue
		}
		lc, cc := "-", "-"
		if p.ok {
			lc = fmt.Sprintf("%.2f", p.cut)
		}
		if c := calibrated(p.at); c > 0 {
			cc = fmt.Sprintf("%.2f", c)
		}
		fmt.Fprintf(w, "  %s  %6.2f%s       %6.1f        %6s       %6s\n", p.at.Local().Format("2006-01-02"),
			p.l.Ambient, map[bool]string{true: "*", false: " "}[p.l.Capped], float64(p.l.Samples)/3600, lc, cc)
	}
	fmt.Fprintln(w, "  (* = held at the cap)")
	var cuts []float64
	for _, c := range inForce {
		cuts = append(cuts, c.cut)
	}
	if len(cuts) > 0 {
		fmt.Fprintf(w, "  calibrated cuts logged: %d, from %.2f to %.2f\n", len(cuts), pct(cuts, 0), pct(cuts, 1))
	}
	var learned []float64
	for _, p := range points {
		if p.ok {
			learned = append(learned, p.cut)
		}
	}
	if len(learned) > 0 {
		fmt.Fprintf(w, "  learned cuts, hourly: %d, from %.2f to %.2f (p5 %.2f, p95 %.2f)\n",
			len(learned), pct(learned, 0), pct(learned, 1), pct(learned, .05), pct(learned, .95))
	}
	days := samples[len(samples)-1].at.Sub(samples[0].at).Hours() / 24
	for _, band := range []float64{0.01, calibrate.LearnDeadband} {
		writes, cur := 0, 0.0
		for _, p := range points {
			if p.ok && (cur == 0 || math.Abs(p.cut-cur) >= band-1e-9) {
				writes++
				cur = p.cut
			}
		}
		fmt.Fprintf(w, "  config writes with a %.2f deadband: %d (%.1f per day over %.0f days)\n", band, writes, float64(writes)/days, days)
	}
}

func pct(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	return s[min(len(s)-1, int(p*float64(len(s))))]
}
