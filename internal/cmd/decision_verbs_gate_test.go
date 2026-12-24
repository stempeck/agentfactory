//go:build !integration

package cmd

import (
	"maps"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
)

const dvgReleaseLine = "this answer would not release the gate: choose approve or reject, or give a note with changes"

func TestDecisionTrack_GateSetsFixedOptions(t *testing.T) {
	root, _, inner := dvSetup(t)
	instance, _ := dvSeedInstance(t, inner, "alice", "web-design")
	writeRuntimeFile(t, dvAgentDir(root, "alice"), "hooked_formula", instance)
	mailID := dvSeedMail(t, inner, "alice", "supervisor")

	gate := map[string]any{
		"kind":        "gate",
		"title":       "Release the design gate?",
		"question":    "Does the prototype pass review?",
		"source":      map[string]any{"label": "gate", "file": dfWebUIForm, "mail_id": mailID},
		"destination": map[string]any{"file": dfWebUIForm},
	}
	out, err := execDecision(t, dvJSON(t, gate), "track")
	if err != nil {
		t.Fatalf("tracking a feedback gate with no options: %v\n%s", err, out)
	}
	id := dvLines(out)[0]
	var got []string
	for _, o := range dvRootDesc(t, inner, id).Options {
		got = append(got, o.Key+"="+o.Label)
	}
	if strings.Join(got, ",") != "approve=Approve,changes=Request changes,reject=Reject" {
		t.Errorf("tracked gate options = %v, want approve=Approve, changes=Request changes, reject=Reject", got)
	}

	withOptions := map[string]any{}
	for k, v := range gate {
		withOptions[k] = v
	}
	withOptions["options"] = dvOptionsJSON("approve", "revise")
	for _, name := range []string{"re-track of the same gate", "first track of another gate"} {
		if name == "first track of another gate" {
			withOptions["source"] = map[string]any{"label": "gate", "file": ".designs/other/prototype-v1/feedback-form.md", "mail_id": mailID}
		}
		before := dvAllRecords(t, inner)
		_, err := execDecision(t, dvJSON(t, withOptions), "track")
		if err == nil || !strings.Contains(err.Error(), "approve (Approve), changes (Request changes), reject (Reject)") {
			t.Errorf("%s with options: err = %v, want a refusal naming the fixed set", name, err)
		}
		if after := dvAllRecords(t, inner); after != before {
			t.Errorf("%s with options wrote %d record(s)", name, after-before)
		}
	}

	doc := map[string]any{
		"kind": "doc", "title": "Which store?", "question": "Which store?", "raised_by": "alice",
		"options":     dvOptionsJSON("a", "b"),
		"source":      map[string]any{"label": "doc", "file": "docs/design.md", "section": "Open questions"},
		"destination": map[string]any{"file": "docs/design.md", "section": "Open questions"},
	}
	if out, err := execDecision(t, dvJSON(t, doc), "track"); err != nil {
		t.Errorf("control: a doc track with options was refused: %v\n%s", err, out)
	}
}

func TestDecisionAnswer_GateRefusesNonReleasingBeforeRecording(t *testing.T) {
	refused := []struct {
		name string
		args []string
	}{
		{"changes with no note", []string{"--choice", "changes"}},
		{"changes with a placeholder note", []string{"--choice", "changes", "--note", "____"}},
		{"a bracketed note and no choice", []string{"--note", "[tbd]"}},
	}
	members := []string{"ios-design", "web-design"}
	for _, formula := range members {
		for _, r := range refused {
			t.Run(formula+": "+r.name, func(t *testing.T) {
				f := dlSetup(t)
				dp2Seams(t)
				id, _ := dfGate(f, formula, dlGateForm)
				before := dvAllRecords(t, f.store)
				_, err := execDecision(t, "", append([]string{"answer", id}, r.args...)...)
				if err == nil || err.Error() != dvgReleaseLine {
					t.Errorf("err = %v, want %q", err, dvgReleaseLine)
				}
				if after := dvAllRecords(t, f.store); after != before {
					t.Errorf("a refused answer wrote %d record(s)", after-before)
				}
				out, err := execDecision(t, "", append([]string{"answer", id, "--json"}, r.args...)...)
				if err != nil {
					t.Fatalf("--json: %v", err)
				}
				if env := dvEnvelope(t, out); env.State != decisionStateRefused || env.Reason != dvgReleaseLine {
					t.Errorf("--json envelope = %+v, want refused with %q", env, dvgReleaseLine)
				}
			})
		}
	}

	accepted := []struct {
		name string
		args []string
	}{
		{"approve", []string{"--choice", "approve"}},
		{"reject", []string{"--choice", "reject"}},
		{"changes with a note", []string{"--choice", "changes", "--note", "tighten the spacing"}},
		{"a note and no choice", []string{"--note", "use the darker palette"}},
		{"approve through the web door", []string{"--choice", "approve", "--via", "web"}},
	}
	for _, formula := range members {
		for _, a := range accepted {
			t.Run(formula+": "+a.name, func(t *testing.T) {
				f := dlSetup(t)
				dp2Seams(t)
				id, _ := dfGate(f, formula, dlGateForm)
				if out, err := execDecision(t, "", append([]string{"answer", id}, a.args...)...); err != nil {
					t.Errorf("answer %v: %v\n%s", a.args, err, out)
				}
			})
		}
	}

	t.Run("control: a gate this phase does not render keeps today's answer", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		id, _ := dfGate(f, "fable-implement", dlGateForm)
		if out, err := execDecision(t, "", "answer", id, "--choice", "changes"); err != nil {
			t.Errorf("a fable-implement gate answered changes with no note was refused: %v\n%s", err, out)
		}
	})
}

func TestDecisionRestate_GateKeepsFixedOptions(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	id, _ := dfGate(f, "web-design", dlGateForm)

	before := dvAllRecords(t, f.store)
	_, err := execDecision(t, `{"title":"T2","question":"Q2?","options":[{"key":"a","label":"A","implication":""}]}`, "restate", id)
	if err == nil || !strings.Contains(err.Error(), "approve, changes, reject") {
		t.Errorf("restating a gate with options: err = %v, want a refusal naming approve, changes, reject", err)
	}
	if after := dvAllRecords(t, f.store); after != before {
		t.Errorf("the refused restate wrote %d record(s)", after-before)
	}

	if out, err := execDecision(t, `{"title":"T2","question":"Q2?"}`, "restate", id); err != nil {
		t.Fatalf("restating a gate's title and question: %v\n%s", err, out)
	}
	l, _ := f.list()
	item := l.mustFind(t, id)
	var keys []string
	for _, o := range item.Options {
		keys = append(keys, o.Key)
	}
	if strings.Join(keys, ",") != "approve,changes,reject" || item.Title != "T2" {
		t.Errorf("after the restate: title %q options %v, want T2 with approve, changes, reject", item.Title, keys)
	}

	t.Run("control: a mail decision's restate still replaces its options", func(t *testing.T) {
		open := f.raise(dlSpec(decision.KindMail, "Open mail", "alice", decision.Run{}, false))
		if _, err := execDecision(t, `{"title":"T3","question":"Q3?","options":[{"key":"x","label":"X","implication":""}]}`, "restate", open); err != nil {
			t.Errorf("restating a mail decision with options: %v", err)
		}
	})
}

const dvgHoldSubject = "BLOCKED: Feedback form empty - Iteration 2"

// dvgTrackGate tracks alice's hold mail as the supervisor would; branch "" leaves the key out.
func dvgTrackGate(t *testing.T, mailID, branch string) ([]string, error) {
	t.Helper()
	in := map[string]any{
		"kind": "gate", "title": "Release the design gate?", "question": "Does the prototype pass review?",
		"source":      map[string]any{"label": "gate", "file": dlGateForm, "mail_id": mailID},
		"destination": map[string]any{"file": dlGateForm},
	}
	if branch != "" {
		in["branch"] = branch
	}
	out, err := execDecision(t, dvJSON(t, in), "track")
	return dvLines(out), err
}

func dvgMustTrackGate(t *testing.T, mailID, branch string) []string {
	t.Helper()
	lines, err := dvgTrackGate(t, mailID, branch)
	if err != nil {
		t.Fatalf("track the gate of mail %s on %q: %v", mailID, branch, err)
	}
	return lines
}

func dvgNoRunLine(mailID string) string {
	return decisionGateNoFormula + "alice has no open formula run created before mail " + mailID
}

func TestDecisionTrack_GateMatchesItsOwnRun(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	run1 := f.formulaRun("alice", "web-design", "")
	mail1 := disMail(f, "supervisor", "alice", dvgHoldSubject)
	first := dvgMustTrackGate(t, mail1, "")
	if len(first) != 1 {
		t.Fatalf("the first run's gate: output %q, want one new id", first)
	}

	f.close(run1.Step, "")
	f.close(run1.Instance, config.CloseReasonFormulaComplete)
	run2 := f.formulaRun("alice", "web-design", "")
	mail2 := disMail(f, "supervisor", "alice", dvgHoldSubject)
	second := dvgMustTrackGate(t, mail2, "")
	if len(second) != 1 || second[0] == first[0] {
		t.Fatalf("the second run's gate on the same form: output %q, want a new decision besides %s", second, first[0])
	}
	if got := dvRootDesc(t, f.store, first[0]).Run.Instance; got != run1.Instance {
		t.Errorf("first decision's run = %s, want %s", got, run1.Instance)
	}
	if got := dvRootDesc(t, f.store, second[0]).Run.Instance; got != run2.Instance {
		t.Errorf("second decision's run = %s, want %s", got, run2.Instance)
	}

	t.Run("a re-track citing the first mail finds the first decision though its run ended", func(t *testing.T) {
		if got := dvgMustTrackGate(t, mail1, ""); len(got) != 2 || got[0] != first[0] || got[1] != decisionExistingLine {
			t.Errorf("output %q, want [%s existing]", got, first[0])
		}
	})

	t.Run("a new hold mail from the same open run finds that run's decision", func(t *testing.T) {
		mail3 := disMail(f, "supervisor", "alice", dvgHoldSubject)
		if got := dvgMustTrackGate(t, mail3, ""); len(got) != 2 || got[0] != second[0] || got[1] != decisionExistingLine {
			t.Errorf("output %q, want [%s existing]", got, second[0])
		}
		if got := dvRootDesc(t, f.store, second[0]).Run.Instance; got != run2.Instance {
			t.Errorf("a re-track moved the second decision's run to %s, want %s", got, run2.Instance)
		}
	})

	t.Run("a hold mail tracked after its run ended is refused, not matched to an old decision", func(t *testing.T) {
		late := disMail(f, "supervisor", "alice", dvgHoldSubject)
		f.close(run2.Step, "")
		f.close(run2.Instance, config.CloseReasonFormulaComplete)
		before := dvAllRecords(t, f.store)
		_, err := dvgTrackGate(t, late, "")
		if err == nil || err.Error() != dvgNoRunLine(late) {
			t.Errorf("err = %v, want %q", err, dvgNoRunLine(late))
		}
		if after := dvAllRecords(t, f.store); after != before {
			t.Errorf("the refused track wrote %d record(s)", after-before)
		}
	})

	if roots := dvRoots(t, f.store); len(roots) != 2 {
		t.Errorf("%d decision roots, want 2", len(roots))
	}
}

func TestDecisionTrack_GateRunResolvedOnTrackedBranch(t *testing.T) {
	setup := func(t *testing.T) (*dlFix, decision.Run, decision.Run, decision.Run) {
		f := dlSetup(t)
		dp2Seams(t)
		f.git.setHead(f.root, "main")
		inRoot := f.formulaRun("alice", "web-design", "")
		open := func(wt, branch string) decision.Run {
			f.worktree(wt, "alice", branch)
			f.git.setHead(f.wtPath(wt), branch)
			f.tenant("alice", wt, wt)
			return f.formulaRun("alice", "web-design", wt)
		}
		return f, inRoot, open("wt-1", "feat/one"), open("wt-2", "feat/two")
	}
	wantRun := func(t *testing.T, f *dlFix, id string, want decision.Run) {
		t.Helper()
		got := dvRootDesc(t, f.store, id).Run
		if got.Instance != want.Instance || got.Worktree != want.Worktree {
			t.Errorf("decision %s's run = %s in %q, want %s in %q", id, got.Instance, got.Worktree, want.Instance, want.Worktree)
		}
	}

	t.Run("each hold mail is recorded against the run on its own branch", func(t *testing.T) {
		f, _, one, two := setup(t)
		mailOne := disMail(f, "supervisor", "alice", dvgHoldSubject)
		mailTwo := disMail(f, "supervisor", "alice", dvgHoldSubject)
		idTwo := dvgMustTrackGate(t, mailTwo, "feat/two")
		idOne := dvgMustTrackGate(t, mailOne, "feat/one")
		if len(idTwo) != 1 || len(idOne) != 1 || idOne[0] == idTwo[0] {
			t.Fatalf("tracks on feat/two and feat/one gave %q and %q, want two new decisions", idTwo, idOne)
		}
		wantRun(t, f, idTwo[0], two)
		wantRun(t, f, idOne[0], one)
		if f.git.headReads()[dlCanon(f.root)] == 0 {
			t.Errorf("the factory root's HEAD was never read; the root candidate was not judged by its branch")
		}
		if got := dvgMustTrackGate(t, mailTwo, "feat/two"); len(got) != 2 || got[0] != idTwo[0] {
			t.Errorf("re-track of feat/two's mail: %q, want [%s existing]", got, idTwo[0])
		}
		wantRun(t, f, idTwo[0], two)
	})

	t.Run("the factory root's run counts when the root's HEAD is the branch", func(t *testing.T) {
		f, inRoot, _, _ := setup(t)
		f.git.setHead(f.root, "feat/root")
		id := dvgMustTrackGate(t, disMail(f, "supervisor", "alice", dvgHoldSubject), "feat/root")
		wantRun(t, f, id[0], inRoot)
	})

	t.Run("a worktree whose live HEAD moved to the branch counts", func(t *testing.T) {
		f, _, _, _ := setup(t)
		f.worktree("wt-3", "alice", "feat/old")
		f.git.setHead(f.wtPath("wt-3"), "feat/three")
		f.tenant("alice", "wt-3", "wt-3")
		three := f.formulaRun("alice", "web-design", "wt-3")
		id := dvgMustTrackGate(t, disMail(f, "supervisor", "alice", dvgHoldSubject), "feat/three")
		wantRun(t, f, id[0], three)
	})

	t.Run("a worktree recorded on the branch counts while its HEAD is detached", func(t *testing.T) {
		f, _, _, _ := setup(t)
		f.worktree("wt-4", "alice", "feat/four")
		f.git.setHead(f.wtPath("wt-4"), "")
		f.tenant("alice", "wt-4", "wt-4")
		four := f.formulaRun("alice", "web-design", "wt-4")
		id := dvgMustTrackGate(t, disMail(f, "supervisor", "alice", dvgHoldSubject), "feat/four")
		wantRun(t, f, id[0], four)
	})

	t.Run("a branch no run is on records no run", func(t *testing.T) {
		f, _, _, _ := setup(t)
		mail := disMail(f, "supervisor", "alice", dvgHoldSubject)
		if _, err := dvgTrackGate(t, mail, "feat/nobody"); err == nil || err.Error() != dvgNoRunLine(mail) {
			t.Errorf("err = %v, want %q", err, dvgNoRunLine(mail))
		}
	})

	t.Run("no branch keeps today's order and reads no HEAD", func(t *testing.T) {
		f, inRoot, _, _ := setup(t)
		before := f.git.headReads()
		id := dvgMustTrackGate(t, disMail(f, "supervisor", "alice", dvgHoldSubject), "")
		wantRun(t, f, id[0], inRoot)
		if after := f.git.headReads(); !maps.Equal(after, before) {
			t.Errorf("HEAD reads went from %v to %v on a track with no branch", before, after)
		}
	})
}

func TestDecisionTrack_GateRetrackWithoutMailIDRefused(t *testing.T) {
	want := decisionGateNoFormula + "no source.mail_id is cited, so there is no raising run to read"
	retrack := map[string]any{
		"kind": "gate", "title": "Release the design gate?", "question": "Does the prototype pass review?", "raised_by": "alice",
		"source": map[string]any{"label": "gate", "file": dlGateForm}, "destination": map[string]any{"file": dlGateForm},
	}
	refused := func(t *testing.T, f *dlFix) {
		t.Helper()
		before := dvAllRecords(t, f.store)
		if out, err := execDecision(t, dvJSON(t, retrack), "track"); err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q\n%s", err, want, out)
		}
		if after := dvAllRecords(t, f.store); after != before {
			t.Errorf("the refused re-track wrote %d record(s)", after-before)
		}
	}

	t.Run("a gate tracked from its hold mail", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		f.formulaRun("alice", "web-design", "")
		dvgMustTrackGate(t, disMail(f, "supervisor", "alice", dvgHoldSubject), "")
		refused(t, f)
	})

	t.Run("a gate root that cites no mail", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		spec := dlSpec(decision.KindGate, "Release the design gate?", "alice", f.formulaRun("alice", "web-design", ""), false)
		spec.SourceKey = decision.GateSourceKey("alice", dlGateForm)
		spec.Description.Destination.File = dlGateForm
		f.raise(spec)
		refused(t, f)
	})
}

func TestDecisionTrack_GateRunlessRootNeverMatches(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	spec := dlSpec(decision.KindGate, "Release the design gate?", "alice", decision.Run{}, false)
	spec.SourceKey = decision.GateSourceKey("alice", dlGateForm)
	spec.Description.Destination.File = dlGateForm
	f.raise(spec)

	mail := disMail(f, "supervisor", "alice", dvgHoldSubject)
	if _, err := dvgTrackGate(t, mail, ""); err == nil || err.Error() != dvgNoRunLine(mail) {
		t.Errorf("err = %v, want %q: a root with no run must not match a mail whose run is also unknown", err, dvgNoRunLine(mail))
	}
}

func TestDecisionTrack_MailRunResolvedOnTrackedBranch(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	f.git.setHead(f.root, "main")
	f.formulaRun("alice", "fable-implement", "")
	f.worktree("wt-1", "alice", "feat/one")
	f.git.setHead(f.wtPath("wt-1"), "feat/one")
	f.tenant("alice", "wt-1", "wt-1")
	one := f.formulaRun("alice", "fable-implement", "wt-1")
	mail := disMail(f, "supervisor", "alice", "QUESTION: which cache key?")

	in := map[string]any{
		"kind": "mail", "title": "Which cache key?", "question": "Which cache key?", "options": dvOptionsJSON("a", "b"),
		"source": map[string]any{"label": "mail", "subject": "QUESTION: which cache key?", "mail_id": mail},
		"branch": "feat/one",
	}
	out, err := execDecision(t, dvJSON(t, in), "track")
	if err != nil {
		t.Fatalf("track: %v\n%s", err, out)
	}
	if got := dvRootDesc(t, f.store, dvLines(out)[0]).Run; got.Instance != one.Instance || got.Worktree != "wt-1" {
		t.Errorf("a mail decision tracked on feat/one recorded run %s in %q, want %s in wt-1", got.Instance, got.Worktree, one.Instance)
	}
}
