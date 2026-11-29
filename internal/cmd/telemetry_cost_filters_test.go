//go:build !integration

package cmd

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// costFilterAppendLine appends one raw line to a file under the telemetry dir, creating it.
func costFilterAppendLine(t *testing.T, path, line string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// costFilterTable runs the human `af telemetry report` with the flags and returns its stdout.
func costFilterTable(t *testing.T, pairs ...string) string {
	t.Helper()
	cstSetReportFlags(t, pairs...)
	return captureStdout(t, func() {
		if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
			t.Fatalf("af telemetry report %q: %v", pairs, err)
		}
	})
}

func costFilterJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAgentFilterKeepsOtherAgentsReadProblemsOut (RL-94): `--agent X` keeps today's
// acceptance, and before this phase it read X alone, so another agent's unreadable lines, its
// unreadable retention record or its cut read never change X's pre-existing `state` and `stats`,
// nor the table's loss note.
func TestAgentFilterKeepsOtherAgentsReadProblemsOut(t *testing.T) {
	t.Run("another agent's unreadable lines and retention record", func(t *testing.T) {
		root := hstPreUpgradeFactory(t)
		_, before := cstReportOut(t, "agent", "alpha")
		if before["state"] != telemetryStateOK {
			t.Fatalf("precondition: report --json --agent alpha over the pre-upgrade store reads %v", before["state"])
		}
		tableBefore := costFilterTable(t, "agent", "alpha")

		dir := filepath.Join(root, ".agentfactory", "telemetry")
		costFilterAppendLine(t, filepath.Join(dir, "steps", "beta.jsonl"), "not json at all")
		costFilterAppendLine(t, filepath.Join(dir, "cost", "beta.jsonl"), `{"v":1,"event":"cost_cell",`)
		costFilterAppendLine(t, filepath.Join(dir, "retention", "beta.json"), "{not a retention record")

		// Not vacuous: the unfiltered read sees beta's problems.
		_, all := cstReportOut(t)
		if all["state"] != telemetryStateDegraded {
			t.Fatalf("precondition: the unfiltered read is %v with beta's unreadable lines, want degraded", all["state"])
		}
		_, after := cstReportOut(t, "agent", "alpha")
		if after["state"] != before["state"] {
			t.Errorf("report --json --agent alpha: state = %v after beta's unreadable records, want %v (RL-94: --agent keeps today's acceptance)",
				after["state"], before["state"])
		}
		if a, b := costFilterJSON(t, after["stats"]), costFilterJSON(t, before["stats"]); a != b {
			t.Errorf("report --json --agent alpha: stats = %s after beta's unreadable lines, want %s", a, b)
		}
		if a, b := costFilterJSON(t, after["rows"]), costFilterJSON(t, before["rows"]); a != b {
			t.Errorf("report --json --agent alpha: rows changed with beta's records:\n%s\nwant\n%s", a, b)
		}
		cov := cstMap(t, cstField(t, after, "coverage", "report"), "coverage")
		for i, e := range cstObjects(t, cstField(t, cov, "retention", "coverage"), "coverage.retention") {
			if e["agent"] != "alpha" {
				t.Errorf("coverage.retention[%d] is %v's under --agent alpha, want alpha's only", i, e["agent"])
			}
		}
		if tableAfter := costFilterTable(t, "agent", "alpha"); tableAfter != tableBefore {
			t.Errorf("the table under --agent alpha changed with beta's unreadable lines:\n%s\nwant\n%s", tableAfter, tableBefore)
		}
	})

	t.Run("another agent cut by the bound", func(t *testing.T) {
		root := hstPreUpgradeFactory(t)
		now := time.Now().UTC()
		fold := func(agent string) *costReport {
			t.Helper()
			rp, err := foldTelemetryReport(root, telemetryReportFilter{Agent: agent}, now, time.Now().Add(time.Minute), costFoldOpts{})
			if err != nil {
				t.Fatal(err)
			}
			return rp
		}
		// cut drops the named agent's fold, as foldTelemetryReport does when its deadline passes.
		cut := func(rp *costReport, agent string) *costReport {
			var kept []*costAgentFold
			for _, a := range rp.folds {
				if a.agent != agent {
					kept = append(kept, a)
				}
			}
			rp.folds, rp.finished = kept, false
			return rp
		}
		if rp := cut(fold("alpha"), "beta"); !rp.readFinished() || rp.reportState() != telemetryStateOK {
			t.Errorf("--agent alpha with beta cut: read_finished %v, state %s; want true, ok (alpha was read whole)",
				rp.readFinished(), rp.reportState())
		}
		if rp := cut(fold("alpha"), "alpha"); rp.readFinished() || rp.reportState() != telemetryStateDegraded {
			t.Errorf("--agent alpha with alpha cut: read_finished %v, state %s; want false, degraded",
				rp.readFinished(), rp.reportState())
		}
		if rp := cut(fold(""), "beta"); rp.readFinished() || rp.reportState() != telemetryStateDegraded {
			t.Errorf("unfiltered with beta cut: read_finished %v, state %s; want false, degraded",
				rp.readFinished(), rp.reportState())
		}
		rp := fold("alpha")
		for _, a := range rp.folds {
			if a.agent == "beta" {
				a.retentionUnread, a.stats.Malformed = true, 3
			}
		}
		if st := rp.reportState(); st != telemetryStateOK {
			t.Errorf("--agent alpha with beta's retention unread and 3 lines lost: state %s, want ok", st)
		}
	})

	t.Run("another agent whose records cannot be read at all", func(t *testing.T) {
		root := hstPreUpgradeFactory(t)
		_, before := cstReportOut(t, "agent", "alpha")
		// A directory where beta's cost file belongs: the read fails, not one line of it.
		if err := os.MkdirAll(filepath.Join(root, ".agentfactory", "telemetry", "cost", "beta.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := foldTelemetryReport(root, telemetryReportFilter{}, time.Now(), time.Now().Add(time.Minute), costFoldOpts{}); err == nil {
			t.Fatalf("precondition: the unfiltered fold reads beta's unreadable cost file without an error")
		}
		_, after := cstReportOut(t, "agent", "alpha")
		if after["state"] != before["state"] || costFilterJSON(t, after["rows"]) != costFilterJSON(t, before["rows"]) {
			t.Errorf("--agent alpha with beta's records unreadable: state %v (want %v), rows changed %v",
				after["state"], before["state"], costFilterJSON(t, after["rows"]) != costFilterJSON(t, before["rows"]))
		}
	})
}

// TestDecisionBasisSaysAtCloseAndNotReportCost (K10 / DD:372): `basis` is "a fixed
// sentence saying the figures are taken inside `af done` and are not the cost figures of
// `report`". The test reads the two meanings, not the constant's equality with itself.
func TestDecisionBasisSaysAtCloseAndNotReportCost(t *testing.T) {
	for _, meaning := range []string{"taken inside af done", "not the cost figures of af telemetry report"} {
		if !strings.Contains(telemetryDecisionBasis, meaning) {
			t.Errorf("basis %q does not say %q (K10, DD:372)", telemetryDecisionBasis, meaning)
		}
	}
}

// costFilterModelWorld: alpha r-1 with s1 committed exact with one cell of cstModelO, the gap between
// s1 and s2 committed exact with no cell, and s2 committed unmeasured with no cell
// (transcript_expired): s2 is owed a figure and nobody knows which models its requests reported.
func costFilterModelWorld(t *testing.T) *costfxFactory {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	m := time.Minute
	r := f.run("alpha", "r-1")
	r.instanceStart(cstAt(0))
	r.step(cstAt(1*m), cstAt(5*m), "s1", 1, "sess-r1")
	r.step(cstAt(6*m), cstAt(9*m), "s2", 2, "sess-r1")
	r.instanceEnd(cstAt(10*m), "sess-r1")
	seededCommit(f, r, cstAt(30*m),
		seededScope{scope: telemetry.ScopeBeforeFirstStep, start: cstAt(0), end: cstAt(1 * m)},
		seededScope{scope: telemetry.ScopeStep, stepID: "s1", start: cstAt(1 * m), end: cstAt(5 * m),
			cells: []costfxTokens{{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}}},
		seededScope{scope: telemetry.ScopeBetweenSteps, stepID: "s2", start: cstAt(5 * m), end: cstAt(6 * m)},
		seededScope{scope: telemetry.ScopeStep, stepID: "s2", start: cstAt(6 * m), end: cstAt(9 * m), reason: telemetry.CostReasonTranscriptExpired},
		seededScope{scope: telemetry.ScopeAfterLastStep, start: cstAt(9 * m), end: cstAt(10 * m)})
	t.Chdir(f.Root)
	return f
}

// TestModelFilterTotalsNeverExactBesideAnUnknownScope: under
// --model, an owed scope with no figure that matches the other four filters may hold that model's
// requests, so the total cannot read exact: it reads unmeasured. Rows are unchanged.
func TestModelFilterTotalsNeverExactBesideAnUnknownScope(t *testing.T) {
	costFilterModelWorld(t)
	totals := func(p map[string]any) map[string]any {
		return cstMap(t, cstField(t, p, "totals", "report"), "totals")
	}
	t.Run("a matching figure beside the unknown scope", func(t *testing.T) {
		p := cstReportJSON(t, "model", cstModelO)
		tot := totals(p)
		if tot["state"] != telemetry.CostStateUnmeasured {
			t.Errorf("totals.state = %v under --model with an owed no-figure scope that could match, want unmeasured", tot["state"])
		}
		total := cstMapOrNil(t, tot["total"], "totals.total")
		if total == nil || cstInt(t, total["in_tokens"], "totals.total.in_tokens") != 100 {
			t.Errorf("totals.total = %v, want the matched figure (in_tokens 100)", tot["total"])
		}
		for _, row := range cstRows(t, p) {
			if row["step_id"] == "s2" {
				t.Errorf("s2 is listed under --model; F-b: a row with no cells matches no model")
			}
		}
	})
	t.Run("nothing matches the model, an unknown scope could", func(t *testing.T) {
		tot := totals(cstReportJSON(t, "model", cstModelH))
		if tot["state"] != telemetry.CostStateUnmeasured || tot["total"] != nil {
			t.Errorf("totals = state %v, total %v; want unmeasured with no figure (never exact zeros beside an unknown)", tot["state"], tot["total"])
		}
	})
	t.Run("the other filters leave the unknown scope out", func(t *testing.T) {
		tot := totals(cstReportJSON(t, "model", cstModelO, "until", costfxStamp(cstAt(5*time.Minute+30*time.Second))))
		if tot["state"] != telemetry.CostStateExact {
			t.Errorf("totals.state = %v when s2 closed after --until, want exact (only scopes the other filters match count)", tot["state"])
		}
	})
}

// TestModelFilterIgnoresScopesOwedNothing: a before_upgrade scope is owed no
// figure, so it never weakens a model-filtered total.
func TestModelFilterIgnoresScopesOwedNothing(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	incompleteExactRun(t, f)
	old := f.run("alpha", "old-1")
	old.Legacy = true
	old.step(cstAt(40*time.Minute), cstAt(41*time.Minute), "s1", 1, "sess-old")
	t.Chdir(f.Root)
	tot := cstMap(t, cstField(t, cstReportJSON(t, "model", cstModelO), "totals", "report"), "totals")
	if tot["state"] != telemetry.CostStateExact {
		t.Errorf("totals.state = %v beside a before_upgrade scope, want exact (owed nothing)", tot["state"])
	}
}

// TestImprovementVerdictIsNeverCut (RL-81): af improvement complete's evidence is
// unchanged apart from additive keys, and before this phase its read had no bound, so a bound
// lowered below the read never drops a row from its counts.
func TestImprovementVerdictIsNeverCut(t *testing.T) {
	now := time.Date(2026, 8, 15, 10, 20, 0, 0, time.UTC)
	root := setupTestFactoryForImprovement(t, map[string]bool{"alpha": true})
	seedContextRichStepPair(t, root, "alpha", "i-rich")
	orig := reportSelfBound
	t.Cleanup(func() { reportSelfBound = orig })
	reportSelfBound = time.Nanosecond
	if rows, _ := improvementContextEvidence(root, "i-rich", now); rows != 1 {
		t.Errorf("improvementContextEvidence with the report bound below the read: rows = %d, want 1 (no agent is ever cut from the verdict)", rows)
	}
}

// TestImprovementBuilderReadsNoTranscript: the builder af improvement complete reads
// folds the records alone, as it did before this phase: a scope still owed reads settling with no
// figure rather than a figure computed from the host's transcripts inside the lifecycle verb.
func TestImprovementBuilderReadsNoTranscript(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	key := trigFinishedRun(f, "alpha", "i0", "sess-i0", trigWallBase())
	dto, err := telemetryReportDTO(f.Root, telemetryReportFilter{Instance: "i0"}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range dto.Rows {
		if row.StepID != nil && *row.StepID == key.StepID {
			if row.Cost.State != telemetry.CostStateSettling || row.Cost.Total != nil {
				t.Errorf("%s reads %s with total %v, want settling with no figure (no transcript read in the lifecycle verb)",
					key.StepID, row.Cost.State, row.Cost.Total)
			}
			return
		}
	}
	t.Fatalf("no row for %s", key.StepID)
}

// costFilterGradingCell is a committed grading cell of model and rate day.
func costFilterGradingCell(r *costfxRun, at time.Time, stepID, settleID, model, day string, transcripts int64) telemetry.StepEvent {
	ev := r.cell(at, telemetry.ScopeStep, stepID, telemetry.PartGrading, settleID,
		costfxTokens{In: 30, Out: 3, Requests: 1, Transcripts: transcripts, ActiveMS: 10})
	ev.ReportedModel, ev.RateDay = model, day
	return ev
}

// TestGraderRunsUnknownAcrossCells: grading cells carry no session
// id, so grader runs split over several cells cannot be told apart: such a count is null, never a
// sum. One cell reports its own count.
func TestGraderRunsUnknownAcrossCells(t *testing.T) {
	f := newCostfxFactory(t, "alpha", "beta")
	m := time.Minute
	seed := func(agent, inst string, grading ...telemetry.StepEvent) {
		r := f.run(agent, inst)
		r.instanceStart(cstAt(0))
		r.step(cstAt(1*m), cstAt(5*m), "s1", 1, "sess-"+inst)
		r.instanceEnd(cstAt(6*m), "sess-"+inst)
		seededCommit(f, r, cstAt(30*m),
			seededScope{scope: telemetry.ScopeBeforeFirstStep, start: cstAt(0), end: cstAt(1 * m)},
			seededScope{scope: telemetry.ScopeAfterLastStep, start: cstAt(5 * m), end: cstAt(6 * m)})
		own := r.cell(cstAt(30*m), telemetry.ScopeStep, "s1", telemetry.PartOwn, inst+"-s1",
			costfxTokens{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100})
		f.seedCost(own)
		for _, g := range grading {
			g.SettleID = inst + "-s1"
			f.seedCost(g)
		}
		f.seedCost(r.settleRec(cstAt(30*m), telemetry.ScopeStep, "s1", inst+"-s1", cstAt(1*m), cstAt(5*m), 1+len(grading), ""))
	}
	ra, rb := f.run("alpha", "a-1"), f.run("beta", "b-1")
	// alpha: one grader's requests on two rate days, so two cells of one (part, model).
	seed("alpha", "a-1", costFilterGradingCell(ra, cstAt(30*m), "s1", "", cstModelH, "2026-08-10", 1),
		costFilterGradingCell(ra, cstAt(30*m), "s1", "", cstModelH, "2026-08-11", 1))
	// beta: two grader runs in one cell.
	seed("beta", "b-1", costFilterGradingCell(rb, cstAt(30*m), "s1", "", cstModelH, "2026-08-10", 2))
	t.Chdir(f.Root)
	p := cstReportJSON(t)
	b := cstMap(t, cstField(t, p, "breakdowns", "report"), "breakdowns")
	for _, fam := range []struct{ list, key string }{{"by_agent", "agent"}, {"by_run", "instance_id"}} {
		for _, e := range cstObjects(t, cstField(t, b, fam.list, "breakdowns"), fam.list) {
			switch e[fam.key] {
			case "alpha", "a-1":
				if e["grader_runs"] != nil {
					t.Errorf("%s[%v].grader_runs = %v over two grading cells, want null", fam.list, e[fam.key], e["grader_runs"])
				}
			case "beta", "b-1":
				if g := e["grader_runs"]; g == nil || cstInt(t, g, "grader_runs") != 2 {
					t.Errorf("%s[%v].grader_runs = %v over one grading cell, want its count 2", fam.list, e[fam.key], g)
				}
			}
		}
	}
	gradingTranscripts := func(c map[string]any, what string) any {
		for _, part := range cstObjects(t, cstField(t, c, "parts", what), what+".parts") {
			if part["part"] == telemetry.PartGrading {
				return part["transcripts"]
			}
		}
		t.Fatalf("%s has no grading part", what)
		return nil
	}
	if g := gradingTranscripts(seededRowCost(t, p, "a-1", "s1"), "a-1/s1"); g != nil {
		t.Errorf("a-1/s1 grading part transcripts = %v over two cells, want null", g)
	}
	if g := gradingTranscripts(seededRowCost(t, p, "b-1", "s1"), "b-1/s1"); g == nil || cstInt(t, g, "transcripts") != 2 {
		t.Errorf("b-1/s1 grading part transcripts = %v over one cell, want 2", g)
	}
	if g := gradingTranscripts(cstMap(t, cstField(t, p, "totals", "report"), "totals"), "totals"); g != nil {
		t.Errorf("totals grading part transcripts = %v over three cells, want null", g)
	}
	for _, part := range cstObjects(t, cstField(t, seededRowCost(t, p, "a-1", "s1"), "parts", "a-1/s1"), "parts") {
		if part["part"] == telemetry.PartOwn && (part["transcripts"] == nil || cstInt(t, part["transcripts"], "transcripts") != 1) {
			t.Errorf("a-1/s1 own part transcripts = %v, want 1 (a multi-cell null applies to the grading part only)", part["transcripts"])
		}
	}
}

// TestStatusNeverPrintsAllClearBesideNoFigureScopes (RL-99): the human status's
// "no scope without a figure" is printed only when every matched scope has a figure; a scope
// recorded before the upgrade, one still open, or one owed and not yet computed is named.
func TestStatusNeverPrintsAllClearBesideNoFigureScopes(t *testing.T) {
	const allClear = "no scope without a figure"
	t.Run("a pre-upgrade store", func(t *testing.T) {
		root := hstPreUpgradeFactory(t)
		costfxGateOn(t, root)
		resetReportFlags(t)
		out := ltcStatus(t, false)
		if strings.Contains(out, allClear) {
			t.Errorf("status prints %q over a pre-upgrade store, where no scope has a figure:\n%s", allClear, out)
		}
		if !strings.Contains(out, telemetry.CostStateBeforeUpgrade) {
			t.Errorf("status does not name the before_upgrade scopes:\n%s", out)
		}
	})
	t.Run("a scope owed and not yet computed", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		r := f.run("alpha", "r-p")
		r.instanceStart(cstAt(0))
		r.step(cstAt(time.Minute), cstAt(5*time.Minute), "s1", 1, "sess-p")
		r.instanceEnd(cstAt(6*time.Minute), "sess-p")
		t.Chdir(f.Root)
		resetReportFlags(t)
		if out := ltcStatus(t, false); strings.Contains(out, allClear) {
			t.Errorf("status prints %q while scopes are owed and carry no figure yet:\n%s", allClear, out)
		}
	})
	t.Run("an open step", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		incompleteExactRun(t, f)
		r := f.run("alpha", "r-open")
		r.instanceStart(cstAt(40*time.Minute), costfxNoCostRule())
		r.stepStart(cstAt(41*time.Minute), "s1", 1, "sess-open", costfxNoCostRule())
		t.Chdir(f.Root)
		resetReportFlags(t)
		if out := ltcStatus(t, false); strings.Contains(out, allClear) {
			t.Errorf("status prints %q beside an open step with no figure:\n%s", allClear, out)
		}
	})
	t.Run("every scope has a figure", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		incompleteExactRun(t, f)
		t.Chdir(f.Root)
		resetReportFlags(t)
		if out := ltcStatus(t, false); !strings.Contains(out, allClear) {
			t.Errorf("status does not print %q when every scope has a figure:\n%s", allClear, out)
		}
	})
}

// TestImprovementLineWithoutDerivedScopeIsCounted: every run_line row's cost is a
// run_lines entry's, so it is in the totals: a committed improvement scope the run's records no
// longer derive, and an owed one with no opening (no instance_end before it).
func TestImprovementLineWithoutDerivedScopeIsCounted(t *testing.T) {
	m := time.Minute
	t.Run("a commit with no derived line", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		r := f.run("alpha", "r-imp")
		r.instanceStart(cstAt(0))
		r.instanceEnd(cstAt(2*m), "sess-imp")
		r.improvementEnd(cstAt(4*m), "sess-imp")
		seededCommit(f, r, cstAt(30*m), seededScope{scope: telemetry.ScopeImprovement, start: cstAt(2 * m), end: cstAt(4 * m),
			cells: []costfxTokens{{In: 70, Out: 7, Requests: 1, Transcripts: 1, ActiveMS: 10}}})
		t.Chdir(f.Root)
		p := cstReportJSON(t)
		row := cstRow(t, p, "r-imp", "", reportRowKindRunLine)
		if cstCostOf(t, row, "improvement row")["total"] == nil {
			t.Fatalf("precondition: the improvement row carries no figure")
		}
		found := false
		for _, l := range cstObjects(t, cstField(t, p, "run_lines", "report"), "run_lines") {
			if l["instance_id"] == "r-imp" && l["scope"] == telemetry.ScopeImprovement {
				found = true
				if a, b := costFilterJSON(t, l["cost"]), costFilterJSON(t, row["cost"]); a != b {
					t.Errorf("run_lines entry cost %s, row cost %s: one scope, one object", a, b)
				}
			}
		}
		if !found {
			t.Errorf("the improvement row's figure has no run_lines entry")
		}
		total := cstMapOrNil(t, cstMap(t, p["totals"], "totals")["total"], "totals.total")
		if total == nil || cstInt(t, total["in_tokens"], "in_tokens") != 70 {
			t.Errorf("totals.total = %v, want the improvement figure (in_tokens 70)", total)
		}
	})
	t.Run("an owed improvement with no opening", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		incompleteExactRun(t, f)
		r := f.run("alpha", "r-no")
		r.instanceStart(cstAt(40 * m))
		r.step(cstAt(41*m), cstAt(45*m), "s1", 1, "sess-no")
		r.improvementEnd(cstAt(48*m), "sess-no")
		seededCommit(f, r, cstAt(60*m),
			seededScope{scope: telemetry.ScopeBeforeFirstStep, start: cstAt(40 * m), end: cstAt(41 * m)},
			seededScope{scope: telemetry.ScopeStep, stepID: "s1", start: cstAt(41 * m), end: cstAt(45 * m),
				cells: []costfxTokens{{In: 5, Out: 1, Requests: 1, Transcripts: 1, ActiveMS: 1}}},
			seededScope{scope: telemetry.ScopeAfterLastStep, start: cstAt(45 * m), end: cstAt(48 * m)})
		t.Chdir(f.Root)
		p := cstReportJSON(t)
		row := cstRow(t, p, "r-no", "", reportRowKindRunLine)
		if c := cstCostOf(t, row, "improvement row"); c["reason"] != telemetry.CostReasonNoOpening {
			t.Fatalf("precondition: the improvement row reads %v/%v, want unmeasured/no_opening", c["state"], c["reason"])
		}
		tot := cstMap(t, p["totals"], "totals")
		if tot["state"] != telemetry.CostStateUnmeasured {
			t.Errorf("totals.state = %v beside an owed improvement with no figure, want unmeasured", tot["state"])
		}
		cov := cstMap(t, p["coverage"], "coverage")
		nf := cstMap(t, cov["no_figure_by_reason"], "no_figure_by_reason")
		if n := cstInt(t, nf["no_opening"], "no_opening"); n != 1 {
			t.Errorf("coverage.no_figure_by_reason.no_opening = %d, want 1", n)
		}
	})
}

// TestRequestRowsApplyStepAndTimeFilters: --requests rows are filtered by step (the
// label value) and by time (closed inside [since, until); an unknown end matches no range).
func TestRequestRowsApplyStepAndTimeFilters(t *testing.T) {
	t1, t2 := cstAt(10*time.Minute), cstAt(20*time.Minute)
	reqs := []costFoldRequest{
		{row: telemetryRequestJSON{MessageID: "m-a1"}, stepValue: "fx/a", end: t1, endKnown: true},
		{row: telemetryRequestJSON{MessageID: "m-b2"}, stepValue: "fx/b", end: t2, endKnown: true},
		{row: telemetryRequestJSON{MessageID: "m-a-open"}, stepValue: "fx/a"},
	}
	ids := func(f telemetryReportFilter) string {
		rp := &costReport{f: f, stepValid: true, folds: []*costAgentFold{{agent: "alpha", requests: reqs}}}
		var out []string
		for _, r := range rp.requestRows() {
			out = append(out, r.MessageID)
		}
		return strings.Join(out, ",")
	}
	for _, tc := range []struct {
		name string
		f    telemetryReportFilter
		want string
	}{
		{"unfiltered", telemetryReportFilter{}, "m-a1,m-b2,m-a-open"},
		{"--step", telemetryReportFilter{Step: "fx/a"}, "m-a1,m-a-open"},
		{"--since", telemetryReportFilter{Since: t1.Add(time.Minute)}, "m-b2"},
		{"--until", telemetryReportFilter{Until: t2}, "m-a1"},
		{"--since equal to the close", telemetryReportFilter{Since: t1, Until: t1.Add(time.Second)}, "m-a1"},
		{"--step and time", telemetryReportFilter{Step: "fx/b", Until: t2}, ""},
	} {
		if got := ids(tc.f); got != tc.want {
			t.Errorf("%s: requests = [%s], want [%s]", tc.name, got, tc.want)
		}
	}
}

// TestByStepLeavesOutEndedRows: by_step is built from closed steps; a step a
// cost_boundary ended is a row with a figure, in totals, and in no by_step entry.
func TestByStepLeavesOutEndedRows(t *testing.T) {
	cell := costFoldCell{part: telemetry.PartOwn, session: "s", model: cstModelO, requests: 1,
		use: costFoldCellOf(telemetry.StepEvent{InTokens: i64p(10)}).use}
	stepsOf := func(ended bool) int {
		row := &costFoldRow{agent: "alpha", instance: "r-1", stepID: "s1", kind: reportRowKindStep, label: "a", formula: "fx",
			start: cstAt(0), end: cstAt(time.Minute), hasStart: true, closed: true, ended: ended}
		rp := &costReport{pricer: newCostPricer()}
		b := rp.breakdowns([]costContribution{{agent: "alpha", instance: "r-1", kind: reportRowKindStep, row: row,
			cost: costFoldCost{state: telemetry.CostStateExact, figure: true, cells: []costFoldCell{cell}}}})
		if len(b.ByAgent) != 1 {
			t.Fatalf("by_agent has %d entries, want 1 (the row is in the sums)", len(b.ByAgent))
		}
		return len(b.ByStep)
	}
	if n := stepsOf(false); n != 1 {
		t.Fatalf("precondition: a closed step is in %d by_step entries, want 1", n)
	}
	if n := stepsOf(true); n != 0 {
		t.Errorf("an ended step is in %d by_step entries, want 0 (B-6, RL-95)", n)
	}
}

// costFilterStructFields lists a struct's JSON fields as "json-tag:kind" from Go source, in wire order.
// An embedded struct's fields are listed in its place, as encoding/json flattens them; int and
// int64 are one wire kind ("num"); a pointer is kept, because it is what makes a key nullable; a
// named struct reduces to "T" (the two modules name their types apart).
func costFilterStructFields(t *testing.T, path, name string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	structs := map[string]*ast.StructType{}
	ast.Inspect(file, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok {
			if st, ok := ts.Type.(*ast.StructType); ok {
				structs[ts.Name.Name] = st
			}
		}
		return true
	})
	wire := map[string]string{"string": "string", "int": "num", "int64": "num", "bool": "bool"}
	var kind func(e ast.Expr) string
	kind = func(e ast.Expr) string {
		switch x := e.(type) {
		case *ast.StarExpr:
			return "*" + kind(x.X)
		case *ast.ArrayType:
			return "[]" + kind(x.Elt)
		case *ast.Ident:
			if w, ok := wire[x.Name]; ok {
				return w
			}
		}
		return "T"
	}
	var out []string
	var walk func(name string)
	walk = func(name string) {
		st := structs[name]
		if st == nil {
			t.Fatalf("no struct %s in %s", name, path)
		}
		for _, fd := range st.Fields.List {
			if len(fd.Names) == 0 && fd.Tag == nil {
				if id, ok := fd.Type.(*ast.Ident); ok {
					walk(id.Name) // embedded: flattened into this object
					continue
				}
			}
			if fd.Tag == nil {
				continue // unexported and never emitted
			}
			tag := reflect.StructTag(strings.Trim(fd.Tag.Value, "`")).Get("json")
			out = append(out, tag+":"+kind(fd.Type))
		}
	}
	walk(name)
	return out
}

// TestWebMirrorMatchesTheReportEntries: the console's mirror of the entries the
// shared goldens carry empty (requests, unattributed) or whose nullability changed keeps the
// emitter's keys, order and null-ness, read from both modules' source.
func TestWebMirrorMatchesTheReportEntries(t *testing.T) {
	web := filepath.Join("..", "..", "web", "internal", "telemetryview", "telemetryview.go")
	for _, pair := range [][2]string{
		{"telemetryRequestJSON", "ReportRequestDTO"},
		{"telemetryUnattributedJSON", "ReportUnattributedDTO"},
		{"telemetryCostPartJSON", "ReportCostPartDTO"},
		{"telemetryByAgentJSON", "ReportAgentBreakdownDTO"},
		{"telemetryByRunJSON", "ReportRunBreakdownDTO"},
	} {
		got := strings.Join(costFilterStructFields(t, "telemetry_json.go", pair[0]), " ")
		want := strings.Join(costFilterStructFields(t, web, pair[1]), " ")
		if got != want {
			t.Errorf("%s and the console's %s differ:\n emitter %s\n console %s", pair[0], pair[1], got, want)
		}
	}
}

// TestEveryAgentCutHasNoTotalFigure: a read that summed nothing because it did not
// finish has no figure: totals.total is null, never "0.000000" priced beside unmeasured.
func TestEveryAgentCutHasNoTotalFigure(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	incompleteExactRun(t, f)
	t.Chdir(f.Root)
	now := time.Now().UTC()
	fill := func(rp *costReport) telemetryReportJSON {
		var out telemetryReportJSON
		rp.fill(&out)
		return out
	}
	t.Run("every agent cut", func(t *testing.T) {
		rp := &costReport{now: now, pricer: newCostPricer(), rowCost: map[*costFoldRow]costFoldCost{}, stepValid: true}
		rp.match()
		out := fill(rp)
		if out.Totals.State != telemetry.CostStateUnmeasured || out.Totals.Total != nil {
			t.Errorf("totals = %s with total %+v when no agent was read, want unmeasured with no figure", out.Totals.State, out.Totals.Total)
		}
	})
	t.Run("the agents read matched nothing, others were cut", func(t *testing.T) {
		rp, err := foldTelemetryReport(f.Root, telemetryReportFilter{Step: "fx/none"}, now, time.Now().Add(time.Minute), costFoldOpts{})
		if err != nil {
			t.Fatal(err)
		}
		rp.finished = false
		out := fill(rp)
		if out.Totals.State != telemetry.CostStateUnmeasured || out.Totals.Total != nil {
			t.Errorf("totals = %s with total %+v over a cut read that matched nothing, want unmeasured with no figure", out.Totals.State, out.Totals.Total)
		}
	})
	t.Run("a finished read that matched nothing keeps exact zeros", func(t *testing.T) {
		rp, err := foldTelemetryReport(f.Root, telemetryReportFilter{Step: "fx/none"}, now, time.Now().Add(time.Minute), costFoldOpts{})
		if err != nil {
			t.Fatal(err)
		}
		out := fill(rp)
		if out.Totals.State != telemetry.CostStateExact || out.Totals.Total == nil {
			t.Errorf("totals = %s with total %+v, want exact zeros", out.Totals.State, out.Totals.Total)
		}
	})
}

// costFilterBlockAgentRead puts a FIFO where an agent's cost file belongs, so its fold blocks in the read
// and the bound cuts it, whatever the machine's speed. Cleanup opens the FIFO's write end once, which
// releases every reader blocked on it.
func costFilterBlockAgentRead(t *testing.T, root, agent string) {
	t.Helper()
	path := filepath.Join(root, ".agentfactory", "telemetry", "cost", agent+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	t.Cleanup(func() {
		if fh, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			fh.Close()
		}
	})
}

// TestAgentFilterIgnoresAnotherAgentCutByTheRealBound (RL-94):
// another agent cut by the report's own deadline changes neither the table's loss note nor the
// payload of `--agent X`, and another agent's cut --requests scan does not make X's read unfinished.
func TestAgentFilterIgnoresAnotherAgentCutByTheRealBound(t *testing.T) {
	const cutNote = "The read did not finish"
	t.Run("the table and the payload", func(t *testing.T) {
		root := hstPreUpgradeFactory(t)
		costFilterBlockAgentRead(t, root, "beta")
		now := time.Now().UTC()
		all, err := formatTelemetryReport(root, telemetryReportFilter{}, now, time.Now().Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(all, cutNote) {
			t.Fatalf("precondition: the unfiltered table does not say beta was cut:\n%s", all)
		}
		table, err := formatTelemetryReport(root, telemetryReportFilter{Agent: "alpha"}, now, time.Now().Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(table, cutNote) {
			t.Errorf("the table under --agent alpha says the read did not finish because beta was cut:\n%s", table)
		}
		dto, err := telemetryReportDTOWithin(root, telemetryReportFilter{Agent: "alpha"}, now, time.Now().Add(2*time.Second), costFoldOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if dto.State != telemetryStateOK || !dto.Coverage.ReadFinished {
			t.Errorf("report --json --agent alpha with beta cut: state %s, read_finished %v; want ok, true", dto.State, dto.Coverage.ReadFinished)
		}
	})
	t.Run("another agent's --requests scan cut", func(t *testing.T) {
		root := hstPreUpgradeFactory(t)
		rp, err := foldTelemetryReport(root, telemetryReportFilter{Agent: "alpha"}, time.Now().UTC(), time.Now().Add(time.Minute), costFoldOpts{})
		if err != nil {
			t.Fatal(err)
		}
		set := func(agent string, cut bool) {
			for _, a := range rp.folds {
				if a.agent == agent {
					a.requestsCut = cut
				}
			}
		}
		set("beta", true)
		if !rp.readFinished() {
			t.Errorf("--agent alpha: read_finished false because beta's --requests scan was cut, want true")
		}
		set("alpha", true)
		if rp.readFinished() {
			t.Errorf("--agent alpha: read_finished true with alpha's own --requests scan cut, want false (RL-104)")
		}
	})
}

// TestModelFilterUnknownLineOrUnattributedScope: a run line
// and an unattributed line owed a figure with none are members the model filter cannot judge, as a
// step is.
func TestModelFilterUnknownLineOrUnattributedScope(t *testing.T) {
	m := time.Minute
	exactStep := seededScope{scope: telemetry.ScopeStep, stepID: "s1", start: cstAt(1 * m), end: cstAt(5 * m),
		cells: []costfxTokens{{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}}}
	totalsUnder := func(t *testing.T, model string) map[string]any {
		t.Helper()
		return cstMap(t, cstField(t, cstReportJSON(t, "model", model), "totals", "report"), "totals")
	}
	t.Run("a run line", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		r := f.run("alpha", "r-1")
		r.instanceStart(cstAt(0))
		r.step(cstAt(1*m), cstAt(5*m), "s1", 1, "sess-r1")
		r.instanceEnd(cstAt(6*m), "sess-r1")
		seededCommit(f, r, cstAt(30*m),
			seededScope{scope: telemetry.ScopeBeforeFirstStep, start: cstAt(0), end: cstAt(1 * m)},
			exactStep,
			seededScope{scope: telemetry.ScopeAfterLastStep, start: cstAt(5 * m), end: cstAt(6 * m), reason: telemetry.CostReasonTranscriptExpired})
		t.Chdir(f.Root)
		if tot := totalsUnder(t, cstModelO); tot["state"] != telemetry.CostStateUnmeasured {
			t.Errorf("totals.state = %v under --model with an owed run line that has no figure, want unmeasured", tot["state"])
		}
	})
	t.Run("an unattributed line", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		incompleteExactRun(t, f)
		u := f.run("alpha", "")
		s := u.settleRec(cstAt(40*m), telemetry.ScopeUnattributed, "", "set-unattr-wt-u", cstAt(2*m), cstAt(3*m), 0, telemetry.CostReasonTranscriptExpired)
		s.InstanceID, s.WorktreeID, s.SessionID, s.Formula = "", "wt-u", "ses-u", ""
		f.seedCost(s)
		t.Chdir(f.Root)
		unattr := cstObjects(t, cstField(t, cstReportJSON(t), "unattributed", "report"), "unattributed")
		if len(unattr) != 1 || cstCostOf(t, unattr[0], "unattributed[0]")["total"] != nil {
			t.Fatalf("precondition: want one unattributed line with no figure, got %v", unattr)
		}
		if tot := totalsUnder(t, cstModelO); tot["state"] != telemetry.CostStateUnmeasured {
			t.Errorf("totals.state = %v under --model with an owed unattributed line that has no figure, want unmeasured", tot["state"])
		}
	})
}

// TestStatusNamesAnOpenStep: an open step owed a figure, beside
// scopes that all have one, is named by state, so the all-clear is not printed.
func TestStatusNamesAnOpenStep(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	r := f.run("alpha", "r-o")
	r.instanceStart(cstAt(0))
	r.stepStart(cstAt(time.Minute), "s1", 1, "sess-o")
	seededCommit(f, r, cstAt(2*time.Minute), seededScope{scope: telemetry.ScopeBeforeFirstStep, start: cstAt(0), end: cstAt(time.Minute)})
	t.Chdir(f.Root)
	resetReportFlags(t)
	out := ltcStatus(t, false)
	if strings.Contains(out, "no scope without a figure") || !strings.Contains(out, telemetry.CostStateOpen+" 1") {
		t.Errorf("status over one open step and one exact scope does not name the open step:\n%s", out)
	}
}

// TestStatusNamesAnUnattributedLineWithoutFigure: an unattributed line
// owed a figure with none is a scope without a figure, so the all-clear is not printed.
func TestStatusNamesAnUnattributedLineWithoutFigure(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	incompleteExactRun(t, f)
	u := f.run("alpha", "")
	s := u.settleRec(cstAt(40*time.Minute), telemetry.ScopeUnattributed, "", "set-unattr-wt-u", cstAt(2*time.Minute), cstAt(3*time.Minute), 0, telemetry.CostReasonTranscriptExpired)
	s.InstanceID, s.WorktreeID, s.SessionID, s.Formula = "", "wt-u", "ses-u", ""
	f.seedCost(s)
	t.Chdir(f.Root)
	resetReportFlags(t)
	if out := ltcStatus(t, false); strings.Contains(out, "no scope without a figure") {
		t.Errorf("status prints the all-clear beside an unattributed line with no figure:\n%s", out)
	}
}

// TestImprovementRowOfACommitMatchesTimeLikeItsLine: the row of a
// commit with no derived line closes at the commit's end, as its run_lines entry does, so a time
// range lists both or neither, even when a repeated af improvement complete wrote a later record.
func TestImprovementRowOfACommitMatchesTimeLikeItsLine(t *testing.T) {
	m := time.Minute
	f := newCostfxFactory(t, "alpha")
	r := f.run("alpha", "r-imp")
	r.instanceStart(cstAt(0))
	r.instanceEnd(cstAt(2*m), "sess-imp")
	r.improvementEnd(cstAt(4*m), "sess-imp")
	r.improvementEnd(cstAt(8*m), "sess-imp")
	seededCommit(f, r, cstAt(30*m), seededScope{scope: telemetry.ScopeImprovement, start: cstAt(2 * m), end: cstAt(4 * m),
		cells: []costfxTokens{{In: 70, Out: 7, Requests: 1, Transcripts: 1, ActiveMS: 10}}})
	t.Chdir(f.Root)
	p := cstReportJSON(t, "until", costfxStamp(cstAt(6*m)))
	line := false
	for _, l := range cstObjects(t, cstField(t, p, "run_lines", "report"), "run_lines") {
		line = line || (l["instance_id"] == "r-imp" && l["scope"] == telemetry.ScopeImprovement)
	}
	_, row := cstRowMap(t, p)["r-imp||"+reportRowKindRunLine]
	if !line || !row {
		t.Errorf("--until between the commit's end and the later record: run_lines entry listed %v, row listed %v; want both", line, row)
	}
}
