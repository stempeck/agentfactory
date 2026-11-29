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

// graderTarget re-checks the grader's cwd against each found run, so the grader leg of attribute()'s
// cwd binding decides only for a run that was not found: its grader must stay nobody's, and so stay
// out of the --requests rows of that run.
func TestSettleGraderOfNotFoundRunIsNobodys(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	rootDir := f.projectDir("alpha")
	e1 := setlAt(10 * time.Minute)
	r1 := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e1)
	r1.instanceEnd(e1.Add(time.Second), "s1")
	f.pane("alpha", "s1", e1.Add(30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", discU(1)),
		costfxHostEnd())
	f.inWorktree("wt-x", "alpha")
	s2 := setlAt(time.Hour)
	e2 := s2.Add(10 * time.Minute)
	r2 := f.run("alpha", "inst-2")
	r2.instanceStart(s2)
	r2.sessionStart(s2.Add(time.Second), "s2")
	r2.step(s2.Add(10*time.Second), e2, "st-2", 1, "s2")
	discSymlink(t, filepath.Join(costfxRealTempDir(t), "elsewhere"), f.projectDir("alpha"))
	g := f.writeTx(filepath.Join(rootDir, "g2.jsonl"), costfxTxCtx{Session: "g2", Entrypoint: "sdk-cli", CWD: f.agentDir("alpha")}, e2.Add(11*time.Second),
		costfxPrompt(e2.Add(10*time.Second), costfxFidelityPrompt(r2.Formula, "st-2", "Step st-2", false, "costfx response")),
		costfxAsst("msg-g2", e2.Add(11*time.Second), costfxGraderModel, "end_turn", discU(8)),
		costfxHostEnd())
	now := e2.Add(costForceHorizon + time.Minute)
	p, err := settleAgentScopesInMemory(f.Root, "alpha", now, time.Now().Add(time.Minute), time.Time{}, time.Time{}, "inst-2")
	if err != nil {
		t.Fatal(err)
	}
	for _, mr := range p.mem.requests {
		if mr.req.ID == "msg-g2" {
			t.Errorf("the --requests rows of not-found run %s list grader request msg-g2", mr.scope.run.instance)
		}
	}
	for _, x := range p.files {
		if x.path == g.Path && x.role == costRoleGrader {
			t.Errorf("grader g2 was attributed to not-found run %s", x.target.run.instance)
		}
	}
}

// Agents whose names differ only in "_" and "-" share one project directory; each one's step is
// graded by its own grader, never by the other agent's.
func TestGraderInSharedSlugDirIsNotAttributedAcross(t *testing.T) {
	f := newCostfxFactory(t, "a_b", "a-b")
	e := setlAt(10 * time.Minute)
	ab := setlOneStep(f, "a_b", "inst-ab", "sA", setlAt(10*time.Second), e)
	setlOneStep(f, "a-b", "inst-ad", "sB", setlAt(12*time.Second), e)
	f.pane("a_b", "sA", e.Add(30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-a", setlAt(time.Minute), "end_turn", discU(1)),
		discAsst("m-a-post", e.Add(30*time.Second), "end_turn", discU(2)),
		costfxHostEnd())
	uMine, uTheirs := discU(3), discU(4)
	f.fidelityGrader("a_b", "gA", ab.Formula, "st-1", e.Add(10*time.Second), uMine)
	f.fidelityGrader("a-b", "gB", ab.Formula, "st-1", e.Add(20*time.Second), uTheirs)
	f.settle("a_b", e.Add(costGradingAllowance+time.Minute))
	s := discCommit(t, f.cost("a_b"), discStep("inst-ab", "st-1"))
	discWant(t, "a_b's grading part", s.ByPart[telemetry.PartGrading], discTok(uMine))
}

func settleShapeFaultRun(t *testing.T, raw func(x *costfxTx, at time.Time)) costfxScope {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	e := setlAt(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
	x := f.pane("alpha", "s1", setlAt(time.Minute),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", discU(1)))
	raw(x, setlAt(2*time.Minute))
	x.append(e.Add(30*time.Second),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", discU(2)),
		costfxHostEnd())
	f.settle("alpha", e.Add(costGradingAllowance+time.Minute))
	return discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"))
}

// A line the reducer cannot read may have held a request, so the scope is never exact.
func TestSettleUnparsedLineIsUnverifiedShape(t *testing.T) {
	s := settleShapeFaultRun(t, func(x *costfxTx, at time.Time) { x.appendRaw(at, "this line is not JSON\n") })
	if s.Reason != telemetry.CostReasonUnverifiedShape {
		t.Errorf("reason = %q, want %q", s.Reason, telemetry.CostReasonUnverifiedShape)
	}
	discWant(t, "the readable request", s.Total, discTok(discU(1)))
}

func TestSettleOverLongLineIsUnverifiedShape(t *testing.T) {
	s := settleShapeFaultRun(t, func(x *costfxTx, at time.Time) {
		x.appendRaw(at, `{"type":"progress","padding":"`+strings.Repeat("x", 4<<20+16)+`"}`+"\n")
	})
	if s.Reason != telemetry.CostReasonUnverifiedShape {
		t.Errorf("reason = %q, want %q", s.Reason, telemetry.CostReasonUnverifiedShape)
	}
	discWant(t, "the readable request", s.Total, discTok(discU(1)))
}

// A pass whose deadline cuts the read leaves the cut scope uncommitted, even past the forcing
// horizon, so a later pass reads it whole and commits it exact.
func TestSettleDeadlineCutScopeIsReReadNeverForced(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	e1 := setlAt(10 * time.Minute)
	r1 := setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e1)
	r1.instanceEnd(e1.Add(time.Second), "s1")
	f.pane("alpha", "s1", e1.Add(30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", discU(1)),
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
		discAsst("m-2", s2.Add(time.Minute), "end_turn", discU(2)),
		costfxHostEnd())
	now := e2.Add(costForceHorizon + time.Minute)
	key2 := discStep("inst-2", "st-2")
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
		t.Fatalf("precondition: the pass was not cut by its deadline: %+v", res)
	}
	discNoCommit(t, f.cost("alpha"), key2, "s2 was cut by the deadline; a cut scope is re-read, never forced")
	costClockFn, costOpenTranscriptFn = clock, open
	f.settle("alpha", now)
	discExact(t, "st-2 once read whole", discCommit(t, f.cost("alpha"), key2))
}
