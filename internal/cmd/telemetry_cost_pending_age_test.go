//go:build !integration

package cmd

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// pendDropScope removes every cost record of one step scope from the agent's cost file, so that
// scope is owed again and nothing else moves.
func pendDropScope(t *testing.T, f *costfxFactory, agent, inst, stepID string) {
	t.Helper()
	path := filepath.Join(f.TelemetryDir, "cost", agent+".jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	dropped := 0
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var ev telemetry.StepEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err == nil && ev.InstanceID == inst &&
			ev.Scope == telemetry.ScopeStep && ev.StepID == stepID {
			dropped++
			continue
		}
		kept = append(kept, sc.Text())
	}
	if dropped == 0 {
		t.Fatalf("no cost record of %s/%s to drop", inst, stepID)
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestOldestPendingCountsAStepTheRunWentOnPast: a step with a start and no step_end, in a run that
// went on, is a scope whose end is known (the next step's start), so while it is settling it is
// the pending scope coverage ages from.
func TestOldestPendingCountsAStepTheRunWentOnPast(t *testing.T) {
	base := trigWallBase()
	at := func(d time.Duration) time.Time { return base.Add(d) }
	f := newCostfxFactory(t, "alpha")
	r := f.run("alpha", "inst-1")
	r.instanceStart(base)
	r.sessionStart(at(time.Second), "s1")
	r.stepStart(at(10*time.Second), "st-1", 1, "s1")
	r.step(at(2*time.Minute), at(4*time.Minute), "st-2", 2, "s1")
	r.instanceEnd(at(4*time.Minute+time.Second), "s1")
	u := costfxU(10, 20, 300, 40, 5)
	f.pane("alpha", "s1", at(4*time.Minute+2*time.Second),
		costfxPrompt(at(11*time.Second), "go"),
		costfxAsst("m-1", at(time.Minute), costfxModel, "end_turn", u),
		costfxAsst("m-2", at(3*time.Minute), costfxModel, "end_turn", u),
		costfxHostEnd())
	f.settle("alpha", time.Now().UTC())
	pendDropScope(t, f, "alpha", "inst-1", "st-1")
	t.Chdir(f.Root)
	if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
		t.Fatal(err)
	}

	before := time.Now()
	p := cstReportJSON(t)
	after := time.Now()
	row := seededRowCost(t, p, "inst-1", "st-1")
	if row["state"] != telemetry.CostStateSettling {
		t.Fatalf("fixture: the step the run went on past reads %v, want settling (owed, its commit gone)", row["state"])
	}
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	if cstInt(t, cstField(t, cov, "unclosed_steps_in_continued_runs", "coverage"), "unclosed_steps_in_continued_runs") != 1 {
		t.Fatal("fixture: coverage counts no step with a start and no close record in a run that went on")
	}
	end := at(2 * time.Minute)
	lo, hi := before.Sub(end).Milliseconds()-1, after.Sub(end).Milliseconds()+1
	age := cstField(t, cov, "oldest_pending_age_ms", "coverage")
	if age == nil {
		t.Fatalf("coverage.oldest_pending_age_ms is null beside a settling scope that ended at %s", costfxStamp(end))
	}
	if n := cstInt(t, age, "oldest_pending_age_ms"); n < lo || n > hi {
		t.Errorf("coverage.oldest_pending_age_ms = %d, want the age of st-1's end %s (%d..%d)", n, costfxStamp(end), lo, hi)
	}
}
