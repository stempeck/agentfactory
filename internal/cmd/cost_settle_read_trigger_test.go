//go:build !integration

package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// TestReadTriggerWritesTheFirstReadBound: a gate-on report over an agent with no read bound
// leaves one behind even when it has nothing to commit, so the next read trigger reads from the
// bound instead of the whole history again (RL-70: with no state file the settle reads everything
// once). A second report then finds the cost directory exactly as the first left it.
func TestReadTriggerWritesTheFirstReadBound(t *testing.T) {
	f, key := hstReadTriggerFactory(t)
	f.settle("alpha", time.Now().UTC())
	if n := hstSettlesOf(f, "alpha", key); n != 1 {
		t.Fatalf("precondition: %d cost_settle for %+v after Phase 2's settle, want 1", n, key)
	}
	statePath := filepath.Join(f.TelemetryDir, "cost", "alpha.state")
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("precondition: removing the read bound: %v", err)
	}

	hstRunJSON(t, "report")
	if n := hstSettlesOf(f, "alpha", key); n != 1 {
		t.Errorf("after a gate-on report: %d cost_settle for %+v, want still 1 (nothing was owed)", n, key)
	}
	if _, present, err := telemetry.ReadCostState(f.TelemetryDir, "alpha"); err != nil || !present {
		t.Errorf("a gate-on report over an agent with no read bound left none (present %v, err %v): every later read re-reads the whole history", present, err)
	}

	snap := hstTreeSnapshot(t, filepath.Join(f.TelemetryDir, "cost"))
	hstRunJSON(t, "report")
	if again := hstTreeSnapshot(t, filepath.Join(f.TelemetryDir, "cost")); !hstSameSnapshot(snap, again) {
		t.Errorf("a second gate-on report changed the cost dir: before %v after %v", snap, again)
	}
}

// TestReadTriggerPassStopsAtItsDeadline: a read trigger's pass whose slice runs out once the
// history is read stops there. It commits nothing and writes no read bound, because a bound
// written over scopes the pass never judged would let every later pass skip them.
func TestReadTriggerPassStopsAtItsDeadline(t *testing.T) {
	f, key := hstReadTriggerFactory(t)
	deadline := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	clock := costClockFn
	t.Cleanup(func() { costClockFn = clock })
	costClockFn = func() time.Time {
		calls++
		if calls == 1 {
			return deadline.Add(-time.Second)
		}
		return deadline
	}

	res, err := settleAgentScopesForRead(f.Root, "alpha", time.Now().UTC(), deadline)
	costClockFn = clock
	if err != nil {
		t.Fatal(err)
	}
	if !res.Exhausted {
		t.Fatalf("precondition: the pass did not run out of its slice (%+v)", res)
	}
	if res.Committed != 0 || hstSettlesOf(f, "alpha", key) != 0 {
		t.Errorf("a pass cut after its history read committed %d (cost_settle for %+v: %d), want 0",
			res.Committed, key, hstSettlesOf(f, "alpha", key))
	}
	if _, present, err := telemetry.ReadCostState(f.TelemetryDir, "alpha"); err != nil || present {
		t.Errorf("a pass cut before it judged a scope wrote a read bound (present %v, err %v); the next pass could skip the unjudged scope", present, err)
	}

	f.settle("alpha", time.Now().UTC())
	if n := hstSettlesOf(f, "alpha", key); n != 1 {
		t.Errorf("the next uncut pass committed %d cost_settle for %+v, want 1", n, key)
	}
}

// TestReportReadDeadlineKeepsTheEncodingInsideTheBound: the read trigger and the fold end before
// reportSelfBound by the encoding's share, so a fold that finishes at its deadline still leaves
// the payload time to be written inside the bound (RL-104).
func TestReportReadDeadlineKeepsTheEncodingInsideTheBound(t *testing.T) {
	orig := reportSelfBound
	t.Cleanup(func() { reportSelfBound = orig })
	entry := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	for _, bound := range []time.Duration{reportSelfBoundDefault, 500 * time.Millisecond} {
		reportSelfBound = bound
		got := reportReadDeadline(entry)
		want := entry.Add(bound - bound/reportEmitReserveDivisor)
		if !got.Equal(want) || !got.Before(entry.Add(bound)) {
			t.Errorf("reportReadDeadline with reportSelfBound %v = %v, want %v, before the bound's end %v",
				bound, got.Sub(entry), want.Sub(entry), bound)
		}
	}
}

// TestReadTriggerLeavesALargeFirstPassToTheLifecycleTriggers: an agent with no read bound whose
// records exceed costReadFirstPassCap is not read whole by a read trigger, whose report would
// otherwise read the same history twice inside its bound; the read says so on stderr and writes
// nothing, and Phase 2's settle, which af done and the tick run, still commits the scope.
func TestReadTriggerLeavesALargeFirstPassToTheLifecycleTriggers(t *testing.T) {
	f, key := hstReadTriggerFactory(t)
	orig := costReadFirstPassCap
	t.Cleanup(func() { costReadFirstPassCap = orig })
	costReadFirstPassCap = costHistoryBytes(f.TelemetryDir, "alpha") - 1

	stderr := captureStderr(t, func() { hstRunJSON(t, "report") })
	if n := hstSettlesOf(f, "alpha", key); n != 0 {
		t.Errorf("a read over an agent past the first-pass cap committed %d cost_settle for %+v, want 0", n, key)
	}
	if _, present, err := telemetry.ReadCostState(f.TelemetryDir, "alpha"); err != nil || present {
		t.Errorf("a read over an agent past the first-pass cap wrote a read bound (present %v, err %v)", present, err)
	}
	if !strings.Contains(stderr, "alpha has no cost read bound") {
		t.Errorf("the skipped first pass is silent; stderr = %q", stderr)
	}

	f.settle("alpha", time.Now().UTC())
	if n := hstSettlesOf(f, "alpha", key); n != 1 {
		t.Errorf("Phase 2's settle after the skipped read committed %d cost_settle for %+v, want 1", n, key)
	}
	costReadFirstPassCap = orig
}

// TestSettleRunEndsAreNotQuadratic: the settle pass and its rival scan give costComputeRunEnd the
// one run that can end each candidate (costNextRunStarts), never every run. Passing every run
// parses each run's stamp once per candidate, which at the retained size cost a 250 MiB agent's
// pass 1.5 s of its 2.5 s.
func TestSettleRunEndsAreNotQuadratic(t *testing.T) {
	src := trigSource(t, "cost_settle.go")
	for _, decl := range []string{"func (p *costPass) settle(", "func (p *costPass) rivals("} {
		body := functionBody(t, src, decl)
		if !strings.Contains(body, "costNextRunStarts(") {
			t.Errorf("%s does not compute the next run start once (costNextRunStarts)", decl)
		}
		if strings.Contains(body, "costComputeRunEnd(r, p.runs,") || strings.Contains(body, "costComputeRunEnd(r, runs,") {
			t.Errorf("%s hands costComputeRunEnd every run", decl)
		}
	}
}
