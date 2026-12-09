package main

import (
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/signals"
)

// GOV-B83: status reads a cached snapshot of this machine and never refreshes it on the
// request path.

// blockingRegistry is a registry reader that takes as long as release says, and counts how
// many reads were started.
type blockingRegistry struct {
	mu      sync.Mutex
	live    []signals.LiveSession
	started atomic.Int64
	gate    chan struct{} // nil: answer at once. Otherwise each read waits for a receive.
}

func (r *blockingRegistry) read() ([]signals.LiveSession, error) {
	r.started.Add(1)
	r.mu.Lock()
	gate := r.gate
	live := append([]signals.LiveSession(nil), r.live...)
	r.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return live, nil
}

func (r *blockingRegistry) set(live ...signals.LiveSession) {
	r.mu.Lock()
	r.live = live
	r.mu.Unlock()
}

// Clause 2: a registry read that blocks for 500 ms does not hold up status, and two status
// requests arriving while it blocks start only one refresh.
func TestStatusDoesNotWaitForASlowRegistry(t *testing.T) {
	reg := &blockingRegistry{}
	d := newDaemon(4, io.Discard)
	d.liveSessions = reg.read
	d.refreshMachine() // the read runDaemon makes before serving, answered at once
	if n := reg.started.Load(); n != 1 {
		t.Fatalf("priming started %d reads, want 1", n)
	}

	d.machineTTLOverride = 10 * time.Millisecond
	time.Sleep(20 * time.Millisecond) // the snapshot is now stale

	gate := make(chan struct{})
	reg.mu.Lock()
	reg.gate = gate
	reg.mu.Unlock()
	release := time.AfterFunc(500*time.Millisecond, func() { close(gate) })
	defer func() {
		if release.Stop() {
			close(gate) // finished before the timer: let the parked refresh go
		}
	}()

	for i := 0; i < 2; i++ {
		began := time.Now()
		got := d.status(request{V: protocolVersion, Op: "status"})
		if took := time.Since(began); took >= 5*time.Millisecond {
			t.Fatalf("status reply %d took %v with the registry blocked; want under 5ms", i+1, took)
		}
		if !got.SessionsKnown {
			t.Fatalf("status reply %d lost the stale snapshot: SessionsKnown = false", i+1)
		}
	}
	// The first stale reply started a refresh, which is blocked; the second must not have
	// started another. Give a wrongly-started second goroutine time to reach the reader.
	time.Sleep(50 * time.Millisecond)
	if n := reg.started.Load(); n != 2 {
		t.Fatalf("%d registry reads started, want 2 (priming plus one refresh)", n)
	}
}

// Clause 3: a session that appears in the registry is visible to status within
// 2 x machineTTL of the next status request.
func TestANewSessionReachesStatusWithinTwoTTLs(t *testing.T) {
	const ttl = 50 * time.Millisecond
	reg := &blockingRegistry{}
	d := newDaemon(4, io.Discard)
	d.liveSessions = reg.read
	d.machineTTLOverride = ttl
	d.refreshMachine()

	newcomer := signals.LiveSession{ID: "b83-new-session", PID: 4242, Kind: "interactive"}
	reg.set(newcomer)

	// A status line polls; keep asking, as one would, and time from the first request.
	first := time.Now()
	for {
		got := d.status(request{V: protocolVersion, Op: "status"})
		for _, s := range got.Sessions {
			if s.Session == newcomer.ID && s.Live {
				if took := time.Since(first); took > 2*ttl {
					t.Fatalf("new session visible after %v, want within %v", took, 2*ttl)
				}
				return
			}
		}
		if time.Since(first) > 2*ttl {
			t.Fatalf("new session still not visible %v after the first status request", time.Since(first))
		}
		time.Sleep(ttl / 10)
	}
}

// Clause 4: an idle daemon does not refresh on its own. With no status request for many
// TTLs — a minute at the shipped one — no refresh runs.
func TestAnIdleDaemonDoesNotRefresh(t *testing.T) {
	const ttl = 5 * time.Millisecond
	reg := &blockingRegistry{}
	d := newDaemon(4, io.Discard)
	d.liveSessions = reg.read
	d.machineTTLOverride = ttl
	d.refreshMachine()
	d.status(request{V: protocolVersion, Op: "status"}) // fresh: starts nothing

	before := d.machineRefreshes.Load()
	time.Sleep(60 * ttl) // sixty TTLs with nobody asking: the minute of the story
	if after := d.machineRefreshes.Load(); after != before {
		t.Fatalf("an idle daemon refreshed %d times on its own", after-before)
	}
	if n := reg.started.Load(); n != 1 {
		t.Fatalf("%d registry reads, want only the priming one", n)
	}

	// And the next request is what wakes it.
	d.status(request{V: protocolVersion, Op: "status"})
	deadline := time.Now().Add(time.Second)
	for d.machineRefreshes.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("a stale status request never started a refresh")
		}
		time.Sleep(time.Millisecond)
	}
}

// Before the first refresh lands, status says unknown rather than empty, and does not read
// the registry itself to find out.
func TestStatusBeforeTheFirstReadIsUnknown(t *testing.T) {
	reg := &blockingRegistry{gate: make(chan struct{})}
	defer close(reg.gate)
	d := newDaemon(4, io.Discard)
	d.liveSessions = reg.read

	began := time.Now()
	got := d.status(request{V: protocolVersion, Op: "status"})
	if took := time.Since(began); took >= 5*time.Millisecond {
		t.Fatalf("cold status took %v", took)
	}
	if got.SessionsKnown {
		t.Fatal("SessionsKnown = true before this machine was ever read")
	}
}
