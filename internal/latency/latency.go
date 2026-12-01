// Package latency records how long things take without taking a lock or allocating to do
// it (GOV-B67).
//
// GOV-B49's week found status replies the daemon took 68 ms (median) to 4.66 s to write, for
// an op that should take well under a millisecond. Only the replies that failed were
// logged, so nothing said whether that was the daemon waiting for a CPU, waiting on a lock,
// or doing slow work. This package is what the daemon measures that with.
//
// THE MEASUREMENT MUST NOT BECOME THE LATENCY. Everything here is on the reply path of every
// request, the gate's included, so a sample is a handful of atomic adds into an array that
// was allocated with the daemon: no mutex, no map, no allocation. The price is resolution.
// A sample lands in one of a fixed set of buckets, four per power of two, so a reported
// percentile is the upper edge of its bucket: never under the true value, and at most about
// 25% over it. Max is exact.
package latency

import (
	"math/bits"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// subBits splits each power of two into 1<<subBits buckets.
	subBits = 2
	// floorBits is where the buckets start: 2^10 ns, about 1 µs. Below that is bucket 0,
	// and nothing on a Unix socket round trip is that fast, so no resolution is lost there.
	// Bucketing on nanoseconds rather than whole microseconds keeps every edge exact.
	floorBits = 10
	// octaves is how many powers of two the buckets cover above the floor: 2^10 ns to
	// 2^35 ns, about 34 s. Anything longer shares the top bucket; Max still reports it
	// exactly.
	octaves = 25
	// numBuckets counts bucket 0 and the octaves<<subBits above it.
	numBuckets = 1 + octaves<<subBits
)

// Hist is a histogram of durations whose zero value is ready to use. Observe and Drain may
// be called from any number of goroutines at once.
type Hist struct {
	b   [numBuckets]atomic.Uint64
	max atomic.Int64 // nanoseconds
}

// Observe records one duration. A negative one, which a wall-clock step could produce
// between two readings that were not both monotonic, counts as zero.
func (h *Hist) Observe(d time.Duration) {
	if d < 0 {
		d = 0
	}
	h.b[bucketOf(d)].Add(1)
	for {
		m := h.max.Load()
		if int64(d) <= m || h.max.CompareAndSwap(m, int64(d)) {
			return
		}
	}
}

// Summary is what a Hist held over one interval.
type Summary struct {
	N             uint64
	P50, P99, Max time.Duration
}

// Drain returns what was observed since the last Drain and empties the histogram.
//
// It is not a snapshot. A sample that lands while Drain is walking the buckets is counted
// in this interval or the next, never in both and never lost, which is all a periodic
// summary needs; Max can be reset just after a sample larger than any bucket it was counted
// in, so a summary's Max is the largest sample Drain saw, and P99 is clamped to it.
func (h *Hist) Drain() Summary {
	var counts [numBuckets]uint64
	var s Summary
	for i := range h.b {
		counts[i] = h.b[i].Swap(0)
		s.N += counts[i]
	}
	s.Max = time.Duration(h.max.Swap(0))
	if s.N == 0 {
		return Summary{}
	}
	s.P50 = quantile(&counts, s.N, 50, s.Max)
	s.P99 = quantile(&counts, s.N, 99, s.Max)
	return s
}

// quantile is the upper edge of the bucket holding the pct'th percentile sample, clamped to
// max. The top bucket has no upper edge (it takes everything past the last octave), so a
// percentile that lands there is max itself.
func quantile(counts *[numBuckets]uint64, n, pct uint64, max time.Duration) time.Duration {
	// The rank of the sample, counted from 1: ceil(n*pct/100).
	rank := (n*pct + 99) / 100
	var seen uint64
	for i, c := range counts {
		seen += c
		if seen >= rank && i < numBuckets-1 {
			return min(upperEdge(i), max)
		}
	}
	return max
}

// bucketOf is the bucket a duration falls in. Bucket 0 is under 2^floorBits ns. Above
// that, with e = o + floorBits, bucket 1 + o<<subBits + s holds
// [2^e (1 + s/4), 2^e (1 + (s+1)/4)) ns.
func bucketOf(d time.Duration) int {
	ns := uint64(d)
	if ns < 1<<floorBits {
		return 0
	}
	e := bits.Len64(ns) - 1
	sub := (ns >> (e - subBits)) & (1<<subBits - 1)
	return min(1+(e-floorBits)<<subBits+int(sub), numBuckets-1)
}

// upperEdge is the smallest duration that does not fall in bucket i. Exact, because
// e >= floorBits > subBits.
func upperEdge(i int) time.Duration {
	if i == 0 {
		return 1 << floorBits
	}
	o, sub := (i-1)>>subBits, (i-1)&(1<<subBits-1)
	return time.Duration((uint64(1<<subBits+sub+1) << (o + floorBits)) >> subBits)
}

// Mutex is a sync.Mutex that records, in Wait, how long each contended Lock waited.
//
// An uncontended Lock is one TryLock and no clock reading, so a lock nobody fights over
// costs what it did. Only a Lock that had to wait reads the clock, twice, and that wait
// is the thing being measured. The zero value is an unlocked Mutex, as sync.Mutex's is.
type Mutex struct {
	mu   sync.Mutex
	Wait Hist
}

// Lock locks m, recording the wait if it had to wait.
func (m *Mutex) Lock() {
	if m.mu.TryLock() {
		return
	}
	start := time.Now()
	m.mu.Lock()
	m.Wait.Observe(time.Since(start))
}

// Unlock unlocks m.
func (m *Mutex) Unlock() { m.mu.Unlock() }
