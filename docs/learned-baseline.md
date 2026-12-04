# Learning the run-queue baseline from real use (GOV-B73)

**Question.** `governor calibrate` places the run-queue cut `BuildHeadroom` (4.30) above the
ambient run queue it reads at one moment ([design.md §5.2a](design.md#52a-calibration-where-those-constants-come-from-on-a-machine-that-is-not-this-one)).
A machine calibrated while idle is cut once it is busy, and the fix was a manual re-run that
most people will never do. Would a baseline the daemon learns from its own 1 Hz samples be
better? If it would be worse or unstable, the story closes on that and calibrate stays manual.

**Answer: it holds, and it is much steadier than the calibrations it replaces.** Over 86 days
of real use on the reference host, a learned cut would have stayed between **4.60 and 4.79**.
The 22 calibrated cuts the daemon actually ran on in the same period ranged from **4.61 to
6.59**, depending on the minute each calibrate happened to run in.

## Method

`tools/baselinereplay` replays the recorded samples through the daemon's own learner
(`internal/calibrate.Baseline`), so the figures below come from the shipped code.
Its output is [data/learned-baseline/replay.txt](data/learned-baseline/replay.txt), and
[data/learned-baseline/hourly.csv](data/learned-baseline/hourly.csv) has the per-hour counts and
quartiles of eligible samples.

```
go run ./tools/baselinereplay -log ~/.claude/governor/daemon.log -hourly hourly.csv \
    ~/.claude/governor/samples.jsonl.gz ~/governor-b63-archive/*.gz ~/.claude/governor/samples.jsonl*
```

- **Input.** 2,013,568 one-second samples from 2026-09-08 to 2026-12-04, with a gap from
  2026-11-01 to 11-28 where the trace rotated away. The machine is an 8-core M1 Air (4
  performance, 4 efficiency) running several Claude Code sessions a day.
- **Eligibility** follows the daemon's rule (`calibrate.Eligible`). A sample does not count
  while a build lease is held or a request is parked, while the machine is waking from sleep,
  or for 180 s after any of these. In the trace, holds come from daemon.log's
  `budget release ... kind=build held=` lines and waits from its `park-granted` and
  `park-expired` lines; a sleep shows as a gap of more than 30 s between samples. daemon.log
  only reaches back to 2026-11-14, so earlier builds have no hold record and stay in the
  baseline. That makes September and October the harder test: the median has to survive
  builds that the daemon itself would have excluded. 92.3% of samples were eligible.
- **The target in clause 2** ("what `governor calibrate` run under real work would have
  written"): the median of the following week's eligible samples taken while a Claude Code
  session was open. Taking a week of them makes it a settled answer rather than one draw.

## Results

**A one-shot reading is noisy.** A calibrate run at a random eligible second reads an
ambient of 0.19 at the 5th percentile, 0.37 at the median and 1.08 at the 95th. That is a cut
anywhere from 4.49 to 5.38 from the same machine on the same kind of day. The calibrations
actually run between 2026-11-03 and 2026-12-01 read ambients from 0.31 to 2.29.

**Window length** (the median of the last N hours of eligible samples, recomputed every hour;
the distance is from the whole trace's median):

| window (hours of use) | 95th percentile distance |
|---|---|
| 1 | 0.47 |
| 12 | 0.19 |
| 24 | 0.16 |
| **72** | **0.07** |
| 168 | 0.03 |

72 h is the shortest window whose 95th percentile stays under a third of the tolerance
(0.25). A week of use would be steadier still, but for someone who closes the laptop at night
it is three or four weeks of calendar, too slow to follow a workload that changes.

**The window counts use, not wall clock, and the first version got that wrong.** With a
72-hour wall-clock window, the learner held less than a day of samples on 30 of the 56 days
replayed. A laptop takes no samples while it sleeps, so the learner would never arm for
someone who works normal hours.

**How much use a fresh install needs** (224 starts, one every 6 h; tolerance ±0.25 per core
around the following week's working median):

| after | within tolerance | worst |
|---|---|---|
| one-shot calibrate | 83.0% | — |
| 4 h of use | 98.7% | 0.66 |
| 8 h | 98.7% | 0.29 |
| **24 h** | **100%** | **0.23** |

The ±0.25 tolerance is under a third of the cut's own margin. The headroom puts the cut at the
midpoint of an interval 1.76 wide (above one build's 4.07 peak, at or under two builds'
5.83 median), so a baseline has to be 0.88 off before behaviour changes.

**Saturation.** The trace begins saturated. The median of its first hour of use is 30.41 per
core, and of its first four hours 7.10. Unbounded, a learner started there would put the cut
where nothing is ever cut. The cap of 1.0 per core holds it at 5.30. One runnable thread per
core is saturation by definition, so the cap is not a tuned number.
`TestASaturatedRunIsHeldAtTheCap` replays the recorded run A of
[data/thermal-throttle](data/thermal-throttle/README.md) until it fills the window. On real use
the 72 h median never exceeded 0.49, so the cap never bound.

**Writes.** Rewriting config.json at the cut's own rounding (0.01) would have meant 110 writes
over 86 days. With a 0.05 deadband it is 7.

## Decision

The daemon learns the ambient run queue. The rule:

- **Statistic and window:** the median of the last 72 h of eligible use.
- **Arming:** only after 24 h of eligible use.
- **Cap:** at most 1.0 per core.
- **Writes:** config.json is rewritten when the cut moves by 0.05 or more.

A calibration is replaced only once 24 h of use have been collected after it. Every constant
and the figure behind it is in `internal/calibrate/learn.go`. The spec is
[design.md §5.2a](design.md#52a-calibration-where-those-constants-come-from-on-a-machine-that-is-not-this-one).

**What this does not show.** All the data comes from one machine. Another machine runs the same
rule over its own samples and gets its own value, which is the point. What has not been
measured is whether 24 h is enough to arm on a host whose load swings harder from day to day.
`doctor`'s calibration check prints how far the learner has got, so a host where it never arms
is visible.
