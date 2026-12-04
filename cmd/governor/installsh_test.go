package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Tests for install.sh (GOV-21, design.md section 13.2).
//
// The bootstrap is the first thing a stranger runs, and it is the one piece of this story
// that is not Go. Its two jobs are to name the right artefact for the host and to hand off
// to `governor install` — and the failure mode of getting the first wrong is a download that
// succeeds and a binary that cannot execute, reported three steps later as something that
// looks like a corrupt file rather than an unsupported platform.
//
// `uname` and `curl` are stubbed on PATH rather than mocked in the script, so what runs is
// the shipped file with nothing conditional compiled into it for testing.

// stubPATH builds a directory of stub executables and returns a PATH with it in front.
func stubPATH(t *testing.T, stubs map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range stubs {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
	}
	return dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// checksumsMode says what the fake release serves as checksums.txt.
type checksumsMode int

const (
	checksumsGood     checksumsMode = iota // the served artefact's real digest
	checksumsMismatch                      // a well-formed line with someone else's digest
	checksumsMissing                       // 404, as a release without the file would
	checksumsNoLine                        // a file that lists the other artefacts only
)

// installShRun is one run of the real install.sh against a fake release.
type installShRun struct {
	unameS, unameM string
	script         string        // the served "binary"
	checksums      checksumsMode // what checksums.txt holds
	version        string        // GOVERNOR_VERSION, or "" for the default
	path           string        // PATH, or "" for the stubbed uname in front of the real one
}

type installShResult struct {
	code           int
	stdout, stderr string
	home           string   // the run's HOME, where the served stub leaves its marker
	requested      []string // every path the fake release was asked for, in order
}

// ran says whether the downloaded binary was executed at all, by `version` or `install`.
// The served stubs append to $HOME/ran on every invocation.
func (r installShResult) ran() bool {
	_, err := os.Stat(filepath.Join(r.home, "ran"))
	return err == nil
}

// runInstallSh runs the real install.sh with a stubbed uname and a served artefact, and the
// artefact's real digest in checksums.txt.
func runInstallSh(t *testing.T, unameS, unameM, script string) (int, string, string) {
	t.Helper()
	r := runInstallShWith(t, installShRun{unameS: unameS, unameM: unameM, script: script})
	return r.code, r.stdout, r.stderr
}

// runInstallShWith runs the real install.sh against a fake release served over TLS.
//
// The artefact is served over HTTPS by the test rather than stubbed into curl, so the
// script's actual download path runs — including its "did we get an empty file" check, and
// its fetch of checksums.txt through the same GOVERNOR_BASE_URL.
func runInstallShWith(t *testing.T, o installShRun) installShResult {
	t.Helper()

	sum := sha256.Sum256([]byte(o.script))
	digest := hex.EncodeToString(sum[:])
	var mu sync.Mutex
	var requested []string

	// The served "binary" is a shell script that records the arguments it was handed. That
	// is the whole assertion for the handoff: install.sh must exec the downloaded file with
	// `install`, and must have proved it runs first.
	served := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		if path.Base(r.URL.Path) != "checksums.txt" {
			fmt.Fprint(w, o.script)
			return
		}
		// Every artefact in a real release is a different file; here all four are the
		// same bytes, so one digest serves every name. sha256sum's own format: two spaces.
		names := []string{"governor-darwin-amd64", "governor-darwin-arm64", "governor-linux-amd64", "governor-linux-arm64"}
		switch o.checksums {
		case checksumsMissing:
			http.NotFound(w, r)
		case checksumsMismatch:
			for _, n := range names {
				fmt.Fprintf(w, "%s  %s\n", strings.Repeat("ab", 32), n)
			}
		case checksumsNoLine:
			fmt.Fprintf(w, "%s  governor-plan9-mips\n", digest)
		default:
			for _, n := range names {
				fmt.Fprintf(w, "%s  %s\n", digest, n)
			}
		}
	}))
	t.Cleanup(served.Close)

	// TLS, and with the test's own certificate trusted rather than with verification turned
	// off. install.sh passes `--proto '=https'` to curl, and that is a property worth
	// keeping: it is the flag that stops a redirect or a mangled base URL downgrading the
	// download of an executable to plaintext. A test that served plain HTTP would have to
	// weaken the script to pass, which is the tail wagging the dog.
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	block, err := certPEM(served.Certificate().Raw)
	if err != nil {
		t.Fatalf("encode test certificate: %v", err)
	}
	if err := os.WriteFile(caFile, block, 0o600); err != nil {
		t.Fatalf("write test certificate: %v", err)
	}

	pathEnv := o.path
	if pathEnv == "" {
		pathEnv = stubPATH(t, map[string]string{"uname": unameStub(o.unameS, o.unameM)})
	}
	home := t.TempDir()
	cmd := exec.Command("sh", filepath.Join("..", "..", "install.sh"))
	cmd.Env = append(os.Environ(),
		"PATH="+pathEnv,
		"GOVERNOR_BASE_URL="+served.URL,
		"GOVERNOR_VERSION="+o.version,
		"HOME="+home,
		"CURL_CA_BUNDLE="+caFile,
		"SSL_CERT_FILE="+caFile,
	)
	if o.version == "" {
		// Unset rather than empty, so the script's own default is what runs.
		cmd.Env = withoutEnv(cmd.Env, "GOVERNOR_VERSION")
	}
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run install.sh: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	return installShResult{code, stdout.String(), stderr.String(), home, append([]string(nil), requested...)}
}

func unameStub(s, m string) string {
	return fmt.Sprintf(`case "$1" in -s) echo %q ;; -m) echo %q ;; esac`, s, m)
}

// withoutEnv drops every entry for key, so the last one set does not have to win.
func withoutEnv(env []string, key string) []string {
	var out []string
	for _, e := range env {
		if !strings.HasPrefix(e, key+"=") {
			out = append(out, e)
		}
	}
	return out
}

// certPEM renders a DER certificate as the PEM file curl and wget want.
func certPEM(der []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// recordingGovernor is a stand-in for the release binary. It answers `version` so the
// script's "does it run" check passes, and echoes whatever else it is given.
const recordingGovernor = `#!/bin/sh
echo "$*" >> "$HOME/ran"
case "$1" in
version) echo "governor 0.0.0-stub"; exit 0 ;;
esac
echo "HANDOFF: $*"
`

// install.sh names the right artefact for each of the four supported targets.
//
// design.md section 13.5: macOS and Linux, arm64 and amd64. The aliases matter as much as
// the canonical names — `uname -m` says x86_64 on most Linux distributions and aarch64 on
// several arm ones, and a table that only knew amd64 and arm64 would reject the majority of
// real Linux machines.
func TestInstallShNamesTheRightArtefact(t *testing.T) {
	for _, tc := range []struct{ unameS, unameM, want string }{
		{"Darwin", "arm64", "governor-darwin-arm64"},
		{"Darwin", "x86_64", "governor-darwin-amd64"},
		{"Linux", "x86_64", "governor-linux-amd64"},
		{"Linux", "amd64", "governor-linux-amd64"},
		{"Linux", "aarch64", "governor-linux-arm64"},
		{"Linux", "arm64", "governor-linux-arm64"},
	} {
		t.Run(tc.unameS+"/"+tc.unameM, func(t *testing.T) {
			code, stdout, stderr := runInstallSh(t, tc.unameS, tc.unameM, recordingGovernor)
			if code != 0 {
				t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			if !strings.Contains(stdout, tc.want) {
				t.Errorf("did not download %s:\n%s", tc.want, stdout)
			}
		})
	}
}

// install.sh hands off to `governor install` and does nothing to the machine itself.
//
// The division of labour is the point: everything that touches settings.json or writes a
// plugin lives in the binary, where the byte-identical uninstall test covers it. A shell
// script that also edited the user's configuration would be a second implementation of the
// one thing that must not go wrong, and an untested one.
func TestInstallShHandsOffToGovernorInstall(t *testing.T) {
	code, stdout, stderr := runInstallSh(t, "Darwin", "arm64", recordingGovernor)
	if code != 0 {
		t.Fatalf("exit %d\nstderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, "HANDOFF: install") {
		t.Errorf("install.sh did not run `governor install`:\n%s", stdout)
	}
}

// An unsupported host is named, not guessed at.
func TestInstallShRefusesAnUnsupportedHost(t *testing.T) {
	for _, tc := range []struct{ unameS, unameM, want string }{
		{"MINGW64_NT-10.0", "x86_64", "unsupported operating system"},
		{"Linux", "riscv64", "unsupported architecture"},
	} {
		t.Run(tc.unameS+"/"+tc.unameM, func(t *testing.T) {
			code, _, stderr := runInstallSh(t, tc.unameS, tc.unameM, recordingGovernor)
			if code == 0 {
				t.Error("exit 0 on an unsupported host")
			}
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr does not say %q:\n%s", tc.want, stderr)
			}
		})
	}
}

// A binary that does not run on this machine is caught before anything is installed.
//
// This is what turns "wrong architecture" into one line about the download instead of a
// half-finished install. The stub here exits non-zero for `version`, which is what a binary
// for another architecture does — modulo the shell's own message about it.
func TestInstallShChecksTheBinaryRunsFirst(t *testing.T) {
	code, stdout, stderr := runInstallSh(t, "Darwin", "arm64", "#!/bin/sh\nexit 1\n")
	if code == 0 {
		t.Error("exit 0 with a binary that does not run")
	}
	if !strings.Contains(stderr, "does not run on this machine") {
		t.Errorf("stderr does not name the problem:\n%s", stderr)
	}
	if strings.Contains(stdout, "HANDOFF") {
		t.Error("install.sh handed off to a binary it could not run")
	}
}

// ---------------------------------------------------------------------------------------
// GOV-B74: install.sh checks the download against the release's checksums.txt.
// ---------------------------------------------------------------------------------------

// A download whose digest is the listed one is verified and installed, and checksums.txt came
// from the same release, through the same GOVERNOR_BASE_URL, as the binary.
func TestInstallShVerifiesAGoodChecksum(t *testing.T) {
	for _, tc := range []struct{ version, dir string }{
		{"", "/latest/download/"},
		{"v1.2.3", "/download/v1.2.3/"},
	} {
		t.Run("version="+tc.version, func(t *testing.T) {
			r := runInstallShWith(t, installShRun{unameS: "Darwin", unameM: "arm64", script: recordingGovernor, version: tc.version})
			if r.code != 0 {
				t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
			}
			if !strings.Contains(r.stdout, "Verified governor-darwin-arm64") || !strings.Contains(r.stdout, "HANDOFF: install") {
				t.Errorf("a good checksum did not verify and hand off:\n%s", r.stdout)
			}
			want := []string{tc.dir + "governor-darwin-arm64", tc.dir + "checksums.txt"}
			if strings.Join(r.requested, " ") != strings.Join(want, " ") {
				t.Errorf("requested %v, want %v: the binary and its digest must come from one release", r.requested, want)
			}
		})
	}
}

// A mismatched digest, a missing checksums.txt and a checksums.txt with no line for this
// artefact are each refused in one line, and the download is NEVER EXECUTED: not by install,
// and not by the "does it run" check either, which runs it too.
func TestInstallShRefusesAnUnverifiedBinary(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode checksumsMode
		want string
	}{
		{"mismatch", checksumsMismatch, "checksum mismatch for governor-darwin-arm64"},
		{"missing", checksumsMissing, "could not download"},
		{"no line", checksumsNoLine, "has no line for governor-darwin-arm64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runInstallShWith(t, installShRun{unameS: "Darwin", unameM: "arm64", script: recordingGovernor, checksums: tc.mode})
			if r.code == 0 {
				t.Fatalf("exit 0 with %s:\n%s", tc.name, r.stdout)
			}
			if !strings.Contains(r.stderr, tc.want) || !strings.Contains(r.stderr, "Not running it.") {
				t.Errorf("stderr does not say %q and that it will not run it:\n%s", tc.want, r.stderr)
			}
			if n := strings.Count(strings.TrimSpace(r.stderr), "\n"); n != 0 {
				t.Errorf("the refusal is %d lines, want one:\n%s", n+1, r.stderr)
			}
			if r.ran() {
				t.Error("install.sh executed a binary it could not verify")
			}
		})
	}
}

// With neither sha256sum nor shasum, install.sh says it cannot verify and what to install,
// and stops. It does not download and run the binary unchecked.
//
// PATH holds only a stubbed uname, so neither hashing tool can be found however the host is
// set up. The refusal comes before any download, so nothing else is needed.
func TestInstallShRefusesWithoutAHashTool(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte("#!/bin/sh\n"+unameStub("Darwin", "arm64")), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runInstallShWith(t, installShRun{unameS: "Darwin", unameM: "arm64", script: recordingGovernor, path: dir})
	if r.code == 0 {
		t.Fatalf("exit 0 with no hashing tool:\n%s", r.stdout)
	}
	for _, want := range []string{"cannot verify", "sha256sum", "shasum", "Install"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr does not say %q:\n%s", want, r.stderr)
		}
	}
	if len(r.requested) != 0 || r.ran() {
		t.Errorf("downloaded %v (ran=%v) with nothing to verify it with", r.requested, r.ran())
	}
}

// The line release.yml rewrites is still there, in the shape its sed expects. If it moved,
// the release's own install.sh would silently fall back to latest and reopen the race.
func TestInstallShKeepsTheVersionLineReleaseRewrites(t *testing.T) {
	body := readRepo(t, "install.sh")
	if strings.Count(body, `VERSION="${GOVERNOR_VERSION:-latest}"`) != 1 {
		t.Fatal(`install.sh must carry exactly one VERSION="${GOVERNOR_VERSION:-latest}" line; release.yml stamps the tag into it`)
	}
	wf := readRepo(t, ".github/workflows/release.yml")
	if !strings.Contains(wf, `VERSION="\${GOVERNOR_VERSION:-latest}"`) || !strings.Contains(wf, "dist/install.sh") {
		t.Error("release.yml no longer stamps the tag into the install.sh it attaches")
	}
}
