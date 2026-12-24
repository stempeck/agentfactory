package cmd

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

// A typed raise is only as safe as its fallback: when the raise is refused the escalation must still reach
// someone who reads it, so every raise is ||-joined to a mail to an escalation target, and carries neither
// --blocking (it would hold the run) nor --json (a refused raise then exits 0 and the || never runs).
const decisionRaiseRule = "every `af decision raise` sits in a shell block, is `||`-joined to `af mail send <supervisor|manager>`, " +
	"and passes neither --blocking nor --json"

const decisionRaiseCmd = "af decision raise"

// decisionRaiseFindings applies the rule to one formula text. Findings read "<where>: <rule>: <detail>":
//
//	R1 a raise outside a fenced shell block (prose cannot carry a fallback)
//	R2 the raise command is not ended by `||` running `af mail send`
//	R3 --blocking on the raise command
//	R4 --json on the raise command
//	R5 the fallback mails someone who is not an escalation target
func decisionRaiseFindings(text string) []string {
	var findings []string
	inShell := 0
	for _, b := range fencedBlocks(text) {
		if !shellFenceLangs[b.lang] {
			continue
		}
		for off := 0; ; {
			i := strings.Index(b.body[off:], decisionRaiseCmd)
			if i < 0 {
				break
			}
			start := off + i
			inShell++
			where := fmt.Sprintf("line %d", b.line+blockLine(b.body, start))
			findings = append(findings, raiseCommandFindings(b.body, start, where)...)
			off = start + len(decisionRaiseCmd)
		}
	}
	if n := strings.Count(text, decisionRaiseCmd) - inShell; n > 0 {
		findings = append(findings, fmt.Sprintf("text: R1: %d `%s` outside a fenced shell block", n, decisionRaiseCmd))
	}
	return findings
}

func raiseCommandFindings(body string, start int, where string) []string {
	end, joiner := shellCommandEnd(body, start)
	cmd := body[start:end]
	var out []string
	if strings.Contains(cmd, "--blocking") {
		out = append(out, where+": R3: the raise passes --blocking")
	}
	if strings.Contains(cmd, "--json") {
		out = append(out, where+": R4: the raise passes --json, so a refusal exits 0 and the fallback never runs")
	}
	if joiner != "||" {
		return append(out, fmt.Sprintf("%s: R2: the raise command ends at %s, not at `|| af mail send …`", where, joiner))
	}
	target, ok := fallbackMailTarget(body[end+len("||"):])
	switch {
	case !ok:
		out = append(out, where+": R2: the raise's `||` does not run `af mail send`")
	case !slices.Contains(escalationTargets(), target):
		out = append(out, fmt.Sprintf("%s: R5: the fallback mails %q, not an escalation target %v", where, target, escalationTargets()))
	}
	return out
}

// shellCommandEnd returns where the simple command starting at i ends and what ends it. It tracks quotes,
// backslash escapes (a backslash-newline continues the command) and ${…}/$(…) groups, which is as much of
// bash as a formula's raise block uses.
func shellCommandEnd(s string, i int) (int, string) {
	inSingle, inDouble := false, false
	for i < len(s) {
		c := s[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			}
		case c == '\\':
			i += 2
			continue
		case c == '$' && i+1 < len(s) && (s[i+1] == '{' || s[i+1] == '('):
			i = skipShellGroup(s, i+1)
			continue
		case inDouble:
			if c == '"' {
				inDouble = false
			}
		case c == '\'':
			inSingle = true
		case c == '"':
			inDouble = true
		case c == '\n':
			return i, "a newline"
		case c == ';':
			return i, "`;`"
		case c == '&':
			if i+1 < len(s) && s[i+1] == '&' {
				return i, "`&&`"
			}
			return i, "`&`"
		case c == '|':
			if i+1 < len(s) && s[i+1] == '|' {
				return i, "||"
			}
			return i, "a pipe"
		}
		i++
	}
	return len(s), "the end of the block"
}

func skipShellGroup(s string, open int) int {
	closeCh := byte('}')
	if s[open] == '(' {
		closeCh = ')'
	}
	depth := 0
	for j := open; j < len(s); j++ {
		switch s[j] {
		case s[open]:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return len(s)
}

// fallbackMailTarget reads the command after a raise's `||` and returns the mailbox it mails.
func fallbackMailTarget(rest string) (string, bool) {
	rest = strings.TrimLeft(strings.ReplaceAll(rest, "\\\n", " "), " \t\n")
	rest = strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(rest, "{"), "("), " \t\n")
	rest, ok := strings.CutPrefix(rest, "af mail send ")
	if !ok {
		return "", false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", false
	}
	return strings.Trim(fields[0], `"'`), true
}

func TestShippedFormulas_DecisionRaiseKeepsMailFallback(t *testing.T) {
	entries, err := formulasFS.ReadDir(formulaEmbedDir)
	if err != nil {
		t.Fatalf("read embedded %s: %v", formulaEmbedDir, err)
	}
	raises := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".toml" {
			continue
		}
		for _, tx := range formulaShellTexts(embeddedFormula(t, e.Name())) {
			raises += strings.Count(tx.text, decisionRaiseCmd)
			for _, finding := range decisionRaiseFindings(tx.text) {
				t.Errorf("%s [%s] %s\n\t%s", e.Name(), tx.where, finding, decisionRaiseRule)
			}
		}
	}
	if raises == 0 {
		t.Fatal("no shipped formula holds `af decision raise`; fable-implement's phase-4 raise should, so the rule checked nothing")
	}

	const store = "../../.agentfactory/store/formulas"
	for _, name := range listFormulas(t, store) {
		f, err := formula.ParseFile(filepath.Join(store, name))
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, tx := range formulaShellTexts(f) {
			for _, finding := range decisionRaiseFindings(tx.text) {
				t.Errorf("store copy %s [%s] %s\n\t%s", name, tx.where, finding, decisionRaiseRule)
			}
		}
	}
}

func bashFence(body string) string { return "```bash\n" + body + "\n```\n" }

// The shipped formulas are clean, so the rule's teeth are proven here: every shape the rule exists to
// stop must be flagged, and the shapes it must allow must not be.
func TestDecisionRaiseRule_FlagsPlantedShapes(t *testing.T) {
	mustFlag := []struct {
		name  string
		text  string
		rules []string
	}{
		{"a blocking raise with no fallback (the reviewer's planted ultra-implement shape)", bashFence(
			`af decision raise --blocking --title "Unclear requirements" --question "<q>" \
  --option "a=<x>" --option "b=<y>" --excerpt "Issue: {{issue}}"`), []string{"R2", "R3"}},
		{"a blocking raise with its fallback", bashFence(
			`af decision raise --blocking --title "t" --question "q" \
  || af mail send supervisor -s "DECISION NEEDED: t" -m "q"`), []string{"R3"}},
		{"a --json raise with its fallback", bashFence(
			`af decision raise --json --title "t" --question "q" \
  || af mail send supervisor -s "DECISION NEEDED: t" -m "q"`), []string{"R4"}},
		{"a fallback to a mailbox nobody escalates to", bashFence(
			`af decision raise --title "t" --question "q" \
  || af mail send alice -s "DECISION NEEDED: t" -m "q"`), []string{"R5"}},
		{"the fallback on the next line instead of ||", bashFence(
			`af decision raise --title "t" --question "q"
af mail send supervisor -s "DECISION NEEDED: t" -m "q"`), []string{"R2"}},
		{"the fallback joined with &&", bashFence(
			`af decision raise --title "t" --question "q" && af mail send supervisor -s "DECISION NEEDED: t" -m "q"`), []string{"R2"}},
		{"the raise piped before its ||", bashFence(
			`af decision raise --title "t" --question "q" | tee raise.log || af mail send supervisor -s "DECISION NEEDED: t" -m "q"`), []string{"R2"}},
		{"a || that does not mail", bashFence(
			`af decision raise --title "t" --question "q" || echo "raise failed"`), []string{"R2"}},
		{"a raise in prose", "When the spec is silent, run `af decision raise --title t` and wait.\n", []string{"R1"}},
	}
	for _, tc := range mustFlag {
		t.Run("flags/"+tc.name, func(t *testing.T) {
			findings := decisionRaiseFindings(tc.text)
			for _, rule := range tc.rules {
				if !hasRuleFinding(findings, rule) {
					t.Errorf("rule %s did not fire (the check is blind to this shape); findings: %q", rule, findings)
				}
			}
			for _, f := range findings {
				if !slices.ContainsFunc(tc.rules, func(r string) bool { return strings.Contains(f, ": "+r+": ") }) {
					t.Errorf("unexpected finding %q; want only %v", f, tc.rules)
				}
			}
		})
	}

	mustNotFlag := []struct{ name, text string }{
		{"fable-implement's issue-carrying raise, with a --json bead read before it", "  " + strings.ReplaceAll(bashFence(
			`DESC=$(af bead show {{issue}} --json | jq -r .description 2>/dev/null)
ISSUE_URL=$(printf '%s' "$DESC" | grep -oE 'https://github[.]com/[^/ ]+/[^/ ]+/issues/[0-9]+' | head -1)
ISSUE_NUM=$(printf '%s' "$ISSUE_URL" | grep -oE '[0-9]+$')
af decision raise --title "Spec ambiguity: <short>" --question "<the specific question>" \
  --option "a=<first alternative>" --implication "a=<what choosing it implies>" \
  --excerpt "Issue: {{issue}}. See todos/fable-implement/decisions.md" ${ISSUE_NUM:+--issue "$ISSUE_NUM"} \
|| af mail send supervisor -s "DECISION NEEDED: spec ambiguity" -m "Issue: {{issue}}
Decision: <the specific question>
See todos/fable-implement/decisions.md"`), "\n", "\n  ")},
		{"a fallback to the manager", bashFence(
			`af decision raise --title "t" --question "q" || af mail send manager -s "DECISION NEEDED: t" -m "q"`)},
		{"a grouped fallback", bashFence(
			`af decision raise --title "t" --question "q" || { af mail send supervisor -s "DECISION NEEDED: t" -m "q"; }`)},
		{"a quoted || inside an argument", bashFence(
			`af decision raise --title "a || b" --question "q; or not" \
  || af mail send supervisor -s "DECISION NEEDED: t" -m "q"`)},
		{"no raise at all", bashFence(`af mail send supervisor -s "HELP: blocked" -m "q"`)},
	}
	for _, tc := range mustNotFlag {
		t.Run("allows/"+tc.name, func(t *testing.T) {
			if findings := decisionRaiseFindings(tc.text); len(findings) != 0 {
				t.Errorf("false positive on an allowed shape: %q\n%s", findings, tc.text)
			}
		})
	}
}
