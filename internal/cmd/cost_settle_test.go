//go:build !integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

func setlAt(d time.Duration) time.Time { return costfxT0.Add(d) }

// setlOneStep writes a run of agent with one step [start, end) primed and closed in session sid.
func setlOneStep(f *costfxFactory, agent, inst, sid string, start, end time.Time) *costfxRun {
	r := f.run(agent, inst)
	r.instanceStart(costfxT0)
	r.sessionStart(costfxT0.Add(time.Second), sid)
	r.step(start, end, "st-1", 1, sid)
	return r
}

// TestSettleIncludesClosingRequest: the request holding the af done call reaches its file after the
// close, so a quiet file proves nothing; once it lands, every part settles to the recount (DD:912).
func TestSettleIncludesClosingRequest(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	r := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)

	u1, uLaunch, u2, uClose, uAfter := discU(1), discU(2), discU(3), discU(4), discU(5)
	uSub, uNest, uGrade := discU(6), discU(7), discU(8)
	pane := f.pane("alpha", "s1", setlAt(5*time.Minute),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "tool_use", u1),
		costfxToolResult(setlAt(time.Minute+5*time.Second), "tu-read"),
		costfxBash("m-launch", setlAt(2*time.Minute), uLaunch, "tu-claude", `claude -p "draft"`, false),
		costfxBashResult(setlAt(4*time.Minute), "m-launch", "tu-claude", ""),
		discAsst("m-2", setlAt(5*time.Minute), "tool_use", u2))
	f.sub("alpha", "s1", "a1", setlAt(time.Minute+31*time.Second),
		costfxPrompt(setlAt(time.Minute+10*time.Second), "sub task"),
		discAsst("m-sub", setlAt(time.Minute+30*time.Second), "end_turn", uSub))
	f.nested(filepath.Join(f.agentDir("alpha"), "nest"), "n1", setlAt(3*time.Minute+31*time.Second),
		costfxPrompt(setlAt(3*time.Minute), "nested"),
		discAsst("m-nest", setlAt(3*time.Minute+30*time.Second), "end_turn", uNest),
		costfxHostEnd())
	f.fidelityGrader("alpha", "g1", r.Formula, "st-1", e.Add(10*time.Second), uGrade)

	key := discStep("inst-1", "st-1")
	now1 := e.Add(costGradingAllowance + time.Second)
	f.settle("alpha", now1)
	discNoCommit(t, f.cost("alpha"), key, "the pane holds no request at or after E and has not ended")

	pane.append(now1.Add(time.Minute),
		costfxBash("m-close", e.Add(-2*time.Second), uClose, "tu-done", "af done", false),
		costfxBashResult(e.Add(time.Second), "m-close", "tu-done", ""),
		discAsst("m-after", e.Add(5*time.Second), "end_turn", uAfter))
	f.settle("alpha", now1.Add(2*time.Minute))

	s := discCommit(t, f.cost("alpha"), key)
	discExact(t, "the step", s)
	discWant(t, "part own (with the closing request)", s.ByPart[telemetry.PartOwn], discTok(u1, uLaunch, u2, uClose))
	discWant(t, "part subagent", s.ByPart[telemetry.PartSubagent], discTok(uSub))
	discWant(t, "part nested", s.ByPart[telemetry.PartNested], discTok(uNest))
	discWant(t, "part grading", s.ByPart[telemetry.PartGrading], discTok(uGrade))
	discWant(t, "the step total", s.Total, discTok(u1, uLaunch, u2, uClose, uSub, uNest, uGrade))
}

// TestSettleGraderAfterClose: a scope waits the grading allowance and for its graders to end; a
// fidelity grader is filed by the step it names, a quality grader by its instant (DD:912).
func TestSettleGraderAfterClose(t *testing.T) {
	if costGradingAllowance <= 100*time.Second {
		t.Fatalf("precondition: costGradingAllowance %v must exceed the grader's 100 s delay (RL-6 floor is 180 s)", costGradingAllowance)
	}
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	s2Start, e2 := e.Add(30*time.Second), e.Add(90*time.Second)
	r := f.run("alpha", "inst-1")
	r.instanceStart(costfxT0)
	r.sessionStart(costfxT0.Add(time.Second), "s1")
	r.step(setlAt(10*time.Second), e, "st-1", 1, "s1")
	r.stepStart(s2Start, "st-2", 2, "s1")

	u1, uGap, u2, u2post, uFid, uQual := discU(1), discU(2), discU(3), discU(4), discU(5), discU(6)
	pane := f.pane("alpha", "s1", e.Add(45*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(2*time.Minute), "end_turn", u1),
		discAsst("m-gap", e.Add(20*time.Second), "end_turn", uGap),
		discAsst("m-2", e.Add(45*time.Second), "end_turn", u2))
	f.qualityGrader("alpha", "g-qual", e.Add(49*time.Second), uQual)

	s1Key, s2Key := discStep("inst-1", "st-1"), discStep("inst-1", "st-2")
	f.settle("alpha", e.Add(60*time.Second))
	discNoCommit(t, f.cost("alpha"), s1Key, "the grading allowance has not passed")

	fid := f.grader("alpha", "g-fid", e.Add(101*time.Second),
		costfxPrompt(e.Add(99*time.Second), costfxFidelityPrompt(r.Formula, "st-1", "Step st-1", false, "costfx response")),
		costfxAsst("msg-g-fid", e.Add(100*time.Second), costfxGraderModel, "end_turn", uFid))
	r.stepEnd(e2, "st-2", 2, "s1")
	pane.append(e2.Add(5*time.Second), discAsst("m-2post", e2.Add(5*time.Second), "end_turn", u2post))

	f.settle("alpha", e.Add(costGradingAllowance+time.Second))
	discNoCommit(t, f.cost("alpha"), s1Key, "its fidelity grader has not ended")

	fid.append(e.Add(costGradingAllowance+30*time.Second), costfxHostEnd())
	f.settle("alpha", e.Add(costGradingAllowance+time.Minute))
	s1 := discCommit(t, f.cost("alpha"), s1Key)
	discExact(t, "st-1", s1)
	discWant(t, "st-1 grading (the late fidelity grader, by its Step ID)", s1.ByPart[telemetry.PartGrading], discTok(uFid))
	discWant(t, "st-1 total", s1.Total, discTok(u1, uFid))

	f.settle("alpha", e2.Add(costGradingAllowance+time.Minute))
	recs := f.cost("alpha")
	s2 := discCommit(t, recs, s2Key)
	discExact(t, "st-2", s2)
	discWant(t, "st-2 grading (the quality grader by its instant; never the fidelity grader)", s2.ByPart[telemetry.PartGrading], discTok(uQual))
	discWant(t, "st-2 total", s2.Total, discTok(u2, uQual))
	discWant(t, "st-1 after the last pass", discCommit(t, recs, s1Key).Total, discTok(u1, uFid))
}

// TestSettleLateWrittenSubagentRequest: a sub-agent file ending on tool_use is not proven ended,
// so the scope waits; the request written five minutes after the close is in the figure, and a
// message copied into the main transcript counts once (DD:913, AC-KR-1 (iii)).
func TestSettleLateWrittenSubagentRequest(t *testing.T) {
	if costGradingAllowance+6*time.Minute >= costForceHorizon {
		t.Fatalf("precondition: both passes must fall before the force horizon (allowance %v, horizon %v)", costGradingAllowance, costForceHorizon)
	}
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)

	uOwn1, uFork, uOwn2, uPost, uSub2, uLate := discU(1), discU(2), discU(3), discU(4), discU(5), discU(6)
	f.pane("alpha", "s1", e.Add(10*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-own1", setlAt(time.Minute), "end_turn", uOwn1),
		discAsst("m-fork", setlAt(3*time.Minute), "tool_use", uFork),
		discAsst("m-own2", setlAt(8*time.Minute), "end_turn", uOwn2),
		discAsst("m-post", e.Add(10*time.Second), "end_turn", uPost))
	sub := f.sub("alpha", "s1", "a1", setlAt(5*time.Minute),
		costfxPrompt(setlAt(2*time.Minute+50*time.Second), "sub task"),
		discAsst("m-fork", setlAt(3*time.Minute), "tool_use", uFork),
		discAsst("m-sub2", setlAt(5*time.Minute), "tool_use", uSub2))

	key := discStep("inst-1", "st-1")
	f.settle("alpha", e.Add(costGradingAllowance+time.Second))
	discNoCommit(t, f.cost("alpha"), key, "the sub-agent file ends on a non-terminal tool_use request")

	sub.append(e.Add(5*time.Minute), discAsst("m-late", e.Add(-30*time.Second), "end_turn", uLate))
	f.settle("alpha", e.Add(6*time.Minute))

	s := discCommit(t, f.cost("alpha"), key)
	discExact(t, "the step", s)
	discWant(t, "the step total (the forked message once)", s.Total, discTok(uOwn1, uFork, uOwn2, uSub2, uLate))
	sub2 := s.ByPart[telemetry.PartSubagent]
	if discCounted(sub2) != discTok(uSub2, uLate) && discCounted(sub2) != discTok(uFork, uSub2, uLate) {
		t.Errorf("part subagent = %+v, want m-sub2 + the late m-late (plus m-fork if the copy is filed there)", discCounted(sub2))
	}
}

// TestSettleForcedHorizonUnverified: a scope that cannot be proven complete is committed at the
// horizon as forced_horizon, never as exact, and a later write re-opens it (DD:913, CR-1).
func TestSettleForcedHorizonUnverified(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)

	uFg, uOwn, uPost, uN1, uN2, uN3 := discU(1), discU(2), discU(3), discU(4), discU(5), discU(6)
	f.pane("alpha", "s1", e.Add(20*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		costfxBash("m-fg", setlAt(2*time.Minute), uFg, "tu-fg", "claude -p long", false),
		costfxBashResult(setlAt(8*time.Minute), "m-fg", "tu-fg", ""),
		discAsst("m-own", setlAt(9*time.Minute), "end_turn", uOwn),
		discAsst("m-post", e.Add(20*time.Second), "end_turn", uPost))
	// The only file never proven complete: a nested session with no later request and no end.
	nested := f.nested(filepath.Join(f.agentDir("alpha"), "n"), "n1", setlAt(4*time.Minute),
		costfxPrompt(setlAt(3*time.Minute), "nested"),
		discAsst("m-n1", setlAt(4*time.Minute), "tool_use", uN1))

	key := discStep("inst-1", "st-1")
	f.settle("alpha", e.Add(costForceHorizon-time.Second))
	discNoCommit(t, f.cost("alpha"), key, "the horizon has not passed")

	f.settle("alpha", e.Add(costForceHorizon+time.Second))
	recs := f.cost("alpha")
	forced := discCommit(t, recs, key)
	if forced.Reason != telemetry.CostReasonForcedHorizon {
		t.Errorf("the horizon commit's cost_reason = %q, want %q", forced.Reason, telemetry.CostReasonForcedHorizon)
	}
	discWant(t, "the forced figure (what is on disk)", forced.Total, discTok(uFg, uOwn, uN1))
	first := forced.Commit.SettleID

	nested.append(e.Add(costForceHorizon+time.Minute),
		discAsst("m-n2", e.Add(-time.Minute), "tool_use", uN2),
		discAsst("m-n3", e.Add(costForceHorizon+30*time.Second), "end_turn", uN3),
		costfxHostEnd())
	f.settle("alpha", e.Add(costForceHorizon+2*time.Minute))

	recs = f.cost("alpha")
	if n := len(discCommits(recs, key)); n < 2 {
		t.Fatalf("the late write left %d commits for the step, want a superseding one after the forced commit", n)
	}
	s := discCommit(t, recs, key)
	if s.Commit.SettleID == first {
		t.Errorf("the winning commit is still the forced one (settle_id %s)", first)
	}
	discExact(t, "the superseding commit", s)
	discWant(t, "the superseding figure", s.Total, discTok(uFg, uOwn, uN1, uN2))
}

// TestSettleLateGraderSupersedes: a grader that lands after its scope's commit makes the next pass
// commit again, and the later commit wins (DD:917).
func TestSettleLateGraderSupersedes(t *testing.T) {
	t.Run("a late grader re-opens the step it names", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		e := setlAt(10 * time.Minute)
		r := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
		u1, u2, uPost, uFid := discU(1), discU(2), discU(3), discU(4)
		f.pane("alpha", "s1", e.Add(30*time.Second),
			costfxPrompt(setlAt(11*time.Second), "go"),
			discAsst("m-1", setlAt(2*time.Minute), "end_turn", u1),
			discAsst("m-2", setlAt(6*time.Minute), "end_turn", u2),
			discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost))

		key := discStep("inst-1", "st-1")
		now1 := e.Add(costGradingAllowance + time.Second)
		f.settle("alpha", now1)
		before := discCommit(t, f.cost("alpha"), key)
		discExact(t, "the first commit", before)
		discWant(t, "the first commit", before.Total, discTok(u1, u2))

		f.fidelityGrader("alpha", "g-late", r.Formula, "st-1", now1.Add(10*time.Second), uFid)
		f.settle("alpha", now1.Add(time.Minute))

		recs := f.cost("alpha")
		if n := len(discCommits(recs, key)); n < 2 {
			t.Fatalf("%d commits for the step after the late grader, want a superseding second", n)
		}
		s := discCommit(t, recs, key)
		if s.Commit.SettleID == before.Commit.SettleID {
			t.Errorf("the winning commit is still the first one (settle_id %s)", s.Commit.SettleID)
		}
		discExact(t, "the superseding commit", s)
		discWant(t, "grading after the re-open", s.ByPart[telemetry.PartGrading], discTok(uFid))
		discWant(t, "the superseding figure", s.Total, discTok(u1, u2, uFid))
	})

	t.Run("a grader that ran in the gap is counted in the step it names", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		e1, s2Start, e2 := setlAt(5*time.Minute), setlAt(8*time.Minute), setlAt(12*time.Minute)
		r := f.run("alpha", "inst-1")
		r.instanceStart(costfxT0)
		r.sessionStart(costfxT0.Add(time.Second), "s1")
		r.step(setlAt(10*time.Second), e1, "st-1", 1, "s1")
		r.step(s2Start, e2, "st-2", 2, "s1")
		u1, uGap, u2, uPost, uFid := discU(1), discU(2), discU(3), discU(4), discU(5)
		f.pane("alpha", "s1", e2.Add(30*time.Second),
			costfxPrompt(setlAt(11*time.Second), "go"),
			discAsst("m-1", setlAt(2*time.Minute), "end_turn", u1),
			discAsst("m-gap", setlAt(6*time.Minute+30*time.Second), "end_turn", uGap),
			discAsst("m-2", setlAt(10*time.Minute), "end_turn", u2),
			discAsst("m-post", e2.Add(30*time.Second), "end_turn", uPost))

		s2Key, gapKey := discStep("inst-1", "st-2"), discKey("inst-1", telemetry.ScopeBetweenSteps, "st-2")
		now1 := e2.Add(costGradingAllowance + time.Second)
		f.settle("alpha", now1)
		recs := f.cost("alpha")
		discWant(t, "st-2 before the grader lands", discCommit(t, recs, s2Key).Total, discTok(u2))
		discWant(t, "the gap before the grader lands", discCommit(t, recs, gapKey).Total, discTok(uGap))

		f.grader("alpha", "g-gap", now1.Add(30*time.Second),
			costfxPrompt(setlAt(6*time.Minute), costfxFidelityPrompt(r.Formula, "st-2", "Step st-2", false, "costfx response")),
			costfxAsst("msg-g-gap", setlAt(6*time.Minute+time.Second), costfxGraderModel, "end_turn", uFid),
			costfxHostEnd())
		f.settle("alpha", now1.Add(time.Minute))

		recs = f.cost("alpha")
		if n := len(discCommits(recs, s2Key)); n < 2 {
			t.Fatalf("%d commits for st-2 after the gap grader landed, want a superseding second", n)
		}
		s2 := discCommit(t, recs, s2Key)
		discWant(t, "st-2 grading (the gap grader names st-2)", s2.ByPart[telemetry.PartGrading], discTok(uFid))
		discWant(t, "st-2 after the re-open", s2.Total, discTok(u2, uFid))
		gap := discCommit(t, recs, gapKey)
		discWant(t, "the gap (never the grader its instant falls in)", gap.Total, discTok(uGap))
	})
}

// TestConcurrentSettlesOneCommit: two passes over one final scope at the same now leave complete,
// separately named cell sets, and the reader counts exactly one (DD:916).
func TestConcurrentSettlesOneCommit(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
	u1, u2, u3, uPost := discU(1), discU(2), discU(3), discU(4)
	f.pane("alpha", "s1", e.Add(30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", u1),
		discAsst("m-2", setlAt(4*time.Minute), "end_turn", u2),
		discAsst("m-3", setlAt(7*time.Minute), "end_turn", u3),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost))

	now := e.Add(costGradingAllowance + time.Second)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-release
			settleAgentCost(context.Background(), f.Root, "alpha", now, costfxSettleBudget)
		}()
	}
	close(release)
	wg.Wait()

	recs, stats, err := telemetry.ReadCostEvents(f.TelemetryDir, telemetry.Filter{Agent: "alpha"})
	if err != nil {
		t.Fatalf("ReadCostEvents: %v", err)
	}
	if stats.Malformed != 0 {
		t.Errorf("the cost file has %d malformed lines after two concurrent passes", stats.Malformed)
	}
	key := discStep("inst-1", "st-1")
	commits := discCommits(recs, key)
	seen := map[string]bool{}
	for _, c := range commits {
		if c.SettleID == "" || seen[c.SettleID] {
			t.Errorf("commit settle_id %q is empty or shared by two passes", c.SettleID)
		}
		seen[c.SettleID] = true
	}
	s := discCommit(t, recs, key)
	discExact(t, "the step", s)
	discWant(t, "the step (one cell set, not two)", s.Total, discTok(u1, u2, u3))
}

// TestSettleKilledBeforeCommitCountsNothing: cells with no commit of their own are invisible to the
// reader, and a settle does not mistake them for a commit (DD:916).
func TestSettleKilledBeforeCommitCountsNothing(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	r := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
	u1, u2, uPost := discU(1), discU(2), discU(3)
	f.pane("alpha", "s1", e.Add(30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", u1),
		discAsst("m-2", setlAt(6*time.Minute), "end_turn", u2),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost))

	inflated := costfxTokens{In: 900001, Out: 900002, CacheRead: 900003, CacheCreation: 900004, CacheCreation1h: 900005, Requests: 9}
	f.seedCost(
		r.cell(e, telemetry.ScopeStep, "st-1", telemetry.PartOwn, "orphan", inflated),
		r.cell(e, telemetry.ScopeStep, "st-1", telemetry.PartSubagent, "orphan", inflated))
	key := discStep("inst-1", "st-1")
	discNoCommit(t, f.cost("alpha"), key, "orphan cells are not a commit")

	f.settle("alpha", e.Add(costGradingAllowance+time.Second))

	recs := f.cost("alpha")
	orphans := 0
	for _, ev := range recs {
		if ev.Event == telemetry.EventCostCell && ev.SettleID == "orphan" {
			orphans++
		}
	}
	if orphans != 2 {
		t.Errorf("%d orphan cells in the stream after the settle, want the 2 seeded (they are never rewritten)", orphans)
	}
	s := discCommit(t, recs, key)
	if s.Commit.SettleID == "orphan" {
		t.Errorf("the settle committed the orphans' settle_id")
	}
	discExact(t, "the step", s)
	discWant(t, "the step (the recount, not recount + orphans)", s.Total, discTok(u1, u2))
}

// TestRunLinesCoverRun: every scope of one run is committed, each boundary request lands in the
// scope that starts there, and nothing before instance_start or after the run's end is counted
// (DD K5 scope table, RL-65, RL-66).
func TestRunLinesCoverRun(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	at := setlAt
	i0 := costfxT0
	e1, s2Start, e2 := at(5*time.Minute), at(8*time.Minute), at(12*time.Minute)
	ie, ic := at(13*time.Minute), at(20*time.Minute)
	runEnd := at(20*time.Minute + 40*time.Second)

	r := f.run("alpha", "inst-1")
	r.instanceStart(i0)
	r.sessionStart(i0.Add(2*time.Second), "s1")
	r.step(at(time.Minute), e1, "st-1", 1, "s1")
	r.stepStart(s2Start, "st-2", 2, "s1")
	r.gateWaiting(e2, "st-2", 2, "s1")
	r.instanceEnd(ie, "s1")
	r.improvementEnd(ic, "s1")

	n := uint(0)
	next := func() costfxUsage { n++; return discU(n) }
	uPre, uAtI := next(), next()
	uBfs, uS1a, uS1b, uGapA, uGapB, uS2a, uS2b := next(), next(), next(), next(), next(), next(), next()
	uAls1, uAls2, uImp1, uImp2, uAls3, uAls4 := next(), next(), next(), next(), next(), next()
	uAfter := next()

	f.pane("alpha", "s0", i0,
		costfxPrompt(i0.Add(-time.Minute), "before the run"),
		discAsst("m-pre", i0.Add(-30*time.Second), "end_turn", uPre),
		discAsst("m-at-i", i0, "end_turn", uAtI),
		costfxHostEnd())
	// s1 ran the final lifecycle verb (af improvement complete) and has ended, so its last record
	// is the run's end.
	f.pane("alpha", "s1", runEnd,
		costfxPrompt(i0.Add(3*time.Second), "go"),
		discAsst("m-bfs", i0.Add(30*time.Second), "end_turn", uBfs),
		discAsst("m-s1a", at(time.Minute), "end_turn", uS1a),
		discAsst("m-s1b", at(3*time.Minute), "end_turn", uS1b),
		discAsst("m-gapa", e1, "end_turn", uGapA),
		discAsst("m-gapb", at(6*time.Minute), "end_turn", uGapB),
		discAsst("m-s2a", s2Start, "end_turn", uS2a),
		discAsst("m-s2b", at(10*time.Minute), "end_turn", uS2b),
		discAsst("m-als1", e2, "end_turn", uAls1),
		discAsst("m-als2", e2.Add(30*time.Second), "end_turn", uAls2),
		discAsst("m-imp1", ie, "end_turn", uImp1),
		discAsst("m-imp2", at(16*time.Minute), "end_turn", uImp2),
		discAsst("m-als3", ic, "end_turn", uAls3),
		discAsst("m-als4", ic.Add(10*time.Second), "end_turn", uAls4),
		costfxToolResult(runEnd, "tu-last"),
		costfxHostEnd())
	f.pane("alpha", "s2", at(25*time.Minute+10*time.Second),
		costfxPrompt(at(25*time.Minute), "after the run"),
		discAsst("m-after", at(25*time.Minute+10*time.Second), "end_turn", uAfter),
		costfxHostEnd())

	f.settle("alpha", at(25*time.Minute+10*time.Second).Add(costGradingAllowance+time.Second))

	recs := f.cost("alpha")
	want := []struct {
		key costfxScopeKey
		tok costfxTokens
	}{
		{discKey("inst-1", telemetry.ScopeBeforeFirstStep, ""), discTok(uAtI, uBfs)},
		{discStep("inst-1", "st-1"), discTok(uS1a, uS1b)},
		{discKey("inst-1", telemetry.ScopeBetweenSteps, "st-2"), discTok(uGapA, uGapB)},
		{discStep("inst-1", "st-2"), discTok(uS2a, uS2b)},
		{discKey("inst-1", telemetry.ScopeAfterLastStep, ""), discTok(uAls1, uAls2, uAls3, uAls4)},
		{discKey("inst-1", telemetry.ScopeImprovement, ""), discTok(uImp1, uImp2)},
	}
	var all, run costfxTokens
	for _, w := range want {
		s := discCommit(t, recs, w.key)
		discExact(t, fmt.Sprintf("%+v", w.key), s)
		discWant(t, fmt.Sprintf("%+v", w.key), s.Total, w.tok)
		run = discPlus(run, w.tok)
	}
	for key, s := range costfxFold(recs) {
		if key.Instance == "inst-1" {
			all = discPlus(all, s.Total)
		}
	}
	discWant(t, "the run's committed total (never uPre or uAfter)", all, run)
}

// ---------------------------------------------------------------------------------------------
// TestRunPartition
// ---------------------------------------------------------------------------------------------

type setlPartReq struct {
	id      string
	at      time.Time
	u       costfxUsage
	session string
	sub     string // "" in the session's main file, else the sub-agent id holding it
	fork    bool   // a sub-agent request also copied into the session's main file
}

type setlPartSession struct {
	id    string
	start time.Time
}

type setlPartStep struct {
	id         string
	start, end time.Time
}

type setlPartRun struct {
	start    time.Time
	sessions []setlPartSession
	steps    []setlPartStep
	end      time.Time // the agent's next instance_start
	reqs     []setlPartReq
}

func setlMS(rng *rand.Rand, max time.Duration) time.Duration {
	return time.Duration(rng.Int63n(int64(max/time.Millisecond))) * time.Millisecond
}

// activeSession is the session a request at x is written by: the latest whose prompt precedes x.
func (p setlPartRun) activeSession(x time.Time) (string, bool) {
	id, ok := "", false
	for _, s := range p.sessions {
		if s.start.Add(time.Millisecond).Before(x) {
			id, ok = s.id, true
		}
	}
	return id, ok
}

// recordSession is the session a lifecycle record at x names: the latest started at or before x.
func (p setlPartRun) recordSession(x time.Time) string {
	id := p.sessions[0].id
	for _, s := range p.sessions {
		if !s.start.After(x) {
			id = s.id
		}
	}
	return id
}

// windows are the run's scopes in order, with the half-open interval each owns.
func (p setlPartRun) windows() []struct {
	key        costfxScopeKey
	start, end time.Time
} {
	type w = struct {
		key        costfxScopeKey
		start, end time.Time
	}
	out := []w{{discKey("inst-1", telemetry.ScopeBeforeFirstStep, ""), p.start, p.steps[0].start}}
	for j, s := range p.steps {
		if j > 0 {
			out = append(out, w{discKey("inst-1", telemetry.ScopeBetweenSteps, s.id), p.steps[j-1].end, s.start})
		}
		out = append(out, w{discStep("inst-1", s.id), s.start, s.end})
	}
	out = append(out, w{discKey("inst-1", telemetry.ScopeAfterLastStep, ""), p.steps[len(p.steps)-1].end, p.end})
	return out
}

func setlGenRun(rng *rand.Rand) setlPartRun {
	t0 := costfxT0
	p := setlPartRun{start: t0, sessions: []setlPartSession{{"p0", t0.Add(time.Second)}}}
	cursor := t0.Add(10*time.Second + setlMS(rng, 50*time.Second))
	nSteps := 1 + rng.Intn(4)
	for j := 0; j < nSteps; j++ {
		start := cursor
		end := start.Add(30*time.Second + setlMS(rng, 5*time.Minute))
		p.steps = append(p.steps, setlPartStep{fmt.Sprintf("st-%d", j+1), start, end})
		cursor = end.Add(time.Second + setlMS(rng, 3*time.Minute))
	}
	p.end = p.steps[len(p.steps)-1].end.Add(time.Second + setlMS(rng, 3*time.Minute))

	span := p.end.Sub(p.sessions[0].start) - 20*time.Second
	var handoffs []time.Time
	nHandoffs := rng.Intn(3)
	for k := 0; k < nHandoffs; k++ {
		handoffs = append(handoffs, p.sessions[0].start.Add(10*time.Second+setlMS(rng, span)))
	}
	sort.Slice(handoffs, func(a, b int) bool { return handoffs[a].Before(handoffs[b]) })
	for k, h := range handoffs {
		p.sessions = append(p.sessions, setlPartSession{fmt.Sprintf("p%d", k+1), h})
	}

	nReq, nSub := 0, 0
	add := func(x time.Time) {
		sid, ok := p.activeSession(x)
		if !ok {
			return
		}
		nReq++
		q := setlPartReq{id: fmt.Sprintf("m-%d", nReq), at: x, session: sid,
			u: costfxU(int64(100+rng.Intn(5000)), int64(1+rng.Intn(900)), int64(rng.Intn(90000)),
				int64(rng.Intn(3000)), int64(rng.Intn(2000)))}
		if rng.Intn(4) == 0 {
			nSub++
			q.sub = fmt.Sprintf("sa%d", nSub)
			q.fork = rng.Intn(3) == 0
		}
		p.reqs = append(p.reqs, q)
	}
	for _, w := range p.windows() {
		if rng.Intn(2) == 0 {
			add(w.start)
		}
		inside := rng.Intn(4)
		for k := 0; k < inside; k++ {
			add(w.start.Add(setlMS(rng, w.end.Sub(w.start))))
		}
	}
	return p
}

// write lays the run down: lifecycle records in time order, one main file per session (the last
// one carrying a request after the run's end, its proof of completeness), one file per sub-agent
// request, a pre-run session, and the next run's instance_start.
func (p setlPartRun) write(f *costfxFactory) {
	r := f.run("alpha", "inst-1")
	type rec struct {
		at    time.Time
		write func()
	}
	recs := []rec{{p.start, func() { r.instanceStart(p.start) }}}
	for _, s := range p.sessions {
		s := s
		recs = append(recs, rec{s.start, func() { r.sessionStart(s.start, s.id) }})
	}
	for j, s := range p.steps {
		j, s := j, s
		recs = append(recs,
			rec{s.start, func() { r.stepStart(s.start, s.id, j+1, p.recordSession(s.start)) }},
			rec{s.end, func() { r.stepEnd(s.end, s.id, j+1, p.recordSession(s.end)) }})
	}
	sort.SliceStable(recs, func(a, b int) bool { return recs[a].at.Before(recs[b].at) })
	for _, x := range recs {
		x.write()
	}
	f.run("alpha", "inst-2").instanceStart(p.end)

	main := map[string][]map[string]any{}
	last := map[string]time.Time{}
	note := func(sid string, at time.Time, m map[string]any) {
		main[sid] = append(main[sid], m)
		if at.After(last[sid]) {
			last[sid] = at
		}
	}
	for _, s := range p.sessions {
		note(s.id, s.start.Add(time.Millisecond), costfxPrompt(s.start.Add(time.Millisecond), "go"))
	}
	for _, q := range p.reqs {
		if q.sub == "" || q.fork {
			note(q.session, q.at, discAsst(q.id, q.at, "end_turn", q.u))
		}
		if q.sub != "" {
			f.sub("alpha", q.session, q.sub, q.at,
				costfxPrompt(q.at.Add(-time.Millisecond), "sub task"),
				discAsst(q.id, q.at, "end_turn", q.u))
		}
	}
	final := p.sessions[len(p.sessions)-1].id
	note(final, p.end.Add(10*time.Second), discAsst("m-next-run", p.end.Add(10*time.Second), "end_turn", discU(1)))
	for _, s := range p.sessions {
		recs := main[s.id]
		sort.SliceStable(recs, func(a, b int) bool { return recs[a]["timestamp"].(string) < recs[b]["timestamp"].(string) })
		f.pane("alpha", s.id, last[s.id], recs...)
	}
	f.pane("alpha", "pre", p.start.Add(-time.Minute),
		costfxPrompt(p.start.Add(-2*time.Minute), "before the run"),
		discAsst("m-pre", p.start.Add(-time.Minute), "end_turn", discU(2)),
		costfxHostEnd())
}

// TestRunPartition: over generated runs (recycles, sub-agents, fork copies, requests on boundary
// stamps), every in-run request is counted once, in the scope owning its instant (AC-KR-2 (v)).
func TestRunPartition(t *testing.T) {
	rng := rand.New(rand.NewSource(780))
	runs := make([]setlPartRun, 50)
	for i := range runs {
		runs[i] = setlGenRun(rng)
	}
	for i, p := range runs {
		ok := t.Run(fmt.Sprintf("run-%02d", i), func(t *testing.T) {
			f := newCostfxFactory(t, "alpha")
			p.write(f)
			// Past the horizon, so every scope is committed whatever its proofs; the property is
			// about where requests land, not when.
			f.settle("alpha", p.end.Add(costForceHorizon+time.Minute))

			want := map[costfxScopeKey]costfxTokens{}
			var wantAll costfxTokens
			ws := p.windows()
			for _, q := range p.reqs {
				for _, w := range ws {
					if !q.at.Before(w.start) && q.at.Before(w.end) {
						want[w.key] = discPlus(want[w.key], discTok(q.u))
						wantAll = discPlus(wantAll, discTok(q.u))
						break
					}
				}
			}
			recs := f.cost("alpha")
			fold := costfxFold(recs)
			var gotAll costfxTokens
			for _, w := range ws {
				s, ok := fold[w.key]
				if !ok {
					t.Errorf("%+v [%s, %s) has no commit", w.key, costfxStamp(w.start), costfxStamp(w.end))
					continue
				}
				discWant(t, fmt.Sprintf("%+v", w.key), s.Total, want[w.key])
			}
			for key, s := range fold {
				if key.Instance == "inst-1" {
					gotAll = discPlus(gotAll, s.Total)
				}
			}
			discWant(t, "the run's committed total", gotAll, wantAll)
		})
		if !ok {
			break
		}
	}
}

// ---------------------------------------------------------------------------------------------
// TestCostBoundaryEndsScope (check 2, settled here)
// ---------------------------------------------------------------------------------------------

// TestCostBoundaryEndsScope: a step ended without af done ends at its cost_boundary; a bead-close
// boundary ends only that step, a reset boundary ends the run (DD K5 scope table, RL-66).
func TestCostBoundaryEndsScope(t *testing.T) {
	t.Run("bead close ends only its step", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		b, s2Start, e2 := setlAt(5*time.Minute), setlAt(7*time.Minute), setlAt(12*time.Minute)
		r := f.run("alpha", "inst-1")
		r.instanceStart(costfxT0)
		r.sessionStart(costfxT0.Add(time.Second), "s1")
		r.stepStart(setlAt(10*time.Second), "st-1", 1, "s1")
		r.step(s2Start, e2, "st-2", 2, "s1")
		uA, uBefore, uAtB, uAfterB, uGap, uS2, uPost := discU(1), discU(2), discU(3), discU(4), discU(5), discU(6), discU(7)
		f.pane("alpha", "s1", e2.Add(30*time.Second),
			costfxPrompt(setlAt(11*time.Second), "go"),
			discAsst("m-a", setlAt(time.Minute), "end_turn", uA),
			discAsst("m-before", b.Add(-time.Millisecond), "end_turn", uBefore),
			discAsst("m-at", b, "end_turn", uAtB),
			discAsst("m-after", b.Add(time.Millisecond), "end_turn", uAfterB),
			discAsst("m-gap", setlAt(6*time.Minute), "end_turn", uGap),
			discAsst("m-s2", setlAt(9*time.Minute), "end_turn", uS2),
			discAsst("m-post", e2.Add(30*time.Second), "end_turn", uPost))
		f.seedCost(r.boundary(b, "bead close", telemetry.ScopeStep, "st-1"))

		f.settle("alpha", e2.Add(costGradingAllowance+time.Second))

		recs := f.cost("alpha")
		s1 := discCommit(t, recs, discStep("inst-1", "st-1"))
		discExact(t, "st-1", s1)
		discWant(t, "st-1 [start, B)", s1.Total, discTok(uA, uBefore))
		gap := discCommit(t, recs, discKey("inst-1", telemetry.ScopeBetweenSteps, "st-2"))
		discWant(t, "between_steps [B, st-2 start)", gap.Total, discTok(uAtB, uAfterB, uGap))
		s2 := discCommit(t, recs, discStep("inst-1", "st-2"))
		discExact(t, "st-2", s2)
		discWant(t, "st-2 (the run goes on after a bead close)", s2.Total, discTok(uS2))
	})

	t.Run("a reset ends the open step and the run", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		e1, s2Start, reset := setlAt(3*time.Minute), setlAt(4*time.Minute), setlAt(8*time.Minute)
		r := f.run("alpha", "inst-1")
		r.instanceStart(costfxT0)
		r.sessionStart(costfxT0.Add(time.Second), "s1")
		r.step(setlAt(10*time.Second), e1, "st-1", 1, "s1")
		r.stepStart(s2Start, "st-2", 2, "s1")
		uS1, uGap, uS2a, uS2b, uAtR, uLate := discU(1), discU(2), discU(3), discU(4), discU(5), discU(6)
		f.pane("alpha", "s1", reset.Add(time.Minute),
			costfxPrompt(setlAt(11*time.Second), "go"),
			discAsst("m-s1", setlAt(time.Minute), "end_turn", uS1),
			discAsst("m-gap", setlAt(3*time.Minute+30*time.Second), "end_turn", uGap),
			discAsst("m-s2a", setlAt(5*time.Minute), "end_turn", uS2a),
			discAsst("m-s2b", reset.Add(-time.Millisecond), "end_turn", uS2b),
			discAsst("m-at-r", reset, "end_turn", uAtR),
			discAsst("m-late", reset.Add(time.Minute), "end_turn", uLate))
		f.seedCost(r.boundary(reset, "down", telemetry.ScopeStep, "st-2"))

		f.settle("alpha", reset.Add(time.Minute+costGradingAllowance))

		recs := f.cost("alpha")
		discWant(t, "st-1", discCommit(t, recs, discStep("inst-1", "st-1")).Total, discTok(uS1))
		discWant(t, "between_steps", discCommit(t, recs, discKey("inst-1", telemetry.ScopeBetweenSteps, "st-2")).Total, discTok(uGap))
		s2 := discCommit(t, recs, discStep("inst-1", "st-2"))
		discExact(t, "st-2", s2)
		discWant(t, "st-2 [start, R)", s2.Total, discTok(uS2a, uS2b))
		var all costfxTokens
		for key, s := range costfxFold(recs) {
			if key.Instance == "inst-1" {
				all = discPlus(all, s.Total)
			}
		}
		discWant(t, "the run's committed total (nothing at or after R)", all, discTok(uS1, uGap, uS2a, uS2b))
	})

	t.Run("a reset after the last step ends the run line", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		e1, reset := setlAt(4*time.Minute), setlAt(6*time.Minute)
		r := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e1)
		uS1, uAls, uAtR, uLate := discU(1), discU(2), discU(3), discU(4)
		f.pane("alpha", "s1", reset.Add(time.Minute),
			costfxPrompt(setlAt(11*time.Second), "go"),
			discAsst("m-s1", setlAt(time.Minute), "end_turn", uS1),
			discAsst("m-als", setlAt(5*time.Minute), "end_turn", uAls),
			discAsst("m-at-r", reset, "end_turn", uAtR),
			discAsst("m-late", reset.Add(time.Minute), "end_turn", uLate))
		f.seedCost(r.boundary(reset, "down", telemetry.ScopeAfterLastStep, ""))

		f.settle("alpha", reset.Add(time.Minute+costGradingAllowance))

		recs := f.cost("alpha")
		discWant(t, "st-1", discCommit(t, recs, discStep("inst-1", "st-1")).Total, discTok(uS1))
		als := discCommit(t, recs, discKey("inst-1", telemetry.ScopeAfterLastStep, ""))
		discExact(t, "after_last_step", als)
		discWant(t, "after_last_step [last step_end, R)", als.Total, discTok(uAls))
	})
}

// TestSettleCappedRivalEvidenceBlocksNested: on the capped path a rival's transcript over the cap
// may hold the launch evidence that decides a nested session, so no run that session could belong
// to is committed; read whole, the rival's rank-2 call wins it. The rival's pane sits under a
// second config root, which only the rival's own recorded transcript_dir names, so the settler's
// listing never sees it.
func TestSettleCappedRivalEvidenceBlocksNested(t *testing.T) {
	t0 := costfxT0
	e := t0.Add(20 * time.Minute)
	now := e.Add(costGradingAllowance + time.Minute)
	uA1, uA2, uA3 := discU(1), discU(2), discU(3)
	uB1, uB2, uB3 := discU(4), discU(5), discU(6)
	uN := discU(7)

	f := newCostfxFactory(t, "alpha", "beta")
	f.inWorktree("wt-c", "alpha", "beta")
	discTieRun(f, "alpha", "inst-a", "sa", e, []map[string]any{
		costfxBash("m-a-bg", t0.Add(2*time.Minute), uA1, "tu-a", "./test.sh", true),
		costfxBashResult(t0.Add(2*time.Minute+time.Second), "m-a-bg", "tu-a", "bgA"),
		costfxBgDoneNotification(t0.Add(7*time.Minute+30*time.Second), "tu-a", "bgA"),
	}, uA2, uA3)

	otherDir := filepath.Join(costfxRealTempDir(t), "projects", filepath.Base(f.projectDir("beta")))
	rb := f.run("beta", "inst-b")
	rb.instanceStart(t0)
	rb.TranscriptDir = otherDir
	rb.sessionStart(t0.Add(time.Second), "sb")
	rb.stepStart(t0.Add(10*time.Second), "st-beta", 1, "sb")
	rb.TranscriptDir = f.projectDir("beta")
	rb.sessionStart(t0.Add(8*time.Minute), "sb2")
	rb.stepEnd(e, "st-beta", 1, "sb2")
	f.writeTx(filepath.Join(otherDir, "sb.jsonl"),
		costfxTxCtx{Session: "sb", Entrypoint: "cli", CWD: f.agentDir("beta")}, t0.Add(7*time.Minute),
		costfxPrompt(t0.Add(11*time.Second), strings.Repeat("padding ", 4096)),
		costfxBash("m-b-fg", t0.Add(3*time.Minute), uB1, "tu-b", `claude -p "review"`, false),
		costfxBashResult(t0.Add(6*time.Minute), "m-b-fg", "tu-b", ""))
	f.pane("beta", "sb2", e.Add(30*time.Second),
		costfxPrompt(t0.Add(8*time.Minute+time.Second), "go on"),
		discAsst("m-own-beta", t0.Add(9*time.Minute+30*time.Second), "end_turn", uB2),
		discAsst("m-post-beta", e.Add(30*time.Second), "end_turn", uB3))
	n := f.nested(f.worktreePath("wt-c"), "nc1", t0.Add(5*time.Minute+11*time.Second),
		costfxPrompt(t0.Add(5*time.Minute), "nested"),
		discAsst("m-nc", t0.Add(5*time.Minute+10*time.Second), "end_turn", uN), costfxHostEnd())

	size := func(path string) int64 {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	capBytes := size(filepath.Join(otherDir, "sb.jsonl")) - 1
	underCap := []string{filepath.Join(f.projectDir("alpha"), "sa.jsonl"), filepath.Join(f.projectDir("beta"), "sb2.jsonl"), n.Path}
	for _, p := range underCap {
		if size(p) > capBytes {
			t.Fatalf("precondition: %s (%d bytes) is over the cap %d; only beta's first pane may be", p, size(p), capBytes)
		}
	}
	keyA, keyB := discStep("inst-a", "st-alpha"), discStep("inst-b", "st-beta")

	res := settleAgentCostCapped(context.Background(), f.Root, "", now, costfxSettleBudget, capBytes)
	if res.SkippedOverCap == 0 {
		t.Errorf("SkippedOverCap = 0, want beta's first pane counted")
	}
	discNoCommit(t, f.cost("alpha"), keyA, "beta's unread pane may hold the call that launched nc1")
	discNoCommit(t, f.cost("beta"), keyB, "beta's own pane is over the cap")

	f.settle("alpha", now)
	f.settle("beta", now)
	as := discCommit(t, f.cost("alpha"), keyA)
	discExact(t, "alpha's step", as)
	discWant(t, "alpha's step (nc1 is beta's)", as.Total, discTok(uA1, uA2))
	bs := discCommit(t, f.cost("beta"), keyB)
	discExact(t, "beta's step", bs)
	discWant(t, "beta's nested part (the rank-2 call wins)", bs.ByPart[telemetry.PartNested], discTok(uN))
	discWant(t, "beta's step", bs.Total, discTok(uB1, uB2, uN))
}

// TestSettleExhaustedPassCommitsWhatItRead: a slice that runs out after the first run's transcript
// still commits that run's scopes; the later run, whose transcript was never opened, stays pending
// and the read bound still reaches back to it.
func TestSettleExhaustedPassCommitsWhatItRead(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e1 := setlAt(10 * time.Minute)
	r1 := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e1)
	r1.instanceEnd(e1.Add(time.Second), "s1")
	u1, u2 := discU(1), discU(2)
	f.pane("alpha", "s1", e1.Add(30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", u1),
		costfxHostEnd())

	s2 := setlAt(2 * time.Hour)
	e2 := s2.Add(10 * time.Minute)
	r2 := f.run("alpha", "inst-2")
	r2.instanceStart(s2)
	r2.sessionStart(s2.Add(time.Second), "s2")
	r2.step(s2.Add(10*time.Second), e2, "st-2", 1, "s2")
	r2.instanceEnd(e2.Add(time.Second), "s2")
	f.pane("alpha", "s2", e2.Add(30*time.Second),
		costfxPrompt(s2.Add(11*time.Second), "go"),
		discAsst("m-2", s2.Add(time.Minute), "end_turn", u2),
		costfxHostEnd())
	now := e2.Add(costGradingAllowance + time.Minute)
	key1, key2 := discStep("inst-1", "st-1"), discStep("inst-2", "st-2")

	deadline := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	spent := false
	clock, open := costClockFn, costOpenTranscriptFn
	t.Cleanup(func() { costClockFn, costOpenTranscriptFn = clock, open })
	costClockFn = func() time.Time {
		if spent {
			return deadline
		}
		return deadline.Add(-time.Second)
	}
	costOpenTranscriptFn = func(path string) (*os.File, error) {
		if filepath.Base(path) == "s1.jsonl" {
			spent = true
		}
		return open(path)
	}

	res, err := settleAgentScopes(f.Root, "alpha", now, deadline, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Exhausted {
		t.Fatalf("precondition: the pass did not run out of its slice (%+v)", res)
	}
	recs := f.cost("alpha")
	s := discCommit(t, recs, key1)
	discExact(t, "st-1 (read whole before the slice ran out)", s)
	discWant(t, "st-1", s.Total, discTok(u1))
	discNoCommit(t, recs, key2, "s2 was never opened")
	st, ok, err := telemetry.ReadCostState(f.TelemetryDir, "alpha")
	if err != nil || !ok {
		t.Fatalf("cost state after the pass: present %v, err %v", ok, err)
	}
	from, perr := time.Parse(telemetry.TimestampLayout, st.ReadFrom)
	if perr != nil || from.After(s2) {
		t.Errorf("read_from = %q, want at or before inst-2's start %s", st.ReadFrom, costfxStamp(s2))
	}

	costClockFn, costOpenTranscriptFn = clock, open
	f.settle("alpha", now)
	discWant(t, "st-2 once a pass reads s2", discCommit(t, f.cost("alpha"), key2).Total, discTok(u2))
}

// TestSettlePartialTranscriptLossNotExact: a step that crosses a recycle, whose first session's
// transcript is gone from the recorded directory, is never committed as exact: what remains is an
// undercount (DD:270, DD:325).
func TestSettlePartialTranscriptLossNotExact(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	r := f.run("alpha", "inst-1")
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), "s1")
	r.stepStart(t0.Add(10*time.Second), "st-1", 1, "s1")
	r.sessionStart(t0.Add(5*time.Minute), "s2")
	e := t0.Add(9 * time.Minute)
	r.stepEnd(e, "st-1", 1, "s2")
	f.pane("alpha", "s2", e.Add(20*time.Second),
		costfxPrompt(t0.Add(5*time.Minute+2*time.Second), "resume"),
		discAsst("m-2a", t0.Add(6*time.Minute), "end_turn", discU(1)),
		discAsst("m-2post", e.Add(20*time.Second), "end_turn", discU(2)))

	f.settle("alpha", e.Add(costGradingAllowance+time.Second))

	s := discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"))
	if s.Reason != telemetry.CostReasonTranscriptExpired {
		t.Errorf("reason = %q, want %q: the step's s1 transcript is gone", s.Reason, telemetry.CostReasonTranscriptExpired)
	}
	discWant(t, "the readable s2 request kept under the expired commit", s.Total, discTok(discU(1)))
}

// setlAppendBulk appends tool-result records stamped at at to x, enough that the scanner takes about
// want to read them on this machine: a fixed size that overruns a slice here may not on a faster one.
func setlAppendBulk(t *testing.T, x *costfxTx, at time.Time, want time.Duration) int64 {
	t.Helper()
	rec := costfxToolResult(at, "toolu_bulk")
	rec["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["content"] = strings.Repeat("y", 1000)
	line, err := json.Marshal(x.stamped(rec))
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat(append(line, '\n'), (4<<20)/(len(line)+1))
	sample := bytes.Repeat(chunk, 4)
	start := time.Now()
	cost.ScanTranscripts([]cost.Transcript{{Name: "sample", Session: x.Ctx.Session, Main: true, R: bytes.NewReader(sample)}})
	perByte := time.Since(start).Seconds() / float64(len(sample))
	chunks := int(want.Seconds() / perByte / float64(len(chunk)))
	chunks = max(16, min(chunks, 128))

	fh, err := os.OpenFile(x.Path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < chunks; i++ {
		if _, err := fh.Write(chunk); err != nil {
			fh.Close()
			t.Fatal(err)
		}
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	return int64(chunks) * int64(len(chunk))
}

// TestDoneSettleStaysInsideItsSlice: af done settles inside the closing tool call, so a transcript
// too large to read in its slice is abandoned part-way rather than read to the end. The part read
// proves nothing and counts nothing, the scope stays pending, and a pass with the time to read the
// file whole commits it (RL-6).
func TestDoneSettleStaysInsideItsSlice(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
	uOwn, uPost := discU(1), discU(2)
	pane := f.pane("alpha", "s1", e,
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-own", setlAt(time.Minute), "end_turn", uOwn))
	bulk := setlAppendBulk(t, pane, setlAt(2*time.Minute), time.Second)
	pane.append(e.Add(20*time.Second), discAsst("m-post", e.Add(20*time.Second), "end_turn", uPost))
	now := e.Add(costGradingAllowance + time.Minute)
	key := discStep("inst-1", "st-1")
	const tolerance = 400 * time.Millisecond

	start := time.Now()
	res := settleAgentCost(context.Background(), f.Root, "alpha", now, costDoneSettleSlice)
	took := time.Since(start)
	if took > costDoneSettleSlice+tolerance {
		t.Errorf("af done's settle took %v over a %d MiB transcript, want within its %v slice plus %v",
			took, bulk>>20, costDoneSettleSlice, tolerance)
	}
	if !res.Exhausted {
		t.Errorf("Exhausted = false after %v, want true: the transcript cannot be read inside the slice", took)
	}
	discNoCommit(t, f.cost("alpha"), key, "s1 was abandoned part-way, and a part read proves nothing")

	start = time.Now()
	f.settle("alpha", now)
	t.Logf("%d MiB transcript: af done's settle %v, an unbounded settle %v", bulk>>20, took, time.Since(start))
	s := discCommit(t, f.cost("alpha"), key)
	discExact(t, "the step once s1 is read whole", s)
	discWant(t, "the step", s.Total, discTok(uOwn))
}

// TestSettleUnreadableTranscriptForcedAtHorizon: a transcript that fails to open on every pass does
// not hold its scope pending forever. Once the force horizon has passed since the scope's end it is
// committed forced_horizon with what could be read (DD:314).
func TestSettleUnreadableTranscriptForcedAtHorizon(t *testing.T) {
	for _, c := range []struct {
		name   string
		broken func(f *costfxFactory) string
		want   func(own, sub costfxUsage) costfxTokens
	}{
		{"a sub-agent file", func(f *costfxFactory) string { return costfxSubPath(f.projectDir("alpha"), "s1", "a1") },
			func(own, sub costfxUsage) costfxTokens { return discTok(own) }},
		{"the pane itself", func(f *costfxFactory) string { return filepath.Join(f.projectDir("alpha"), "s1.jsonl") },
			func(own, sub costfxUsage) costfxTokens { return discTok() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newCostfxFactory(t, "alpha")
			e := setlAt(10 * time.Minute)
			setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
			uOwn, uPost, uSub := discU(1), discU(2), discU(3)
			f.pane("alpha", "s1", e.Add(20*time.Second),
				costfxPrompt(setlAt(11*time.Second), "go"),
				discAsst("m-own", setlAt(time.Minute), "end_turn", uOwn),
				discAsst("m-post", e.Add(20*time.Second), "end_turn", uPost))
			f.sub("alpha", "s1", "a1", setlAt(3*time.Minute),
				costfxPrompt(setlAt(2*time.Minute), "sub task"),
				discAsst("m-sub", setlAt(3*time.Minute), "end_turn", uSub))

			broken := c.broken(f)
			open := costOpenTranscriptFn
			t.Cleanup(func() { costOpenTranscriptFn = open })
			costOpenTranscriptFn = func(path string) (*os.File, error) {
				if path == broken {
					return nil, fmt.Errorf("injected: %s cannot be read", path)
				}
				return open(path)
			}
			key := discStep("inst-1", "st-1")

			f.settle("alpha", e.Add(costForceHorizon-time.Second))
			discNoCommit(t, f.cost("alpha"), key, "the horizon has not passed")

			f.settle("alpha", e.Add(costForceHorizon+time.Second))
			s := discCommit(t, f.cost("alpha"), key)
			if s.Reason != telemetry.CostReasonForcedHorizon {
				t.Errorf("cost_reason = %q, want %q", s.Reason, telemetry.CostReasonForcedHorizon)
			}
			discWant(t, "the forced figure (what could be read)", s.Total, c.want(uOwn, uSub))
		})
	}
}

// A first pass whose history read overruns its slice must still record how far it got: RL-70's
// first pass "reads everything once", so the next pass must start from the bound, not repeat it.
func TestSettleFirstPassOverrunStillWritesState(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	e := t0.Add(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", t0.Add(10*time.Second), e)
	f.pane("alpha", "s1", e.Add(30*time.Second),
		costfxPrompt(t0.Add(11*time.Second), "go"),
		discAsst("m-own", t0.Add(time.Minute), "end_turn", discU(1)),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", discU(2)),
		costfxHostEnd())
	now := e.Add(costGradingAllowance + time.Second)
	statePath := filepath.Join(f.TelemetryDir, "cost", "alpha.state")

	real := time.Now()
	deadline := real.Add(time.Hour)
	calls := 0
	clock := costClockFn
	t.Cleanup(func() { costClockFn = clock })
	costClockFn = func() time.Time {
		calls++
		if calls == 1 {
			return real
		}
		return deadline.Add(time.Second)
	}
	if _, err := settleAgentScopes(f.Root, "alpha", now, deadline, 0); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	costClockFn = clock

	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("the first pass overran its slice after reading the history and wrote no %s (%v), so every later pass repeats the full read", statePath, err)
	}
	discNoCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"), "the overrun pass read no transcript")

	f.settle("alpha", now)
	discExact(t, "the next pass, starting from the recorded bound", discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1")))
}
