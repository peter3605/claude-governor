package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// summaryRe is one phase's p50/p99/max: the shape GOV-B67's week will be read with awk.
const summaryRe = `\d+\.\d{2}/\d+\.\d{2}/\d+\.\d{2}ms`

var (
	opLineRe = regexp.MustCompile(`^latency op=(\w+) load=(calm|busy) n=(\d+) window=\S+` +
		` total=` + summaryRe + ` sched=` + summaryRe + ` read=` + summaryRe +
		` dispatch=` + summaryRe + ` write=` + summaryRe + `$`)
	lockLineRe = regexp.MustCompile(`^latency lock=(\w+) contended=(\d+) window=\S+ wait=` + summaryRe + `$`)
)

// record files one exchange whose phases are the given lengths, laid end to end.
func recordExchange(d *daemon, op string, busy bool, sched, read, dispatch, write time.Duration) {
	t0 := time.Now()
	began := t0.Add(sched)
	parsed := began.Add(read)
	dispatched := parsed.Add(dispatch)
	d.lat.record(op, busy, t0, began, parsed, dispatched, dispatched.Add(write))
}

// TestLatencyLineFormat is GOV-B67 clause 1's format: one line per op and load that saw
// traffic, every phase as p50/p99/max, and the numbers are the ones recorded.
func TestLatencyLineFormat(t *testing.T) {
	d := newDaemon(4, io.Discard)
	for range 9 {
		recordExchange(d, "status", false, 10*time.Microsecond, 20*time.Microsecond, 100*time.Microsecond, 30*time.Microsecond)
	}
	recordExchange(d, "status", false, 200*time.Millisecond, 0, 0, 0) // a starved one
	recordExchange(d, "acquire", true, 0, 0, 2*time.Millisecond, 0)

	lines := d.latencyLines(10 * time.Minute)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want one for status/calm and one for acquire/busy:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, l := range lines {
		if !opLineRe.MatchString(l) {
			t.Fatalf("line does not match the documented format:\n%s", l)
		}
	}
	// Ops are logged in latencyOps order, acquire first.
	if !strings.HasPrefix(lines[0], "latency op=acquire load=busy n=1 window=10m0s ") {
		t.Errorf("first line = %q", lines[0])
	}
	status := lines[1]
	if !strings.HasPrefix(status, "latency op=status load=calm n=10 ") {
		t.Errorf("status line = %q", status)
	}
	// The starved exchange is the sched max and the total max, exactly; it is the one in
	// ten, so the median sched stays in the microseconds.
	if !strings.Contains(status, " sched=0.01/200.00/200.00ms ") {
		t.Errorf("status sched is wrong: %q", status)
	}
	// 160 µs lands in [131 µs, 164 µs), reported as its upper edge.
	if !strings.Contains(status, " total=0.16/200.00/200.00ms ") {
		t.Errorf("status total should be 160 µs (its bucket's edge) at p50 and the starved 200 ms at p99 and max: %q", status)
	}
}

// TestAQuietWindowWritesNothing is the other half of clause 1's test: nothing recorded,
// nothing logged, and a window already drained does not repeat itself.
func TestAQuietWindowWritesNothing(t *testing.T) {
	d := newDaemon(4, io.Discard)
	if lines := d.latencyLines(time.Minute); len(lines) != 0 {
		t.Fatalf("an idle daemon logged:\n%s", strings.Join(lines, "\n"))
	}
	recordExchange(d, "finish", false, 0, 0, time.Millisecond, 0)
	if lines := d.latencyLines(time.Minute); len(lines) != 1 {
		t.Fatalf("got %d lines for one exchange", len(lines))
	}
	if lines := d.latencyLines(time.Minute); len(lines) != 0 {
		t.Fatalf("the next, quiet window logged:\n%s", strings.Join(lines, "\n"))
	}
}

// TestAContendedLockIsNamed: a wait on one of the daemon's locks comes out as a lock line
// naming it, which is what clause 3 needs to say which lock.
func TestAContendedLockIsNamed(t *testing.T) {
	d := newDaemon(4, io.Discard)
	d.machineMu.Lock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.refreshMachine()
	}()
	time.Sleep(20 * time.Millisecond)
	d.machineMu.Unlock()
	wg.Wait()

	lines := d.latencyLines(time.Minute)
	if len(lines) != 1 || !lockLineRe.MatchString(lines[0]) || !strings.HasPrefix(lines[0], "latency lock=machine contended=1 ") {
		t.Fatalf("want one lock=machine line, got:\n%s", strings.Join(lines, "\n"))
	}
}

// TestEveryExchangeIsTimed drives a real status request through handle and finds it in the
// book: the timing is wired into the reply path, not only into the helper.
func TestEveryExchangeIsTimed(t *testing.T) {
	d := newDaemon(4, io.Discard)
	d.busy.Store(true)
	server, client := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); d.handle(server) }()
	body, _ := json.Marshal(map[string]any{"v": protocolVersion, "op": "status"})
	client.SetDeadline(time.Now().Add(5 * time.Second))
	client.Write(append(body, '\n'))
	buf := make([]byte, 64<<10)
	if _, err := client.Read(buf); err != nil {
		t.Fatalf("no reply: %v", err)
	}
	client.Close()
	<-done

	lines := d.latencyLines(time.Minute)
	var found bool
	for _, l := range lines {
		if strings.HasPrefix(l, "latency op=status load=busy n=1 ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the status exchange was not timed; lines:\n%s", strings.Join(lines, "\n"))
	}
}

// TestLatencySummaryIsWrittenEachInterval runs the real writer goroutine at a short
// interval and checks the line reaches the daemon's diag with its prefix.
func TestLatencySummaryIsWrittenEachInterval(t *testing.T) {
	var mu sync.Mutex
	var got strings.Builder
	d := newDaemon(4, writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return got.Write(p)
	}))
	recordExchange(d, "confirm", false, 0, 0, time.Millisecond, 0)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.logLatency(ctx, 10*time.Millisecond) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		s := got.String()
		mu.Unlock()
		if strings.Contains(s, "governor daemon: latency op=confirm load=calm n=1 ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no summary line within 5s; diag got:\n%s", s)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}

// TestRecordDoesNotAllocate: record runs on every reply, the gate's included.
func TestRecordDoesNotAllocate(t *testing.T) {
	d := newDaemon(4, io.Discard)
	now := time.Now()
	if n := testing.AllocsPerRun(1000, func() {
		d.lat.record("acquire", false, now, now, now, now, now)
	}); n != 0 {
		t.Fatalf("record allocates %v times per call", n)
	}
}
