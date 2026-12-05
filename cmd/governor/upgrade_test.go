package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peter3605/claude-governor/internal/lease"
)

// brewLayout stages <prefix>/Cellar/governor/<version>/bin/governor for each build and points
// <prefix>/opt/governor at the first, as brew does. It returns the prefix and the keg binaries.
func brewLayout(t *testing.T, builds map[string]string) (prefix string, kegs map[string]string) {
	t.Helper()
	prefix, err := filepath.EvalSymlinks(t.TempDir()) // macOS: /var is /private/var
	if err != nil {
		t.Fatal(err)
	}
	kegs = map[string]string{}
	for version, src := range builds {
		dst := filepath.Join(prefix, "Cellar", "governor", version, "bin", "governor")
		copyExecutable(t, src, dst)
		kegs[version] = dst
	}
	mkdirAll(t, filepath.Join(prefix, "opt"))
	mkdirAll(t, filepath.Join(prefix, "bin"))
	return prefix, kegs
}

// brewLink points opt/governor and bin/governor at one version, as `brew link` does.
func brewLink(t *testing.T, prefix, version string) {
	t.Helper()
	opt := filepath.Join(prefix, "opt", "governor")
	bin := filepath.Join(prefix, "bin", "governor")
	for _, p := range []string{opt, bin} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("..", "Cellar", "governor", version), opt); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "Cellar", "governor", version, "bin", "governor"), bin); err != nil {
		t.Fatal(err)
	}
}

func fakeExecutable(t *testing.T, path string) string {
	t.Helper()
	mkdirAll(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The opt/ link is what is recorded, never the versioned keg: `brew upgrade` deletes the keg
// the daemon would otherwise be told to follow, and repoints opt/ at the new one.
func TestBrewStablePathNamesTheOptLinkNotTheKeg(t *testing.T) {
	src := fakeExecutable(t, filepath.Join(t.TempDir(), "governor"))
	prefix, kegs := brewLayout(t, map[string]string{"0.1.13": src, "0.1.14": src})
	brewLink(t, prefix, "0.1.13")
	want := filepath.Join(prefix, "opt", "governor", "bin", "governor")

	for _, self := range []string{kegs["0.1.13"], filepath.Join(prefix, "bin", "governor"), want} {
		got, ok := brewStablePath(self)
		if !ok || got != want {
			t.Errorf("brewStablePath(%s) = %q, %v; want %s", self, got, ok, want)
		}
	}
	// A keg opt/ does not point at is not the installed formula (a leftover before cleanup).
	if got, ok := brewStablePath(kegs["0.1.14"]); ok {
		t.Errorf("an unlinked keg was recorded as the brew source: %s", got)
	}
	// Anything outside a keg is not brew: a release download, a dev build, the hooked copy.
	if got, ok := brewStablePath(src); ok {
		t.Errorf("a binary outside any Cellar was recorded as the brew source: %s", got)
	}
}

// fakeFollower returns a follower over a state dir whose recorded source is a file this test
// rewrites, and a record of the installs it started.
func fakeFollower(t *testing.T) (f *upgradeFollower, source string, ran *[]upgradeSource, idle *bool, log *bytes.Buffer) {
	t.Helper()
	state := t.TempDir()
	source = filepath.Join(t.TempDir(), "governor")
	if err := os.WriteFile(source, []byte("build one"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(upgradeSource{Path: source, InstallArgs: []string{"--no-statusline"}})
	if err := os.WriteFile(filepath.Join(state, upgradeSourceFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	build, err := digest(source)
	if err != nil {
		t.Fatal(err)
	}
	ran, idle, log = &[]upgradeSource{}, new(bool), &bytes.Buffer{}
	*idle = true
	f = &upgradeFollower{
		state: state, build: build, log: log,
		idle: func() (bool, string) {
			if *idle {
				return true, ""
			}
			return false, "no lease is held (1 now)"
		},
		run: func(s upgradeSource) error { *ran = append(*ran, s); return nil },
	}
	return f, source, ran, idle, log
}

func TestTheDaemonFollowsANewerBrewBuildOnceIdleAndOnlyOnce(t *testing.T) {
	f, source, ran, idle, log := fakeFollower(t)

	f.tick()
	f.tick()
	if len(*ran) != 0 {
		t.Fatalf("installed with the source unchanged: %v", *ran)
	}

	// brew upgrade.
	if err := os.WriteFile(source, []byte("build two"), 0o755); err != nil {
		t.Fatal(err)
	}
	*idle = false
	f.tick() // first sight: a brew link caught mid-way is not acted on
	f.tick() // second sight, but a lease is held
	f.tick()
	if len(*ran) != 0 {
		t.Fatalf("replaced itself with a lease held: %v", *ran)
	}
	if n := strings.Count(log.String(), "replacing myself once"); n != 1 {
		t.Errorf("logged the wait %d times, want once:\n%s", n, log)
	}

	*idle = true
	f.tick()
	if len(*ran) != 1 {
		t.Fatalf("did not install once idle: ran %d times\n%s", len(*ran), log)
	}
	if got := upgradeInstallArgs((*ran)[0]); strings.Join(got, " ") != "install --no-probe --no-statusline" {
		t.Errorf("ran install with %v; want the recorded flags and --no-probe", got)
	}

	// The install it started failed, so this daemon is still here on the old build. It must
	// not run the same install every ten seconds for the rest of its life.
	for i := 0; i < 5; i++ {
		f.tick()
	}
	if len(*ran) != 1 {
		t.Errorf("retried an install for the same build: ran %d times", len(*ran))
	}
}

func TestTheDaemonDoesNothingWithoutARecordedSource(t *testing.T) {
	f, _, ran, _, _ := fakeFollower(t)
	if err := os.Remove(filepath.Join(f.state, upgradeSourceFile)); err != nil {
		t.Fatal(err)
	}
	f.build = "something else entirely"
	for i := 0; i < 3; i++ {
		f.tick()
	}
	if len(*ran) != 0 {
		t.Errorf("installed from no record: %v", *ran)
	}
}

// Clause 2: no lease held, nothing waiting, and no override in force. Overrides are waited
// out rather than dropped (upgrade.go, idleForUpgrade).
func TestADaemonReplacesItselfOnlyWhenNothingWouldBeLost(t *testing.T) {
	cases := []struct {
		name string
		set  func(d *daemon)
		want string
	}{
		{"idle", func(*daemon) {}, ""},
		{"a lease held", func(d *daemon) {
			d.acquire(request{Session: "s1", Op: "acquire", Kind: "build", Slots: 1, ToolUseID: "t1"})
		}, "no lease is held"},
		{"an acquire parked", func(d *daemon) { d.waits.enqueue(&waiter{session: "s1"}) }, "nothing is waiting"},
		{"paused", func(d *daemon) { d.overrides.setPaused(time.Hour) }, "the pause ends"},
		{"pinned", func(d *daemon) { d.overrides.setLimit(2, time.Hour) }, "the pinned limit ends"},
		{"boosted", func(d *daemon) {
			d.table.StartSession(lease.Session{ID: "s1", Weight: 1})
			d.table.Boost("s1", 2, time.Now().Add(time.Hour))
		}, "the boost on session s1 ends"},
		{"a boost that has run out", func(d *daemon) {
			d.table.StartSession(lease.Session{ID: "s1", Weight: 1})
			d.table.Boost("s1", 2, time.Now().Add(-time.Minute))
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDaemon(4, io.Discard)
			c.set(d)
			ok, why := d.idleForUpgrade()
			if c.want == "" {
				if !ok {
					t.Errorf("not idle: %s", why)
				}
				return
			}
			if ok || !strings.Contains(why, c.want) {
				t.Errorf("idleForUpgrade() = %v, %q; want not idle until %q", ok, why, c.want)
			}
		})
	}
}

// The plugin route's daemon leaves when its binary is replaced (GOV-B71). It now waits for
// idle to do it, and still leaves at once when the binary is removed, which is an uninstall.
func TestAReplacedPluginBinaryWaitsForIdleButARemovedOneDoesNot(t *testing.T) {
	data := t.TempDir()
	t.Setenv("CLAUDE_PLUGIN_DATA", data)
	bin := filepath.Join(data, "bin", "governor")
	fakeExecutable(t, bin)

	idle := false
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	isIdle := func() (bool, string) {
		<-mu
		defer func() { mu <- struct{}{} }()
		return idle, "no lease is held (1 now)"
	}
	left := make(chan struct{})
	var log syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchOwnBinary(ctx, 5*time.Millisecond, bin, &log, isIdle, func() { close(left) })

	time.Sleep(20 * time.Millisecond)
	replacement := filepath.Join(data, "bin", "governor.new")
	fakeExecutable(t, replacement)
	if err := os.Rename(replacement, bin); err != nil {
		t.Fatal(err)
	}
	select {
	case <-left:
		t.Fatalf("left with a lease held\n%s", log.String())
	case <-time.After(100 * time.Millisecond):
	}
	<-mu
	idle = true
	mu <- struct{}{}
	select {
	case <-left:
	case <-time.After(2 * time.Second):
		t.Fatalf("did not leave once idle\n%s", log.String())
	}

	// Removal: a second watcher, never idle, must still leave.
	bin2 := filepath.Join(data, "bin", "governor2")
	fakeExecutable(t, bin2)
	left2 := make(chan struct{})
	go watchOwnBinary(ctx, 5*time.Millisecond, bin2, io.Discard,
		func() (bool, string) { return false, "never" }, func() { close(left2) })
	time.Sleep(20 * time.Millisecond)
	if err := os.Remove(bin2); err != nil {
		t.Fatal(err)
	}
	select {
	case <-left2:
	case <-time.After(2 * time.Second):
		t.Fatal("an uninstalled daemon waited for idle instead of leaving")
	}
}

// Install records a brew source and every other install removes it, so there is only ever one
// source and two coexisting installs cannot take turns replacing each other's daemon
// (design.md section 9, report-never-restart).
func TestOnlyABrewInstallLeavesAnUpgradeSourceAndTheLastInstallWins(t *testing.T) {
	p := stagedHome(t)
	prefix, _ := brewLayout(t, map[string]string{"0.1.13": realGovernor(t)})
	brewLink(t, prefix, "0.1.13")
	brew := filepath.Join(prefix, "bin", "governor")
	record := filepath.Join(p.state, upgradeSourceFile)

	if code, out, errOut := execGovernor(t, brew, p, "install", "--no-daemon", "--no-probe", "--no-statusline"); code != 0 {
		t.Fatalf("brew install: exit %d\n%s\n%s", code, out, errOut)
	}
	t.Cleanup(func() { execGovernor(t, realGovernor(t), p, "uninstall", "--purge") })
	src, ok := readUpgradeSource(p.state)
	if want := filepath.Join(prefix, "opt", "governor", "bin", "governor"); !ok || src.Path != want {
		t.Fatalf("after a brew install the record is %+v (%v), want path %s", src, ok, want)
	}
	if strings.Join(src.InstallArgs, " ") != "--no-statusline" {
		t.Errorf("the record lost --no-statusline: %v", src.InstallArgs)
	}

	// A second, identical install is a no-op (CLAUDE.md: install is idempotent).
	before, _ := os.ReadFile(record)
	if code, out, _ := execGovernor(t, brew, p, "install", "--no-daemon", "--no-probe", "--no-statusline", "--verbose"); code != 0 ||
		!strings.Contains(out, "unchanged") {
		t.Fatalf("second install: exit %d\n%s", code, out)
	}
	if after, _ := os.ReadFile(record); !bytes.Equal(before, after) {
		t.Errorf("a second install rewrote the record:\n%s\n%s", before, after)
	}

	// A dev build installed over it: the daemon must stop following brew.
	if code, out, errOut := execGovernor(t, realGovernor(t), p, "install", "--no-daemon", "--no-probe"); code != 0 {
		t.Fatalf("dev install: exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Lstat(record); !os.IsNotExist(err) {
		t.Errorf("a non-brew install left the brew record in place (%v)", err)
	}
}

// Clause 1 and 5, end to end over a running daemon: `brew upgrade` and nothing else. The
// hooked binary and the daemon reach the new build with no `install` typed.
func TestABrewUpgradeNeedsNothingElse(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two binaries and runs a daemon")
	}
	p := stagedHome(t)
	t.Setenv(upgradeWatchEnv, "50ms")
	rebuilt := governorRebuilt(t)
	prefix, _ := brewLayout(t, map[string]string{"0.1.13": realGovernor(t), "0.1.14": rebuilt})
	brewLink(t, prefix, "0.1.13")
	brew := filepath.Join(prefix, "bin", "governor")

	if code, out, errOut := runRealBinary(t, brew, p, "install"); code != 0 {
		t.Fatalf("brew install: exit %d\n%s\n%s", code, out, errOut)
	}
	t.Cleanup(func() { runRealBinary(t, realGovernor(t), p, "uninstall", "--purge") })
	endpoint := "unix://" + filepath.Join(p.state, "sock")
	old, _ := digest(realGovernor(t))
	if got := daemonBuild(t, endpoint); got != old {
		t.Fatalf("the daemon is on %s before the upgrade, want %s", shortBuild(got), shortBuild(old))
	}

	brewLink(t, prefix, "0.1.14") // brew upgrade governor
	want, _ := digest(rebuilt)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if daemonAnswers(endpoint) && daemonBuild(t, endpoint) == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not follow brew upgrade within 30s\n%s", daemonLog(t, p))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got, err := digest(p.binary); err != nil || got != want {
		t.Errorf("the hooked binary is %s (%v), want the new build %s", shortBuild(got), err, shortBuild(want))
	}
	if !strings.Contains(daemonLog(t, p), "a newer build is installed at") {
		t.Errorf("the daemon log does not say why it was replaced\n%s", daemonLog(t, p))
	}
}

// Clause 4: `governor upgrade` does each route's upgrade.
func TestGovernorUpgradeRunsTheBrewBinaryWhenOneIsRecorded(t *testing.T) {
	p := stagedHome(t)
	out := filepath.Join(t.TempDir(), "args")
	brew := filepath.Join(t.TempDir(), "governor")
	mkdirAll(t, filepath.Dir(brew))
	if err := os.WriteFile(brew, []byte("#!/bin/sh\necho \"$@\" > "+out+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mkdirAll(t, p.state)
	b, _ := json.Marshal(upgradeSource{Path: brew, InstallArgs: []string{"--no-statusline"}})
	if err := os.WriteFile(filepath.Join(p.state, upgradeSourceFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := governor(t, "upgrade", "--no-probe"); code != 0 {
		t.Fatalf("upgrade: exit %d\n%s\n%s", code, stdout, stderr)
	}
	got, _ := os.ReadFile(out)
	if strings.TrimSpace(string(got)) != "install --no-statusline --no-probe" {
		t.Errorf("ran the brew binary with %q, want install, the recorded flags, then the caller's", got)
	}
}

func TestGovernorUpgradeOnTheInstallScriptRouteRerunsTheScript(t *testing.T) {
	p := stagedHome(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyExecutable(t, self, p.binary) // this binary IS the hooked one: the install.sh route
	saved := binaryVersion
	binaryVersion = "0.1.13"
	t.Cleanup(func() { binaryVersion = saved })

	out := filepath.Join(t.TempDir(), "args")
	script := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(script, []byte("echo \"$@\" > "+out+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(installScriptEnv, script)
	if code, stdout, stderr := governor(t, "upgrade", "--no-statusline"); code != 0 {
		t.Fatalf("upgrade: exit %d\n%s\n%s", code, stdout, stderr)
	}
	got, _ := os.ReadFile(out)
	if strings.TrimSpace(string(got)) != "--no-statusline" {
		t.Errorf("the install script got %q, want the caller's flags passed through", got)
	}
}

// syncBuffer is a bytes.Buffer a watcher goroutine can write while the test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
