//go:build !integration

package cmd

import (
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// scntSeedRun seeds one run of agent with one closed step per entry of steps, each committed with
// the cells given for it, plus committed empty run lines around the steps.
func scntSeedRun(f *costfxFactory, agent, inst string, steps ...[]telemetry.StepEvent) *costfxRun {
	f.t.Helper()
	m := time.Minute
	r := f.run(agent, inst)
	r.instanceStart(cstAt(0))
	end := cstAt(1 * m)
	for i := range steps {
		start := cstAt(time.Duration(1+2*i) * m)
		end = start.Add(m)
		r.step(start, end, scntStepID(i), i+1, "sess-"+inst)
	}
	r.instanceEnd(end.Add(m), "sess-"+inst)
	seededCommit(f, r, cstAt(30*m),
		seededScope{scope: telemetry.ScopeBeforeFirstStep, start: cstAt(0), end: cstAt(1 * m)},
		seededScope{scope: telemetry.ScopeAfterLastStep, start: end, end: end.Add(m)})
	for i, cells := range steps {
		start := cstAt(time.Duration(1+2*i) * m)
		id := inst + "-" + scntStepID(i)
		for _, c := range cells {
			c.SettleID = id
			f.seedCost(c)
		}
		f.seedCost(r.settleRec(cstAt(30*m), telemetry.ScopeStep, scntStepID(i), id, start, start.Add(m), len(cells), ""))
	}
	return r
}

func scntStepID(i int) string { return string(rune('a'+i)) + "-step" }

// scntCell is a committed cell of a step: part, session, rate day and transcripts as given.
func scntCell(r *costfxRun, stepIdx int, part, session, day string, transcripts int64) telemetry.StepEvent {
	ev := r.cell(cstAt(30*time.Minute), telemetry.ScopeStep, scntStepID(stepIdx), part, "",
		costfxTokens{In: 10, Out: 1, Requests: 1, Transcripts: transcripts, ActiveMS: 10})
	ev.SessionID, ev.RateDay = session, day
	if part == telemetry.PartGrading {
		ev.SessionID, ev.ReportedModel = "", cstModelH
	}
	return ev
}

func scntEntry(t *testing.T, p map[string]any, list, key, want string) map[string]any {
	t.Helper()
	b := cstMap(t, cstField(t, p, "breakdowns", "report"), "breakdowns")
	for _, e := range cstObjects(t, cstField(t, b, list, "breakdowns"), list) {
		if e[key] == want {
			return e
		}
	}
	t.Fatalf("breakdowns.%s has no entry %s=%s", list, key, want)
	return nil
}

func scntPart(t *testing.T, c map[string]any, part, what string) map[string]any {
	t.Helper()
	for _, e := range cstObjects(t, cstField(t, c, "parts", what), what+".parts") {
		if e["part"] == part {
			return e
		}
	}
	t.Fatalf("%s has no %s part", what, part)
	return nil
}

func scntWantCount(t *testing.T, what string, v any, want int64) {
	t.Helper()
	if v == nil || cstInt(t, v, what) != want {
		t.Errorf("%s = %v, want %d", what, v, want)
	}
}

// TestGraderRunsCountedPerScope: grader runs are told apart by the scope they graded, so two graded
// steps with one grading cell each are two grader runs on by_agent and by_run, and only a scope
// whose own grading spans several cells (one grader's requests on two rate days) makes a count
// unknown.
func TestGraderRunsCountedPerScope(t *testing.T) {
	f := newCostfxFactory(t, "alpha", "beta")
	ra, rb := f.run("alpha", "a-1"), f.run("beta", "b-1")
	scntSeedRun(f, "alpha", "a-1",
		[]telemetry.StepEvent{scntCell(ra, 0, telemetry.PartOwn, "sess-a-1", "2026-08-10", 1),
			scntCell(ra, 0, telemetry.PartGrading, "", "2026-08-10", 1)},
		[]telemetry.StepEvent{scntCell(ra, 1, telemetry.PartOwn, "sess-a-1", "2026-08-10", 1),
			scntCell(ra, 1, telemetry.PartGrading, "", "2026-08-10", 1)})
	scntSeedRun(f, "beta", "b-1",
		[]telemetry.StepEvent{scntCell(rb, 0, telemetry.PartGrading, "", "2026-08-10", 1),
			scntCell(rb, 0, telemetry.PartGrading, "", "2026-08-11", 1)},
		[]telemetry.StepEvent{scntCell(rb, 1, telemetry.PartGrading, "", "2026-08-11", 1)})
	t.Chdir(f.Root)

	p := cstReportJSON(t)
	scntWantCount(t, "by_agent[alpha].grader_runs", scntEntry(t, p, "by_agent", "agent", "alpha")["grader_runs"], 2)
	scntWantCount(t, "by_run[a-1].grader_runs", scntEntry(t, p, "by_run", "instance_id", "a-1")["grader_runs"], 2)
	for _, e := range []struct{ list, key, val string }{{"by_agent", "agent", "beta"}, {"by_run", "instance_id", "b-1"}} {
		if g := scntEntry(t, p, e.list, e.key, e.val)["grader_runs"]; g != nil {
			t.Errorf("%s[%s].grader_runs = %v; one of its scopes holds one grader's requests in two cells, want null", e.list, e.val, g)
		}
	}

	pa := cstReportJSON(t, "agent", "alpha")
	totals := cstMap(t, cstField(t, pa, "totals", "report"), "totals")
	scntWantCount(t, "alpha's totals grading part transcripts", scntPart(t, totals, telemetry.PartGrading, "totals")["transcripts"], 2)
	pb := cstReportJSON(t, "agent", "beta")
	totals = cstMap(t, cstField(t, pb, "totals", "report"), "totals")
	if g := scntPart(t, totals, telemetry.PartGrading, "totals")["transcripts"]; g != nil {
		t.Errorf("beta's totals grading part transcripts = %v over a scope of two grading cells, want null", g)
	}
	scntWantCount(t, "b-1/b-step grading part transcripts", scntPart(t, seededRowCost(t, pb, "b-1", scntStepID(1)), telemetry.PartGrading, "b-1/b-step")["transcripts"], 1)
}

// TestPartTranscriptsOneFileAcrossMidnight: one pane session whose requests fall on two UTC days is
// two cells of one transcript, so its own part counts one transcript, as pane_sessions does, in the
// step, in the totals and across the two steps the session ran through. A session's sub-agent cells
// name no file, so two of them in one step (two days) may be one sub-agent file or two: unknown.
func TestPartTranscriptsOneFileAcrossMidnight(t *testing.T) {
	f := newCostfxFactory(t, "alpha", "beta")
	ra, rb := f.run("alpha", "a-1"), f.run("beta", "b-1")
	scntSeedRun(f, "alpha", "a-1",
		[]telemetry.StepEvent{scntCell(ra, 0, telemetry.PartOwn, "sess-a-1", "2026-08-10", 1),
			scntCell(ra, 0, telemetry.PartOwn, "sess-a-1", "2026-08-11", 1)},
		[]telemetry.StepEvent{scntCell(ra, 1, telemetry.PartOwn, "sess-a-1", "2026-08-11", 1)})
	scntSeedRun(f, "beta", "b-1",
		[]telemetry.StepEvent{scntCell(rb, 0, telemetry.PartSubagent, "sess-b-1", "2026-08-10", 1),
			scntCell(rb, 0, telemetry.PartSubagent, "sess-b-1", "2026-08-11", 1)},
		[]telemetry.StepEvent{scntCell(rb, 1, telemetry.PartSubagent, "sess-b-1", "2026-08-11", 2)})
	t.Chdir(f.Root)

	pb := cstReportJSON(t, "agent", "beta")
	if g := scntPart(t, seededRowCost(t, pb, "b-1", scntStepID(0)), telemetry.PartSubagent, "b-1/a-step")["transcripts"]; g != nil {
		t.Errorf("b-1/a-step sub-agent part transcripts = %v over two cells of one session, want null", g)
	}
	scntWantCount(t, "b-1/b-step sub-agent part transcripts",
		scntPart(t, seededRowCost(t, pb, "b-1", scntStepID(1)), telemetry.PartSubagent, "b-1/b-step")["transcripts"], 2)

	p := cstReportJSON(t, "agent", "alpha")
	scntWantCount(t, "by_agent[alpha].pane_sessions", scntEntry(t, p, "by_agent", "agent", "alpha")["pane_sessions"], 1)
	scntWantCount(t, "a-1/a-step own part transcripts", scntPart(t, seededRowCost(t, p, "a-1", scntStepID(0)), telemetry.PartOwn, "a-1/a-step")["transcripts"], 1)
	totals := cstMap(t, cstField(t, p, "totals", "report"), "totals")
	scntWantCount(t, "totals own part transcripts", scntPart(t, totals, telemetry.PartOwn, "totals")["transcripts"], 1)
}
