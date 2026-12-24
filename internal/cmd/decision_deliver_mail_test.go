//go:build !integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	ddmSupervisor = "supervisor"
	ddmCommitSha  = "0123456789abcdef0123456789abcdef01234567"
	ddmReviewURL  = "https://github.com/acme/widgets/pull/808#issuecomment-1"
)

func ddmRunEndedLine(id string) string {
	return "the run that raised decision " + id + " has ended; a mail would reach a different run"
}

func ddmGateLine(id, file string) string {
	return "decision " + id + " is delivered through its gate form " + file + "; mail never releases a gate"
}

func ddmRepeatLine(id, agent, mailID string) string {
	return "decision " + id + " was already mailed to " + agent + " (" + mailID + "), whose run has not ended"
}

func ddmNoAnswerLine(id string) string { return "decision " + id + " has no answer to deliver" }

// ddmDeliver runs `af decision deliver <args> --json` and decodes the envelope without fataling, so
// the caller's assertion on the exact line is what reports a missing verb.
func ddmDeliver(t *testing.T, args ...string) (dp2Envelope, string) {
	t.Helper()
	out, err := execDecision(t, "", append(append([]string{"deliver"}, args...), "--json")...)
	if err != nil {
		t.Errorf("af decision deliver %v --json returned error %v; --json reports through the envelope\n%s", args, err, out)
	}
	var env dp2Envelope
	_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &env)
	return env, out
}

func ddmShort(out string) string {
	if len(out) > 300 {
		return out[:300] + "…"
	}
	return out
}

func ddmWantRefused(t *testing.T, label string, env dp2Envelope, out, want string) {
	t.Helper()
	if env.State != "refused" || env.Reason != want {
		t.Errorf("%s: envelope {state %q reason %q}, want {refused %q}\n%s", label, env.State, env.Reason, want, ddmShort(out))
	}
}

func ddmWantOK(t *testing.T, label string, env dp2Envelope, out, id string) bool {
	t.Helper()
	if env.State != "ok" || env.ID != id {
		t.Errorf("%s: envelope {state %q id %q reason %q}, want {ok %q}\n%s", label, env.State, env.ID, env.Reason, id, ddmShort(out))
		return false
	}
	return true
}

// ddmRecords is every record in the store, open or closed, keyed by id, with its status and close reason.
func ddmRecords(t *testing.T, f *dlFix) map[string]string {
	t.Helper()
	all, err := f.store.List(context.Background(), issuestore.Filter{IncludeAllAgents: true, IncludeClosed: true})
	if err != nil {
		t.Fatalf("listing the store: %v", err)
	}
	out := make(map[string]string, len(all))
	for _, iss := range all {
		out[iss.ID] = string(iss.Status) + "|" + iss.CloseReason
	}
	return out
}

func ddmAssertUnchanged(t *testing.T, label string, before, after map[string]string) {
	t.Helper()
	var diff []string
	for id, s := range after {
		if b, ok := before[id]; !ok {
			diff = append(diff, "new "+id)
		} else if b != s {
			diff = append(diff, fmt.Sprintf("%s %s -> %s", id, b, s))
		}
	}
	sort.Strings(diff)
	if len(diff) > 0 {
		t.Errorf("%s: a refusal wrote to the store: %v", label, diff)
	}
}

// ddmMails is every mail record assigned to agent, open or closed, oldest first.
func ddmMails(t *testing.T, f *dlFix, agent string) []issuestore.Issue {
	t.Helper()
	ms, err := f.store.List(context.Background(), issuestore.Filter{Assignee: agent, Labels: []string{"mail:true"}, IncludeClosed: true})
	if err != nil {
		t.Fatalf("listing %s's mail: %v", agent, err)
	}
	sort.Slice(ms, func(i, j int) bool {
		if !ms[i].CreatedAt.Equal(ms[j].CreatedAt) {
			return ms[i].CreatedAt.Before(ms[j].CreatedAt)
		}
		return ms[i].ID < ms[j].ID
	})
	return ms
}

func ddmNewMails(t *testing.T, f *dlFix, agent string, before []issuestore.Issue) []issuestore.Issue {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range before {
		seen[m.ID] = true
	}
	var out []issuestore.Issue
	for _, m := range ddmMails(t, f, agent) {
		if !seen[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

func ddmGet(t *testing.T, f *dlFix, id string) issuestore.Issue {
	t.Helper()
	iss, err := f.store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return iss
}

// ddmMailDecision raises an answered MAIL decision by raiser on run.
func ddmMailDecision(f *dlFix, title, raiser string, run decision.Run) string {
	id := f.raise(dlSpec(decision.KindMail, title, raiser, run, false))
	f.answer(id, "a")
	return id
}

// ddmCheckMailEvent pins the delivery event's key shape on a verb-written mail: rule always
// present, run present.
func ddmCheckMailEvent(t *testing.T, label string, ev dp2Delivery, target, ref, rule, instance, wt string) {
	t.Helper()
	p := ev.Payload
	if p.Method != decision.MethodMail || p.Target != target || p.State != decision.DeliveryDelivered || p.Ref != ref {
		t.Errorf("%s: event {method %q target %q state %q ref %q}, want {mail %q delivered %q}", label, p.Method, p.Target, p.State, p.Ref, target, ref)
	}
	if !slices.Contains(ev.Keys, "rule") || p.Rule != rule {
		t.Errorf("%s: event keys %v rule %q, want the rule key present with %q", label, ev.Keys, p.Rule, rule)
	}
	if p.Run == nil || p.Run.Instance != instance || p.Run.Worktree != wt {
		t.Errorf("%s: event run = %+v, want {instance %q worktree %q} (M6)\n%s", label, p.Run, instance, wt, ev.Raw)
	}
}

// ddmIntakeStubs answers the network seams intake reaches, so only its agents source matters here.
func ddmIntakeStubs(t *testing.T) {
	t.Helper()
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return nil, nil })
	stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
	dp2StubDefaultBranch(t, "main")
	dp2FakeGit(t, func(string, []string) (string, int, error) { return "", 128, nil })
}

func ddmToDeliver(doc dp2IntakeDoc, id string) bool {
	for _, d := range doc.Agents.ToDeliver {
		if d.ID == id {
			return true
		}
	}
	return false
}

// ddmSpecialist makes agent a specialist whose formula is dp2-run and gives it its own worktree, so
// `af sling --agent` reattaches that worktree instead of creating one through git.
func ddmSpecialist(t *testing.T, f *dlFix, agent, wt, branch string) {
	t.Helper()
	t.Setenv("AF_WORKTREE", "")
	t.Setenv("AF_WORKTREE_ID", "")
	formulaDir := config.FormulasDir(f.root)
	if err := os.MkdirAll(formulaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	toml := "formula = \"" + dp2SlingFormula + "\"\ntype = \"workflow\"\nversion = 1\n[[steps]]\nid = \"step1\"\ntitle = \"Step 1\"\n"
	if err := os.WriteFile(filepath.Join(formulaDir, dp2SlingFormula+".formula.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	// The --agent path loads factory.json for its worktree cap; setupDecisionFactory's `{}` has no type.
	if err := os.WriteFile(config.FactoryConfigPath(f.root), []byte(`{"type":"factory","version":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := config.AgentsConfigPath(f.root)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]map[string]map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["agents"][agent]["formula"] = dp2SlingFormula
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	f.worktree(wt, agent, branch)
}

// ddmDispatch drives the real `af sling --agent <agent> "<task>" --no-launch` (no --reset) from the
// factory root, as an operator would; the sling globals are restored before it returns.
func ddmDispatch(t *testing.T, f *dlFix, agent, task string) (string, error) {
	t.Helper()
	savedName, savedVars, savedAgent, savedNoLaunch, savedReset := slingFormulaName, slingVars, slingAgent, slingNoLaunch, slingReset
	savedCaller, savedModel, savedAccept, savedDigest := slingCaller, slingModel, slingAcceptWindow, slingInputDigest
	savedPersistent, savedSkip, savedBare := slingPersistent, slingSkipFitness, slingBare
	defer func() {
		slingFormulaName, slingVars, slingAgent, slingNoLaunch, slingReset = savedName, savedVars, savedAgent, savedNoLaunch, savedReset
		slingCaller, slingModel, slingAcceptWindow, slingInputDigest = savedCaller, savedModel, savedAccept, savedDigest
		slingPersistent, slingSkipFitness, slingBare = savedPersistent, savedSkip, savedBare
	}()
	slingFormulaName, slingVars, slingAgent, slingNoLaunch, slingReset = "", nil, agent, true, false
	slingCaller, slingModel, slingAcceptWindow, slingInputDigest = "", "", false, ""
	slingPersistent, slingSkipFitness, slingBare = false, false, false

	c := &cobra.Command{}
	c.SetContext(context.Background())
	var buf bytes.Buffer
	c.SetOut(&buf)
	c.SetErr(&buf)
	var err error
	stderr := captureStderr(t, func() { err = dispatchToSpecialist(c, f.root, f.root, agent, task) })
	return buf.String() + stderr, err
}

func TestDecisionDeliverMail_RefusedWhenRunEnded(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	alice := f.formulaRun("alice", "fable-implement", "")
	bob := f.formulaRun("bob", "fable-implement", "")
	f.close(bob.Instance, config.CloseReasonResetSling)

	ended := ddmMailDecision(f, "Which cache key?", "bob", bob)
	control := ddmMailDecision(f, "Which log level?", "alice", alice)

	before := ddmRecords(t, f)
	env, out := ddmDeliver(t, ended, "--mail")
	ddmWantRefused(t, "raiser's run ended", env, out, ddmRunEndedLine(ended))
	ddmAssertUnchanged(t, "raiser's run ended", before, ddmRecords(t, f))
	if evs := dp2DeliveryEvents(t, f, ended); len(evs) != 0 {
		t.Errorf("a refused --mail recorded %d delivery events", len(evs))
	}

	env, out = ddmDeliver(t, control, "--mail")
	if ddmWantOK(t, "control: raiser's run current", env, out, control) {
		if evs := dp2DeliveryEvents(t, f, control); len(evs) != 1 {
			t.Errorf("control: %d delivery events, want 1", len(evs))
		}
	}
}

func TestDecisionDeliverMail_RefusedForGateForm(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	alice := f.formulaRun("alice", "web-design", "")
	spec := dlSpec(decision.KindGate, "Approve the prototype?", "alice", alice, false)
	spec.Description.Branch = "feat/ui"
	gate := f.raise(spec)
	f.answer(gate, "approve")
	control := ddmMailDecision(f, "Which cache key?", "alice", alice)

	before := ddmRecords(t, f)
	env, out := ddmDeliver(t, gate, "--mail")
	ddmWantRefused(t, "rule 1 gate form", env, out, ddmGateLine(gate, dlGateForm))
	ddmAssertUnchanged(t, "rule 1 gate form", before, ddmRecords(t, f))

	env, out = ddmDeliver(t, control, "--mail")
	if ddmWantOK(t, "control: a MAIL decision by the same raiser", env, out, control) {
		if evs := dp2DeliveryEvents(t, f, control); len(evs) != 1 {
			t.Errorf("control: %d delivery events, want 1", len(evs))
		}
	}
}

// The second instance comes from the real `af sling --agent bob "<task>" --no-launch` without --reset,
// which removes hooked_formula and starts a new instance without closing the old one (DD:226-242).
func TestDecisionDeliverMail_SecondInstanceWithoutResetEndsRun(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	dp2StubDefaultBranch(t, "main")
	ddmSpecialist(t, f, "bob", "wt-b", "feat/b")
	bobDir := f.agentDir("bob", "wt-b")

	if out, err := ddmDispatch(t, f, "bob", "first task"); err != nil {
		t.Fatalf("first af sling --agent bob: %v\n%s", err, out)
	}
	first := readHookedFormulaID(bobDir)
	if first == "" {
		t.Fatalf("the first dispatch wrote no hooked_formula in %s", bobDir)
	}
	run := decision.Run{Instance: first, Worktree: "wt-b", Formula: dp2SlingFormula}
	before := ddmMailDecision(f, "Asked before the second dispatch", "bob", run)
	after := ddmMailDecision(f, "Answered after the second dispatch", "bob", run)

	env, out := ddmDeliver(t, before, "--mail")
	ddmWantOK(t, "control: --mail while the first run is current", env, out, before)

	if out, err := ddmDispatch(t, f, "bob", "second task"); err != nil {
		t.Fatalf("second af sling --agent bob (no --reset): %v\n%s", err, out)
	}
	second := readHookedFormulaID(bobDir)
	if second == "" || second == first {
		t.Fatalf("hooked_formula after the second dispatch = %q (first %q): the fixture did not start a new instance", second, first)
	}
	if inst := ddmGet(t, f, first); inst.Status.IsTerminal() {
		t.Fatalf("the first instance is %s (%q); the second dispatch without --reset must leave it open", inst.Status, inst.CloseReason)
	}

	snap := ddmRecords(t, f)
	env, out = ddmDeliver(t, after, "--mail")
	ddmWantRefused(t, "after a second instance without --reset", env, out, ddmRunEndedLine(after))
	ddmAssertUnchanged(t, "after a second instance without --reset", snap, ddmRecords(t, f))

	l, _ := f.list()
	if it := l.mustFind(t, after); it.RaisedBy.RunCurrent {
		t.Errorf("list: raised_by.run_current = true for %s after the second instance, want false", after)
	}
}

func TestDecisionDeliverMail_RecordsMailIDAndNotified(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	alice := f.formulaRun("alice", "fable-implement", "")
	id := ddmMailDecision(f, "Which cache key?", "alice", alice)
	subject := "DECISION " + id + " answered: Which cache key?"
	mailsBefore := ddmMails(t, f, "alice")

	out, err := execDecision(t, "", "deliver", id, "--mail")
	if err != nil {
		t.Fatalf("af decision deliver %s --mail: %v\n%s", id, err, out)
	}
	if want := id + "\nFiled for alice: " + subject + " (no session)\n"; out != want {
		t.Fatalf("stdout = %q, want %q (the id, then deliveryLine with notified false)", ddmShort(out), want)
	}

	mails := ddmNewMails(t, f, "alice", mailsBefore)
	if len(mails) != 1 {
		t.Fatalf("new mails for alice = %d, want 1", len(mails))
	}
	m := mails[0]
	for _, l := range []string{"mail:true", "from:" + ddmSupervisor, "to:alice"} {
		if !slices.Contains(m.Labels, l) {
			t.Errorf("mail %s labels %v lack %q", m.ID, m.Labels, l)
		}
	}
	if m.Title != subject {
		t.Errorf("mail title = %q, want %q", m.Title, subject)
	}

	evs := dp2DeliveryEvents(t, f, id)
	if len(evs) != 1 {
		t.Fatalf("delivery events = %d, want 1", len(evs))
	}
	ev := evs[0]
	ddmCheckMailEvent(t, "rule 2", ev, "alice", m.ID, "", alice.Instance, "")
	if strings.HasPrefix(ev.Payload.Ref, "msg-") {
		t.Errorf("ref %q is the Message.ID; it must be the store id", ev.Payload.Ref)
	}
	if ev.Payload.Notified {
		t.Errorf("notified = true, want false: no session receives the banner under the test build")
	}
	if ev.Payload.Actor != decisionOperatorActor || ev.Payload.Via != decisionViaCLI {
		t.Errorf("actor/via = %q/%q, want the operator caller %q/%q", ev.Payload.Actor, ev.Payload.Via, decisionOperatorActor, decisionViaCLI)
	}
	if want := []string{"actor", "method", "note", "notified", "ref", "rule", "run", "state", "target", "via"}; !slices.Equal(ev.Keys, want) {
		t.Errorf("event keys = %v, want %v", ev.Keys, want)
	}
}

func TestDecisionDeliverMail_SubjectAndBody(t *testing.T) {
	const (
		labelA = "Keep one cache entry per profile, keyed by profile id, region and model, so nothing is shared"
		labelB = "Share one global cache entry, invalidated on any profile change, including renames, deletes and edits"
		note   = "Use the global entry; we can split it later, per profile, if hit rates drop."
	)
	f := dlSetup(t)
	dp2Seams(t)
	alice := f.formulaRun("alice", "fable-implement", "")

	for _, row := range []struct {
		name, branch, suffix string
		issue                int
	}{
		{"issue and branch", "feat/x", " (#12, feat/x)", 12},
		{"issue only", "", " (#12)", 12},
		{"branch only", "feat/x", " (feat/x)", 0},
		{"neither", "", "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			spec := dlSpec(decision.KindMail, "Cache layout "+row.name, "alice", alice, false)
			spec.Description.Options = []decision.Option{
				{Key: "a", Label: labelA, Implication: "more entries"},
				{Key: "b", Label: labelB, Implication: "one entry"},
			}
			spec.Description.Branch = row.branch
			if row.issue != 0 {
				spec.Description.Issue = &decision.Issue{Num: row.issue}
			}
			id := f.raise(spec)
			f.ev(id, decision.AnsweredEvent{Actor: "operator", Via: decisionViaCLI, Choice: "b", Text: note})
			mailsBefore := ddmMails(t, f, "alice")

			env, out := ddmDeliver(t, id, "--mail")
			if !ddmWantOK(t, row.name, env, out, id) {
				return
			}
			mails := ddmNewMails(t, f, "alice", mailsBefore)
			if len(mails) != 1 {
				t.Fatalf("new mails = %d, want 1", len(mails))
			}
			if want := "DECISION " + id + " answered: Cache layout " + row.name + row.suffix; mails[0].Title != want {
				t.Errorf("subject = %q, want %q", mails[0].Title, want)
			}
			if want := "Answer: b — " + labelB + "\n\n" + note; mails[0].Description != want {
				t.Errorf("body = %q, want %q (key, full label, note)", mails[0].Description, want)
			}
		})
	}
}

func TestDecisionDeliverMail_ResetClosedReturnsToDeliverSet(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	ddmIntakeStubs(t)
	alice := f.formulaRun("alice", "fable-implement", "")

	slung := dp2Sling(t, f, "bob", false)
	if slung.Err != nil || slung.Instance == "" {
		t.Fatalf("af sling --formula %s --agent bob: instance %q, err %v\n%s", dp2SlingFormula, slung.Instance, slung.Err, slung.Out)
	}
	id := ddmMailDecision(f, "Which cache key?", "bob", decision.Run{Instance: slung.Instance, Formula: dp2SlingFormula})
	acked := ddmMailDecision(f, "Which log level?", "alice", alice)

	env, out := ddmDeliver(t, id, "--mail")
	if !ddmWantOK(t, "control: deliver to bob's current run", env, out, id) {
		t.FailNow()
	}
	env, out = ddmDeliver(t, acked, "--mail")
	if !ddmWantOK(t, "control: deliver to alice", env, out, acked) {
		t.FailNow()
	}
	bobMails, aliceMails := ddmMails(t, f, "bob"), ddmMails(t, f, "alice")
	if len(bobMails) != 1 || len(aliceMails) != 1 {
		t.Fatalf("answer mails: bob %d, alice %d, want 1 each", len(bobMails), len(aliceMails))
	}
	f.close(aliceMails[0].ID, "")

	if l, _ := f.list(); l.mustFind(t, id).Status != "delivered" {
		t.Errorf("before the reset: status = %q, want delivered", l.mustFind(t, id).Status)
	}

	reset := dp2Sling(t, f, "bob", true)
	if reset.Err != nil {
		t.Fatalf("af sling --reset bob: %v\n%s", reset.Err, reset.Out)
	}
	m := ddmGet(t, f, bobMails[0].ID)
	if m.Status != issuestore.StatusClosed || m.CloseReason != config.CloseReasonResetFormulaSling {
		t.Fatalf("answer mail after --reset: status %q reason %q, want closed %q", m.Status, m.CloseReason, config.CloseReasonResetFormulaSling)
	}

	l, _ := f.list()
	it := l.mustFind(t, id)
	if it.Status != "failed" || it.Delivery == nil || it.Delivery.State != "failed" || it.Delivery.Note != dlResetNote || it.Delivery.Ref != m.ID {
		t.Errorf("after --reset: status %q delivery %+v, want failed/failed note %q ref %q", it.Status, it.Delivery, dlResetNote, m.ID)
	}
	if got := l.mustFind(t, acked); got.Status != "acknowledged" {
		t.Errorf("mail closed with an empty reason: status %q, want acknowledged", got.Status)
	}

	_, doc := dp2Intake(t, f)
	if !ddmToDeliver(doc, id) {
		t.Errorf("intake to_deliver = %+v, want %s back in it after the reset", doc.Agents.ToDeliver, id)
	}
	if ddmToDeliver(doc, acked) {
		t.Errorf("intake to_deliver holds %s, whose answer mail was acknowledged", acked)
	}
}

func TestDecisionDeliverMail_Rule2bCoTenant(t *testing.T) {
	t.Run("unknown tenancy refuses 2b", ddmUnknownTenancy)

	f := dlSetup(t)
	dp2Seams(t)
	alice := f.formulaRun("alice", "fable-implement", "")
	f.close(alice.Instance, config.CloseReasonResetSling)
	f.worktree("wt-x", "bob", "feat/x")
	f.tenant("bob", "wt-x", "wt-x")
	bob := f.formulaRun("bob", "fable-implement", "wt-x")

	spec := dlSpec(decision.KindDoc, "Which retention period?", "alice", alice, false)
	spec.Description.Branch = "feat/x"
	id := f.raise(spec)
	f.answer(id, "a")
	mailsBefore := ddmMails(t, f, "bob")

	env, out := ddmDeliver(t, id, "--mail")
	delivered := ddmWantOK(t, "rule 2b to the co-tenant", env, out, id)

	// Rule and run are event fields only; the list wire keeps its six delivery keys.
	l, raw := f.list()
	var delivery map[string]json.RawMessage
	if err := json.Unmarshal(dlRawItem(t, raw, id)["delivery"], &delivery); err != nil {
		t.Fatalf("delivery is not an object: %v", err)
	}
	if got, want := dlKeys(delivery), []string{"at", "method", "note", "ref", "state", "target"}; !slices.Equal(got, want) {
		t.Errorf("list delivery keys = %v, want %v: rule and run stay off the list wire", got, want)
	}
	if !delivered {
		return
	}

	mails := ddmNewMails(t, f, "bob", mailsBefore)
	evs := dp2DeliveryEvents(t, f, id)
	if len(mails) != 1 || len(evs) != 1 {
		t.Fatalf("mails to bob %d, delivery events %d, want 1 and 1", len(mails), len(evs))
	}
	ddmCheckMailEvent(t, "rule 2b", evs[0], "bob", mails[0].ID, "2b", bob.Instance, "wt-x")

	it := l.mustFind(t, id)
	if it.Status != "delivered" || it.Delivery == nil || it.Delivery.State != "delivered" || it.Delivery.Note != "" {
		t.Errorf("list while bob's run is current: status %q delivery %+v, want delivered with no note", it.Status, it.Delivery)
	}

	env, out = ddmDeliver(t, id, "--mail")
	ddmWantRefused(t, "repeat to the same current run", env, out, ddmRepeatLine(id, "bob", mails[0].ID))
	if n := len(ddmNewMails(t, f, "bob", mailsBefore)); n != 1 {
		t.Errorf("mails to bob after the refused repeat = %d, want 1", n)
	}
}

// ddmUnknownTenancy is RL-14 under rule 2b: an unreadable worktree meta refuses rather than guessing.
func ddmUnknownTenancy(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	alice := f.formulaRun("alice", "fable-implement", "")
	f.close(alice.Instance, config.CloseReasonResetSling)
	spec := dlSpec(decision.KindDoc, "Which retention period?", "alice", alice, false)
	spec.Description.Branch = "feat/y"
	id := f.raise(spec)
	f.answer(id, "a")
	if err := os.MkdirAll(filepath.Join(f.root, ".agentfactory", "worktrees"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".agentfactory", "worktrees", "wt-bad.meta.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := ddmRecords(t, f)
	env, out := ddmDeliver(t, id, "--mail")
	const prefix = "cannot tell which runs are live on branch feat/y: "
	if env.State != "refused" || !strings.HasPrefix(env.Reason, prefix) {
		t.Errorf("envelope {state %q reason %q}, want refused starting %q\n%s", env.State, env.Reason, prefix, ddmShort(out))
	}
	ddmAssertUnchanged(t, "unknown tenancy", before, ddmRecords(t, f))
}

func TestDecisionDeliverMail_NoAnswerRefused(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	gitCalls := dp2NoGit(t)
	alice := f.formulaRun("alice", "fable-implement", "")

	open := f.raise(dlSpec(decision.KindMail, "Still open", "alice", alice, false))
	reopened := ddmMailDecision(f, "Reopened", "alice", alice)
	f.ev(reopened, decision.ReopenedEvent{Actor: "operator", Via: decisionViaCLI, Reason: "wrong option"})
	withdrawn := ddmMailDecision(f, "Withdrawn", "alice", alice)
	f.ev(withdrawn, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "the document now answers it"})
	control := ddmMailDecision(f, "Answered", "alice", alice)

	methods := [][]string{
		{"--mail"},
		{"--commit", ddmCommitSha},
		{"--review", ddmReviewURL},
		{"--failed", "--note", "x"},
	}
	before := ddmRecords(t, f)
	for _, row := range []struct{ id, want string }{
		{open, ddmNoAnswerLine(open)},
		{reopened, ddmNoAnswerLine(reopened)},
		{withdrawn, "decision " + withdrawn + " was withdrawn (the document now answers it)"},
	} {
		for _, m := range methods {
			env, out := ddmDeliver(t, append([]string{row.id}, m...)...)
			ddmWantRefused(t, row.id+" "+strings.Join(m, " "), env, out, row.want)
		}
	}
	ddmAssertUnchanged(t, "no answer", before, ddmRecords(t, f))
	if n := len(gitCalls.all()); n != 0 {
		t.Errorf("decisionGit was called %d times for decisions with no answer", n)
	}

	env, out := ddmDeliver(t, control, "--mail")
	if ddmWantOK(t, "control: an answered decision", env, out, control) {
		if evs := dp2DeliveryEvents(t, f, control); len(evs) != 1 {
			t.Errorf("control: %d delivery events, want 1", len(evs))
		}
	}
}

func TestDecisionDeliverMail_RecipientRunCompletedKeepsDelivered(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	completed := f.formulaRun("alice", "fable-implement", "")
	reset := f.formulaRun("bob", "fable-implement", "")
	reslung := f.formulaRun("manager", "fable-implement", "")

	rows := []struct {
		name, agent string
		run         decision.Run
		id          string
		status      string
		note        string
	}{
		{name: "completed", agent: "alice", run: completed, status: "delivered"},
		{name: "reset", agent: "bob", run: reset, status: "failed", note: dlRunEndedNote},
		{name: "re-slung", agent: "manager", run: reslung, status: "failed", note: dlRunEndedNote},
	}
	mails := map[string]string{}
	for i := range rows {
		r := &rows[i]
		r.id = ddmMailDecision(f, "Recipient run "+r.name, r.agent, r.run)
		before := ddmMails(t, f, r.agent)
		env, out := ddmDeliver(t, r.id, "--mail")
		if ddmWantOK(t, r.name+": deliver to the current run", env, out, r.id) {
			if ms := ddmNewMails(t, f, r.agent, before); len(ms) == 1 {
				mails[r.id] = ms[0].ID
			} else {
				t.Errorf("%s: %d new mails, want 1", r.name, len(ms))
			}
		}
	}

	f.close(completed.Instance, config.CloseReasonFormulaComplete)
	f.close(reset.Instance, config.CloseReasonResetSling)
	writeRuntimeFile(t, f.agentDir("manager", ""), "hooked_formula", f.instance("manager", dp2SlingFormula))
	if inst := ddmGet(t, f, reslung.Instance); inst.Status.IsTerminal() {
		t.Fatalf("the re-slung run's instance is %s; the re-sling must leave it open", inst.Status)
	}

	l, _ := f.list()
	for _, r := range rows {
		it := l.mustFind(t, r.id)
		if it.Status != r.status || it.Delivery == nil || it.Delivery.State != r.status || it.Delivery.Note != r.note {
			t.Errorf("%s: status %q delivery %+v, want %s with note %q", r.name, it.Status, it.Delivery, r.status, r.note)
			continue
		}
		if m := mails[r.id]; it.Delivery.Ref != m {
			t.Errorf("%s: delivery.ref = %q, want the answer mail %q", r.name, it.Delivery.Ref, m)
		}
		if m := mails[r.id]; m != "" && ddmGet(t, f, m).Status.IsTerminal() {
			t.Errorf("%s: the answer mail %s was closed; the fixture keeps it open", r.name, m)
		}
	}
}
