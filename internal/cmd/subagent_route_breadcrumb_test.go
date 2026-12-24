//go:build !integration

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

const (
	srbFormula     = "srb-fixture"
	srbStep        = "srb-verify"
	srbDescription = "SRB Fixture Verifier"
)

func srbBreadcrumbDir(workDir string) string {
	return filepath.Join(workDir, ".runtime", "subagent_route")
}

func srbPlantBreadcrumb(t *testing.T, workDir, toolUseID, step string, mtime time.Time) string {
	t.Helper()
	dir := srbBreadcrumbDir(workDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"step_label": step})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, toolUseID+".json")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

// srbRoutingFixture is the smallest factory on which an opted-in launch is routed: no base URL, an
// empty Haiku key and every force key exported empty, so no coverage record is read.
// The ANTHROPIC_* keys are set explicitly because they leak from the shell that runs the tests.
func srbRoutingFixture(t *testing.T) lifecycleFixture {
	t.Helper()
	fx := newLifecycleFixture(t)
	writeAgentsJSON(t, fx.root, `{"agents":{"`+fx.agent+`":{"type":"autonomous","description":"test agent",`+
		`"formula":"`+srbFormula+`"}}}`)
	if err := os.WriteFile(tokenomicsGateFile(fx.root), []byte("on\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.StartupConfigPath(fx.root),
		[]byte(`{"tokenomics":{"enabled":"on","subagent_route":"on"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadStartupConfig(fx.root); err != nil {
		t.Fatalf("the fixture's startup.json does not load: %v", err)
	}
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", "claude-opus-4-5")
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", "")
	for _, k := range config.SubagentRouteForceEnvVars {
		t.Setenv(k, "")
	}
	if err := os.WriteFile(config.ModelsConfigPath(fx.root),
		[]byte(`{"models":{},"haiku_subagent_steps":{"`+fx.agent+`":["`+srbStep+`"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeStepLabel(fx.workDir, srbStep)
	return fx
}

func srbLaunchPayload(t *testing.T, workDir, toolUseID string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id":      "sess-srb",
		"hook_event_name": "PreToolUse",
		"tool_name":       "Agent",
		"cwd":             workDir,
		"tool_use_id":     toolUseID,
		"tool_input": map[string]any{
			"description":   srbDescription,
			"prompt":        "verify the claims",
			"subagent_type": "general-purpose",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func srbExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("stat %s: %v", path, err)
	}
	return err == nil
}

// TestSubagentRouteBreadcrumb_SweepAtNextWrite pins R22: a launch that never reaches PostToolUse leaves
// its breadcrumb behind, and the only bound on that is the sweep the NEXT breadcrumb write runs.
func TestSubagentRouteBreadcrumb_SweepAtNextWrite(t *testing.T) {
	fx := srbRoutingFixture(t)
	now := time.Now()

	old := srbPlantBreadcrumb(t, fx.workDir, "toolu_SRB_OLD", srbStep,
		now.Add(-dispatchReservationSafetyTTL-time.Minute))
	young := srbPlantBreadcrumb(t, fx.workDir, "toolu_SRB_YOUNG", srbStep,
		now.Add(-dispatchReservationSafetyTTL+10*time.Minute))
	future := srbPlantBreadcrumb(t, fx.workDir, "toolu_SRB_FUTURE", srbStep, now.Add(time.Hour))

	const id = "toolu_SRB_NEW"
	var out bytes.Buffer
	subagentRouteDecide(t.Context(), &out, "Agent", fx.workDir, id, srbLaunchPayload(t, fx.workDir, id), true, now)

	if !strings.Contains(out.String(), `"model":"haiku"`) {
		t.Errorf("the matching launch was not routed, so no breadcrumb write ran to sweep anything; output:\n%q",
			out.String())
	}
	var routed int
	for _, r := range dispatchInterventionRecords(t, fx.root, fx.agent) {
		if r.Action == telemetry.ActionRouteModel {
			routed++
		}
	}
	if routed != 1 {
		t.Errorf("want 1 route_model record for the routed launch, got %d", routed)
	}

	raw, err := os.ReadFile(filepath.Join(srbBreadcrumbDir(fx.workDir), id+".json"))
	if err != nil {
		t.Errorf("the routed launch left no breadcrumb for af subagent-observe to confirm: %v", err)
	} else {
		var crumb struct {
			StepLabel string `json:"step_label"`
		}
		if err := json.Unmarshal(raw, &crumb); err != nil || crumb.StepLabel != srbStep {
			t.Errorf("breadcrumb = %s (err %v); want a JSON object whose step_label is %q", raw, err, srbStep)
		}
	}

	if srbExists(t, old) {
		t.Errorf("a breadcrumb older than dispatchReservationSafetyTTL (%s) survived the next write's sweep", dispatchReservationSafetyTTL)
	}
	if !srbExists(t, young) {
		t.Error("the sweep removed a breadcrumb younger than dispatchReservationSafetyTTL; its launch may still confirm")
	}
	if !srbExists(t, future) {
		t.Error("the sweep removed a breadcrumb whose mtime lies in the future; sinceNotBefore clamps that to zero age")
	}
}

func TestSubagentRouteBreadcrumb_CleanupRuntimeArtifacts(t *testing.T) {
	cwd := t.TempDir()
	srbPlantBreadcrumb(t, cwd, "toolu_SRB_DONE", srbStep, time.Now())

	cleanupRuntimeArtifacts(cwd)

	if _, err := os.Stat(srbBreadcrumbDir(cwd)); !os.IsNotExist(err) {
		t.Fatalf("cleanupRuntimeArtifacts left .runtime/subagent_route behind (stat err=%v); a completed formula "+
			"must not carry route breadcrumbs into the next", err)
	}
}

func TestSubagentRouteBreadcrumb_ClearMissingTreeIsNotAnError(t *testing.T) {
	workDir := t.TempDir()
	srbPlantBreadcrumb(t, workDir, "toolu_SRB_A", srbStep, time.Now())
	srbPlantBreadcrumb(t, workDir, "toolu_SRB_B", "srb.other", time.Now())
	sibling := filepath.Join(workDir, ".runtime", dispatchLastRefusalName)
	if err := os.WriteFile(sibling, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	clearSubagentRouteBreadcrumbs(workDir)

	if _, err := os.Stat(srbBreadcrumbDir(workDir)); !os.IsNotExist(err) {
		t.Errorf("clearSubagentRouteBreadcrumbs left .runtime/subagent_route behind (stat err=%v)", err)
	}
	if !srbExists(t, sibling) {
		t.Error("clearSubagentRouteBreadcrumbs removed a sibling .runtime file; it owns only the subagent_route tree")
	}

	clearSubagentRouteBreadcrumbs(workDir)

	bare := t.TempDir()
	clearSubagentRouteBreadcrumbs(bare)
	if srbExists(t, filepath.Join(bare, ".runtime")) {
		t.Error("clearing a missing tree created .runtime; a clear must not leave anything behind")
	}
}
