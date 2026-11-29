//go:build !integration

package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// seededScope is one scope a test commits, with the cells its winning settle names.
type seededScope struct {
	scope, stepID string
	start, end    time.Time
	reason        string
	cells         []costfxTokens
}

// seededCommit seeds each scope's cells and the cost_settle naming them, in that order (DD:321).
func seededCommit(f *costfxFactory, r *costfxRun, at time.Time, scs ...seededScope) {
	f.t.Helper()
	for i, sc := range scs {
		id := fmt.Sprintf("%s-%d", r.Instance, i)
		var evs []telemetry.StepEvent
		for _, tok := range sc.cells {
			evs = append(evs, r.cell(at, sc.scope, sc.stepID, telemetry.PartOwn, id, tok))
		}
		f.seedCost(evs...)
		f.seedCost(r.settleRec(at, sc.scope, sc.stepID, id, sc.start, sc.end, len(evs), sc.reason))
	}
}

func seededRowCost(t *testing.T, p map[string]any, inst, stepID string) map[string]any {
	t.Helper()
	return cstCostOf(t, cstRow(t, p, inst, stepID, "step"), inst+"/"+stepID)
}

// seededSessionGone is trigFinishedRun with a second session af recorded inside the step whose
// transcript is not on disk: the scope is final and its transcripts are partly gone.
func seededSessionGone(f *costfxFactory, base time.Time) {
	trigFinishedRun(f, "alpha", "i0", "sess-i0", base)
	r := f.run("alpha", "i0")
	r.sessionStart(base.Add(2*time.Minute), "sess-gone")
}

// seededUnproven is trigFinishedRun whose pane never ended and holds no request after the step's
// close: past the force horizon the scope is committed forced_horizon.
func seededUnproven(f *costfxFactory, base time.Time) {
	r := f.run("alpha", "i0")
	r.instanceStart(base)
	r.sessionStart(base.Add(time.Second), "sess-i0")
	r.step(base.Add(10*time.Second), base.Add(5*time.Minute), "bd-i0", 1, "sess-i0")
	r.instanceEnd(base.Add(5*time.Minute+time.Second), "sess-i0")
	u := costfxU(10, 20, 300, 40, 5)
	f.pane("alpha", "sess-i0", base.Add(4*time.Minute),
		costfxPrompt(base.Add(11*time.Second), "go"),
		costfxAsst("msg-i0-1", base.Add(20*time.Second), costfxModel, "end_turn", u),
		costfxAsst("msg-i0-2", base.Add(3*time.Minute), costfxModel, "end_turn", u))
}

// TestInMemoryCommitKeepsItsReason: a scope the in-memory pass would commit with a
// reason reads that reason's state gate off, as the commit reads once it is on record
// (DD:322 "shown as such, never as zero", DD:314 "unverified, never as exact"); only a commit with no
// reason reads settling.
func TestInMemoryCommitKeepsItsReason(t *testing.T) {
	for _, c := range []struct {
		name, state, reason string
		seed                func(*costfxFactory, time.Time)
	}{
		{"transcript_expired", telemetry.CostStateUnmeasured, telemetry.CostReasonTranscriptExpired, seededSessionGone},
		{"forced_horizon", telemetry.CostStateUnverified, telemetry.CostReasonForcedHorizon, seededUnproven},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newCostfxFactory(t, "alpha")
			c.seed(f, trigWallBase())
			t.Chdir(f.Root)

			if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
				t.Fatal(err)
			}
			off := seededRowCost(t, cstReportJSON(t), "i0", "bd-i0")
			if s := off["state"]; s != c.state {
				t.Errorf("gate off: the in-memory %s scope reads state %v, want %s", c.name, s, c.state)
			}
			if r := off["reason"]; r != c.reason {
				t.Errorf("gate off: the in-memory %s scope reads reason %v, want %s", c.name, r, c.reason)
			}
			if off["settled_at"] != nil {
				t.Errorf("gate off: settled_at = %v with nothing on record, want null", off["settled_at"])
			}

			costfxGateOn(t, f.Root)
			on := seededRowCost(t, cstReportJSON(t), "i0", "bd-i0")
			if on["state"] != off["state"] || on["reason"] != off["reason"] {
				t.Errorf("gate on the commit reads %v/%v, gate off the same scope read %v/%v: the in-memory read "+
					"must follow the committed rule", on["state"], on["reason"], off["state"], off["reason"])
			}
		})
	}
}

// seededRankWorld is one run whose every scope is committed: s1, s3 and the gap before s2 exact with a
// cell, s2 and the gap before s3 transcript_expired with no cell.
func seededRankWorld(t *testing.T) *costfxFactory {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	m := time.Minute
	r := f.run("alpha", "r-1")
	r.instanceStart(at(0))
	r.step(at(1*m), at(5*m), "s1", 1, "sess-r1")
	r.step(at(6*m), at(10*m), "s2", 2, "sess-r1")
	r.step(at(12*m), at(15*m), "s3", 3, "sess-r1")
	r.instanceEnd(at(16*m), "sess-r1")
	tok := costfxTokens{In: 100, Out: 10, Requests: 1, Transcripts: 1, ActiveMS: 100}
	exp := telemetry.CostReasonTranscriptExpired
	seededCommit(f, r, at(30*m),
		seededScope{scope: telemetry.ScopeBeforeFirstStep, start: at(0), end: at(1 * m)},
		seededScope{scope: telemetry.ScopeStep, stepID: "s1", start: at(1 * m), end: at(5 * m), cells: []costfxTokens{tok}},
		seededScope{scope: telemetry.ScopeBetweenSteps, stepID: "s2", start: at(5 * m), end: at(6 * m), cells: []costfxTokens{tok}},
		seededScope{scope: telemetry.ScopeStep, stepID: "s2", start: at(6 * m), end: at(10 * m), reason: exp},
		seededScope{scope: telemetry.ScopeBetweenSteps, stepID: "s3", start: at(10 * m), end: at(12 * m), reason: exp},
		seededScope{scope: telemetry.ScopeStep, stepID: "s3", start: at(12 * m), end: at(15 * m), cells: []costfxTokens{tok}},
		seededScope{scope: telemetry.ScopeAfterLastStep, start: at(15 * m), end: at(16 * m)},
	)
	t.Chdir(f.Root)
	return f
}

// TestSumsRankEveryOwedMember: a total, and a merged line, take the
// weakest state of every matched member owed a figure, with a figure or not; the figure is the sum
// of the members that have one.
func TestSumsRankEveryOwedMember(t *testing.T) {
	seededRankWorld(t)
	p := cstReportJSON(t)
	if got := seededRowCost(t, p, "r-1", "s2")["state"]; got != telemetry.CostStateUnmeasured {
		t.Fatalf("precondition: s2 reads %v, want unmeasured", got)
	}
	totals := cstMap(t, cstField(t, p, "totals", "report"), "totals")
	if s := totals["state"]; s != telemetry.CostStateUnmeasured {
		t.Errorf("totals.state = %v over an exact step and an unmeasured one with no figure, want unmeasured", s)
	}
	if in := cstInt(t, cstTotalOf(t, totals, "totals")["in_tokens"], "totals.total.in_tokens"); in != 300 {
		t.Errorf("totals.total.in_tokens = %d, want 300 (the three cells that have a figure)", in)
	}
	between := cstRunLines(t, p)["r-1|"+telemetry.ScopeBetweenSteps]
	if between == nil {
		t.Fatalf("no between_steps run line for r-1")
	}
	bc := cstCostOf(t, between, "between_steps")
	if s := bc["state"]; s != telemetry.CostStateUnmeasured {
		t.Errorf("between_steps state = %v over an exact gap and an unmeasured one with no figure, want unmeasured", s)
	}
	if in := cstInt(t, cstTotalOf(t, bc, "between_steps")["in_tokens"], "between_steps in_tokens"); in != 100 {
		t.Errorf("between_steps in_tokens = %d, want 100", in)
	}
}

// TestShortCommitReadsHistoryExpired: a commit's cells and its cost_settle are separate
// appends, so a rotation can fall between them; once retention deletes the older generation the
// commit holds fewer cells than it names (DD:321) and must not read exact over the rest.
func TestShortCommitReadsHistoryExpired(t *testing.T) {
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
	live := filepath.Join(f.TelemetryDir, "cost", "alpha.jsonl")
	f.seedCost(r.cell(at(30*m), telemetry.ScopeStep, "s1", telemetry.PartOwn, "r2-s1", tok))
	// The rotation between the two cells: the live file closes as generation 1.
	closed := live + ".g000001"
	if err := os.Rename(live, closed); err != nil {
		t.Fatal(err)
	}
	f.seedCost(r.cell(at(30*m), telemetry.ScopeStep, "s1", telemetry.PartSubagent, "r2-s1", tok))
	f.seedCost(r.settleRec(at(30*m), telemetry.ScopeStep, "s1", "r2-s1", at(1*m), at(5*m), 2, ""))
	t.Chdir(f.Root)

	whole := seededRowCost(t, cstReportJSON(t), "r-2", "s1")
	if whole["state"] != telemetry.CostStateExact {
		t.Fatalf("precondition: both generations present, s1 reads %v, want exact", whole["state"])
	}
	if err := os.Remove(closed); err != nil { // retention deletes the closed generation
		t.Fatal(err)
	}
	p := cstReportJSON(t)
	short := seededRowCost(t, p, "r-2", "s1")
	if short["state"] != telemetry.CostStateUnmeasured || short["reason"] != telemetry.CostReasonHistoryExpired {
		t.Errorf("a commit holding 1 of its 2 cells reads %v/%v, want unmeasured/history_expired", short["state"], short["reason"])
	}
	if short["total"] != nil {
		t.Errorf("a commit holding 1 of its 2 cells has total %v, want null (never an undercount)", short["total"])
	}
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	nf := cstMap(t, cstField(t, cov, "no_figure_by_reason", "coverage"), "no_figure_by_reason")
	if n := cstInt(t, nf["history_expired"], "history_expired"); n != 1 {
		t.Errorf("coverage.no_figure_by_reason.history_expired = %d, want 1", n)
	}
}

// TestCoverageCountersAreComputedOrNull: DD:542's counters are computed from what the
// read has, or null when it has nothing to count them from; never a hardcoded 0.
func TestCoverageCountersAreComputedOrNull(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	m := time.Minute
	r := f.run("alpha", "r-3")
	r.instanceStart(at(0))
	r.step(at(1*m), at(5*m), "s1", 1, "sess-r3")
	// step_seq 2 is missing: recording was off for a step in between (DD:307).
	r.step(at(8*m), at(10*m), "s3", 3, "sess-r3")
	r.instanceEnd(at(11*m), "sess-r3")
	t.Chdir(f.Root)

	// sess-r3 is recorded and has no transcript: one session on one side of the cross-check, owned
	// by s1, the first scope its records cover.
	for _, c := range []struct {
		flags    []string
		want     int64
		oneSided int64
	}{
		{nil, 1, 1},
		{[]string{"instance", "r-3"}, 1, 1},
		{[]string{"instance", "other"}, 0, 0},
		{[]string{"since", costfxStamp(at(9 * m))}, 0, 0},
		{[]string{"until", costfxStamp(at(9 * m))}, 1, 1},
	} {
		p := cstReportJSON(t, c.flags...)
		cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
		if n := cstInt(t, cstField(t, cov, "recording_off_intervals", "coverage"), "recording_off_intervals"); n != c.want {
			t.Errorf("%q: coverage.recording_off_intervals = %d, want %d", c.flags, n, c.want)
		}
		for k, want := range map[string]int64{"headless_unattributed_sessions": 0, "one_sided_sessions": c.oneSided} {
			if v := cstField(t, cov, k, "coverage"); v == nil || cstInt(t, v, k) != want {
				t.Errorf("%q: coverage.%s = %v, want %d, the sum over the matched commits", c.flags, k, v, want)
			}
		}
	}
}

// TestOverCapScopesCounted: a scope still owed whose transcript is larger than the
// watchdog tick reads is counted in coverage (RL-6's tick residual).
func TestOverCapScopesCounted(t *testing.T) {
	for _, big := range []bool{false, true} {
		t.Run(fmt.Sprintf("over_cap=%v", big), func(t *testing.T) {
			f := newCostfxFactory(t, "alpha")
			base := trigWallBase()
			r := f.run("alpha", "i0")
			r.instanceStart(base)
			r.sessionStart(base.Add(time.Second), "sess-i0")
			r.step(base.Add(10*time.Second), base.Add(5*time.Minute), "bd-i0", 1, "sess-i0")
			r.instanceEnd(base.Add(5*time.Minute+time.Second), "sess-i0")
			recs := []map[string]any{costfxPrompt(base.Add(11*time.Second), "go")}
			if big {
				pad := strings.Repeat("x", 64<<10)
				for i := 0; int64(i)*(64<<10) <= startupTranscriptScanCap; i++ {
					recs = append(recs, costfxPrompt(base.Add(12*time.Second), pad))
				}
			}
			recs = append(recs, costfxAsst("msg-1", base.Add(20*time.Second), costfxModel, "end_turn", costfxU(10, 20, 300, 40, 5)),
				costfxHostEnd())
			f.pane("alpha", "sess-i0", base.Add(6*time.Minute), recs...)
			t.Chdir(f.Root)
			if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
				t.Fatal(err)
			}
			p := cstReportJSON(t)
			cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
			v := cstField(t, cov, "over_cap_scopes", "coverage")
			if v == nil {
				t.Fatalf("coverage.over_cap_scopes is null although the pass listed every owed scope's transcripts")
			}
			n := cstInt(t, v, "over_cap_scopes")
			if big && n == 0 {
				t.Errorf("coverage.over_cap_scopes = 0 with the step's pane over %d bytes, want > 0", startupTranscriptScanCap)
			}
			if !big && n != 0 {
				t.Errorf("coverage.over_cap_scopes = %d with a small pane, want 0", n)
			}
		})
	}
}

// TestTruncatedRequestsAreAnUnfinishedRead: a --requests list the in-memory pass could
// not read whole is surfaced as an unfinished read (RL-104), never a shorter list that reads complete.
func TestTruncatedRequestsAreAnUnfinishedRead(t *testing.T) {
	w := cstRequestsWorld(t)
	if err := os.Remove(telemetryGateFile(w.f.Root)); err != nil {
		t.Fatal(err)
	}
	p := cstReportJSON(t, "instance", "inst-1", "requests", "true")
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	if len(cstRequestRows(t, p)) == 0 || cov["read_finished"] != true {
		t.Fatalf("precondition: a whole --requests read lists rows (%d) and read_finished %v", len(cstRequestRows(t, p)), cov["read_finished"])
	}
	clock := costClockFn
	t.Cleanup(func() { costClockFn = clock })
	costClockFn = func() time.Time { return time.Now().Add(time.Hour) } // the pass's slice is spent at once
	p = cstReportJSON(t, "instance", "inst-1", "requests", "true")
	cov = cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	if cov["read_finished"] != false {
		t.Errorf("a --requests pass that read no transcript gives %d rows and read_finished %v, want false", len(cstRequestRows(t, p)), cov["read_finished"])
	}
	if p["state"] != telemetryStateDegraded {
		t.Errorf("state = %v for an unfinished read, want degraded (RL-104)", p["state"])
	}
}

// TestDefinitionsCarryTheDesignSentences: the definitions say what DD:535 and DD:529
// say; the key set is RL-107's.
func TestDefinitionsCarryTheDesignSentences(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t.Chdir(f.Root)
	d := cstMap(t, cstField(t, cstReportJSON(t), "definitions", "report"), "definitions")
	cstExactKeys(t, d, "definitions", "cost", "at_close", "step_label", "step_options", "requests")
	for _, c := range []struct{ key, want string }{
		{"cost", "settled from the host's transcripts after the step closed"},
		{"cost", "the step's cost"},
		{"at_close", "taken inside af done"},
		{"at_close", "what band, compare and admission read"},
		{"at_close", "they leave out the step's last request, its other sessions and its grading"},
		{"requests", "available only while the transcripts exist"},
	} {
		if s, _ := d[c.key].(string); !strings.Contains(s, c.want) {
			t.Errorf("definitions.%s = %q, want it to say %q", c.key, s, c.want)
		}
	}
}

// TestImprovementCountsARecycledEndedStep: af improvement complete's evidence counts a
// recycled step as INTERRUPTED even when a cost_boundary later closed it and the report reads it
// ended (RL-81: that caller's output is unchanged apart from the additive keys).
func TestImprovementCountsARecycledEndedStep(t *testing.T) {
	w := cstFoldFixture(t)
	row := cstRow(t, cstReportJSON(t), "b-1", "bnd", "step")
	if row["status"] != reportRowStatusEnded {
		t.Fatalf("precondition: the recycled step b-1/bnd reads status %v in the report, want ended (S-15)", row["status"])
	}
	_, flagged := improvementContextEvidence(w.f.Root, "b-1", time.Now())
	found := false
	for _, f := range flagged {
		if f == statusInterrupted+" 1" {
			found = true
		}
	}
	if !found {
		t.Errorf("improvement evidence for b-1 flags %q, want %q among them", flagged, statusInterrupted+" 1")
	}
}

// TestSupersededCommitsFollowTheFilters: coverage counts superseded commits over what
// the read matched, like every other counter, not over every scope of the --agent.
func TestSupersededCommitsFollowTheFilters(t *testing.T) {
	f, _ := gldSeedCostStore(t)
	t.Chdir(f.Root)
	for _, c := range []struct {
		flags []string
		want  int64
	}{
		{nil, 1},
		{[]string{"agent", "alpha"}, 1},
		{[]string{"instance", "a-1"}, 1},
		{[]string{"instance", "b-1"}, 0},
		{[]string{"agent", "bravo"}, 0},
	} {
		cov := cstMap(t, cstField(t, cstReportJSON(t, c.flags...), "coverage", "report"), "coverage")
		if n := cstInt(t, cstField(t, cov, "superseded_commits", "coverage"), "superseded_commits"); n != c.want {
			t.Errorf("%q: coverage.superseded_commits = %d, want %d", c.flags, n, c.want)
		}
	}
}

// TestUnreadableRetentionRecordIsInThePayload: a retention record that does not read
// leaves what retention deleted unknown, so the payload says so (degraded), not stderr alone.
func TestUnreadableRetentionRecordIsInThePayload(t *testing.T) {
	f, _ := gldSeedCostStore(t)
	t.Chdir(f.Root)
	if p := cstReportJSON(t); p["state"] != telemetryStateOK {
		t.Fatalf("precondition: state %v, want ok", p["state"])
	}
	dir := filepath.Join(f.TelemetryDir, "retention")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alpha.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := cstReportJSON(t); p["state"] != telemetryStateDegraded {
		t.Errorf("with alpha's retention record unreadable, state = %v, want degraded", p["state"])
	}
}

// TestTableSaysRequestsAreJSONOnly: the table renders no request rows, and says
// so instead of accepting --requests silently.
func TestTableSaysRequestsAreJSONOnly(t *testing.T) {
	cstRequestsWorld(t)
	var errBuf bytes.Buffer
	telemetryCmd.SetErr(&errBuf)
	t.Cleanup(func() { telemetryCmd.SetErr(nil) })
	if _, err := cstReportRaw(t, "instance", "inst-1", "requests", "true"); err != nil {
		t.Fatalf("report --instance inst-1 --requests: %v", err)
	}
	if !strings.Contains(errBuf.String(), "--requests") {
		t.Errorf("the table run with --requests said nothing about it on stderr: %q", errBuf.String())
	}
}
