// Package entrypoint hosts the hermetic test for the container-bootstrap web-UI launch guard
// (quickstart.sh, Phase 5 / C0). web/internal/server/lint_test.go's no-shell lint now walks the
// WHOLE module, so this file is no longer "outside the scanned set"; instead it is NARROWLY
// EXEMPTED by path (isExemptFromShellLint) so that running the real guard via
// `exec.Command("bash", ...)` here does not trip the shell lint. The exemption scopes ONLY the
// shell class — the mutating-af and tmux-input classes still apply here. There is no production
// code in this package; it exists to make the IFF-available launch contract CI-visible.
package entrypoint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory-web/internal/rendezvous"
)

const (
	guardStart = "# >>> phase5 webui launch guard >>>"
	guardEnd   = "# <<< phase5 webui launch guard <<<"
)

// repoRoot walks up from the package dir (the test's CWD) to the directory that holds quickstart.sh.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "quickstart.sh")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("could not locate quickstart.sh by walking up from %q", dir)
	return ""
}

// extractGuard slices the real guard block out of quickstart.sh by its sentinel markers, so the
// test exercises the byte-exact shell that ships (not a copy that could drift).
func extractGuard(t *testing.T, script string) string {
	t.Helper()
	i := strings.Index(script, guardStart)
	j := strings.Index(script, guardEnd)
	if i < 0 || j < 0 || j < i {
		t.Fatalf("guard sentinels not found in quickstart.sh (start=%d end=%d)", i, j)
	}
	return script[i+len(guardStart) : j]
}

// shippedLogRedirect is the guard's one redirection of the console's output. Left in place, every run
// of the guard would truncate the host's log.
const shippedLogRedirect = ">/tmp/webui.log"

// runGuard executes the extracted guard under quickstart's own error posture (set -euo pipefail),
// with HOME pointed at homeDir and no-op log shims, then prints a trailing sentinel that appears in
// output ONLY if control flowed past the guard. The guard's redirection is pointed at a per-test log,
// whose path is returned with the combined output and the run error.
func runGuard(t *testing.T, guard, homeDir string) (string, string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not available: %v", err)
	}
	if n := strings.Count(guard, shippedLogRedirect); n != 1 {
		t.Fatalf("the guard holds %d copies of %q, want exactly 1: a changed redirection would escape the test-owned log", n, shippedLogRedirect)
	}
	logPath := filepath.Join(t.TempDir(), "webui.log")
	guard = strings.Replace(guard, shippedLogRedirect, ">"+strconv.Quote(logPath), 1)
	script := "set -euo pipefail\n" +
		"log_info() { echo \"INFO: $*\"; }\n" +
		"log_success() { echo \"SUCCESS: $*\"; }\n" +
		"log_warn() { echo \"WARN: $*\"; }\n" +
		guard + "\n" +
		"echo PAST_GUARD_SENTINEL\n"
	cmd := exec.Command("bash", "-c", script)
	// Minimal, hermetic environment: HOME drives the guard's binary path; PATH lets bash resolve
	// any externals. AF_ROOT pins the guard's rendezvous-file root ("${AF_ROOT:-$PWD}/.runtime/...")
	// to the test's temp HOME, so the launch-branch poll stays inside the hermetic sandbox and never
	// touches $PWD (the repo tree). The real $HOME is deliberately NOT inherited.
	cmd.Env = []string{"HOME=" + homeDir, "AF_ROOT=" + homeDir, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	return string(out), logPath, err
}

// TestEntrypoint_WebuiAbsent_NoOp — AC #2. With no webui binary under $HOME/.local/bin, the real
// quickstart.sh guard takes its else-branch (skip silently), control flows past it, and nothing
// aborts (exit 0). Hermetic: a temp HOME with no binary; the if-branch (nohup webui) is never
// entered, so no process is spawned and the live tree is untouched (FR-3 / ADR-018).
func TestEntrypoint_WebuiAbsent_NoOp(t *testing.T) {
	root := repoRoot(t)
	src, err := os.ReadFile(filepath.Join(root, "quickstart.sh"))
	if err != nil {
		t.Fatal(err)
	}
	guard := extractGuard(t, string(src))

	home := t.TempDir() // no $HOME/.local/bin/webui here → absent case

	out, _, err := runGuard(t, guard, home)
	if err != nil {
		t.Fatalf("guard aborted with %v; output:\n%s", err, out)
	}
	if !strings.Contains(out, "PAST_GUARD_SENTINEL") {
		t.Errorf("control did not flow past the guard (nothing should abort); output:\n%s", out)
	}
	if !strings.Contains(out, "skipping optional web UI") {
		t.Errorf("else-branch not taken (expected the skip message); output:\n%s", out)
	}
	if strings.Contains(out, "Web UI started") {
		t.Errorf("if-branch wrongly taken with no binary present; output:\n%s", out)
	}
}

// execBitHonored reports whether bash's `[ -x ]` sees a 0755 file under dir as executable.
// On a noexec mount this is FALSE even with the mode bit set: `[ -x ]` is faccessat(X_OK),
// not a pure mode-bit test, and the kernel refuses X_OK on noexec filesystems.
func execBitHonored(t *testing.T, dir string) bool {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not available: %v", err)
	}
	probe := filepath.Join(dir, "x-probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exec.Command("bash", "-c", `[ -x "$1" ]`, "bash", probe).Run() == nil
}

// execCapableTempDir returns a temp dir on a filesystem that honors the executable bit.
// t.TempDir() lives under $TMPDIR (usually /tmp), which the quickdocker dev containers mount
// noexec — there the guard's launch branch can never be exercised. Fall back to
// ~/.cache/af-test, the same exec-capable root the repo Makefile uses for TMPDIR.
func execCapableTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if execBitHonored(t, dir) {
		return dir
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("TMPDIR is noexec and no user cache dir to fall back to: %v", err)
	}
	root := filepath.Join(cache, "af-test")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err = os.MkdirTemp(root, "entrypoint-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if !execBitHonored(t, dir) {
		t.Skipf("no exec-capable temp filesystem available (TMPDIR and %s are both noexec)", root)
	}
	return dir
}

// The four outcome lines the guard may print, as rendered by runGuard's log shims.
const (
	outcomeStarted     = "SUCCESS: Web UI started (optional)"
	outcomeDeclined    = "INFO: Web UI declined: the old console keeps serving (see /tmp/webui.log)"
	outcomeFailed      = "WARN: Web UI launch failed (see /tmp/webui.log); continuing"
	outcomeUnconfirmed = "WARN: Web UI did not confirm within 40s (see /tmp/webui.log); continuing"
)

const placeholderPID = 999999

// recordTemplate returns the console's exact record bytes as a printf format with the pid as %s,
// so the guard's parser is fed what rendezvous.WriteEndpoint really writes, not a hand-typed copy.
func recordTemplate(t *testing.T) string {
	t.Helper()
	scratch := t.TempDir()
	info := rendezvous.EndpointInfo{
		Transport: "tcp",
		Address:   "127.0.0.1:1",
		PID:       placeholderPID,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Build:     strings.Repeat("ab", 32),
	}
	if err := rendezvous.WriteEndpoint(scratch, info); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(rendezvous.ServerFile(scratch))
	if err != nil {
		t.Fatal(err)
	}
	rec := string(data)
	if strings.Count(rec, strconv.Itoa(placeholderPID)) != 1 || strings.ContainsAny(rec, `%\'`) {
		t.Fatalf("record layout cannot be carried as a single-quoted printf format:\n%s", rec)
	}
	return strings.Replace(rec, strconv.Itoa(placeholderPID), "%s", 1)
}

// publishOldConsole writes the record of a console that is not the guard's child: the pid is this
// test process, alive and never equal to the guard's $!.
func publishOldConsole(t *testing.T, root string) {
	t.Helper()
	info := rendezvous.EndpointInfo{
		Transport: "tcp",
		Address:   "127.0.0.1:1",
		PID:       os.Getpid(),
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Build:     strings.Repeat("cd", 32),
	}
	if err := rendezvous.WriteEndpoint(root, info); err != nil {
		t.Fatal(err)
	}
}

type fakeWebui struct {
	bindDelay string // sleep before publishing, "" for none
	publish   bool   // write the record naming the fake's own $$
	linger    string // sleep after publishing, as a live console would keep running
	stderr    string
	exitCode  int
}

// installFake writes $HOME/.local/bin/webui and returns the marker the fake creates as its last act.
// The fake ends on its own; the registered cleanup waits for the marker so the temp HOME is never
// removed under a still-running fake (no test signals a process).
func installFake(t *testing.T, home string, f fakeWebui) string {
	t.Helper()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "fake-webui-done")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	if f.bindDelay != "" {
		fmt.Fprintf(&b, "sleep %s\n", f.bindDelay)
	}
	if f.publish {
		// ${AF_ROOT:-} rather than :? so a guard that stops exporting AF_ROOT still yields the marker
		// and a distinct exit status instead of a silently vanished fake.
		fmt.Fprintf(&b, "root=\"${AF_ROOT:-}\"\n"+
			"if [ -z \"$root\" ]; then echo 'fake webui: AF_ROOT not exported' >&2; : > '%s'; exit 2; fi\n"+
			"mkdir -p \"$root/.runtime\"\n"+
			"rec=\"$root/.runtime/webui_server.json\"\n"+
			"printf '%s' \"$$\" > \"$rec.fake.$$\" && mv -f \"$rec.fake.$$\" \"$rec\"\n",
			marker, recordTemplate(t))
	}
	if f.linger != "" {
		fmt.Fprintf(&b, "sleep %s\n", f.linger)
	}
	if f.stderr != "" {
		fmt.Fprintf(&b, "echo '%s' >&2\n", f.stderr)
	}
	fmt.Fprintf(&b, ": > '%s'\nexit %d\n", marker, f.exitCode)
	if err := os.WriteFile(filepath.Join(bin, "webui"), []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { waitFakeDone(t, marker) })
	return marker
}

func waitFakeDone(t *testing.T, marker string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("fake webui never finished (no %s within 20s)", marker)
}

func countOutcomes(out string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		switch strings.TrimSpace(line) {
		case outcomeStarted, outcomeDeclined, outcomeFailed, outcomeUnconfirmed:
			n++
		}
	}
	return n
}

// TestEntrypoint_WebuiPresent_TakesLaunchBranch is the non-vacuity counterpart (mirrors
// lint_test.go's SelfNegative): it proves the guard DISCRIMINATES on the executable bit. With an
// executable webui present, the if-branch is taken ("Web UI started") and the skip message is NOT
// printed. "Started" means the record names the guard's own child, so the fake publishes a record
// with its own $$ and stays alive like a console would; the record already on disk names another
// pid, so it alone cannot confirm the launch. `[ -x ]` needs a filesystem that honors the mode bit
// (see execBitHonored), hence execCapableTempDir for the HOME.
func TestEntrypoint_WebuiPresent_TakesLaunchBranch(t *testing.T) {
	root := repoRoot(t)
	src, err := os.ReadFile(filepath.Join(root, "quickstart.sh"))
	if err != nil {
		t.Fatal(err)
	}
	guard := extractGuard(t, string(src))

	home := execCapableTempDir(t)
	installFake(t, home, fakeWebui{publish: true, linger: "1"})
	publishOldConsole(t, home)

	out, _, err := runGuard(t, guard, home)
	if err != nil {
		t.Fatalf("guard aborted with %v; output:\n%s", err, out)
	}
	if !strings.Contains(out, "Web UI started") {
		t.Errorf("if-branch not taken with an executable webui present; output:\n%s", out)
	}
	if strings.Contains(out, "skipping optional web UI") {
		t.Errorf("else-branch wrongly taken with a binary present; output:\n%s", out)
	}
}

// TestEntrypoint_GuardReportsReplacedOrDeclined pins that the guard reports what the launch actually
// did: "started" only when the record names its own child ($!), "declined" when the child exits 0
// leaving another console's record in place, "failed" on a non-zero exit, and that a bind slower than
// a worst-case replace (replaceStopWait 5s + 2 x HealthTimeout) is still confirmed. The guard runs
// under set -euo pipefail, so a bare `wait` on a failed child would abort the script; every case
// therefore also requires a clean exit and control past the guard.
func TestEntrypoint_GuardReportsReplacedOrDeclined(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("bash is required to run the shipped guard: %v", err)
	}
	src, err := os.ReadFile(filepath.Join(repoRoot(t), "quickstart.sh"))
	if err != nil {
		t.Fatal(err)
	}
	guard := extractGuard(t, string(src))

	cases := []struct {
		name       string
		oldConsole bool
		fake       fakeWebui
		want       string
		lacks      []string
		noWaiter   bool
	}{
		{
			name:       "replaced",
			oldConsole: true,
			fake:       fakeWebui{publish: true, linger: "1"},
			want:       outcomeStarted,
			lacks:      []string{"declined", "failed"},
		},
		{
			name: "fresh",
			fake: fakeWebui{publish: true, linger: "1"},
			want: outcomeStarted,
		},
		{
			name:       "declined",
			oldConsole: true,
			fake:       fakeWebui{},
			want:       outcomeDeclined,
			lacks:      []string{"Web UI started"},
		},
		{
			name:  "failed",
			fake:  fakeWebui{stderr: "boom", exitCode: 3},
			want:  outcomeFailed,
			lacks: []string{"started", "declined"},
		},
		{
			// 6s outlasts a 5s poll bound yet stays well inside the 40s one.
			name: "slow bind still confirmed",
			fake: fakeWebui{bindDelay: "6", publish: true, linger: "1"},
			want: outcomeStarted,
		},
		{
			name:       "no generate job, no waiter",
			oldConsole: true,
			fake:       fakeWebui{publish: true, linger: "1"},
			want:       outcomeStarted,
			noWaiter:   true,
		},
	}

	var skipped []string
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(func() {
				if t.Skipped() {
					skipped = append(skipped, c.name)
				}
			})
			home := execCapableTempDir(t)
			marker := installFake(t, home, c.fake)
			if c.oldConsole {
				publishOldConsole(t, home)
			}

			out, _, err := runGuard(t, guard, home)
			if err != nil {
				t.Fatalf("guard aborted with %v; output:\n%s", err, out)
			}
			if !strings.Contains(out, "PAST_GUARD_SENTINEL") {
				t.Errorf("control did not flow past the guard; output:\n%s", out)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("want outcome %q; output:\n%s", c.want, out)
			}
			if n := countOutcomes(out); n != 1 {
				t.Errorf("want exactly one outcome line, got %d; output:\n%s", n, out)
			}
			for _, s := range c.lacks {
				if strings.Contains(out, s) {
					t.Errorf("output must not contain %q; output:\n%s", s, out)
				}
			}
			if c.noWaiter {
				waitFakeDone(t, marker)
				waiterLog := filepath.Join(home, ".runtime", "webui-waiter.log")
				if _, err := os.Stat(waiterLog); !os.IsNotExist(err) {
					t.Errorf("a waiter ran with no generate job on disk (%s exists or is unreadable: %v)", waiterLog, err)
				}
			}
		})
	}
	if len(skipped) > 0 {
		t.Errorf("subtests skipped, so the guard went unexercised: %v", skipped)
	}
}

// TestEntrypoint_GuardReportsAgentSessionDecline pins that a console refusing to start inside an agent
// session (K19) is reported as a failed launch, not as "the old console keeps serving", and that its
// reason reaches the log the outcome line points the operator at. The fake takes its code and line
// from rendezvous, so the test follows the binary rather than a repeated literal.
func TestEntrypoint_GuardReportsAgentSessionDecline(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("bash is required to run the shipped guard: %v", err)
	}
	src, err := os.ReadFile(filepath.Join(repoRoot(t), "quickstart.sh"))
	if err != nil {
		t.Fatal(err)
	}
	guard := extractGuard(t, string(src))

	home := execCapableTempDir(t)
	marker := installFake(t, home, fakeWebui{
		stderr:   rendezvous.AgentSessionDeclineLine("af-alice"),
		exitCode: rendezvous.AgentSessionExitCode,
	})

	out, logPath, err := runGuard(t, guard, home)
	if err != nil {
		t.Fatalf("guard aborted with %v; output:\n%s", err, out)
	}
	if !strings.Contains(out, "PAST_GUARD_SENTINEL") {
		t.Errorf("control did not flow past the guard; output:\n%s", out)
	}
	if !strings.Contains(out, outcomeFailed) {
		t.Errorf("want outcome %q; output:\n%s", outcomeFailed, out)
	}
	if n := countOutcomes(out); n != 1 {
		t.Errorf("want exactly one outcome line, got %d; output:\n%s", n, out)
	}
	for _, s := range []string{"declined", "started"} {
		if strings.Contains(out, s) {
			t.Errorf("output must not contain %q; output:\n%s", s, out)
		}
	}

	waitFakeDone(t, marker)
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading the test-owned log: %v", err)
	}
	// A literal, because an empty decline line would be contained in any log.
	if !strings.Contains(string(logged), "inside agent session af-alice") {
		t.Errorf("the test-owned log lacks the decline reason; log:\n%s", logged)
	}
}
