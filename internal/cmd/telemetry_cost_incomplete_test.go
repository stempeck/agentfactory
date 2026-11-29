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

// incompleteAppendRaw appends one raw line to an agent's live cost file: a line no reader can parse.
func incompleteAppendRaw(t *testing.T, f *costfxFactory, agent, line string) {
	t.Helper()
	path := filepath.Join(f.TelemetryDir, "cost", agent+".jsonl")
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// incompleteExactRun seeds alpha r-1: one step whose every scope is committed exact, s1 with one cell.
func incompleteExactRun(t *testing.T, f *costfxFactory) {
	t.Helper()
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	m := time.Minute
	r := f.run("alpha", "r-1")
	r.instanceStart(at(0))
	r.step(at(1*m), at(5*m), "s1", 1, "sess-r1")
	r.instanceEnd(at(6*m), "sess-r1")
	tok := costfxTokens{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}
	seededCommit(f, r, at(30*m),
		seededScope{scope: telemetry.ScopeBeforeFirstStep, start: at(0), end: at(1 * m)},
		seededScope{scope: telemetry.ScopeStep, stepID: "s1", start: at(1 * m), end: at(5 * m), cells: []costfxTokens{tok}},
		seededScope{scope: telemetry.ScopeAfterLastStep, start: at(5 * m), end: at(6 * m)})
}

// TestCorruptCostLineDegradesTheReport: a cost-file line that does not parse is a
// record that exists and cannot be read. It counts in stats.malformed and makes the payload
// degraded exactly as a broken step-file line does, and a commit that lost a cell to it is never
// explained as retention (history_expired).
func TestCorruptCostLineDegradesTheReport(t *testing.T) {
	t.Run("a corrupt line beside whole commits", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		incompleteExactRun(t, f)
		incompleteAppendRaw(t, f, "alpha", `{"v":1,"event":"cost_cell",`)
		t.Chdir(f.Root)
		out, p := cstReportOut(t)
		if s := p["state"]; s != telemetryStateDegraded {
			t.Errorf("state = %v with a corrupt cost line, want degraded (a step-file line gives degraded)", s)
		}
		stats := cstMap(t, cstField(t, p, "stats", "report"), "stats")
		if n := cstInt(t, stats["malformed"], "stats.malformed"); n != 1 {
			t.Errorf("stats.malformed = %d, want 1 (the corrupt cost line):\n%s", n, out)
		}
		if s := seededRowCost(t, p, "r-1", "s1")["state"]; s != telemetry.CostStateExact {
			t.Errorf("s1 reads %v, want exact: its commit holds every cell it names", s)
		}
		table := ltcRenderTable(t)
		if !strings.Contains(table, "1 unreadable lines skipped") {
			t.Errorf("the table does not count the corrupt cost line:\n%s", table)
		}
	})

	t.Run("a commit that lost a cell to a corrupt line", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
		m := time.Minute
		r := f.run("alpha", "r-2")
		r.instanceStart(at(0))
		r.step(at(1*m), at(5*m), "s1", 1, "sess-r2")
		r.instanceEnd(at(6*m), "sess-r2")
		seededCommit(f, r, at(30*m),
			seededScope{scope: telemetry.ScopeBeforeFirstStep, start: at(0), end: at(1 * m)},
			seededScope{scope: telemetry.ScopeAfterLastStep, start: at(5 * m), end: at(6 * m)})
		tok := costfxTokens{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}
		f.seedCost(r.cell(at(30*m), telemetry.ScopeStep, "s1", telemetry.PartOwn, "r2-s1", tok))
		incompleteAppendRaw(t, f, "alpha", `{"v":1,"event":"cost_cell","scope":"step"`) // the second cell, torn
		f.seedCost(r.settleRec(at(30*m), telemetry.ScopeStep, "s1", "r2-s1", at(1*m), at(5*m), 2, ""))
		t.Chdir(f.Root)

		p := cstReportJSON(t)
		if s := p["state"]; s != telemetryStateDegraded {
			t.Errorf("state = %v, want degraded", s)
		}
		stats := cstMap(t, cstField(t, p, "stats", "report"), "stats")
		if n := cstInt(t, stats["malformed"], "stats.malformed"); n != 1 {
			t.Errorf("stats.malformed = %d, want 1", n)
		}
		short := seededRowCost(t, p, "r-2", "s1")
		if short["state"] != telemetry.CostStateUnmeasured {
			t.Errorf("a commit short of a cell reads %v, want unmeasured (never an undercount)", short["state"])
		}
		if short["reason"] == telemetry.CostReasonHistoryExpired {
			t.Errorf("a commit short of a cell the store could not parse reads history_expired: corruption reported as retention")
		}
		if short["total"] != nil {
			t.Errorf("a commit short of a cell has total %v, want null", short["total"])
		}
		cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
		nf := cstMap(t, cstField(t, cov, "no_figure_by_reason", "coverage"), "no_figure_by_reason")
		if n := cstInt(t, nf["history_expired"], "history_expired"); n != 0 {
			t.Errorf("coverage.no_figure_by_reason.history_expired = %d, want 0 (nothing was deleted by retention)", n)
		}
		for i, e := range cstObjects(t, cstField(t, cov, "retention", "coverage"), "coverage.retention") {
			if n := cstInt(t, e["history_expired_scopes"], "history_expired_scopes"); n != 0 {
				t.Errorf("coverage.retention[%d].history_expired_scopes = %d, want 0", i, n)
			}
		}
		var stdout string
		stderr := captureStderr(t, func() { stdout = captureStdout(t, func() { printCostCoverageStatus(f.Root) }) })
		if !strings.Contains(stderr, "unreadable") {
			t.Errorf("the human status says nothing of the unreadable cost line; stderr:\n%s", stderr)
		}
		if strings.Contains(stdout, "no scope without a figure") || !strings.Contains(stdout, "no stated reason 1") {
			t.Errorf("the human status does not count the scope left without a figure:\n%s", stdout)
		}
	})
}

// ltcRenderTable runs the human `af telemetry report` and returns its stdout.
func ltcRenderTable(t *testing.T) string {
	t.Helper()
	resetReportFlags(t)
	return captureStdout(t, func() {
		if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
			t.Fatalf("af telemetry report: %v", err)
		}
	})
}

// TestUnfinishedReadNeverPresentsExactTotals: when the read did not
// finish, the totals never read exact, whether some agents or every agent was cut, or a --requests
// scan was; the figure stays the sum over the agents read whole.
func TestUnfinishedReadNeverPresentsExactTotals(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	incompleteExactRun(t, f)
	t.Chdir(f.Root)
	now := time.Now().UTC()
	fold := func() *costReport {
		t.Helper()
		rp, err := foldTelemetryReport(f.Root, telemetryReportFilter{}, now, time.Now().Add(time.Minute), costFoldOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return rp
	}
	fill := func(rp *costReport) telemetryReportJSON {
		var out telemetryReportJSON
		rp.fill(&out)
		return out
	}
	whole := fill(fold())
	if whole.Totals.State != telemetry.CostStateExact || !whole.Coverage.ReadFinished || whole.Totals.Total == nil {
		t.Fatalf("precondition: a finished read over exact commits reads %s (read_finished %v)", whole.Totals.State, whole.Coverage.ReadFinished)
	}

	assertNotExact := func(t *testing.T, out telemetryReportJSON, wantIn int64) {
		t.Helper()
		if out.Coverage.ReadFinished {
			t.Fatalf("precondition: coverage.read_finished is true")
		}
		if out.Totals.State != telemetry.CostStateUnmeasured {
			t.Errorf("totals.state = %s over a read that did not finish, want unmeasured", out.Totals.State)
		}
		if out.Totals.Reason != nil {
			t.Errorf("totals.reason = %q, want null (no new reason)", *out.Totals.Reason)
		}
		if out.Totals.Total == nil || out.Totals.Total.InTokens != wantIn {
			t.Errorf("totals.total = %+v, want the sum over the agents read whole (in_tokens %d)", out.Totals.Total, wantIn)
		}
	}
	t.Run("agents cut", func(t *testing.T) {
		rp := fold()
		rp.finished = false
		assertNotExact(t, fill(rp), whole.Totals.Total.InTokens)
	})
	t.Run("every agent cut", func(t *testing.T) {
		rp := &costReport{now: now, pricer: newCostPricer(), rowCost: map[*costFoldRow]costFoldCost{}, stepValid: true}
		rp.match()
		// Nothing was read, so nothing was summed: no figure, never zeros beside unmeasured.
		out := fill(rp)
		if out.Coverage.ReadFinished {
			t.Fatalf("precondition: coverage.read_finished is true")
		}
		if out.Totals.State != telemetry.CostStateUnmeasured {
			t.Errorf("totals.state = %s over a read that did not finish, want unmeasured", out.Totals.State)
		}
		if out.Totals.Reason != nil {
			t.Errorf("totals.reason = %q, want null (no new reason)", *out.Totals.Reason)
		}
		if out.Totals.Total != nil {
			t.Errorf("totals.total = %+v when no agent was read, want null (no figure was summed)", out.Totals.Total)
		}
	})
	t.Run("a --requests scan cut", func(t *testing.T) {
		rp := fold()
		rp.folds[0].requestsCut = true
		assertNotExact(t, fill(rp), whole.Totals.Total.InTokens)
	})
}

// TestBeforeUpgradeStepsCountsStepRowsOnly: coverage.before_upgrade_steps counts the
// step rows a pre-upgrade binary wrote, never the improvement session's run_line row.
func TestBeforeUpgradeStepsCountsStepRowsOnly(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	m := time.Minute
	r := f.run("alpha", "old-1")
	r.Legacy = true
	r.instanceStart(at(0))
	r.step(at(1*m), at(5*m), "s1", 1, "sess-old")
	r.instanceEnd(at(6*m), "sess-old")
	r.improvementEnd(at(8*m), "sess-old")
	t.Chdir(f.Root)
	p := cstReportJSON(t)
	if row := cstRow(t, p, "old-1", "", reportRowKindRunLine); cstCostOf(t, row, "improvement row")["state"] != telemetry.CostStateBeforeUpgrade {
		t.Fatalf("precondition: the improvement row is not before_upgrade")
	}
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	if n := cstInt(t, cov["before_upgrade_steps"], "before_upgrade_steps"); n != 1 {
		t.Errorf("coverage.before_upgrade_steps = %d over one pre-upgrade step and its improvement row, want 1", n)
	}
}

// TestNoFigureStateKeepsAnOwedMember: a set none of which carries a
// figure reads the weakest of its members owed a figure; before_upgrade and open are owed nothing
// yet and name the set only when no member is owed one.
func TestNoFigureStateKeepsAnOwedMember(t *testing.T) {
	nf := func(state, reason string) costFoldCost { return costNoFigure(state, reason) }
	bu := nf(telemetry.CostStateBeforeUpgrade, "")
	open := nf(telemetry.CostStateOpen, "")
	settling := nf(telemetry.CostStateSettling, "")
	unmeasured := nf(telemetry.CostStateUnmeasured, telemetry.CostReasonTranscriptExpired)
	for _, tc := range []struct {
		name string
		set  []costFoldCost
		want string
	}{
		{"before_upgrade beside unmeasured", []costFoldCost{bu, unmeasured}, telemetry.CostStateUnmeasured},
		{"before_upgrade beside settling", []costFoldCost{bu, settling}, telemetry.CostStateSettling},
		{"open beside unmeasured", []costFoldCost{open, unmeasured}, telemetry.CostStateUnmeasured},
		{"open beside settling", []costFoldCost{settling, open}, telemetry.CostStateSettling},
		{"settling beside unmeasured", []costFoldCost{settling, unmeasured, bu}, telemetry.CostStateUnmeasured},
		{"before_upgrade beside open", []costFoldCost{open, bu}, telemetry.CostStateBeforeUpgrade},
		{"open alone", []costFoldCost{open, open}, telemetry.CostStateOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := costNoFigureState(tc.set); got != tc.want {
				t.Errorf("costNoFigureState = %s, want %s", got, tc.want)
			}
			if got := costMerge(tc.set).state; got != tc.want {
				t.Errorf("costMerge state = %s, want %s", got, tc.want)
			}
			rp := &costReport{pricer: newCostPricer()}
			var matched []costMatched
			for _, c := range tc.set {
				matched = append(matched, costMatched{cost: c})
			}
			if got, _ := rp.totals(nil, matched); got.state != tc.want {
				t.Errorf("totals state = %s, want %s", got.state, tc.want)
			}
		})
	}
}

// TestImprovementRowMatchesItsRunLine: the improvement row and its run_lines entry are
// one scope, so a time range matches both or neither. A repeated `af improvement complete` writes
// a second step_end; the scope (and so the figure) ends at the first, and so does the row.
func TestImprovementRowMatchesItsRunLine(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	m := time.Minute
	r := f.run("alpha", "i-1")
	r.instanceStart(at(0))
	r.step(at(1*m), at(5*m), "s1", 1, "sess-i1")
	r.instanceEnd(at(6*m), "sess-i1")
	r.improvementEnd(at(8*m), "sess-i1")
	r.improvementEnd(at(10*m), "sess-i1") // a repeated af improvement complete
	tok := costfxTokens{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}
	seededCommit(f, r, at(30*m),
		seededScope{scope: telemetry.ScopeBeforeFirstStep, start: at(0), end: at(1 * m)},
		seededScope{scope: telemetry.ScopeStep, stepID: "s1", start: at(1 * m), end: at(5 * m), cells: []costfxTokens{tok}},
		seededScope{scope: telemetry.ScopeAfterLastStep, start: at(5 * m), end: at(6 * m)},
		seededScope{scope: telemetry.ScopeImprovement, start: at(6 * m), end: at(8 * m), cells: []costfxTokens{tok}})
	t.Chdir(f.Root)

	unfiltered := cstReportJSON(t)
	row := cstRow(t, unfiltered, "i-1", "", reportRowKindRunLine)
	if got, want := row["end_ts"], costfxStamp(at(8*m)); got != want {
		t.Errorf("the improvement row's end_ts = %v, want %s: the scope it carries ends at the first close", got, want)
	}
	for _, flt := range [][]string{
		{"since", at(9 * m).Format(time.RFC3339Nano)},
		{"until", at(9 * m).Format(time.RFC3339Nano)},
		{"since", at(7 * m).Format(time.RFC3339Nano), "until", at(9 * m).Format(time.RFC3339Nano)},
	} {
		p := cstReportJSON(t, flt...)
		rowIn := cstRowMap(t, p)["i-1||"+reportRowKindRunLine] != nil
		_, lineIn := cstRunLines(t, p)["i-1|"+telemetry.ScopeImprovement]
		if rowIn != lineIn {
			t.Errorf("under %v the improvement row matched=%v but its run line matched=%v", flt, rowIn, lineIn)
		}
	}
}

// TestTableTotalsBlockSaysWhenNothingIsSettled: over a store with no figure, the
// totals block is not a bare header; one line says no figure is settled yet.
func TestTableTotalsBlockSaysWhenNothingIsSettled(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	r := f.run("alpha", "old-1")
	r.Legacy = true
	r.instanceStart(at(0))
	r.step(at(time.Minute), at(5*time.Minute), "s1", 1, "sess-old")
	t.Chdir(f.Root)
	out := ltcRenderTable(t)
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "Totals" {
			continue
		}
		if i+1 >= len(lines) || lines[i+1] != incompleteNoFigureLine {
			next := ""
			if i+1 < len(lines) {
				next = lines[i+1]
			}
			t.Errorf("the line under an empty Totals block is %q, want %q:\n%s", next, incompleteNoFigureLine, out)
		}
		return
	}
	t.Fatalf("no Totals line in:\n%s", out)
}

const incompleteNoFigureLine = "total: no figure is settled yet"
