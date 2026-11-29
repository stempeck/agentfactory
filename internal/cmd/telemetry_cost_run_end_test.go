//go:build !integration

package cmd

import (
	"os"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

func rendLine(t *testing.T, p map[string]any, inst, scope string) map[string]any {
	t.Helper()
	for _, l := range cstObjects(t, cstField(t, p, "run_lines", "report"), "run_lines") {
		if l["instance_id"] == inst && l["scope"] == scope {
			return cstMap(t, l["cost"], inst+"/"+scope+".cost")
		}
	}
	t.Fatalf("run_lines has no %s/%s", inst, scope)
	return nil
}

// TestFoldEndsARunWhereTheSettleDid: the run ends at the last record of the session its final verb
// ran in (DD:301), which a pane writes after the instance_end record. The settle reads that from the
// transcript and commits after_last_step up to it; the read must take the same end, so the committed
// line reads exact on every read and is never owed again.
func TestFoldEndsARunWhereTheSettleDid(t *testing.T) {
	base := trigWallBase()
	f := newCostfxFactory(t, "alpha")
	trigFinishedRun(f, "alpha", "inst-1", "s1", base)
	f.settle("alpha", time.Now().UTC())
	key := costfxScopeKey{Instance: "inst-1", Scope: telemetry.ScopeAfterLastStep}
	committed := discCommit(t, f.cost("alpha"), key)
	if want := costfxStamp(base.Add(6 * time.Minute)); committed.Commit.ScopeEndTS != want {
		t.Fatalf("fixture: after_last_step committed up to %s, want the pane's last write %s", committed.Commit.ScopeEndTS, want)
	}
	t.Chdir(f.Root)

	for _, gate := range []string{"on", "on again", "off"} {
		if gate == "off" {
			if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
				t.Fatal(err)
			}
		}
		p := cstReportJSON(t)
		line := rendLine(t, p, "inst-1", telemetry.ScopeAfterLastStep)
		if line["state"] != telemetry.CostStateExact || line["total"] == nil {
			t.Errorf("gate %s: after_last_step reads %v with total %v, want its commit, exact", gate, line["state"], line["total"])
		}
		cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
		if n := cstInt(t, cstField(t, cov, "pending_scopes", "coverage"), "pending_scopes"); n != 0 {
			t.Errorf("gate %s: coverage.pending_scopes = %d over a run whose every scope is committed, want 0", gate, n)
		}
	}
	if n := len(discCommits(f.cost("alpha"), key)); n != 1 {
		t.Errorf("after_last_step has %d commits after three reads, want the settle's one", n)
	}
}

// TestFoldOwesARunLineAgainAfterALaterFinalVerb: a commit ending before the run's final verb was
// made before that verb, so it ends nothing: the run's end has moved and its last scope is owed
// again, read in memory until the settle commits the new window.
func TestFoldOwesARunLineAgainAfterALaterFinalVerb(t *testing.T) {
	base := trigWallBase()
	f := newCostfxFactory(t, "alpha")
	trigFinishedRun(f, "alpha", "inst-1", "s1", base)
	f.settle("alpha", time.Now().UTC())
	f.run("alpha", "inst-1").improvementEnd(base.Add(10*time.Minute), "s1")
	t.Chdir(f.Root)
	if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
		t.Fatal(err)
	}
	line := rendLine(t, cstReportJSON(t), "inst-1", telemetry.ScopeAfterLastStep)
	if line["state"] != telemetry.CostStateSettling {
		t.Errorf("after_last_step reads %v after an af improvement complete past its commit, want settling (owed again)", line["state"])
	}
}
