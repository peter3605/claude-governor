package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTheDaemonLeavesWithItsBinary: `claude plugin uninstall` deletes the data directory, and
// the daemon must not run on unlinked. A replaced download in the data directory is an upgrade
// the daemon must make way for. A replaced binary elsewhere is `governor install`'s to restart,
// and a link is install's binary reached through the plugin.
func TestTheDaemonLeavesWithItsBinary(t *testing.T) {
	data := t.TempDir()
	elsewhere := t.TempDir()
	write := func(path, body string) os.FileInfo {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		tmp := path + ".new"
		if err := os.WriteFile(tmp, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}

	inData := filepath.Join(data, "bin", "governor")
	started := write(inData, "v1")
	if why := binaryGone(inData, started, data); why != "" {
		t.Errorf("unchanged binary: %q, want to stay", why)
	}
	write(inData, "v2")
	if why := binaryGone(inData, started, data); !strings.Contains(why, "replaced") {
		t.Errorf("replaced download: %q, want to leave", why)
	}
	if err := os.Remove(inData); err != nil {
		t.Fatal(err)
	}
	if why := binaryGone(inData, started, data); !strings.Contains(why, "removed") {
		t.Errorf("removed binary: %q, want to leave", why)
	}

	installed := filepath.Join(elsewhere, "governor")
	started = write(installed, "v1")
	write(installed, "v2")
	if why := binaryGone(installed, started, data); why != "" {
		t.Errorf("install's binary replaced: %q; install restarts its own daemon", why)
	}

	link := filepath.Join(data, "bin", "linked")
	if err := os.Symlink(installed, link); err != nil {
		t.Fatal(err)
	}
	started, _ = os.Stat(link)
	write(installed, "v3")
	if why := binaryGone(link, started, data); why != "" {
		t.Errorf("link to install's binary, target replaced: %q; install restarts its own daemon", why)
	}

	// And the watcher acts on it.
	gone := filepath.Join(data, "bin", "watched")
	write(gone, "v1")
	left := make(chan struct{})
	var log strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go watchOwnBinary(ctx, 10*time.Millisecond, gone, &log, nil, func() { close(left) })
	time.Sleep(30 * time.Millisecond)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	select {
	case <-left:
	case <-ctx.Done():
		t.Fatal("the watcher did not leave after its binary was removed")
	}
}
