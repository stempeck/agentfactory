//go:build !integration

package cmd

import (
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// TestTimeRangeMatchesAStepTheRunWentOnPast: a step with a start and no step_end in a run that went
// on settles with the next step's start as its scope's end. A time range matches a row on its
// scope's end, so a --since before every record keeps that step and its settled figure, and the
// totals equal the unfiltered ones.
func TestTimeRangeMatchesAStepTheRunWentOnPast(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	w := &cstWorld{f: f}
	own := telemetry.PartOwn
	m := time.Minute
	w.runs = []cstRun{{Agent: "alpha", Instance: "w-1", Formula: cstFxOne, Session: "sw1", Start: cstAt(0),
		NoEndBoundary: true,
		BFS:           []cstCell{w.cell(own, cstModelO)},
		Steps: []cstStep{
			{ID: "s1", Seq: 1, Start: cstAt(1 * m), End: cstAt(3 * m), DurationMS: 1000,
				Cells: []cstCell{w.cell(own, cstModelO)}},
			{ID: "s2", Seq: 2, Start: cstAt(4 * m), End: cstAt(6 * m), WentOn: true,
				Cells: []cstCell{w.cell(own, cstModelO)}, Gap: []cstCell{w.cell(own, cstModelO)}},
			{ID: "s3", Seq: 3, Start: cstAt(6 * m), End: cstAt(8 * m), DurationMS: 2000,
				Cells: []cstCell{w.cell(own, cstModelO)}, Gap: []cstCell{w.cell(own, cstModelO)}},
		},
		InstEnd: cstAt(9 * m), ImpEnd: cstAt(10 * m),
		ALS: []cstCell{w.cell(own, cstModelO)}, Imp: []cstCell{w.cell(own, cstModelO)}}}
	w.seed(t)
	cstCheckWindows(t, w)
	w.cstFinish(t, "alpha")

	all := cstReportJSON(t)
	if cov := cstMap(t, cstField(t, all, "coverage", "report"), "coverage"); cstInt(t,
		cstField(t, cov, "unclosed_steps_in_continued_runs", "coverage"), "unclosed_steps_in_continued_runs") != 1 {
		t.Fatal("fixture: the report counts no step with a start and no close record in a run that went on")
	}
	wantRow := cstTotalOf(t, cstCostOf(t, cstRow(t, all, "w-1", "s2", "step"), "row s2"), "row s2")
	if wantRow == nil {
		t.Fatal("fixture: the unclosed step has no settled figure")
	}
	wantTotals := cstObserve(t, all).Totals
	if wantTotals == nil {
		t.Fatal("fixture: the unfiltered read has no totals")
	}

	for _, pairs := range [][]string{
		{"since", "2000-01-01T00:00:00Z"},
		{"since", costfxStamp(cstAt(6 * m))},
		{"until", costfxStamp(cstAt(6*m + time.Millisecond))},
	} {
		p := cstReportJSON(t, pairs...)
		got, ok := cstRowMap(t, p)["w-1|s2|step"]
		if !ok {
			t.Errorf("%q leaves out the step the run went on past, whose scope ended at %s", pairs, costfxStamp(cstAt(6*m)))
			continue
		}
		if fig := cstTotalOf(t, cstCostOf(t, got, "row s2"), "row s2"); fig == nil ||
			cstFigJSON(t, fig, "row s2") != cstFigJSON(t, wantRow, "row s2") {
			t.Errorf("%q: the step's figure is %v, want its settled %v", pairs, fig, wantRow)
		}
	}
	if got := cstObserve(t, cstReportJSON(t, "since", "2000-01-01T00:00:00Z")).Totals; got == nil || *got != *wantTotals {
		t.Errorf("--since before every record: totals %+v, want the unfiltered %+v", got, *wantTotals)
	}
	if p := cstReportJSON(t, "until", costfxStamp(cstAt(6*m))); len(cstRowMap(t, p)) > 0 {
		if _, ok := cstRowMap(t, p)["w-1|s2|step"]; ok {
			t.Errorf("--until at the scope's end matches the step: [since, until) excludes its end")
		}
	}
}
