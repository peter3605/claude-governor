package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peter3605/claude-governor/internal/config"
)

// THE DAEMON LEAVES WITH ITS BINARY (GOV-B71).
//
// On the plugin-only route nothing named `governor uninstall` exists. `claude plugin uninstall`
// deletes ${CLAUDE_PLUGIN_DATA}, binary included (hook-surface.md section 31.5), and the
// daemon a gate started from that binary would run on, unlinked, until the next reboot: the
// one piece of residue a user cannot see in any directory listing. So the daemon watches the
// file it was started from and exits when it is gone.
//
// The same route upgrades by renaming a newer download over the same path. A daemon that
// stayed would answer every gate of the new version from the old build, and nothing on this
// route would ever restart it, so there it also exits when the file is REPLACED. The next
// spawn's gate starts the new build (lazystart.go), which is the whole cost: one ungoverned
// spawn and a lease table that starts empty, the same as any upgrade.
//
// Replacement is NOT acted on for a binary outside the plugin's data directory. `governor
// install` replaces its own binary and then restarts the daemon itself (startDaemon), and a
// daemon racing it to the exit would turn an orderly handover into two.

// binaryWatchInterval is how often the daemon looks. Uninstall is not urgent; ten seconds
// is nothing next to a daemon that would otherwise run for weeks.
const binaryWatchInterval = 10 * time.Second

// binaryGone reports why the daemon should leave, or "" while it should stay.
//
// started is the file as it was when the daemon started. dataDir is ${CLAUDE_PLUGIN_DATA} as
// the daemon inherited it from the gate that started it, or "".
func binaryGone(path string, started os.FileInfo, dataDir string) string {
	now, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "its binary " + path + " was removed"
	}
	if err != nil || started == nil {
		// Unreadable is not gone. A daemon that exited on a transient stat error would leave
		// the machine ungoverned for the stretch until the next spawn, for nothing.
		return ""
	}
	// A link in the data directory points at `governor install`'s binary (the shim makes it
	// when both routes are present), and install restarts its own daemon.
	if li, err := os.Lstat(path); err == nil && li.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	if dataDir != "" && underDir(path, dataDir) && !os.SameFile(started, now) {
		return "its binary " + path + " was replaced by a newer download"
	}
	return ""
}

func underDir(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// watchOwnBinary calls leave once binaryGone has a reason, and returns when ctx ends.
//
// A REPLACED binary waits for idle (GOV-B72 clause 2); a REMOVED one does not. Replacement is
// an upgrade, and leaving with a lease held or an acquire parked would drop both for nothing
// when ten seconds later they would have been gone on their own. Removal is an uninstall: the
// user asked for the governor to be gone, and a daemon that outstays that by however long
// the busiest session keeps a lease is the residue binaryGone exists to prevent. idle may be
// nil, which leaves at once in both cases.
func watchOwnBinary(ctx context.Context, interval time.Duration, path string, log io.Writer, idle func() (bool, string), leave func()) {
	started, err := os.Stat(path)
	if err != nil {
		return
	}
	dataDir := os.Getenv(config.DataDirEnv)
	t := time.NewTicker(interval)
	defer t.Stop()
	waiting := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			why := binaryGone(path, started, dataDir)
			if why == "" {
				continue
			}
			if _, err := os.Stat(path); err == nil && idle != nil {
				if ok, until := idle(); !ok {
					if until != waiting {
						fmt.Fprintf(log, "governor daemon: %s; exiting once %s\n", why, until)
						waiting = until
					}
					continue
				}
			}
			fmt.Fprintf(log, "governor daemon: exiting: %s\n", why)
			leave()
			return
		}
	}
}
