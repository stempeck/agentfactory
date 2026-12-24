//go:build !integration

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

const srcCapMain = "cap-main-m1"

// srcRunCarrier drives the real hook entry point. runDispatchAdmitCmd reads cmd.Context() and
// cmd.OutOrStdout(), so a nil command (the retire template's shortcut) is not an option here.
func srcRunCarrier(t *testing.T, raw []byte) []byte {
	t.Helper()
	stdinFromBytes(t, raw)
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := runDispatchAdmitCmd(cmd, nil); err != nil {
		t.Fatalf("runDispatchAdmitCmd returned an error; a hook exits 0 whatever happens: %v", err)
	}
	return buf.Bytes()
}

// srcArmLimitedRoute is the synthetic limited profile: the gate side is a cap backend with a pool and
// a lean launcher (armTokenomics writes no subagent_route key, so the switch rests on its default),
// and the route side is a hook env whose Haiku id a current coverage record serves.
func srcArmLimitedRoute(t *testing.T, fx srdFixture, now time.Time) {
	t.Helper()
	fakeSubagentQuietEvidence(t)
	armTokenomics(t, fx.root, 10, 1)
	writeCapBackendModels(t, fx.root)
	srdOptIn(t, fx.root)
	old := now.Add(-time.Hour)
	if err := os.Chtimes(config.ModelsConfigPath(fx.root), old, old); err != nil {
		t.Fatal(err)
	}
	plantSessionSnapshot(t, fx.root, fx.agent, "sessa", 10, 1000, now.Add(-10*time.Second), now)
	srdSetEnv(t, srdEnv{base: capBackendKey, model: srcCapMain, haiku: srdGwHaiku})
	srdWriteCoverage(t, fx.root, "cap",
		srdCoverageBody("cap", srdCovRow{class: "haiku", model: srdGwHaiku, served: true}), now)
}

func srcSequentialDeny(t *testing.T) []byte {
	t.Helper()
	var want bytes.Buffer
	emitDispatchDeny(&want, dispatchDenyReason(capBackendKey, tokenomics.BackendVerdict{Reason: reasonSequentialOnly}))
	return want.Bytes()
}

func TestSubagentRouteCarrier_RefusalBytesUnchanged(t *testing.T) {
	now := time.Now()
	fx := srdNewFixture(t, srdFormula)
	srcArmLimitedRoute(t, fx, now)
	if !claimSubagentSlot(reservationDir(fx.workDir, capBackendKey), dispatchReservationSafetyTTL, now) {
		t.Fatal("precondition: could not plant a held slot")
	}

	const id = "toolu_SRC_refused"
	out := srcRunCarrier(t, srdLaunchPayload(t, "Agent", fx.workDir, id, srdToolInput(t, srdDesc, nil)))

	if want := srcSequentialDeny(t); !bytes.Equal(out, want) {
		t.Errorf("a refused launch must print exactly the gate's bytes.\n got: %q\nwant: %q", out, want)
	}
	if bytes.Contains(out, []byte("updatedInput")) {
		t.Errorf("a refused launch carries a rewrite:\n%s", out)
	}
	if recs := srdRouteRecords(t, fx.root, fx.agent); len(recs) != 0 {
		t.Errorf("the decision ran on a refused launch: %d route records %+v", len(recs), recs)
	}
	if refusals := dispatchRefusals(t, fx.root, fx.agent); len(refusals) != 1 {
		t.Errorf("the gate wrote %d refusal records, want 1", len(refusals))
	}
}

func TestSubagentRouteCarrier_OversizeKeepsGateAndRecordsNotExamined(t *testing.T) {
	now := time.Now()
	fx := srdNewFixture(t, srdFormula)
	srcArmLimitedRoute(t, fx, now)

	const id = "toolu_SRC_oversize"
	input := srdToolInput(t, srdDesc, map[string]any{"prompt": strings.Repeat("p", 2*subagentLaunchPayloadLimit)})
	raw := srdLaunchPayload(t, "Agent", fx.workDir, id, input)
	if len(raw) <= subagentLaunchPayloadLimit {
		t.Fatalf("fixture payload is %d bytes, not over the %d-byte bound", len(raw), subagentLaunchPayloadLimit)
	}
	out := srcRunCarrier(t, raw)

	if len(out) != 0 {
		t.Errorf("an oversize launch the gate admits must print nothing, got %d bytes:\n%.400s", len(out), out)
	}
	ledger := reservationDir(fx.workDir, capBackendKey)
	claim, ok := readSlotClaim(ledger)
	if !ok {
		t.Fatal("the gate claimed no slot for the oversize launch; its payload must be decoded whole at any size")
	}
	if claim.ToolUseID != id {
		t.Errorf("slot claim carries tool_use_id %q, want %q (the gate's p lost its id over the bound)", claim.ToolUseID, id)
	}
	if names := ledgerNames(t, ledger); !reflect.DeepEqual(names, []string{sequentialClaimName, sequentialSlotName}) {
		t.Errorf("cap ledger = %v, want exactly [%s %s]", names, sequentialClaimName, sequentialSlotName)
	}
	recs := srdRouteRecords(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("an armed oversize launch must write exactly one not-examined record, got %d: %+v", len(recs), recs)
	}
	srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionObserve, withheld: routeWithheldNotExamined,
		step: srdStep, toolUseID: id})
}

func TestSubagentRouteCarrier_LimitedProfileOneSlotClaim(t *testing.T) {
	now := time.Now()
	fx := srdNewFixture(t, srdFormula)
	srcArmLimitedRoute(t, fx, now)
	ledger := reservationDir(fx.workDir, capBackendKey)

	const first = "toolu_SRC_first"
	input := srdToolInput(t, srdDesc, nil)
	out := srcRunCarrier(t, srdLaunchPayload(t, "Agent", fx.workDir, first, input))
	srdAssertRewrite(t, out, input)
	recs := srdRouteRecords(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("a changed launch wrote %d route records, want 1 route_model", len(recs))
	}
	srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionRouteModel, step: srdStep,
		toolUseID: first, from: srcCapMain, to: srdGwHaiku})

	if names := ledgerNames(t, ledger); !reflect.DeepEqual(names, []string{sequentialClaimName, sequentialSlotName}) {
		t.Errorf("cap ledger after the changed launch = %v, want exactly one claim [%s %s]",
			names, sequentialClaimName, sequentialSlotName)
	}
	if claim, ok := readSlotClaim(ledger); !ok || claim.ToolUseID != first {
		t.Errorf("slot claim = %+v (ok=%v), want one claim for %q", claim, ok, first)
	}

	const second = "toolu_SRC_second"
	out = srcRunCarrier(t, srdLaunchPayload(t, "Agent", fx.workDir, second, input))
	if want := srcSequentialDeny(t); !bytes.Equal(out, want) {
		t.Errorf("a second launch while the changed one holds the slot must be refused with the gate's bytes.\n got: %q\nwant: %q",
			out, want)
	}
	if claim, ok := readSlotClaim(ledger); !ok || claim.ToolUseID != first {
		t.Errorf("after the refused second launch the slot claim = %+v (ok=%v), want still %q", claim, ok, first)
	}
	if recs := srdRouteRecords(t, fx.root, fx.agent); len(recs) != 1 {
		t.Errorf("the refused second launch changed the route record count to %d, want 1", len(recs))
	}
}

func TestSubagentRouteCarrier_OptedInStepRewritesModel(t *testing.T) {
	srdSetEnv(t, srdDirectEnv())
	fx := srdNewFixture(t, srdFormula)
	srdArmRoute(t, fx.root, "on")

	const id = "toolu_SRC_fixture"
	input := srdToolInput(t, srdDesc, map[string]any{"run_in_background": true})
	out := srcRunCarrier(t, srdLaunchPayload(t, "Agent", fx.workDir, id, input))

	got := srdAssertRewrite(t, out, input)
	if got != nil {
		if !bytes.Equal(got["run_in_background"], []byte("true")) {
			t.Errorf("the member the code does not know came back as %s, want the received bytes true",
				got["run_in_background"])
		}
		var model string
		if err := json.Unmarshal(got["model"], &model); err != nil || model != "haiku" {
			t.Errorf("model = %s, want \"haiku\"", got["model"])
		}
	}
	recs := srdRouteRecords(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("want exactly 1 route_model record, got %d: %+v", len(recs), recs)
	}
	srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionRouteModel, step: srdStep,
		toolUseID: id, from: srdMain, to: srdHaiku})
}
