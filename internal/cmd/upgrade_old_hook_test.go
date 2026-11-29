//go:build !integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

const (
	ohkInstance = "inst-old-hook"
	ohkStepID   = "st-old-hook"
	ohkPaneSID  = "3f1c9a52-7b8e-4d21-a6c0-5e9b2d7f0a01"
	ohkFidSID   = "3f1c9a52-7b8e-4d21-a6c0-5e9b2d7f0a02"
	ohkQualSID  = "3f1c9a52-7b8e-4d21-a6c0-5e9b2d7f0a03"
)

// ohkClaudeShim keeps hookE2EClaudeShim's contract and also writes the grader's transcript, as a
// real `claude -p` would. Under `env -i` it can learn nothing from the environment, so the record
// stamps and the destination come from Go through the working directory; only the prompt and the
// physical cwd are filled in here, so the cwd the settle attributes by is the one the hook ran in.
const ohkClaudeShim = `#!/bin/bash
RUNTIME="$(pwd)/.runtime"
mkdir -p "$RUNTIME" 2>/dev/null

gate=$(cat "$RUNTIME/expected_gate" 2>/dev/null | tr -d '[:space:]')
[ -n "$gate" ] || gate="unknown"

printf '%s' "${@: -1}" > "$RUNTIME/judge_input_$gate.txt"

if [ -f "$RUNTIME/grader_tx_$gate.jsonl" ] && [ -f "$RUNTIME/grader_out_$gate" ]; then
    out=$(cat "$RUNTIME/grader_out_$gate")
    mkdir -p "$(dirname "$out")"
    jq -c --arg p "${@: -1}" --arg cwd "$(pwd -P)" \
        'if .type == "user" then .message.content = $p else . end | if has("cwd") then .cwd = $cwd else . end' \
        "$RUNTIME/grader_tx_$gate.jsonl" > "$out"
fi

printf '{"ok": true}\n'
exit 0
`

type ohkGrader struct {
	gate    hookE2EGate
	script  string
	sid     string
	at      time.Time
	usage   costfxUsage
	outPath string
}

type ohkRun struct {
	f        *costfxFactory
	r        *costfxRun
	root     string
	agentDir string
	hookDir  string
	payload  []byte
	uOwn     costfxUsage
	fid      ohkGrader
	qual     ohkGrader
	stepEnd  time.Time
}

// TestUpgradeOldHookGraderAttributed runs the hooks a factory installed before this release and
// proves the settle files both graders' tokens to the step as its grading part. This release changes
// no hook, so the installed hooks are those hooks; a release that changes one pins the old copy here.
func TestUpgradeOldHookGraderAttributed(t *testing.T) {
	requireHookE2ETools(t)
	repo := findRepoRoot(t)
	fidScript := ohkInstalledHook(t, repo, "fidelity-gate.sh")
	qualScript := ohkInstalledHook(t, repo, "quality-gate.sh")

	rig := newHookE2ERig(t)
	hookE2EWriteScript(t, filepath.Join(rig.shimBoth, "claude"), ohkClaudeShim)

	// The fidelity grader is stamped after step_end, as in production where the fidelity Stop
	// follows `af done`: only its Step ID line can then file it to the step.
	x := ohkArrange(t, fidScript, qualScript, false)
	ohkRunHooks(t, rig, x)

	fidIn := hookE2EJudgeInput(t, x.hookDir, "fidelity")
	if !strings.HasPrefix(fidIn, cost.FidelityGraderHeader) {
		t.Errorf("the old fidelity hook's grader input does not start with %q:\n%s", cost.FidelityGraderHeader, fidIn)
	}
	if !strings.Contains(fidIn, "\nStep ID: "+ohkStepID+"\n") {
		t.Errorf("the old fidelity hook's grader input names no step %q:\n%s", ohkStepID, fidIn)
	}
	if qualIn := hookE2EJudgeInput(t, x.hookDir, "quality"); !strings.HasPrefix(qualIn, cost.QualityGraderHeader) {
		t.Errorf("the old quality hook's grader input does not start with %q:\n%s", cost.QualityGraderHeader, qualIn)
	}
	for _, g := range []ohkGrader{x.fid, x.qual} {
		ohkRequireGraderFile(t, g, x.agentDir)
	}

	res := ohkSettle(t, x)
	if len(res.Warnings) != 0 {
		t.Errorf("settle warnings = %q, want none", res.Warnings)
	}
	s := discCommit(t, x.f.cost(hookE2ERole), discStep(ohkInstance, ohkStepID))
	discExact(t, "the step", s)
	discWant(t, "the step's grading part (fidelity by its Step ID, quality by its instant)",
		s.ByPart[telemetry.PartGrading], discTok(x.fid.usage, x.qual.usage))
	discWant(t, "the step's own part", s.ByPart[telemetry.PartOwn], discTok(x.uOwn))
	discWant(t, "the step total", s.Total, discTok(x.uOwn, x.fid.usage, x.qual.usage))

	t.Run("NC-1 hooks run from the factory root leave the step no grading part", func(t *testing.T) {
		x := ohkArrange(t, fidScript, qualScript, true)
		ohkRunHooks(t, rig, x)
		for _, g := range []ohkGrader{x.fid, x.qual} {
			ohkRequireGraderFile(t, g, x.root)
		}

		ohkSettle(t, x)
		s := discCommit(t, x.f.cost(hookE2ERole), discStep(ohkInstance, ohkStepID))
		if got := discCounted(s.ByPart[telemetry.PartGrading]); got != (costfxTokens{}) {
			t.Errorf("graders run outside the agent directory were filed to the step: grading = %+v", got)
		}
		discWant(t, "the step's own part", s.ByPart[telemetry.PartOwn], discTok(x.uOwn))
	})
}

func ohkInstalledHook(t *testing.T, repo, name string) string {
	t.Helper()
	path := filepath.Join(repo, "internal", "cmd", "install_hooks", name)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("installed hook missing: %v", err)
	}
	return path
}

// ohkArrange builds a factory the old hooks run in. HOME moves only after the rig is built, because
// its `go build` needs the real module cache; from here on the stub and the settle share one temp
// host root and nothing reaches the operator's ~/.claude.
func ohkArrange(t *testing.T, fidScript, qualScript string, fromRoot bool) *ohkRun {
	t.Helper()
	home := costfxRealTempDir(t)
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, ".claude")
	t.Setenv(claudeConfigDirEnv, cfg)
	if err := os.MkdirAll(filepath.Join(cfg, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := costConfigDirFn(); got != cfg {
		t.Fatalf("costConfigDirFn() = %q, want the temp host root %q", got, cfg)
	}

	// Under `env -i` the grader's `pwd -P` is physical while the settle compares cwd lexically
	// with the agent directory derived from root, so root must already be resolved.
	root, err := filepath.EvalSymlinks(setupGateLockTestEnv(t))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if err := os.WriteFile(config.FactoryConfigPath(root),
		[]byte(`{"type":"factory","version":1,"name":"old-hook"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	agents, err := json.Marshal(map[string]any{"agents": map[string]any{
		hookE2ERole: map[string]string{"type": "autonomous", "description": "old-hook agent"}}})
	if err != nil {
		t.Fatal(err)
	}
	writeTestAgentsConfig(t, root, string(agents))
	if err := os.WriteFile(telemetryGateFile(root), []byte("on\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	f := &costfxFactory{t: t, Root: root, ConfigDir: cfg, TelemetryDir: config.TelemetryDir(root),
		dirs: map[string]string{}, worktrees: map[string]string{}}
	agentDir := config.AgentDir(root, hookE2ERole)
	f.setAgentDir(hookE2ERole, "", agentDir)

	t0 := costfxT0
	r := f.run(hookE2ERole, ohkInstance)
	r.Formula = "hook-e2e"
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), ohkPaneSID)
	r.stepStart(t0.Add(10*time.Second), ohkStepID, 1, ohkPaneSID)

	uOwn := discU(1)
	pane := f.pane(hookE2ERole, ohkPaneSID, t0.Add(time.Minute+time.Second),
		costfxPrompt(t0.Add(11*time.Second), "go"),
		discAsst("m-old-hook-1", t0.Add(time.Minute), "end_turn", uOwn),
		costfxHostEnd())

	hookDir := agentDir
	if fromRoot {
		hookDir = root
	}
	stepEnd := t0.Add(10 * time.Minute)
	gates := hookE2EGates()
	x := &ohkRun{
		f: f, r: r, root: root, agentDir: agentDir, hookDir: hookDir, uOwn: uOwn, stepEnd: stepEnd,
		fid:  ohkGrader{gate: gates[0], script: fidScript, sid: ohkFidSID, at: stepEnd.Add(30 * time.Second), usage: discU(5)},
		qual: ohkGrader{gate: gates[1], script: qualScript, sid: ohkQualSID, at: t0.Add(3 * time.Minute), usage: discU(6)},
	}
	for _, g := range []*ohkGrader{&x.fid, &x.qual} {
		g.outPath = filepath.Join(f.projectDirOf(hookDir), g.sid+".jsonl")
		hookE2EWriteRuntime(t, hookDir, "grader_out_"+g.gate.name, g.outPath)
		hookE2EWriteRuntime(t, hookDir, "grader_tx_"+g.gate.name+".jsonl", ohkGraderTemplate(t, g.sid, g.at, g.usage))
	}
	hookE2ESetStep(t, hookDir, ohkStepID, "Step "+ohkStepID)
	x.payload = hookE2EPayload(t, "Step "+ohkStepID+" executed as written.", pane.Path)
	return x
}

// ohkGraderTemplate is the grader transcript the stub completes: the costfx grader records with an
// empty prompt and cwd, which only the stub can know.
func ohkGraderTemplate(t *testing.T, sid string, at time.Time, u costfxUsage) string {
	t.Helper()
	x := &costfxTx{Ctx: costfxTxCtx{Session: sid, Entrypoint: "sdk-cli", CWD: ""}}
	var b strings.Builder
	for _, rec := range []map[string]any{
		costfxPrompt(at, ""),
		costfxAsst("msg-"+sid, at.Add(time.Second), costfxGraderModel, "end_turn", u),
		costfxHostEnd(),
	} {
		line, err := json.Marshal(x.stamped(rec))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func ohkRunHooks(t *testing.T, rig *hookE2ERig, x *ohkRun) {
	t.Helper()
	for _, g := range []ohkGrader{x.fid, x.qual} {
		ohkRunPinned(t, rig, g, x.hookDir, x.root, x.payload)
		// One fixture clock: the stub wrote at wall-clock time, the records say otherwise.
		if _, err := os.Stat(g.outPath); err == nil {
			costfxSetMtime(t, g.outPath, g.at.Add(2*time.Second))
		}
	}
	x.r.stepEnd(x.stepEnd, ohkStepID, 1, ohkPaneSID)
}

// ohkRunPinned is rig.run for a script outside hooks/, with the hook's cwd and AF_ROOT split as in
// production: the agent directory is where the grader runs, the root is where the gates live.
func ohkRunPinned(t *testing.T, rig *hookE2ERig, g ohkGrader, hookDir, root string, payload []byte) {
	t.Helper()
	hookE2EWriteRuntime(t, hookDir, "expected_gate", g.gate.name+"\n")
	cmd := exec.Command("bash", g.script)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Dir = hookDir
	cmd.Env = hookE2EEnv(root, rig.shimBoth+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", g.script, err, out)
	}
	if !bytes.Contains(out, []byte(`{"ok": true}`)) {
		t.Fatalf("%s did not emit {\"ok\": true}:\n%s", g.script, out)
	}
	if log := hookE2EDebugLog(t, hookDir, g.gate); !strings.Contains(log, g.gate.completionLabel) {
		t.Fatalf("%s never reached its grader (no %q in %s):\n%s", g.script, g.gate.completionLabel, g.gate.debugLog, log)
	}
}

func ohkRequireGraderFile(t *testing.T, g ohkGrader, wantCwd string) {
	t.Helper()
	recs := costfxReadTx(t, g.outPath)
	if len(recs) != 3 {
		t.Fatalf("%s grader transcript has %d records, want prompt, request, end:\n%v", g.gate.name, len(recs), recs)
	}
	if recs[0]["cwd"] != wantCwd || recs[0]["entrypoint"] != "sdk-cli" {
		t.Errorf("%s grader's first record has cwd %v entrypoint %v, want %q sdk-cli",
			g.gate.name, recs[0]["cwd"], recs[0]["entrypoint"], wantCwd)
	}
	if recs[2]["type"] != "cost-state" {
		t.Errorf("%s grader transcript does not end with the host end record: %v", g.gate.name, recs[2])
	}
}

func ohkSettle(t *testing.T, x *ohkRun) costSettleResult {
	t.Helper()
	if costGradingAllowance+time.Minute >= costForceHorizon {
		t.Fatalf("precondition: the settle must fall before the force horizon (allowance %v, horizon %v)",
			costGradingAllowance, costForceHorizon)
	}
	return settleAgentCost(context.Background(), x.root, hookE2ERole,
		x.stepEnd.Add(costGradingAllowance+time.Minute), costfxSettleBudget)
}
