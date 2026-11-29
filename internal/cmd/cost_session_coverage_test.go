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

// covSeenRun is one finished run of alpha at base whose step sees, beside its recorded pane s1, a
// pane transcript af never recorded (s2, one side of the cross-check) and a headless session in the
// agent's directory with no launch evidence (h1). Every scope is past the force horizon at the wall
// clock.
func covSeenRun(f *costfxFactory, base time.Time) {
	f.t.Helper()
	at := func(d time.Duration) time.Time { return base.Add(d) }
	trigFinishedRun(f, "alpha", "inst-1", "s1", base)
	u := costfxU(1, 2, 3, 4, 5)
	f.pane("alpha", "s2", at(2*time.Minute+11*time.Second),
		costfxPrompt(at(2*time.Minute), "found, never recorded"),
		costfxAsst("m-s2", at(2*time.Minute+10*time.Second), costfxModel, "end_turn", u),
		costfxHostEnd())
	f.nested(f.agentDir("alpha"), "h1", at(4*time.Minute+11*time.Second),
		costfxPrompt(at(4*time.Minute), "headless, no header, no launch evidence"),
		costfxAsst("m-h1", at(4*time.Minute+10*time.Second), costfxModel, "end_turn", u),
		costfxHostEnd())
}

// covSeen is a commit's two counts, -1 for an absent field.
func covSeen(ev telemetry.StepEvent) [2]int {
	v := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	return [2]int{v(ev.HeadlessUnattributedSessions), v(ev.OneSidedSessions)}
}

func covWantCommitSeen(t *testing.T, recs []telemetry.StepEvent, key costfxScopeKey, want [2]int) {
	t.Helper()
	s := discCommit(t, recs, key)
	if got := covSeen(s.Commit); got != want {
		t.Errorf("%+v commit records [headless_unattributed, one_sided] = %v, want %v", key, got, want)
	}
}

func covWantReportSeen(t *testing.T, what string, p map[string]any, headless, oneSided any) {
	t.Helper()
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	for _, c := range []struct {
		key  string
		want any
	}{{"headless_unattributed_sessions", headless}, {"one_sided_sessions", oneSided}} {
		got := cstField(t, cov, c.key, "coverage")
		switch want := c.want.(type) {
		case nil:
			if got != nil {
				t.Errorf("%s: coverage.%s = %v, want null", what, c.key, got)
			}
		case int:
			if got == nil || cstInt(t, got, c.key) != int64(want) {
				t.Errorf("%s: coverage.%s = %v, want %d", what, c.key, got, want)
			}
		}
	}
}

// covStripSeen rewrites one cost_settle of the agent's cost file without the two counts, as a binary
// that predates them wrote it.
func covStripSeen(t *testing.T, f *costfxFactory, agent string, key costfxScopeKey) {
	t.Helper()
	path := filepath.Join(f.TelemetryDir, "cost", agent+".jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	stripped := 0
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		var ev telemetry.StepEvent
		if err := json.Unmarshal([]byte(line), &ev); err == nil && ev.Event == telemetry.EventCostSettle && costfxKeyOf(ev) == key {
			ev.HeadlessUnattributedSessions, ev.OneSidedSessions = nil, nil
			b, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			line = string(b)
			stripped++
		}
		out = append(out, line)
	}
	if stripped == 0 {
		t.Fatalf("no cost_settle of %+v to strip", key)
	}
	if err := os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSettleCommitsSessionsNoPartCounts: the settle records on each commit the headless sessions it
// saw with no launch evidence and the sessions found on one side of the cross-check, on the scope
// that owns each, and the report sums them over the commits it matches; a matched commit written
// before the counts makes the sum unknown, never 0. The in-memory pass's commits carry the same
// counts.
func TestSettleCommitsSessionsNoPartCounts(t *testing.T) {
	base := trigWallBase()
	step := costfxScopeKey{Instance: "inst-1", Scope: telemetry.ScopeStep, StepID: "bd-inst-1"}
	before := costfxScopeKey{Instance: "inst-1", Scope: telemetry.ScopeBeforeFirstStep}
	after := costfxScopeKey{Instance: "inst-1", Scope: telemetry.ScopeAfterLastStep}

	t.Run("committed", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		covSeenRun(f, base)
		f.settle("alpha", time.Now().UTC())
		recs := f.cost("alpha")
		covWantCommitSeen(t, recs, step, [2]int{1, 1})
		covWantCommitSeen(t, recs, before, [2]int{0, 0})
		covWantCommitSeen(t, recs, after, [2]int{0, 0})

		t.Chdir(f.Root)
		covWantReportSeen(t, "every commit carries the counts", cstReportJSON(t), 1, 1)

		covStripSeen(t, f, "alpha", before)
		covWantReportSeen(t, "a matched commit predates the counts", cstReportJSON(t), nil, nil)
		covWantReportSeen(t, "the commit that predates them is not matched",
			cstReportJSON(t, "since", costfxStamp(base.Add(11*time.Second))), 1, 1)
	})

	t.Run("in memory", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		covSeenRun(f, base)
		t.Chdir(f.Root)
		if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
			t.Fatal(err)
		}
		p := cstReportJSON(t)
		if s := seededRowCost(t, p, "inst-1", "bd-inst-1")["state"]; s != telemetry.CostStateSettling {
			t.Fatalf("gate off, the step reads %v, want settling (the in-memory pass's commit)", s)
		}
		covWantReportSeen(t, "the in-memory pass's commits", p, 1, 1)
	})
}

// TestSettleCountsRecordedSessionWithoutTranscript: a session af recorded whose transcript is not on
// disk is the cross-check's other side, counted once, on the first scope its records cover.
func TestSettleCountsRecordedSessionWithoutTranscript(t *testing.T) {
	base := trigWallBase()
	f := newCostfxFactory(t, "alpha")
	trigFinishedRun(f, "alpha", "inst-1", "s1", base)
	f.run("alpha", "inst-1").sessionStart(base.Add(2*time.Minute), "s-gone")
	f.settle("alpha", time.Now().UTC())
	recs := f.cost("alpha")
	covWantCommitSeen(t, recs, costfxScopeKey{Instance: "inst-1", Scope: telemetry.ScopeStep, StepID: "bd-inst-1"}, [2]int{0, 1})
	covWantCommitSeen(t, recs, costfxScopeKey{Instance: "inst-1", Scope: telemetry.ScopeAfterLastStep}, [2]int{0, 0})
}

// TestHeadlessUnattributedCountedOnceAcrossAWorktree: in a shared worktree a headless session is
// counted only when no agent running there has launch evidence for it, and then once, in the stream
// of the first eligible agent in name order, so two settlers of the worktree never count it twice.
func TestHeadlessUnattributedCountedOnceAcrossAWorktree(t *testing.T) {
	t0 := costfxT0
	e := t0.Add(20 * time.Minute)
	now := e.Add(costGradingAllowance + time.Minute)
	f := newCostfxFactory(t, "Beta", "alpha")
	f.inWorktree("wt-t", "Beta", "alpha")
	discTieRun(f, "Beta", "inst-b", "sb", e, []map[string]any{
		costfxBash("m-b-fg", t0.Add(3*time.Minute), discU(1), "tu-b", "claude -p review", false),
		costfxBashResult(t0.Add(6*time.Minute), "m-b-fg", "tu-b", ""),
	}, discU(2), discU(3))
	discTieRun(f, "alpha", "inst-a", "sa", e, nil, discU(4), discU(5))
	// Beta launched nt1; nobody has a call open at nt2's first record.
	f.nested(f.worktreePath("wt-t"), "nt1", t0.Add(5*time.Minute+11*time.Second),
		costfxPrompt(t0.Add(5*time.Minute), "nested"),
		discAsst("m-nt1", t0.Add(5*time.Minute+10*time.Second), "end_turn", discU(6)), costfxHostEnd())
	f.nested(f.worktreePath("wt-t"), "nt2", t0.Add(8*time.Minute+11*time.Second),
		costfxPrompt(t0.Add(8*time.Minute), "nested, no evidence"),
		discAsst("m-nt2", t0.Add(8*time.Minute+10*time.Second), "end_turn", discU(7)), costfxHostEnd())

	f.settle("alpha", now)
	f.settle("Beta", now)

	covWantCommitSeen(t, f.cost("alpha"), discStep("inst-a", "st-alpha"), [2]int{0, 0})
	covWantCommitSeen(t, f.cost("Beta"), discStep("inst-b", "st-Beta"), [2]int{1, 0})
}
