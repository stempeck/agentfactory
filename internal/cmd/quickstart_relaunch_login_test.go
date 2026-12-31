package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRelaunchLoginShellRunsOnlySessionChecks is T-1 (issue 934 KR-1): with the gateway (in
// codex-subscription mode) and the telemetry backend both running, a login shell built from the
// real guard blocks and the real generated scripts runs one session check per service and the
// webui guard, and nothing else: no version probe, no lock, no mkdir, no command the stub PATH
// lacks. The telemetry version marker is seeded so the telemetry script's probe is reachable.
func TestRelaunchLoginShellRunsOnlySessionChecks(t *testing.T) {
	r := newRelaunchRig(t)
	r.seedGateway("codex-subscription")
	r.seedTelemetry("v1.2.0")
	gateway := r.writeGatewayScript(freeLoopbackPort(t))
	telemetry := r.writeTelemetryScript(freeLoopbackPort(t))

	guards := r.renderLoginGuards(gateway)
	if !strings.Contains(guards, "\n"+`"`+gateway+`"`+"\n") {
		t.Errorf("the litellm login guard no longer runs the gateway script by its quoted path; guards:\n%s", guards)
	}
	if want := `[ -x "` + telemetry + `" ] && "` + telemetry + `"`; !strings.Contains(guards, want) {
		t.Errorf("the telemetry login guard changed; want the line %q in:\n%s", want, guards)
	}
	profile := "PATH=" + shq(r.bin) + "\n" +
		`command_not_found_handle() { echo "CNF $*" >> "$STUB_LOG"; return 127; }` + "\n" +
		"export -f command_not_found_handle\n" + guards
	if err := os.WriteFile(filepath.Join(r.home, ".bash_profile"), []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.home, ".bashrc"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	webuiBin := filepath.Join(r.home, ".local", "bin")
	if err := os.MkdirAll(webuiBin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCodexStub(t, webuiBin, "webui", `echo "webui $*" >> "${STUB_LOG:-/dev/null}"
`)
	r.loggingWrapper("flock")
	r.loggingWrapper("mkdir")
	r.sessionUp("litellm")
	r.sessionUp("telemetry")

	for i := 1; i <= 20; i++ {
		r.resetLog()
		cmd := exec.Command("/bin/bash", "-l", "-c", "true")
		cmd.Env = r.env()
		cmd.Dir = r.home
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("login shell %d: %v\n%s", i, err, out)
		}
		deadline := time.Now().Add(10 * time.Second)
		for countLines(r.calls(), "webui") == 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		calls := r.calls()
		ok := len(calls) == 4 &&
			countLines(calls, "tmux has-session -t =litellm") == 1 &&
			countLines(calls, "tmux has-session -t =telemetry") == 1 &&
			countLines(calls, "nohup ") == 1 &&
			countLines(calls, "webui") == 1
		if !ok {
			t.Fatalf("login shell %d ran more than one exact-match session check per service and the webui guard; "+
				"every probe, lock or extra command here is paid by every login shell. Calls:\n%s", i, strings.Join(calls, "\n"))
		}
	}
	if left := r.sessions(); len(left) != 2 {
		t.Errorf("login shells changed the running sessions: %v", left)
	}
}

// TestSetupFunctionsCallTheRelaunchWriters pins that the fresh-bootstrap paths write the scripts
// through the same writer functions the every-run rewrite uses, so the two cannot drift.
func TestSetupFunctionsCallTheRelaunchWriters(t *testing.T) {
	content := readQuickstart(t)
	for fn, call := range map[string]string{
		"setup_litellm":   `_write_gateway_relaunch_script "$factory_root"`,
		"setup_telemetry": `_write_telemetry_relaunch_script "$factory_root"`,
	} {
		body := topLevelShellFunction(content, fn)
		if strings.Count(body, call) != 1 {
			t.Errorf("%s() must write its relaunch script with exactly one `%s`", fn, call)
		}
		if strings.Contains(body, "#!/bin/bash") {
			t.Errorf("%s() still holds a relaunch-script heredoc of its own", fn)
		}
	}
	if !strings.Contains(topLevelShellFunction(content, "setup_litellm"), `local relaunch_script="$factory_root/.agentfactory/gateway-relaunch.sh"`) {
		t.Error("setup_litellm() lost `local relaunch_script=`, which its login guard and _reconcile_gateway use")
	}
}

// TestRelaunchWritersAreValidBash runs `bash -n` over each writer and over the scripts they
// generate, so a heredoc that breaks the writer or the written script fails here by name rather
// than as a confusing behavioural failure elsewhere.
func TestRelaunchWritersAreValidBash(t *testing.T) {
	content := readQuickstart(t)
	for _, fn := range []string{"_write_gateway_relaunch_script", "_write_telemetry_relaunch_script", "_refresh_relaunch_scripts"} {
		def := topLevelShellFunction(content, fn)
		if def == "" {
			t.Errorf("quickstart.sh does not define %s() at top level", fn)
			continue
		}
		if out, err := exec.Command("bash", "-n", "-c", def).CombinedOutput(); err != nil {
			t.Errorf("%s() is not valid bash: %v\n%s", fn, err, out)
		}
	}
	if t.Failed() {
		return
	}
	r := newRelaunchRig(t)
	for _, script := range []string{r.writeGatewayScript(freeLoopbackPort(t)), r.writeTelemetryScript(freeLoopbackPort(t))} {
		if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
			t.Errorf("the generated %s is not valid bash: %v\n%s", filepath.Base(script), err, out)
		}
	}
}
