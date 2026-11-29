package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
)

// Phase 5 (K14, issue #693) pinning tests for the bootstrap-flow half of
// IMPLREADME_PHASE5.md's Required change: a single-shot `--first` probe and a once-only
// forced re-login ladder (`_ensure_codex_session` -> `af gateway auth import` ->
// `_reconcile_gateway` -> one more first probe) inserted into setup_litellm(), ahead of the
// untouched `--live` line. The ladder acts on the probe's own verdict and error text: LiteLLM
// 1.111.0 refuses the device-code login inside the proxy, so no handle field announces a dead
// session any more (PR #798 review).
//
// The ladder is factored into its own nested function, `_first_probe_bootstrap`, the same
// idiom `_gateway_stop`/`_reconcile_gateway` already established (Phase 4, K12) specifically
// so it could be extracted via extractShellFunction and stub-harness-tested in isolation —
// see TestFirstProbeBootstrap* below for the stub-driven proof of which verdicts fire the
// ladder and that it fires at most once. The occurrence-count tests below additionally pin the
// verbatim ladder text.

// TestQuickstartBootstrapUsesFirstProbe is the outline's own mechanical AC #1:
// `grep -c -- '--first' quickstart.sh` must be >= 1.
func TestQuickstartBootstrapUsesFirstProbe(t *testing.T) {
	root := findModuleRoot(t)
	setup := setupLitellmSource(t, root)
	if !strings.Contains(setup, "--first") {
		t.Error("setup_litellm() does not invoke the new single-shot `--first` probe anywhere")
	}
}

// TestQuickstartLadderDoesNotWaitOnDeviceCodeRequested: only LiteLLM 1.93.x's in-proxy
// device-code login wrote `device_code_requested`, so a ladder waiting on it never fires on the
// pinned gateway.
func TestQuickstartLadderDoesNotWaitOnDeviceCodeRequested(t *testing.T) {
	ladder := extractShellFunction(quickstartScriptContent(t), "_first_probe_bootstrap")
	if ladder == "" {
		t.Fatal("could not extract _first_probe_bootstrap() from quickstart.sh")
	}
	if strings.Contains(ladder, "device_code_requested") {
		t.Error("_first_probe_bootstrap() waits on device_code_requested, a field the pinned LiteLLM never writes")
	}
}

// TestUsingLitellmNamesTheRefusalTheLadderMatches reads the phrase from the ladder's own match, so
// a LiteLLM release that rewords its refusal cannot move the bootstrap without the manual.
func TestUsingLitellmNamesTheRefusalTheLadderMatches(t *testing.T) {
	ladder := extractShellFunction(quickstartScriptContent(t), "_first_probe_bootstrap")
	_, matched, _ := strings.Cut(ladder, "--first → UNEXPECTED .*")
	refusal, _, _ := strings.Cut(matched, "'")
	if refusal == "" {
		t.Fatal("_first_probe_bootstrap() no longer re-imports on an UNEXPECTED verdict carrying the gateway's refusal")
	}
	if manual := strings.Join(strings.Fields(readUsingLitellmDoc(t)), " "); !strings.Contains(manual, refusal) {
		t.Errorf("USING_LITELLM.md does not name %q, the gateway error bootstrap re-imports the Codex session on", refusal)
	}
}

// TestQuickstartForcedReloginCallsEnsureCodexSessionTwice pins the verbatim ladder text
// (IMPLREADME_PHASE5.md L274 / design-doc.md L62-63): the forced re-login re-invokes
// _ensure_codex_session. Today it is called exactly once, in the initial
// LITELLM_AUTH_MODE=codex-subscription branch — the ladder's own call is a SECOND site.
func TestQuickstartForcedReloginCallsEnsureCodexSessionTwice(t *testing.T) {
	root := findModuleRoot(t)
	setup := setupLitellmSource(t, root)
	got := strings.Count(setup, "_ensure_codex_session")
	if got < 2 {
		t.Errorf("setup_litellm() calls _ensure_codex_session %d time(s); want >= 2 (the existing initial-login call plus the forced-relogin ladder's own call)", got)
	}
}

// TestQuickstartForcedReloginCallsGatewayAuthImportTwice pins the same ladder's
// `af gateway auth import` step. Today it is called exactly once (:1151, the initial
// subscription branch) — the ladder's own call is a SECOND site.
func TestQuickstartForcedReloginCallsGatewayAuthImportTwice(t *testing.T) {
	root := findModuleRoot(t)
	setup := setupLitellmSource(t, root)
	// Matches only the real invocation ("af gateway auth import;") — a doc comment two
	// lines above the existing call site also names the command in backticks with no
	// trailing semicolon, so a bare substring match would double-count that prose.
	got := strings.Count(setup, "af gateway auth import;")
	if got < 2 {
		t.Errorf("setup_litellm() calls `af gateway auth import` %d time(s); want >= 2 (the existing initial-login call plus the forced-relogin ladder's own call)", got)
	}
}

// TestQuickstartForcedReloginCallsReconcileGatewayTwice pins the same ladder's
// `_reconcile_gateway` step. Today it is called exactly once (:1423) — the ladder's own
// call, after `af gateway auth import`, is a SECOND site.
func TestQuickstartForcedReloginCallsReconcileGatewayTwice(t *testing.T) {
	root := findModuleRoot(t)
	setup := setupLitellmSource(t, root)
	// Matches only the real call ("_reconcile_gateway \"$relaunch_script\"") — the
	// function's own doc comment above its definition names it as
	// "_reconcile_gateway <relaunch_script>", which a bare substring match would
	// double-count.
	got := strings.Count(setup, `_reconcile_gateway "$relaunch_script"`)
	if got < 2 {
		t.Errorf("setup_litellm() calls _reconcile_gateway %d time(s); want >= 2 (the existing readiness-poll predecessor plus the forced-relogin ladder's own call)", got)
	}
}

// --- AC2/AC3 (design-doc L449-451): function-harness proof of the forced-relogin ladder ------

// firstProbeBootstrapHarness extracts _first_probe_bootstrap and every function it calls
// (transitively) from the real quickstart.sh, plus the CODEX_LOGIN_TIMEOUT/LITELLM_AUTH_MODE
// globals those functions read — same idiom as codexFnsHarness/reconcileHarness. It runs the
// ladder under the script's REAL `set -euo pipefail` (quickstart.sh:2), not a slackened `-uo`
// (T11/D18): a `-uo` harness certifies a ladder the real errexit script cannot reach, because the
// bare `_first_out="$(… --first …)"` split-assignment aborts at the assignment under `-e` before
// the branch runs. The `sleep` no-op keeps any wait in the extracted functions at zero wall-clock.
func firstProbeBootstrapHarness(t *testing.T, content string) string {
	t.Helper()
	names := []string{"command_exists", "log_step", "log_info", "log_success", "log_warn", "log_error",
		"_port_in_use", "_port_owner_pid", "_codex_session_valid", "_ensure_codex_session", "_run_with_timeout",
		"_gateway_stop", "_reconcile_gateway", "_first_probe_bootstrap"}
	var b strings.Builder
	b.WriteString("set -euo pipefail\n")
	b.WriteString("RED='' GREEN='' YELLOW='' BLUE='' NC=''\n")
	b.WriteString("CODEX_LOGIN_TIMEOUT=900\n")
	b.WriteString("LITELLM_AUTH_MODE=codex-subscription\n")
	b.WriteString("sleep() { return 0; }\n")
	for _, n := range names {
		fn := extractShellFunction(content, n)
		if fn == "" {
			t.Fatalf("could not extract %s() from quickstart.sh", n)
		}
		b.WriteString(fn)
		b.WriteString("\n")
	}
	return b.String()
}

// writeCodexAlreadySignedInStub stubs `codex` so `_codex_session_valid` (called by
// `_ensure_codex_session`) reports a valid session immediately — this harness exists to prove
// _first_probe_bootstrap's ORCHESTRATION of _ensure_codex_session, not _ensure_codex_session's
// own internal login-wait behavior (already pinned separately by T-2/T-3/T-4 in
// quickstart_litellm_auth_shape_test.go). Every invocation is appended to CODEX_CALL_LOG so
// tests can assert whether _ensure_codex_session ran at all.
func writeCodexAlreadySignedInStub(t *testing.T, bin string) {
	writeCodexStub(t, bin, "codex", `printf 'codex %s\n' "$*" >> "${CODEX_CALL_LOG:-/dev/null}"
if [ "$1" = "login" ] && [ "$2" = "status" ]; then
  echo "Logged in using ChatGPT"
  exit 0
fi
exit 0
`)
}

// writeCodexAuthJSON seeds a CODEX_HOME/auth.json that _codex_session_valid's jq reads as a
// valid ChatGPT-subscription session (auth_mode + a non-empty refresh_token).
func writeCodexAuthJSON(t *testing.T, codexHome string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"),
		[]byte(`{"auth_mode":"chatgpt","tokens":{"refresh_token":"rt-fake"}}`), 0o600); err != nil {
		t.Fatalf("writing fake auth.json: %v", err)
	}
}

// writeFirstProbeAfStub stubs `af` for the three subcommands _first_probe_bootstrap calls.
// Behavior is entirely env-var driven so each test case configures its own scenario:
//   - `config models check <profile> --first`: fails (exit 1, stderr text from
//     AF_FIRST_FAIL_TEXT) for the first AF_FIRST_FAIL_COUNT calls, succeeds after; every call
//     appends a line to AF_FIRST_LOG and increments the counter at FIRST_COUNT_FILE.
//   - `gateway auth status --json`: reports device_code_requested:false; every call appends
//     to AF_STATUS_LOG, so a test can prove the ladder never waits on it.
//   - `gateway auth import`: fails iff AF_IMPORT_FAIL=1; every call appends to AF_IMPORT_LOG.
func writeFirstProbeAfStub(t *testing.T, bin string) {
	writeCodexStub(t, bin, "af", `if [ "$1" = "config" ] && [ "$2" = "models" ] && [ "$3" = "check" ]; then
  flag="${5:-}"
  if [ "$flag" = "--first" ]; then
    profile="$4"
    cnt_file="${FIRST_COUNT_FILE:-/dev/null}"
    n=$(( $(cat "$cnt_file" 2>/dev/null || echo 0) + 1 ))
    printf '%s' "$n" > "$cnt_file"
    [ -n "${AF_FIRST_LOG:-}" ] && printf 'call %s profile=%s\n' "$n" "$profile" >> "$AF_FIRST_LOG"
    if [ "$n" -le "${AF_FIRST_FAIL_COUNT:-0}" ]; then
      printf '%s\n' "${AF_FIRST_FAIL_TEXT:-profile \"$profile\": --first → AUTH — POST /v1/messages returned 401 Unauthorized}" >&2
      exit 1
    fi
    echo "profile \"$profile\": --first -> OK"
    exit 0
  fi
  exit 0
fi
if [ "$1" = "gateway" ] && [ "$2" = "auth" ] && [ "$3" = "status" ]; then
  [ -n "${AF_STATUS_LOG:-}" ] && printf 'status\n' >> "$AF_STATUS_LOG"
  printf '{"device_code_requested":false}'
  exit 0
fi
if [ "$1" = "gateway" ] && [ "$2" = "auth" ] && [ "$3" = "import" ]; then
  [ -n "${AF_IMPORT_LOG:-}" ] && printf 'import\n' >> "$AF_IMPORT_LOG"
  [ "${AF_IMPORT_FAIL:-0}" = "1" ] && exit 1
  exit 0
fi
exit 0
`)
}

// readLineCount returns the number of non-empty lines in path, or 0 if it does not exist.
func readLineCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line != "" {
			n++
		}
	}
	return n
}

// firstProbeBootstrapEnv assembles the env for one _first_probe_bootstrap harness run: PATH
// exclusively the hermetic stub bin dir, CODEX_HOME pointed at a fake, already-signed-in
// session, plus whatever per-scenario AF_*/*_LOG/*_COUNT_FILE vars the caller adds.
func firstProbeBootstrapEnv(bin, codexHome string, extra ...string) []string {
	return hermeticCodexEnv(bin, append([]string{"CODEX_HOME=" + codexHome}, extra...)...)
}

// TestFirstProbeBootstrapAuthVerdictTriggersOnceOnlyRelogin is AC2 (design-doc L450): a stub
// `--first` auth verdict alone must force _ensure_codex_session, `af gateway auth import`,
// _reconcile_gateway, and one more `--first` probe — and a second sub-test proves the reprobe
// failing does NOT trigger a second login ("no further login on a second failure").
func TestFirstProbeBootstrapAuthVerdictTriggersOnceOnlyRelogin(t *testing.T) {
	content := quickstartScriptContent(t)
	harness := firstProbeBootstrapHarness(t, content)

	run := func(t *testing.T, failCount int) (exitErr error, out []byte, firstLog, statusLog, importLog, codexLog string) {
		bin := hermeticGatewayBinDir(t)
		writeIdentityStubs(t, bin)
		writeCodexAlreadySignedInStub(t, bin)
		writeFirstProbeAfStub(t, bin)

		dir := t.TempDir()
		codexHome := t.TempDir()
		writeCodexAuthJSON(t, codexHome)
		relaunch := writeRelaunchStub(t, t.TempDir())

		firstLog = filepath.Join(t.TempDir(), "first.log")
		statusLog = filepath.Join(t.TempDir(), "status.log")
		importLog = filepath.Join(t.TempDir(), "import.log")
		codexLog = filepath.Join(t.TempDir(), "codex.log")

		script := harness + "\ncd " + shq(dir) + "\n_first_probe_bootstrap codex-subscription " + shq(relaunch) + "\n"
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = firstProbeBootstrapEnv(bin, codexHome,
			"LITELLM_PORT=45996",
			"TMUX_HAS_SESSION=0",
			"STUB_FACTORY_ROOT="+dir,
			"AF_FIRST_FAIL_COUNT="+strconv.Itoa(failCount),
			"AF_FIRST_LOG="+firstLog,
			"AF_STATUS_LOG="+statusLog,
			"AF_IMPORT_LOG="+importLog,
			"FIRST_COUNT_FILE="+filepath.Join(t.TempDir(), "first.count"),
			"CODEX_CALL_LOG="+codexLog,
		)
		out, exitErr = cmd.CombinedOutput()
		return exitErr, out, firstLog, statusLog, importLog, codexLog
	}

	t.Run("relogin_fires_and_reprobes", func(t *testing.T) {
		exitErr, out, firstLog, statusLog, importLog, codexLog := run(t, 1)
		if exitErr != nil {
			t.Fatalf("_first_probe_bootstrap failed: %v\n%s", exitErr, out)
		}
		if got := readLineCount(t, firstLog); got != 2 {
			t.Errorf("--first called %d time(s), want 2 (initial auth failure + the ladder's reprobe)", got)
		}
		if got := readLineCount(t, statusLog); got != 0 {
			t.Errorf("gateway auth status --json polled %d time(s); the ladder must act on the verdict alone", got)
		}
		if readLineCount(t, importLog) != 1 {
			t.Errorf("af gateway auth import called %d time(s), want exactly 1", readLineCount(t, importLog))
		}
		if readLineCount(t, codexLog) < 1 {
			t.Error("_ensure_codex_session never invoked codex (no forced re-login observed)")
		}
	})

	t.Run("reprobe_failure_ends_loud_without_retriggering_login", func(t *testing.T) {
		exitErr, out, firstLog, _, importLog, codexLog := run(t, 2)
		if code := reconcilePinExitCode(exitErr); code != 1 {
			t.Errorf("a reprobe that still fails after the forced re-login must exit 1, got %d; output:\n%s", code, out)
		}
		if !strings.Contains(string(out), "--first → AUTH — POST /v1/messages returned 401 Unauthorized") {
			t.Errorf("the failed reprobe's own verdict must reach the operator verbatim; output:\n%s", out)
		}
		if got := readLineCount(t, firstLog); got != 2 {
			t.Errorf("--first called %d time(s), want exactly 2 — a second failure on the reprobe must not trigger a THIRD --first call via a second login attempt", got)
		}
		if got := readLineCount(t, importLog); got != 1 {
			t.Errorf("af gateway auth import called %d time(s), want exactly 1 — no further login on a second failure", got)
		}
		if got := readLineCount(t, codexLog); got != 1 {
			t.Errorf("codex invoked %d time(s) by _ensure_codex_session, want exactly 1 — no further login on a second failure", got)
		}
	})
}

// TestFirstProbeBootstrapNonAuthVerdictExitsWithoutLogin is AC2's other half (design-doc L450)
// under T6/D10: a verdict that is neither AUTH nor TIMEOUT must exit 1 without ever touching the
// login path. The stubbed verdict line is UNEXPECTED yet deliberately carries the substring
// "AUTH" (ANTHROPIC_AUTH_TOKEN in the error tail) — the ladder, anchored on the `--first → `
// verdict token, must NOT treat that stray substring as an auth verdict, the exact false-positive
// the old `grep -qi 'auth'` matched.
func TestFirstProbeBootstrapNonAuthVerdictExitsWithoutLogin(t *testing.T) {
	content := quickstartScriptContent(t)
	harness := firstProbeBootstrapHarness(t, content)

	bin := hermeticGatewayBinDir(t)
	writeIdentityStubs(t, bin)
	writeCodexAlreadySignedInStub(t, bin)
	writeFirstProbeAfStub(t, bin)

	dir := t.TempDir()
	codexHome := t.TempDir()
	writeCodexAuthJSON(t, codexHome)
	relaunch := writeRelaunchStub(t, t.TempDir())
	importLog := filepath.Join(t.TempDir(), "import.log")
	codexLog := filepath.Join(t.TempDir(), "codex.log")
	statusLog := filepath.Join(t.TempDir(), "status.log")

	script := harness + "\ncd " + shq(dir) + "\n_first_probe_bootstrap codex-subscription " + shq(relaunch) + "\n"
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = firstProbeBootstrapEnv(bin, codexHome,
		"LITELLM_PORT=45995",
		"TMUX_HAS_SESSION=0",
		"STUB_FACTORY_ROOT="+dir,
		"AF_FIRST_FAIL_COUNT=1",
		"AF_FIRST_FAIL_TEXT=profile \"codex-subscription\": --first → UNEXPECTED — POST /v1/messages returned 418; sent with ANTHROPIC_AUTH_TOKEN",
		"AF_IMPORT_LOG="+importLog,
		"AF_STATUS_LOG="+statusLog,
		"FIRST_COUNT_FILE="+filepath.Join(t.TempDir(), "first.count"),
		"STATUS_COUNT_FILE="+filepath.Join(t.TempDir(), "status.count"),
		"CODEX_CALL_LOG="+codexLog,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected _first_probe_bootstrap to exit non-zero on a non-auth verdict; got exit 0, output:\n%s", out)
	}
	if readLineCount(t, statusLog) != 0 {
		t.Error("gateway auth status --json was polled on a non-auth verdict; the 'auth' substring in ANTHROPIC_AUTH_TOKEN must not trigger the poll (T6 false-positive)")
	}
	if readLineCount(t, importLog) != 0 {
		t.Error("af gateway auth import was called on a non-auth verdict; must exit without any login attempt")
	}
	if readLineCount(t, codexLog) != 0 {
		t.Error("codex was invoked (_ensure_codex_session ran) on a non-auth verdict; must exit without any login attempt")
	}
}

// TestFirstProbeBootstrapTimeoutVerdictTriggersRelogin pins T6/D10's added arm: a TIMEOUT
// verdict (the transport/deadline bucket) drives the same forced re-login an AUTH verdict does —
// the old `grep -qi 'auth'` dropped it because "TIMEOUT" carries no "auth" substring.
func TestFirstProbeBootstrapTimeoutVerdictTriggersRelogin(t *testing.T) {
	content := quickstartScriptContent(t)
	harness := firstProbeBootstrapHarness(t, content)

	bin := hermeticGatewayBinDir(t)
	writeIdentityStubs(t, bin)
	writeCodexAlreadySignedInStub(t, bin)
	writeFirstProbeAfStub(t, bin)

	dir := t.TempDir()
	codexHome := t.TempDir()
	writeCodexAuthJSON(t, codexHome)
	relaunch := writeRelaunchStub(t, t.TempDir())
	firstLog := filepath.Join(t.TempDir(), "first.log")
	importLog := filepath.Join(t.TempDir(), "import.log")
	codexLog := filepath.Join(t.TempDir(), "codex.log")
	statusLog := filepath.Join(t.TempDir(), "status.log")

	script := harness + "\ncd " + shq(dir) + "\n_first_probe_bootstrap codex-subscription " + shq(relaunch) + "\n"
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = firstProbeBootstrapEnv(bin, codexHome,
		"LITELLM_PORT=45992",
		"TMUX_HAS_SESSION=0",
		"STUB_FACTORY_ROOT="+dir,
		"AF_FIRST_FAIL_COUNT=1",
		"AF_FIRST_FAIL_TEXT=profile \"codex-subscription\": --first → TIMEOUT — POST /v1/messages: context deadline exceeded",
		"AF_FIRST_LOG="+firstLog,
		"AF_STATUS_LOG="+statusLog,
		"AF_IMPORT_LOG="+importLog,
		"FIRST_COUNT_FILE="+filepath.Join(t.TempDir(), "first.count"),
		"CODEX_CALL_LOG="+codexLog,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("_first_probe_bootstrap failed on a TIMEOUT verdict that should trigger re-login: %v\n%s", err, out)
	}
	if got := readLineCount(t, firstLog); got != 2 {
		t.Errorf("--first called %d time(s), want 2 (initial TIMEOUT failure + the ladder's reprobe)", got)
	}
	if got := readLineCount(t, statusLog); got != 0 {
		t.Errorf("gateway auth status --json polled %d time(s) on a TIMEOUT verdict; the ladder must act on the verdict alone", got)
	}
	if got := readLineCount(t, importLog); got != 1 {
		t.Errorf("af gateway auth import called %d time(s), want exactly 1 — a TIMEOUT verdict must trigger the forced re-login", got)
	}
	if readLineCount(t, codexLog) < 1 {
		t.Error("_ensure_codex_session never invoked codex on a TIMEOUT verdict (no forced re-login observed)")
	}
}

// litellm111DeviceCodeRefusal is the error LiteLLM 1.111.0's proxy answered a session-shaped
// /v1/messages with, for a ChatGPT-subscription handle whose refresh failed (a scratch gateway
// measured for the PR #798 review; HTTP 400).
const litellm111DeviceCodeRefusal = "litellm.BadRequestError: GetLLMProvider Exception - litellm.AuthenticationError: ChatGPT device-code login needs a human and cannot run inside a running event loop or a worker thread (for example the LiteLLM proxy). Log in once outside the proxy with `python -c \"from litellm.llms.chatgpt.authenticator import Authenticator; Authenticator().get_access_token()\"` and mount the resulting auth.json into the proxy, or set CHATGPT_TOKEN_DIR to a directory that already holds it.\n\noriginal model: chatgpt/responses/gpt-5.6-sol\n\nLiteLLM: model group 'claude-opus-5' failed with the error above. No fallback was attempted."

// firstProbeVerdictText is what the real `af config models check codex-subscription --first`
// prints for a gateway answering status with an Anthropic error envelope carrying message.
func firstProbeVerdictText(t *testing.T, status int, message string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": message}})
	if err != nil {
		t.Fatal(err)
	}
	enableFirstProbe(t, func(int) (*http.Response, error) { return liveAnswer(status, string(body)) })
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cfg := &config.ModelsConfig{Models: map[string]map[string]string{"codex-subscription": {baseURLKey: "http://127.0.0.1:4000", authTokenKey: "sk-test", modelKey: "claude-opus-5"}}}
	if err := runFirstProbe(cmd, t.TempDir(), cfg, "codex-subscription"); err == nil {
		t.Fatalf("runFirstProbe accepted a %d answer", status)
	}
	return buf.String()
}

type ladderRun struct {
	exit                      int
	out                       string
	first, status, imp, codex int
}

// runFirstProbeLadder runs _first_probe_bootstrap with a stub `--first` that prints failText
// (empty: the stub's AUTH verdict) for its first failCount calls. mode replaces the harness's
// LITELLM_AUTH_MODE when non-empty.
func runFirstProbeLadder(t *testing.T, failText string, failCount int, mode string) ladderRun {
	t.Helper()
	harness := firstProbeBootstrapHarness(t, quickstartScriptContent(t))
	if mode != "" {
		harness = strings.Replace(harness, "LITELLM_AUTH_MODE=codex-subscription\n", "LITELLM_AUTH_MODE="+mode+"\n", 1)
	}
	bin := hermeticGatewayBinDir(t)
	writeIdentityStubs(t, bin)
	writeCodexAlreadySignedInStub(t, bin)
	writeFirstProbeAfStub(t, bin)
	dir, codexHome, logs := t.TempDir(), t.TempDir(), t.TempDir()
	writeCodexAuthJSON(t, codexHome)
	relaunch := writeRelaunchStub(t, t.TempDir())
	log := func(name string) string { return filepath.Join(logs, name) }
	env := []string{"LITELLM_PORT=45990", "TMUX_HAS_SESSION=0", "STUB_FACTORY_ROOT=" + dir,
		"AF_FIRST_FAIL_COUNT=" + strconv.Itoa(failCount), "AF_FIRST_LOG=" + log("first.log"),
		"AF_STATUS_LOG=" + log("status.log"), "AF_IMPORT_LOG=" + log("import.log"),
		"FIRST_COUNT_FILE=" + log("first.count"), "CODEX_CALL_LOG=" + log("codex.log")}
	if failText != "" {
		env = append(env, "AF_FIRST_FAIL_TEXT="+failText)
	}
	cmd := exec.Command("bash", "-c", harness+"\ncd "+shq(dir)+"\n_first_probe_bootstrap codex-subscription "+shq(relaunch)+"\n")
	cmd.Env = firstProbeBootstrapEnv(bin, codexHome, env...)
	out, err := cmd.CombinedOutput()
	return ladderRun{reconcilePinExitCode(err), string(out), readLineCount(t, log("first.log")),
		readLineCount(t, log("status.log")), readLineCount(t, log("import.log")), readLineCount(t, log("codex.log"))}
}

// TestFirstProbeBootstrapDeviceCodeRefusalTriggersOnceOnlyRelogin: on LiteLLM 1.111.0 a stale
// ChatGPT-subscription session reaches the probe as UNEXPECTED (400) carrying the refusal, not
// as AUTH — the ladder must still re-import once, and only once.
func TestFirstProbeBootstrapDeviceCodeRefusalTriggersOnceOnlyRelogin(t *testing.T) {
	refusal := firstProbeVerdictText(t, http.StatusBadRequest, litellm111DeviceCodeRefusal)
	if !strings.Contains(refusal, "--first → UNEXPECTED") {
		t.Fatalf("the 1.111.0 refusal no longer classifies as UNEXPECTED; re-derive this test:\n%s", refusal)
	}

	t.Run("relogin_fires_and_reprobes", func(t *testing.T) {
		r := runFirstProbeLadder(t, refusal, 1, "")
		if r.exit != 0 {
			t.Fatalf("a stale session's device-code refusal must reach the re-login ladder; exit %d:\n%s", r.exit, r.out)
		}
		if r.first != 2 || r.imp != 1 || r.codex < 1 || r.status != 0 {
			t.Errorf("--first %d (want 2), import %d (want 1), codex %d (want >= 1), status polls %d (want 0)", r.first, r.imp, r.codex, r.status)
		}
	})

	t.Run("reprobe_failure_ends_loud_without_retriggering_login", func(t *testing.T) {
		r := runFirstProbeLadder(t, refusal, 2, "")
		if r.exit != 1 {
			t.Errorf("a reprobe that still meets the refusal must exit 1, got %d:\n%s", r.exit, r.out)
		}
		if !strings.Contains(r.out, "ChatGPT device-code login needs a human") {
			t.Errorf("the reprobe's own gateway text must reach the operator; output:\n%s", r.out)
		}
		if r.first != 2 || r.imp != 1 || r.codex != 1 {
			t.Errorf("--first %d, import %d, codex %d; want 2, 1, 1 — no further login on a second failure", r.first, r.imp, r.codex)
		}
	})
}

// TestFirstProbeBootstrapVerdictsThatAreNotADeadSessionExitWithoutLogin: the refusal arm is
// anchored on the UNEXPECTED verdict line, so neither another 400 nor the refusal text under a
// different verdict starts a login, and an api-key gateway never re-logs at all.
func TestFirstProbeBootstrapVerdictsThatAreNotADeadSessionExitWithoutLogin(t *testing.T) {
	refusal := firstProbeVerdictText(t, http.StatusBadRequest, litellm111DeviceCodeRefusal)
	for name, c := range map[string]struct{ text, mode string }{
		"a 400 without the refusal":             {firstProbeVerdictText(t, http.StatusBadRequest, `litellm.BadRequestError: ChatgptException - {"detail":"System messages are not allowed"}`), ""},
		"the refusal under another verdict":     {strings.Replace(refusal, "--first → UNEXPECTED", "--first → SERVER ERROR", 1), ""},
		"an AUTH verdict on an api-key gateway": {"", "api-key"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runFirstProbeLadder(t, c.text, 1, c.mode)
			if r.exit != 1 {
				t.Errorf("want exit 1, got %d:\n%s", r.exit, r.out)
			}
			if r.imp != 0 || r.codex != 0 {
				t.Errorf("import %d, codex %d; a verdict that is not a dead subscription session must not start a login", r.imp, r.codex)
			}
		})
	}
}
