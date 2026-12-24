//go:build !integration

package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const dfWebUIForm = ".designs/web-ui/prototype-v1/feedback-form.md"

// dfGate raises a GATE by alice on a fresh run of formula, destined for file, on branch feat/ui.
func dfGate(f *dlFix, formula, file string) (string, decision.Run) {
	f.t.Helper()
	run := f.formulaRun("alice", formula, "")
	spec := dlSpec(decision.KindGate, "Approve the prototype?", "alice", run, false)
	spec.Description.Branch = "feat/ui"
	spec.Description.Options = decision.GateOptions()
	if file != "" {
		spec.Description.Source.File = file
	}
	spec.Description.Destination.File = file
	return f.raise(spec), run
}

func dfRendering(t *testing.T, n int, choice, note, via string) string {
	t.Helper()
	verdict, err := decision.GateVerdict(choice)
	if err != nil {
		t.Fatalf("GateVerdict(%q): %v", choice, err)
	}
	return decision.RenderGateForm(n, decision.GateAnswer{Verdict: verdict, Note: note, Via: via})
}

func TestDecisionForm_PrintsRenderingVerbatim(t *testing.T) {
	answers := []struct {
		name         string
		choice, note string
	}{
		{"approve", "approve", "go with approve"},
		{"reject with a note", "reject", "stop here"},
		{"changes with a note", "changes", "tighten the spacing"},
		{"a note and no choice", "", "use the darker palette"},
	}
	for _, a := range answers {
		t.Run(a.name, func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			id, _ := dfGate(f, "web-design", dlGateForm)
			f.ev(id, decision.AnsweredEvent{Actor: "operator", Via: decisionViaCLI, Choice: a.choice, Text: a.note})
			rec := f.recorder()
			gitLog := dp2NoGit(t)

			out, err := execDecision(t, "", "form", id)
			if err != nil {
				t.Fatalf("af decision form %s: %v\n%s", id, err, out)
			}
			want := dfRendering(t, 2, a.choice, a.note, decisionViaCLI)
			if out != want {
				t.Errorf("af decision form printed\n%q\nwant the rendering byte for byte\n%q", out, want)
			}
			if !decision.ReleasesGate(out) {
				t.Errorf("the printed form would not release the gate:\n%s", out)
			}
			if rec.creates != 0 || rec.patches != 0 {
				t.Errorf("af decision form wrote to the store: %d creates, %d patches", rec.creates, rec.patches)
			}
			if calls := gitLog.argvs(); len(calls) != 0 {
				t.Errorf("af decision form ran git: %q", calls)
			}
		})
	}
}

func TestDecisionForm_Refusals(t *testing.T) {
	type row struct {
		name  string
		setup func(f *dlFix) (id, wantPart string)
		args  func(id string) []string
	}
	formArgs := func(id string) []string { return []string{"form", id} }
	rows := []row{
		{"a mail decision", func(f *dlFix) (string, string) {
			id := ddmMailDecision(f, "Which cache key?", "alice", f.formulaRun("alice", "web-design", ""))
			return id, "is a mail decision; af decision form renders only gate decisions"
		}, formArgs},
		{"no answer", func(f *dlFix) (string, string) {
			id, _ := dfGate(f, "web-design", dlGateForm)
			return id, ddmNoAnswerLine(id)
		}, formArgs},
		{"withdrawn", func(f *dlFix) (string, string) {
			id, _ := dfGate(f, "web-design", dlGateForm)
			f.answer(id, "approve")
			f.ev(id, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "the branch merged"})
			return id, "was withdrawn"
		}, formArgs},
		{"a form path web-design does not write", func(f *dlFix) (string, string) {
			id, _ := dfGate(f, "web-design", ".designs/x/feedback-form-v1.md")
			f.answer(id, "approve")
			return id, "is not a prototype-v<N>/feedback-form.md; feedback forms are rendered only at that path"
		}, formArgs},
		{"no destination file", func(f *dlFix) (string, string) {
			id, _ := dfGate(f, "web-design", "")
			f.answer(id, "approve")
			return id, "is not a prototype-v<N>/feedback-form.md; feedback forms are rendered only at that path"
		}, formArgs},
		{"changes with no note", func(f *dlFix) (string, string) {
			id, _ := dfGate(f, "web-design", dlGateForm)
			f.ev(id, decision.AnsweredEvent{Actor: "operator", Via: decisionViaCLI, Choice: "changes"})
			return id, "would not release the gate"
		}, formArgs},
		{"a choice outside the fixed set", func(f *dlFix) (string, string) {
			id, _ := dfGate(f, "web-design", dlGateForm)
			f.ev(id, decision.AnsweredEvent{Actor: "operator", Via: decisionViaCLI, Choice: "revise", Text: "do it again"})
			return id, "approve, changes, reject"
		}, formArgs},
		{"an unknown id", func(f *dlFix) (string, string) { return "mem-999", "mem-999" }, formArgs},
		{"no id", func(f *dlFix) (string, string) { return "", "accepts 1 arg" }, func(string) []string { return []string{"form"} }},
		{"two ids", func(f *dlFix) (string, string) { return "", "accepts 1 arg" }, func(string) []string { return []string{"form", "mem-1", "mem-2"} }},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			id, wantPart := r.setup(f)
			rec := f.recorder()
			out, err := execDecision(t, "", r.args(id)...)
			if err == nil {
				t.Fatalf("af decision %v: accepted, want a refusal containing %q\n%s", r.args(id), wantPart, out)
			}
			if !strings.Contains(err.Error(), wantPart) || strings.Contains(err.Error(), "\n") {
				t.Errorf("refusal = %q, want one line containing %q", err.Error(), wantPart)
			}
			if out != "" {
				t.Errorf("a refusal printed on stdout: %q", out)
			}
			if rec.creates != 0 || rec.patches != 0 {
				t.Errorf("a refusal wrote to the store: %d creates, %d patches", rec.creates, rec.patches)
			}
		})
	}
}

func dfNotRenderedLine(id, formula string) string {
	return "decision " + id + " was raised by a " + formula + " run; feedback forms are rendered only for ios-design and web-design runs"
}

func TestDecisionForm_RefusesNonMemberFormula(t *testing.T) {
	const gherkinForm = ".designs/gherkin-ui/prototype-v1/feedback-form.md"
	f := dlSetup(t)
	dp2Seams(t)
	id, _ := dfGate(f, "gherkin-design", gherkinForm)
	f.answer(id, "approve")

	out, err := execDecision(t, "", "form", id)
	if err == nil || err.Error() != dfNotRenderedLine(id, "gherkin-design") {
		t.Errorf("af decision form on a gherkin-design gate: err = %v, want %q\n%s", err, dfNotRenderedLine(id, "gherkin-design"), out)
	}
	if out != "" {
		t.Errorf("the refusal printed on stdout: %q", out)
	}

	t.Run("control: the same gate raised by a web-design run renders", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		id, _ := dfGate(f, "web-design", gherkinForm)
		f.answer(id, "approve")
		out, err := execDecision(t, "", "form", id)
		if err != nil || out != dfRendering(t, 1, "approve", "go with approve", decisionViaCLI) {
			t.Errorf("web-design control: err = %v, output\n%q", err, out)
		}
	})
}

func TestDecisionForm_RendersEveryMemberGate(t *testing.T) {
	const iosForm = ".designs/ios-ui/prototype-v2/feedback-form.md"

	t.Run("an ios-design gate prints the rendering", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		id, _ := dfGate(f, "ios-design", iosForm)
		f.answer(id, "approve")
		rec := f.recorder()
		gitLog := dp2NoGit(t)

		out, err := execDecision(t, "", "form", id)
		if want := dfRendering(t, 2, "approve", "go with approve", decisionViaCLI); err != nil || out != want {
			t.Errorf("af decision form on an ios-design gate: err = %v, printed\n%q\nwant\n%q", err, out, want)
		}
		if rec.creates != 0 || rec.patches != 0 {
			t.Errorf("af decision form wrote to the store: %d creates, %d patches", rec.creates, rec.patches)
		}
		if calls := gitLog.argvs(); len(calls) != 0 {
			t.Errorf("af decision form ran git: %q", calls)
		}
	})

	t.Run("a gherkin-design gate prints the refusal naming both members", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		id, _ := dfGate(f, "gherkin-design", iosForm)
		f.answer(id, "approve")

		out, err := execDecision(t, "", "form", id)
		if err == nil || err.Error() != dfNotRenderedLine(id, "gherkin-design") {
			t.Errorf("err = %v, want %q", err, dfNotRenderedLine(id, "gherkin-design"))
		}
		if out != "" {
			t.Errorf("the refusal printed on stdout: %q", out)
		}
	})
}

// dfSeedGate writes an answered web-design GATE straight into the authz fixture's inner store.
func dfSeedGate(t *testing.T, f *authzFixture) string {
	t.Helper()
	desc, err := json.Marshal(decision.RootDescription{
		V:           decision.Version,
		Question:    "Approve the prototype?",
		Options:     decision.GateOptions(),
		Source:      decision.Source{Label: "gate", File: dfWebUIForm},
		RaisedBy:    "alice",
		Run:         decision.Run{Instance: "mem-x", Step: "mem-y", Formula: "web-design"},
		Branch:      "feat/ui",
		Destination: decision.Destination{Method: decision.MethodGate, File: dfWebUIForm},
	})
	if err != nil {
		t.Fatal(err)
	}
	root := f.create(t, issuestore.CreateParams{
		Title:       "Prototype gate",
		Description: string(desc),
		Assignee:    decision.Assignee,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{decision.LabelDecision, "kind:gate", "detected:agent", "raised-by:alice"},
		Actor:       "alice",
	})
	f.seedEvent(t, root.ID, decision.RaisedEvent{Actor: "alice", Via: "agent"})
	f.seedEvent(t, root.ID, decision.AnsweredEvent{Actor: "operator", Via: "cli", Choice: "approve"})
	return root.ID
}

func TestDecisionForm_Authority(t *testing.T) {
	for _, c := range authzCallers() {
		t.Run(c.name, func(t *testing.T) {
			f := newAuthzFixture(t)
			id := dfSeedGate(t, f)
			f.as(t, c)
			want := authzExpect("form", c)
			if want.refusal != "" {
				f.expectRefused(t, want.refusal, "", "form", id)
				return
			}
			before := f.snapshot(t)
			out, err := execDecision(t, "", "form", id)
			if err != nil {
				t.Fatalf("af decision form as %s: refused with %q, want the rendering", c.name, err.Error())
			}
			if wantForm := decision.RenderGateForm(1, decision.GateAnswer{Verdict: "APPROVED", Via: "cli"}); out != wantForm {
				t.Errorf("af decision form as %s printed\n%q\nwant\n%q", c.name, out, wantForm)
			}
			if created := f.createdSince(t, before); len(created) != 0 {
				t.Errorf("af decision form as %s wrote %d record(s)", c.name, len(created))
			}
		})
	}
}
