package trace

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The sampler's week (GOV-B95).
//
// The bound in rotate.go keeps one rotated generation. That is a year of a stock install's
// build records and about ten hours of the 1 Hz sampler's, and three analyses lost their
// evidence to it. So WHILE THE SAMPLER RUNS, and only then, each rotated generation is also
// kept as samples.week-<stamp>.jsonl.gz until its newest record is KeepFor old.
//
// THE SAMPLER DOES ALL OF IT. The gate appends to the same log inside a hook Claude Code is
// blocked on, so linking, compressing, listing and pruning live here, on a Keeper that only
// `governor trace sample` makes. A stock install never constructs one and keeps today's bound.
//
// HOW A GENERATION IS KEPT. The Keeper hard-links samples.jsonl.1, which is atomic and costs
// nothing: from then on the next rotation can replace .1 without the records going anywhere.
// Compressing the link is slow by comparison, about half a second, and happens on a goroutine.
// A sampler killed in between leaves a plain samples.week-<stamp>.jsonl, which is readable as
// it is and is compressed when the next one starts. What protects a generation BEFORE it is
// linked is rotateGrace.

// KeepFor is how long a kept generation outlives its newest record.
var KeepFor = 7 * 24 * time.Hour

// KeepMaxBytes caps the kept files together; past it the oldest go first, whatever their age.
//
// It is a backstop and not the working bound. A sample is 556 bytes (measured 2026-12-21), so
// a machine that never slept writes 336 MB in seven days, and a generation compresses from
// 16.8 MB to 3.0 MB: about 60 MB for the fullest possible week. 128 MiB is twice that.
var KeepMaxBytes int64 = 128 << 20

// WeekGlob matches the kept generations, compressed or not yet.
const WeekGlob = "samples.week-*.jsonl*"

const (
	weekPrefix = "samples.week-"
	weekStamp  = "20060102T150405.000000000Z"

	// The two staging names are fixed, so a kill leaves at most one of each and the next
	// sampler replaces it, and neither matches WeekGlob, so no reader opens half a file.
	weekLinkTemp = "samples.week.link"
	weekGzipTemp = "samples.week.tmp"

	// sweepEvery is how often old generations are looked for when nothing has rotated.
	sweepEvery = time.Hour
)

// Keeper keeps the sampler's rotated generations. Tick and Close belong to one goroutine, and
// one Keeper at a time may work on a state directory; the sampler's lock is what ensures that.
type Keeper struct {
	path   string
	now    func() time.Time
	report func(error)

	last  os.FileInfo // the .1 already linked
	due   bool        // a generation was linked since the last sweep began
	swept time.Time

	wg   sync.WaitGroup
	busy chan struct{} // holds one token while a sweep runs
}

// NewKeeper returns a Keeper for the log. report receives failures, possibly from another
// goroutine; none of them stops the sampler.
func NewKeeper(report func(error)) (*Keeper, error) {
	path, err := LogPath()
	if err != nil {
		return nil, err
	}
	return &Keeper{path: path, now: time.Now, report: report, busy: make(chan struct{}, 1)}, nil
}

// Tick links a generation that has appeared at .1 since the last call and starts a sweep when
// one is due. Between rotations it is one stat.
func (k *Keeper) Tick() {
	if fi, err := os.Stat(k.path + RotatedSuffix); err == nil && !k.linked(fi) {
		// Recorded before the attempt, so a filesystem that refuses links reports it once a
		// generation and not once a second.
		k.last = fi
		if err := k.link(); err != nil {
			k.report(err)
		} else {
			k.due = true
		}
	}
	now := k.now()
	if !k.due && now.Sub(k.swept) < sweepEvery {
		return
	}
	select {
	case k.busy <- struct{}{}:
	default:
		return // still sweeping; due stays set for the next tick
	}
	k.due, k.swept = false, now
	k.wg.Add(1)
	go func() {
		defer k.wg.Done()
		defer func() { <-k.busy }()
		k.sweep(now)
	}()
}

// Close waits for a running sweep.
func (k *Keeper) Close() { k.wg.Wait() }

// linked reports whether fi is the generation already linked. Size and time are compared as
// well as identity because a filesystem may give a deleted generation's inode to a new one.
func (k *Keeper) linked(fi os.FileInfo) bool {
	return k.last != nil && os.SameFile(k.last, fi) &&
		k.last.Size() == fi.Size() && k.last.ModTime().Equal(fi.ModTime())
}

// link gives .1 a second name taken from its last record.
//
// It links first and reads the stamp through the link: reading .1 and then linking it could
// name one generation after another if a rotation fell between.
func (k *Keeper) link() error {
	dir := filepath.Dir(k.path)
	tmp := filepath.Join(dir, weekLinkTemp)
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Link(k.path+RotatedSuffix, tmp); err != nil {
		return err
	}
	// Renaming a link onto another link of the same file does nothing and leaves both, so the
	// staging name is removed whatever happened.
	defer os.Remove(tmp)

	at, err := lastRecordTime(tmp)
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, weekPrefix+at.UTC().Format(weekStamp)+".jsonl")
	if _, err := os.Lstat(dst + ".gz"); err == nil {
		return nil // an earlier sampler kept this one
	}
	return os.Rename(tmp, dst)
}

// lastRecordTime is the timestamp of a file's last record, or its modification time if the
// last line is not a record.
func lastRecordTime(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return time.Time{}, err
	}
	const tail = 64 << 10 // over a hundred samples
	buf := make([]byte, min(fi.Size(), tail))
	n, err := f.ReadAt(buf, fi.Size()-int64(len(buf)))
	if err != nil && err != io.EOF {
		return time.Time{}, err
	}
	b := bytes.TrimRight(buf[:n], "\n")
	var r struct {
		TS time.Time `json:"ts"`
	}
	if json.Unmarshal(b[bytes.LastIndexByte(b, '\n')+1:], &r) != nil || r.TS.IsZero() {
		return fi.ModTime(), nil
	}
	return r.TS, nil
}

// weekFile is one kept generation; at is its newest record.
type weekFile struct {
	LogFile
	at time.Time
}

// weekFiles lists the kept generations in dir, oldest first. A name whose stamp does not parse
// is not one this package wrote, so it is neither listed nor ever pruned.
func weekFiles(dir string) []weekFile {
	paths, _ := filepath.Glob(filepath.Join(dir, WeekGlob))
	var out []weekFile
	for _, p := range paths {
		s := strings.TrimPrefix(filepath.Base(p), weekPrefix)
		s = strings.TrimSuffix(strings.TrimSuffix(s, ".gz"), ".jsonl")
		at, err := time.Parse(weekStamp, s)
		if err != nil {
			continue
		}
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		out = append(out, weekFile{LogFile{Path: p, Size: fi.Size()}, at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// sweep compresses what is still plain, then removes what is too old and, past the cap, the
// oldest of what is left. A failed compression leaves the plain file for the next sweep.
func (k *Keeper) sweep(now time.Time) {
	dir := filepath.Dir(k.path)
	cutoff := now.Add(-KeepFor)
	for _, f := range weekFiles(dir) {
		if strings.HasSuffix(f.Path, ".gz") || f.at.Before(cutoff) {
			continue
		}
		if err := compress(f.Path, filepath.Join(dir, weekGzipTemp)); err != nil {
			k.report(err)
		}
	}

	kept := weekFiles(dir)
	var total int64
	for _, f := range kept {
		total += f.Size
	}
	for _, f := range kept {
		if !f.at.Before(cutoff) && total <= KeepMaxBytes {
			break
		}
		if err := os.Remove(f.Path); err != nil {
			k.report(err)
			continue
		}
		total -= f.Size
	}
}

// compress replaces path with path.gz, staged at tmp so the .gz is only ever whole.
func compress(path, tmp string) (err error) {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	bw := bufio.NewWriterSize(out, 64<<10)
	gz := gzip.NewWriter(bw)
	_, err = io.Copy(gz, in)
	err = errors.Join(err, gz.Close(), bw.Flush(), out.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path+".gz"); err != nil {
		return err
	}
	return os.Remove(path)
}
