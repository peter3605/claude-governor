package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// AN UPGRADE IS ONE STEP ON EVERY ROUTE (GOV-B72, design.md sections 9 and 13.4).
//
// Before this, `brew upgrade governor` replaced /opt/homebrew/bin/governor and nothing else:
// the hooked copy and the daemon stayed on the old build until the user typed the brew
// binary's full path followed by `install`. The formula cannot do it for them. Measured
// 2026-12-03 on Homebrew 7.0.18 with a throwaway formula (design.md 13.4): post_install runs
// with HOME pointed at a temporary directory, and with the real home resolved from the
// password database the sandbox refuses both a write under ~/.claude and a connect(2) to the
// daemon's socket (EPERM). A child it spawns can start, and by macOS's documented rule runs
// under the same sandbox (not separately measured).
//
// So the daemon follows instead. `governor install` records, in the state directory, the one
// path it was installed from when that path is a Homebrew keg, spelled as brew's stable
// opt/ link so it names whatever brew installs next. The daemon looks at that path every
// binaryWatchInterval, and once its bytes differ from the build the daemon is running, and the
// machine is idle (idleForUpgrade), it runs `<that path> install --no-probe` detached. That
// install replaces the hooked copy and restarts the daemon exactly as a hand-typed one would.
//
// WHY THIS DOES NOT REOPEN REPORT-NEVER-RESTART (section 9). That decision stood on two
// reasons, and neither applies:
//
//   - Two coexisting installs killing each other's daemon in turn. There is ONE recorded
//     source, and every install that is not from a brew keg removes it. A dev build installed
//     over a brew install therefore stops the daemon following brew; a brew install over a
//     dev build makes it follow brew. Whichever installed last wins, and nothing flips back,
//     because the follower only ever moves toward the recorded path, and after it has run the
//     two digests are equal.
//   - The lazy-start cooldown. The follower never involves the gate or lazystart.go: install
//     stops the old daemon and starts the new one itself (startDaemon).

// upgradeSourceFile is the record, in the state directory. Uninstall removes it (stateFiles).
const upgradeSourceFile = "upgrade-source.json"

// upgradeWatchEnv shortens the follower's interval for one daemon. TEST SURFACE ONLY, like
// GOVERNOR_RUNQUEUE_MAX: the shipped product never sets it, and an unset or unparseable value
// leaves binaryWatchInterval in force.
const upgradeWatchEnv = "GOVERNOR_UPGRADE_WATCH"

// upgradeSource is what install recorded.
type upgradeSource struct {
	// Path is brew's stable link to the formula's binary, <prefix>/opt/governor/bin/governor.
	Path string `json:"path"`
	// InstallArgs are the install flags that must be repeated for the upgrade to install the
	// same thing the user asked for. Today that is only --no-statusline: an upgrade that
	// quietly took over a status line the user had said they would place themselves would be a
	// settings.json change nobody asked for.
	InstallArgs []string `json:"install_args,omitempty"`
	// RecordedAt is when install wrote this, for a person reading the file.
	RecordedAt string `json:"recorded_at,omitempty"`
}

// brewStablePath maps a binary inside a Homebrew keg to brew's stable opt/ link for it.
//
// A keg binary is <prefix>/Cellar/governor/<version>/bin/governor. The version directory is
// replaced on every upgrade, so recording it would name the build being upgraded FROM. The
// opt/ link is repointed by brew at the new keg, which is the whole point. The link must
// resolve to this very file right now, or the layout is not the one assumed and nothing is
// recorded.
func brewStablePath(self string) (string, bool) {
	real, err := filepath.EvalSymlinks(self)
	if err != nil {
		return "", false
	}
	bin := filepath.Dir(real)
	keg := filepath.Dir(bin)
	formula := filepath.Dir(keg)
	cellar := filepath.Dir(formula)
	if filepath.Base(real) != installedBinaryName || filepath.Base(bin) != "bin" ||
		filepath.Base(formula) != "governor" || filepath.Base(cellar) != "Cellar" {
		return "", false
	}
	stable := filepath.Join(filepath.Dir(cellar), "opt", "governor", "bin", installedBinaryName)
	if !sameFile(stable, real) {
		return "", false
	}
	return stable, true
}

// readUpgradeSource reads the record. Anything unreadable is "no record": the follower then
// does nothing, which is the behaviour every release before this one had.
func readUpgradeSource(state string) (upgradeSource, bool) {
	b, err := os.ReadFile(filepath.Join(state, upgradeSourceFile))
	if err != nil {
		return upgradeSource{}, false
	}
	var s upgradeSource
	if json.Unmarshal(b, &s) != nil || s.Path == "" || !filepath.IsAbs(s.Path) {
		return upgradeSource{}, false
	}
	return s, true
}

// recordUpgradeSource is install's half: record a brew source, or remove a record this
// install does not come from. It never fails the install, because an install that cannot
// write this file is still a working install that upgrades the old way.
func (in *installer) recordUpgradeSource(self string, noStatusline bool) {
	path := filepath.Join(in.p.state, upgradeSourceFile)
	stable, brew := brewStablePath(self)
	if !brew {
		if _, err := os.Lstat(path); err != nil {
			return
		}
		if err := os.Remove(path); err != nil {
			in.record(path, "skipped", err.Error())
			return
		}
		in.record(path, "removed", "this install is not from Homebrew, so the daemon no longer follows brew upgrade")
		return
	}
	want := upgradeSource{Path: stable}
	if noStatusline {
		want.InstallArgs = []string{"--no-statusline"}
	}
	if have, ok := readUpgradeSource(in.p.state); ok && have.Path == want.Path &&
		strings.Join(have.InstallArgs, " ") == strings.Join(want.InstallArgs, " ") {
		in.record(path, "unchanged", "the daemon follows brew upgrade from "+stable)
		return
	}
	want.RecordedAt = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.MarshalIndent(want, "", "  ")
	if err := os.MkdirAll(in.p.state, 0o700); err != nil {
		in.record(path, "skipped", err.Error())
		return
	}
	if err := writeAtomic(path, append(b, '\n')); err != nil {
		in.record(path, "skipped", err.Error())
		return
	}
	in.record(path, "created", "the daemon follows brew upgrade from "+stable)
}

// upgradeFollower is the daemon's half. tick is called every interval from one goroutine.
type upgradeFollower struct {
	state string
	// build is the digest of the binary this daemon is running (thisBuild).
	build string
	// idle reports whether the daemon may be replaced now, and if not, why not.
	idle func() (bool, string)
	// run starts the install. It returns once the install has been started, not finished:
	// the install's last act is to stop this process.
	run func(upgradeSource) error
	log io.Writer

	// seen is the newer digest observed on the previous tick. A digest must be seen on two
	// ticks in a row before it is acted on, so a brew upgrade caught mid-link is not run.
	seen string
	// tried is the digest an install was last started for. It is never retried by this
	// daemon: an install that failed would fail the same way every ten seconds, and a
	// person needs to see the first failure in the log, not ten thousand copies of it.
	tried string
	// waiting is the reason last logged for not replacing yet, so it is logged once per
	// reason rather than once per tick.
	waiting string
}

func (f *upgradeFollower) tick() {
	src, ok := readUpgradeSource(f.state)
	if !ok {
		f.seen, f.waiting = "", ""
		return
	}
	got, err := digest(src.Path)
	if err != nil || got == f.build {
		// Unreadable is not newer: brew may be between unlink and link.
		f.seen, f.waiting = "", ""
		return
	}
	if got == f.tried {
		return
	}
	if got != f.seen {
		f.seen = got
		return
	}
	if ok, why := f.idle(); !ok {
		if why != f.waiting {
			fmt.Fprintf(f.log, "governor daemon: a newer build is installed at %s (%s); replacing myself once %s\n",
				src.Path, shortBuild(got), why)
			f.waiting = why
		}
		return
	}
	f.tried, f.waiting = got, ""
	fmt.Fprintf(f.log, "governor daemon: a newer build is installed at %s (%s) and nothing is held or waiting: running %s install\n",
		src.Path, shortBuild(got), src.Path)
	if err := f.run(src); err != nil {
		fmt.Fprintf(f.log, "governor daemon: could not start %s install: %v; run governor upgrade\n", src.Path, err)
	}
}

// followUpgrades ticks f until ctx ends.
func followUpgrades(ctx context.Context, interval time.Duration, f *upgradeFollower) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.tick()
		}
	}
}

// upgradeInstallArgs is the command line the follower runs. --no-probe because nobody asked
// for this install to peg the CPU for four seconds: the probe measures b_max, which does not
// change with the binary, and the stored value is kept (calibrate.go).
func upgradeInstallArgs(src upgradeSource) []string {
	return append([]string{"install", "--no-probe"}, src.InstallArgs...)
}

// startUpgradeInstall runs the install detached, its output appended to the daemon log. It
// is detached for the reason the daemon itself is (startDaemon): the install's last act is to
// stop this process, and it must outlive that.
func startUpgradeInstall(state string) func(upgradeSource) error {
	return func(src upgradeSource) error {
		logPath := filepath.Join(state, daemonLogFile)
		logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer logFile.Close()
		cmd := exec.Command(src.Path, upgradeInstallArgs(src)...)
		cmd.Stdin = nil
		cmd.Stdout, cmd.Stderr = logFile, logFile
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
}

// upgradeWatchInterval is binaryWatchInterval unless a test has shortened it.
func upgradeWatchInterval() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(upgradeWatchEnv))); err == nil && d > 0 {
		return d
	}
	return binaryWatchInterval
}

// idleForUpgrade is when a daemon may replace itself (GOV-B72 clause 2): no lease held,
// nothing parked, and no manual override in force.
//
// Overrides are waited out rather than carried over or dropped. Every one of them expires
// (section 9.1 caps a pin or pause at a day, and a boost reverts), and none survives a restart
// by design (override.go), so replacing the daemon under one would end it early without the
// person who set it being told. Waiting means a self-replacement never drops anything, and the
// cost is an upgrade that lands up to the remaining length of an override later.
func (d *daemon) idleForUpgrade() (bool, string) {
	snap := d.table.Snapshot()
	if snap.InUse > 0 {
		return false, fmt.Sprintf("no lease is held (%d now)", snap.InUse)
	}
	if n := d.waits.len(); n > 0 {
		return false, fmt.Sprintf("nothing is waiting (%d now)", n)
	}
	if st := d.overrides.state(); st.Paused {
		return false, "the pause ends"
	} else if st.pinned() {
		return false, "the pinned limit ends"
	}
	now := time.Now()
	for _, s := range snap.Sessions {
		if !s.BoostedUntil.IsZero() && now.Before(s.BoostedUntil) {
			return false, "the boost on session " + s.ID + " ends"
		}
	}
	return true, ""
}

// ---------------------------------------------------------------------------
// governor upgrade
// ---------------------------------------------------------------------------

// installScriptURL is the documented one-liner's script (README, install.sh's own header): the
// latest release's own copy, pinned to that release (GOV-B74).
const installScriptURL = "https://github.com/peter3605/claude-governor/releases/latest/download/install.sh"

// installScriptEnv points `governor upgrade` at a local install script instead of fetching
// installScriptURL. TEST SURFACE ONLY, for the same reason as upgradeWatchEnv.
const installScriptEnv = "GOVERNOR_INSTALL_SCRIPT"

// runUpgrade is `governor upgrade`, the one command the stale-daemon status line and doctor's
// build check name (GOV-B72 clause 4). It works out the install route and does that route's
// upgrade:
//
//   - Homebrew (a recorded source): run the brew binary's install. After `brew upgrade` that is
//     the new build; with nothing new it replaces a stale daemon, as install always has.
//   - The marketplace plugin alone: the plugin replaces its own binary, and the daemon exits
//     when it is replaced (binarywatch.go). What is left is a daemon that has not yet: stop it,
//     and the next spawn's gate starts the plugin's binary.
//   - A binary other than the hooked one (a fresh build, a downloaded release): install it.
//   - The install.sh route: run the one-liner again, which is a complete upgrade (clause 3).
func runUpgrade(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprintln(stdout, "usage: governor upgrade [install flags]")
			fmt.Fprintln(stdout, "Upgrade the hooks and the daemon to the newest installed governor, by whichever route installed it.")
			return 0
		}
	}
	p, err := resolvePaths()
	if err != nil {
		fmt.Fprintf(stderr, "governor upgrade: %v\n", err)
		return 1
	}
	if src, ok := readUpgradeSource(p.state); ok {
		if _, err := os.Stat(src.Path); err == nil {
			fmt.Fprintf(stdout, "governor upgrade: installed from Homebrew; running %s install\n", src.Path)
			return runChild(src.Path, append(append([]string{"install"}, src.InstallArgs...), args...), stdout, stderr)
		}
		fmt.Fprintf(stderr, "governor upgrade: the Homebrew binary %s is gone; reinstalling with this one\n", src.Path)
	}
	if _, ok := ourGitCopy(p.home); ok {
		if _, err := os.Stat(p.binary); err != nil {
			fmt.Fprintln(stdout, "governor upgrade: installed as a Claude Code plugin. Update it with:")
			fmt.Fprintln(stdout, "  claude plugin update build-governor")
			fmt.Fprintln(stdout, "The daemon follows the plugin's binary on its own; stopping it now so the next spawn starts the current one.")
			stopDaemon(p, "upgrade", stdout, stderr)
			return 0
		}
	}
	self, err := selfPath()
	if err != nil {
		fmt.Fprintf(stderr, "governor upgrade: %v\n", err)
		return 1
	}
	if same, _ := sameContent(self, p.binary); !same || binaryVersion == "0.0.0-dev" {
		// A development build never fetches a release: that would be a downgrade.
		return runInstall(args, stdout, stderr)
	}
	return runInstallScript(args, stdout, stderr)
}

// runInstallScript runs the install one-liner, passing args through to install as
// install.sh does (`sh -s -- <args>`).
func runInstallScript(args []string, stdout, stderr io.Writer) int {
	script := strings.TrimSpace(os.Getenv(installScriptEnv))
	var cmd *exec.Cmd
	if script != "" {
		cmd = exec.Command("sh", append([]string{script}, args...)...)
	} else {
		fmt.Fprintf(stdout, "governor upgrade: running the install script from %s\n", installScriptURL)
		line := "curl -fsSL --proto '=https' --tlsv1.2 " + installScriptURL + " | sh -s --"
		for _, a := range args {
			line += " '" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		cmd = exec.Command("sh", "-c", line)
	}
	return runCmd(cmd, stdout, stderr)
}

func runChild(bin string, args []string, stdout, stderr io.Writer) int {
	return runCmd(exec.Command(bin, args...), stdout, stderr)
}

func runCmd(cmd *exec.Cmd, stdout, stderr io.Writer) int {
	cmd.Stdin = os.Stdin
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Fprintf(stderr, "governor upgrade: %v\n", err)
		return 1
	}
	return 0
}
