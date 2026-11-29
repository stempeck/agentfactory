//go:build !integration

package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// ---------------------------------------------------------------------------------------------
// Shared helpers of the discovery and settle tests
// ---------------------------------------------------------------------------------------------

// discU is one request's usage. Its input count is the bit 1<<n, so a scope's input total spells
// out exactly which requests the settle put there, and a misattributed request is unambiguous.
func discU(n uint) costfxUsage {
	k := int64(n)
	return costfxU(int64(1)<<n, 7*k+3, 131*k+17, 17*k+5, 3*k+1)
}

// discTok is the hand recount of requests in the classes a cell carries.
func discTok(us ...costfxUsage) costfxTokens {
	var x costfxTokens
	for _, u := range us {
		x.In += u.In
		x.Out += u.Out
		x.CacheRead += u.CacheRead
		x.CacheCreation += u.CW5m + u.CW1h
		x.CacheCreation1h += u.CW1h
		x.Requests++
	}
	return x
}

func discPlus(xs ...costfxTokens) costfxTokens {
	var out costfxTokens
	for _, x := range xs {
		out.In += x.In
		out.Out += x.Out
		out.CacheRead += x.CacheRead
		out.CacheCreation += x.CacheCreation
		out.CacheCreation1h += x.CacheCreation1h
		out.Think += x.Think
		out.Requests += x.Requests
		out.Transcripts += x.Transcripts
		out.ActiveMS += x.ActiveMS
	}
	return out
}

// discCounted drops what the hand recount does not model (thinking is never measured by these
// fixtures; transcript count and active time are the turn model's, not the request recount's).
func discCounted(x costfxTokens) costfxTokens {
	x.Think, x.Transcripts, x.ActiveMS = 0, 0, 0
	return x
}

func discWant(t *testing.T, what string, got, want costfxTokens) {
	t.Helper()
	if discCounted(got) != discCounted(want) {
		t.Errorf("%s = %+v, want %+v (input bits: got %b, want %b)",
			what, discCounted(got), discCounted(want), got.In, want.In)
	}
}

func discKey(inst, scope, stepID string) costfxScopeKey {
	return costfxScopeKey{Instance: inst, Scope: scope, StepID: stepID}
}

func discStep(inst, stepID string) costfxScopeKey {
	return discKey(inst, telemetry.ScopeStep, stepID)
}

func discUnattributed(worktreeID, session string) costfxScopeKey {
	return costfxScopeKey{Scope: telemetry.ScopeUnattributed, WorktreeID: worktreeID, SessionID: session}
}

// discSummary names every commit in a cost stream, for failure messages.
func discSummary(recs []telemetry.StepEvent) string {
	var parts []string
	for _, ev := range recs {
		if ev.Event == telemetry.EventCostSettle {
			parts = append(parts, fmt.Sprintf("%+v reason=%q cells=%d", costfxKeyOf(ev), ev.CostReason, ev.Cells))
		}
	}
	if len(parts) == 0 {
		return "no cost_settle"
	}
	return strings.Join(parts, "; ")
}

// discCommit is the reference fold's view of one scope; it fails the test when the scope has no
// commit, and flags a commit whose declared cell count is not what the stream holds.
func discCommit(t *testing.T, recs []telemetry.StepEvent, key costfxScopeKey) costfxScope {
	t.Helper()
	s, ok := costfxFold(recs)[key]
	if !ok {
		t.Fatalf("no cost_settle for %+v; the cost stream holds %d records (%s)", key, len(recs), discSummary(recs))
	}
	if s.Found != s.Cells {
		t.Errorf("%+v: the winning commit declares %d cells, %d carry its settle_id", key, s.Cells, s.Found)
	}
	return s
}

func discExact(t *testing.T, what string, s costfxScope) {
	t.Helper()
	if s.Reason != "" {
		t.Errorf("%s committed with cost_reason %q, want exact (empty)", what, s.Reason)
	}
}

func discNoCommit(t *testing.T, recs []telemetry.StepEvent, key costfxScopeKey, why string) {
	t.Helper()
	if s, ok := costfxFold(recs)[key]; ok {
		t.Errorf("%+v committed (reason %q, total %+v), want no commit yet: %s", key, s.Reason, discCounted(s.Total), why)
	}
}

func discCommits(recs []telemetry.StepEvent, key costfxScopeKey) []telemetry.StepEvent {
	var out []telemetry.StepEvent
	for _, ev := range recs {
		if ev.Event == telemetry.EventCostSettle && costfxKeyOf(ev) == key {
			out = append(out, ev)
		}
	}
	return out
}

// discWinningCells are the cells the reference fold counts for key.
func discWinningCells(recs []telemetry.StepEvent, key costfxScopeKey) []telemetry.StepEvent {
	s, ok := costfxFold(recs)[key]
	if !ok {
		return nil
	}
	var out []telemetry.StepEvent
	for _, ev := range recs {
		if ev.Event == telemetry.EventCostCell && ev.SettleID == s.Commit.SettleID && costfxKeyOf(ev) == key {
			out = append(out, ev)
		}
	}
	return out
}

func discAsst(id string, ts time.Time, stop string, u costfxUsage) map[string]any {
	return costfxAsst(id, ts, costfxModel, stop, u)
}

// discNestedSub writes a sub-agent file of a nested (headless) session.
func (f *costfxFactory) discNestedSub(cwd, sid, agentID string, writtenAt time.Time, recs ...map[string]any) *costfxTx {
	f.t.Helper()
	return f.writeTx(costfxSubPath(f.projectDirOf(cwd), sid, agentID),
		costfxTxCtx{Session: sid, AgentID: agentID, Entrypoint: "sdk-cli", CWD: cwd}, writtenAt, recs...)
}

// ---------------------------------------------------------------------------------------------
// Check 3: discovery and attribution
// ---------------------------------------------------------------------------------------------

// TestOwnWorkBoundByCwd: a_b and a-b share one project directory, so only the first user record's
// entrypoint and cwd can tell their sessions apart (DD K4 "Own work").
func TestOwnWorkBoundByCwd(t *testing.T) {
	f := newCostfxFactory(t, "a_b", "a-b")
	if f.projectDir("a_b") != f.projectDir("a-b") {
		t.Fatalf("precondition: a_b and a-b must share a project directory, got %s and %s",
			f.projectDir("a_b"), f.projectDir("a-b"))
	}
	t0 := costfxT0

	ab := f.run("a_b", "inst-ab")
	ab.instanceStart(t0)
	ab.sessionStart(t0.Add(time.Second), "sA1")
	eAB := t0.Add(10 * time.Minute)
	ab.step(t0.Add(10*time.Second), eAB, "st-ab", 1, "sA1")

	// a-b's run starts after sX's request, so sX (an a-b session by cwd) is in no run of a-b.
	ad := f.run("a-b", "inst-ad")
	ad.instanceStart(t0.Add(4 * time.Minute))
	ad.sessionStart(t0.Add(4*time.Minute+time.Second), "sB1")
	eAD := t0.Add(15 * time.Minute)
	ad.step(t0.Add(5*time.Minute), eAD, "st-ad", 1, "sB1")

	uA1, uA2, uA3, uA4 := discU(1), discU(2), discU(3), discU(4)
	uB1, uB2, uB3 := discU(5), discU(6), discU(7)
	uX, uY := discU(8), discU(9)

	f.pane("a_b", "sA1", eAB.Add(30*time.Second),
		costfxPrompt(t0.Add(11*time.Second), "go"),
		discAsst("m-a1", t0.Add(time.Minute), "end_turn", uA1),
		discAsst("m-a2", t0.Add(8*time.Minute), "end_turn", uA2),
		discAsst("m-a3", eAB.Add(30*time.Second), "end_turn", uA3))
	f.pane("a_b", "sA2", t0.Add(7*time.Minute+time.Second),
		costfxPrompt(t0.Add(6*time.Minute+50*time.Second), "found, never recorded"),
		discAsst("m-a4", t0.Add(7*time.Minute), "end_turn", uA4),
		costfxHostEnd())
	f.pane("a-b", "sB1", eAD.Add(30*time.Second),
		costfxPrompt(t0.Add(4*time.Minute+2*time.Second), "go"),
		discAsst("m-b1", t0.Add(6*time.Minute+30*time.Second), "end_turn", uB1),
		discAsst("m-b2", t0.Add(9*time.Minute), "end_turn", uB2),
		discAsst("m-b3", eAD.Add(30*time.Second), "end_turn", uB3))
	f.pane("a-b", "sX", t0.Add(2*time.Minute+time.Second),
		costfxPrompt(t0.Add(110*time.Second), "a-b's own session, inside a_b's window"),
		discAsst("m-x", t0.Add(2*time.Minute), "end_turn", uX),
		costfxHostEnd())
	f.grader("a_b", "sY", t0.Add(6*time.Minute+time.Second),
		costfxPrompt(t0.Add(5*time.Minute+50*time.Second), "headless, no header, no launch evidence"),
		discAsst("m-y", t0.Add(6*time.Minute), "end_turn", uY),
		costfxHostEnd())

	now := eAD.Add(costGradingAllowance + time.Second)
	f.settle("a_b", now)
	f.settle("a-b", now)

	abStep := discCommit(t, f.cost("a_b"), discStep("inst-ab", "st-ab"))
	discExact(t, "a_b's step", abStep)
	discWant(t, "a_b's step (sA1 recorded + sA2 found; never sB1, sX or sY)", abStep.Total, discTok(uA1, uA2, uA4))

	adStep := discCommit(t, f.cost("a-b"), discStep("inst-ad", "st-ad"))
	discExact(t, "a-b's step", adStep)
	discWant(t, "a-b's step (sB1 only; never sA1, sA2 or sY)", adStep.Total, discTok(uB1, uB2))
}

// TestSettleStepAcrossRecycle: a step that crosses a handoff is settled from both sessions, not
// from the closing session alone (AC-KR-1 (ii)).
func TestSettleStepAcrossRecycle(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	r := f.run("alpha", "inst-1")
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), "s1")
	r.stepStart(t0.Add(10*time.Second), "st-1", 1, "s1")
	r.sessionStart(t0.Add(5*time.Minute), "s2")
	e := t0.Add(9 * time.Minute)
	r.stepEnd(e, "st-1", 1, "s2")

	uPre, u1b, u1c := discU(1), discU(2), discU(3)
	u2a, u2b, u2post := discU(4), discU(5), discU(6)
	// s1 has no request after E and no end record: it is complete only because s2 followed it.
	f.pane("alpha", "s1", t0.Add(4*time.Minute+time.Second),
		costfxPrompt(t0.Add(2*time.Second), "go"),
		discAsst("m-1a", t0.Add(5*time.Second), "end_turn", uPre),
		discAsst("m-1b", t0.Add(time.Minute), "end_turn", u1b),
		discAsst("m-1c", t0.Add(4*time.Minute), "end_turn", u1c))
	f.pane("alpha", "s2", e.Add(20*time.Second),
		costfxPrompt(t0.Add(5*time.Minute+2*time.Second), "resume"),
		discAsst("m-2a", t0.Add(6*time.Minute), "end_turn", u2a),
		discAsst("m-2b", t0.Add(8*time.Minute), "end_turn", u2b),
		discAsst("m-2c", e.Add(20*time.Second), "end_turn", u2post))

	f.settle("alpha", e.Add(costGradingAllowance+time.Second))

	recs := f.cost("alpha")
	key := discStep("inst-1", "st-1")
	s := discCommit(t, recs, key)
	discExact(t, "the recycled step", s)
	discWant(t, "the recycled step (both sessions' in-window requests)", s.Total, discTok(u1b, u1c, u2a, u2b))
	sessions := map[string]bool{}
	for _, c := range discWinningCells(recs, key) {
		sessions[c.SessionID] = true
	}
	if !sessions["s1"] || !sessions["s2"] {
		t.Errorf("the step's cells name sessions %v, want both s1 and s2", sessions)
	}
}

// TestSettleNestedByLaunchEvidence: headless sessions are the agent's only while one of its Bash
// calls is alive at their first record; foreground calls live to their result, background calls
// to the earlier of the two completion shapes (DD K4 "Nested sessions", RL-62). The agent's
// worktree has no meta file and no record carries transcript_dir (RL-50's layout fallback).
func TestSettleNestedByLaunchEvidence(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	f.inWorktree("wt-x", "alpha")
	t0 := costfxT0
	r := f.run("alpha", "inst-1")
	r.TranscriptDir = ""
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), "s1")
	e := t0.Add(20 * time.Minute)
	r.step(t0.Add(10*time.Second), e, "st-1", 1, "s1")
	for _, ev := range f.steps("alpha") {
		if ev.TranscriptDir != "" || ev.WorktreeID != "wt-x" {
			t.Fatalf("precondition: %s carries transcript_dir %q, worktree %q", ev.Event, ev.TranscriptDir, ev.WorktreeID)
		}
	}

	at := func(d time.Duration) time.Time { return t0.Add(d) }
	uFg, uBg1, uBg2, uOwn, uPost := discU(1), discU(2), discU(3), discU(4), discU(5)
	f.pane("alpha", "s1", e.Add(30*time.Second),
		costfxPrompt(at(11*time.Second), "go"),
		costfxBash("m-fg", at(time.Minute), uFg, "tu-fg", `claude -p "summarise the diff"`, false),
		costfxBashResult(at(3*time.Minute), "m-fg", "tu-fg", ""),
		costfxBash("m-bg1", at(4*time.Minute), uBg1, "tu-bg1", "./run.sh", true),
		costfxBashResult(at(4*time.Minute+time.Second), "m-bg1", "tu-bg1", "bgt1"),
		costfxBgDoneQueue(at(6*time.Minute), "tu-bg1", "bgt1"),
		costfxBash("m-bg2", at(8*time.Minute), uBg2, "tu-bg2", "./other.sh", true),
		costfxBashResult(at(8*time.Minute+time.Second), "m-bg2", "tu-bg2", "bgt2"),
		costfxBgDoneNotification(at(10*time.Minute), "tu-bg2", "bgt2"),
		discAsst("m-own", at(12*time.Minute), "end_turn", uOwn),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost))

	dir := f.agentDir("alpha")
	wt := f.worktreePath("wt-x")
	pkg := filepath.Join(dir, "pkg")
	uN1, uN1sub, uN1post := discU(10), discU(11), discU(12)
	uN2, uN3, uN4, uN5, uN6 := discU(13), discU(14), discU(15), discU(16), discU(17)

	// N1: first record inside the foreground claude call; its own sub-agent; a request after the
	// step closed, which belongs to the scope owning its instant.
	f.nested(pkg, "n1", e.Add(40*time.Second),
		costfxPrompt(at(2*time.Minute), "nested work"),
		discAsst("m-n1", at(2*time.Minute+10*time.Second), "end_turn", uN1),
		discAsst("m-n1post", e.Add(40*time.Second), "end_turn", uN1post))
	f.discNestedSub(pkg, "n1", "n1s", at(2*time.Minute+31*time.Second),
		costfxPrompt(at(2*time.Minute+20*time.Second), "nested sub task"),
		discAsst("m-n1s", at(2*time.Minute+30*time.Second), "end_turn", uN1sub))
	// N2: after bg1's immediate result, before its queue-operation finish.
	f.nested(wt, "n2", at(5*time.Minute+11*time.Second),
		costfxPrompt(at(5*time.Minute), "nested"),
		discAsst("m-n2", at(5*time.Minute+10*time.Second), "end_turn", uN2), costfxHostEnd())
	// N3: bg1 has finished (queue-operation shape) and bg2 is not yet emitted.
	f.nested(dir, "n3", at(7*time.Minute+11*time.Second),
		costfxPrompt(at(7*time.Minute), "nested"),
		discAsst("m-n3", at(7*time.Minute+10*time.Second), "end_turn", uN3), costfxHostEnd())
	// N4: the foreground call has returned and bg1 is not yet emitted.
	f.nested(pkg, "n4", at(3*time.Minute+41*time.Second),
		costfxPrompt(at(3*time.Minute+30*time.Second), "nested"),
		discAsst("m-n4", at(3*time.Minute+40*time.Second), "end_turn", uN4), costfxHostEnd())
	// N5: bg2 is running (it finishes by task_notification at 10m).
	f.nested(wt, "n5", at(9*time.Minute+11*time.Second),
		costfxPrompt(at(9*time.Minute), "nested"),
		discAsst("m-n5", at(9*time.Minute+10*time.Second), "end_turn", uN5), costfxHostEnd())
	// N6: after bg2's task_notification; no call open.
	f.nested(dir, "n6", at(11*time.Minute+11*time.Second),
		costfxPrompt(at(11*time.Minute), "nested"),
		discAsst("m-n6", at(11*time.Minute+10*time.Second), "end_turn", uN6), costfxHostEnd())

	f.settle("alpha", e.Add(costGradingAllowance+time.Minute))

	s := discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"))
	discExact(t, "the step", s)
	discWant(t, "part own", s.ByPart[telemetry.PartOwn], discTok(uFg, uBg1, uBg2, uOwn))
	discWant(t, "part nested (N1 + its sub-agent, N2, N5; never N3, N4, N6 or N1's post-close request)",
		s.ByPart[telemetry.PartNested], discTok(uN1, uN1sub, uN2, uN5))
	discWant(t, "the step total", s.Total, discTok(uFg, uBg1, uBg2, uOwn, uN1, uN1sub, uN2, uN5))
}

// discTieRun is one agent of the tie fixture: a run with one step and a pane whose launch call is
// built by call, plus an own request and a post-close request.
func discTieRun(f *costfxFactory, agent, inst, sid string, e time.Time, call []map[string]any, own, post costfxUsage) {
	t0 := costfxT0
	r := f.run(agent, inst)
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), sid)
	r.step(t0.Add(10*time.Second), e, "st-"+agent, 1, sid)
	recs := []map[string]any{costfxPrompt(t0.Add(11*time.Second), "go")}
	recs = append(recs, call...)
	recs = append(recs,
		discAsst("m-own-"+agent, t0.Add(9*time.Minute+30*time.Second), "end_turn", own),
		discAsst("m-post-"+agent, e.Add(30*time.Second), "end_turn", post))
	f.pane(agent, sid, e.Add(30*time.Second), recs...)
}

// TestNestedTieIsUnattributed: equal highest rank across two agents gives the session to neither,
// in the stream of the first agent by byte order (DD K4 tie rule, RL-63); a higher rank beats a
// more recent call (D-14).
func TestNestedTieIsUnattributed(t *testing.T) {
	t0 := costfxT0
	e := t0.Add(20 * time.Minute)
	now := e.Add(costGradingAllowance + time.Minute)
	uB1, uB2, uB3 := discU(1), discU(2), discU(3)
	uA1, uA2, uA3 := discU(4), discU(5), discU(6)
	uN := discU(7)

	t.Run("equal rank goes to neither", func(t *testing.T) {
		f := newCostfxFactory(t, "Beta", "alpha")
		f.inWorktree("wt-t", "Beta", "alpha")
		discTieRun(f, "Beta", "inst-b", "sb", e, []map[string]any{
			costfxBash("m-b-bg", t0.Add(time.Minute), uB1, "tu-b", "./build.sh", true),
			costfxBashResult(t0.Add(time.Minute+time.Second), "m-b-bg", "tu-b", "bgB"),
			costfxBgDoneQueue(t0.Add(7*time.Minute), "tu-b", "bgB"),
		}, uB2, uB3)
		discTieRun(f, "alpha", "inst-a", "sa", e, []map[string]any{
			costfxBash("m-a-bg", t0.Add(2*time.Minute), uA1, "tu-a", "./test.sh", true),
			costfxBashResult(t0.Add(2*time.Minute+time.Second), "m-a-bg", "tu-a", "bgA"),
			costfxBgDoneNotification(t0.Add(7*time.Minute+30*time.Second), "tu-a", "bgA"),
		}, uA2, uA3)
		f.nested(f.worktreePath("wt-t"), "nt1", t0.Add(5*time.Minute+11*time.Second),
			costfxPrompt(t0.Add(5*time.Minute), "nested"),
			discAsst("m-nt", t0.Add(5*time.Minute+10*time.Second), "end_turn", uN), costfxHostEnd())

		f.settle("Beta", now)
		f.settle("alpha", now)

		beta, alpha := f.cost("Beta"), f.cost("alpha")
		bs := discCommit(t, beta, discStep("inst-b", "st-Beta"))
		discWant(t, "Beta's step (N excluded)", bs.Total, discTok(uB1, uB2))
		as := discCommit(t, alpha, discStep("inst-a", "st-alpha"))
		discWant(t, "alpha's step (N excluded)", as.Total, discTok(uA1, uA2))

		un := discCommit(t, beta, discUnattributed("wt-t", "nt1"))
		discWant(t, "the unattributed line in Beta's stream (B=0x42 sorts before a=0x61)", un.Total, discTok(uN))
		for _, ev := range alpha {
			if ev.Scope == telemetry.ScopeUnattributed {
				t.Errorf("alpha's stream holds an unattributed %s; it belongs only in Beta's", ev.Event)
			}
		}
	})

	t.Run("rank beats recency", func(t *testing.T) {
		f := newCostfxFactory(t, "Beta", "alpha")
		f.inWorktree("wt-t", "Beta", "alpha")
		discTieRun(f, "alpha", "inst-a", "sa", e, []map[string]any{
			costfxBash("m-a-fg", t0.Add(3*time.Minute), uA1, "tu-a", "claude -p review", false),
			costfxBashResult(t0.Add(6*time.Minute), "m-a-fg", "tu-a", ""),
		}, uA2, uA3)
		discTieRun(f, "Beta", "inst-b", "sb", e, []map[string]any{
			costfxBash("m-b-bg", t0.Add(4*time.Minute), uB1, "tu-b", "./build.sh", true),
			costfxBashResult(t0.Add(4*time.Minute+time.Second), "m-b-bg", "tu-b", "bgB"),
			costfxBgDoneQueue(t0.Add(7*time.Minute), "tu-b", "bgB"),
		}, uB2, uB3)
		f.nested(f.worktreePath("wt-t"), "nt1", t0.Add(5*time.Minute+11*time.Second),
			costfxPrompt(t0.Add(5*time.Minute), "nested"),
			discAsst("m-nt", t0.Add(5*time.Minute+10*time.Second), "end_turn", uN), costfxHostEnd())

		f.settle("Beta", now)
		f.settle("alpha", now)

		beta, alpha := f.cost("Beta"), f.cost("alpha")
		as := discCommit(t, alpha, discStep("inst-a", "st-alpha"))
		discWant(t, "alpha's nested part (rank 1 wins)", as.ByPart[telemetry.PartNested], discTok(uN))
		discWant(t, "alpha's step", as.Total, discTok(uA1, uA2, uN))
		bs := discCommit(t, beta, discStep("inst-b", "st-Beta"))
		discWant(t, "Beta's step (the more recent rank-2 call loses)", bs.Total, discTok(uB1, uB2))
		for _, ev := range beta {
			if ev.Scope == telemetry.ScopeUnattributed {
				t.Errorf("Beta's stream holds an unattributed %s; rank 1 decided the session", ev.Event)
			}
		}
	})
}

// TestHeadlessWithoutRunNotCounted: launch evidence counts only while the agent has a run in
// progress, and before_first_step starts at instance_start, not at the session's start (C-5).
func TestHeadlessWithoutRunNotCounted(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	dir := f.agentDir("alpha")

	iStart, sStart, e, runEnd := at(5*time.Minute), at(6*time.Minute), at(15*time.Minute), at(16*time.Minute)
	r := f.run("alpha", "inst-1")
	r.instanceStart(iStart)
	r.sessionStart(iStart.Add(time.Second), "s1")
	r.step(sStart, e, "st-1", 1, "s1")

	uS0, uS0fg := discU(1), discU(2)
	uH1 := discU(3)
	uBfs, uIn1, uFg, uIn2, uPost, uLate := discU(4), discU(5), discU(6), discU(7), discU(8), discU(9)
	uH2, uH3 := discU(10), discU(11)
	uS2fg, uH4 := discU(12), discU(13)

	// Before the run: an own session with a claude launch, and the headless session it started,
	// whose request falls inside before_first_step.
	f.pane("alpha", "s0", at(3*time.Minute),
		costfxPrompt(t0, "before the run"),
		discAsst("m-s0", at(30*time.Second), "end_turn", uS0),
		costfxBash("m-s0fg", at(time.Minute), uS0fg, "tu-s0", "claude -p early", false),
		costfxBashResult(at(3*time.Minute), "m-s0fg", "tu-s0", ""),
		costfxHostEnd())
	f.nested(filepath.Join(dir, "h1"), "h1", iStart.Add(41*time.Second),
		costfxPrompt(at(2*time.Minute), "launched before the run"),
		discAsst("m-h1", iStart.Add(40*time.Second), "end_turn", uH1), costfxHostEnd())

	f.pane("alpha", "s1", runEnd.Add(30*time.Second),
		costfxPrompt(iStart.Add(2*time.Second), "go"),
		discAsst("m-bfs", iStart.Add(30*time.Second), "end_turn", uBfs),
		discAsst("m-in1", at(7*time.Minute), "end_turn", uIn1),
		costfxBash("m-fg", at(8*time.Minute), uFg, "tu-fg", "claude -p check", false),
		costfxBashResult(at(10*time.Minute), "m-fg", "tu-fg", ""),
		discAsst("m-in2", at(13*time.Minute), "end_turn", uIn2),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost),
		discAsst("m-late", runEnd.Add(30*time.Second), "end_turn", uLate))
	// Control: inside the run and inside the claude call, so it is the agent's nested session.
	f.nested(filepath.Join(dir, "h3"), "h3", at(9*time.Minute+11*time.Second),
		costfxPrompt(at(9*time.Minute), "launched in the run"),
		discAsst("m-h3", at(9*time.Minute+10*time.Second), "end_turn", uH3), costfxHostEnd())
	// Inside the run, but no call is open at its first record.
	f.nested(filepath.Join(dir, "h2"), "h2", at(12*time.Minute+11*time.Second),
		costfxPrompt(at(12*time.Minute), "no evidence"),
		discAsst("m-h2", at(12*time.Minute+10*time.Second), "end_turn", uH2), costfxHostEnd())

	// After the run ended (a reset): an own session with a claude launch and its headless session.
	f.pane("alpha", "s2", at(19*time.Minute),
		costfxPrompt(at(17*time.Minute), "after the run"),
		costfxBash("m-s2fg", at(17*time.Minute+10*time.Second), uS2fg, "tu-s2", "claude -p late", false),
		costfxBashResult(at(19*time.Minute), "m-s2fg", "tu-s2", ""),
		costfxHostEnd())
	f.nested(filepath.Join(dir, "h4"), "h4", at(18*time.Minute+11*time.Second),
		costfxPrompt(at(18*time.Minute), "launched after the run"),
		discAsst("m-h4", at(18*time.Minute+10*time.Second), "end_turn", uH4), costfxHostEnd())

	f.seedCost(r.boundary(runEnd, "down", telemetry.ScopeAfterLastStep, ""))

	f.settle("alpha", at(19*time.Minute).Add(costGradingAllowance+time.Second))

	recs := f.cost("alpha")
	bfs := discCommit(t, recs, discKey("inst-1", telemetry.ScopeBeforeFirstStep, ""))
	discExact(t, "before_first_step", bfs)
	discWant(t, "before_first_step (from instance_start; never s0's request or H1)", bfs.Total, discTok(uBfs))
	s := discCommit(t, recs, discStep("inst-1", "st-1"))
	discExact(t, "the step", s)
	discWant(t, "the step's nested part (H3 only; never H2)", s.ByPart[telemetry.PartNested], discTok(uH3))
	discWant(t, "the step total", s.Total, discTok(uIn1, uFg, uIn2, uH3))
	als := discCommit(t, recs, discKey("inst-1", telemetry.ScopeAfterLastStep, ""))
	discExact(t, "after_last_step", als)
	discWant(t, "after_last_step (ends at the reset; never s1's late request, s2 or H4)", als.Total, discTok(uPost))
}

// discEvalInput is the text of the EVAL_INPUT="..." assignment in a hook copy.
func discEvalInput(t *testing.T, path string) string {
	t.Helper()
	src := readGateFile(t, path)
	const open = `EVAL_INPUT="`
	i := strings.Index(src, open)
	if i < 0 {
		t.Fatalf("%s: no %s assignment", gateLabel(path), open)
	}
	body := src[i+len(open):]
	j := strings.IndexByte(body, '"')
	if j < 0 {
		t.Fatalf("%s: EVAL_INPUT assignment is not closed", gateLabel(path))
	}
	return body[:j]
}

// TestGraderHeaderMatchesHooks pins the parser's grader headers to the line each hook builds its
// grader input with (RL-51), as prefix tests, and checks the parser files graders by them.
func TestGraderHeaderMatchesHooks(t *testing.T) {
	t.Run("constants are the hooks' header lines", func(t *testing.T) {
		if cost.FidelityGraderHeader == "" || cost.QualityGraderHeader == "" {
			t.Fatalf("grader header constants are empty: fidelity %q, quality %q",
				cost.FidelityGraderHeader, cost.QualityGraderHeader)
		}
		repo := findRepoRoot(t)
		for _, path := range fidelityGateFiles(repo) {
			in := discEvalInput(t, path)
			if !strings.HasPrefix(in, cost.FidelityGraderHeader) {
				t.Errorf("%s: EVAL_INPUT does not start with cost.FidelityGraderHeader %q; it starts %q",
					gateLabel(path), cost.FidelityGraderHeader, in[:min(len(in), 60)])
			}
			// The fidelity input carries the quality header further down, so a quality test that
			// is not anchored at the start would claim every fidelity grader.
			if strings.HasPrefix(in, cost.QualityGraderHeader) {
				t.Errorf("%s: the fidelity input starts with the quality header %q", gateLabel(path), cost.QualityGraderHeader)
			}
		}
		for _, path := range qualityGateFiles(repo) {
			in := discEvalInput(t, path)
			if !strings.HasPrefix(in, cost.QualityGraderHeader) {
				t.Errorf("%s: EVAL_INPUT does not start with cost.QualityGraderHeader %q; it starts %q",
					gateLabel(path), cost.QualityGraderHeader, in[:min(len(in), 60)])
			}
			if strings.HasPrefix(in, cost.FidelityGraderHeader) {
				t.Errorf("%s: the quality input starts with the fidelity header %q", gateLabel(path), cost.FidelityGraderHeader)
			}
		}
	})

	t.Run("graders are filed by header", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		t0 := costfxT0
		at := func(d time.Duration) time.Time { return t0.Add(d) }
		r := f.run("alpha", "inst-1")
		r.instanceStart(t0)
		r.sessionStart(t0.Add(time.Second), "s1")
		e1, e2 := at(5*time.Minute), at(12*time.Minute)
		r.step(at(10*time.Second), e1, "st-1", 1, "s1")
		r.step(at(6*time.Minute), e2, "st-2", 2, "s1")

		u1, uGap, u2, uPost := discU(1), discU(2), discU(3), discU(4)
		uFid, uQual := discU(5), discU(6)
		f.pane("alpha", "s1", e2.Add(30*time.Second),
			costfxPrompt(at(11*time.Second), "go"),
			discAsst("m-1", at(2*time.Minute), "end_turn", u1),
			discAsst("m-gap", at(5*time.Minute+30*time.Second), "end_turn", uGap),
			discAsst("m-2", at(7*time.Minute), "end_turn", u2),
			discAsst("m-post", e2.Add(30*time.Second), "end_turn", uPost))
		// A fidelity grader naming st-1 whose instant lies in st-2's window, and a quality grader
		// in st-2's window.
		f.fidelityGrader("alpha", "g-fid", r.Formula, "st-1", at(8*time.Minute), uFid)
		f.qualityGrader("alpha", "g-qual", at(9*time.Minute), uQual)

		f.settle("alpha", e2.Add(costGradingAllowance+time.Second))

		recs := f.cost("alpha")
		s1 := discCommit(t, recs, discStep("inst-1", "st-1"))
		discWant(t, "st-1 grading (the fidelity grader by its Step ID)", s1.ByPart[telemetry.PartGrading], discTok(uFid))
		discWant(t, "st-1 total", s1.Total, discTok(u1, uFid))
		s2 := discCommit(t, recs, discStep("inst-1", "st-2"))
		discWant(t, "st-2 grading (the quality grader by instant only)", s2.ByPart[telemetry.PartGrading], discTok(uQual))
		discWant(t, "st-2 total", s2.Total, discTok(u2, uQual))
	})
}

// TestSettleRejectsUnsafeTranscriptPath: only regular, non-symlink files with a valid session-id
// base name under the resolved directory are read, and a FIFO cannot stall the pass (RL-55).
func TestSettleRejectsUnsafeTranscriptPath(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	r := f.run("alpha", "inst-1")
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), "s1")
	e := at(10 * time.Minute)
	r.step(at(10*time.Second), e, "st-1", 1, "s1")

	proj := f.projectDir("alpha")
	outside := costfxRealTempDir(t)
	cliCtx := func(sid, agentID string) costfxTxCtx {
		return costfxTxCtx{Session: sid, AgentID: agentID, Entrypoint: "cli", CWD: f.agentDir("alpha")}
	}
	one := func(id string, ts time.Time, u costfxUsage) []map[string]any {
		return []map[string]any{costfxPrompt(ts.Add(-time.Second), "work"), discAsst(id, ts, "end_turn", u)}
	}

	uOwn, uPost, uOK, uS3 := discU(1), discU(2), discU(3), discU(4)
	uSym, uBad, uSubSym, uSubDir, uMeta := discU(5), discU(6), discU(7), discU(8), discU(9)

	// Controls: the recorded pane, a regular sub-agent of it, and a found regular pane.
	f.pane("alpha", "s1", e.Add(30*time.Second),
		costfxPrompt(at(11*time.Second), "go"),
		discAsst("m-own", at(time.Minute), "end_turn", uOwn),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost))
	f.sub("alpha", "s1", "ok", at(2*time.Minute), one("m-ok", at(2*time.Minute), uOK)...)
	f.writeTx(filepath.Join(proj, "s3.jsonl"), cliCtx("s3", ""), at(3*time.Minute+time.Second),
		append(one("m-s3", at(3*time.Minute), uS3), costfxHostEnd())...)

	// (a) a session file that is a symlink to a real transcript elsewhere.
	symTarget := f.writeTx(filepath.Join(outside, "sa.jsonl"), cliCtx("sa", ""), at(4*time.Minute+time.Second),
		append(one("m-sym", at(4*time.Minute), uSym), costfxHostEnd())...)
	discSymlink(t, symTarget.Path, filepath.Join(proj, "sa.jsonl"))
	// (b) a FIFO named like a session file.
	fifo := filepath.Join(proj, "sf.jsonl")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	// (c) a regular file whose base name is not a valid session id.
	f.writeTx(filepath.Join(proj, "bad.id.jsonl"), cliCtx("bad.id", ""), at(5*time.Minute+time.Second),
		append(one("m-bad", at(5*time.Minute), uBad), costfxHostEnd())...)
	// (d) a sub-agent file that is a symlink.
	subTarget := f.writeTx(filepath.Join(outside, "agent-x.jsonl"), cliCtx("s1", "x"), at(6*time.Minute),
		one("m-subsym", at(6*time.Minute), uSubSym)...)
	discSymlink(t, subTarget.Path, costfxSubPath(proj, "s1", "x"))
	// (e) a session's subagents directory that is a symlink to a directory outside.
	outSubs := filepath.Join(outside, "subs")
	f.writeTx(filepath.Join(outSubs, "agent-y.jsonl"), cliCtx("s3", "y"), at(7*time.Minute),
		one("m-subdir", at(7*time.Minute), uSubDir)...)
	if err := os.MkdirAll(filepath.Join(proj, "s3"), 0o755); err != nil {
		t.Fatal(err)
	}
	discSymlink(t, outSubs, filepath.Join(proj, "s3", "subagents"))
	// (f) a usage-bearing sidecar beside a real sub-agent file.
	f.writeTx(filepath.Join(proj, "s1", "subagents", "agent-z.meta.json"), cliCtx("s1", "z"), at(8*time.Minute),
		one("m-meta", at(8*time.Minute), uMeta)...)

	// Past the force horizon so the figure is committed whatever the pass concludes about the
	// files it skipped; what is asserted is which requests it read.
	now := e.Add(costForceHorizon + time.Minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCostSettle(t, f.Root, "alpha", now)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the settle did not return within 10s: it opened the FIFO")
	}

	s := discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"))
	discWant(t, "the step (regular files only: s1, its sub-agent ok, s3)", s.Total, discTok(uOwn, uOK, uS3))
}

func discSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

// TestSettleOverCapFileBlocksOnlyRunsItCanBelongTo: on the capped path a transcript too large to
// read blocks a run only when the first user record of its prefix can place it in that run. A
// sibling agent's pane, listed only because its project directory extends the run's slug prefix,
// does not hold the run pending; a headless session inside the run's worktree still does.
func TestSettleOverCapFileBlocksOnlyRunsItCanBelongTo(t *testing.T) {
	t0 := costfxT0
	e := t0.Add(20 * time.Minute)
	now := e.Add(costGradingAllowance + time.Minute)
	uFg, uOwn, uPost, uN, uBig := discU(1), discU(2), discU(3), discU(4), discU(5)
	key := discStep("inst-a", "st-a")

	build := func(t *testing.T, wtID string) *costfxFactory {
		f := newCostfxFactory(t, "a", "a-b")
		if wtID != "" {
			f.inWorktree(wtID, "a", "a-b")
		}
		r := f.run("a", "inst-a")
		r.instanceStart(t0)
		r.sessionStart(t0.Add(time.Second), "sa")
		r.step(t0.Add(10*time.Second), e, "st-a", 1, "sa")
		f.pane("a", "sa", e.Add(30*time.Second),
			costfxPrompt(t0.Add(11*time.Second), "go"),
			costfxBash("m-fg", t0.Add(time.Minute), uFg, "tu-fg", `claude -p "review"`, false),
			costfxBashResult(t0.Add(4*time.Minute), "m-fg", "tu-fg", ""),
			discAsst("m-own", t0.Add(9*time.Minute), "end_turn", uOwn),
			discAsst("m-post", e.Add(30*time.Second), "end_turn", uPost))
		f.nested(filepath.Join(f.agentDir("a"), "pkg"), "na", t0.Add(2*time.Minute+11*time.Second),
			costfxPrompt(t0.Add(2*time.Minute), "nested"),
			discAsst("m-na", t0.Add(2*time.Minute+10*time.Second), "end_turn", uN), costfxHostEnd())
		return f
	}
	bigRecs := func() []map[string]any {
		return []map[string]any{
			costfxPrompt(t0.Add(3*time.Minute), "work"),
			costfxPrompt(t0.Add(3*time.Minute+time.Second), strings.Repeat("padding ", 4096)),
			discAsst("m-big", t0.Add(4*time.Minute), "end_turn", uBig),
		}
	}
	settleCapped := func(t *testing.T, f *costfxFactory, big string) costSettleResult {
		t.Helper()
		info, err := os.Stat(big)
		if err != nil {
			t.Fatal(err)
		}
		capBytes := info.Size() - 1
		for _, p := range []string{filepath.Join(f.projectDir("a"), "sa.jsonl"),
			filepath.Join(f.projectDirOf(filepath.Join(f.agentDir("a"), "pkg")), "na.jsonl")} {
			if st, err := os.Stat(p); err != nil || st.Size() > capBytes {
				t.Fatalf("precondition: %s is over the cap %d (%v); only %s may be", p, capBytes, err, big)
			}
		}
		res := settleAgentCostCapped(context.Background(), f.Root, "a", now, costfxSettleBudget, capBytes)
		if res.SkippedOverCap == 0 {
			t.Fatalf("precondition: SkippedOverCap = 0, want %s skipped by the cap", big)
		}
		return res
	}
	exact := func(t *testing.T, f *costfxFactory) {
		t.Helper()
		s := discCommit(t, f.cost("a"), key)
		discExact(t, "a's step", s)
		discWant(t, "a's step (its pane and its nested session)", s.Total, discTok(uFg, uOwn, uN))
	}

	t.Run("a sibling agent's pane at the factory root", func(t *testing.T) {
		f := build(t, "")
		big := f.pane("a-b", "sab", t0.Add(5*time.Minute), bigRecs()...)
		settleCapped(t, f, big.Path)
		exact(t, f)
	})
	t.Run("a sibling agent's pane in the same worktree", func(t *testing.T) {
		f := build(t, "wt-s")
		big := f.pane("a-b", "sab", t0.Add(5*time.Minute), bigRecs()...)
		settleCapped(t, f, big.Path)
		exact(t, f)
	})
	t.Run("a headless session inside the worktree still blocks", func(t *testing.T) {
		f := build(t, "wt-s")
		big := f.nested(f.worktreePath("wt-s"), "nbig", t0.Add(5*time.Minute), bigRecs()...)
		settleCapped(t, f, big.Path)
		discNoCommit(t, f.cost("a"), key, "the unread headless session may be a's nested session")
	})
}

// TestSettleRefusesSymlinkedTranscriptDir: a recorded transcript_dir that is a symlink is never
// listed, even though its name and parent pass the string checks; the run is transcript_not_found.
func TestSettleRefusesSymlinkedTranscriptDir(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	e := t0.Add(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", t0.Add(10*time.Second), e)
	elsewhere := filepath.Join(costfxRealTempDir(t), "elsewhere")
	f.writeTx(filepath.Join(elsewhere, "s1.jsonl"),
		costfxTxCtx{Session: "s1", Entrypoint: "cli", CWD: f.agentDir("alpha")}, e.Add(30*time.Second),
		costfxPrompt(t0.Add(11*time.Second), "go"),
		discAsst("m-own", t0.Add(time.Minute), "end_turn", discU(1)),
		discAsst("m-post", e.Add(30*time.Second), "end_turn", discU(2)),
		costfxHostEnd())
	discSymlink(t, elsewhere, f.projectDir("alpha"))

	res := f.settle("alpha", e.Add(costForceHorizon+time.Minute))

	discNoCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"), "the recorded directory is a symlink")
	if res.Pending == 0 {
		t.Errorf("Pending = 0, want the step left pending as transcript_not_found")
	}
}

// A recorded directory that is simply gone is not a symlink to refuse: the host has expired the
// session, and DD:270 commits that as transcript_expired rather than leaving it pending.
func TestSettleRecordedDirGoneIsExpired(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	e := t0.Add(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", t0.Add(10*time.Second), e)
	if err := os.RemoveAll(f.projectDir("alpha")); err != nil {
		t.Fatal(err)
	}

	f.settle("alpha", e.Add(costForceHorizon+time.Minute))

	s := discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"))
	if s.Reason != telemetry.CostReasonTranscriptExpired {
		t.Errorf("reason = %q, want %q for a recorded directory that no longer exists", s.Reason, telemetry.CostReasonTranscriptExpired)
	}
}
