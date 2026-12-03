package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The git copy of the plugin (GOV-B71, plugintree.go). These tests hold the committed files to
// the code that generates them, and run the committed shim against a release served from a
// local server.

func treePath(parts ...string) string {
	return filepath.Join(append([]string{"..", "..", pluginTreeDir}, parts...)...)
}

// newestRelease is the version of the newest CHANGELOG entry, which is what the shim downloads.
func newestRelease(t *testing.T) string {
	t.Helper()
	return strings.Join(find(t, readRepo(t, "CHANGELOG.md"), "CHANGELOG.md", `(?m)^## \[(\d+)\.(\d+)\.(\d+)\]`), ".")
}

// TestThePluginTreeIsGenerated: every file in plugin/ except the shim is generated, and a copy
// nobody regenerates is how the first drift survives. Set GOVERNOR_WRITE_PLUGIN_TREE=1 to
// rewrite them.
func TestThePluginTreeIsGenerated(t *testing.T) {
	hooks, err := treeHooks()
	if err != nil {
		t.Fatal(err)
	}
	mcp, err := treeMCP()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := treeManifest(newestRelease(t))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{
		filepath.Join(".claude-plugin", "plugin.json"):    manifest,
		filepath.Join("hooks", "hooks.json"):              hooks,
		".mcp.json":                                       mcp,
		filepath.Join("commands", commandFileName):        pluginCommand(),
		filepath.Join("skills", skillName, skillFileName): pluginSkill(),
	}
	for name, bytes := range want {
		path := treePath(name)
		if os.Getenv("GOVERNOR_WRITE_PLUGIN_TREE") == "1" {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, bytes, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v (GOVERNOR_WRITE_PLUGIN_TREE=1 go test -run TestThePluginTreeIsGenerated ./cmd/governor writes it)", name, err)
			continue
		}
		if string(got) != string(bytes) {
			t.Errorf("plugin/%s differs from what the code generates; rewrite it with "+
				"GOVERNOR_WRITE_PLUGIN_TREE=1 go test -run TestThePluginTreeIsGenerated ./cmd/governor", name)
		}
	}
}

// TestTheShimIsExecutableAndNotOnTheSpawnPath: git keeps the mode bit, and a shim that is not
// executable is a SessionStart hook that fails on every session. And no hook but SessionStart
// may run it: the gate's hot path is Go and only Go.
func TestTheShimIsExecutableAndNotOnTheSpawnPath(t *testing.T) {
	fi, err := os.Stat(treePath("bin", shimName))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("plugin/bin/%s is mode %v; it must be executable", shimName, fi.Mode().Perm())
	}
	// Tracked, and tracked as executable. A clone only has what git has: the root .gitignore's
	// bin/ once matched plugin/bin/ too, and the shim was then in no commit at all.
	if _, err := exec.LookPath("git"); err == nil {
		out, err := exec.Command("git", "ls-files", "-s", "--", treePath("bin", shimName)).Output()
		switch {
		case err != nil:
			t.Logf("git ls-files: %v; not a checkout, mode not checked", err)
		case len(out) == 0:
			t.Errorf("plugin/bin/%s is not tracked by git, so the marketplace copy has no shim "+
				"(check .gitignore: only the root /bin/ is a build artefact)", shimName)
		case !strings.HasPrefix(string(out), "100755"):
			t.Errorf("git records plugin/bin/%s as %q; a clone could not run it", shimName, strings.Fields(string(out))[0])
		}
	}

	raw, err := os.ReadFile(treePath("hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string } `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for event, entries := range doc.Hooks {
		for _, e := range entries {
			for _, h := range e.Hooks {
				usesShim := strings.Contains(h.Command, "CLAUDE_PLUGIN_ROOT")
				if event == "SessionStart" != usesShim {
					t.Errorf("%s runs %q; only SessionStart may run the shim, and every other hook "+
						"must run the downloaded binary through the guard", event, h.Command)
				}
				if event != "SessionStart" {
					if bin, _, ok := parseGuardedCommand(h.Command); !ok || bin != dataBinary {
						t.Errorf("%s runs %q, which is not the guard doctor can read", event, h.Command)
					}
				}
			}
		}
	}
}

// TestTheMarketplaceEntryIsTheGitCopy: the entry is a relative path to plugin/, so `claude
// plugin install` copies it with nothing run beforehand and nothing to accept in a terminal.
func TestTheMarketplaceEntryIsTheGitCopy(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".claude-plugin", "marketplace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Plugins []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("marketplace.json: %v (the source must be a plain path string)", err)
	}
	if len(m.Plugins) != 1 || m.Plugins[0].Source != "./"+pluginTreeDir {
		t.Fatalf("plugins = %+v; want one entry whose source is %q", m.Plugins, "./"+pluginTreeDir)
	}
}

// ---------------------------------------------------------------------------
// the shim, run for real
// ---------------------------------------------------------------------------

type shimEnv struct {
	home, root, data string
	bin              string
	version          string
	asset            string
	served           []byte
	server           *httptest.Server
	sumsOverride     string
	// mu guards what the server serves: the handler runs on the server's goroutines while a
	// test changes the release under it.
	mu sync.Mutex
}

// set changes what the release server serves.
func (e *shimEnv) set(f func(e *shimEnv)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f(e)
}

func releaseAsset() string { return "governor-" + runtime.GOOS + "-" + runtime.GOARCH }

// fakeBinary is a stand-in release binary: it prints its arguments, so a test can tell the
// shim handed the hook to it.
const fakeBinary = "#!/bin/sh\necho \"fake-governor $*\"\n"

func newShimEnv(t *testing.T) *shimEnv {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the shim is for macOS and Linux")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	dir := t.TempDir()
	e := &shimEnv{
		home:    filepath.Join(dir, "home"),
		root:    filepath.Join(dir, "home", ".claude", "plugins", "cache", marketplaceName, pluginName, "9.9.9"),
		data:    filepath.Join(dir, "home", ".claude", "plugins", "data", pluginName+"-"+marketplaceName),
		version: "9.9.9",
		asset:   releaseAsset(),
		served:  []byte(fakeBinary),
	}
	e.bin = filepath.Join(e.data, "bin", installedBinaryName)
	shim, err := os.ReadFile(treePath("bin", shimName))
	if err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(e.root, "bin", shimName), string(shim))
	if err := os.Chmod(filepath.Join(e.root, "bin", shimName), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(e.root, ".claude-plugin", "plugin.json"), `{"name": "build-governor", "version": "9.9.9"}`)

	e.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		switch r.URL.Path {
		case "/v" + e.version + "/checksums.txt":
			if e.sumsOverride != "" {
				fmt.Fprint(w, e.sumsOverride)
				return
			}
			sum := sha256.Sum256(e.served)
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), e.asset)
		case "/v" + e.version + "/" + e.asset:
			w.Write(e.served)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(e.server.Close)
	return e
}

// run invokes the shim the way Claude Code invokes the SessionStart hook: /bin/sh -c on the
// command string from hooks.json, with the plugin variables substituted.
func (e *shimEnv) run(t *testing.T, args ...string) (code int, stdout, stderr string, took time.Duration) {
	t.Helper()
	cmd := exec.Command(filepath.Join(e.root, "bin", shimName), args...)
	cmd.Env = []string{
		"HOME=" + e.home,
		"PATH=" + os.Getenv("PATH"),
		"CLAUDE_PLUGIN_ROOT=" + e.root,
		"CLAUDE_PLUGIN_DATA=" + e.data,
		"GOVERNOR_RELEASE_BASE=" + e.server.URL,
	}
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	took = time.Since(start)
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errb.String(), took
}

// waitFor polls for the detached download to finish: the lock directory goes away on every
// ending, success or failure.
func (e *shimEnv) waitFor(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(e.data, "fetch.lock")); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the background download did not finish in 15s")
}

func systemMessage(t *testing.T, stdout string) string {
	t.Helper()
	var m struct {
		SystemMessage string `json:"systemMessage"`
	}
	if err := json.Unmarshal([]byte(stdout), &m); err != nil {
		t.Fatalf("stdout is not one systemMessage object: %q (%v)", stdout, err)
	}
	return m.SystemMessage
}

// TestTheShimDownloadsVerifiesAndHandsOver is the route working: the first session is told it is
// not governed and returns at once, the binary lands verified, and the next session runs it.
func TestTheShimDownloadsVerifiesAndHandsOver(t *testing.T) {
	e := newShimEnv(t)

	code, stdout, _, took := e.run(t, "session", "start")
	if code != 0 {
		t.Fatalf("first session start exited %d", code)
	}
	if took > 2*time.Second {
		t.Errorf("first session start took %v; the download must not be waited on", took)
	}
	if msg := systemMessage(t, stdout); !strings.Contains(msg, "not governed") || !strings.Contains(msg, "v9.9.9") {
		t.Errorf("first-session notice is %q; it should say the session is not governed and which version is coming", msg)
	}

	e.waitFor(t)
	got, err := os.ReadFile(e.bin)
	if err != nil {
		t.Fatalf("no binary after the download: %v", err)
	}
	if string(got) != fakeBinary {
		t.Error("the installed binary is not the served one")
	}
	if v, _ := os.ReadFile(filepath.Join(e.data, "bin", "VERSION")); strings.TrimSpace(string(v)) != "9.9.9" {
		t.Errorf("VERSION is %q", v)
	}
	leftovers, _ := filepath.Glob(filepath.Join(e.data, "bin", ".*"))
	if len(leftovers) > 0 {
		t.Errorf("the download left %v behind", leftovers)
	}

	code, stdout, _, _ = e.run(t, "session", "start")
	if code != 0 || strings.TrimSpace(stdout) != "fake-governor session start" {
		t.Errorf("second session start: exit %d, stdout %q; want the hook handed to the binary", code, stdout)
	}
	// The slash command's path: passed through, no download.
	if code, stdout, _, _ = e.run(t, "status"); code != 0 || strings.TrimSpace(stdout) != "fake-governor status" {
		t.Errorf("governor status through the shim: exit %d, stdout %q", code, stdout)
	}
}

// TestTheShimInstallsNothingItCannotVerify covers the three ways a download goes wrong. Each one
// leaves no binary, exits 0, and is reported to the person at the next session start.
func TestTheShimInstallsNothingItCannotVerify(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(e *shimEnv)
		says   string
	}{
		{"a checksum that does not match", func(e *shimEnv) {
			e.served = []byte("#!/bin/sh\necho tampered\n")
			e.sumsOverride = strings.Repeat("0", 64) + "  " + e.asset + "\n"
		}, "checksum mismatch"},
		{"a checksums.txt with no line for this platform", func(e *shimEnv) { e.sumsOverride = strings.Repeat("0", 64) + "  governor-plan9-mips\n" }, "has no line for"},
		{"a release that is not there", func(e *shimEnv) { e.version = "0.0.404" }, "could not download"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newShimEnv(t)
			e.set(tc.break_)
			if code, _, _, _ := e.run(t, "session", "start"); code != 0 {
				t.Fatalf("exit %d", code)
			}
			e.waitFor(t)
			if _, err := os.Stat(e.bin); !os.IsNotExist(err) {
				t.Fatalf("a binary was installed from a download that failed verification")
			}
			leftovers, _ := filepath.Glob(filepath.Join(e.data, "bin", ".*"))
			if len(leftovers) > 0 {
				t.Errorf("the failed download left %v behind", leftovers)
			}
			code, stdout, _, _ := e.run(t, "session", "start")
			if code != 0 {
				t.Fatalf("second session start exited %d", code)
			}
			if msg := systemMessage(t, stdout); !strings.Contains(msg, tc.says) || !strings.Contains(msg, "not governed") {
				t.Errorf("notice after the failure is %q; want it to contain %q", msg, tc.says)
			}
			e.waitFor(t)
		})
	}
}

// TestTheShimRunsTheInstalledBinaryWhenThereIsOne: on a machine that also ran `governor
// install`, the plugin's hooks run install's binary through a link and nothing is downloaded,
// so the daemon, the status line and the hooks are one binary.
func TestTheShimRunsTheInstalledBinaryWhenThereIsOne(t *testing.T) {
	e := newShimEnv(t)
	installed := filepath.Join(e.home, ".claude", "skills", pluginName, "bin", installedBinaryName)
	writeFileT(t, installed, "#!/bin/sh\necho \"installed-governor $*\"\n")
	if err := os.Chmod(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	e.set(func(e *shimEnv) { e.version = "0.0.404" }) // any download attempt would fail and say so

	code, stdout, _, _ := e.run(t, "session", "start")
	if code != 0 || strings.TrimSpace(stdout) != "installed-governor session start" {
		t.Fatalf("exit %d, stdout %q; want the installed binary to take the hook", code, stdout)
	}
	if target, err := os.Readlink(e.bin); err != nil || target != installed {
		t.Errorf("%s is not a link to the installed binary (%q, %v)", e.bin, target, err)
	}
	if _, err := os.Stat(filepath.Join(e.data, "fetch.err")); !os.IsNotExist(err) {
		t.Error("a download was attempted although an installed binary was there")
	}

	// `governor uninstall` removes the tree; the dangling link must not be mistaken for a binary.
	if err := os.RemoveAll(filepath.Join(e.home, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	e.set(func(e *shimEnv) { e.version = "9.9.9" })
	code, stdout, _, _ = e.run(t, "session", "start")
	if code != 0 || !strings.Contains(systemMessage(t, stdout), "downloading") {
		t.Fatalf("after uninstall: exit %d, stdout %q; want a download to start", code, stdout)
	}
	e.waitFor(t)
	if got, _ := os.ReadFile(e.bin); string(got) != fakeBinary {
		t.Error("the dangling link was not replaced by the download")
	}
}
