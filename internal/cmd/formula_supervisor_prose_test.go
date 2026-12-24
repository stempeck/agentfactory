package cmd

import (
	"path/filepath"
	"strings"
	"testing"
)

// The supervisor is the decision facilitator, not a worker (supervisor.md.tmpl:5): it merges nothing,
// closes no issue, dispatches no conflict resolution, receives no WORK_DONE and nudges nobody. Step text
// that says otherwise sends an agent to wait on, or report to, a role that never acts on it. Escalation
// mail to the supervisor (HELP, ESCALATION, DECISION NEEDED) is the intended design and is not prose of
// this kind.
type supervisorWorkerPhrase struct{ class, phrase string }

var supervisorWorkerPhrases = []supervisorWorkerPhrase{
	{"A (closes the issue)", "the supervisor will close it"},
	{"A (closes the issue)", "the supervisor closes it"},
	{"A/C (conflict-resolution retries)", "this enables conflict-resolution retries"},
	{"B (duty list)", "the supervisor will:"},
	{"C (dispatches conflict resolution)", "if the supervisor needs conflict resolution"},
	{"C (dispatches conflict resolution)", "conflict resolution to a fresh agent"},
	{"C (dispatches conflict resolution)", "supervisor dispatches fresh agents"},
	{"D (WORK_DONE recipient)", "mails work_done to the supervisor"},
	{"D (WORK_DONE recipient)", "the supervisor knows you're done"},
	{"D (WORK_DONE recipient)", "supervisor notified via work_done"},
	{"D (WORK_DONE recipient)", "work_done mails go to the supervisor"},
	{"F/H (handles the rest)", "supervisor handles the rest"},
	{"G (merges)", "supervisor merges"},
	{"I (reviews the PR)", "supervisor reviews the pr"},
	{"nudges (the watchdog nudges)", "supervisor nudges"},
	{"nudges (the watchdog nudges)", "nudge from the supervisor"},
	{"sling (never slung)", "--agent supervisor"},
}

// supervisorWorkerProse matches case-insensitively over whitespace-collapsed text, because the same
// sentence is wrapped at different columns in different formulas.
func supervisorWorkerProse(text string) []supervisorWorkerPhrase {
	norm := strings.Join(strings.Fields(strings.ToLower(strings.ReplaceAll(text, "’", "'"))), " ")
	var hits []supervisorWorkerPhrase
	for _, p := range supervisorWorkerPhrases {
		if strings.Contains(norm, p.phrase) {
			hits = append(hits, p)
		}
	}
	return hits
}

// Only step-level text is scanned. A formula's top-level description is rendered into its deployed
// identity, so correcting it moves a hook-guarded CLAUDE.md with it; the drift test keeps the store
// copy byte-equal to this embedded one.
func TestShippedFormulas_NoSupervisorWorkerProse(t *testing.T) {
	entries, err := formulasFS.ReadDir(formulaEmbedDir)
	if err != nil {
		t.Fatalf("read embedded %s: %v", formulaEmbedDir, err)
	}
	scanned := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".toml" {
			continue
		}
		for _, tx := range formulaShellTexts(embeddedFormula(t, e.Name())) {
			if tx.where == "(formula description)" {
				continue
			}
			scanned++
			for _, hit := range supervisorWorkerProse(tx.text) {
				t.Errorf("%s:%s: %q — class %s gives the supervisor a worker's task; name the actor that performs it "+
					"(the operator merges, the PR's Resolves line closes the issue, `af done` mails WORK_DONE to the "+
					"dispatcher) or delete the promise", e.Name(), strings.TrimPrefix(tx.where, "step "), hit.phrase, hit.class)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("no formula step text was scanned")
	}
}

func TestSupervisorWorkerProse_CheckerShapes(t *testing.T) {
	for _, text := range []string{
		"**Note:** Do NOT close the issue. The Supervisor will close it after successful\nmerge.",
		"After a successful merge the Supervisor closes it, unless the PR's `Resolves` line names a GitHub issue.",
		"This enables conflict-resolution retries without reopening closed issues.",
		"After `af done` the Supervisor will:\n1. Review and merge your PR",
		"If the Supervisor needs conflict resolution, it will dispatch a fresh agent.",
		"3. Hand any conflict resolution to a fresh agent",
		"`af done` closes the current formula step and mails WORK_DONE\nto the Supervisor and cleans up the checkpoint.",
		"Your PR is open and the Supervisor knows\nyou're done.",
		"**Exit criteria:** Fixes on the PR branch, Supervisor notified\nvia WORK_DONE, agent done.",
		"note that their WORK_DONE mails go to the supervisor, not here.",
		"You are done; supervisor handles the rest.",
		"the PR IS the review workflow (Supervisor\nreviews the PR).",
		"Between questions, sit idle. If the Supervisor nudges you, respond: 'Standing by'.",
		"If you receive a nudge from the Supervisor asking about your status, respond:",
		"af sling --agent supervisor \"triage the queue\"",
	} {
		if len(supervisorWorkerProse(text)) == 0 {
			t.Errorf("the checker is blind to supervisor-as-worker prose:\n%s", text)
		}
	}

	for _, text := range []string{
		`af mail send supervisor -s "HELP: blocked on review" -m "{{issue}}"`,
		`|| af mail send supervisor -s "DECISION NEEDED: spec ambiguity" -m "Issue: {{issue}}"`,
		"| Big fix (>1 hour) | File bead, notify Supervisor, proceed with your work |",
		"Mail Supervisor for help, mark yourself stuck.",
		"Supervisor notified.",
		"**3. Mail the same notes to the Supervisor, bead or not.**",
		"On the last step, `af done` mails WORK_DONE to the dispatcher.",
		"If the Manager needs conflict resolution, it will dispatch a fresh agent.",
		"the operator merges; the PR's `Resolves` line closes the issue.",
	} {
		if hits := supervisorWorkerProse(text); len(hits) != 0 {
			t.Errorf("the checker flags legitimate escalation or non-supervisor wording %v:\n%s", hits, text)
		}
	}
}
