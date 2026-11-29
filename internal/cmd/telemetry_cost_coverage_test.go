//go:build !integration

package cmd

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// covFigure is a committed figure in the given state.
func covFigure(state string) costFoldCost {
	return costFoldCost{state: state, figure: true, cells: []costFoldCell{{model: costfxModel}}}
}

// TestCoverageCountsBetweenStepsGapByGap: a between-steps line is one scope per gap (DD:542, DD:528),
// so coverage counts each gap by its own state, each figureless gap by its own reason, and the
// oldest pending gap's age, whatever the other gaps of its line hold.
func TestCoverageCountsBetweenStepsGapByGap(t *testing.T) {
	now := cstAt(time.Hour)
	at := func(m int) time.Time { return cstAt(time.Duration(m) * time.Minute) }
	gaps := []costFoldGap{
		{end: at(10), endKnown: true, cost: covFigure(telemetry.CostStateExact)},
		{end: at(5), endKnown: true, cost: covFigure(telemetry.CostStateSettling)},
		{end: at(20), endKnown: true, cost: costNoFigure(telemetry.CostStateSettling, "")},
		{end: at(15), endKnown: true, cost: costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonTranscriptExpired)},
		{end: at(25), endKnown: true, cost: costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonHistoryExpired)},
	}
	costs := make([]costFoldCost, len(gaps))
	for i, g := range gaps {
		costs[i] = g.cost
	}
	line := &costFoldLine{agent: "alpha", instance: "r-1", scope: telemetry.ScopeBetweenSteps, gaps: gaps}
	rp := &costReport{now: now, pricer: newCostPricer(), finished: true, rowCost: map[*costFoldRow]costFoldCost{},
		lines: []costReportLine{{line: line, gaps: gaps, cost: costMerge(costs)}}}

	cov := rp.coverage(rp.contributions(), rp.matchedObjects())
	s := cov.ScopesByState
	if s.Exact != 1 || s.Settling != 2 || s.Unmeasured != 2 {
		t.Errorf("scopes_by_state = %+v, want exact 1, settling 2, unmeasured 2 (one per gap)", s)
	}
	if cov.PendingScopes != 2 {
		t.Errorf("pending_scopes = %d, want 2", cov.PendingScopes)
	}
	if cov.NotComputedScopes != 1 {
		t.Errorf("not_computed_scopes = %d, want 1", cov.NotComputedScopes)
	}
	if want := now.Sub(at(5)).Milliseconds(); cov.OldestPendingAgeMS == nil || *cov.OldestPendingAgeMS != want {
		t.Errorf("oldest_pending_age_ms = %v, want %d (the oldest pending gap, closed at 5m)", cov.OldestPendingAgeMS, want)
	}
	n := cov.NoFigureByReason
	if n.TranscriptExpired != 1 || n.HistoryExpired != 1 {
		t.Errorf("no_figure_by_reason = %+v, want transcript_expired 1, history_expired 1", n)
	}
}

// covGapWorld is one run of alpha whose between-steps line holds three committed gaps in three
// states: exact, unmeasured with no figure (transcript_expired) and unverified with a figure
// (forced_horizon). With pendingGap a fourth gap is owed and not committed.
func covGapWorld(t *testing.T, pendingGap bool) *costfxFactory {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	m := time.Minute
	at := func(n int) time.Time { return cstAt(time.Duration(n) * m) }
	r := f.run("alpha", "r-g")
	r.instanceStart(at(0))
	steps := 4
	if pendingGap {
		steps = 5
	}
	tok := costfxTokens{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}
	scs := []seededScope{{scope: telemetry.ScopeBeforeFirstStep, start: at(0), end: at(1), cells: []costfxTokens{tok}}}
	gapReason := map[int]string{2: "", 3: telemetry.CostReasonTranscriptExpired, 4: telemetry.CostReasonForcedHorizon}
	for i := 1; i <= steps; i++ {
		id := "s" + string(rune('0'+i))
		start, end := at(5*i-4), at(5*i)
		r.step(start, end, id, i, "sess-g")
		scs = append(scs, seededScope{scope: telemetry.ScopeStep, stepID: id, start: start, end: end, cells: []costfxTokens{tok}})
		if reason, ok := gapReason[i]; ok {
			gap := seededScope{scope: telemetry.ScopeBetweenSteps, stepID: id, start: at(5 * (i - 1)), end: start, reason: reason}
			if reason != telemetry.CostReasonTranscriptExpired {
				gap.cells = []costfxTokens{tok}
			}
			scs = append(scs, gap)
		}
	}
	seededCommit(f, r, at(120), scs...)
	t.Chdir(f.Root)
	return f
}

func TestCoverageCountsCommittedGapsOneByOne(t *testing.T) {
	f := covGapWorld(t, false)
	// Gate off: the read is pure, so the counts are the seeded commits' alone.
	if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
		t.Fatal(err)
	}
	p := cstReportJSON(t, "step", telemetry.ScopeBetweenSteps)
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	byState := cstMap(t, cstField(t, cov, "scopes_by_state", "coverage"), "scopes_by_state")
	for state, want := range map[string]int64{"exact": 1, "unverified": 1, "unmeasured": 1, "settling": 0} {
		if got := cstInt(t, byState[state], "scopes_by_state."+state); got != want {
			t.Errorf("scopes_by_state.%s = %d, want %d (each between-steps gap is a scope)", state, got, want)
		}
	}
	reasons := cstMap(t, cstField(t, cov, "no_figure_by_reason", "coverage"), "no_figure_by_reason")
	if got := cstInt(t, reasons[telemetry.CostReasonTranscriptExpired], "transcript_expired"); got != 1 {
		t.Errorf("no_figure_by_reason.transcript_expired = %d, want 1: a gap with no figure is counted even when its line has one", got)
	}
}

// TestStatusCountsBetweenStepsGapsOneByOne: the human status reads the same per-gap counts, so a
// pending gap inside a line whose other gaps are final is a scope not yet final, and a figureless
// gap is named by its reason.
func TestStatusCountsBetweenStepsGapsOneByOne(t *testing.T) {
	covGapWorld(t, true)
	resetReportFlags(t)
	out := ltcStatus(t, false)
	if !strings.Contains(out, "cost: 1 scopes not yet final") {
		t.Errorf("status does not count the pending gap as one scope not yet final:\n%s", out)
	}
	if !strings.Contains(out, telemetry.CostReasonTranscriptExpired+" 1") {
		t.Errorf("status does not name the transcript_expired gap:\n%s", out)
	}
}

// TestCoverageCountsUnattributedSessionsOneByOne: an unattributed line merges a worktree's tied
// sessions, and each session is its own scope, so two over-cap sessions are two over_cap_scopes and
// two figureless sessions are two on the status line, never one per worktree.
func TestCoverageCountsUnattributedSessionsOneByOne(t *testing.T) {
	end := cstAt(time.Hour)
	tied := func() costFoldUnattr {
		c := costNoFigure(telemetry.CostStateSettling, "")
		c.overCap, c.superseded = true, 1
		return costFoldUnattr{worktree: "wt-x", end: end, endKnown: true, cost: c}
	}
	rp := &costReport{now: end.Add(time.Hour), pricer: newCostPricer(), finished: true, stepValid: true,
		rowCost: map[*costFoldRow]costFoldCost{},
		folds:   []*costAgentFold{{agent: "alpha", rows: map[string]*costFoldRow{}, unattr: []costFoldUnattr{tied(), tied()}}}}
	rp.match()
	if len(rp.unattr) != 1 {
		t.Fatalf("fixture: %d unattributed lines, want the two sessions merged into one", len(rp.unattr))
	}
	cov := rp.coverage(rp.contributions(), rp.matchedObjects())
	if cov.OverCapScopes == nil || *cov.OverCapScopes != 2 {
		t.Errorf("over_cap_scopes = %v, want 2 (one per tied session)", cov.OverCapScopes)
	}
	if cov.SupersededCommits != 2 {
		t.Errorf("superseded_commits = %d, want 2", cov.SupersededCommits)
	}
}

// TestStatusCountsUnattributedSessionsOneByOne: two figureless tied sessions of one worktree are two
// scopes with no figure on the status line.
func TestStatusCountsUnattributedSessionsOneByOne(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	incompleteExactRun(t, f)
	u := f.run("alpha", "")
	for _, sess := range []string{"ses-u1", "ses-u2"} {
		s := u.settleRec(cstAt(40*time.Minute), telemetry.ScopeUnattributed, "", "set-unattr-wt-u-"+sess,
			cstAt(2*time.Minute), cstAt(3*time.Minute), 0, telemetry.CostReasonTranscriptExpired)
		s.InstanceID, s.WorktreeID, s.SessionID, s.Formula = "", "wt-u", sess, ""
		f.seedCost(s)
	}
	t.Chdir(f.Root)
	resetReportFlags(t)
	if out := ltcStatus(t, false); !strings.Contains(out, "unattributed 2") {
		t.Errorf("status does not count each figureless tied session of the worktree:\n%s", out)
	}
}
