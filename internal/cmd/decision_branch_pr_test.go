//go:build !integration

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
)

// dbpFix is a factory with a real origin and a gh listing the test sets per round. sealed makes
// every gh read fail the test, for the reads that must stay off the network.
type dbpFix struct {
	*dlFix
	repo   *dp2Repo
	prs    []openPR
	prsErr error
	sealed bool
	states map[int]string
	ended  decision.Run
}

func dbpSetup(t *testing.T, branches ...string) *dbpFix {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	x := &dbpFix{dlFix: f, repo: dp2NewRepo(t, f), states: map[int]string{}}
	for _, b := range branches {
		x.repo.branch(b, nil)
	}
	dp2StubOpenPRs(t, func(repo string, limit int) ([]openPR, error) {
		if x.sealed {
			return nil, dp2Unexpected(t, "ghOpenPRs", repo, limit)
		}
		return x.prs, x.prsErr
	})
	disStates(t, func(num int) (string, error) {
		if x.sealed {
			return "", dp2Unexpected(t, "ghItemState", num)
		}
		if s, ok := x.states[num]; ok {
			return s, nil
		}
		return "OPEN", nil
	})
	return x
}

// answeredRaise seeds an answered decision shaped as af decision raise records one (kind mail, no
// source key) by alice, whose run has ended.
func (x *dbpFix) answeredRaise(title, branch string, pr int) string {
	x.t.Helper()
	if x.ended.Instance == "" {
		x.ended = x.formulaRun("alice", "fable-implement", "")
		x.close(x.ended.Instance, config.CloseReasonFormulaComplete)
	}
	id := disRaise(x.dlFix, decision.KindMail, title, "alice", x.ended, branch, pr)
	x.answer(id, "a")
	return id
}

// round is one supervisor round, run as the operator: intake, then sweep of that intake's own cursor.
func (x *dbpFix) round() dp2IntakeDoc {
	x.t.Helper()
	raw, doc := dp2Intake(x.t, x.dlFix)
	if out, err := dswSweep(x.t, dp2CursorRaw(x.t, raw)); err != nil {
		x.t.Fatalf("af decision sweep of the round's own cursor: %v\n%s", err, out)
	}
	return doc
}

func (x *dbpFix) located(id string) []decision.LocatedEvent {
	x.t.Helper()
	var out []decision.LocatedEvent
	for _, ev := range dvEvents(x.t, x.store, id, string(decision.EventLocated)) {
		var p decision.LocatedEvent
		if err := json.Unmarshal([]byte(ev.Description), &p); err != nil {
			x.t.Fatalf("located event %s of %s does not decode: %v\n%s", ev.ID, id, err, ev.Description)
		}
		out = append(out, p)
	}
	return out
}

func dbpText(evs []decision.LocatedEvent) string {
	b, _ := json.Marshal(evs)
	return string(b)
}

func (x *dbpFix) wantLocated(id string, pr int, branch string) {
	x.t.Helper()
	got := x.located(id)
	if len(got) != 1 || got[0].PR == nil || got[0].PR.Num != pr || got[0].Branch != branch {
		x.t.Errorf("decision %s: located events = %s, want exactly one recording pull request #%d on %s (DD:260 rule 4: the sweep records the branch's one open pull request)",
			id, dbpText(got), pr, branch)
	}
}

func (x *dbpFix) wantNotLocated(id, why string) {
	x.t.Helper()
	if got := x.located(id); len(got) != 0 {
		x.t.Errorf("decision %s: located events = %s, want none: %s", id, dbpText(got), why)
	}
}

func dbpToDeliver(doc dp2IntakeDoc, id string) (dp2ToDeliver, bool) {
	for _, e := range doc.Agents.ToDeliver {
		if e.ID == id {
			return e, true
		}
	}
	return dp2ToDeliver{}, false
}

// wantRule5Next reads one more round and requires id still at rule 5.
func (x *dbpFix) wantRule5Next(id string) {
	x.t.Helper()
	_, doc := dp2Intake(x.t, x.dlFix)
	want := dp2ToDeliver{ID: id, Rule: "5", Method: decision.MethodMail}
	if got, ok := dbpToDeliver(doc, id); !ok || got != want {
		x.t.Errorf("next round: to_deliver %s = %+v (listed %v), want %+v", id, got, ok, want)
	}
}

func dbpForks(n int) []openPR {
	prs := make([]openPR, 0, n)
	for i := 1; i <= n; i++ {
		prs = append(prs, openPR{Number: 2000 + i, HeadRefName: fmt.Sprintf("fork-%d", i), UpdatedAt: disT, IsCrossRepository: true})
	}
	return prs
}

// The listing is empty at raise time: fable-implement raises in its decision phase and opens its
// pull request only at submit, so the branch's PR can only be learned in a later round.
func TestDecisionRaise_RunEndedBranchOpenPR_Rule4(t *testing.T) {
	x := dbpSetup(t, "feat/x")
	const url = "https://github.com/acme/widgets/pull/41#issuecomment-1"
	dp2StubCommentPR(t, func(string, string) (int, error) { return 41, nil })

	run := x.formulaRun("alice", "fable-implement", "")
	x.git.setHead(x.agentDir("alice", ""), "feat/x")
	t.Setenv("AF_ROLE", "alice")
	t.Chdir(x.agentDir("alice", ""))
	id := dlRaiseCLI(t, "--title", "Spec gap", "--question", "Which reading of the spec?",
		"--option", "a=Per profile", "--option", "b=Global", "--issue", "12")
	x.close(run.Instance, config.CloseReasonFormulaComplete)
	t.Setenv("AF_ROLE", "")
	t.Chdir(x.root)
	if out, err := execDecision(t, "", "answer", id, "--choice", "a"); err != nil {
		t.Fatalf("af decision answer %s: %v\n%s", id, err, out)
	}

	x.prs = []openPR{{Number: 41, HeadRefName: "feat/x", UpdatedAt: disT}}
	x.round()
	x.wantLocated(id, 41, "feat/x")

	x.sealed = true
	l, raw := x.list("--id", id)
	it := l.mustFind(t, id)
	if it.Destination.Method != decision.MethodReview || it.Destination.Target != "41" {
		t.Errorf("list destination = %+v, want review with target \"41\" (rule 4: the run has ended and its branch has an open pull request)", it.Destination)
	}
	item := dlRawItem(t, raw, id)
	if got := string(item["pr"]); got != `{"num":41,"state":"open"}` {
		t.Errorf(`list pr = %s, want {"num":41,"state":"open"}`, got)
	}
	if got := string(item["issue"]); got != `{"num":12,"title":""}` {
		t.Errorf(`list issue = %s, want {"num":12,"title":""}: recording the pull request must keep the raise's issue`, got)
	}
	if it.Branch != "feat/x" {
		t.Errorf("list branch = %q, want feat/x: recording the pull request must keep the raise's branch", it.Branch)
	}

	ddcAccepted(t, ddcDeliver(t, id, "--review", url), id)
	if p := ddcOneEvent(t, x.dlFix, id); p.Method != decision.MethodReview || p.Target != "41" || p.State != decision.DeliveryPosted || p.Ref != url {
		t.Errorf("delivery = %+v, want method review, target \"41\", state posted, ref %s", p, url)
	}
}

func TestDecisionIntake_BranchPRToDeliverLagsOneRound(t *testing.T) {
	x := dbpSetup(t, "feat/x", "feat/y", "feat/z", "feat/w", "feat/g")
	ended := x.answeredRaise("Run ended, its branch has a pull request", "feat/x", 0)

	bobRun := x.formulaRun("bob", "fable-implement", "")
	current := disRaise(x.dlFix, decision.KindMail, "Run current, its branch has a pull request", "bob", bobRun, "feat/y", 0)
	x.answer(current, "a")

	carolRun := x.formulaRun("carol", "fable-implement", "")
	x.close(carolRun.Instance, config.CloseReasonFormulaComplete)
	docID := disRaise(x.dlFix, decision.KindDoc, "Doc, no live run on its branch", "carol", carolRun, "feat/z", 43)
	x.answer(docID, "a")
	coTenant := disRaise(x.dlFix, decision.KindDoc, "Doc, a run is live on its branch", "carol", carolRun, "feat/w", 44)
	x.answer(coTenant, "a")
	x.repo.worktreeOn("wt-w", "dave", "feat/w")
	x.tenant("dave", "wt-w", "wt-w")
	x.formulaRun("dave", "fable-implement", "wt-w")

	gateRun := x.formulaRun("erin", "web-design", "")
	gate := disRaise(x.dlFix, decision.KindGate, "Gate, its raiser parked on it", "erin", gateRun, "feat/g", 45)
	x.answer(gate, "approve")

	x.prs = []openPR{
		{Number: 41, HeadRefName: "feat/x", UpdatedAt: disT},
		{Number: 42, HeadRefName: "feat/y", UpdatedAt: disT},
		{Number: 43, HeadRefName: "feat/z", UpdatedAt: disT},
		{Number: 44, HeadRefName: "feat/w", UpdatedAt: disT},
		{Number: 45, HeadRefName: "feat/g", UpdatedAt: disT},
	}
	want := map[string]dp2ToDeliver{
		ended:    {Rule: "5", Method: decision.MethodMail},
		current:  {Rule: "2", Method: decision.MethodMail, Target: "bob"},
		docID:    {Rule: "3", Method: decision.MethodDoc, Target: dlDocFile, File: dlDocFile, Section: dlDocSection},
		coTenant: {Rule: "2b", Method: decision.MethodMail, Target: "dave", File: dlDocFile, Section: dlDocSection},
		gate:     {Rule: "1", Method: decision.MethodGate, Target: dlGateForm, File: dlGateForm},
	}
	names := map[string]string{ended: "run ended", current: "run current (rule 2 before 4)", docID: "doc (rule 3 before 4)",
		coTenant: "doc with a live co-tenant (rule 2b before 4)", gate: "gate (rule 1 before 4)"}
	check := func(round string, doc dp2IntakeDoc) {
		t.Helper()
		for id, w := range want {
			w.ID = id
			if got, ok := dbpToDeliver(doc, id); !ok || got != w {
				t.Errorf("%s: to_deliver %s (%s) = %+v (listed %v)\nwant %+v", round, id, names[id], got, ok, w)
			}
		}
	}

	rec := x.recorder()
	raw, first := dp2Intake(t, x.dlFix)
	if rec.creates+rec.closes+rec.patches+rec.depAdds != 0 {
		t.Errorf("intake wrote to the store: Create=%d Close=%d Patch=%d DepAdd=%d, want all 0 (intake proposes, only sweep records)",
			rec.creates, rec.closes, rec.patches, rec.depAdds)
	}
	x.wantNotLocated(ended, "intake writes nothing")
	check("the round that learns the pull request", first)

	if out, err := dswSweep(t, dp2CursorRaw(t, raw)); err != nil {
		t.Fatalf("af decision sweep: %v\n%s", err, out)
	}
	_, second := dp2Intake(t, x.dlFix)
	want[ended] = dp2ToDeliver{Rule: "4", Method: decision.MethodReview, Target: "41"}
	check("the round after its sweep", second)
}

func TestDecisionSweep_LocatesOnlyAnUnambiguousOpenPR(t *testing.T) {
	mine := openPR{Number: 41, HeadRefName: "feat/x", UpdatedAt: disT}
	control := openPR{Number: 60, HeadRefName: "feat/c", UpdatedAt: disT}

	t.Run("two open pull requests on the branch", func(t *testing.T) {
		x := dbpSetup(t, "feat/x", "feat/c")
		id := x.answeredRaise("Two pull requests on its branch", "feat/x", 0)
		c := x.answeredRaise("Control", "feat/c", 0)
		x.prs = []openPR{mine, {Number: 42, HeadRefName: "feat/x", UpdatedAt: disT}, control}
		x.round()
		x.wantNotLocated(id, "which of #41 and #42 the answer belongs on would be a guess")
		x.wantRule5Next(id)
		x.wantLocated(c, 60, "feat/c")
	})

	t.Run("only a fork's pull request on the branch", func(t *testing.T) {
		x := dbpSetup(t, "feat/x", "feat/c")
		id := x.answeredRaise("A fork's pull request on its branch name", "feat/x", 0)
		c := x.answeredRaise("Control", "feat/c", 0)
		x.prs = []openPR{{Number: 41, HeadRefName: "feat/x", UpdatedAt: disT, IsCrossRepository: true}, control}
		x.round()
		x.wantNotLocated(id, "a fork's head is not this repository's branch (same-repository only)")
		x.wantRule5Next(id)
		x.wantLocated(c, 60, "feat/c")
	})

	t.Run("a decision tracked from mail", func(t *testing.T) {
		x := dbpSetup(t, "feat/x", "feat/c")
		c := x.answeredRaise("Control", "feat/c", 0)
		mailID := disMail(x.dlFix, "supervisor", "alice", "DECISION NEEDED: which store")
		out, err := execDecision(t, dvJSON(t, map[string]any{
			"kind": "mail", "title": "Which store?", "question": "Which store?", "options": dvOptionsJSON("a", "b"),
			"source": map[string]any{"label": "mail", "subject": "DECISION NEEDED: which store", "mail_id": mailID},
			"branch": "feat/x",
		}), "track")
		if err != nil {
			t.Fatalf("af decision track: %v\n%s", err, out)
		}
		id := dvLines(out)[0]
		x.answer(id, "a")
		x.prs = []openPR{mine, control}
		x.round()
		x.wantNotLocated(id, "a tracked decision has a source key, and its pull request is recorded by track")
		x.wantRule5Next(id)
		x.wantLocated(c, 60, "feat/c")
	})

	t.Run("a decision that already records a pull request", func(t *testing.T) {
		x := dbpSetup(t, "feat/x", "feat/c")
		id := x.answeredRaise("Already on #40", "feat/x", 40)
		c := x.answeredRaise("Control", "feat/c", 0)
		x.prs = []openPR{mine, control}
		x.round()
		x.wantNotLocated(id, "a recorded pull request is never replaced by the sweep")
		l, _ := x.list("--id", id)
		if d := l.mustFind(t, id).Destination; d.Method != decision.MethodReview || d.Target != "40" {
			t.Errorf("list destination = %+v, want review with target \"40\", the recorded pull request", d)
		}
		x.wantLocated(c, 60, "feat/c")
	})

	t.Run("a truncated listing", func(t *testing.T) {
		x := dbpSetup(t, "feat/x")
		id := x.answeredRaise("Listed in a truncated round", "feat/x", 0)
		x.prs = append([]openPR{mine}, dbpForks(decisionIntakePRLimit-1)...)
		if doc := x.round(); !doc.PRs.Truncated {
			t.Fatalf("fixture: prs truncated = false with %d listed, want the listing at its limit", len(x.prs))
		}
		x.wantNotLocated(id, "a truncated listing can hide a second pull request for the same head")
		x.prs = []openPR{mine}
		x.round()
		x.wantLocated(id, 41, "feat/x")
	})

	t.Run("a listing gh could not read", func(t *testing.T) {
		x := dbpSetup(t, "feat/x")
		id := x.answeredRaise("Listed in an unread round", "feat/x", 0)
		x.prs, x.prsErr = []openPR{mine}, errors.New("gh pr list: HTTP 502")
		x.round()
		x.wantNotLocated(id, "a round whose listing failed proposes nothing")
		x.prsErr = nil
		x.round()
		x.wantLocated(id, 41, "feat/x")
	})

	t.Run("an undecodable previous sweep record", func(t *testing.T) {
		x := dbpSetup(t, "feat/x")
		id := x.answeredRaise("Listed beside a broken sweep record", "feat/x", 0)
		bad, err := decision.SweepParams(decision.SweepRecord{})
		if err != nil {
			t.Fatal(err)
		}
		bad.Description = "{not json"
		x.create(bad)
		x.prs = []openPR{mine}
		if doc := x.round(); doc.PRs.State != decision.SourceStateError {
			t.Fatalf("fixture: prs state = %q, want error from the undecodable sweep record", doc.PRs.State)
		}
		x.wantNotLocated(id, "a listing read beside an undecodable sweep record is not a complete round")
		x.round()
		x.wantLocated(id, 41, "feat/x")
	})
}

func TestDecisionSweep_StaleProposalSkippedNotRefused(t *testing.T) {
	x := dbpSetup(t, "feat/a", "feat/b")
	withdrawn := x.answeredRaise("Withdrawn between intake and sweep", "feat/a", 0)
	kept := x.answeredRaise("Still waiting on its pull request", "feat/b", 0)
	x.prs = []openPR{{Number: 51, HeadRefName: "feat/a", UpdatedAt: disT}, {Number: 52, HeadRefName: "feat/b", UpdatedAt: disT}}

	raw, _ := dp2Intake(t, x.dlFix)
	if out, err := execDecision(t, "", "withdraw", withdrawn, "--reason", "no longer needed"); err != nil {
		t.Fatalf("af decision withdraw %s: %v\n%s", withdrawn, err, out)
	}
	if out, err := dswSweep(t, dp2CursorRaw(t, raw)); err != nil {
		t.Errorf("sweep: %v\n%s\nwant success: a proposal that no longer applies is skipped, not refused", err, out)
	}

	x.wantNotLocated(withdrawn, "it was withdrawn after the intake proposed it")
	x.wantLocated(kept, 52, "feat/b")
	l, raw2 := x.list("--id", withdrawn)
	if it := l.mustFind(t, withdrawn); it.Status != string(decision.StatusWithdrawn) {
		t.Errorf("status = %q, want withdrawn", it.Status)
	}
	if got := string(dlRawItem(t, raw2, withdrawn)["pr"]); got != "null" {
		t.Errorf("withdrawn decision's pr = %s, want null", got)
	}
}

// A merged pull request is how a decision on it is withdrawn (DD:262), so the PR the sweep records
// must reach the stale pass.
func TestDecisionIntake_LocatedPRMergedIsStale(t *testing.T) {
	x := dbpSetup(t, "feat/x")
	id := x.answeredRaise("Its pull request merges later", "feat/x", 0)
	x.prs = []openPR{{Number: 41, HeadRefName: "feat/x", UpdatedAt: disT}}
	x.round()

	x.prs = nil
	x.states[41] = "MERGED"
	_, doc := dp2Intake(t, x.dlFix)
	reason, ok := disStaleReason(doc.Stale, id)
	switch {
	case !ok:
		t.Errorf("decision %s is not in stale after its branch's pull request #41 merged: stale = %+v", id, doc.Stale)
	case reason != "pull request #41 is merged":
		t.Errorf("stale reason = %q, want \"pull request #41 is merged\"", reason)
	}
}
