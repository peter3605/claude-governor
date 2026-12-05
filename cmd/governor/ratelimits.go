package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/peter3605/claude-governor/internal/transport"
)

// The usage-window export (GOV-B57).
//
// Claude Code hands the status line the account's rate-limit windows (the 5-hour and weekly
// usage percentages) and hands them to nothing else: no hook payload carries them. On a
// machine where the governor owns the statusLine slot, the governor is therefore the only
// process that ever sees them, and it writes them down for whoever else wants them. headroom
// is the reader this was built for, but nothing here knows that: the file is a contract, and
// headroom's docs/design.md §5.1 is its source of truth. Change the format there first.
//
// The governor does not render these figures. It reads the file back only to merge with it
// (GOV-B80, mergeRateLimits): every open session writes here, and an idle one keeps re-sending
// the value it last received, so a plain overwrite would let a stale value replace a fresh one.

// rateLimitsFile is the export, in the state directory beside the socket. It is listed in
// design.md section 13.3, with its staging pattern in stateGlobs.
const rateLimitsFile = "rate_limits.json"

// rateLimitsVersion is the format version headroom checks before trusting the file.
const rateLimitsVersion = 1

// rateLimitsFresh is how long an unchanged export is left alone (headroom §5.1's write rule).
//
// Install sets refreshInterval: 2, so every open session runs the status line every two
// seconds whether anything changed or not. Twenty sessions would rewrite an identical file
// ten times a second. Thirty seconds keeps captured_at recent enough for headroom's 120 s
// freshness band while making the steady state close to no writes at all.
const rateLimitsFresh = 30 * time.Second

// rateResetSkew is headroom's freshness.reset_skew_s: how far past a window's own length a
// resets_at may lie before it is not real (headroom §5.1's reset-time bound).
const rateResetSkew = 60 * time.Second

// rateLimitsReadCap bounds the read-back. The export is a few hundred bytes; anything larger
// is not one, and is overwritten rather than merged.
const rateLimitsReadCap = 64 << 10

// rateWindowLength is the longest a window can be from its reset: 5 h for five_hour, and 7 days
// for seven_day and for any window this binary does not know (headroom §5.1).
func rateWindowLength(name string) time.Duration {
	if name == "five_hour" {
		return 5 * time.Hour
	}
	return 7 * 24 * time.Hour
}

// rateWindow is one usage window as exported. Both numbers are float64 because the payload
// sends integers today and nothing promises it always will; encoding/json writes a whole
// float64 without a decimal point, so 27 goes out as 27.
type rateWindow struct {
	UsedPct  float64 `json:"used_pct"`
	ResetsAt float64 `json:"resets_at"`
}

// rateLimits is the export's content, without its stamp.
//
// Windows is an open map, as headroom §5.1 specifies: a window the harness adds later is
// carried through by name. A nil entry is a window the payload sent as null, written as null.
// A window the payload did not send is not in the map at all, and so is not in the file: an
// absent window must never be read as 0% used.
type rateLimits struct {
	CCVersion string                 `json:"cc_version"`
	Windows   map[string]*rateWindow `json:"windows"`
}

// rateLimitsExport is the file on disk.
type rateLimitsExport struct {
	V          int     `json:"v"`
	Writer     string  `json:"writer"`
	CapturedAt float64 `json:"captured_at"`
	rateLimits
}

// rawWindow is a window as the payload sends it, measured in docs/hook-surface.md §14.3.
// Pointers, so that a missing field is told apart from a zero.
type rawWindow struct {
	UsedPercentage *float64 `json:"used_percentage"`
	ResetsAt       *float64 `json:"resets_at"`
}

// parseRateLimits reads the usage windows out of a decoded payload, or returns nil when there
// is nothing to export.
//
// It is called on the abandonable path, so it is pure: no file, no clock. Loose throughout:
// a window it cannot read is dropped, never zeroed, and only a payload with no rate_limits
// object at all produces nil. An object with no readable window still produces an export
// with no windows, because "Claude Code sent usage and none of it applies" is itself current
// information (a plan whose windows have all reset).
func parseRateLimits(p statusLinePayload) *rateLimits {
	raw := bytes.TrimSpace(p.RateLimits)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil
	}
	out := &rateLimits{Windows: map[string]*rateWindow{}}
	var version string
	if json.Unmarshal(p.Version, &version) == nil {
		out.CCVersion = version
	}
	for name, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			out.Windows[name] = nil
			continue
		}
		var w rawWindow
		if json.Unmarshal(v, &w) != nil || w.UsedPercentage == nil || w.ResetsAt == nil {
			continue
		}
		if !finite(*w.UsedPercentage) || !finite(*w.ResetsAt) {
			continue
		}
		out.Windows[name] = &rateWindow{UsedPct: *w.UsedPercentage, ResetsAt: *w.ResetsAt}
	}
	return out
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// rateLimitsPath is where the export lives, or false if there is no state directory.
func rateLimitsPath() (string, bool) {
	dir, err := transport.StateDir()
	if err != nil {
		return "", false
	}
	return filepath.Join(dir, rateLimitsFile), true
}

// writeRateLimits writes the export, atomically, unless an identical one is under
// rateLimitsFresh old.
//
// It runs after the line is printed, beside writeCache, and for writeCache's reasons
// (statuslineCommand says them): a write on the abandonable path can be cut off holding a
// temp file, and a temp file left there is what kept ~/.claude/governor/ from emptying
// (GOV-33). The state directory is never created, for writeCache's other reason: a status
// line that conjured it would put a file back after uninstall.
//
// The staging name is random, unlike surface.json.tmp, because every session on the machine
// writes this file and a fixed staging name would let two of them write into one temp file.
// The random name is covered by stateGlobs. Nothing here is on the abandonable goroutine, and
// the process is guarded against Claude Code's SIGTERM while this runs (GOV-B58,
// statusline_signals.go). A SIGKILL can still strand the staging file; the next cache write
// sweeps it once it is a minute old.
func writeRateLimits(diag io.Writer, r rateLimits, now time.Time) {
	path, ok := rateLimitsPath()
	if !ok {
		return
	}
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); err != nil {
		fmt.Fprintf(diag, "governor statusline: no state directory at %s, not exporting rate limits\n", dir)
		return
	}
	have, mtime := readRateLimits(path)
	merged := mergeRateLimits(have, r, now)
	if unchangedAndFresh(have, mtime, merged, now) {
		return
	}
	export := rateLimitsExport{
		V:          rateLimitsVersion,
		Writer:     "governor",
		CapturedAt: math.Round(float64(now.UnixNano())/1e6) / 1e3,
		rateLimits: merged,
	}
	raw, err := json.Marshal(export)
	if err != nil {
		fmt.Fprintf(diag, "governor statusline: encode rate limits: %v\n", err)
		return
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, rateLimitsFile+".*")
	if err != nil {
		fmt.Fprintf(diag, "governor statusline: create rate limits: %v\n", err)
		return
	}
	defer os.Remove(tmp.Name())
	stallStatuslineWriteForTest()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		fmt.Fprintf(diag, "governor statusline: write rate limits: %v\n", err)
		return
	}
	if err := tmp.Close(); err != nil {
		fmt.Fprintf(diag, "governor statusline: close rate limits: %v\n", err)
		return
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		fmt.Fprintf(diag, "governor statusline: install rate limits: %v\n", err)
	}
}

// readRateLimits reads the export on disk for merging, with its mtime, or returns nil. Any
// failure (no file, too large, not JSON, another format version) is nil: nothing to merge with,
// so the capture is written as it came.
func readRateLimits(path string) (*rateLimitsExport, time.Time) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, time.Time{}
	}
	raw, err := io.ReadAll(io.LimitReader(f, rateLimitsReadCap+1))
	if err != nil || len(raw) > rateLimitsReadCap {
		return nil, time.Time{}
	}
	var have rateLimitsExport
	if json.Unmarshal(raw, &have) != nil || have.V != rateLimitsVersion {
		return nil, time.Time{}
	}
	return &have, info.ModTime()
}

// mergeRateLimits is headroom §5.1's merge rule (amended 2026-12-04, with the reset-time bound
// of 2026-12-05), window by window, between the file on disk and this capture:
//
//   - the same resets_at and a lower used_pct keeps the file's value;
//   - an older resets_at keeps the file's window;
//   - a newer resets_at replaces it (the window reset);
//   - a window the capture lacks, or sends as null, keeps the file's entry while that entry's
//     resets_at is in the future, and drops it once it has passed;
//   - a resets_at further ahead than the window's own length plus rateResetSkew is not real: in
//     the capture it is treated as absent, in the file it is dropped.
//
// Freshness is never judged by captured_at: a stale session stamps a fresh one on an old value.
// Within one resets_at a lower used_pct is always stale; there is no account-switch exception
// (headroom decision 0012). Pure, so the rule is tested without a file.
//
// Read, merge and rename are not atomic across writers, and are not meant to be: a value lost to
// that race comes back with the next fresh capture, and readers already treat a lower value as
// stale. A lock here would sit on every session's status line for nothing.
func mergeRateLimits(have *rateLimitsExport, capture rateLimits, now time.Time) rateLimits {
	nowS := float64(now.UnixNano()) / 1e9
	plausible := func(name string, w *rateWindow) bool {
		return w.ResetsAt <= nowS+(rateWindowLength(name)+rateResetSkew).Seconds()
	}
	out := rateLimits{CCVersion: capture.CCVersion, Windows: map[string]*rateWindow{}}

	var file map[string]*rateWindow
	if have != nil {
		file = have.Windows
	}
	names := map[string]bool{}
	for name := range capture.Windows {
		names[name] = true
	}
	for name := range file {
		names[name] = true
	}
	for name := range names {
		c, sent := capture.Windows[name]
		if c != nil && !plausible(name, c) {
			c, sent = nil, false
		}
		// The bound is the only thing that removes a file window before it is compared with a
		// capture. An older resets_at, even one still in the future, never replaces the file's
		// window: idle sessions on another account keep re-sending theirs, and the window would
		// flip back and forth (GOV-B80's 2026-12-05 trap). Whether a window has passed matters
		// only when the capture lacks it.
		f := file[name]
		if f != nil && !plausible(name, f) {
			f = nil
		}
		switch {
		case c != nil && f != nil && (f.ResetsAt > c.ResetsAt || (f.ResetsAt == c.ResetsAt && f.UsedPct > c.UsedPct)):
			out.Windows[name] = &rateWindow{UsedPct: f.UsedPct, ResetsAt: f.ResetsAt}
		case c != nil:
			out.Windows[name] = &rateWindow{UsedPct: c.UsedPct, ResetsAt: c.ResetsAt}
		case f != nil && f.ResetsAt > nowS:
			out.Windows[name] = &rateWindow{UsedPct: f.UsedPct, ResetsAt: f.ResetsAt}
		case sent:
			out.Windows[name] = nil
		}
	}
	return out
}

// unchangedAndFresh reports whether the file on disk, as readRateLimits returned it, already
// says exactly the merged export and was written under rateLimitsFresh ago. After a merge, a
// stale session's write is usually identical to the file, so it is left alone. Freshness is the
// file's mtime, not its captured_at, so a file another writer stamped with a skewed clock is
// judged by when it actually landed. No file, another writer, or an mtime in the future is
// "write it".
func unchangedAndFresh(have *rateLimitsExport, mtime time.Time, r rateLimits, now time.Time) bool {
	if have == nil || have.Writer != "governor" {
		return false
	}
	if age := now.Sub(mtime); age < 0 || age >= rateLimitsFresh {
		return false
	}
	if have.CCVersion != r.CCVersion || len(have.Windows) != len(r.Windows) {
		return false
	}
	for name, w := range r.Windows {
		h, ok := have.Windows[name]
		if !ok || (h == nil) != (w == nil) || (w != nil && *h != *w) {
			return false
		}
	}
	return true
}
