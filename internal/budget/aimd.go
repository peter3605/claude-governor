package budget

import (
	"fmt"
	"math"
	"sort"
)

// The control loop (design.md section 5.2, GOV-15 clauses 2 and 3).
//
// Additive increase, multiplicative decrease — borrowed from TCP congestion control and the
// right shape for the same reason: reclaim headroom cautiously, give it back immediately.
// The mechanism is inherited wholesale from the design; what GOV-15 changed is the quantity
// it controls. B is build concurrency in slots, not a count of agents (section 5.2's own
// note, and internal/budget/weight.go for the unit).
//
// EVERY CONSTANT BELOW IS MEASURED, and the measurement is recorded at the constant rather
// than in a commit message. The trace is the one Phase 0 collected: 312,515 host samples at
// 1 Hz over 2026-09-08 to 2026-09-14, read back with the same reader `governor trace` writes.
// Two of the numbers came out differently from what the design assumed, and both are stated
// as findings rather than quietly applied.

// Reading is one tick of the signals the loop acts on.
//
// It is a local struct rather than signals.Sample on purpose. The loop reads four numbers and
// a bool; taking the whole sample would let a later change make the controller depend on a
// field nobody reasoned about, and would make the replay test construct a host reading in
// order to assert a budget.
type Reading struct {
	// CPU is host utilisation in [0,1], already smoothed. The loop does NOT smooth it
	// itself: signals.EWMA owns that, so the window is set in one place.
	CPU float64
	// RunQueue is loadavg1 over usable cores — contention that CPU% cannot see, because
	// CPU% saturates at 1.0 and a run queue does not.
	RunQueue float64
	// ThermalSevere is `serious` or `critical`, NOT `fair`. See Controller.Step.
	ThermalSevere bool
	// DemandWaiting is whether anything is actually asking for a slot. It gates the one-slot
	// climb while the machine is in use; see Step for why it no longer gates anything else.
	DemandWaiting bool
	// InUse is whether any lease is held. Together with DemandWaiting it tells an IDLE
	// governor — nothing running under it, nothing asking — from one whose budget is simply
	// not being asked for more (GOV-46).
	InUse bool
	// Woke is whether the machine slept since the previous tick (GOV-B48). A budget a signal
	// cut BEFORE the sleep is restored to the ceiling on this tick: the readings that cut it
	// describe a machine that no longer exists, and on wake the controller is in the state a
	// freshly started daemon is in, which start() answers with the ceiling.
	Woke bool
	// Stale is whether RunQueue is still the load average the kernel froze at sleep, and so
	// says nothing about the machine now. The loop neither cuts nor climbs on it; thermal is a
	// live reading and still floors. WakeFilter decides it, for at most a few ticks.
	Stale bool
	// SwapIn is how fast pages are coming back from swap, in bytes per second, already
	// smoothed — signals.EWMA owns the window, as it does for CPU. It is the memory half of
	// section 5.1, and the only half the loop reads; see SwapInMax for why free memory is not.
	SwapIn float64
	// SwapInKnown is whether SwapIn was read at all. False never cuts: an unreadable memory
	// signal fails open (GOV-B53 clause 5), the way thermal's `unknown` is nominal.
	SwapInKnown bool
	// PClockKnown, PClockActive and PClockFrac are the P-cluster clock (GOV-B61): whether it
	// was read, how busy the cluster was, and its clock over the top of this machine's DVFS
	// table. See ClockCutFrac. Unknown, or a cluster under ClockBusyActive, never cuts.
	PClockKnown  bool
	PClockActive float64
	PClockFrac   float64
}

// ClockCutFrac is the P-cluster clock, as a fraction of the DVFS table top, below which a
// sustained throttle cuts the budget (GOV-B61, design.md section 5.3).
//
// MEASURED, from GOV-B54 and GOV-B60's runs (docs/data/thermal-throttle/). Holding a
// 60-second median of the busy P-cluster clock under each candidate level:
//
//	2689 MHz (0.84)  saturating runs cut at 60-69 s   real build fan-out: 6 cuts
//	2500 MHz (0.78)  saturating runs cut at 60-90 s   real build fan-out: never
//	2390 MHz (0.75)  saturating runs cut at 69-115 s  real build fan-out: never
//
// 0.78 is the highest level that never cut during the build fan-out — the governor's ordinary
// load, which loses ~15% in bursts and recovers between them — and it still catches every
// saturating run within 90 s. It is a fraction of the TABLE top (3204 MHz on the M1) because
// that is what the machine reports: IOReport shows the requested state, so a cool, fully busy
// M1 reads 1.00 although the hardware caps it at 2988 (0.93). The level is under that cap,
// where the reading is exact.
const ClockCutFrac = 0.78

// ClockClearFrac is the level the median must regain before a clock cut stops holding the
// budget: GOV-B54's "90% of 2988" line, 2689 MHz on the M1. The gap to ClockCutFrac is the
// hysteresis that keeps a clock hovering at the cut level from flapping the budget.
const ClockClearFrac = 0.84

// ClockWindowTicks is the median window. 60 s is the "sustained" of GOV-B54's throttle
// verdict, long enough that a build's bursts (which recover between them) do not cut.
const ClockWindowTicks = 60

// ClockWakeGraceTicks is how many ticks after a wake the P-cluster clock is not acted on: each
// contributes 1.0 to the window, as an idle or unknown tick does (GOV-B85).
//
// A JUST-WOKEN M1 DIPS ITS CLOCK UNDER LOAD FOR UP TO A MINUTE, AND IT IS NOT A THROTTLE. Over
// GOV-B63's week (docs/data/thermal-throttle/week-B63/summary.txt) 72 of 214 wakes had a
// busy-slow tick in their first 120 s, and 5 had 31 or more — enough to move the 60-tick
// median on their own, whatever the wake's reset left in the window. Two cut, on 2026-12-04 at
// 12:27 and 13:12 EST: 3204 MHz for 3-5 s, then 828-956 MHz for about 40 s while 100% busy,
// then 3204 again under the same load. A chip out of a five-minute sleep is cool.
//
// 45 is bounded on both sides by that data. From the two traces in windows.tsv, 12:27's dip
// ends 38 s after the wake (no slow tick survives a grace of 40) and 13:12's leaves 13 of its 40
// slow ticks after 45 s, far short of the 31 a cut needs; the longest wake count in summary.txt
// is 41. And a throttle that is real from the wake onward still cuts by 45 + 31 = 76 s, inside
// the 90 s every measured saturating run is held to (ClockCutFrac). 60 would miss that bound.
// 12-02 15:49's 115 slow ticks are such a throttle, and the grace delays it, not hides it.
const ClockWakeGraceTicks = 45

// ClockBusyActive is how busy the P-cluster must be for its clock to count. An idle cluster
// clocks itself down to 600-1400 MHz by design; below this a tick contributes 1.0, so an idle
// machine can never read as a throttled one.
const ClockBusyActive = 0.95

// Setpoint is the host utilisation the loop aims to sit under.
//
// MEASURED, AND THE FINDING IS THAT IT BARELY MATTERS. The design said "tune setpoint against
// the Phase 0 traces, not by feel", which assumed the choice was sensitive. Over 312,515
// samples it is not, because host CPU on this machine is BIMODAL rather than continuous — p50
// 0.185, p90 0.425, then p95 0.728 and p99 1.000. The machine is either quiet or pegged, and
// almost nothing sits in between. The share of time above a candidate setpoint therefore
// hardly moves across the whole plausible range:
//
//	> 0.60   5.93% of samples
//	> 0.65   5.49%
//	> 0.70   5.15%
//	> 0.75   4.89%   <- kept
//	> 0.80   4.68%
//	> 0.85   4.46%
//
// 1.5 points of coverage across a 25-point range of setpoint. So the design's 0.75 is KEPT,
// and it is kept for a measured reason rather than retuned to a more precise-looking number
// that the data cannot support. Reporting a tuned value here — 0.71, say — would be inventing
// a precision the distribution does not have.
//
// THE LOOP NO LONGER READS THIS CONSTANT, AND GOV-32 IS WHY. Everything above is still true of
// the trace; what changed is that a utilisation setpoint turned out to be the wrong thing to
// control a BUILD budget with, and the evidence is three measurements deep.
//
// FIRST, IT DECIDED EVERYTHING UNDER THE LOAD THAT MATTERS. GOV-31 found that over the Phase 0
// trace ordinary use is above this setpoint on 4.27% of samples and above the run-queue
// threshold on more — but under a build fan-out it is exactly backwards: host CPU sits at p50
// 1.00 and is over Setpoint+SetpointBand on 72-99% of ticks, so this constant decided every
// cut and the run-queue threshold decided none of them. Five values of RunQueueMax from 1.2 to
// 6.0 produced no difference any experiment could detect, because none of them were consulted.
//
// SECOND, THE INCREASE BRANCH COULD NOT FIRE AT ALL. The climb required CPU below
// Setpoint-Headroom = 0.65. Counted rather than reasoned about (GOV-32 clause 1): 0% of an
// ungoverned ten-way fan-out's busy ticks, 4% of a governed arm's, and 0 of the replay trace's
// 471 ticks at CPU >= 0.99. B_max was unreachable whenever any real build was running.
//
// THIRD — AND THIS IS THE ONE THAT DECIDED IT — THE OPERATING POINT IT DROVE TO IS NOT A FULL
// MACHINE. At one build, where the old loop floored and stayed, this host measures host CPU
// 0.77 and run queue 1.22 per core. Saturation begins at two builds. So "the machine really is
// full and one at a time is right" is not a judgement call that could go either way; it is
// false on this host, which sat 23% idle with nine build requests waiting. Note where 0.77
// lands: between the climb at 0.65 and the cut at 0.80, which is to say the loop had CONVERGED
// ON ITS SETPOINT and was behaving exactly as an AIMD controller with a utilisation setpoint of
// 0.75 is specified to. The defect was never in the mechanism. It was that a utilisation
// setpoint of 0.75 asks for a machine three-quarters busy, and asking a build governor for that
// is asking it to leave a quarter of the machine unused while work is queued.
//
// WHY THE CONSTANT IS STILL HERE. tools/sweep reports `cpu_share_above_cut` against it, which
// is how a reader of a sweep result tells "CPU was pegged" from "CPU was quiet" at a glance,
// and the distribution above is the reason the loop can afford to ignore utilisation: a signal
// that is bimodal between 0.185 and 1.000 carries almost nothing in between to control on.
// Headroom, which only the removed climb condition read, was deleted rather than left to look
// live. docs/climb-condition.md is the whole argument; section 5 of it is the loop's new shape.
const Setpoint = 0.75

// SetpointBand is how far above Setpoint utilisation must go before it counts as pegged.
//
// Unchanged from the design at 0.05, and no longer a control input — see Setpoint. It survives
// as the width of the reporting threshold tools/sweep draws its CPU column against.
const SetpointBand = 0.05

// RunQueueMax is the run-queue-per-core above which the budget is halved.
//
// RAISED FROM 1.2 TO 2.0 BY GOV-31, and the sweep that raised it also found that this
// constant matters far less than section 5.2 assumed. docs/run-queue-sweep.md is the
// evidence; the short version is in three parts.
//
// FIRST, WHAT IT COSTS AND BUYS IN ORDINARY USE. Re-counted over the Phase 0 trace — 379,915
// host samples, p50 0.352, p90 0.813, p95 2.664, p99 24.584, max 49.620, materially the same
// distribution GOV-15 read off 312,515 of them — the share of ordinary samples a candidate
// threshold fires on is:
//
//	> 1.2   7.54%   <- was here
//	> 1.5   6.51%
//	> 2.0   5.62%   <- now here
//	> 2.5   5.13%
//	> 3.0   4.76%
//	> 6.0   3.75%
//
// against 4.27% for CPU over the setpoint. So 2.0 gives up 1.92 points of coverage, which is
// the same order as the 1.5 points that span the setpoint's ENTIRE plausible range and that
// GOV-15 judged too small to tune on. It keeps the run-queue test firing on more of the trace
// than the CPU test does, which is what makes it worth having at all.
//
// SECOND, WHY NOT ITS NEIGHBOURS. 1.5 clears one build's measured pressure by only 23%, and a
// developer machine with a slightly busier baseline re-creates the defect this story was filed
// for. From 2.5 upward the firing rate converges on the CPU test's own 4.27%, so the run-queue
// test stops carrying independent information in the one regime where it is currently doing
// the work; and 3.0 is above what THREE concurrent builds produce at p50 (2.55 measured), so
// three builds on an eight-core machine would never trip it.
//
// THIRD, AND MOST IMPORTANTLY, THIS CONSTANT IS NEARLY INERT UNDER BUILD LOAD — which is the
// regime the governor exists for, and the reason the sweep GOV-31 asked for came back empty.
// Five values from 1.2 to 6.0, measured twice under the same ten-way fan-out, produced no
// difference the experiment could detect: build CPU 205.2, 188.7, 194.2, 202.6 core-seconds
// against a run-to-run variance on a FIXED threshold of 30%. The cause is measured rather than
// argued. A fan-out pegs host CPU, so `CPU > Setpoint+SetpointBand` is true on 72-99% of ticks
// and decides the cut on its own, while the increase needs CPU below 0.65 and so cannot fire
// at all while a build runs. The run-queue test is shadowed on both sides.
//
// THE FIGURE THIS STORY WAS FILED ON WAS WRONG, and correcting it is why the change is small.
// GOV-15 reported one `go build -a` driving the run queue to ~2.9 per core on its own, making
// 1.2 "too tight by a factor of two to three". Measured on a settled machine it is 1.22 — over
// 1.2, but by 2%. The 2.9 was read off a ten-way fan-out arm. Worse, `loadavg1` is a
// one-minute decaying average and one build runs eight seconds, so most of that 1.22 is the
// machine's baseline rather than the build: the signal cannot see a short build at all. Any
// threshold here is a statement about SUSTAINED load, which is a property of the instrument
// and not something a different number fixes.
const RunQueueMax = 2.0

// RunQueueBand is how far BELOW RunQueueMax the run queue must fall before the budget climbs.
//
// IT IS THE DEAD BAND THAT MAKES THE LOOP SETTLE INSTEAD OF HUNTING, and it is the exact
// analogue of SetpointBand, which has done the same job for the CPU test since the design was
// written: without a gap between the level that cuts and the level that climbs, the operating
// point is a value the loop cuts at and then immediately climbs back to.
//
// WHY IT IS NEEDED NOW AND WAS NOT BEFORE. Until GOV-32 the climb was gated on CPU and the cut
// on CPU or the run queue, so the two tests were never the same test and no gap was required
// between them. GOV-32 moved the climb onto the run queue — the only signal that still carries
// information when the machine is full — and the moment both directions read one signal, the
// band stops being optional. docs/climb-condition.md section 5 has the arithmetic.
//
// THE VALUE IS CHOSEN AGAINST THE MEASURED CONCURRENCY CURVE, not picked for roundness. On
// this host the run queue produced by N concurrent builds is 1.22 at one, 1.53 at two and 2.55
// at three (docs/run-queue-sweep.md section 4). A band of 0.5 puts the climb threshold at 1.5,
// which sits just below two builds' 1.53 and well above one build's 1.22 — so the loop climbs
// off the floor and then holds at two, which is where the same curve puts this machine's
// throughput optimum. A narrower band of 0.25 would climb at 1.75, above two builds' 1.53, so
// the loop would climb to three, find 2.55 over the cut, and halve back to one: the hunt the
// band exists to prevent. A wider band of 1.0 would climb at 1.0, below even one build's 1.22,
// and the budget could never leave the floor at all — the previous defect in a new signal.
//
// THE GAP IS NARROW AND THE SIGNAL IS NOISY, which is stated here rather than discovered
// later. 1.53 and 1.5 differ by 2%, and loadavg1 is a one-minute decaying average, so the
// operating point is not a fixed point so much as a region the loop hunts within. The replay
// test bounds that hunting at 10% of ticks; what it does in practice is in the same document.
const RunQueueBand = 0.5

// SwapInMax is the smoothed swap-in rate, in bytes per second, above which the budget is
// halved for memory (GOV-B53, design.md section 5.3a).
//
// SWAP-IN, NOT FREE MEMORY. signals.Sample.MemoryPressure is 1 - available/total, and on this
// machine it never leaves the band 0.80-0.90: over 74,177 Phase 0 samples on 2026-11-22/23 its
// p10 is 0.80 and its p90 0.85, with Docker Desktop's 8 GiB VM resident throughout. A threshold
// on it would either never fire or never clear. The kernel's own verdict,
// kern.memorystatus_vm_pressure_level, is no better: it read 2 ("warn") on every one of the
// measured ticks, idle and loaded alike. Pages coming BACK from swap is the reading that
// separates a machine holding a lot of memory from one fighting over it right now, which is
// what signals.go has said since GOV-12.
//
// MEASURED ON BOTH SIDES, 2026-11-23, on the 30 s EWMA the loop reads (section 5.3a has the
// tables). Ordinary use — 35 minutes with Docker Desktop's VM up throughout, other sessions
// working, a full `go test ./...` inside it — peaked at 36.7 MB/s, p99 32.0. A controlled
// thrash, 6 GiB of incompressible memory swept for 150 s, ran 100-450 MB/s raw, p50 80.6 and
// p90 142 smoothed. Against those:
//
//	 40 MB/s   ordinary 0/1799 ticks   thrash: over at +11 s, 93% of it   (9% above ordinary)
//	 50 MB/s   ordinary 0/1799         thrash: +13 s, 92%
//	 64 MB/s   ordinary 0/1799         thrash: +16 s, 90%                  <- here
//	 75 MB/s   ordinary 0/1799         thrash: +17 s, 82%
//	100 MB/s   ordinary 0/1799         thrash: +34 s, 25%
//
// 64 is 1.74x the ordinary peak and still catches the thrash within one build's startup. Below
// 50 the margin over a busy afternoon is too thin to trust from one window; above 75 the cut
// arrives after most of the damage. ONE MACHINE, ONE AFTERNOON: a 16 GiB Air with 22 GiB already
// in swap. `governor calibrate` does not yet measure this, and nothing here claims the number
// is right for a 64 GiB workstation, whose ordinary swap-in is likely to be near zero — which
// errs toward never cutting there, the fail-open direction.
const SwapInMax = 64e6

// MemoryClearTicks is how many consecutive ticks the swap-in rate must stay at or under
// SwapInMax before a memory-cut budget may climb again.
//
// It is the memory analogue of NominalTicksBeforeIncrease and exists for the same reason: the
// signal is bursty, and a loop that climbs on the first quiet second after a burst re-admits
// the build that caused it straight into the next one. The measured bursts are in section
// 5.3a.
//
// 30 is one EWMA time constant. Inside the measured thrash the smoothed rate dipped under the
// cut on 10% of ticks, in runs shorter than that, so a hold of one time constant spans them and
// the loop does not climb into the middle of the thrash it just cut for.
const MemoryClearTicks = 30

// MemoryWakeGraceTicks is how many ticks after a wake the memory signal is not acted on.
//
// PAGES SWAP BACK IN AFTER SLEEP AS A MATTER OF COURSE: whatever was paged out while the
// machine was idle is touched again when someone comes back to it. That is a wake, not
// pressure, and GOV-B48 already established that a wake must not refuse builds on readings
// that describe the sleep. The grace is the smoothing window, so the EWMA has been fed only
// post-wake seconds by the time the loop reads it again — the daemon also restarts the EWMA at
// a wake, so nothing from before the sleep is in it.
//
// NOT MEASURED AGAINST A REAL WAKE, and said so: no session can sleep this machine on demand.
// vm.compressor.swapper.swapins_darkwake read 0 throughout, so DarkWakes are not where swap-in
// comes from here; a full wake is. If a wake's page-in outlasts 30 s at over 64 MB/s, that
// is a cut the daemon log will name as cause=memory within a minute of a `machine was away`
// line, which is how it would be found.
const MemoryWakeGraceTicks = 30

// NominalTicksBeforeIncrease is the hysteresis on the way back up from a thermal cut
// (design.md section 5.3): require clean ticks before the additive increase resumes, so the
// budget does not oscillate against the platform's own governor.
const NominalTicksBeforeIncrease = 3

// IdleTicksBeforeReset is how long the governor must be idle, with the signal that cut it
// recovered, before a cut budget returns to the ceiling without waiting for demand (GOV-46).
//
// THE NUMBER IS THE INSTRUMENT'S, NOT A TUNING. The signal that says "recovered" is loadavg1, a
// one-minute decaying average, and RunQueueMax's comment records that it cannot see a short
// build at all. Sixty one-second ticks is one full window of that average with nothing held
// and nothing waiting, so the reading the reset trusts is about the machine after the load,
// not the tail of the load itself. It also clears the gap between one build and the next in
// a session working through a task, which is seconds; a reset inside that gap would be the
// "unearned budget for the next fan-out" DemandWaiting exists to prevent.
//
// ANY FINITE VALUE FIXES THE DEFECT, and that is why it is not swept. The bug it closes was a
// budget stranded at 1 against a ceiling of 4 for the six weeks of 2026-09-23 to 10-31
// (docs/dogfooding.md); what this constant decides is only how soon after the machine goes
// quiet the budget is whole again, against a cost — a fan-out arriving at the ceiling and
// being cut fast — that a freshly started daemon already pays by design (Controller.start).
const IdleTicksBeforeReset = 60

// MaxSlots is the most build concurrency a host should ever allow, in slots.
//
// DERIVED FROM THE MACHINE, NOT A CONSTANT — the project rule that defaults come from the
// host and nothing tuned on one laptop ships as anyone else's default. One slot is one Medium
// build at 1.2 cores of expected peak, so the ceiling is however many of those fit in the
// cores this process may actually use.
//
// capacity is signals.Sample.CPUCapacity, which is the cgroup quota where one is set and the
// host's core count otherwise. That distinction matters here more than anywhere: a container
// limited to two cores on a 64-core host would otherwise be handed a ceiling of 53.
//
// The design's old expression was min(2 * performance_cores, 12), which counted AGENTS. It
// cannot be carried over: two per performance core was a statement about how many mostly-idle
// I/O-bound things fit beside each other, and a build is neither mostly idle nor I/O-bound.
// On this 8-core machine the two disagree by a factor of five in cores — 8 slots would be 9.6
// cores of expected peak on a machine that has 8.
func MaxSlots(capacity float64) int {
	n := int(math.Floor(capacity / SlotCores))
	if n < Floor {
		return Floor
	}
	return n
}

// Controller is the AIMD loop over build slots. It is not safe for concurrent use; the daemon
// steps it from its own sampling goroutine and reads the result under the daemon's lock.
type Controller struct {
	// Max is the ceiling, from MaxSlots. Zero means Floor, which is the honest answer for a
	// host whose capacity has not been read yet.
	Max int

	// RunQueueMax overrides the package constant of the same name. Zero means use the
	// constant, which is what every caller outside the sweep harness does.
	//
	// IT EXISTS SO THE THRESHOLD CAN BE SWEPT. GOV-31 had to measure four values of it under
	// the same load, which is impossible while it is a compile-time constant; tools/sweep
	// sets it through the daemon's GOVERNOR_RUNQUEUE_MAX environment variable.
	//
	// IT IS NOW ALSO WHAT `governor calibrate` WRITES THROUGH, and this comment used to say
	// the opposite. It read: "deliberately NOT part of internal/config — putting a knob there
	// asserts that the right value is host-dependent, which is a claim the sweep has to
	// earn." The claim is earned. GOV-31 could not earn it because its sweep found the
	// threshold nearly inert, and docs/climb-condition.md §7 records why: the CPU disjunct
	// decided every cut before the threshold was consulted, so five values from 1.2 to 6.0
	// were shadowed. GOV-32 removed the disjunct. GOV-25 then measured the thing that
	// actually varies between hosts — not what a build costs, but what the machine is already
	// doing before the governor sees it, which on a working developer laptop is ABOVE the
	// shipped cut on its own. docs/calibration.md is the evidence; internal/calibrate is the
	// derivation.
	//
	// The daemon resolves environment, then config, then this constant — the experiment
	// handle must still beat the calibrated value, or a sweep would silently measure
	// something other than the number it set.
	RunQueueMax float64

	// ClockCutFrac and ClockClearFrac override the package constants of the same names
	// (GOV-B63). Zero means use the constant. The daemon sets them from config.json's
	// clock_cut_frac and clock_clear_frac only after ValidClockThresholds accepts the pair,
	// so the controller never sees a clear level at or under its cut level.
	//
	// THEY EXIST BECAUSE 0.78 WAS CHOSEN FROM FOUR RUNS ON ONE M1 AIR (design.md 5.3), and a
	// machine whose ordinary work reads lower than that must be able to say so without a
	// rebuild — the run-queue cut already can.
	ClockCutFrac   float64
	ClockClearFrac float64

	b int
	// clean counts consecutive ticks with no severe thermal state, for the hysteresis.
	clean int
	// memClear counts consecutive ticks on which swap-in was at or under SwapInMax, or unknown.
	// It starts satisfied, so a daemon that has never seen pressure is not holding for it.
	memClear int
	// memGrace counts down the ticks after a wake on which memory is not read.
	memGrace int
	// swapIn is the smoothed swap-in rate of the most recent Step, for the daemon's log line.
	swapIn float64
	// started is false until the first Step, so that B begins at Max rather than at zero.
	started bool
	// seen is the ceiling the previous tick ran under, so a ceiling that RISES can be told
	// apart from a budget that is low because something cut it (GOV-46 case a).
	seen int
	// quiet counts consecutive ticks on which the governor was idle and the cutting signal
	// had recovered; at IdleTicksBeforeReset a cut budget returns to the ceiling.
	quiet int
	// cut names the signal holding the budget below its ceiling NOW, or is empty when nothing
	// is: the budget is at the ceiling, or the signal that cut it has recovered.
	//
	// GOV-34 ADDED IT SO A REFUSAL CAN SAY WHY. The budget on the wire has always been the
	// EFFECTIVE one — the daemon passes one `limit` to both the admission test and the
	// refusal — but a person reading "3/3 build slots" on a machine calibrated for six has
	// no way to tell a small machine from a cut one, and `governor status` could not tell
	// them either. The refusal text and doctor both quote this; neither derives it, because
	// a second copy of the branch conditions below is a second thing that can drift.
	//
	// IT IS CLEARED WHEN THE SIGNAL RECOVERS, NOT WHEN THE BUDGET REACHES THE CEILING, and
	// GOV-46 reversed the old rule. This comment used to argue that a budget climbing back
	// after a spike is still a budget the run queue cut. On 2026-11-01 that rule printed
	// `cut run queue (ceiling 4)` at cpu 0.42 on an idle machine, minutes after the run queue
	// had recovered, and sent its reader to debug a signal that was already fine. Cut() is
	// documented as what holds the budget down NOW, and the field now means that.
	//
	// "Recovered" is the loop's own climb condition, not merely "no longer cutting". Between
	// the climb level and the cut level the loop HOLDS, and there the run queue genuinely is
	// what keeps the budget where it is; the field keeps naming it. For thermal it is the end
	// of the hysteresis, which holds the floor on purpose and is thermal's doing until it ends.
	cut string
	// moved names what changed the budget on the most recent Step, or is empty when that
	// Step left it where it was. See Moved.
	moved string
	// woke is the budget a wake restored on the most recent Step, or zero when that Step
	// restored nothing. See Woke.
	woke int

	// clockWin is the last ClockWindowTicks contributions of the P-cluster clock, a ring
	// indexed by clockAt; clockFull says it has been initialised to 1.0, which is what lets a
	// fresh daemon need a majority of genuinely slow ticks before it can cut. clockHeld is set
	// by a clock cut and cleared when the median regains ClockClearFrac. clockMed is the most
	// recent median, for the log line.
	clockWin  [ClockWindowTicks]float64
	clockAt   int
	clockFull bool
	clockHeld bool
	clockMed  float64
	// clockGrace counts down the ticks after a wake on which the clock contributes 1.0
	// whatever it read. See ClockWakeGraceTicks.
	clockGrace int
}

// ClockMedian is the windowed P-cluster clock fraction the most recent Step judged, for the
// daemon's log line. 1.0 when nothing slow has been seen.
func (c *Controller) ClockMedian() float64 { return c.clockMed }

// clockContribution is one tick's entry in the window: the clock fraction when the cluster was
// read and busy, 1.0 otherwise. Unknown and idle are never slow, by construction, rather than
// by a branch someone could later forget.
func clockContribution(r Reading) float64 {
	if !r.PClockKnown || r.PClockActive < ClockBusyActive || r.PClockFrac <= 0 {
		return 1.0
	}
	return r.PClockFrac
}

func (c *Controller) resetClock() {
	for i := range c.clockWin {
		c.clockWin[i] = 1.0
	}
	c.clockAt, c.clockFull, c.clockHeld, c.clockMed = 0, true, false, 1.0
}

// observeClock pushes this tick and returns the window's median.
func (c *Controller) observeClock(r Reading) float64 {
	if !c.clockFull {
		c.resetClock()
	}
	if c.clockGrace > 0 {
		c.clockGrace--
		c.clockWin[c.clockAt] = 1.0
	} else {
		c.clockWin[c.clockAt] = clockContribution(r)
	}
	c.clockAt = (c.clockAt + 1) % ClockWindowTicks
	w := c.clockWin
	sort.Float64s(w[:])
	c.clockMed = (w[ClockWindowTicks/2-1] + w[ClockWindowTicks/2]) / 2
	return c.clockMed
}

// ClockCutAt and ClockClearAt are the clock levels this controller cuts under and clears at:
// the override when one is set, the compiled-in constant otherwise. The daemon's log line
// prints ClockCutAt, so it shows the level actually in force.
func (c *Controller) ClockCutAt() float64 {
	if c.ClockCutFrac > 0 {
		return c.ClockCutFrac
	}
	return ClockCutFrac
}

func (c *Controller) ClockClearAt() float64 {
	if c.ClockClearFrac > 0 {
		return c.ClockClearFrac
	}
	return ClockClearFrac
}

// ClockSlow is the clock cut's condition, exported for the same reason Cutting is: the
// branch the controller takes and anything that reports on it read one definition.
func (c *Controller) ClockSlow(median float64) bool { return median < c.ClockCutAt() }

// ValidClockThresholds says whether a cut and clear pair can drive the loop. Both must lie
// strictly inside (0,1) — they are fractions of the DVFS table top, so 0 never cuts and 1 or
// more always does — and clear must be above cut, or there is no hysteresis and a clock
// hovering at the level flaps the budget every tick.
func ValidClockThresholds(cut, clear float64) error {
	switch {
	case !(cut > 0 && cut < 1):
		return fmt.Errorf("clock cut %g is not inside (0,1)", cut)
	case !(clear > 0 && clear < 1):
		return fmt.Errorf("clock clear %g is not inside (0,1)", clear)
	case clear <= cut:
		return fmt.Errorf("clock clear %g is not above clock cut %g", clear, cut)
	}
	return nil
}

// The causes Moved reports. They are the vocabulary of the daemon's budget log (GOV-B29),
// where each one is the answer to "what did that": a line with no cause is a line nobody
// can check a week of "it felt tight" against.
const (
	MovedThermal  = "thermal"   // severe thermal state floored it
	MovedRunQueue = "run-queue" // the run queue crossed the cut level: multiplicative decrease
	MovedClimb    = "climb"     // recovered with demand waiting: one slot up
	MovedIdle     = "idle"      // recovered and idle long enough: back to the ceiling (GOV-46 b)
	MovedCeiling  = "ceiling"   // the ceiling moved and carried the budget with it
	MovedWake     = "wake"      // the machine slept; a pre-sleep cut does not survive it (GOV-B48)
	MovedMemory   = "memory"    // swap-in crossed SwapInMax: multiplicative decrease (GOV-B53)
	MovedClock    = "clock"     // the busy P-cluster ran under ClockCutFrac: multiplicative decrease (GOV-B61)
)

// Moved names what changed the budget on the last Step, or "" if it did not change.
//
// It reports the LAST thing that moved it on that tick. A tick can do two: the ceiling rises
// and lifts a budget that was at it, then the run queue cuts from the new height. The cut is
// what the reader needs, so it wins, which is the order Step applies them in anyway.
func (c *Controller) Moved() string { return c.moved }

// Woke reports the budget a wake restored on the most recent Step, and whether one did.
//
// A wake tick can move the budget twice: up to the ceiling, then down again if the same
// tick's reading cuts it, which is what happens on a platform where the run queue is not
// corrected (signals.LoadavgFrozenAcrossSleep). Moved names only the last cause, so a log
// built from Moved alone printed that tick as `cut 1->2 cause=run-queue`, a budget that went
// UP labelled as a cut. The daemon writes the restore and the cut as two lines from this.
func (c *Controller) Woke() (int, bool) { return c.woke, c.woke > 0 }

// CutAt and ClimbAt are the run-queue levels this controller cuts above and climbs at or
// below, for a log line that shows a reading against the threshold it was judged by.
func (c *Controller) CutAt() float64   { return c.runQueueMax() }
func (c *Controller) ClimbAt() float64 { return c.climbRunQueue() }

// SwapIn is the smoothed swap-in rate, in bytes per second, the most recent Step was given.
func (c *Controller) SwapIn() float64 { return c.swapIn }

// Cut names the signal currently holding the budget below its ceiling: "run queue",
// "thermal", "memory", "clock", or "" when nothing is.
func (c *Controller) Cut() string {
	if !c.started || c.b >= c.Max {
		return ""
	}
	return c.cut
}

// Budget is the current budget in slots.
func (c *Controller) Budget() int {
	if !c.started {
		return c.start()
	}
	return c.b
}

// start is the budget before any tick has landed.
//
// It begins at the CEILING rather than at the floor, and the direction is deliberate. AIMD
// climbs one slot per tick, so starting at the floor would leave a freshly started daemon
// throttling an idle machine for several seconds for no reason — and the daemon is started
// lazily by a gate, which means that is exactly the moment someone is trying to do something.
// Starting high and cutting fast is the same asymmetry the whole loop is built on: the
// multiplicative decrease reaches the floor in a few ticks if the machine really is busy.
func (c *Controller) start() int {
	if c.Max < Floor {
		return Floor
	}
	return c.Max
}

// runQueueMax is the threshold this controller cuts at: the field if it was set, the
// package constant otherwise.
func (c *Controller) runQueueMax() float64 {
	if c.RunQueueMax > 0 {
		return c.RunQueueMax
	}
	return RunQueueMax
}

// climbRunQueue is the level this controller climbs at, one band below the level it cuts at.
//
// IT IS DERIVED FROM runQueueMax RATHER THAN BEING A SECOND KNOB, so that sweeping the cut
// threshold moves the climb threshold with it and the dead band between them stays the same
// width. A sweep that moved one and not the other would be measuring two changes at once,
// which is how GOV-31's first pass produced an effect that belonged to the running order.
//
// It cannot go below the floor of the signal: a climb threshold at or under zero would never
// be satisfied and the budget could not leave Floor, which is the defect this story exists to
// remove, reintroduced by arithmetic.
func (c *Controller) climbRunQueue() float64 {
	at := c.runQueueMax() - RunQueueBand
	if at <= 0 {
		at = c.runQueueMax() / 2
	}
	return at
}

// Cutting and Climbing are the loop's two SIGNAL conditions, named and exported so that a
// measurement of how often each one fires evaluates the same expression the controller
// branches on.
//
// THEY EXIST BECAUSE GOV-32 NEEDED A NUMBER THAT COULD NOT BE READ OFF THE CODE. Its first
// clause asks what share of a build fan-out's ticks satisfy the increase condition, and the
// only honest way to answer is to run the loop's own test over measured readings. Re-typing
// `Setpoint - cpu > Headroom` into tools/sweep would measure a copy, and a copy is precisely
// what drifts: GOV-31's sweep reported `cpu_share_above_cut` from a re-typed cut condition
// evaluated against RAW host CPU, while the loop acts on a 5 s EWMA (section 5.1). Under a
// sustained fan-out both read 1.00 so that discrepancy changed no conclusion, but nobody
// could see it, because the two expressions lived in different files.
//
// NEITHER TAKES THE CONTROLLER'S STATE, and the omission is the point. The thermal hysteresis
// counter and DemandWaiting are facts about the loop's history and about the queue, not about
// the machine. Folding them in would answer "did the loop climb", where what both the sweep
// and section 5.2 need to know is "did the machine let it".
//
// CUT ON SATURATION, NOT ON UTILISATION. This condition used to read
// `r.CPU > Setpoint+SetpointBand || r.RunQueue > runQueueMax`, and GOV-32 removed the CPU
// disjunct. The reasoning is at Setpoint, where the constant it belonged to is; in one line,
// a machine at CPU 1.00 with a shallow run queue is a build machine WORKING, and a loop that
// reads that as trouble has no operating point above the floor while any build runs.
func Cutting(r Reading, runQueueMax float64) bool {
	return r.RunQueue > runQueueMax
}

// Climbing is the additive-increase condition on the signals alone. The caller adds
// DemandWaiting; see Cutting for why it is not folded in here.
//
// CLIMB ON THE SIGNAL THAT STILL MOVES WHEN THE MACHINE IS FULL. This used to read
// `Setpoint-r.CPU > Headroom && r.RunQueue <= runQueueMax`, whose CPU half requires
// utilisation below Setpoint-Headroom = 0.65 and is therefore unsatisfiable under any load
// this governor exists for. Measured: 0 of the trace's 471 saturated ticks and 0 of a
// ten-way fan-out's busy ticks (docs/climb-condition.md). climbAt is RunQueueMax-RunQueueBand,
// so the level that climbs sits strictly below the level that cuts and the loop has somewhere
// to stand between them.
func Climbing(r Reading, climbAt float64) bool {
	return r.RunQueue <= climbAt
}

// MemoryPressed is the memory cut condition on the signals alone, exported for the same
// reason Cutting is: a measurement of how often it fires must evaluate the expression the
// controller branches on, not a re-typed copy of it.
//
// An unknown reading is never pressure. That is the whole of clause 5 of GOV-B53 and it is
// here, in the one expression, rather than at each caller.
func MemoryPressed(r Reading) bool {
	return r.SwapInKnown && r.SwapIn > SwapInMax
}

// Step advances the loop by one tick and returns the new budget.
//
// The order of the branches is the policy and must not be rearranged: a severe thermal state
// floors the budget whatever else is true, a cut beats a climb, and a climb happens only when
// something is actually waiting for the room.
//
// THERE ARE FOUR OUTCOMES, NOT THREE, AND THE FOURTH IS THE ONE GOV-32 ADDED. Falling through
// every case is a HOLD, and it is where the loop is supposed to spend its time under build
// load: the run queue is above the climb threshold and at or below the cut threshold, meaning
// the machine is busy and coping. Before GOV-32 that state did not exist for a saturated
// machine — utilisation over the setpoint cut on its own, so "busy" and "in trouble" were the
// same reading and the budget had nowhere to stand between the floor and a cut. RunQueueBand
// is the width of that resting place.
//
// A BUDGET BELOW ITS CEILING WITH NOTHING CUTTING IT IS RECONCILED, NOT STRANDED (GOV-46). Two
// events put it there and they get two mechanisms, because they are not the same event:
//
//   - THE CEILING ROSE. A budget that was AT the old ceiling was held there by the ceiling and
//     by nothing else, so it moves up with the ceiling on the same tick. This is not
//     demand-gated: no signal cut it and no load earned the old value, so there is nothing to
//     re-earn, and a daemon restarted under the new config would begin at the new ceiling
//     anyway (start). A budget that a signal had cut is left alone — the ceiling moving says
//     nothing about the load that cut it.
//   - THE CUT RECOVERED AND THE GOVERNOR WENT IDLE. With nothing held, nothing waiting, and the
//     run queue at or below the climb level for IdleTicksBeforeReset ticks, the budget returns
//     to the ceiling. This is not demand-gated either, and the reason is the feedback trap it
//     closes: a low budget admits fewer builds, fewer builds queue, and the queue was the only
//     thing that could raise the budget. An idle governor is in the state a fresh daemon is in,
//     and start() already answers that state — begin at the ceiling, cut fast.
//
// WHAT STAYS DEMAND-GATED, AND WHY. The one-slot climb while leases are held. There, a budget
// below the ceiling that nobody is asking to exceed is not stranded — it is unused — and
// raising it would hand the next arrival room the loop never saw the machine cope with. That
// is the "unearned budget" DemandWaiting has always guarded against, in the case it was
// written for. Invariant 4 is untouched: nothing here lowers the budget, and both new paths
// only ever move it up to the ceiling.
func (c *Controller) Step(r Reading) int {
	max := c.Max
	if max < Floor {
		max = Floor
	}
	if !c.started {
		c.b = c.start()
		c.started = true
		c.seen = max
		c.memClear = MemoryClearTicks
	}
	// moved is computed by comparing b before and after each branch, rather than by setting
	// it inside the branches, so that a branch which runs but leaves b where it was (a halve
	// at the floor, a climb at the ceiling) is not reported as a change.
	c.moved = ""
	c.woke = 0
	from := c.b
	mark := func(cause string) {
		if c.b != from {
			c.moved = cause
			from = c.b
		}
	}
	if max > c.seen && c.b >= c.seen {
		// Case (a). Before the switch, so a machine that is busy on this very tick still cuts
		// from the new ceiling — the same "begin high, cut fast" shape as start().
		c.b = max
		mark(MovedCeiling)
	}
	c.seen = max

	if r.Woke && c.b < max {
		// GOV-B48. Before the switch, for the same reason as case (a): if the machine is
		// genuinely busy at wake, this tick or the next fresh one cuts from the ceiling.
		//
		// It fires only when something holds the budget below the ceiling, so a DarkWake —
		// which runs the daemon for some seconds every few minutes all night — finds the
		// budget at the ceiling and does nothing, unless the previous DarkWake's own load cut
		// it and the machine slept on that cut. Clearing that is the point, not a side effect.
		c.b = max
		c.cut = ""
		c.clean = NominalTicksBeforeIncrease
		c.memClear = MemoryClearTicks
		c.quiet = 0
		mark(MovedWake)
		c.woke = c.b
	}

	if r.Woke {
		// Whether or not anything was restored: the swap-in that follows a wake is the wake.
		c.memGrace = MemoryWakeGraceTicks
		// And the clock window describes the machine before it slept. A pre-sleep cut does
		// not survive the sleep (GOV-B48), so neither does the evidence for one.
		c.resetClock()
		// Resetting is not enough on its own (GOV-B85): 31 slow ticks move a 60-tick median
		// whatever filled it before, and the clock dips for up to a minute after a wake.
		c.clockGrace = ClockWakeGraceTicks
	}
	clockSlow := c.ClockSlow(c.observeClock(r))
	if clockSlow {
		c.clockHeld = true
	} else if c.clockMed >= c.ClockClearAt() {
		c.clockHeld = false
	}
	c.swapIn = r.SwapIn
	pressed := false
	if c.memGrace > 0 {
		c.memGrace--
	} else {
		pressed = MemoryPressed(r)
	}
	if pressed {
		c.memClear = 0
	} else if c.memClear < MemoryClearTicks {
		c.memClear++
	}
	memHeld := !pressed && c.memClear < MemoryClearTicks

	climbing := !r.Stale && Climbing(r, c.climbRunQueue())
	idle := climbing && !r.DemandWaiting && !r.InUse && !r.ThermalSevere && !pressed && !memHeld && !c.clockHeld
	if idle {
		c.quiet++
	} else {
		c.quiet = 0
	}

	switch {
	case r.ThermalSevere:
		// THERMAL IS A BACKSTOP AND IT IS NOT LOAD-BEARING ON THIS CLASS OF MACHINE, which
		// GOV-15 clause 3 required be decided explicitly rather than inherited.
		//
		// The evidence: over 312,515 samples thermal read `nominal` 97.15% of the time and
		// `fair` 2.85%, and `serious` or `critical` NEVER — not once in 101 hours including
		// the busiest seconds on the machine. GOV-13 separately ran ten minutes of saturating
		// 8-core load on this chassis with loadavg peaking at 66 and thermalState never left
		// `nominal`, corroborated by an independent Swift read, the raw notify key, and
		// `pmset -g therm` showing no warning level.
		//
		// THE ONE CHANGE FROM THE DESIGN: the cut fires at `serious` and above, NOT at
		// `fair`. signals.Thermal.Elevated() is true for `fair` and flooring the budget on it
		// would throttle this machine to one slot for 2.85% of its life — nearly three hours
		// in the measured window — on a reading that came with no corroborating evidence of
		// throttling at all. That is a real throughput cost for no measured benefit, and it
		// would fire hardest during long builds, which is when it is most expensive.
		//
		// So the trigger is kept but narrowed to the states that have never yet been
		// observed. It is honest to say that this branch is, on this hardware, dead code
		// carried for a different chassis — a fanless Air is not a Mac Pro under sustained
		// load, and a governor that removed the check would have nothing to say on hardware
		// that does throttle.
		c.b = Floor
		c.clean = 0
		c.cut = "thermal"
		mark(MovedThermal)
	case r.Stale:
		// The run queue is the kernel's frozen pre-sleep average (GOV-B48). It cannot justify
		// a cut or a climb, so the loop holds until WakeFilter has a fresh reading, which is
		// one kernel update — five seconds at most.
	case Cutting(r, c.runQueueMax()):
		// MULTIPLICATIVE DECREASE, on the run queue alone. It halves rather than stepping
		// down because the cost of being over is bounded by how fast you can get back, and
		// the climb is one slot per second.
		c.clean++
		c.b = c.b / 2
		if c.b < Floor {
			c.b = Floor
		}
		c.cut = "run queue"
		mark(MovedRunQueue)
	case clockSlow:
		// MULTIPLICATIVE DECREASE ON THE CLOCK (GOV-B61): the P-cluster has run under
		// ClockCutFrac for most of a minute while busy. CPU and the run queue cannot see this
		// — a throttled core is still a busy core — so it is its own cause. After the run
		// queue, so a tick both would cut halves once and names the setpoint, as memory does.
		c.b = c.b / 2
		if c.b < Floor {
			c.b = Floor
		}
		c.cut = "clock"
		mark(MovedClock)
	case pressed:
		// MULTIPLICATIVE DECREASE ON MEMORY, the same halving as the run queue's and for the
		// same reason. It sits after the run-queue case so that a tick both signals would cut
		// halves once and names the run queue, which is the setpoint; and after Stale, because
		// a stale tick is a wake tick and the swap-in that follows a wake is not pressure.
		c.b = c.b / 2
		if c.b < Floor {
			c.b = Floor
		}
		c.cut = "memory"
		mark(MovedMemory)
	case c.clean < NominalTicksBeforeIncrease:
		// Coming back from a thermal cut. Hold at the floor until the machine has been clean
		// for three consecutive ticks, so the budget does not oscillate against the
		// platform's own governor (design.md section 5.3).
		c.clean++
	case memHeld:
		// Coming back from a memory cut: hold until swap-in has been quiet for
		// MemoryClearTicks. Memory is still what keeps the budget here, so the cut stays named.
	case c.clockHeld:
		// Coming back from a clock cut: hold until the median regains ClockClearFrac. The
		// clock is what keeps the budget here.
		c.cut = "clock"
	case climbing && r.DemandWaiting:
		// DemandWaiting gates the increase while the machine is in use: do not climb when
		// nobody is asking, or the next arrival gets room the loop never saw the machine cope
		// with. The signal has recovered, so it is no longer what holds the budget down.
		c.cut = ""
		if c.b < max {
			c.b++
		}
		mark(MovedClimb)
	case climbing:
		// Recovered, and nobody is asking for more. Nothing holds the budget down; it is
		// unused, or — once the governor has been idle long enough — reset (case b).
		c.cut = ""
		if idle && c.quiet >= IdleTicksBeforeReset {
			c.b = max
		}
		if c.b < from {
			// The reset goes TO the ceiling, so it only lowers the budget when the ceiling
			// came down under it. That is the ceiling's doing, and the log says so.
			mark(MovedCeiling)
		} else {
			mark(MovedIdle)
		}
	default:
		// The hold band: busy and coping. If memory cut the budget and has since cleared, it is
		// the run queue that holds it here now, and the name follows what holds it (GOV-46).
		if c.cut == "memory" || c.cut == "clock" {
			c.cut = "run queue"
		}
	}

	if c.b > max {
		// The ceiling can move under the loop — `governor calibrate` rewrites it, and a
		// cgroup quota can change — so it is enforced on every tick rather than only on the
		// increase.
		c.b = max
		mark(MovedCeiling)
	}
	if c.b >= max {
		// Back at the ceiling: nothing is holding the budget down any more, so there is no
		// cut to name. Cut() tests the same thing, and this keeps the field from outliving
		// the condition it describes if the ceiling itself moves down to meet the budget.
		c.cut = ""
	}
	return c.b
}
