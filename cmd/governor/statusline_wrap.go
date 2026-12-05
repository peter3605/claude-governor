package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/peter3605/claude-governor/internal/transport"
)

// GOV-B69. A user's own status line, kept and shown above the governor's.
//
// Before this story install REPLACED a statusLine it did not write: there is only one, and the
// backup let uninstall put theirs back. That was reversible but not kind. Someone with a status
// line they built and liked lost it for as long as the governor was installed. Now install
// rewrites theirs as
//
//	<binary> statusline [--wrap-every N] --wrap '<their command>'
//
// and this file runs it: their command gets the same stdin Claude Code sent, its output is
// printed first, and the governor's line goes under it. The wrapped command lives in the
// command string itself, not in a file, so settings.json alone says what runs and uninstall can
// recover it even with no backup left.
//
// THE GOVERNOR'S LINE IS ALWAYS PRINTED. Theirs is optional. A command that fails, hangs, prints
// something that is not text, or cannot be started costs its own part of the output and nothing
// else, and the whole thing finishes inside wrappedStatuslineTimeout, well before Claude Code's
// next refresh would kill it.
//
// THE SHELL IS /bin/sh, BECAUSE THAT IS WHAT CLAUDE CODE USES. Measured on 2.1.334 (hook-surface.md
// §14.5): a status line command runs as `/bin/sh -c <command>`, with claude as its parent. Running
// it any other way would break a command that worked before install.
//
// IT IS NOT RUN ON EVERY REFRESH. The governor sets refreshInterval 2, so its line runs every two
// seconds in every open session. A status line that had no interval ran only on events (§14.2
// fact 5), and some of them cost hundreds of milliseconds of CPU. So their output is cached per
// session, and the command is run again only when the payload changes or, if they set their own
// refreshInterval, once that much time has passed. On an idle timer refresh the only field that
// changes is cost.total_duration_ms (§14.5), so it is left out of the comparison: their line
// runs as often as it did before install, not every two seconds.

// wrappedEnv is set in the environment of the user's command. A `governor statusline` it runs
// itself — the way --no-statusline tells users to put our line in their own script — sees it and
// prints nothing, because the wrapper already prints the governor's line under theirs.
//
// Without it, an upgrade that re-wraps such a script (design.md §13.3, "An upgrade re-wraps")
// shows the governor's line twice. Install cannot see this from the command string, which is
// only a path to the script, so it is settled where the line is printed instead.
const wrappedEnv = "GOVERNOR_STATUSLINE_WRAPPED"

// wrappedStatuslineTimeout bounds the user's command.
//
// Claude Code aborts a status line still running when the next refresh begins (§14.4), which at
// the governor's refreshInterval of 2 s is about 2 s after it started, or sooner when a message
// arrives. One second leaves room for the governor's own 50 ms and the print, and is longer than
// any status line worth having on screen.
var wrappedStatuslineTimeout = time.Second

// wrappedOutputLimit caps what is read from the user's command. A status line is a line or a
// few. More than this is not a status line, and is dropped rather than shown cut off.
const wrappedOutputLimit = 16 << 10

// wrappedPayloadLimit caps the stdin read. Real payloads are a few KB (§14.1).
const wrappedPayloadLimit = 1 << 20

// wrappedCacheFile holds each session's last output from the user's command. It is in the state
// directory beside statusline.json, and is listed in design.md section 13.3.
const wrappedCacheFile = "statusline-wrapped.json"

// wrappedCacheSessions bounds the cache. One entry per open session is all it needs; the oldest
// go first.
const wrappedCacheSessions = 32

// wrappedChildPgid is the process group of the user's command while it runs, so that a SIGTERM
// from Claude Code can take it down with us (guardStatuslineSignals). It is its own group so that
// our timeout can kill everything it started, not just the shell.
var wrappedChildPgid atomic.Int64

// wrapSpec is the user's status line as the governor runs it.
type wrapSpec struct {
	Command string
	// Every is their refreshInterval in seconds, or 0 if they had none.
	Every int
}

// ---------------------------------------------------------------------------
// the command string
// ---------------------------------------------------------------------------

const (
	wrapFlag      = "--wrap"
	wrapEveryFlag = "--wrap-every"
)

// wrappedStatuslineCommand is the settings.json command that runs w under the governor.
func wrappedStatuslineCommand(binary string, w wrapSpec) string {
	cmd := strings.TrimSpace(binary) + " statusline"
	if w.Every > 0 {
		cmd += " " + wrapEveryFlag + " " + strconv.Itoa(w.Every)
	}
	return cmd + " " + wrapFlag + " " + shQuote(w.Command)
}

// parseWrapArgs reads the statusline subcommand's arguments as the shell split them. ok is false
// for a plain `governor statusline`, and for anything it does not recognise, which is rendered as
// a plain line: an argument this build does not know must never cost the governor's own line.
func parseWrapArgs(args []string) (wrapSpec, bool) {
	var w wrapSpec
	seen := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case wrapEveryFlag:
			if i+1 >= len(args) {
				return wrapSpec{}, false
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n < 0 {
				return wrapSpec{}, false
			}
			w.Every = n
			i++
		case wrapFlag:
			if i+1 >= len(args) {
				return wrapSpec{}, false
			}
			w.Command = args[i+1]
			seen = true
			i++
		default:
			return wrapSpec{}, false
		}
	}
	if !seen || strings.TrimSpace(w.Command) == "" {
		return wrapSpec{}, false
	}
	return w, true
}

// parseWrapTail parses what follows " statusline" in a command install wrote. It reads only the
// form wrappedStatuslineCommand writes, quoting included, so that recognising our own entry never
// depends on how a shell would have read a command someone else wrote.
func parseWrapTail(tail string) (wrapSpec, bool) {
	var w wrapSpec
	rest := tail
	if strings.HasPrefix(rest, " "+wrapEveryFlag+" ") {
		rest = rest[len(" "+wrapEveryFlag+" "):]
		end := strings.IndexByte(rest, ' ')
		if end <= 0 {
			return wrapSpec{}, false
		}
		n, err := strconv.Atoi(rest[:end])
		if err != nil || n < 0 {
			return wrapSpec{}, false
		}
		w.Every = n
		rest = rest[end:]
	}
	if !strings.HasPrefix(rest, " "+wrapFlag+" ") {
		return wrapSpec{}, false
	}
	cmd, ok := shUnquote(rest[len(" "+wrapFlag+" "):])
	if !ok || strings.TrimSpace(cmd) == "" {
		return wrapSpec{}, false
	}
	w.Command = cmd
	return w, true
}

// shQuote quotes s as one POSIX shell word: single quotes, with each ' written as '\”.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shUnquote is the inverse of shQuote, and accepts nothing else. The whole string must be one
// word made of single-quoted runs joined by \'.
func shUnquote(s string) (string, bool) {
	var b strings.Builder
	for len(s) > 0 {
		switch {
		case s[0] == '\'':
			end := strings.IndexByte(s[1:], '\'')
			if end < 0 {
				return "", false
			}
			b.WriteString(s[1 : 1+end])
			s = s[2+end:]
		case strings.HasPrefix(s, `\'`):
			b.WriteByte('\'')
			s = s[2:]
		default:
			return "", false
		}
	}
	return b.String(), true
}

// ---------------------------------------------------------------------------
// running it
// ---------------------------------------------------------------------------

func runWrappedStatusline(w wrapSpec, stdout, stderr io.Writer) int {
	return wrappedStatuslineCommandRun(os.Stdin, stdout, stderr, w, transport.Dial{}, statuslineBudget, wrappedStatuslineTimeout, terminalWidth())
}

// wrappedStatuslineCommandRun prints the user's lines, then the governor's, then writes the caches.
// The order is statuslineCommand's, for the same reasons: nothing touches the disk before the
// reader has the line.
func wrappedStatuslineCommandRun(stdin io.Reader, stdout, stderr io.Writer, w wrapSpec, dialer transport.Dialer, budget, theirBudget time.Duration, width int) int {
	start := time.Now()
	payload, complete := readPayload(stdin, budget)

	type ours struct {
		line    string
		pending *cachedStatus
		rates   *rateLimits
	}
	oursDone := make(chan ours, 1)
	go func() {
		remaining := budget - time.Since(start)
		if remaining < time.Millisecond {
			remaining = time.Millisecond
		}
		line, pending, rates := statusline(bytes.NewReader(payload), stderr, dialer, remaining, width)
		oursDone <- ours{line, pending, rates}
	}()

	theirs, store := theirLines(stderr, w, payload, complete, theirBudget, time.Now())
	o := <-oursDone

	if theirs != "" {
		fmt.Fprintln(stdout, theirs)
	}
	fmt.Fprintln(stdout, o.line)

	statuslineWriting.Lock()
	defer statuslineWriting.Unlock()
	wrote := false
	if o.pending != nil {
		writeCache(stderr, *o.pending)
		wrote = true
	}
	if store != nil {
		writeWrappedCache(stderr, *store)
		wrote = true
	}
	if wrote {
		if path, ok := statuslineCachePath(); ok {
			sweepStaleStatuslineTemps(filepath.Dir(path), time.Now())
		}
	}
	if o.rates != nil {
		writeRateLimits(stderr, *o.rates, time.Now())
	}
	return 0
}

// readPayload reads stdin whole, within the budget. complete is false if stdin did not close in
// time or was larger than any real payload. The governor's line then renders from what arrived,
// and the user's command is not run on a payload it would have read differently.
func readPayload(stdin io.Reader, budget time.Duration) ([]byte, bool) {
	type read struct {
		b   []byte
		err error
	}
	done := make(chan read, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(stdin, wrappedPayloadLimit+1))
		done <- read{b, err}
	}()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err != nil || len(r.b) > wrappedPayloadLimit {
			return nil, false
		}
		return r.b, true
	case <-timer.C:
		return nil, false
	}
}

// wrappedEntry is one session's cached output.
type wrappedEntry struct {
	// Key is the payload's digest without cost.total_duration_ms, and the command's.
	Key    string    `json:"key"`
	Output string    `json:"output"`
	At     time.Time `json:"at"`
}

type wrappedCache struct {
	Sessions map[string]wrappedEntry `json:"sessions"`
}

// wrappedStore is a cache entry to write after the print.
type wrappedStore struct {
	Session string
	Entry   wrappedEntry
}

// theirLines returns what to print for the user's command, and the cache entry to store, if any.
func theirLines(diag io.Writer, w wrapSpec, payload []byte, complete bool, budget time.Duration, now time.Time) (string, *wrappedStore) {
	session, key := payloadKey(payload, w.Command)
	cache := readWrappedCache()
	prev, have := cache.Sessions[session]
	if session == "" {
		have = false
	}
	if have && (prev.At.After(now) || prev.At.IsZero()) {
		have = false
	}

	if !complete {
		// Not run on a payload that did not fully arrive. Show the last output if there is one.
		if have {
			return prev.Output, nil
		}
		return "", nil
	}
	if have && prev.Key == key && (w.Every <= 0 || now.Sub(prev.At) < time.Duration(w.Every)*time.Second) {
		return prev.Output, nil
	}

	out, outcome := runTheirs(diag, w.Command, payload, budget)
	switch outcome {
	case theirsTimedOut:
		// Stale beats blank, and nothing is stored, so the next refresh tries again.
		if have {
			return prev.Output, nil
		}
		return "", nil
	case theirsFailed:
		// Claude Code shows nothing for a command that exits non-zero (§14.2 fact 2), and so do we.
		// It is stored as empty, so a command that always fails is not re-run every two seconds.
		out = ""
	}
	if session == "" {
		return out, nil
	}
	return out, &wrappedStore{Session: session, Entry: wrappedEntry{Key: key, Output: out, At: now}}
}

// payloadKey is the session id and the digest that decides whether the command must run again.
func payloadKey(payload []byte, command string) (session, key string) {
	var p map[string]any
	if json.Unmarshal(payload, &p) != nil {
		return "", ""
	}
	session, _ = p["session_id"].(string)
	if cost, ok := p["cost"].(map[string]any); ok {
		delete(cost, "total_duration_ms")
	}
	canon, err := json.Marshal(p) // Go sorts map keys, so this is canonical
	if err != nil {
		return "", ""
	}
	h := sha256.New()
	h.Write([]byte(command))
	h.Write([]byte{0})
	h.Write(canon)
	return session, hex.EncodeToString(h.Sum(nil))[:32]
}

type theirsOutcome int

const (
	theirsOK theirsOutcome = iota
	theirsFailed
	theirsTimedOut
)

// runTheirs runs the user's command as Claude Code would have, with the same stdin.
func runTheirs(diag io.Writer, command string, payload []byte, budget time.Duration) (string, theirsOutcome) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = append(os.Environ(), wrappedEnv+"=1")
	out := &cappedBuffer{limit: wrappedOutputLimit}
	cmd.Stdout = out
	cmd.Stderr = &cappedWriter{w: diag, left: 4 << 10}
	// Its own group, so a timeout kills everything it started and not only the shell.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	// A grandchild still holding stdout must not keep us waiting past the kill.
	cmd.WaitDelay = 50 * time.Millisecond

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(diag, "governor statusline: your status line could not start: %v\n", err)
		return "", theirsFailed
	}
	wrappedChildPgid.Store(int64(cmd.Process.Pid))
	err := cmd.Wait()
	wrappedChildPgid.Store(0)

	if ctx.Err() == context.DeadlineExceeded {
		fmt.Fprintf(diag, "governor statusline: your status line took longer than %v and was stopped\n", budget)
		return "", theirsTimedOut
	}
	if err != nil {
		fmt.Fprintf(diag, "governor statusline: your status line failed: %v\n", err)
		return "", theirsFailed
	}
	if out.over {
		fmt.Fprintf(diag, "governor statusline: your status line printed more than %d bytes; not shown\n", wrappedOutputLimit)
		return "", theirsFailed
	}
	text, ok := cleanLines(out.Bytes())
	if !ok {
		fmt.Fprintf(diag, "governor statusline: your status line printed something that is not text; not shown\n")
		return "", theirsFailed
	}
	return text, theirsOK
}

// cleanLines does what Claude Code does with a status line's stdout (§14.2 fact 3): trim, split,
// drop blank lines, rejoin. Output that is not UTF-8, or carries a NUL, is not a status line.
func cleanLines(b []byte) (string, bool) {
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", false
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		l = strings.TrimRight(l, "\r")
		if strings.TrimSpace(l) != "" {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n"), true
}

// killWrappedChild ends the user's command, if one is running. Called on the way out of a signal.
func killWrappedChild() {
	if pgid := wrappedChildPgid.Load(); pgid > 0 {
		syscall.Kill(-int(pgid), syscall.SIGKILL)
	}
}

// cappedBuffer keeps at most limit bytes and notes that more were offered. The buffer is a
// named field, not embedded: an embedded bytes.Buffer would promote ReadFrom, and io.Copy (which
// exec uses) would call that and never reach the cap.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.over || c.buf.Len()+len(p) > c.limit {
		c.over = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (c *cappedBuffer) Bytes() []byte { return c.buf.Bytes() }

type cappedWriter struct {
	w    io.Writer
	left int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if c.left <= 0 {
		return n, nil
	}
	if len(p) > c.left {
		p = p[:c.left]
	}
	c.left -= len(p)
	c.w.Write(p)
	return n, nil
}

// ---------------------------------------------------------------------------
// the cache
// ---------------------------------------------------------------------------

func wrappedCachePath() (string, bool) {
	dir, err := transport.StateDir()
	if err != nil {
		return "", false
	}
	return filepath.Join(dir, wrappedCacheFile), true
}

// readWrappedCache returns the cache, or an empty one. Every failure is a miss.
func readWrappedCache() wrappedCache {
	c := wrappedCache{Sessions: map[string]wrappedEntry{}}
	path, ok := wrappedCachePath()
	if !ok {
		return c
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var got wrappedCache
	if json.Unmarshal(raw, &got) != nil || got.Sessions == nil {
		return c
	}
	return got
}

// writeWrappedCache stores one session's entry, keeping the newest wrappedCacheSessions.
//
// Read, change, rename: two sessions writing at once can lose one entry, and the cost of that is
// one extra run of that session's command. It never creates the state directory, for the reason
// writeCache gives.
func writeWrappedCache(diag io.Writer, s wrappedStore) {
	path, ok := wrappedCachePath()
	if !ok {
		return
	}
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); err != nil {
		return
	}
	c := readWrappedCache()
	c.Sessions[s.Session] = s.Entry
	if len(c.Sessions) > wrappedCacheSessions {
		ids := make([]string, 0, len(c.Sessions))
		for id := range c.Sessions {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return c.Sessions[ids[i]].At.After(c.Sessions[ids[j]].At) })
		for _, id := range ids[wrappedCacheSessions:] {
			delete(c.Sessions, id)
		}
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, wrappedCacheFile+".*")
	if err != nil {
		fmt.Fprintf(diag, "governor statusline: create %s: %v\n", wrappedCacheFile, err)
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		fmt.Fprintf(diag, "governor statusline: install %s: %v\n", wrappedCacheFile, err)
	}
}
