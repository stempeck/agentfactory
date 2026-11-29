# pre-upgrade-store

A telemetry store in the record format the binary at `deff10ee` (the #780 Phase 3 merge base) writes,
before any cost record existed (#780 RL-108). It has no `cost_rule`, no `cost/` file and no cost kinds.
`TestReportOverPreUpgradeStore` and `TestDecisionsOverPreUpgradeStore` (`internal/cmd`) copy it into a
temporary factory. Phase 7's upgrade tests reuse it.

## Contents

- `steps/alpha.jsonl`, `steps/beta.jsonl`: records for two agents of formula `pre-upgrade`. Every kind
  `deff10ee` writes is present (`instance_start`, `session_start`, `startup_end`, `step_start`,
  `step_end`, `intervention`, `instance_end`), with the #622 occupancy fields, the #668 generation,
  digest and intervention fields and the #678 attribution fields. Step statuses `closed`, `skipped` and
  `gate-waiting` all appear. alpha's run `af-pre-a1` ends with an improvement-session `step_end`.
  beta's run `af-pre-b2` leaves its step open. All timestamps are fixed (2026-08-03).
- `report-before.json`: the raw stdout of `af telemetry report --json` from the `deff10ee` binary over
  this store.
- `decisions-before.json`: `{"band": <raw stdout of af telemetry band --json>, "compare": <raw stdout of
  af telemetry compare --json --formula pre-upgrade --surface a --before af-pre-a1 --after af-pre-b1>}`.
  Admission is printed by no command. Phase 2's `TestDecisionOutputUnchangedByCostRecords` pins it.

The open row's `duration_ms` in `report-before.json` depends on the clock. The tests compare it, and any
other clock-derived value, by type only. Both `.json` files have `manifest.json` entries (`not-otlp`,
`synthetic`). The `.jsonl` files are outside the manifest walk.

## How they were produced

1. `git archive deff10ee | tar -x` into a fresh `mktemp -d` directory outside every factory tree.
2. In that tree, `CGO_ENABLED=0 go build ./cmd/af`. This host mounts `/tmp` noexec, so the binary was
   copied to a second, exec-capable temp directory, also outside every factory tree.
3. The step records were written by the throwaway program below, run with `go run` inside the
   extracted `deff10ee` tree, so the bytes come from that tree's `telemetry.AppendEvent`. The lifecycle
   verbs (`af sling`, `af prime`, `af done`) cannot be driven headless here.
4. A hand-written scratch factory under the temp directory: `.agentfactory/factory.json`
   (`{"type":"factory","version":1,"name":"preupgrade"}`), `.agentfactory/agents.json` listing `alpha`
   and `beta`, and the two step files copied to `.agentfactory/telemetry/steps/`. No `af install --init`.
5. From the scratch factory root, with `AF_ROOT` unset (`env -i` with only `PATH`, plus `HOME` and
   `CLAUDE_CONFIG_DIR` pointed at empty temp directories): `af telemetry rebuild` first (no digest is
   committed), then `af telemetry report --json`, `af telemetry band --json` and the `compare` above.
6. Checked that no output holds `"state":"error"`, and that no file here holds a private or temp path.
   Then both temp directories were deleted.

To regenerate, repeat the steps. A different binary or a different clock changes only the
clock-derived values, which the tests compare by type.

```go
// Command pregen writes the pre-upgrade store fixture with this tree's telemetry package.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

var t0 = time.Date(2026, 8, 3, 9, 0, 0, 0, time.UTC)

func ts(d time.Duration) string { return t0.Add(d).Format(telemetry.TimestampLayout) }
func i64(v int64) *int64        { return &v }
func f64(v float64) *float64    { return &v }

const (
	formula   = "pre-upgrade"
	digest    = "3f6c1d2a9b8e7f60514233a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8"
	slingDig  = "9a8b7c6d5e4f30211203f4e5d6c7b8a99a8b7c6d5e4f30211203f4e5d6c7b8a9"
	checkout  = "1111111111111111111111111111111111111111"
	base      = "2222222222222222222222222222222222222222"
	model     = "claude-opus-4-7"
	hostVer   = "2.1.230"
	afVersion = "dev"
	afCommit  = "unknown"
)

func must(dir string, ev telemetry.StepEvent) {
	ev.V = telemetry.SchemaVersion
	if err := telemetry.AppendEvent(dir, ev); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(dir, agent, wt, inst, sid string, off time.Duration, complete bool, labels []string, measured bool) {
	id := func(e telemetry.StepEvent) telemetry.StepEvent {
		e.Agent, e.WorktreeID, e.InstanceID, e.Model, e.ModelSource = agent, wt, inst, model, telemetry.ModelSourceModelsJSON
		if e.Formula == "" && e.Event != telemetry.EventSessionStart && e.Event != telemetry.EventStartupEnd {
			e.Formula = formula
		}
		return e
	}
	must(dir, id(telemetry.StepEvent{Event: telemetry.EventInstanceStart, TS: ts(off), Verb: "sling", VerbMS: 140,
		FormulaDigest: digest, AFVersion: afVersion, AFCommit: afCommit, TokenomicsState: telemetry.TokenomicsStateOn,
		CheckoutCommit: checkout, SlingDigest: slingDig}))
	must(dir, id(telemetry.StepEvent{Event: telemetry.EventSessionStart, TS: ts(off + 5*time.Second), SessionID: sid,
		Verb: "prime", VerbMS: 210, EffortLevel: "high", AFVersion: afVersion, AFCommit: afCommit}))
	must(dir, id(telemetry.StepEvent{Event: telemetry.EventStartupEnd, TS: ts(off + 20*time.Second), SessionID: sid,
		Verb: "prime", VerbMS: 35, CtxTokensUsed: i64(18_500), CtxBoundTokens: 40_000, HostVersion: hostVer}))
	at := off + 30*time.Second
	for i, label := range labels {
		stepID := fmt.Sprintf("bd-%s-s%d", inst, i+1)
		title := "Step " + label
		must(dir, id(telemetry.StepEvent{Event: telemetry.EventStepStart, TS: ts(at), SessionID: sid, StepID: stepID,
			StepSeq: i + 1, StepTitle: title, Verb: "prime", VerbMS: 180 + i,
			CtxUsedPct: f64(12.5 + float64(i)), CtxTokensUsed: i64(25_000 + int64(i)*1_000), CtxTokensTotal: i64(200_000),
			CtxObservedAt: ts(at - 2*time.Second), CumTokens: i64(400_000 + int64(i)*50_000)}))
		if i == 0 {
			must(dir, id(telemetry.StepEvent{Event: telemetry.EventIntervention, TS: ts(at + time.Minute), SessionID: sid,
				StepID: stepID, StepSeq: 1, Verb: "prime", Mechanism: "budget", Action: telemetry.ActionAdvise,
				Objective: telemetry.ObjectiveCapacity, CtxTokensUsed: i64(150_000)}))
			must(dir, id(telemetry.StepEvent{Event: telemetry.EventIntervention, TS: ts(at + 2*time.Minute), SessionID: sid,
				StepID: stepID, StepSeq: 1, Verb: "dispatch", Mechanism: "dispatch", Action: telemetry.ActionRefuse,
				Objective: telemetry.ObjectiveCapacity, PoolTokens: i64(1_000_000), SummedTokens: i64(1_050_000)}))
		}
		if !complete && i == len(labels)-1 {
			return // the last step stays open: a step_start with no step_end
		}
		dur := 4*time.Minute + time.Duration(i)*30*time.Second
		end := telemetry.StepEvent{Event: telemetry.EventStepEnd, TS: ts(at + dur), SessionID: sid, StepID: stepID,
			StepSeq: i + 1, StepTitle: title, StepLabel: label, Verb: "done", VerbMS: 900 + i, Status: telemetry.StatusClosed,
			DurationMS: int(dur / time.Millisecond), EffortLevel: "high", BaseCommit: base,
			CtxUsedPct: f64(30 + float64(i)), CtxTokensUsed: i64(60_000 + int64(i)*1_000), CtxTokensTotal: i64(200_000),
			CtxObservedAt: ts(at + dur - time.Second), CumTokens: i64(500_000 + int64(i)*50_000),
			CtxTokensStart: i64(25_000 + int64(i)*1_000), CumTokensDelta: i64(100_000), CtxBoundTokens: 120_000,
			GateFlags: i64(int64(i % 2))}
		switch {
		case label == "review" && !measured:
			end.Status = telemetry.StatusSkipped
		case label == "review":
			end.Status = telemetry.StatusGateWaiting
		case i == 1 && measured:
			end.GenerationUnmeasuredReason = telemetry.ReasonTranscriptMissing
		default:
			end.OutTokens, end.ThinkTokensEst, end.PeakCtxTokens, end.ThinkTokens = i64(8_000+int64(i)*100), i64(3_000), i64(70_000+int64(i)*500), i64(2_500)
			end.InTokens, end.CacheReadTokens, end.CacheCreationTokens = i64(1_200), i64(55_000), i64(4_000)
			end.SubagentLaunches, end.WorkflowLaunches, end.SubagentNestedLaunches, end.RepeatReads = i64(2), i64(0), i64(1), i64(3)
			end.HostVersion = hostVer
			end.SubagentTokens, end.SubagentInTokens, end.SubagentOutTokens = i64(30_000), i64(26_000), i64(4_000)
		}
		must(dir, id(end))
		at += dur + time.Second
	}
	must(dir, id(telemetry.StepEvent{Event: telemetry.EventInstanceEnd, TS: ts(at), SessionID: sid, Verb: "done", VerbMS: 60,
		FormulaDigest: digest, BaseCommit: base}))
}

func main() {
	dir := os.Args[1]
	labels := []string{"draft", "build", "review"}
	run(dir, "alpha", "wt-pre-a", "af-pre-a1", "sess-pre-a1", 0, true, labels, true)
	// alpha's improvement session record (recordImprovementSession's shape): no step id, label improvement.
	must(dir, telemetry.StepEvent{Event: telemetry.EventStepEnd, TS: ts(20 * time.Minute), Agent: "alpha", WorktreeID: "wt-pre-a",
		Formula: formula, InstanceID: "af-pre-a1", SessionID: "sess-pre-a1", Model: model, ModelSource: telemetry.ModelSourceModelsJSON,
		StepLabel: "improvement", StepTitle: "improvement", Verb: "improvement", VerbMS: 0, Status: telemetry.StatusClosed,
		DurationMS: 120_000, GenerationUnmeasuredReason: telemetry.ReasonNoRecordsInWindow})
	run(dir, "beta", "wt-pre-b", "af-pre-b1", "sess-pre-b1", 30*time.Minute, true, labels, false)
	run(dir, "beta", "wt-pre-b", "af-pre-b2", "sess-pre-b2", 2*time.Hour, false, []string{"draft"}, true)
}
```
