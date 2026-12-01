package main

import (
	"context"
	"fmt"
	"time"

	timing "github.com/peter3605/claude-governor/internal/latency"
)

// Reply latency for every exchange, not just the failed ones (GOV-B67).
//
// GOV-B49's week found the daemon taking 68 ms (median) and up to 4.66 s to answer status
// requests the status line had already given up on. Only failures were logged, so nothing
// said how long the replies that arrived took, or where the time went. Every exchange now
// files its timings into a fixed histogram per op, load and phase, and every latencyInterval
// one line per op that saw traffic is written to daemon.log:
//
//	latency op=status load=calm n=598 window=10m0s total=0.31/4.10/310.20ms sched=... read=... dispatch=... write=...
//
// Each phase is p50/p99/max in milliseconds, p50 and p99 to within one bucket (latency
// package). The phases split the time the way the cause has to be named:
//
//   - sched: Accept returned to the handler goroutine running. Time the daemon waited for a
//     CPU. Large here and nowhere else is starvation.
//   - read: reading and decoding the request line. This includes however long the client
//     took to write it, so a client starved of CPU shows here, not as daemon time.
//   - dispatch: the handler, lock waits included. The lock lines below say which lock.
//   - write: encoding the reply and writing it to the socket.
//   - total: Accept returned to the first reply line written. A parked acquire's wait is
//     the point of parking, not latency, so its interim line ends the exchange.
//
// None of this sees the time before Accept: a connection waiting in the kernel's backlog,
// or a client process starting up, is invisible to the daemon. GOV-B49's took=0.1 ms
// misses were that.
//
// load=busy is an exchange that arrived while the run queue was above the controller's cut
// at the last tick, so the loaded and calm distributions never have to be pulled apart by
// timestamp afterwards. A daemon without a control loop is always calm.
//
// Then one line per lock that anyone waited on, over the same window:
//
//	latency lock=machine contended=3 window=10m0s wait=0.05/2.10/2.10ms
//
// An uncontended Lock is never timed (latency.Mutex), so contended is how many acquisitions
// waited at all, and wait is how long those ones waited.
//
// THE COST, IN THE LOG. One line per active op and load, per lock waited on, per window:
// a typical window has status, acquire, finish and confirm traffic, so about five lines, or
// 720 lines and under 200 KB a day. daemon.log rotates at 4 MiB, which that leaves at over
// three weeks of history. A window with no traffic and no contention writes nothing.

// latencyInterval is how often the summary is written. Ten minutes is short enough to line
// up with a busy spell in the trace and long enough that the summary does not crowd the
// budget lines out of daemon.log.
const latencyInterval = 10 * time.Minute

// phase is one stretch of an exchange.
type phase int

const (
	phaseTotal phase = iota
	phaseSched
	phaseRead
	phaseDispatch
	phaseWrite
	numPhases
)

var phaseNames = [numPhases]string{"total", "sched", "read", "dispatch", "write"}

// latencyOps is every op knownOps answers, in the order they are logged, then "other" for
// anything else, which exchangeOf already folds to "other".
var latencyOps = [...]string{
	"acquire", "confirm", "release", "finish", "background", "settle", "session", "status",
	"advise", "control", "other",
}

// opIndex is op's slot in latencyOps. A linear scan of eleven short strings: cheaper than
// a map lookup at this size, and it allocates nothing.
func opIndex(op string) int {
	for i, o := range latencyOps {
		if o == op {
			return i
		}
	}
	return len(latencyOps) - 1
}

// latencyBook is every histogram the exchanges write into: [op][busy][phase]. Its zero
// value is ready to use, so a daemon built as a struct literal in a test has one.
type latencyBook struct {
	h [len(latencyOps)][2][numPhases]timing.Hist
}

// record files one exchange. Atomics only, no allocation: it runs on every reply.
func (b *latencyBook) record(op string, busy bool, accepted, began, parsed, dispatched, wrote time.Time) {
	load := 0
	if busy {
		load = 1
	}
	h := &b.h[opIndex(op)][load]
	h[phaseTotal].Observe(wrote.Sub(accepted))
	h[phaseSched].Observe(began.Sub(accepted))
	h[phaseRead].Observe(parsed.Sub(began))
	h[phaseDispatch].Observe(dispatched.Sub(parsed))
	h[phaseWrite].Observe(wrote.Sub(dispatched))
}

// namedLock is one of the daemon's timed locks, by the name the log gives it.
type namedLock struct {
	name string
	wait *timing.Hist
}

// timedLocks is every lock on a request path whose waits are recorded. The table, the
// wait queue and the deny log can be nil in a daemon a test built by hand.
func (d *daemon) timedLocks() []namedLock {
	locks := []namedLock{
		{"signals", &d.signalsMu.Wait},
		{"machine", &d.machineMu.Wait},
		{"peak", &d.peakMu.Wait},
		{"override", &d.overrides.mu.Wait},
	}
	if d.table != nil {
		locks = append(locks, namedLock{"lease", d.table.LockWait()})
	}
	if d.waits != nil {
		locks = append(locks, namedLock{"waits", &d.waits.mu.Wait})
	}
	if d.denials != nil {
		locks = append(locks, namedLock{"denials", &d.denials.mu.Wait})
	}
	return locks
}

// latencyLines drains every histogram and returns the summary for the window just ended,
// one line per op and load that saw an exchange and per lock that saw a wait. Nothing at all
// for a quiet window.
func (d *daemon) latencyLines(window time.Duration) []string {
	var lines []string
	for i, op := range latencyOps {
		for load, name := range [2]string{"calm", "busy"} {
			h := &d.lat.h[i][load]
			var s [numPhases]timing.Summary
			for p := range s {
				s[p] = h[p].Drain()
			}
			if s[phaseTotal].N == 0 {
				continue
			}
			line := fmt.Sprintf("latency op=%s load=%s n=%d window=%s", op, name, s[phaseTotal].N, window)
			for p, sum := range s {
				line += fmt.Sprintf(" %s=%s", phaseNames[p], fmtSummary(sum))
			}
			lines = append(lines, line)
		}
	}
	for _, l := range d.timedLocks() {
		s := l.wait.Drain()
		if s.N == 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("latency lock=%s contended=%d window=%s wait=%s",
			l.name, s.N, window, fmtSummary(s)))
	}
	return lines
}

// fmtSummary renders p50/p99/max in milliseconds to a hundredth: "0.31/4.10/310.20ms".
// Fixed units, so a week of lines can be compared with nothing but awk.
func fmtSummary(s timing.Summary) string {
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	return fmt.Sprintf("%.2f/%.2f/%.2fms", ms(s.P50), ms(s.P99), ms(s.Max))
}

// logLatency writes the summary every interval until ctx is cancelled. It is the only
// reader of the histograms, and it writes from its own goroutine, so a slow log file never
// sits in front of a reply.
func (d *daemon) logLatency(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, line := range d.latencyLines(interval) {
				fmt.Fprintf(d.diag, "governor daemon: %s\n", line)
			}
		}
	}
}
