package decision

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var gateVerdictWord = regexp.MustCompile(`(?i)APPROVED|REJECTED`)

func gateAnswers(via string) []GateAnswer {
	return []GateAnswer{
		{Verdict: "APPROVED", Via: via},
		{Verdict: "APPROVED", Note: "ship it", Via: via},
		{Verdict: "REJECTED", Note: "stop here", Via: via},
		{Verdict: "", Note: "tighten the spacing", Via: via},
	}
}

func TestRenderGateForm_Deterministic(t *testing.T) {
	for _, n := range []int{1, 2, 5} {
		for _, a := range gateAnswers("cli") {
			first, second := RenderGateForm(n, a), RenderGateForm(n, a)
			if first != second {
				t.Fatalf("RenderGateForm(%d, %+v) differs between two calls:\n%q\n%q", n, a, first, second)
			}
			if !strings.HasSuffix(first, "\n") {
				t.Errorf("RenderGateForm(%d, %+v) does not end with a newline: %q", n, a, first)
			}
			if !strings.HasPrefix(first, fmt.Sprintf("# Design Feedback - Iteration %d\n", n)) {
				t.Errorf("RenderGateForm(%d, %+v) does not open with the iteration heading: %q", n, a, first)
			}
			if got := countLines(first, func(l string) bool { return strings.HasPrefix(l, "- Decision:") }); got != 1 {
				t.Errorf("RenderGateForm(%d, %+v) has %d \"- Decision:\" lines, want 1", n, a, got)
			}
			if !strings.Contains(first, "\n- [ ] (no impressions ticked)\n") {
				t.Errorf("RenderGateForm(%d, %+v) lacks the unticked impressions line: %q", n, a, first)
			}
		}
	}

	want := map[string]string{
		"APPROVED": "- Decision: APPROVED\n",
		"REJECTED": "- Decision: REJECTED\n",
		"":         "- Decision: ______\n",
	}
	for verdict, line := range want {
		if got := RenderGateForm(1, GateAnswer{Verdict: verdict, Note: "n", Via: "cli"}); !strings.Contains(got, line) {
			t.Errorf("verdict %q renders without %q:\n%s", verdict, line, got)
		}
	}

	multi := RenderGateForm(1, GateAnswer{Note: "  first line\nsecond line\r\nthird  ", Via: "cli"})
	if !strings.Contains(multi, "\nNotes: first line second line third\n") {
		t.Errorf("a multi-line note is not collapsed onto one Notes line:\n%s", multi)
	}
	if noNote := RenderGateForm(1, GateAnswer{Verdict: "APPROVED", Via: "cli"}); !strings.Contains(noNote, "\n## Notes\n[free-form feedback]\n") {
		t.Errorf("an answer without a note does not keep the notes placeholder:\n%s", noNote)
	}
}

func TestRenderGateForm_HeaderNamesTheDoor(t *testing.T) {
	a := GateAnswer{Verdict: "APPROVED", Note: "ship it"}
	headers := map[string]string{
		"cli":      "Answered via the af command line.",
		"chat":     "Answered via supervisor chat.",
		"web":      "Answered via web.",
		"notes":    "Answered via notes.",
		"":         "Answered via an unrecorded door.",
		"approved": "Answered via an unrecorded door.",
		"Rejected": "Answered via an unrecorded door.",
		"a:b":      "Answered via an unrecorded door.",
	}
	var body string
	for via, header := range headers {
		a.Via = via
		form := RenderGateForm(3, a)
		lines := strings.Split(form, "\n")
		if len(lines) < 3 || lines[2] != header {
			t.Errorf("via %q: header line = %q, want %q\n%s", via, at(lines, 2), header, form)
		}
		if strings.Contains(form, "Submitted via the AgentFactory web console.") {
			t.Errorf("via %q: the rendering still names the web console", via)
		}
		i := strings.Index(form, "## ")
		if i < 0 {
			t.Errorf("via %q: the rendering has no section heading:\n%q", via, form)
			continue
		}
		rest := form[i:]
		if body == "" {
			body = rest
		} else if rest != body {
			t.Errorf("via %q changes the form below the header:\n%s\nvs\n%s", via, rest, body)
		}
	}

	for _, via := range []string{"notes", "decision", "palette", "typography", "signature", "note"} {
		if form := RenderGateForm(1, GateAnswer{Via: via}); ReleasesGate(form) {
			t.Errorf("via %q makes a changes answer with no note release the gate:\n%s", via, form)
		}
	}
}

func TestReleasesGate_Table(t *testing.T) {
	cases := []struct {
		name string
		form string
		want bool
	}{
		{"ticked box", "- [x] Bold palette\n", true},
		{"ticked box upper", "- [X] Bold palette\n", true},
		{"verdict on the decision line", "- Decision: APPROVED\n", true},
		{"verdict lower case with star", "  * decision: rejected\n", true},
		{"notes label", "Notes: tighten the spacing\n", true},
		{"palette label", "palette: warm\n", true},
		{"typography label", "Typography:   serif\n", true},
		{"empty", "", false},
		{"blank template", "## Decision\n- Decision: ______\n\n## Notes\n[free-form feedback]\n", false},
		{"underscore note", "Notes: ____\n", false},
		{"bracket note", "Notes: [tbd]\n", false},
		{"bare label", "Notes:\n", false},
		{"decorative verdict off the decision line", "- Decision: ______\n  (APPROVED finalizes; REJECTED halts)\n", false},
	}
	for _, c := range cases {
		if got := ReleasesGate(c.form); got != c.want {
			t.Errorf("%s: ReleasesGate(%q) = %v, want %v", c.name, c.form, got, c.want)
		}
	}
}

func TestGateIteration_OnlyWebDesignFormPath(t *testing.T) {
	parses := map[string]int{
		".designs/822/prototype-v2/feedback-form.md":        2,
		".designs/x/prototype-v10/feedback-form.md":         10,
		"prototype-v1/feedback-form.md":                     1,
		".designs/gherkin-ui/prototype-v1/feedback-form.md": 1,
	}
	for file, want := range parses {
		got, err := GateIteration(file)
		if err != nil || got != want {
			t.Errorf("GateIteration(%q) = %d, %v; want %d", file, got, err, want)
		}
	}
	for _, file := range []string{
		".designs/x/feedback-form-v1.md",
		".designs/x/prototype-v/feedback-form.md",
		".designs/x/prototype-vx/feedback-form.md",
		".designs/x/prototypev1/feedback-form.md",
		".designs/x/xprototype-v1/feedback-form.md",
		".designs/x/prototype-v1/feedback.md",
		".designs/x/prototype-v1/feedback-form.md.bak",
		".designs/x/prototype-v1/sub/feedback-form.md",
		".designs/x/prototype-v0/feedback-form.md",
		"feedback-form.md",
		"",
	} {
		if n, err := GateIteration(file); err == nil {
			t.Errorf("GateIteration(%q) = %d, nil; want an error", file, n)
		}
	}
}

func TestRenderGateForm_VerdictWordsOnlyOnDecisionLine(t *testing.T) {
	for _, verdict := range []string{"APPROVED", "", "REJECTED"} {
		for _, note := range []string{"", "tighten the spacing"} {
			for _, via := range []string{"cli", "chat", "web"} {
				form := RenderGateForm(4, GateAnswer{Verdict: verdict, Note: note, Via: via})
				matched := 0
				for _, line := range strings.Split(form, "\n") {
					if !gateVerdictWord.MatchString(line) {
						continue
					}
					matched++
					if !strings.HasPrefix(line, "- Decision:") {
						t.Errorf("verdict %q note %q via %q: a verdict word sits off the Decision line: %q", verdict, note, via, line)
					}
				}
				if verdict == "" && matched != 0 {
					t.Errorf("a changes answer renders a verdict word:\n%s", form)
				}
				if verdict != "" && matched != 1 {
					t.Errorf("verdict %q renders the word on %d lines, want exactly the Decision line:\n%s", verdict, matched, form)
				}
			}
		}
	}
}

func TestGateVerdict_FixedSet(t *testing.T) {
	want := map[string]string{"approve": "APPROVED", "reject": "REJECTED", "changes": "", "": ""}
	for choice, verdict := range want {
		got, err := GateVerdict(choice)
		if err != nil || got != verdict {
			t.Errorf("GateVerdict(%q) = %q, %v; want %q", choice, got, err, verdict)
		}
	}
	for _, choice := range []string{"revise", "APPROVED", "Approve", "a"} {
		if _, err := GateVerdict(choice); err == nil || !strings.Contains(err.Error(), "approve, changes, reject") {
			t.Errorf("GateVerdict(%q) error = %v, want a refusal naming approve, changes, reject", choice, err)
		}
	}

	opts := GateOptions()
	keys := make([]string, 0, len(opts))
	for _, o := range opts {
		keys = append(keys, o.Key+"="+o.Label)
		if gateVerdictWord.MatchString(o.Label+o.Implication) || strings.Contains(o.Implication, ":") {
			t.Errorf("option %s carries a verdict word or a colon: %+v", o.Key, o)
		}
	}
	if got := strings.Join(keys, ","); got != "approve=Approve,changes=Request changes,reject=Reject" {
		t.Errorf("GateOptions() = %s, want approve=Approve,changes=Request changes,reject=Reject", got)
	}
	if len(opts) == 0 {
		return
	}
	opts[0].Key = "mutated"
	if GateOptions()[0].Key != "approve" {
		t.Error("GateOptions returns a shared slice; a caller's edit leaks into the next call")
	}
}

func countLines(s string, match func(string) bool) int {
	n := 0
	for _, l := range strings.Split(s, "\n") {
		if match(l) {
			n++
		}
	}
	return n
}

func at(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}
