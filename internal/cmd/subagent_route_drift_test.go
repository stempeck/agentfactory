//go:build !integration

package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// A Claude Code session can `cd` below its agent directory. Every per-agent read and write of the route
// and its confirmation is about the agent, so a launch from a subdirectory decides, records and
// confirms exactly as one from the agent directory.

func srdDecideAt(t *testing.T, fx srdFixture, cwd, toolName, id, toolInput string) []byte {
	t.Helper()
	var out bytes.Buffer
	subagentRouteDecide(t.Context(), &out, toolName, cwd, id,
		srdLaunchPayload(t, toolName, cwd, id, toolInput), true, time.Now())
	return out.Bytes()
}

func srdMkdir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSubagentRouteDecide_DriftedCwdDecidesAsTheAgentDir(t *testing.T) {
	for _, sub := range []string{"work", filepath.Join("work", "deep")} {
		for i, row := range srdDecisionRows() {
			t.Run(sub+"/"+row.name, func(t *testing.T) {
				srdSetEnv(t, row.env)
				fx := srdNewFixture(t, srdFormula)
				srdArmRoute(t, fx.root, "on")
				if row.setup != nil {
					row.setup(t, fx)
				}
				tool := row.tool
				if tool == "" {
					tool = "Agent"
				}
				id := fmt.Sprintf("toolu_SRD_drift%02d", i)
				input := srdToolInput(t, srdDesc, row.input)
				cwd := srdMkdir(t, filepath.Join(fx.workDir, sub))
				out := srdDecideAt(t, fx, cwd, tool, id, input)
				srdCheckRow(t, fx, row, out, id, input)
				if srbExists(t, filepath.Join(cwd, ".runtime")) {
					t.Errorf("the decision wrote per-agent state under the drifted cwd %s", cwd)
				}
			})
		}
	}
}

// A fix that reads only the step label from the agent dir still passes the raw cwd to the model
// lookup, misses the agent's override marker, resolves the models.json pin instead and routes.
func TestSubagentRouteDecide_DriftedCwdReadsTheAgentDirMarker(t *testing.T) {
	srdSetEnv(t, srdGatewayEnv())
	fx := srdNewFixture(t, srdFormula)
	srdArmRoute(t, fx.root, "on")
	servedX := srdCovRow{class: "haiku", model: srdGwHaiku, served: true}
	srdWriteGatewayModels(t, fx.root)
	srdWriteCoverage(t, fx.root, srdProfile, srdCoverageBody(srdProfile, servedX), time.Now())
	srdWriteCoverage(t, fx.root, "ghost", srdCoverageBody("ghost", servedX), time.Now())
	if err := os.WriteFile(filepath.Join(srdMkdir(t, filepath.Join(fx.workDir, ".runtime")), "model_override"),
		[]byte("ghost\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const id = "toolu_SRD_drift_marker"
	input := srdToolInput(t, srdDesc, nil)
	out := srdDecideAt(t, fx, srdMkdir(t, filepath.Join(fx.workDir, "work")), "Agent", id, input)
	srdCheckRow(t, fx, srdRow{env: srdGatewayEnv(), want: srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		out, id, input)
}

func TestSubagentRouteDecide_DriftedCwdPanicRecordsNotExamined(t *testing.T) {
	srdSetEnv(t, srdDirectEnv())
	fx := srdNewFixture(t, srdFormula)
	srdArmRoute(t, fx.root, "on")
	orig := subagentRouteCheckpoint
	subagentRouteCheckpoint = func(s routeStage) {
		if s == routeStageAfterOptIn {
			panic("srd: forced panic after the opt-in")
		}
	}
	t.Cleanup(func() { subagentRouteCheckpoint = orig })

	const id = "toolu_SRD_drift_panic"
	out := srdDecideAt(t, fx, srdMkdir(t, filepath.Join(fx.workDir, "work")), "Agent", id, srdToolInput(t, srdDesc, nil))
	if len(out) != 0 {
		t.Errorf("a recovered panic must print zero bytes, got:\n%s", out)
	}
	recs := srdRouteRecords(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("a panic after the opt-in is known must write exactly one not-examined record; got %d: %+v", len(recs), recs)
	}
	srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionObserve, withheld: routeWithheldNotExamined, step: srdStep, toolUseID: id})
}

// A worktree agent's directory is under its worktree, not under the factory root that the cwd's
// .factory-root points at. The decoy label at the factory-root agent dir names a step that is not
// opted in, so a fix that joins the factory root stays silent.
func TestSubagentRouteDecide_WorktreeAgentDriftedCwd(t *testing.T) {
	root, agentDir := setupWorktreeFixture(t, srdAgent)
	var err error
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	if agentDir, err = filepath.EvalSymlinks(agentDir); err != nil {
		t.Fatal(err)
	}
	installMemStore(t)
	srdMkdir(t, config.StoreDir(root))
	srdMkdir(t, filepath.Join(root, ".runtime"))
	srdWriteAgents(t, root, srdFormula)
	srdWriteModels(t, root, `{"models":{},`+srdOptedInJSON+`}`)
	srdArmRoute(t, root, "on")
	srdSetEnv(t, srdDirectEnv())
	writeStepLabel(agentDir, srdStep)
	decoy := srdMkdir(t, config.AgentDir(root, srdAgent))
	writeStepLabel(decoy, "srd-other-step")

	fx := srdFixture{root: root, workDir: agentDir, agent: srdAgent}
	input := srdToolInput(t, srdDesc, nil)
	for i, cwd := range []string{agentDir, srdMkdir(t, filepath.Join(agentDir, "work"))} {
		id := fmt.Sprintf("toolu_SRD_wt%d", i)
		srdAssertRewrite(t, srdDecideAt(t, fx, cwd, "Agent", id, input), input)
		if !srbExists(t, filepath.Join(srbBreadcrumbDir(agentDir), id+".json")) {
			t.Errorf("launch from %s: no breadcrumb under the worktree agent dir", cwd)
		}
		if srbExists(t, filepath.Join(srbBreadcrumbDir(decoy), id+".json")) {
			t.Errorf("launch from %s: breadcrumb written under the factory-root agent dir", cwd)
		}
	}
	recs := srdRouteRecords(t, root, srdAgent)
	if len(recs) != 2 {
		t.Fatalf("want 2 route_model records, got %d: %+v", len(recs), recs)
	}
	for _, r := range recs {
		if r.StepLabel != srdStep {
			t.Errorf("record step_label = %q, want %q", r.StepLabel, srdStep)
		}
	}
}

// The real sling, prime and hook entry: a drifted launch's record carries the same instance, step,
// formula, worktree and session as one from the agent dir.
func TestSubagentRouteOptIn_DriftedCwdRoutesAndRecordsAsTheAgentDir(t *testing.T) {
	f := sroiNewFactory(t)
	sub := srdMkdir(t, filepath.Join(f.pluginDir, "src", "pkg"))

	sroiAssertRouted(t, f.pluginDir, "agent dir")
	sroiAssertRouted(t, sub, "drifted cwd")

	var fromDir, fromSub []string
	byID := map[string]int{}
	recs := srdRouteRecords(t, f.root, sroiPluginAgent)
	for i, r := range recs {
		byID[r.ToolUseID] = i
		switch {
		case strings.HasPrefix(r.ToolUseID, "toolu_sroi_agent_dir_"):
			fromDir = append(fromDir, r.ToolUseID)
		case strings.HasPrefix(r.ToolUseID, "toolu_sroi_drifted_cwd_"):
			fromSub = append(fromSub, r.ToolUseID)
		}
	}
	if len(fromDir) != len(sroiLaunches()) || len(fromSub) != len(sroiLaunches()) {
		t.Fatalf("route records: %d from the agent dir, %d from the drifted cwd; want %d each: %+v",
			len(fromDir), len(fromSub), len(sroiLaunches()), recs)
	}
	ref := recs[byID[fromDir[0]]]
	if ref.InstanceID == "" || ref.StepID == "" || ref.StepLabel != sroiPluginStep {
		t.Fatalf("the agent-dir record lacks its formula context: %+v", ref)
	}
	for _, id := range fromSub {
		r := recs[byID[id]]
		for _, c := range []struct{ field, got, want string }{
			{"instance_id", r.InstanceID, ref.InstanceID},
			{"step_id", r.StepID, ref.StepID},
			{"step_label", r.StepLabel, ref.StepLabel},
			{"formula", r.Formula, ref.Formula},
			{"worktree_id", r.WorktreeID, ref.WorktreeID},
			{"session_id", r.SessionID, ref.SessionID},
			{"model", r.Model, ref.Model},
			{"model_source", r.ModelSource, ref.ModelSource},
		} {
			if c.got != c.want {
				t.Errorf("drifted record %s %s = %q, want the agent-dir record's %q", id, c.field, c.got, c.want)
			}
		}
	}
}

func TestSubagentRouteObserve_DriftedCwdFindsTheAgentDirBreadcrumb(t *testing.T) {
	fx := newLifecycleFixture(t)
	gateOn(t, fx.root)
	epic, err := fx.mem.Create(t.Context(), issuestore.CreateParams{
		Title: "Formula: sro-drift", Type: issuestore.TypeEpic,
		Labels: []string{"formula-instance"}, Assignee: fx.agent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srdMkdir(t, filepath.Join(fx.workDir, ".runtime")), "hooked_formula"),
		[]byte(epic.ID), 0o644); err != nil {
		t.Fatal(err)
	}

	const id = "toolu_SRO_DRIFT"
	crumb := sroBreadcrumbPath(fx.workDir, id)
	sroPlantFile(t, crumb, sroStep)
	sub := srdMkdir(t, filepath.Join(fx.workDir, "work"))
	sroObserve(t, sroPayload(sub, `"`+id+`"`, sroResponse(sroResolvedModel)))

	recs := sroConfirmations(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("want 1 confirmation from a drifted PostToolUse cwd, got %d: %+v", len(recs), recs)
	}
	sroAssertConfirmation(t, recs[0], id, sroResolvedModel)
	if recs[0].InstanceID != epic.ID {
		t.Errorf("confirmation instance_id = %q, want the agent dir's hooked formula %q", recs[0].InstanceID, epic.ID)
	}
	if srbExists(t, crumb) {
		t.Error("the confirmed breadcrumb was not removed from the agent dir")
	}
	if srbExists(t, filepath.Join(sub, ".runtime")) {
		t.Errorf("the observer wrote per-agent state under the drifted cwd %s", sub)
	}
}

// End to end: a route decided from a subdirectory is confirmed whichever directory the PostToolUse
// call carries.
func TestSubagentRouteBreadcrumb_DriftedRouteConfirms(t *testing.T) {
	for _, observeFrom := range []string{"the same drifted cwd", "the agent dir"} {
		t.Run(observeFrom, func(t *testing.T) {
			fx := srbRoutingFixture(t)
			gateOn(t, fx.root)
			sub := srdMkdir(t, filepath.Join(fx.workDir, "work"))
			id := "toolu_SRB_drift_" + strings.ReplaceAll(observeFrom, " ", "_")

			var out bytes.Buffer
			subagentRouteDecide(t.Context(), &out, "Agent", sub, id, srbLaunchPayload(t, sub, id), true, time.Now())
			if !strings.Contains(out.String(), `"model":"haiku"`) {
				t.Fatalf("a launch from %s was not routed:\n%s", sub, out.String())
			}
			if !srbExists(t, filepath.Join(srbBreadcrumbDir(fx.workDir), id+".json")) {
				t.Errorf("no breadcrumb under the agent dir %s", fx.workDir)
			}
			if srbExists(t, filepath.Join(sub, ".runtime")) {
				t.Errorf("the route wrote per-agent state under the drifted cwd %s", sub)
			}

			cwd := sub
			if observeFrom == "the agent dir" {
				cwd = fx.workDir
			}
			sroObserve(t, sroPayload(cwd, `"`+id+`"`, sroResponse(sroResolvedModel)))
			recs := sroConfirmations(t, fx.root, fx.agent)
			if len(recs) != 1 || recs[0].ToolUseID != id || recs[0].StepLabel != srbStep {
				t.Errorf("want one confirmation of %s at step %s, got %+v", id, srbStep, recs)
			}
		})
	}
}
