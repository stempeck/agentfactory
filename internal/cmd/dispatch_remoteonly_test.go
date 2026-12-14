package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

type rdpBranchMail struct {
	root, recipient, workflow, itemKey, lastPhase string
	notRun                                        []string
	withStore                                     bool
	eventsAtSend                                  int
}

// rdpRecordBranchMail swaps sendBranchDeliveredMail to a recorder that also counts the events
// already logged under root when it is called, so a test can prove the event follows the mail.
func rdpRecordBranchMail(t *testing.T, root string, mails *[]rdpBranchMail, ops *[]string, err error) {
	t.Helper()
	orig := sendBranchDeliveredMail
	sendBranchDeliveredMail = func(_ context.Context, store issuestore.Store, r, recipient, workflow, itemKey, lastPhase string, notRun []string) error {
		*ops = append(*ops, "mail")
		*mails = append(*mails, rdpBranchMail{r, recipient, workflow, itemKey, lastPhase,
			append([]string(nil), notRun...), store != nil, len(remoteonlyEventsSince(root, time.Time{}))})
		return err
	}
	t.Cleanup(func() { sendBranchDeliveredMail = orig })
}

type rdpFinishRig struct {
	root          string
	cfg           *config.DispatchConfig
	state         dispatchState
	stats         *dispatchCycleStats
	ops           []string
	mails         []rdpBranchMail
	completeMails []string
	stalls        []stallMailCall
	edits         []labelEdit
	keyAtEdit     []bool
	stdout        string
	stderr        string
}

// rdpFinish drives one handleWorkflowItem call for a soldesign-engineer instance that closed
// inside the tick's on-interval with zero linked PRs, the next phase consuming a PR.
func rdpFinish(t *testing.T, mailErr error, dryRun bool) *rdpFinishRig {
	return rdpFinishLabelled(t, mailErr, dryRun, "feature-workflow")
}

func rdpFinishLabelled(t *testing.T, mailErr error, dryRun bool, workflowLabel string) *rdpFinishRig {
	t.Helper()
	r := &rdpFinishRig{root: roFactory(t)}
	roEnter(t, r.root)
	fake, store := setupHermeticSessions(t)
	store.SetClock(func() time.Time { return rdpClosedAt })
	epic := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
	r.cfg = featureWorkflowDualSourceFullCfg()
	r.cfg.Workflows[0].Label = workflowLabel
	r.state = seedStallState(t, r.root, map[string]dispatchEntry{stallKey: {
		Agent: "eng", ItemURL: "https://github.com/owner/repo/issues/7", Source: "issue",
		Workflow: workflowLabel, Phase: "soldesign-engineer",
		PhaseInstanceID: epic.ID, PhaseDispatchedAt: rdpClosedAt.Add(-2 * time.Hour),
	}})
	stubLinkedPRs(t, []int{})
	r.stats = &dispatchCycleStats{start: time.Now(), onIntervals: rdpCovering()}

	origEdit := editItemLabels
	editItemLabels = func(repo string, number int, source string, add, remove []string) error {
		r.ops = append(r.ops, "labels")
		_, still := loadDispatchState(r.root).Dispatched[stallKey]
		r.keyAtEdit = append(r.keyAtEdit, still)
		r.edits = append(r.edits, labelEdit{repo, number, source, append([]string(nil), add...), append([]string(nil), remove...)})
		return nil
	}
	t.Cleanup(func() { editItemLabels = origEdit })
	rdpRecordBranchMail(t, r.root, &r.mails, &r.ops, mailErr)
	recordWorkflowMail(t, &r.completeMails)
	recordStallMail(t, &r.stalls, nil)
	if dryRun {
		setDispatchDryRun(t)
	}

	cmd, out, errBuf := phase3Cmd()
	item := ghItem{Number: 7, URL: "https://github.com/owner/repo/issues/7",
		Labels: labels("agentic", workflowLabel, "soldesign-engineer")}
	handleWorkflowItem(cmd, r.root, fake, &r.state, r.stats, r.cfg, "owner/repo", item, "issue", &r.cfg.Workflows[0])
	r.stdout, r.stderr = out.String(), errBuf.String()
	return r
}

func TestDispatch_BranchDeliveredFinishesWorkflow(t *testing.T) {
	t.Run("finishes: mail, state delete and save, label edit, complete line, event", func(t *testing.T) {
		r := rdpFinish(t, nil, false)

		if len(r.mails) != 1 {
			t.Fatalf("branch-delivered mails = %+v, want exactly one (stderr=%q)", r.mails, r.stderr)
		}
		m := r.mails[0]
		if m.root != r.root || m.recipient != "manager" || m.workflow != "feature-workflow" || m.itemKey != stallKey ||
			m.lastPhase != "soldesign-engineer" || !equalStrs(m.notRun, []string{"pr-review", "pr-iterate"}) {
			t.Errorf("mail = %+v, want root %q, manager, feature-workflow, %s, last soldesign-engineer, not run [pr-review pr-iterate]",
				m, r.root, stallKey)
		}
		if !m.withStore {
			t.Error("the mail was filed without the tick's store")
		}
		if m.eventsAtSend != 0 {
			t.Errorf("%d event(s) were logged before the mail was sent; the event follows a sent mail", m.eventsAtSend)
		}
		if len(r.completeMails) != 0 {
			t.Errorf("sendWorkflowCompleteMail calls = %q, want none: a branch-delivered finish files its own mail", r.completeMails)
		}
		if !equalStrs(r.ops, []string{"mail", "labels"}) {
			t.Errorf("op order = %q, want [mail labels]", r.ops)
		}
		if len(r.keyAtEdit) != 1 || r.keyAtEdit[0] {
			t.Errorf("record on disk at the label edit = %v, want it already deleted and saved (#413 CRIT-1)", r.keyAtEdit)
		}
		wantEdit := labelEdit{"owner/repo", 7, "issue", nil, []string{"soldesign-engineer", "agentic"}}
		if len(r.edits) != 1 || r.edits[0].repo != wantEdit.repo || r.edits[0].number != wantEdit.number ||
			r.edits[0].source != wantEdit.source || len(r.edits[0].add) != 0 || !equalStrs(r.edits[0].remove, wantEdit.remove) {
			t.Errorf("label edits = %+v, want one %+v", r.edits, wantEdit)
		}
		if _, ok := r.state.Dispatched[stallKey]; ok {
			t.Error("the record survived in memory")
		}
		if _, ok := loadDispatchState(r.root).Dispatched[stallKey]; ok {
			t.Error("the record survived on disk")
		}
		wantLine := `complete owner/repo#7: workflow "feature-workflow" finished (removed "soldesign-engineer" + "agentic")` + "\n"
		if !strings.Contains(r.stdout, wantLine) {
			t.Errorf("stdout = %q, want %q", r.stdout, wantLine)
		}
		if r.stats.dispatched != 1 || r.stats.errors != 0 {
			t.Errorf("stats dispatched=%d errors=%d, want 1 and 0", r.stats.dispatched, r.stats.errors)
		}
		if len(r.stalls) != 0 || strings.Contains(r.stderr, "stall") {
			t.Errorf("stall mails %+v, stderr %q: a branch-delivered finish is not a stall", r.stalls, r.stderr)
		}

		raw, err := os.ReadFile(roEventsPath(r.root))
		if err != nil {
			t.Fatalf("events log: %v", err)
		}
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		wantTail := " workflow owner/repo#7 feature-workflow ended-after soldesign-engineer not-run pr-review,pr-iterate"
		if len(lines) != 1 || !strings.HasSuffix(lines[0], wantTail) {
			t.Errorf("events log lines = %q, want one line ending %q", lines, wantTail)
		}
		events := remoteonlyEventsSince(r.root, time.Time{})
		if len(events) != 1 || events[0].Kind != remoteonlyEventWorkflow ||
			!equalStrs(events[0].Fields, []string{stallKey, "feature-workflow", "soldesign-engineer", "pr-review,pr-iterate"}) {
			t.Errorf("events = %+v, want one workflow event [owner/repo#7 feature-workflow soldesign-engineer pr-review,pr-iterate]", events)
		}
	})

	t.Run("a failed branch-delivered mail stalls and changes nothing", func(t *testing.T) {
		r := rdpFinish(t, errors.New("store down"), false)

		if len(r.mails) != 1 {
			t.Fatalf("branch-delivered mails = %+v, want one attempt", r.mails)
		}
		wantReason := `workflow "feature-workflow" completion mail failed: store down`
		if !strings.Contains(r.stderr, "stall owner/repo#7: "+wantReason) {
			t.Errorf("stderr = %q, want the stall %q", r.stderr, wantReason)
		}
		if len(r.stalls) != 1 || r.stalls[0].reason != wantReason {
			t.Errorf("stall mails = %+v, want one with reason %q", r.stalls, wantReason)
		}
		if _, ok := r.state.Dispatched[stallKey]; !ok {
			t.Error("the record was dropped after a failed mail")
		}
		if _, ok := loadDispatchState(r.root).Dispatched[stallKey]; !ok {
			t.Error("the record was dropped on disk after a failed mail")
		}
		if len(r.edits) != 0 {
			t.Errorf("label edits = %+v, want none after a failed mail", r.edits)
		}
		if events := remoteonlyEventsSince(r.root, time.Time{}); len(events) != 0 {
			t.Errorf("events = %+v, want none after a failed mail", events)
		}
		if strings.Contains(r.stdout, "complete ") || r.stats.dispatched != 0 {
			t.Errorf("stdout %q, dispatched %d: a failed mail finishes nothing", r.stdout, r.stats.dispatched)
		}
		if len(r.completeMails) != 0 {
			t.Errorf("sendWorkflowCompleteMail calls = %q, want none", r.completeMails)
		}
	})

	t.Run("a dry run prints the finish and touches nothing", func(t *testing.T) {
		r := rdpFinish(t, nil, true)

		wantLine := `would complete owner/repo#7: workflow "feature-workflow" remove "soldesign-engineer" + "agentic"` + "\n"
		if !strings.Contains(r.stdout, wantLine) {
			t.Errorf("stdout = %q, want %q", r.stdout, wantLine)
		}
		if len(r.mails) != 0 || len(r.completeMails) != 0 {
			t.Errorf("mails branch=%+v complete=%q, want none on a dry run", r.mails, r.completeMails)
		}
		if events := remoteonlyEventsSince(r.root, time.Time{}); len(events) != 0 {
			t.Errorf("events = %+v, want none on a dry run", events)
		}
		if len(r.edits) != 0 {
			t.Errorf("label edits = %+v, want none on a dry run", r.edits)
		}
		if _, ok := loadDispatchState(r.root).Dispatched[stallKey]; !ok {
			t.Error("a dry run dropped the record on disk")
		}
	})

	t.Run("a workflow label holding a space still finishes and reports the refused event", func(t *testing.T) {
		r := rdpFinishLabelled(t, nil, false, "feature workflow")

		if len(r.mails) != 1 || r.mails[0].workflow != "feature workflow" {
			t.Fatalf("branch-delivered mails = %+v, want one for workflow %q (stderr=%q)", r.mails, "feature workflow", r.stderr)
		}
		wantLine := `complete owner/repo#7: workflow "feature workflow" finished (removed "soldesign-engineer" + "agentic")` + "\n"
		if !strings.Contains(r.stdout, wantLine) {
			t.Errorf("stdout = %q, want %q: the event's error never fails the finish (B2-10)", r.stdout, wantLine)
		}
		if _, ok := loadDispatchState(r.root).Dispatched[stallKey]; ok {
			t.Error("the record survived on disk")
		}
		if len(r.edits) != 1 {
			t.Errorf("label edits = %+v, want one", r.edits)
		}
		if r.stats.dispatched != 1 {
			t.Errorf("stats dispatched=%d, want 1", r.stats.dispatched)
		}
		if !strings.Contains(r.stderr, "feature workflow") || strings.Contains(r.stderr, "stall") {
			t.Errorf("stderr = %q, want a non-stall line naming the refused event field %q", r.stderr, "feature workflow")
		}
		if _, err := os.Stat(roEventsPath(r.root)); !os.IsNotExist(err) {
			t.Errorf("events log stat err = %v, want no events file: the writer refuses a spaced field", err)
		}
	})

	t.Run("the mail body names the last phase run and the phases not run", func(t *testing.T) {
		got := branchDeliveredWorkflowBody("feature-workflow", stallKey, "soldesign-engineer", []string{"pr-review", "pr-iterate"})
		want := `Workflow "feature-workflow" finished on a branch for owner/repo#7: remote-only delivery was on when phase ` +
			`"soldesign-engineer" completed, so no pull request was opened. Phases not run: pr-review, pr-iterate.`
		if got != want {
			t.Errorf("branchDeliveredWorkflowBody = %q, want %q (D28)", got, want)
		}
	})
}

// rdpTickFactory is a temp factory whose dispatch.json runs the two-phase dual-source feature
// workflow, with issue #7 at soldesign-engineer and its instance closed at closedAt.
func rdpTickFactory(t *testing.T, closedAt time.Time) string {
	t.Helper()
	root, _ := rdpTickFactoryMapped(t, closedAt,
		`{"labels":["soldesign-engineer"],"source":"issue","agent":"af610-patrol"},`+
			`{"labels":["pr-review"],"source":"issue","agent":"af610-pm"},`+
			`{"labels":["pr-review"],"source":"pr","agent":"af610-pm"}`)
	return root
}

const (
	rdpPRReviewFormulaTOML = `formula = "rdp-pr-review-formula"
type = "workflow"
version = 1

[inputs.pr_uri]
description = "Pull request to review"
type = "string"
required = true

[[steps]]
id = "review"
title = "review {{pr_uri}}"
`
	rdpBrokenFormulaTOML = `formula = "rdp-broken-formula"
[inputs.pr_uri
`
)

// rdpTickFactoryMapped is rdpTickFactory with the workflow's mappings given. Beside the cron
// fixture's agents it registers rdp-reviewer, whose formula takes a pull request, and
// rdp-broken-reviewer, whose formula does not parse. HOME is a temp dir because FindFormulaFile
// falls back to $HOME's store, where a real formula of the same name would answer instead.
func rdpTickFactoryMapped(t *testing.T, closedAt time.Time, mappings string) (string, *memstore.Store) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(setupCronFactory(t))
	if err != nil {
		t.Fatal(err)
	}
	roEnter(t, root)
	rdpAddReviewerAgents(t, root)
	writeDispatchJSON(t, root, `{"repos":["owner/repo"],"trigger_label":"agentic","notify_on_complete":"manager",`+
		`"mappings":[`+mappings+`],`+
		`"workflows":[{"label":"feature-workflow","phases":["soldesign-engineer","pr-review"]}]}`)
	origAuth := checkGHAuth
	checkGHAuth = func() error { return nil }
	t.Cleanup(func() { checkGHAuth = origAuth })
	gh := fakeGHForDispatch(t)
	if err := os.WriteFile(filepath.Join(gh, "issues.json"), []byte(`[{"number":7,"title":"t",`+
		`"url":"https://github.com/owner/repo/issues/7","labels":[{"name":"agentic"},{"name":"feature-workflow"},`+
		`{"name":"soldesign-engineer"}]}]`), 0o644); err != nil {
		t.Fatal(err)
	}

	store := installMemStore(t)
	store.SetClock(func() time.Time { return closedAt })
	epic := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
	seedStallState(t, root, map[string]dispatchEntry{stallKey: {
		Agent: "af610-patrol", ItemURL: "https://github.com/owner/repo/issues/7", Source: "issue",
		Workflow: "feature-workflow", Phase: "soldesign-engineer",
		PhaseInstanceID: epic.ID, PhaseDispatchedAt: closedAt.Add(-time.Hour),
	}})
	stubLinkedPRs(t, []int{})
	return root, store
}

func rdpAddReviewerAgents(t *testing.T, root string) {
	t.Helper()
	agents, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		t.Fatal(err)
	}
	agents.Agents["rdp-reviewer"] = config.AgentEntry{Type: "autonomous", Description: "r", Formula: "rdp-pr-review-formula"}
	agents.Agents["rdp-broken-reviewer"] = config.AgentEntry{Type: "autonomous", Description: "b", Formula: "rdp-broken-formula"}
	if err := config.SaveAgentConfig(config.AgentsConfigPath(root), agents); err != nil {
		t.Fatal(err)
	}
	review := filepath.Join(config.FormulasDir(root), "rdp-pr-review-formula.formula.toml")
	broken := filepath.Join(config.FormulasDir(root), "rdp-broken-formula.formula.toml")
	writeFixtureFile(t, review, rdpPRReviewFormulaTOML)
	writeFixtureFile(t, broken, rdpBrokenFormulaTOML)
	f, err := formula.ParseFile(review)
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if _, ok := f.Inputs["pr_uri"]; !ok {
		t.Fatalf("fixture: %s declares no pr_uri input", review)
	}
	if _, err := formula.ParseFile(broken); err == nil {
		t.Fatalf("fixture: %s parses; it must not", broken)
	}
}

func TestDispatch_RemoteonlyNoToggleLogUsesStateAtTick(t *testing.T) {
	now := time.Now().UTC()
	longAgo := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		state     string // "" leaves the state file absent
		log       []string
		closedAt  time.Time
		delivered bool
	}{
		{"on with no toggle log reaches back with no lower edge", "on", nil, longAgo, true},
		{"on with no toggle log covers a close just before the tick", "on", nil, now.Add(-time.Minute), true},
		{"on with a toggle log holding no on line", "on", []string{roLogLine(now.Add(-2*time.Hour), "operator", "off")}, longAgo, true},
		{"on with no toggle log ends at the tick", "on", nil, now.Add(time.Hour), false},
		{"absent with no toggle log", "", nil, now.Add(-time.Minute), false},
		{"off with no toggle log", "off", nil, now.Add(-time.Minute), false},
		{"off with a toggle log holding no on line", "off", []string{roLogLine(now.Add(-2*time.Hour), "operator", "off")}, now.Add(-time.Minute), false},
		{"on with a logged interval covering the close", "on", []string{roLogLine(now.Add(-time.Hour), "operator", "on")}, now.Add(-30 * time.Minute), true},
		{"on with a logged interval is not widened by the state", "on", []string{
			roLogLine(now.Add(-3*time.Hour), "operator", "on"), roLogLine(now.Add(-2*time.Hour), "operator", "off"),
		}, longAgo, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := rdpTickFactory(t, tc.closedAt)
			if tc.state != "" {
				roWriteState(t, root, tc.state)
			}
			if tc.log != nil {
				roWriteLines(t, roLogPath(root), tc.log...)
			}
			var mails []rdpBranchMail
			var ops, completeMails []string
			var stalls []stallMailCall
			var edits []labelEdit
			rdpRecordBranchMail(t, root, &mails, &ops, nil)
			recordWorkflowMail(t, &completeMails)
			recordStallMail(t, &stalls, nil)
			recordLabelEdits(t, &edits)

			cmd, out, errBuf := phase3Cmd()
			if err := runDispatch(cmd, nil); err != nil {
				t.Fatalf("runDispatch: %v\nstderr=%s", err, errBuf.String())
			}
			_, kept := loadDispatchState(root).Dispatched[stallKey]

			if tc.delivered {
				if len(mails) != 1 || mails[0].lastPhase != "soldesign-engineer" || !equalStrs(mails[0].notRun, []string{"pr-review"}) {
					t.Fatalf("branch-delivered mails = %+v, want one naming soldesign-engineer and not-run [pr-review]\nstdout=%s\nstderr=%s",
						mails, out.String(), errBuf.String())
				}
				if len(stalls) != 0 || kept {
					t.Errorf("stall mails %+v, record kept %v: a branch-delivered finish neither stalls nor keeps the record", stalls, kept)
				}
				if len(completeMails) != 0 {
					t.Errorf("sendWorkflowCompleteMail calls = %q, want none", completeMails)
				}
				return
			}
			if len(mails) != 0 {
				t.Errorf("branch-delivered mails = %+v, want none", mails)
			}
			want := fmt.Sprintf("workflow %q %s", "feature-workflow", rdpHandoffReason(0))
			if len(stalls) != 1 || stalls[0].reason != want {
				t.Errorf("stall mails = %+v, want one with reason %q\nstderr=%s", stalls, want, errBuf.String())
			}
			if !kept || len(edits) != 0 {
				t.Errorf("record kept %v, label edits %+v: a stall keeps the record and edits no label", kept, edits)
			}
		})
	}
}

// rdpNoTwinMappings routes pr-review for issues only, so no `source: pr` twin marks the phase as
// consuming a pull request; only nextAgent's formula can.
func rdpNoTwinMappings(nextAgent string) string {
	return `{"labels":["soldesign-engineer"],"source":"issue","agent":"af610-patrol"},` +
		`{"labels":["pr-review"],"source":"issue","agent":"` + nextAgent + `"}`
}

type rdpTickResult struct {
	mails          []rdpBranchMail
	completeMails  []string
	stalls         []stallMailCall
	edits          []labelEdit
	slung          []string
	linkedPRCalls  *int
	record         dispatchEntry
	kept           bool
	stdout, stderr string
}

// rdpNoTwinTick runs one dispatch tick over the no-twin workflow with nextAgent behind pr-review.
// The soldesign-engineer instance closed at closedAt; remote-only delivery was turned on at onAt,
// and a zero onAt leaves it off.
func rdpNoTwinTick(t *testing.T, nextAgent string, onAt, closedAt time.Time, linkedPRs func(n int) ([]int, error)) *rdpTickResult {
	t.Helper()
	root, store := rdpTickFactoryMapped(t, closedAt, rdpNoTwinMappings(nextAgent))
	if !onAt.IsZero() {
		roWriteState(t, root, "on")
		roWriteLines(t, roLogPath(root), roLogLine(onAt, "operator", "on"))
	}
	r := &rdpTickResult{linkedPRCalls: stubLinkedPRsFunc(t, linkedPRs)}
	var ops, ids []string
	rdpRecordBranchMail(t, root, &r.mails, &ops, nil)
	recordWorkflowMail(t, &r.completeMails)
	recordStallMail(t, &r.stalls, nil)
	recordLabelEdits(t, &r.edits)
	recordSlings(t, store, &r.slung, &ids)

	cmd, out, errBuf := phase3Cmd()
	if err := runDispatch(cmd, nil); err != nil {
		t.Fatalf("runDispatch: %v\nstderr=%s", err, errBuf.String())
	}
	r.record, r.kept = loadDispatchState(root).Dispatched[stallKey]
	r.stdout, r.stderr = out.String(), errBuf.String()
	return r
}

func rdpNoLinkedPRs(int) ([]int, error) { return []int{}, nil }

func (r *rdpTickResult) assertAdvancedTo(t *testing.T, agent string) {
	t.Helper()
	if !equalStrs(r.slung, []string{agent}) {
		t.Errorf("slung = %q, want [%s]\nstdout=%s\nstderr=%s", r.slung, agent, r.stdout, r.stderr)
	}
	if len(r.edits) != 1 || !equalStrs(r.edits[0].add, []string{"pr-review"}) || !equalStrs(r.edits[0].remove, []string{"soldesign-engineer"}) {
		t.Errorf("label edits = %+v, want one adding pr-review and removing soldesign-engineer", r.edits)
	}
	if len(r.mails) != 0 || len(r.stalls) != 0 || len(r.completeMails) != 0 {
		t.Errorf("branch-delivered mails %+v, stall mails %+v, complete mails %q: an advance sends none",
			r.mails, r.stalls, r.completeMails)
	}
}

func (r *rdpTickResult) assertLeftAtSoldesign(t *testing.T) {
	t.Helper()
	if len(r.slung) != 0 || len(r.edits) != 0 || len(r.mails) != 0 || len(r.completeMails) != 0 {
		t.Errorf("slung %q, label edits %+v, branch-delivered mails %+v, complete mails %q: want the item left where it is\nstdout=%s\nstderr=%s",
			r.slung, r.edits, r.mails, r.completeMails, r.stdout, r.stderr)
	}
	if !r.kept || r.record.Phase != "soldesign-engineer" {
		t.Errorf("record = %+v (kept %v), want it kept at soldesign-engineer", r.record, r.kept)
	}
}

func TestDispatch_RemoteonlyBranchFinishWithoutPRSourceTwin(t *testing.T) {
	now := time.Now().UTC()
	r := rdpNoTwinTick(t, "rdp-reviewer", now.Add(-time.Hour), now.Add(-30*time.Minute), rdpNoLinkedPRs)

	if len(r.mails) != 1 || r.mails[0].recipient != "manager" || r.mails[0].lastPhase != "soldesign-engineer" ||
		!equalStrs(r.mails[0].notRun, []string{"pr-review"}) {
		t.Errorf("branch-delivered mails = %+v, want one to manager naming soldesign-engineer and not-run [pr-review]\nstdout=%s\nstderr=%s",
			r.mails, r.stdout, r.stderr)
	}
	if len(r.slung) != 0 {
		t.Errorf("slung = %q, want none: the next phase needs a pull request and none was opened", r.slung)
	}
	if len(r.edits) != 1 || len(r.edits[0].add) != 0 || !equalStrs(r.edits[0].remove, []string{"soldesign-engineer", "agentic"}) {
		t.Errorf("label edits = %+v, want one removing soldesign-engineer and agentic and adding nothing", r.edits)
	}
	if r.kept {
		t.Errorf("record %+v survived on disk, want it dropped by the finish", r.record)
	}
	wantLine := `complete owner/repo#7: workflow "feature-workflow" finished (removed "soldesign-engineer" + "agentic")` + "\n"
	if !strings.Contains(r.stdout, wantLine) {
		t.Errorf("stdout = %q, want %q", r.stdout, wantLine)
	}
	if len(r.stalls) != 0 || len(r.completeMails) != 0 {
		t.Errorf("stall mails %+v, complete mails %q, want neither: a branch-delivered finish files its own mail", r.stalls, r.completeMails)
	}
	if *r.linkedPRCalls == 0 {
		t.Error("finished on the branch without asking GitHub for the issue's linked pull requests")
	}
}

func TestDispatch_RemoteonlyWithoutPRSourceTwinAdvancesWhenNextFormulaTakesNoPR(t *testing.T) {
	now := time.Now().UTC()
	r := rdpNoTwinTick(t, "af610-pm", now.Add(-time.Hour), now.Add(-30*time.Minute), rdpNoLinkedPRs)

	r.assertAdvancedTo(t, "af610-pm")
}

func TestDispatch_RemoteonlyWithoutPRSourceTwinAdvancesOutsideTheMode(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name string
		onAt time.Time
	}{
		{"mode off", time.Time{}},
		{"closed before the mode was turned on", now.Add(-10 * time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := rdpNoTwinTick(t, "rdp-reviewer", tc.onAt, now.Add(-30*time.Minute), rdpNoLinkedPRs)

			r.assertAdvancedTo(t, "rdp-reviewer")
			if *r.linkedPRCalls != 0 {
				t.Errorf("linked-PR queries = %d, want none for a phase that closed outside remote-only delivery", *r.linkedPRCalls)
			}
		})
	}
}

func TestDispatch_RemoteonlyWithoutPRSourceTwinStallsOnUnreadableNextFormula(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct{ name, agent, formula string }{
		{"formula file missing", "af610-ghostformula", "af610-does-not-exist"},
		{"formula file does not parse", "rdp-broken-reviewer", "rdp-broken-formula"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := rdpNoTwinTick(t, tc.agent, now.Add(-time.Hour), now.Add(-30*time.Minute), rdpNoLinkedPRs)

			if len(r.stalls) != 1 || !strings.Contains(r.stalls[0].reason, tc.agent) || !strings.Contains(r.stalls[0].reason, tc.formula) {
				t.Errorf("stall mails = %+v, want one whose reason names agent %s and formula %s\nstderr=%s",
					r.stalls, tc.agent, tc.formula, r.stderr)
			}
			r.assertLeftAtSoldesign(t)
		})
	}
}

func TestDispatch_RemoteonlyWithoutPRSourceTwinStallsOnSeveralLinkedPRs(t *testing.T) {
	now := time.Now().UTC()
	r := rdpNoTwinTick(t, "rdp-reviewer", now.Add(-time.Hour), now.Add(-30*time.Minute),
		func(int) ([]int, error) { return []int{12, 13}, nil })

	want := fmt.Sprintf("workflow %q %s", "feature-workflow", rdpHandoffReason(2))
	if len(r.stalls) != 1 || r.stalls[0].reason != want {
		t.Errorf("stall mails = %+v, want one with reason %q\nstderr=%s", r.stalls, want, r.stderr)
	}
	r.assertLeftAtSoldesign(t)
}

func TestDispatch_RemoteonlyWithoutPRSourceTwinHoldsOnLinkedPRError(t *testing.T) {
	now := time.Now().UTC()
	r := rdpNoTwinTick(t, "rdp-reviewer", now.Add(-time.Hour), now.Add(-30*time.Minute),
		func(int) ([]int, error) { return nil, errors.New("HTTP 502") })

	wantHold := `hold owner/repo#7: workflow "feature-workflow" phase "soldesign-engineer": `
	held := false
	for _, line := range strings.Split(r.stderr, "\n") {
		held = held || strings.HasPrefix(line, wantHold) && strings.Contains(line, "HTTP 502")
	}
	if !held {
		t.Errorf("stderr = %q, want a line starting %q that carries the gh error", r.stderr, wantHold)
	}
	if len(r.stalls) != 0 {
		t.Errorf("stall mails = %+v, want none: a transient gh error proves nothing about a stall", r.stalls)
	}
	r.assertLeftAtSoldesign(t)
}
