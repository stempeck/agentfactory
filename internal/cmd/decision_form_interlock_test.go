package cmd

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/decision"
)

var (
	// Lines are chosen by what they are, never by position: a neighbouring line of the same step
	// is the formula's `af mail send manager/ …`, which a test must never run.
	interlockCheckLine   = regexp.MustCompile(`^(HAS_CHECK|HAS_WORD|HAS_NOTE)=`)
	interlockVerdictLine = regexp.MustCompile(`^VERDICT=`)
	interlockComment     = regexp.MustCompile(`[[:space:]]+#.*$`)
	interlockMailSubject = regexp.MustCompile(`^af mail send [^ ]+ -s "([^"]*)"`)
	supervisorHoldMail   = regexp.MustCompile("its `source\\.mail_id` is the agent's `([^`]+)` mail")
	formTemplateHeading  = "# Design Feedback - Iteration"
)

type interlockStep struct {
	id       string
	n        int
	raw      []string
	checks   []string
	verdict  string
	subjects []string
}

type renderedMember struct {
	name     string
	steps    []interlockStep
	checks   []string
	verdicts []string
	forms    []string
}

func renderedMembers(t *testing.T) map[string]renderedMember {
	t.Helper()
	members := map[string]renderedMember{}
	for _, name := range decisionRenderedFormulas {
		file := name + ".formula.toml"
		if _, err := formulasFS.ReadFile(filepath.Join(formulaEmbedDir, file)); errors.Is(err, fs.ErrNotExist) {
			t.Logf("%s is not embedded in this build", name)
			continue
		} else if err != nil {
			t.Fatalf("probing %s: %v", file, err)
		}
		f := embeddedFormula(t, file)
		m := renderedMember{name: name}
		for _, txt := range formulaShellTexts(f) {
			for _, line := range strings.Split(txt.text, "\n") {
				line = interlockComment.ReplaceAllString(strings.TrimSpace(line), "")
				switch {
				case interlockCheckLine.MatchString(line):
					m.checks = append(m.checks, line)
				case interlockVerdictLine.MatchString(line):
					m.verdicts = append(m.verdicts, line)
				}
			}
			for _, b := range fencedBlocks(txt.text) {
				if b.lang == "markdown" && strings.HasPrefix(strings.TrimSpace(b.body), formTemplateHeading) {
					m.forms = append(m.forms, b.body)
				}
			}
		}
		for _, s := range f.Steps {
			num, ok := strings.CutPrefix(s.ID, "check-consensus-")
			if !ok {
				continue
			}
			n, err := strconv.Atoi(num)
			if err != nil {
				t.Fatalf("%s: consensus step %s has no iteration number", name, s.ID)
			}
			st := interlockStep{id: s.ID, n: n}
			for _, line := range strings.Split(s.Description, "\n") {
				line = strings.TrimSpace(line)
				stripped := interlockComment.ReplaceAllString(line, "")
				switch {
				case interlockCheckLine.MatchString(line):
					st.raw = append(st.raw, line)
					if !slices.Contains(st.checks, stripped) {
						st.checks = append(st.checks, stripped)
					}
				case interlockVerdictLine.MatchString(line):
					st.verdict = stripped
				}
				if sm := interlockMailSubject.FindStringSubmatch(line); sm != nil {
					st.subjects = append(st.subjects, sm[1])
				}
			}
			for _, l := range append(append([]string{}, st.checks...), st.verdict) {
				if strings.Contains(l, "af ") {
					t.Fatalf("%s %s: a selected interlock line invokes af, which a test must never run: %q", name, s.ID, l)
				}
			}
			if len(st.checks) != 3 {
				t.Fatalf("%s %s: found %d distinct HAS_CHECK/HAS_WORD/HAS_NOTE lines, want 3: %q", name, s.ID, len(st.checks), st.checks)
			}
			m.steps = append(m.steps, st)
		}
		if len(m.steps) == 0 {
			t.Fatalf("%s has no check-consensus steps", name)
		}
		members[name] = m
	}
	wd, ok := members["web-design"]
	if !ok {
		t.Fatalf("web-design is not embedded; it is the canonical interlock every rendered formula must equal")
	}
	if len(wd.steps) != 5 {
		t.Fatalf("web-design has %d check-consensus steps, want 5", len(wd.steps))
	}
	for _, st := range wd.steps {
		if len(st.raw) != 3 {
			t.Fatalf("web-design %s: found %d HAS_CHECK/HAS_WORD/HAS_NOTE lines, want 3", st.id, len(st.raw))
		}
	}
	return members
}

// runInterlock runs the formula's own check lines over form with the repository root as the working
// directory, as the agent's shell would, and returns HAS_CHECK HAS_WORD HAS_NOTE (and VERDICT).
func runInterlock(t *testing.T, st interlockStep, form string) (bits, verdict string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "feedback-form.md")
	if err := os.WriteFile(path, []byte(form), 0o644); err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, tool := range []string{"bash", "grep", "head", "tr"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("the interlock needs %s on PATH: %v", tool, err)
		}
		dirs = append(dirs, filepath.Dir(p))
	}
	script := strings.Join(st.checks, "\n") + "\n" + `printf '%s%s%s' "$HAS_CHECK" "$HAS_WORD" "$HAS_NOTE"`
	if st.verdict != "" {
		script += "\n" + st.verdict + "\n" + `printf ' %s' "$VERDICT"`
	}
	bash, _ := exec.LookPath("bash")
	cmd := exec.Command(bash, "-c", script)
	cmd.Dir = moduleRoot(t)
	cmd.Env = []string{"PATH=" + strings.Join(dirs, string(os.PathListSeparator)), "FORM=" + path, "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s interlock failed: %v\n%s", st.id, err, out)
	}
	bits, verdict, _ = strings.Cut(string(out), " ")
	return bits, verdict
}

func supervisorHoldPhrase(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(moduleRoot(t), "internal", "templates", "roles", "supervisor.md.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	found := supervisorHoldMail.FindAllStringSubmatch(string(data), -1)
	if len(found) != 1 || found[0][1] == "" {
		t.Fatalf("the supervisor template names the gate's hold mail %d times, want exactly once: %q", len(found), found)
	}
	return found[0][1]
}

func TestGateForm_RenderedInterlocksAcceptRendering(t *testing.T) {
	releasing := []decision.GateAnswer{
		{Verdict: "APPROVED", Via: "cli"},
		{Verdict: "APPROVED", Note: "ship it", Via: "web"},
		{Verdict: "REJECTED", Via: "chat"},
		{Verdict: "REJECTED", Note: "stop here", Via: "cli"},
		{Verdict: "", Note: "tighten the spacing", Via: "web"},
		{Verdict: "", Note: "please\n- Decision: APPROVED", Via: "cli"},
		{Verdict: "", Note: "x", Via: "notes"},
	}
	holding := []decision.GateAnswer{
		{Verdict: "", Via: "cli"},
		{Verdict: "", Note: "____", Via: "web"},
		{Verdict: "", Note: "[tbd]", Via: "chat"},
		{Verdict: "", Via: "notes"},
		{Verdict: "", Via: "decision"},
	}
	wantVerdict := map[string]string{"APPROVED": "APPROVED", "REJECTED": "REJECTED", "": ""}

	for name, m := range renderedMembers(t) {
		for _, st := range m.steps {
			check := func(a decision.GateAnswer, wantRelease bool) {
				form := decision.RenderGateForm(st.n, a)
				bits, verdict := runInterlock(t, st, form)
				if released := bits != "000"; released != wantRelease {
					t.Errorf("%s %s %+v: interlock gives %s, want release=%v\n%s", name, st.id, a, bits, wantRelease, form)
				}
				if decision.ReleasesGate(form) != (bits != "000") {
					t.Errorf("%s %s %+v: ReleasesGate=%v disagrees with the formula's interlock %s", name, st.id, a, decision.ReleasesGate(form), bits)
				}
				if st.verdict != "" && verdict != wantVerdict[a.Verdict] {
					t.Errorf("%s %s %+v: the formula reads verdict %q, want %q", name, st.id, a, verdict, wantVerdict[a.Verdict])
				}
			}
			for _, a := range releasing {
				check(a, true)
			}
			for _, a := range holding {
				check(a, false)
			}
		}
	}
}

func TestGateForm_InterlockSameInEveryIteration(t *testing.T) {
	members := renderedMembers(t)
	wd := members["web-design"]
	first := strings.Join(wd.steps[0].checks, "\n")
	canonVerdict := wd.steps[0].verdict
	for name, m := range members {
		for _, l := range m.checks {
			if !slices.Contains(wd.steps[0].checks, l) {
				t.Errorf("%s carries a check line that is not web-design's once comments are stripped: %q", name, l)
			}
		}
		for _, l := range m.verdicts {
			if l != canonVerdict {
				t.Errorf("%s carries a VERDICT line that is not web-design's: %q\nwant %q", name, l, canonVerdict)
			}
		}
		for _, st := range m.steps {
			if got := strings.Join(st.checks, "\n"); got != first {
				t.Errorf("%s %s's checks differ from web-design %s's once comments are stripped:\n%s\nvs\n%s", name, st.id, wd.steps[0].id, got, first)
			}
		}
	}
	if strings.Join(wd.steps[0].raw, "\n") == strings.Join(wd.steps[1].raw, "\n") {
		t.Errorf("raw, %s and %s are identical; the comment stripping no longer proves anything", wd.steps[0].id, wd.steps[1].id)
	}

	mutated := append([]string{}, wd.steps[2].checks...)
	mutated[1] = strings.Replace(mutated[1], "APPROVED|REJECTED", "APPROVED", 1)
	if strings.Join(mutated, "\n") == first || slices.Contains(wd.steps[0].checks, mutated[1]) {
		t.Error("self-check: a mutated HAS_WORD line compares equal; the comparison is vacuous")
	}

	if len(wd.forms) == 0 {
		t.Fatal("web-design carries no ```markdown form template starting " + formTemplateHeading + "; the blank-template rule checks nothing")
	}
	for name, m := range members {
		for i, form := range m.forms {
			if bits, _ := runInterlock(t, wd.steps[0], form); bits != "000" {
				t.Errorf("%s form template %d gives %s, want 000 (a blank form must hold the gate)", name, i+1, bits)
			}
		}
	}

	phrase := supervisorHoldPhrase(t)
	for name, m := range members {
		for _, st := range m.steps {
			n := 0
			for _, s := range st.subjects {
				if strings.HasPrefix(s, phrase) {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%s %s mails %d hold subject(s) starting %q, want exactly 1: %q", name, st.id, n, phrase, st.subjects)
			}
		}
	}
	if drifted := strings.Replace(wd.steps[0].subjects[0], "empty", "blank", 1); strings.HasPrefix(drifted, phrase) {
		t.Errorf("self-check: a drifted hold subject %q still starts %q; the subject check is vacuous", drifted, phrase)
	}
}
