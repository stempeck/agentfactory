package cmd

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

// Phase 3 (#541) command-gate tests. The Phase 2 authority core is proven in
// authority_test.go; these assert the K5/K11, K6, and K7 gates wired at the three
// teardown-class command entries, plus the redeploy script's stop-section outcomes. Every agent-context
// row re-introduces the classifier signal with t.Setenv("AF_ROLE", …) (the internal/cmd
// TestMain scrubs the ambient value) and keeps signal 2 quiet with t.Setenv("TMUX", "").

// assertTeardownRefused asserts err carries the K1 refusal for the given surface. Uses the
// stable, machine-greppable first line so it holds for both the direct-call paths (runDown /
// runDispatchStop) and the cobra-Execute path (af install --agents).
func assertTeardownRefused(t *testing.T, err error, surface string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected teardown refusal for surface %q, got nil", surface)
	}
	want := "teardown refused: agent context (" + surface + ")"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain the K1 refusal %q", err.Error(), want)
	}
}

// setupDownGateFactory writes a factory root with a mixed roster (an interactive manager, a
// formula-backed autonomous specialist, and a second formula-backed sibling), chdir's into
// it, and installs the shared hermetic tmux/store fake. Mirrors setupDownFactory but with the
// richer roster the K11 carve-out tests need.
func setupDownGateFactory(t *testing.T) (string, *fakeTmux) {
	t.Helper()
	root := t.TempDir()
	writeAFFile(t, root, "factory.json", `{"type":"factory","version":1,"name":"test"}`)
	writeAFFile(t, root, "agents.json", `{"agents":{
  "manager":{"type":"interactive","description":"m"},
  "solver":{"type":"autonomous","description":"s","formula":"factoryworker"},
  "sibling":{"type":"autonomous","description":"sib","formula":"factoryworker"}}}`)
	t.Chdir(root)
	fake, _ := setupHermeticSessions(t)
	fake.ownerRoot = root
	return root, fake
}

// --- K5 + K11: runDown gate (AC-1, AC-3) ---

// TestDown_AgentContext_RefusesBareAllReset_ZeroOps pins AC-1: bare / --all / no-target --reset
// in agent context refuse with the K1 message and record ZERO KillSession ops (the roster loop
// is never entered) and no preResetScan warning. Roster sessions are marked present so a
// NON-refused loop WOULD record a KillSession — making the zero-op assertion non-vacuous.
// (Scoped --reset with a tier-granted target is allowed post-#553; see
// TestDown_ManagerContext_ScopedResetAllowed.)
func TestDown_AgentContext_RefusesBareAllReset_ZeroOps(t *testing.T) {
	_, fake := setupDownGateFactory(t)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")
	for _, name := range []string{"manager", "solver", "sibling"} {
		fake.present[session.SessionName(name)] = true
	}
	fake.present[session.DispatchSessionName()] = true
	fake.present[session.WatchdogSessionName()] = true

	// This is the only downAll=true test in the default suite. The K5 gate refuses above the
	// orphan sweep (down.go), so the sweep is never reached — but install the orphan-sweep signal recorder
	// anyway so the zero-host-kill posture is STRUCTURAL, not merely a consequence of the K5/K10
	// gates staying correct: the recorder guarantees a refused --all can never reach a real
	// host-process sweep (outline File-2 "orphan-sweep seam zero-exec on refused --all"; IMPLREADME
	// AC-7 forbids any default-suite test reaching a real host-process sweep).
	pkillCalls := installSweepRecorder(t)

	cases := []struct {
		name        string
		all, reset  bool
		wantSurface string
	}{
		{"bare", false, false, "af down"},
		{"all", true, false, "af down"},
		{"reset", false, true, "af down --reset"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			downAll, downReset = tc.all, tc.reset
			t.Cleanup(func() { downAll, downReset = false, false })
			fake.ops = nil

			cmd := &cobra.Command{}
			var out, errb bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errb)

			err := runDown(cmd, nil)
			assertTeardownRefused(t, err, tc.wantSurface)
			if opRecorded(fake.ops, "KillSession") {
				t.Errorf("refused %s must record zero KillSession; ops=%v", tc.name, fake.ops)
			}
			if pkillCalls.Lists != 0 || len(pkillCalls.Signals) != 0 {
				t.Errorf("refused %s must reach zero orphan-sweep signal calls; the gate forecloses the sweep, so no real host-process sweep may run; calls=%v", tc.name, *pkillCalls)
			}
			if strings.Contains(errb.String(), "WARNING: --reset") {
				t.Errorf("refused %s must print no preResetScan warning; stderr=%q", tc.name, errb.String())
			}
		})
	}
}

// TestDown_AgentContext_AllowsSelf pins the K11 self carve-out: af down <self> is not
// refused and stops the caller's own session.
func TestDown_AgentContext_AllowsSelf(t *testing.T) {
	_, fake := setupDownGateFactory(t)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")
	fake.present[session.SessionName("manager")] = true

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := runDown(cmd, []string{"manager"})
	if err != nil && strings.Contains(err.Error(), "teardown refused") {
		t.Fatalf("af down <self> must not refuse; got %v", err)
	}
	if !opRecorded(fake.ops, "KillSession "+session.SessionName("manager")) {
		t.Errorf("af down <self> must stop the caller's own session; ops=%v", fake.ops)
	}
}

// TestDown_AgentContext_AllowsOwnDispatchedSpecialist pins AC-3 on the DISPATCHER tier: a
// SPECIALIST caller (solver, #548 re-attribution) may stop a formula-backed specialist it
// dispatched, authorized by provenance match (formula_caller[sibling]=="solver", read via the
// compat fallback in readDispatchProvenance). Caller != target is mandatory: a non-interactive
// specialist caller cannot reach the manager tier, so this exercises the provenance-match
// dispatcher tier rather than passing vacuously; making caller==target would collapse to the
// SELF carve-out. K9 lets the autonomous target through, so the session is actually killed.
func TestDown_AgentContext_AllowsOwnDispatchedSpecialist(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	t.Setenv("AF_ROLE", "solver")
	t.Setenv("TMUX", "")
	fake.present[session.SessionName("sibling")] = true
	writeRuntimeFile(t, config.AgentDir(root, "sibling"), "formula_caller", "solver")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := runDown(cmd, []string{"sibling"})
	if err != nil && strings.Contains(err.Error(), "teardown refused") {
		t.Fatalf("af down <own-dispatched-specialist> must not refuse; got %v", err)
	}
	if !opRecorded(fake.ops, "KillSession "+session.SessionName("sibling")) {
		t.Errorf("af down <own-dispatched-specialist> must stop it; ops=%v", fake.ops)
	}
}

// TestDown_AgentContext_RefusesNonDispatchedSibling is the load-bearing AC-3 test: a formula-backed
// sibling the caller did NOT dispatch must refuse. K9 alone does not close this (it only backstops
// interactive targets), so without the scoped-stop gate the autonomous sibling would be killed —
// this test proves the gate closes that hole. The caller is a SPECIALIST identity (solver, #548
// re-attribution): a non-interactive caller cannot reach the manager tier, so this stays an AC-3
// refusal — an interactive manager stopping a non-dispatched worker is now the AC-2 ALLOW cell
// (TestDown_ManagerContext_AllowsNonDispatchedWorker), not a refusal.
func TestDown_AgentContext_RefusesNonDispatchedSibling(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	t.Setenv("AF_ROLE", "solver")
	t.Setenv("TMUX", "")
	fake.present[session.SessionName("sibling")] = true
	writeRuntimeFile(t, config.AgentDir(root, "sibling"), "formula_caller", "someoneelse")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := runDown(cmd, []string{"sibling"})
	assertTeardownRefused(t, err, "af down")
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("refused sibling stop must record zero KillSession; ops=%v", fake.ops)
	}
}

// TestDown_AgentContext_RefusesManager pins the interactive-manager refusal via the K11
// formula axis (manager has no formula ⇒ isSpecialistTarget false), from a specialist caller.
func TestDown_AgentContext_RefusesManager(t *testing.T) {
	_, fake := setupDownGateFactory(t)
	t.Setenv("AF_ROLE", "solver")
	t.Setenv("TMUX", "")
	fake.present[session.SessionName("manager")] = true

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := runDown(cmd, []string{"manager"})
	assertTeardownRefused(t, err, "af down")
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("refused manager stop must record zero KillSession; ops=%v", fake.ops)
	}
}

// --- K6: runInstallAgents gate (AC-4, AC-7) ---

// installSeamHygiene resets the persistent install flags and source-resolution vars, saves
// and restores the two script seams, and returns an events recorder wired into both seams.
// Mirrors the save/override/Cleanup idiom in TestInstallAgentsDispatchesToSeam.
func installSeamHygiene(t *testing.T) *[]string {
	t.Helper()
	installAgentsFlag = false
	installNoBuildFlag = false
	origAFSrcFlag := agentGenAFSrc
	origCompiled := compiledSourceRoot
	agentGenAFSrc = ""
	compiledSourceRoot = ""
	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() {
		installAgentsFlag = false
		installNoBuildFlag = false
		agentGenAFSrc = origAFSrcFlag
		compiledSourceRoot = origCompiled
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
	})

	var events []string
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
		events = append(events, "agentgen")
		return nil
	}
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		events = append(events, "quickstart")
		return nil
	}
	return &events
}

// TestInstallAgents_AgentContext_RefusesBeforeSeam pins AC-4: af install --agents in agent
// context returns the K1 refusal BEFORE the runAgentGenScript seam (which shells the
// af down --all path) — proven by the seam recording zero calls. A valid AF_SOURCE_ROOT is
// supplied so Guards 1/2/3 pass and execution reaches the K6 site (which replaces Guard 5).
func TestInstallAgents_AgentContext_RefusesBeforeSeam(t *testing.T) {
	events := installSeamHygiene(t)
	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")

	dir := setupFactoryDir(t)
	out, err := runInstallInDir(t, dir, "--agents")
	assertTeardownRefused(t, err, "af install --agents")
	if len(*events) != 0 {
		t.Errorf("K6 must refuse BEFORE the runAgentGenScript seam; events=%v out=%s", *events, out)
	}
}

// TestInstallAgents_AgentInForeignFolder_RefusedBeforeRootResolution pins #908 Phase 2: an
// agent whose AF_ROOT names another factory gets the teardown refusal, which leaves a record,
// not the root-mismatch error the invoker-root resolution would return first.
func TestInstallAgents_AgentInForeignFolder_RefusedBeforeRootResolution(t *testing.T) {
	events := installSeamHygiene(t)
	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)
	t.Setenv("AF_ROLE", "minimalworker")
	t.Setenv("TMUX", "")
	t.Setenv("AF_ROOT", setupFactoryDir(t))

	out, err := runInstallInDir(t, setupFactoryDir(t), "--agents")
	assertTeardownRefused(t, err, "af install --agents")
	if len(*events) != 0 {
		t.Errorf("the refusal must come before the runAgentGenScript seam; events=%v out=%s", *events, out)
	}
}

// TestPluginInstall_AgentInForeignFolder_RefusedBeforeRootResolution pins #908 Phase 2 D28 (b):
// af plugin install refuses an agent before anything else, as af install --agents does, so an
// agent whose AF_ROOT names another factory gets the recorded refusal, not the root mismatch.
func TestPluginInstall_AgentInForeignFolder_RefusedBeforeRootResolution(t *testing.T) {
	s := g1StubCountingPipeline(t)
	t.Setenv("AF_ROLE", "minimalworker")
	t.Setenv("TMUX", "")
	t.Chdir(g1AcmeFactory(t))
	t.Setenv("AF_ROOT", setupFactoryDir(t))

	out, err := runPlugin(t, "install", nil, "acme")
	assertTeardownRefused(t, err, "af plugin install")
	if strings.Contains(out, "installing 1 plugin(s)") {
		t.Errorf("the refusal must come before the set is narrated:\n%s", out)
	}
	s.assertNoneRan(t)
}

// TestInstallAgents_OperatorContext_RegenAllowed pins AC-7 (REGEN SAFETY): an operator (no
// AF_ROLE, no af-identity $TMUX) still runs the teardown-bearing regeneration — agent-gen
// then quickstart. A false positive here would break make check-regen / the regen CI job.
func TestInstallAgents_OperatorContext_RegenAllowed(t *testing.T) {
	events := installSeamHygiene(t)
	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")

	dir := setupFactoryDir(t)
	out, err := runInstallInDir(t, dir, "--agents")
	if err != nil {
		t.Fatalf("operator install --agents must succeed (regen safety); err=%v out=%s", err, out)
	}
	if len(*events) != 2 || (*events)[0] != "agentgen" || (*events)[1] != "quickstart" {
		t.Errorf("operator regen must invoke agent-gen then quickstart; events=%v", *events)
	}
}

// --- K7: runDispatchStop gate (AC-5) ---

// TestDispatchStop_AgentContext_Refuses pins AC-5: af dispatch stop refuses in agent context
// before touching tmux (zero KillSession), even with a live dispatcher marked present.
func TestDispatchStop_AgentContext_Refuses(t *testing.T) {
	fake := installFakeTmuxPresent(t, dispatchSessionName)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := runDispatchStop(cmd, nil)
	assertTeardownRefused(t, err, "af dispatch stop")
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("refused dispatch stop must record zero KillSession; ops=%v", fake.ops)
	}
}

// TestDispatchStop_OperatorContext_Unchanged pins AC-5's operator half: with no dispatcher
// running, the operator path is byte-for-byte the prior behavior ("dispatcher is not running").
func TestDispatchStop_OperatorContext_Unchanged(t *testing.T) {
	installFakeTmuxPresent(t) // no dispatcher present by default
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	err := runDispatchStop(cmd, nil)
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("operator dispatch stop with no dispatcher must error 'not running'; got %v", err)
	}
}

// locateRepoFile walks up from this test file's own directory (via runtime.Caller, so it is
// independent of the test's working directory) until it finds name at a directory level, and
// returns the absolute path. Used to read the repo-root agent-gen-all.sh script.
func locateRepoFile(t *testing.T, name string) string {
	t.Helper()
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(self)
	for {
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("%s not found walking up from %s", name, filepath.Dir(self))
		}
		dir = parent
	}
}

// --- agent-gen-all.sh stop section: each `af down --all` outcome ---

// stopSectionBlock returns the script's stop section, from its header up to the next section.
func stopSectionBlock(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(locateRepoFile(t, "agent-gen-all.sh"))
	if err != nil {
		t.Fatalf("read agent-gen-all.sh: %v", err)
	}
	var block []string
	in := false
	for _, l := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(l, "# --- Stop running agents"):
			in = true
		case strings.HasPrefix(l, "# --- Sync formulas from source"):
			if !in {
				t.Fatal("sync section precedes the stop section in agent-gen-all.sh")
			}
			return strings.Join(block, "\n")
		}
		if in {
			block = append(block, l)
		}
	}
	t.Fatal("agent-gen-all.sh has no stop section followed by the sync section")
	return ""
}

// The stub af bakes each row's exit code into its body and the environment is built from
// scratch, so neither a real af on the host PATH nor an inherited AF_* or TMUX can take part.
func TestAgentGenAll_StopSectionOutcomes(t *testing.T) {
	block := stopSectionBlock(t)
	if strings.Contains(block, "2>/dev/null") {
		t.Errorf("the stop section still discards af down's stderr:\n%s", block)
	}
	const notStopped = "agents not stopped: stopping the factory is an operator action and this is an agent session. Continuing; af will not be rebuilt."
	rows := []struct {
		name        string
		rc          int
		wantDoBuild string
		wantLine    bool
		wantStderr  string
	}{
		{"rc0_stopped", 0, "true", false, ""},
		{"rc3_refused", 3, "false", true, ""},
		{"rc1_failed", 1, "true", false, "warning: 'af down --all' exited 1; continuing\n"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			bin := t.TempDir()
			stub := fmt.Sprintf("#!/bin/sh\nexit %d\n", row.rc)
			if err := os.WriteFile(filepath.Join(bin, "af"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			c := exec.Command("bash", "-c", "set -euo pipefail\nDO_BUILD=true\n"+block+"\necho DO_BUILD=$DO_BUILD")
			c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
			c.Dir = t.TempDir()
			var stdout, stderr bytes.Buffer
			c.Stdout, c.Stderr = &stdout, &stderr
			if err := c.Run(); err != nil {
				t.Fatalf("stop section exited non-zero for af rc %d: %v\nstdout=%q\nstderr=%q", row.rc, err, stdout.String(), stderr.String())
			}
			lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
			if got := lines[len(lines)-1]; got != "DO_BUILD="+row.wantDoBuild {
				t.Errorf("last stdout line = %q, want %q", got, "DO_BUILD="+row.wantDoBuild)
			}
			sawLine := false
			for _, l := range lines {
				if l == notStopped {
					sawLine = true
				}
			}
			if sawLine != row.wantLine {
				t.Errorf("stdout has the not-stopped line = %v, want %v; stdout=%q", sawLine, row.wantLine, stdout.String())
			}
			if stderr.String() != row.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr.String(), row.wantStderr)
			}
		})
	}
}
