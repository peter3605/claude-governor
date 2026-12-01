package latency

import (
	"sync"
	"testing"
	"time"
)

// Every duration falls in a bucket whose edges contain it, and a bucket's upper edge is at
// most 25% above its lower one: the resolution the package comment promises.
func TestBucketsContainTheirSamples(t *testing.T) {
	for ns := int64(0); ns < int64(40*time.Second); ns = ns*17/16 + 1 {
		d := time.Duration(ns)
		i := bucketOf(d)
		top := i == numBuckets-1
		if !top && d >= upperEdge(i) {
			t.Fatalf("%v in bucket %d, whose upper edge is %v", d, i, upperEdge(i))
		}
		if i > 0 && d < upperEdge(i-1) {
			t.Fatalf("%v in bucket %d, but bucket %d already reaches %v", d, i, i-1, upperEdge(i-1))
		}
		if i > 1 {
			lo := upperEdge(i - 1)
			if hi := upperEdge(i); hi*4 > lo*5 {
				t.Fatalf("bucket %d spans %v..%v, wider than 25%%", i, lo, hi)
			}
		}
	}
	if top := upperEdge(numBuckets - 1); top < 30*time.Second {
		t.Fatalf("the top bucket ends at %v; a 4.66 s reply (GOV-B49's max) needs room above it", top)
	}
}

func TestBeyondTheTopBucketIsStillCountedAndMaxIsExact(t *testing.T) {
	var h Hist
	h.Observe(time.Hour)
	s := h.Drain()
	if s.N != 1 || s.Max != time.Hour || s.P99 != time.Hour {
		t.Fatalf("got %+v, want one sample with an exact max of 1h", s)
	}
}

func TestDrainReportsPercentilesAndEmpties(t *testing.T) {
	var h Hist
	for range 98 {
		h.Observe(100 * time.Microsecond)
	}
	h.Observe(10 * time.Millisecond)
	h.Observe(300 * time.Millisecond)

	s := h.Drain()
	if s.N != 100 {
		t.Fatalf("N = %d, want 100", s.N)
	}
	if s.P50 < 100*time.Microsecond || s.P50 > 125*time.Microsecond {
		t.Errorf("P50 = %v, want 100µs within one bucket", s.P50)
	}
	if s.P99 < 10*time.Millisecond || s.P99 > 12500*time.Microsecond {
		t.Errorf("P99 = %v, want 10ms within one bucket", s.P99)
	}
	if s.Max != 300*time.Millisecond {
		t.Errorf("Max = %v, want 300ms exactly", s.Max)
	}
	if again := h.Drain(); again != (Summary{}) {
		t.Fatalf("second Drain = %+v, want empty", again)
	}
}

// A negative duration (two readings that straddled a wall-clock step) is zero, not a panic
// and not an index below the array.
func TestNegativeIsZero(t *testing.T) {
	var h Hist
	h.Observe(-time.Second)
	if s := h.Drain(); s.N != 1 || s.Max != 0 {
		t.Fatalf("got %+v", s)
	}
}

// Concurrent Observe and Drain lose nothing: every sample is counted in exactly one
// interval. Run with -race, this is also the proof that nothing here needs a lock.
func TestConcurrentObserveAndDrainLoseNothing(t *testing.T) {
	var h Hist
	const writers, each = 8, 5000
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				h.Observe(time.Duration(w*each+i) * time.Nanosecond * 37)
			}
		}()
	}
	var total uint64
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for {
		select {
		case <-done:
			total += h.Drain().N
			if total != writers*each {
				t.Fatalf("counted %d samples, want %d", total, writers*each)
			}
			return
		default:
			total += h.Drain().N
		}
	}
}

func TestMutexRecordsOnlyContendedWaits(t *testing.T) {
	var m Mutex
	m.Lock()
	m.Unlock()
	if s := m.Wait.Drain(); s.N != 0 {
		t.Fatalf("an uncontended Lock recorded %d waits", s.N)
	}

	m.Lock()
	got := make(chan struct{})
	go func() {
		m.Lock()
		close(got)
		m.Unlock()
	}()
	time.Sleep(20 * time.Millisecond)
	m.Unlock()
	<-got
	s := m.Wait.Drain()
	if s.N != 1 {
		t.Fatalf("one contended Lock recorded %d waits", s.N)
	}
	if s.Max < 15*time.Millisecond {
		t.Fatalf("wait recorded as %v, want about 20ms", s.Max)
	}
}

// Observe allocates nothing: it runs on the reply path of every request.
func TestObserveDoesNotAllocate(t *testing.T) {
	var h Hist
	var m Mutex
	if n := testing.AllocsPerRun(1000, func() {
		h.Observe(123 * time.Microsecond)
		m.Lock()
		m.Unlock()
	}); n != 0 {
		t.Fatalf("Observe and an uncontended Lock allocate %v times per call", n)
	}
}
