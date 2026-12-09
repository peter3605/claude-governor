package lease

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// GOV-B82: the reaper asks Liveness with the table's lock released.
//
// GOV-B67 measured the cost of asking under the lock: a worst-window p99 wait of 4.8 s on
// lock=lease and an acquire of 114 ms on daemon time alone, because Liveness is a process
// lookup (and Working a glob and a file read) and a descheduled reaper held t.mu throughout.

// funcLiveness is a TEST-ONLY Liveness whose answers are functions. It is not a second
// implementation of the seam (CLAUDE.md, "Seams are one interface with one implementation"):
// nothing outside this package's tests can construct it.
type funcLiveness struct {
	alive   func(Lease) bool
	working func(Lease) bool
}

func (f funcLiveness) Alive(l Lease) bool {
	if f.alive == nil {
		return true
	}
	return f.alive(l)
}

func (f funcLiveness) Working(l Lease) bool {
	if f.working == nil {
		return false
	}
	return f.working(l)
}

// An Acquire does not wait behind a Liveness call. The stub blocks 500 ms in Alive; Acquire
// on the same table must return in under 10 ms while Reap sits in it. Before GOV-B82 this
// Acquire waited the whole 500 ms.
func TestAcquireDoesNotWaitBehindReapLiveness(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	live := funcLiveness{alive: func(Lease) bool {
		once.Do(func() { close(entered) })
		time.Sleep(500 * time.Millisecond)
		return true
	}}
	tbl := NewTable(Options{Liveness: live})
	tbl.StartSession(Session{ID: "s1", PID: 4242})

	done := make(chan struct{})
	go func() {
		defer close(done)
		tbl.Reap()
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Reap never asked Liveness about the registered session")
	}

	start := time.Now()
	if _, ok := tbl.Acquire(Request{Session: "s2"}, 8); !ok {
		t.Fatal("acquire refused on an empty table")
	}
	if took := time.Since(start); took >= 10*time.Millisecond {
		t.Fatalf("Acquire took %v while Reap was in Liveness, want < 10ms: the reaper is "+
			"asking Liveness with the lease lock held", took)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Reap did not return")
	}
}

// reapWindow builds a table whose reaper, the first time it asks Liveness about the session
// "probe", runs window — that is, between Reap's snapshot and its re-lock. window calls the
// table's own methods, which would deadlock if Reap held the lock while asking.
func reapWindow(c *clock, alive func(Lease) bool, working func(Lease) bool, window func(*Table)) *Table {
	var tbl *Table
	var fired atomic.Bool
	live := funcLiveness{
		alive: func(l Lease) bool {
			if l.Session == "probe" && fired.CompareAndSwap(false, true) {
				window(tbl)
			}
			if alive != nil {
				return alive(l)
			}
			return true
		},
		working: working,
	}
	tbl = NewTable(Options{
		TentativeTTL: 30 * time.Second,
		ConfirmedTTL: time.Minute,
		Now:          c.now,
		Liveness:     live,
	})
	tbl.StartSession(Session{ID: "probe", PID: 1})
	return tbl
}

// weightConsistent checks that the running weight equals the sum of what the table holds:
// the property one-drop-path and one-lock-hold exist to protect.
func weightConsistent(t *testing.T, tbl *Table) {
	t.Helper()
	var sum float64
	for _, l := range tbl.Leases() {
		sum += l.Weight
	}
	if got := tbl.Slots(); math.Abs(got-sum) > 1e-9 {
		t.Fatalf("running weight %v, leases hold %v", got, sum)
	}
}

// A tentative lease past its TTL that is CONFIRMED in the window is not dropped: the
// snapshot said "expired tentative", and the lease is no longer that.
func TestReapKeepsALeaseConfirmedInTheWindow(t *testing.T) {
	c := newClock()
	var id string
	tbl := reapWindow(c, nil, nil, func(tbl *Table) {
		if _, ok := tbl.Confirm("s1", id, "ag_1", 77, time.Time{}); !ok {
			t.Error("confirm in the window was refused")
		}
	})
	l, _ := tbl.Acquire(Request{Session: "s1"}, 8)
	id = l.ID
	c.advance(31 * time.Second)

	if got := tbl.Reap(); len(got) != 0 {
		t.Fatalf("reaped %+v; the lease was confirmed after the snapshot", got)
	}
	ls := tbl.Leases()
	if len(ls) != 1 || ls[0].State != Confirmed {
		t.Fatalf("leases %+v, want the one confirmed lease", ls)
	}
	weightConsistent(t, tbl)
}

// A confirmed lease whose owner is dead, RELEASED in the window, is not dropped twice, and a
// lease acquired in its place in the same window is not touched.
func TestReapKeepsALeaseReleasedAndReplacedInTheWindow(t *testing.T) {
	c := newClock()
	var fresh Lease
	tbl := reapWindow(c,
		func(l Lease) bool { return l.Session == "probe" }, // every owner dead but the probe
		nil,
		func(tbl *Table) {
			if _, ok := tbl.Release("s1", "ag_1"); !ok {
				t.Error("release in the window found nothing")
			}
			fresh, _ = tbl.Acquire(Request{Session: "s1"}, 8)
		})
	l, _ := tbl.Acquire(Request{Session: "s1"}, 8)
	tbl.Confirm("s1", l.ID, "ag_1", 77, time.Time{})

	if got := tbl.Reap(); len(got) != 0 {
		t.Fatalf("reaped %+v; the owner-dead lease was already released by the window", got)
	}
	ls := tbl.Leases()
	if len(ls) != 1 || ls[0].ID != fresh.ID {
		t.Fatalf("leases %+v, want only the one acquired in the window (%s)", ls, fresh.ID)
	}
	weightConsistent(t, tbl)
}

// A confirmed Agent lease past its TTL that another pass RENEWED in the window is not
// dropped by the pass that decided, on its stale copy, to expire it.
func TestReapKeepsALeaseRenewedInTheWindow(t *testing.T) {
	c := newClock()
	var renewing atomic.Bool
	tbl := reapWindow(c, nil,
		func(Lease) bool { return renewing.Load() },
		func(tbl *Table) {
			renewing.Store(true)
			defer renewing.Store(false)
			tbl.Reap()
		})
	l, _ := tbl.Acquire(Request{Session: "s1"}, 8)
	tbl.Confirm("s1", l.ID, "ag_1", 77, time.Time{})
	c.advance(2 * time.Minute)

	if got := tbl.Reap(); len(got) != 0 {
		t.Fatalf("reaped %+v; the lease was renewed after the snapshot", got)
	}
	ls := tbl.Leases()
	if len(ls) != 1 || ls[0].RenewedAt.IsZero() {
		t.Fatalf("leases %+v, want the one renewed lease", ls)
	}
	weightConsistent(t, tbl)
}

// A session found dead that RE-REGISTERS in the window is not forgotten, and its lease is
// not dropped as session-dead.
func TestReapKeepsASessionThatReRegistersInTheWindow(t *testing.T) {
	c := newClock()
	tbl := reapWindow(c,
		func(l Lease) bool { return l.Session != "s1" }, // s1's process looked dead
		nil,
		func(tbl *Table) {
			tbl.StartSession(Session{ID: "s1", PID: 500})
		})
	tbl.StartSession(Session{ID: "s1", PID: 500})
	tbl.Acquire(Request{Session: "s1"}, 8)

	if got := tbl.Reap(); len(got) != 0 {
		t.Fatalf("reaped %+v; s1 re-registered after the snapshot", got)
	}
	tbl.mu.Lock()
	_, ok := tbl.sessions["s1"]
	tbl.mu.Unlock()
	if !ok {
		t.Fatal("s1 was forgotten although it re-registered after the snapshot")
	}
	if n := tbl.InUse(); n != 1 {
		t.Fatalf("in use %d, want 1", n)
	}
	weightConsistent(t, tbl)
}

// The same dead session, NOT re-registered, is still collected: moving the check out of the
// lock must not change what counts as dead.
func TestReapStillCollectsADeadSession(t *testing.T) {
	c := newClock()
	tbl := reapWindow(c, func(l Lease) bool { return l.Session != "s1" }, nil, func(*Table) {})
	tbl.StartSession(Session{ID: "s1", PID: 500})
	tbl.Acquire(Request{Session: "s1"}, 8)

	got := tbl.Reap()
	if len(got) != 1 || got[0].Why != "session-dead" {
		t.Fatalf("reaped %+v, want one session-dead", got)
	}
	tbl.mu.Lock()
	_, ok := tbl.sessions["s1"]
	tbl.mu.Unlock()
	if ok {
		t.Fatal("dead session s1 is still registered")
	}
	weightConsistent(t, tbl)
}

// Concurrent traffic against a reaper that asks Liveness unlocked, for -race to inspect, and
// for the running weight to come out equal to what is held.
func TestReapUnderConcurrentTraffic(t *testing.T) {
	c := newClock()
	var flip atomic.Int64
	live := funcLiveness{
		alive:   func(Lease) bool { return flip.Add(1)%3 != 0 },
		working: func(Lease) bool { return flip.Add(1)%2 == 0 },
	}
	tbl := NewTable(Options{TentativeTTL: time.Second, ConfirmedTTL: time.Second, Now: c.now, Liveness: live})

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				tbl.Reap()
				c.advance(300 * time.Millisecond)
			}
		}
	}()
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			sess := string(rune('a' + w))
			for i := 0; i < 300; i++ {
				tbl.StartSession(Session{ID: sess, PID: 1000 + w})
				l, ok := tbl.Acquire(Request{Session: sess}, 64)
				if !ok {
					continue
				}
				agent := sess + "-" + string(rune('0'+i%10))
				tbl.Confirm(sess, l.ID, agent, 1000+w, time.Time{})
				if i%3 == 0 {
					tbl.Release(sess, agent)
				}
			}
		}(w)
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	tbl.Reap()
	weightConsistent(t, tbl)
}
