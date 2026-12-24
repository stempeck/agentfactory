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
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

const (
	sroStep          = "sro-verify"
	sroResolvedModel = "claude-haiku-4-5"
)

func sroBreadcrumbPath(workDir, toolUseID string) string {
	return filepath.Join(workDir, ".runtime", "subagent_route", toolUseID+".json")
}

func sroPlantFile(t *testing.T, path, step string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"step_label": step})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func sroPayload(workDir, toolUseIDJSON, toolResponseJSON string) subagentObservePayload {
	p := subagentObservePayload{ToolName: "Agent", Cwd: workDir}
	if toolUseIDJSON != "" {
		p.ToolUseID = json.RawMessage(toolUseIDJSON)
	}
	if toolResponseJSON != "" {
		p.ToolResponse = json.RawMessage(toolResponseJSON)
	}
	return p
}

func sroObserve(t *testing.T, p subagentObservePayload) string {
	t.Helper()
	var out bytes.Buffer
	if err := runSubagentObserveCore(t.Context(), &out, p); err != nil {
		t.Fatalf("the observer returned an error; ADR-007 says a hook never blocks: %v", err)
	}
	return out.String()
}

func sroConfirmations(t *testing.T, root, agent string) []telemetry.StepEvent {
	t.Helper()
	var out []telemetry.StepEvent
	for _, r := range dispatchInterventionRecords(t, root, agent) {
		if r.Action == telemetry.ActionObserve && r.ToolUseID != "" {
			out = append(out, r)
		}
	}
	return out
}

func sroResponse(model string) string {
	return `{"resolvedModel":"` + model + `","status":"completed","content":[{"type":"text","text":"done"}]}`
}

// sroAssertConfirmation checks one confirmation record against D17 and R-8: dispatch/observe with the
// efficiency objective, carrying the launch's id and step and nothing a withheld decision carries.
func sroAssertConfirmation(t *testing.T, rec telemetry.StepEvent, toolUseID, resolved string) {
	t.Helper()
	if rec.Mechanism != string(tokenomics.MechanismDispatch) {
		t.Errorf("confirmation Mechanism = %q, want %q", rec.Mechanism, tokenomics.MechanismDispatch)
	}
	if rec.Objective != telemetry.ObjectiveEfficiency {
		t.Errorf("confirmation Objective = %q, want %q (R-8: no route record keeps the capacity pre-stamp)",
			rec.Objective, telemetry.ObjectiveEfficiency)
	}
	if rec.ToolUseID != toolUseID {
		t.Errorf("confirmation tool_use_id = %q, want %q", rec.ToolUseID, toolUseID)
	}
	if rec.StepLabel != sroStep {
		t.Errorf("confirmation step_label = %q, want the breadcrumb's %q", rec.StepLabel, sroStep)
	}
	if rec.ResolvedModel != resolved {
		t.Errorf("confirmation resolved_model = %q, want %q", rec.ResolvedModel, resolved)
	}
	if rec.RouteWithheld != "" {
		t.Errorf("confirmation carries route_withheld = %q; only a withheld decision does", rec.RouteWithheld)
	}
	if rec.Verb != "subagent-observe" {
		t.Errorf("confirmation verb = %q, want subagent-observe from its own withVerbTelemetry", rec.Verb)
	}
}

func TestSubagentRouteObserve_ConfirmsOnceAndRemovesBreadcrumb(t *testing.T) {
	t.Run("a breadcrumb is confirmed once and removed", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		gateOn(t, fx.root)

		// The store knows this instance under a different name than af done's cache does, so the record
		// shows which of the two the confirmation asked: the store lookup can wait 30 s on a hook.
		epic, err := fx.mem.Create(t.Context(), issuestore.CreateParams{
			Title: "Formula: sro-store-title", Type: issuestore.TypeEpic,
			Labels: []string{"formula-instance"}, Assignee: fx.agent,
		})
		if err != nil {
			t.Fatal(err)
		}
		runtimeDir := filepath.Join(fx.workDir, ".runtime")
		if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runtimeDir, "hooked_formula"), []byte(epic.ID), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runtimeDir, "last_closed_step"),
			[]byte(`{"id":"s1","formula":"Formula: sro-cached"}`), 0o644); err != nil {
			t.Fatal(err)
		}

		const id = "toolu_SRO_ONCE"
		crumb := sroBreadcrumbPath(fx.workDir, id)
		sroPlantFile(t, crumb, sroStep)
		p := sroPayload(fx.workDir, `"`+id+`"`, sroResponse(sroResolvedModel))

		if out := sroObserve(t, p); out != "" {
			t.Errorf("the confirmation wrote to the hook's stdout; it is a record, never counsel:\n%s", out)
		}

		recs := sroConfirmations(t, fx.root, fx.agent)
		if len(recs) != 1 {
			t.Fatalf("want exactly 1 dispatch/observe confirmation for %s, got %d: %+v", id, len(recs), recs)
		}
		sroAssertConfirmation(t, recs[0], id, sroResolvedModel)
		if f := recs[0].Formula; f != "" && f != "sro-cached" {
			t.Errorf("confirmation formula = %q; want the store-free hookedFormulaName (sro-cached) or unset, never "+
				"instanceFormulaName's store lookup", f)
		}
		if _, err := os.Stat(crumb); !os.IsNotExist(err) {
			t.Errorf("the confirmed breadcrumb was not removed (stat err=%v)", err)
		}

		sroObserve(t, p)
		if got := len(sroConfirmations(t, fx.root, fx.agent)); got != 1 {
			t.Errorf("a second PostToolUse for the same launch wrote another confirmation: %d records, want 1", got)
		}
	})

	t.Run("a resolvedModel cost.ValidModelID rejects is not recorded", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		gateOn(t, fx.root)

		const id = "toolu_SRO_BADMODEL"
		crumb := sroBreadcrumbPath(fx.workDir, id)
		sroPlantFile(t, crumb, sroStep)
		sroObserve(t, sroPayload(fx.workDir, `"`+id+`"`, sroResponse("../../etc/passwd")))

		recs := sroConfirmations(t, fx.root, fx.agent)
		if len(recs) != 1 {
			t.Fatalf("want exactly 1 confirmation (D31: written without resolved_model), got %d: %+v", len(recs), recs)
		}
		sroAssertConfirmation(t, recs[0], id, "")
		if _, err := os.Stat(crumb); !os.IsNotExist(err) {
			t.Errorf("the breadcrumb was not removed (stat err=%v)", err)
		}
	})
}

func TestSubagentRouteObserve_BreadcrumbWithoutStepIgnored(t *testing.T) {
	fx := newLifecycleFixture(t)
	gateOn(t, fx.root)

	const id = "toolu_SRO_UNKNOWN"
	crumb := sroBreadcrumbPath(fx.workDir, id)
	sroPlantFile(t, crumb, "")

	sroObserve(t, sroPayload(fx.workDir, `"`+id+`"`, sroResponse(sroResolvedModel)))

	if recs := sroConfirmations(t, fx.root, fx.agent); len(recs) != 0 {
		t.Errorf("a breadcrumb naming no step produced %d confirmations, want 0: %+v", len(recs), recs)
	}
	if _, err := os.Stat(crumb); !os.IsNotExist(err) {
		t.Errorf("a breadcrumb that can never confirm was left for the sweep (D26: removed, nothing written; stat err=%v)", err)
	}
}

func TestSubagentRouteObserve_TraversalIdRefused(t *testing.T) {
	fx := newLifecycleFixture(t)
	gateOn(t, fx.root)

	victim := filepath.Join(fx.workDir, ".runtime", "victim.json")
	sroPlantFile(t, victim, sroStep)
	long := strings.Repeat("a", 129)
	tooLong := sroBreadcrumbPath(fx.workDir, long)
	sroPlantFile(t, tooLong, sroStep)

	for _, id := range []string{"../victim", long} {
		sroObserve(t, sroPayload(fx.workDir, `"`+id+`"`, sroResponse(sroResolvedModel)))
	}

	if recs := sroConfirmations(t, fx.root, fx.agent); len(recs) != 0 {
		t.Errorf("an id outside ^[A-Za-z0-9_-]{1,128}$ was confirmed: %d records: %+v", len(recs), recs)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a ../ id removed a file outside .runtime/subagent_route: %v", err)
	}
	if _, err := os.Stat(tooLong); err != nil {
		t.Errorf("a 129-byte id was read and removed: %v", err)
	}

	// The refusal above must be the shape check and not an observer that confirms nothing.
	const id = "toolu_SRO_VALID"
	crumb := sroBreadcrumbPath(fx.workDir, id)
	sroPlantFile(t, crumb, sroStep)
	sroObserve(t, sroPayload(fx.workDir, `"`+id+`"`, sroResponse(sroResolvedModel)))
	recs := sroConfirmations(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("positive control: a well-shaped id with a breadcrumb gave %d confirmations, want 1", len(recs))
	}
	sroAssertConfirmation(t, recs[0], id, sroResolvedModel)
}

// TestSubagentRouteObserve_NonObjectToolResponseKeepsRelay pins that the two new payload members can
// never silence the refusal relay: both are json.RawMessage (D42), so no host type change fails the
// payload decode, and a confirmation that cannot read resolvedModel still writes (D31).
func TestSubagentRouteObserve_NonObjectToolResponseKeepsRelay(t *testing.T) {
	rows := []struct {
		name         string
		toolUseID    string
		toolResponse string
		breadcrumb   string
	}{
		{name: "string tool_response with a breadcrumb", toolUseID: `"toolu_SRO_STR"`, toolResponse: `"done"`,
			breadcrumb: "toolu_SRO_STR"},
		{name: "array tool_response", toolUseID: `"toolu_SRO_ARR"`, toolResponse: `[1,2]`},
		{name: "null tool_response", toolUseID: `"toolu_SRO_NULL"`, toolResponse: `null`},
		{name: "non-string tool_use_id", toolUseID: `12345`, toolResponse: sroResponse(sroResolvedModel)},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			fx, _, _ := primedFixture(t, 90)
			gateOn(t, fx.root)
			armAdvisoryPolicy(t, fx.root, advisoryMarginPct, advisoryMinRuns, map[string]string{"dispatch": "on"})
			seedRecordedRefusal(t, fx.workDir, "", time.Now())
			sends := captureSubagentMail(t)
			if row.breadcrumb != "" {
				sroPlantFile(t, sroBreadcrumbPath(fx.workDir, row.breadcrumb), sroStep)
			}

			out := sroObserve(t, sroPayload(fx.workDir, row.toolUseID, row.toolResponse))

			if len(*sends) != 1 {
				t.Fatalf("a completion carrying tool_use_id=%s tool_response=%s after a recorded refusal produced "+
					"%d counsels, want 1", row.toolUseID, row.toolResponse, len(*sends))
			}
			if (*sends)[0].subject != "TOKENOMICS_DISPATCH" {
				t.Errorf("subject = %q, want TOKENOMICS_DISPATCH", (*sends)[0].subject)
			}
			assertNoBlockingDecision(t, out)

			if row.breadcrumb == "" {
				return
			}
			recs := sroConfirmations(t, fx.root, fx.agent)
			if len(recs) != 1 {
				t.Fatalf("a breadcrumb with a non-object tool_response gave %d confirmations, want 1 without "+
					"resolved_model (D31)", len(recs))
			}
			sroAssertConfirmation(t, recs[0], row.breadcrumb, "")
		})
	}
}

func TestSubagentRouteObserve_LandsWithTelemetryOff(t *testing.T) {
	rows := []struct {
		name    string
		startup string
	}{
		{name: "telemetry off, dispatch mechanism off"},
		{name: "startup.json that does not load", startup: "{not json"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			fx := newLifecycleFixture(t)
			if telemetryFactoryEnabled(fx.root) {
				t.Fatal("fixture: the telemetry gate is on; this test is about the un-gated writer")
			}
			if row.startup != "" {
				if err := os.WriteFile(config.StartupConfigPath(fx.root), []byte(row.startup), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := config.LoadStartupConfig(fx.root); err == nil {
					t.Fatal("fixture: the startup.json was meant not to load")
				}
			}

			const id = "toolu_SRO_DARK"
			crumb := sroBreadcrumbPath(fx.workDir, id)
			sroPlantFile(t, crumb, sroStep)
			sroObserve(t, sroPayload(fx.workDir, `"`+id+`"`, sroResponse(sroResolvedModel)))

			recs := sroConfirmations(t, fx.root, fx.agent)
			if len(recs) != 1 {
				t.Fatalf("want 1 confirmation with telemetry off and before the startup/dispatch-off returns, got %d",
					len(recs))
			}
			sroAssertConfirmation(t, recs[0], id, sroResolvedModel)
			if _, err := os.Stat(crumb); !os.IsNotExist(err) {
				t.Errorf("the breadcrumb was not removed (stat err=%v)", err)
			}
		})
	}
}
