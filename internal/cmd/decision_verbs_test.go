package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/session"
)

const (
	dvTitle    = "Ship the ledger?"
	dvQuestion = "Should we ship the ledger in phase 1?"
	dvTmuxEnv  = "/tmp/tmux-1000/default,1,0"
)

var dvOptionsAB = []decision.Option{{Key: "a", Label: "Yes"}, {Key: "b", Label: "No"}}

func dvSetup(t *testing.T) (string, *fakeTmux, *memstore.Store) {
	t.Helper()
	root := setupDecisionFactory(t)
	fake := installFakeTmuxPresent(t)
	inner := installGuardedMemStore(t)
	dvTick(inner)
	orig := runGitDetect
	runGitDetect = func(workDir, name string, args ...string) string { return "" }
	t.Cleanup(func() { runGitDetect = orig })
	t.Setenv("AF_ROOT", "")
	t.Setenv("AF_ACTOR", "")
	dvAsOperator(t, root)
	return root, fake, inner
}

// dvTick gives every record a strictly later CreatedAt, because the fold orders by time and memstore ids
// sort as strings (mem-10 < mem-9).
func dvTick(inner *memstore.Store) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var n int64
	inner.SetClock(func() time.Time {
		n++
		return base.Add(time.Duration(n) * time.Second)
	})
}

func dvAgentDir(root, agent string) string {
	return filepath.Join(root, ".agentfactory", "agents", agent)
}

func dvAsOperator(t *testing.T, root string) {
	t.Helper()
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	t.Chdir(root)
}

func dvAsAgent(t *testing.T, root, agent string) {
	t.Helper()
	t.Setenv("AF_ROLE", agent)
	t.Setenv("TMUX", "")
	t.Chdir(dvAgentDir(root, agent))
}

func dvAsAgentViaTmux(t *testing.T, root string, fake *fakeTmux, agent string) {
	t.Helper()
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", dvTmuxEnv)
	fake.currentSession = "af-" + agent
	t.Chdir(dvAgentDir(root, agent))
}

func dvAsSupervisor(t *testing.T, root string, fake *fakeTmux, clients int) {
	t.Helper()
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", dvTmuxEnv)
	sess := session.SessionName("supervisor")
	fake.currentSession = sess
	fake.attachedClients[sess] = clients
	t.Chdir(dvAgentDir(root, "supervisor"))
}

type dvRoot struct {
	title    string
	question string
	options  []decision.Option
	raisedBy string
	kind     string
	detected string
	srcKey   string
	run      decision.Run
}

// dvSeedRoot writes a root and its raised event straight into the inner store, past the guard, with
// hand-written labels so the fixture does not share the record builders' assumptions.
func dvSeedRoot(t *testing.T, inner issuestore.Store, r dvRoot) string {
	t.Helper()
	if r.title == "" {
		r.title = dvTitle
	}
	if r.question == "" {
		r.question = dvQuestion
	}
	if r.options == nil {
		r.options = dvOptionsAB
	}
	if r.raisedBy == "" {
		r.raisedBy = "alice"
	}
	if r.kind == "" {
		r.kind = "mail"
	}
	if r.detected == "" {
		r.detected = "agent"
	}
	desc, err := json.Marshal(decision.RootDescription{
		V:           1,
		Question:    r.question,
		Options:     r.options,
		Source:      decision.Source{Label: "mail"},
		RaisedBy:    r.raisedBy,
		Run:         r.run,
		Destination: decision.Destination{Method: "mail", Target: r.raisedBy},
	})
	if err != nil {
		t.Fatal(err)
	}
	labels := []string{"decision:true", "kind:" + r.kind, "detected:" + r.detected, "raised-by:" + r.raisedBy}
	if r.srcKey != "" {
		labels = append(labels, r.srcKey)
	}
	iss, err := inner.Create(context.Background(), issuestore.CreateParams{
		Title:       r.title,
		Description: string(desc),
		Assignee:    "operator",
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels:      labels,
		Actor:       r.raisedBy,
	})
	if err != nil {
		t.Fatal(err)
	}
	dvSeedEvent(t, inner, iss.ID, decision.RaisedEvent{Actor: r.raisedBy, Via: "agent"})
	return iss.ID
}

func dvEventParams(rootID string, p decision.Payload) (issuestore.CreateParams, error) {
	body, err := json.Marshal(p)
	if err != nil {
		return issuestore.CreateParams{}, err
	}
	actor, via := p.Attribution()
	typ := string(p.EventType())
	return issuestore.CreateParams{
		Title:       typ,
		Description: string(body),
		Assignee:    "operator",
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Parent:      rootID,
		Labels:      []string{"decision-event:true", "ev:" + typ, "via:" + via},
		Actor:       actor,
	}, nil
}

func dvSeedEvent(t *testing.T, inner issuestore.Store, rootID string, p decision.Payload) issuestore.Issue {
	t.Helper()
	params, err := dvEventParams(rootID, p)
	if err != nil {
		t.Fatal(err)
	}
	iss, err := inner.Create(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	return iss
}

func dvSeedMail(t *testing.T, inner issuestore.Store, from, to string) string {
	t.Helper()
	iss, err := inner.Create(context.Background(), issuestore.CreateParams{
		Title:       "a question from " + from,
		Description: "Which way should this go?",
		Assignee:    to,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{"mail:true", "from:" + from, "to:" + to, "thread:thread-" + from + "-" + to, "msg-type:notification"},
		Actor:       from,
	})
	if err != nil {
		t.Fatal(err)
	}
	return iss.ID
}

func dvSeedInstance(t *testing.T, inner issuestore.Store, agent, formulaName string) (instance, step string) {
	t.Helper()
	ctx := context.Background()
	inst, err := inner.Create(ctx, issuestore.CreateParams{
		Type: issuestore.TypeEpic, Title: "Formula: " + formulaName, Labels: []string{"formula-instance"}, Assignee: agent,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := inner.Create(ctx, issuestore.CreateParams{
		Type: issuestore.TypeTask, Parent: inst.ID, Title: "Step: first", Labels: []string{"formula-step"}, Assignee: agent,
	})
	if err != nil {
		t.Fatal(err)
	}
	return inst.ID, st.ID
}

func dvList(t *testing.T, inner issuestore.Store, f issuestore.Filter) []issuestore.Issue {
	t.Helper()
	f.IncludeClosed = true
	got, err := inner.List(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func dvRoots(t *testing.T, inner issuestore.Store) []issuestore.Issue {
	return dvList(t, inner, issuestore.Filter{Assignee: "operator", Labels: []string{"decision:true"}})
}

func dvEvents(t *testing.T, inner issuestore.Store, rootID, typ string) []issuestore.Issue {
	t.Helper()
	labels := []string{"decision-event:true"}
	if typ != "" {
		labels = append(labels, "ev:"+typ)
	}
	return dvList(t, inner, issuestore.Filter{Assignee: "operator", Parent: rootID, Labels: labels})
}

func dvAllRecords(t *testing.T, inner issuestore.Store) int {
	return len(dvList(t, inner, issuestore.Filter{IncludeAllAgents: true}))
}

func dvMailbox(t *testing.T, inner issuestore.Store, agent string) []issuestore.Issue {
	return dvList(t, inner, issuestore.Filter{Assignee: agent, Labels: []string{"mail:true"}})
}

func dvRootDesc(t *testing.T, inner issuestore.Store, id string) decision.RootDescription {
	t.Helper()
	iss, err := inner.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}
	var d decision.RootDescription
	if err := json.Unmarshal([]byte(iss.Description), &d); err != nil {
		t.Fatalf("root %s description is not JSON: %v\n%s", id, err, iss.Description)
	}
	return d
}

func dvHasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func dvAt(iss issuestore.Issue) string { return iss.CreatedAt.UTC().Format(time.RFC3339) }

func dvLines(out string) []string {
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

func dvJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func dvOptionsJSON(keys ...string) []map[string]string {
	out := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]string{"key": k, "label": "Option " + k, "implication": ""})
	}
	return out
}

// dvEnvelope fails unless out is exactly one JSON object with exactly the keys state, reason and id.
func dvEnvelope(t *testing.T, out string) decisionVerbJSON {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%q", err, out)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout carries more than one JSON object: %q", out)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "id,reason,state" {
		t.Fatalf("envelope keys = %v, want exactly [id reason state]\n%s", keys, out)
	}
	var env decisionVerbJSON
	if err := json.Unmarshal(bytes.TrimSpace([]byte(out)), &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func dvInstallStore(t *testing.T, s issuestore.Store) {
	t.Helper()
	guarded := decisionRecordGuard{s}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(wd, actor string) (issuestore.Store, error) { return guarded, nil }
	newIssueStoreAt = func(root, actor string) (issuestore.Store, error) { return guarded, nil }
	t.Cleanup(func() { newIssueStore = orig; newIssueStoreAt = origAt })
}

func dvWithBrokenStore(fn func()) {
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(wd, actor string) (issuestore.Store, error) { return nil, errors.New("store is down") }
	newIssueStoreAt = func(root, actor string) (issuestore.Store, error) { return nil, errors.New("store is down") }
	defer func() { newIssueStore = orig; newIssueStoreAt = origAt }()
	fn()
}

// dvRacingStore makes the answer race deterministic: when armed, the first answered event written through
// it is preceded by a competing operator answer from the web door, landing between the verb's check and
// its re-read.
type dvRacingStore struct {
	issuestore.Store
	armed  bool
	winner issuestore.Issue
}

func (r *dvRacingStore) Create(ctx context.Context, p issuestore.CreateParams) (issuestore.Issue, error) {
	if r.armed && dvHasLabel(p.Labels, "ev:answered") {
		r.armed = false
		params, err := dvEventParams(p.Parent, decision.AnsweredEvent{Actor: "operator", Via: "web", Choice: "b"})
		if err != nil {
			return issuestore.Issue{}, err
		}
		if r.winner, err = r.Store.Create(ctx, params); err != nil {
			return issuestore.Issue{}, err
		}
	}
	return r.Store.Create(ctx, p)
}

type dvEventFailingStore struct{ issuestore.Store }

func (f dvEventFailingStore) Create(ctx context.Context, p issuestore.CreateParams) (issuestore.Issue, error) {
	if dvHasLabel(p.Labels, "decision-event:true") {
		return issuestore.Issue{}, errors.New("event write failed")
	}
	return f.Store.Create(ctx, p)
}

func TestDecisionTrack_IdempotentOnSourceKey(t *testing.T) {
	root, fake, inner := dvSetup(t)
	mailID := dvSeedMail(t, inner, "alice", "supervisor")
	dvAsSupervisor(t, root, fake, 1)

	in := map[string]any{
		"kind":     "mail",
		"title":    dvTitle,
		"question": dvQuestion,
		"options":  dvOptionsJSON("a", "b"),
		"source":   map[string]any{"label": "mail", "subject": "a question from alice", "mail_id": mailID},
		"branch":   "feat/ledger",
		"blocking": false,
	}
	out, err := execDecision(t, dvJSON(t, in), "track")
	if err != nil {
		t.Fatalf("first track: %v\n%s", err, out)
	}
	id := dvLines(out)[0]
	roots := dvRoots(t, inner)
	if len(roots) != 1 || roots[0].ID != id {
		t.Fatalf("first track: roots = %d, stdout line 1 = %q; want one root with that id", len(roots), id)
	}
	if !dvHasLabel(roots[0].Labels, "src:mail:"+mailID) || !dvHasLabel(roots[0].Labels, "raised-by:alice") {
		t.Errorf("root labels = %v, want src:mail:%s and raised-by:alice (the mail's sender)", roots[0].Labels, mailID)
	}
	eventsAfterFirst := len(dvEvents(t, inner, id, ""))

	out, err = execDecision(t, dvJSON(t, in), "track")
	if err != nil {
		t.Fatalf("repeat track: %v\n%s", err, out)
	}
	if got := dvLines(out); len(got) != 2 || got[0] != id || got[1] != "existing" {
		t.Errorf("repeat track stdout = %q, want %q then %q", out, id, "existing")
	}
	if n := len(dvRoots(t, inner)); n != 1 {
		t.Errorf("roots after an identical repeat = %d, want 1", n)
	}
	if n := len(dvEvents(t, inner, id, "")); n != eventsAfterFirst {
		t.Errorf("an unchanged repeat appended events: %d -> %d", eventsAfterFirst, n)
	}

	out, err = execDecision(t, dvJSON(t, in), "track", "--json")
	if err != nil {
		t.Fatalf("repeat track --json: %v", err)
	}
	if env := dvEnvelope(t, out); env != (decisionVerbJSON{State: "ok", Reason: "existing", ID: id}) {
		t.Errorf("repeat track --json = %+v, want ok/existing/%s", env, id)
	}

	steps := []struct {
		name         string
		key          string
		value        any
		wantLocated  int
		wantObserved int
	}{
		{"branch", "branch", "feat/other", 1, 0},
		{"issue", "issue", map[string]any{"num": 7, "title": "Ledger"}, 2, 0},
		{"pr", "pr", map[string]any{"num": 9}, 3, 0},
		{"blocking", "blocking", true, 3, 1},
	}
	for _, s := range steps {
		in[s.key] = s.value
		out, err := execDecision(t, dvJSON(t, in), "track")
		if err != nil {
			t.Fatalf("track with a changed %s: %v\n%s", s.name, err, out)
		}
		if got := dvLines(out)[0]; got != id {
			t.Errorf("changed %s: stdout line 1 = %q, want the existing id %q", s.name, got, id)
		}
		located, observed := len(dvEvents(t, inner, id, "located")), len(dvEvents(t, inner, id, "observed"))
		if located != s.wantLocated || observed != s.wantObserved {
			t.Errorf("after a changed %s: located=%d observed=%d, want %d and %d", s.name, located, observed, s.wantLocated, s.wantObserved)
		}
	}
	if n := len(dvRoots(t, inner)); n != 1 {
		t.Errorf("roots after relocations = %d, want 1", n)
	}

	before := dvAllRecords(t, inner)
	in["bogus"] = 1
	if _, err := execDecision(t, dvJSON(t, in), "track"); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Errorf("track with an unknown key: err = %v, want a strict-decode refusal naming the key", err)
	}
	if n := dvAllRecords(t, inner); n != before {
		t.Errorf("a refused track wrote %d record(s)", n-before)
	}
}

func TestDecisionTrack_StackedBranchesOneDecision(t *testing.T) {
	_, _, inner := dvSetup(t)

	const path = ".designs/822/design-doc.md"
	in := map[string]any{
		"kind":        "doc",
		"title":       dvTitle,
		"question":    dvQuestion + "\nThe rest of the paragraph.",
		"options":     dvOptionsJSON("a", "b"),
		"source":      map[string]any{"label": "doc", "file": path, "section": "Open questions"},
		"raised_by":   "alice",
		"branch":      "feat/a",
		"destination": map[string]any{"file": path, "section": "Open questions"},
	}
	out, err := execDecision(t, dvJSON(t, in), "track")
	if err != nil {
		t.Fatalf("track on branch A: %v\n%s", err, out)
	}
	id := dvLines(out)[0]
	roots := dvRoots(t, inner)
	if len(roots) != 1 || roots[0].ID != id {
		t.Fatalf("roots = %d, line 1 = %q; want one root with that id", len(roots), id)
	}
	// Computed outside Go: printf '.designs/822/design-doc.md\0should we ship the ledger in phase 1?' | sha1sum
	if !dvHasLabel(roots[0].Labels, "src:doc:aba27b5c58ac") {
		t.Errorf("root labels = %v, want src:doc:aba27b5c58ac", roots[0].Labels)
	}

	sameKey := []struct {
		name   string
		mutate func()
	}{
		{"branch B", func() { in["branch"] = "feat/b" }},
		{"whitespace and case variant of line 1", func() {
			in["question"] = "  SHOULD   we\tship the Ledger in phase 1?  \nA different second line."
		}},
		{"different section", func() {
			in["source"] = map[string]any{"label": "doc", "file": path, "section": "Decisions"}
			in["destination"] = map[string]any{"file": path, "section": "Decisions"}
		}},
	}
	for _, row := range sameKey {
		row.mutate()
		out, err := execDecision(t, dvJSON(t, in), "track")
		if err != nil {
			t.Fatalf("%s: %v\n%s", row.name, err, out)
		}
		if got := dvLines(out); len(got) < 2 || got[0] != id || got[1] != "existing" {
			t.Errorf("%s: stdout = %q, want %q then existing", row.name, out, id)
		}
		if n := len(dvRoots(t, inner)); n != 1 {
			t.Errorf("%s: roots = %d, want 1", row.name, n)
		}
	}

	in["source"] = map[string]any{"label": "doc", "file": "docs/other.md", "section": "Decisions"}
	in["destination"] = map[string]any{"file": "docs/other.md", "section": "Decisions"}
	out, err = execDecision(t, dvJSON(t, in), "track")
	if err != nil {
		t.Fatalf("different path: %v\n%s", err, out)
	}
	if got := dvLines(out); got[0] == id || len(got) != 1 {
		t.Errorf("different path: stdout = %q, want one line with a NEW id", out)
	}
	if n := len(dvRoots(t, inner)); n != 2 {
		t.Errorf("different path: roots = %d, want 2", n)
	}
}

func TestDecisionTrack_CitedMailMustBeEscalationMail(t *testing.T) {
	_, _, inner := dvSetup(t)
	toSupervisor := dvSeedMail(t, inner, "alice", "supervisor")
	toManager := dvSeedMail(t, inner, "bob", "manager")
	toAlice := dvSeedMail(t, inner, "bob", "alice")
	notMail, err := inner.Create(context.Background(), issuestore.CreateParams{
		Title: "a plain bead", Assignee: "supervisor", Type: issuestore.TypeTask, Labels: []string{"from:carol"},
	})
	if err != nil {
		t.Fatal(err)
	}
	withRaisedBy := dvSeedMail(t, inner, "alice", "supervisor")

	track := func(mailID, question string, extra map[string]any) (string, error) {
		in := map[string]any{
			"kind":     "mail",
			"title":    dvTitle,
			"question": question,
			"options":  dvOptionsJSON("a", "b"),
			"source":   map[string]any{"label": "mail", "mail_id": mailID},
		}
		for k, v := range extra {
			in[k] = v
		}
		return execDecision(t, dvJSON(t, in), "track", "--json")
	}

	for _, ok := range []struct {
		mailID, raiser string
	}{{toSupervisor, "alice"}, {toManager, "bob"}} {
		out, err := track(ok.mailID, "Accepted from "+ok.raiser+"?", nil)
		if err != nil {
			t.Fatalf("track citing %s: %v", ok.mailID, err)
		}
		env := dvEnvelope(t, out)
		if env.State != "ok" || env.ID == "" {
			t.Errorf("track citing an escalation mail %s = %+v, want state ok with an id", ok.mailID, env)
			continue
		}
		iss, err := inner.Get(context.Background(), env.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !dvHasLabel(iss.Labels, "raised-by:"+ok.raiser) {
			t.Errorf("root for mail %s labels = %v, want raised-by:%s (the mail's from: label)", ok.mailID, iss.Labels, ok.raiser)
		}
		if d := dvRootDesc(t, inner, env.ID); d.RaisedBy != ok.raiser {
			t.Errorf("root for mail %s raised_by = %q, want %q", ok.mailID, d.RaisedBy, ok.raiser)
		}
	}

	refused := []struct {
		name   string
		mailID string
		extra  map[string]any
	}{
		{"mail to a non-escalation mailbox", toAlice, nil},
		{"record without mail:true", notMail.ID, nil},
		{"unknown id", "mem-9999", nil},
		{"raised_by supplied beside a cited mail", withRaisedBy, map[string]any{"raised_by": "carol"}},
	}
	for _, row := range refused {
		before := dvAllRecords(t, inner)
		out, err := track(row.mailID, "Refused: "+row.name+"?", row.extra)
		if err != nil {
			t.Fatalf("%s: --json must exit 0, got %v", row.name, err)
		}
		if env := dvEnvelope(t, out); env.State != "refused" || env.Reason == "" {
			t.Errorf("%s: envelope = %+v, want state refused with a reason", row.name, env)
		}
		if n := dvAllRecords(t, inner); n != before {
			t.Errorf("%s: a refusal wrote %d record(s)", row.name, n-before)
		}
	}
}

func TestDecisionTrack_RefusesBadDestinationFile(t *testing.T) {
	_, _, inner := dvSetup(t)
	track := func(i int, dest string) (string, error) {
		in := map[string]any{
			"kind":        "doc",
			"title":       dvTitle,
			"question":    fmt.Sprintf("Destination question %d?", i),
			"options":     dvOptionsJSON("a", "b"),
			"source":      map[string]any{"label": "doc", "file": "docs/x.md", "section": "Questions"},
			"raised_by":   "alice",
			"destination": map[string]any{"file": dest, "section": "Questions"},
		}
		return execDecision(t, dvJSON(t, in), "track", "--json")
	}
	for i, dest := range []string{"/abs/x.md", "a/../b.md", "..", "docs/x.txt", "docs/x.md.bak"} {
		before := dvAllRecords(t, inner)
		out, err := track(i, dest)
		if err != nil {
			t.Fatalf("destination %q: --json must exit 0, got %v", dest, err)
		}
		if env := dvEnvelope(t, out); env.State != "refused" {
			t.Errorf("destination %q: envelope = %+v, want state refused", dest, env)
		}
		if n := dvAllRecords(t, inner); n != before {
			t.Errorf("destination %q: a refusal wrote %d record(s)", dest, n-before)
		}
	}
	out, err := track(99, "docs/x.md")
	if err != nil {
		t.Fatalf("docs/x.md: %v", err)
	}
	env := dvEnvelope(t, out)
	if env.State != "ok" || env.ID == "" {
		t.Fatalf("destination docs/x.md: envelope = %+v, want state ok", env)
	}
	if d := dvRootDesc(t, inner, env.ID); d.Destination.File != "docs/x.md" {
		t.Errorf("accepted root destination.file = %q, want docs/x.md", d.Destination.File)
	}
}

// dvDocTrack is a doc track of docs/plan.md; dest nil leaves the destination key out.
func dvDocTrack(question string, dest map[string]any) map[string]any {
	in := map[string]any{
		"kind":      "doc",
		"title":     dvTitle,
		"question":  question,
		"options":   dvOptionsJSON("a", "b"),
		"source":    map[string]any{"label": "doc", "file": "docs/plan.md", "section": "Open questions"},
		"raised_by": "alice",
		"branch":    "feat/plan",
	}
	if dest != nil {
		in["destination"] = dest
	}
	return in
}

func TestDecisionTrack_DocWithoutDestinationFileRefused(t *testing.T) {
	_, _, inner := dvSetup(t)
	for i, row := range []struct {
		name string
		dest map[string]any
	}{
		{"no destination", nil},
		{"a destination naming only a section", map[string]any{"section": "Open questions"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := dvAllRecords(t, inner)
			out, err := execDecision(t, dvJSON(t, dvDocTrack(fmt.Sprintf("Where does answer %d go?", i), row.dest)), "track")
			if err == nil || !strings.Contains(err.Error(), "destination.file") {
				t.Errorf("track: err = %v, stdout %q; want a refusal naming destination.file (a doc decision needs one)", err, out)
			}
			if n := dvAllRecords(t, inner); n != before {
				t.Errorf("track: a refused doc track wrote %d record(s)", n-before)
			}

			before = dvAllRecords(t, inner)
			out, err = execDecision(t, dvJSON(t, dvDocTrack(fmt.Sprintf("Where does the JSON answer %d go?", i), row.dest)), "track", "--json")
			if err != nil {
				t.Fatalf("track --json must exit 0, got %v", err)
			}
			if env := dvEnvelope(t, out); env.State != "refused" || !strings.Contains(env.Reason, "destination.file") {
				t.Errorf("track --json = %+v, want state refused with a reason naming destination.file", env)
			}
			if n := dvAllRecords(t, inner); n != before {
				t.Errorf("track --json: a refused doc track wrote %d record(s)", n-before)
			}
		})
	}
}

func TestDecisionTrack_DestinationFileRuleIsDocOnly(t *testing.T) {
	root, _, inner := dvSetup(t)
	accepted := func(t *testing.T, in map[string]any) string {
		t.Helper()
		out, err := execDecision(t, dvJSON(t, in), "track")
		if err != nil {
			t.Fatalf("track: %v\n%s", err, out)
		}
		return dvLines(out)[0]
	}

	t.Run("a doc destination is recorded as given, never replaced by the source", func(t *testing.T) {
		id := accepted(t, dvDocTrack("Which file holds the answer?", map[string]any{"file": "docs/decisions.md", "section": "Log"}))
		want := decision.Destination{Method: decision.MethodDoc, File: "docs/decisions.md", Section: "Log"}
		if got := dvRootDesc(t, inner, id).Destination; got != want {
			t.Errorf("recorded destination = %+v, want %+v", got, want)
		}
	})

	t.Run("a mail track needs no destination", func(t *testing.T) {
		mailID := dvSeedMail(t, inner, "alice", "supervisor")
		id := accepted(t, map[string]any{
			"kind": "mail", "title": dvTitle, "question": "Which cache key?", "options": dvOptionsJSON("a", "b"),
			"source": map[string]any{"label": "mail", "mail_id": mailID},
		})
		want := decision.Destination{Method: decision.MethodMail, Target: "alice"}
		if got := dvRootDesc(t, inner, id).Destination; got != want {
			t.Errorf("recorded destination = %+v, want %+v (a mail answer goes to its raiser)", got, want)
		}
	})

	t.Run("a review track needs no destination", func(t *testing.T) {
		id := accepted(t, map[string]any{
			"kind": "review", "title": dvTitle, "question": "Which log level?", "options": dvOptionsJSON("a", "b"),
			"source": map[string]any{"label": "review"}, "raised_by": "alice", "pr": map[string]any{"num": 9},
		})
		if got := dvRootDesc(t, inner, id).Destination; got.Method != decision.MethodReview || got.File != "" {
			t.Errorf("recorded destination = %+v, want method review and no file", got)
		}
	})

	t.Run("a gate track needs no destination.file", func(t *testing.T) {
		instance, _ := dvSeedInstance(t, inner, "alice", "web-design")
		writeRuntimeFile(t, dvAgentDir(root, "alice"), "hooked_formula", instance)
		mailID := dvSeedMail(t, inner, "alice", "supervisor")
		id := accepted(t, map[string]any{
			"kind": "gate", "title": "Release the design gate?", "question": "Does the prototype pass review?",
			"source": map[string]any{"label": "gate", "file": ".designs/x/prototype-v1/feedback-form.md", "mail_id": mailID},
		})
		if got := dvRootDesc(t, inner, id).Destination; got.Method != decision.MethodGate || got.File != "" {
			t.Errorf("recorded destination = %+v, want method gate and no file (a gate with no file is legitimate)", got)
		}
	})
}

func TestDecisionTrack_RetrackDestination(t *testing.T) {
	const question = "Which store holds the cache?"
	recorded := decision.Destination{Method: decision.MethodDoc, File: "docs/plan.md", Section: "Open questions"}
	setup := func(t *testing.T) (*memstore.Store, map[string]any, string) {
		t.Helper()
		_, _, inner := dvSetup(t)
		in := dvDocTrack(question, map[string]any{"file": recorded.File, "section": recorded.Section})
		out, err := execDecision(t, dvJSON(t, in), "track")
		if err != nil {
			t.Fatalf("first track: %v\n%s", err, out)
		}
		return inner, in, dvLines(out)[0]
	}
	existing := func(t *testing.T, inner *memstore.Store, in map[string]any, id string) {
		t.Helper()
		events := len(dvEvents(t, inner, id, ""))
		out, err := execDecision(t, dvJSON(t, in), "track")
		if err != nil {
			t.Fatalf("re-track: %v\n%s", err, out)
		}
		if got := dvLines(out); len(got) != 2 || got[0] != id || got[1] != "existing" {
			t.Errorf("re-track stdout = %q, want %q then existing", out, id)
		}
		if n := len(dvEvents(t, inner, id, "")); n != events {
			t.Errorf("re-track appended %d event(s); nothing it records changed", n-events)
		}
		if got := dvRootDesc(t, inner, id).Destination; got != recorded {
			t.Errorf("recorded destination = %+v, want %+v", got, recorded)
		}
	}

	t.Run("a different destination.file is refused and writes nothing", func(t *testing.T) {
		inner, in, id := setup(t)
		in["destination"] = map[string]any{"file": "docs/other.md", "section": recorded.Section}
		in["branch"] = "feat/other"

		before := dvAllRecords(t, inner)
		out, err := execDecision(t, dvJSON(t, in), "track")
		if err == nil || !strings.Contains(err.Error(), recorded.File) {
			t.Errorf("re-track naming docs/other.md: err = %v, stdout %q; want a refusal naming the recorded destination %s (the root record is immutable, DD:762)", err, out, recorded.File)
		}
		if n := dvAllRecords(t, inner); n != before {
			t.Errorf("a refused re-track wrote %d record(s); want none, not even the changed branch's located event", n-before)
		}

		before = dvAllRecords(t, inner)
		out, err = execDecision(t, dvJSON(t, in), "track", "--json")
		if err != nil {
			t.Fatalf("re-track --json must exit 0, got %v", err)
		}
		if env := dvEnvelope(t, out); env.State != "refused" || !strings.Contains(env.Reason, recorded.File) {
			t.Errorf("re-track --json = %+v, want state refused with a reason naming %s", env, recorded.File)
		}
		if n := dvAllRecords(t, inner); n != before {
			t.Errorf("a refused re-track --json wrote %d record(s)", n-before)
		}
		if got := dvRootDesc(t, inner, id).Destination; got != recorded {
			t.Errorf("recorded destination = %+v, want %+v", got, recorded)
		}
	})

	t.Run("an omitted destination keeps the recorded one", func(t *testing.T) {
		inner, in, id := setup(t)
		delete(in, "destination")
		existing(t, inner, in, id)
	})

	t.Run("a different section of the same file stays existing", func(t *testing.T) {
		inner, in, id := setup(t)
		in["destination"] = map[string]any{"file": recorded.File, "section": "Decisions"}
		existing(t, inner, in, id)
	})
}

func TestDecisionTrack_GateNeedsOwningFormula(t *testing.T) {
	root, _, inner := dvSetup(t)
	ctx := context.Background()
	aliceDir := dvAgentDir(root, "alice")
	const refusalPrefix = "decision kind gate needs the raising run's formula: "

	gate := func(formPath string, source map[string]any, extra map[string]any) (string, error) {
		source["label"] = "gate"
		source["file"] = formPath
		in := map[string]any{
			"kind":        "gate",
			"title":       "Release the design gate?",
			"question":    "Does the prototype pass review?",
			"source":      source,
			"destination": map[string]any{"file": formPath},
		}
		for k, v := range extra {
			in[k] = v
		}
		return execDecision(t, dvJSON(t, in), "track")
	}

	instance, step := dvSeedInstance(t, inner, "alice", "web-design")
	writeRuntimeFile(t, aliceDir, "hooked_formula", instance)
	mailID := dvSeedMail(t, inner, "alice", "supervisor")
	out, err := gate(".designs/x/prototype-v1/feedback-form.md", map[string]any{"mail_id": mailID}, nil)
	if err != nil {
		t.Fatalf("gate with an owning run: %v\n%s", err, out)
	}
	id := dvLines(out)[0]
	d := dvRootDesc(t, inner, id)
	if d.Run.Formula != "web-design" || d.Run.Instance != instance || d.Run.Step != step {
		t.Errorf("gate root run = %+v, want formula web-design, instance %s, step %s", d.Run, instance, step)
	}

	refusals := []struct {
		name  string
		setup func() (source map[string]any, extra map[string]any)
	}{
		{"no mail id", func() (map[string]any, map[string]any) {
			return map[string]any{}, map[string]any{"raised_by": "alice"}
		}},
		{"instance created after the mail", func() (map[string]any, map[string]any) {
			m := dvSeedMail(t, inner, "alice", "supervisor")
			later, _ := dvSeedInstance(t, inner, "alice", "web-design")
			writeRuntimeFile(t, aliceDir, "hooked_formula", later)
			return map[string]any{"mail_id": m}, nil
		}},
		{"instance closed", func() (map[string]any, map[string]any) {
			closed, _ := dvSeedInstance(t, inner, "alice", "web-design")
			m := dvSeedMail(t, inner, "alice", "supervisor")
			if err := inner.Close(ctx, closed, ""); err != nil {
				t.Fatal(err)
			}
			writeRuntimeFile(t, aliceDir, "hooked_formula", closed)
			return map[string]any{"mail_id": m}, nil
		}},
	}
	for i, row := range refusals {
		source, extra := row.setup()
		before := dvAllRecords(t, inner)
		_, err := gate(fmt.Sprintf(".designs/refused-%d/prototype-v1/feedback-form.md", i), source, extra)
		if err == nil || !strings.HasPrefix(err.Error(), refusalPrefix) || len(err.Error()) == len(refusalPrefix) {
			t.Errorf("%s: err = %v, want %q followed by why", row.name, err, refusalPrefix+"<why>")
		}
		if n := dvAllRecords(t, inner); n != before {
			t.Errorf("%s: a refusal wrote %d record(s)", row.name, n-before)
		}
	}
}

func TestDecisionAnswer_AgentSessionRefusedNoEvent(t *testing.T) {
	root, fake, inner := dvSetup(t)
	id := dvSeedRoot(t, inner, dvRoot{})
	dvAsAgentViaTmux(t, root, fake, "alice")
	before := len(dvEvents(t, inner, id, ""))
	const refusal = "af decision answer is for the supervisor or the operator"

	if _, err := execDecision(t, "", "answer", id, "--choice", "a"); err == nil || err.Error() != refusal {
		t.Errorf("agent answer: err = %v, want %q", err, refusal)
	}
	out, err := execDecision(t, "", "answer", id, "--choice", "a", "--json")
	if err != nil {
		t.Fatalf("agent answer --json must exit 0, got %v", err)
	}
	if env := dvEnvelope(t, out); env != (decisionVerbJSON{State: "refused", Reason: refusal, ID: id}) {
		t.Errorf("agent answer --json = %+v, want refused / %q / %s", env, refusal, id)
	}
	h8 := "af decision answer was run inside agent session af-alice; only the operator can answer. " +
		"If this came from the web console, restart the console from an operator shell"
	if _, err := execDecision(t, "", "answer", id, "--choice", "a", "--via", "web"); err == nil || err.Error() != h8 {
		t.Errorf("agent answer --via web: err = %v, want %q", err, h8)
	}
	if n := len(dvEvents(t, inner, id, "")); n != before {
		t.Errorf("a refused answer changed the event count %d -> %d", before, n)
	}
	if n := len(dvMailbox(t, inner, "supervisor")); n != 0 {
		t.Errorf("a refused answer woke the supervisor (%d mail)", n)
	}
}

func TestDecisionAnswer_RaceOneCountedSecondSuperseded(t *testing.T) {
	_, _, inner := dvSetup(t)
	racer := &dvRacingStore{Store: inner}
	dvInstallStore(t, racer)

	id := dvSeedRoot(t, inner, dvRoot{})
	racer.armed = true
	_, err := execDecision(t, "", "answer", id, "--choice", "a")
	if racer.winner.ID == "" {
		t.Fatalf("answer never wrote an answered event through the decision store (err = %v)", err)
	}
	want := fmt.Sprintf("decision %s was answered first (web, %s); your answer is kept as superseded", id, dvAt(racer.winner))
	if err == nil || err.Error() != want {
		t.Errorf("racing answer: err = %v, want %q", err, want)
	}
	answers := dvEvents(t, inner, id, "answered")
	if len(answers) != 2 {
		t.Fatalf("answered events = %d, want both the winner and the superseded answer stored", len(answers))
	}
	rootIss, err := inner.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	d, err := decision.Fold(rootIss, dvEvents(t, inner, id, ""))
	if err != nil {
		t.Fatalf("Fold: %v", err)
	}
	if d.Answer == nil || d.Answer.Choice != "b" || d.Answer.Via != "web" {
		t.Errorf("fold counted %+v, want the winner (choice b via web)", d.Answer)
	}
	if len(d.Superseded) != 1 || d.Superseded[0].Choice != "a" {
		t.Errorf("fold superseded = %+v, want the verb's own answer (choice a)", d.Superseded)
	}
	if n := len(dvMailbox(t, inner, "supervisor")); n != 0 {
		t.Errorf("a superseded answer woke the supervisor (%d mail); the winner already did", n)
	}

	id2 := dvSeedRoot(t, inner, dvRoot{title: "Second race"})
	racer.armed = true
	out, err := execDecision(t, "", "answer", id2, "--choice", "a", "--json")
	if err != nil {
		t.Fatalf("racing answer --json must exit 0, got %v", err)
	}
	if racer.winner.Parent != id2 {
		t.Fatalf("the second race never reached the decision store's Create")
	}
	env := dvEnvelope(t, out)
	wantReason := fmt.Sprintf("decision %s was answered first (web, %s); your answer is kept as superseded", id2, dvAt(racer.winner))
	if env != (decisionVerbJSON{State: "superseded", Reason: wantReason, ID: id2}) {
		t.Errorf("racing answer --json = %+v, want superseded / %q / %s", env, wantReason, id2)
	}
	if n := len(dvEvents(t, inner, id2, "answered")); n != 2 {
		t.Errorf("--json race: answered events = %d, want 2", n)
	}
}

func TestDecisionAnswer_WithdrawnRefused(t *testing.T) {
	_, _, inner := dvSetup(t)
	id := dvSeedRoot(t, inner, dvRoot{})
	dvSeedEvent(t, inner, id, decision.WithdrawnEvent{Actor: "supervisor", Via: "chat", Reason: "the branch is gone"})
	want := fmt.Sprintf("decision %s was withdrawn (the branch is gone)", id)

	if _, err := execDecision(t, "", "answer", id, "--choice", "a"); err == nil || err.Error() != want {
		t.Errorf("answer on a withdrawn decision: err = %v, want %q", err, want)
	}
	out, err := execDecision(t, "", "answer", id, "--choice", "a", "--json")
	if err != nil {
		t.Fatalf("--json must exit 0, got %v", err)
	}
	if env := dvEnvelope(t, out); env != (decisionVerbJSON{State: "refused", Reason: want, ID: id}) {
		t.Errorf("answer --json on a withdrawn decision = %+v, want refused / %q", env, want)
	}
	if n := len(dvEvents(t, inner, id, "answered")); n != 0 {
		t.Errorf("a refused answer wrote %d answered event(s)", n)
	}
}

func TestDecisionAnswer_ChoiceMustMatchCurrentOptions(t *testing.T) {
	_, _, inner := dvSetup(t)
	id := dvSeedRoot(t, inner, dvRoot{})
	notOption := func(k, keys string) string {
		return fmt.Sprintf("--choice %q is not one of this decision's options (%s)", k, keys)
	}
	refuse := func(name, want string, args ...string) {
		t.Helper()
		before := len(dvEvents(t, inner, id, ""))
		_, err := execDecision(t, "", append([]string{"answer", id}, args...)...)
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", name, err, want)
		}
		if n := len(dvEvents(t, inner, id, "")); n != before {
			t.Errorf("%s: a refusal wrote %d event(s)", name, n-before)
		}
	}

	refuse("choice outside the root's options", notOption("c", "a, b"), "--choice", "c")

	xy := []decision.Option{{Key: "x", Label: "Ex"}, {Key: "y", Label: "Why"}}
	dvSeedEvent(t, inner, id, decision.RestatedEvent{Actor: "supervisor", Via: "chat", Title: "Restated", Question: "Which one?", Options: xy})
	refuse("root option after a restate", notOption("a", "x, y"), "--choice", "a")

	dvSeedEvent(t, inner, id, decision.RestatedEvent{Actor: "supervisor", Via: "chat", Unable: true, Note: "could not restate it"})
	refuse("root option after a later --unable", notOption("a", "x, y"), "--choice", "a")

	refuse("neither --choice nor --note", "af decision answer needs --choice or --note")

	out, err := execDecision(t, "", "answer", id, "--choice", "x")
	if err != nil {
		t.Fatalf("--choice x after the restate: %v\n%s", err, out)
	}
	answers := dvEvents(t, inner, id, "answered")
	if len(answers) != 1 {
		t.Fatalf("answered events = %d, want 1", len(answers))
	}
	var p decision.AnsweredEvent
	if err := json.Unmarshal([]byte(answers[0].Description), &p); err != nil || p.Choice != "x" {
		t.Errorf("answered payload = %s (err %v), want choice x", answers[0].Description, err)
	}
}

func TestDecisionRaise_CapOptionsAndOutput(t *testing.T) {
	root, _, inner := dvSetup(t)

	for i := 0; i < 18; i++ {
		dvSeedRoot(t, inner, dvRoot{title: fmt.Sprintf("open %d", i)})
	}
	rephrasing := dvSeedRoot(t, inner, dvRoot{title: "rephrasing"})
	dvSeedEvent(t, inner, rephrasing, decision.RephraseRequestedEvent{Actor: "operator", Via: "cli", Asked: "Which ledger?"})
	withdrawn := dvSeedRoot(t, inner, dvRoot{title: "withdrawn"})
	dvSeedEvent(t, inner, withdrawn, decision.WithdrawnEvent{Actor: "operator", Via: "cli", Reason: "moot"})
	answered := dvSeedRoot(t, inner, dvRoot{title: "answered"})
	dvSeedEvent(t, inner, answered, decision.AnsweredEvent{Actor: "operator", Via: "cli", Choice: "a"})
	dvSeedRoot(t, inner, dvRoot{title: "bob 1", raisedBy: "bob"})
	dvSeedRoot(t, inner, dvRoot{title: "bob 2", raisedBy: "bob"})
	dvSeedRoot(t, inner, dvRoot{title: "scanned", detected: "scan"})

	dvAsAgent(t, root, "alice")
	out, err := execDecision(t, "", "raise", "--title", "the twentieth", "--question", "Twentieth?", "--option", "a=Yes")
	if err != nil {
		t.Fatalf("raise at 19 open (withdrawn, answered, bob's and scan decisions must not count): %v\n%s", err, out)
	}
	id := dvLines(out)[0]
	if iss, err := inner.Get(context.Background(), id); err != nil || iss.Title != "the twentieth" {
		t.Fatalf("raise stdout line 1 = %q, want the new root's id alone (Get err %v)", id, err)
	}

	rootsBefore := len(dvRoots(t, inner))
	const capLine = "alice already has 20 open decisions; the operator must answer or withdraw one first"
	if _, err := execDecision(t, "", "raise", "--title", "the twenty-first", "--question", "One more?"); err == nil || err.Error() != capLine {
		t.Errorf("21st raise: err = %v, want %q", err, capLine)
	}
	if n := len(dvRoots(t, inner)); n != rootsBefore {
		t.Errorf("the capped raise wrote %d root(s)", n-rootsBefore)
	}

	dvAsAgent(t, root, "bob")
	out, err = execDecision(t, "", "raise", "--title", "ordered", "--question", "Order?",
		"--option", "b=Second", "--option", "a=First", "--implication", "a=It ships")
	if err != nil {
		t.Fatalf("bob raise with options: %v\n%s", err, out)
	}
	wantOpts := []decision.Option{{Key: "b", Label: "Second"}, {Key: "a", Label: "First", Implication: "It ships"}}
	if got := dvRootDesc(t, inner, dvLines(out)[0]).Options; fmt.Sprint(got) != fmt.Sprint(wantOpts) {
		t.Errorf("options = %+v, want %+v (kept in order, implication joined by key)", got, wantOpts)
	}

	long := strings.Repeat("é", 4100)
	out, err = execDecision(t, "", "raise", "--title", "long excerpt", "--question", "Long?", "--excerpt", long, "--issue", "12")
	if err != nil {
		t.Fatalf("raise with a long excerpt and --issue 12: %v\n%s", err, out)
	}
	d := dvRootDesc(t, inner, dvLines(out)[0])
	if utf8.RuneCountInString(d.Excerpt) != 4000 || d.Excerpt != strings.Repeat("é", 4000) {
		t.Errorf("excerpt = %d runes, want the first 4000 runes", utf8.RuneCountInString(d.Excerpt))
	}
	if d.Issue == nil || d.Issue.Num != 12 {
		t.Errorf("--issue 12 recorded issue = %+v, want num 12", d.Issue)
	}

	refused := []struct {
		name string
		args []string
	}{
		{"duplicate key", []string{"--option", "a=One", "--option", "a=Two"}},
		{"implication with no option", []string{"--option", "a=One", "--implication", "b=Orphan"}},
		{"33-character key", []string{"--option", strings.Repeat("k", 33) + "=Long"}},
		{"spaced key", []string{"--option", "a b=Spaced"}},
		{"--issue 0", []string{"--issue", "0"}},
		{"--issue -1", []string{"--issue", "-1"}},
		{"--issue abc", []string{"--issue", "abc"}},
		{"--issue #12", []string{"--issue", "#12"}},
	}
	for _, row := range refused {
		before := dvAllRecords(t, inner)
		args := append([]string{"raise", "--title", "refused " + row.name, "--question", "Refused?"}, row.args...)
		if _, err := execDecision(t, "", args...); err == nil {
			t.Errorf("%s: raise accepted it", row.name)
		}
		if n := dvAllRecords(t, inner); n != before {
			t.Errorf("%s: a refused raise wrote %d record(s)", row.name, n-before)
		}
	}
}

func TestDecisionRaise_PartialFailureCompensates(t *testing.T) {
	root, _, inner := dvSetup(t)
	dvInstallStore(t, dvEventFailingStore{inner})
	dvAsAgent(t, root, "alice")

	if _, err := execDecision(t, "", "raise", "--title", dvTitle, "--question", dvQuestion); err == nil {
		t.Errorf("raise whose raised event failed exited 0; K12's fallback would not fire")
	}
	roots := dvRoots(t, inner)
	if len(roots) != 1 {
		t.Fatalf("roots = %d, want the one compensated root", len(roots))
	}
	if roots[0].Status != issuestore.StatusClosed || roots[0].CloseReason != "decision-raise-incomplete" {
		t.Errorf("compensated root status=%s reason=%q, want closed with decision-raise-incomplete", roots[0].Status, roots[0].CloseReason)
	}

	out, err := execDecision(t, "", "raise", "--title", "second", "--question", "Second?", "--json")
	if err != nil {
		t.Fatalf("raise --json must exit 0 even when compensated, got %v", err)
	}
	if env := dvEnvelope(t, out); env.State != "error" {
		t.Errorf("compensated raise --json = %+v, want state error", env)
	}
	for _, r := range dvRoots(t, inner) {
		if r.Status != issuestore.StatusClosed || r.CloseReason != "decision-raise-incomplete" {
			t.Errorf("root %s left %s (reason %q), want closed decision-raise-incomplete", r.ID, r.Status, r.CloseReason)
		}
	}

	dvAsOperator(t, root)
	out, err = execDecision(t, "", "list", "--json")
	if err != nil {
		t.Fatalf("list --json: %v", err)
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		t.Fatalf("list --json is not JSON: %v\n%s", err, out)
	}
	if string(page["state"]) != `"ok"` || string(page["open"]) != "[]" || string(page["integrity"]) != "[]" {
		t.Errorf("list after compensation: state=%s open=%s integrity=%s, want ok, [] and []",
			page["state"], page["open"], page["integrity"])
	}
}

func TestDecisionRaise_FromWorktreeRootResolvesRun(t *testing.T) {
	root, _, inner := dvSetup(t)
	wtRoot := filepath.Join(root, ".agentfactory", "worktrees", "wt-x")
	wtAgentDir := filepath.Join(wtRoot, ".agentfactory", "agents", "alice")
	if err := os.MkdirAll(wtAgentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtRoot, ".agentfactory", ".factory-root"), []byte(root), 0o644); err != nil {
		t.Fatal(err)
	}
	instance, step := dvSeedInstance(t, inner, "alice", "f1")
	writeRuntimeFile(t, wtAgentDir, "hooked_formula", instance)
	writeRuntimeFile(t, wtAgentDir, "worktree_id", "wt-x")

	t.Setenv("AF_ROLE", "alice")
	t.Setenv("TMUX", "")
	t.Chdir(wtRoot)
	out, err := execDecision(t, "", "raise", "--title", dvTitle, "--question", dvQuestion)
	if err != nil {
		t.Fatalf("raise from the worktree root: %v\n%s", err, out)
	}
	lines := dvLines(out)
	id := lines[0]
	want := decision.Run{Instance: instance, Step: step, Worktree: "wt-x", Formula: "f1"}
	if got := dvRootDesc(t, inner, id).Run; got != want {
		t.Errorf("run recorded from the worktree root = %+v, want %+v (M2)", got, want)
	}
	if len(lines) != 2 {
		t.Errorf("a raise with a run prints %d lines, want the id and the wake line:\n%s", len(lines), out)
	}

	dvAsAgent(t, root, "bob")
	out, err = execDecision(t, "", "raise", "--title", "no run", "--question", "Anyone?")
	if err != nil {
		t.Fatalf("raise with no run anywhere: %v\n%s", err, out)
	}
	lines = dvLines(out)
	if len(lines) != 3 {
		t.Fatalf("raise with no run prints %d lines, want 3 (id, wake, no-run):\n%s", len(lines), out)
	}
	if _, err := inner.Get(context.Background(), lines[0]); err != nil {
		t.Errorf("line 1 = %q is not the raised id: %v", lines[0], err)
	}
	if !strings.Contains(lines[1], "DECISION "+lines[0]+" raised: no run") {
		t.Errorf("line 2 = %q, want the wake line", lines[1])
	}
	const noRun = "no formula run recorded: "
	if !strings.HasPrefix(lines[2], noRun) || len(lines[2]) == len(noRun) {
		t.Errorf("line 3 = %q, want %q followed by the reason", lines[2], noRun+"<reason>")
	}

	out, err = execDecision(t, "", "raise", "--title", "no run json", "--question", "Anyone there?", "--json")
	if err != nil {
		t.Fatalf("raise --json with no run: %v", err)
	}
	if env := dvEnvelope(t, out); env.State != "ok" || env.ID == "" || !strings.HasPrefix(env.Reason, noRun) {
		t.Errorf("raise --json with no run = %+v, want state ok, an id, and the no-run line in reason", env)
	}
}

func TestDecisionVerbs_JSONEnvelope(t *testing.T) {
	root, _, inner := dvSetup(t)
	racer := &dvRacingStore{Store: inner}
	dvInstallStore(t, racer)

	answered := func(title string) string {
		id := dvSeedRoot(t, inner, dvRoot{title: title})
		dvSeedEvent(t, inner, id, decision.AnsweredEvent{Actor: "operator", Via: "cli", Choice: "a"})
		return id
	}
	restate := dvJSON(t, map[string]any{"title": "Restated", "question": "Which?", "options": dvOptionsJSON("x", "y")})
	docTrack := func(q string) string {
		return dvJSON(t, map[string]any{
			"kind": "doc", "title": dvTitle, "question": q, "options": dvOptionsJSON("a", "b"),
			"source":    map[string]any{"label": "doc", "file": "docs/plan.md", "section": "Q"},
			"raised_by": "alice", "destination": map[string]any{"file": "docs/plan.md", "section": "Q"},
		})
	}
	operator := func() { dvAsOperator(t, root) }
	agent := func() { dvAsAgent(t, root, "alice") }

	type row struct {
		name   string
		as     func()
		stdin  string
		args   []string
		want   string
		wantID string
		armed  bool
		broken bool
	}
	open := func(title string) string { return dvSeedRoot(t, inner, dvRoot{title: title}) }
	rows := []row{
		{name: "raise ok", as: agent, args: []string{"raise", "--title", "env", "--question", "Env?"}, want: "ok"},
		{name: "raise refused", as: operator, args: []string{"raise", "--title", "env", "--question", "Env?"}, want: "refused"},
		{name: "track ok", as: operator, stdin: docTrack("Envelope ok?"), args: []string{"track"}, want: "ok"},
		{name: "track refused", as: agent, stdin: docTrack("Envelope refused?"), args: []string{"track"}, want: "refused"},
	}
	idVerbs := []struct {
		verb  string
		stdin string
		args  []string
		ok    func(string) string
	}{
		{"answer", "", []string{"--choice", "a"}, open},
		{"rephrase", "", []string{"--asked", "Which ledger?"}, open},
		{"restate", restate, nil, open},
		{"note", "", []string{"--text", "a line"}, open},
		{"withdraw", "", []string{"--reason", "moot"}, open},
		{"reopen", "", []string{"--reason", "wrong answer"}, answered},
	}
	for _, v := range idVerbs {
		okID := v.ok("env " + v.verb + " ok")
		refusedID := v.ok("env " + v.verb + " refused")
		rows = append(rows,
			row{name: v.verb + " ok", as: operator, stdin: v.stdin, args: append([]string{v.verb, okID}, v.args...), want: "ok", wantID: okID},
			row{name: v.verb + " refused", as: agent, stdin: v.stdin, args: append([]string{v.verb, refusedID}, v.args...), want: "refused", wantID: refusedID},
			row{name: v.verb + " error", as: operator, stdin: v.stdin, args: append([]string{v.verb, "mem-1"}, v.args...), want: "error", broken: true},
		)
	}
	raceID := open("env race")
	rows = append(rows,
		row{name: "answer superseded", as: operator, args: []string{"answer", raceID, "--choice", "a"}, want: "superseded", wantID: raceID, armed: true},
		row{name: "raise error", as: agent, args: []string{"raise", "--title", "env", "--question", "Env?"}, want: "error", broken: true},
		row{name: "track error", as: operator, stdin: docTrack("Envelope error?"), args: []string{"track"}, want: "error", broken: true},
	)

	for _, r := range rows {
		r.as()
		racer.armed = r.armed
		var out string
		var err error
		run := func() { out, err = execDecision(t, r.stdin, append(r.args, "--json")...) }
		if r.broken {
			dvWithBrokenStore(run)
		} else {
			run()
		}
		if err != nil {
			t.Errorf("%s: --json must exit 0, got %v", r.name, err)
			continue
		}
		env := dvEnvelope(t, out)
		if env.State != r.want {
			t.Errorf("%s: state = %q (reason %q), want %q", r.name, env.State, env.Reason, r.want)
		}
		if r.wantID != "" && env.ID != r.wantID {
			t.Errorf("%s: id = %q, want %q", r.name, env.ID, r.wantID)
		}
		if r.want == "ok" && env.ID == "" {
			t.Errorf("%s: an ok envelope carries no id", r.name)
		}
		if r.want != "ok" && env.Reason == "" {
			t.Errorf("%s: a %s envelope carries no reason", r.name, r.want)
		}
	}
}

func TestDecisionVerbs_Preconditions(t *testing.T) {
	_, _, inner := dvSetup(t)

	open := func() string { return dvSeedRoot(t, inner, dvRoot{}) }
	rephrasing := func() string {
		id := open()
		dvSeedEvent(t, inner, id, decision.RephraseRequestedEvent{Actor: "operator", Via: "cli", Asked: "Which?"})
		return id
	}
	var lastAnswer issuestore.Issue
	answered := func() string {
		id := open()
		lastAnswer = dvSeedEvent(t, inner, id, decision.AnsweredEvent{Actor: "operator", Via: "web", Choice: "a"})
		return id
	}
	withdrawn := func() string {
		id := answered()
		dvSeedEvent(t, inner, id, decision.WithdrawnEvent{Actor: "operator", Via: "cli", Reason: "moot", AnswerUndelivered: true})
		return id
	}
	restateJSON := dvJSON(t, map[string]any{"title": "Restated", "question": "Which one?", "options": dvOptionsJSON("x", "y")})
	alreadyAnswered := func(id string) string {
		return fmt.Sprintf("decision %s is already answered (web, %s)", id, dvAt(lastAnswer))
	}
	withdrawnLine := func(id string) string { return fmt.Sprintf("decision %s was withdrawn (moot)", id) }
	notOpen := func(id string) string {
		return fmt.Sprintf("decision %s is not open; restate needs an open or rephrasing decision", id)
	}

	accept := func(name, id, stdin, evType string, args ...string) {
		t.Helper()
		before := len(dvEvents(t, inner, id, evType))
		if out, err := execDecision(t, stdin, args...); err != nil {
			t.Errorf("%s: refused: %v\n%s", name, err, out)
		}
		if n := len(dvEvents(t, inner, id, evType)); n != before+1 {
			t.Errorf("%s: %s events %d -> %d, want one more", name, evType, before, n)
		}
	}
	refuse := func(name, id, stdin string, want []string, args ...string) {
		t.Helper()
		before := len(dvEvents(t, inner, id, ""))
		_, err := execDecision(t, stdin, args...)
		matched := false
		for _, w := range want {
			if err != nil && err.Error() == w {
				matched = true
			}
		}
		if !matched {
			t.Errorf("%s: err = %v, want one of %q", name, err, want)
		}
		if n := len(dvEvents(t, inner, id, "")); n != before {
			t.Errorf("%s: a refusal wrote %d event(s)", name, n-before)
		}
	}

	id := answered()
	refuse("rephrase on answered", id, "", []string{alreadyAnswered(id)}, "rephrase", id, "--asked", "Which?")
	id = withdrawn()
	refuse("rephrase on withdrawn", id, "", []string{withdrawnLine(id)}, "rephrase", id, "--asked", "Which?")

	id = open()
	accept("restate on open", id, restateJSON, "restated", "restate", id)
	id = rephrasing()
	accept("restate on rephrasing", id, restateJSON, "restated", "restate", id)
	id = answered()
	refuse("restate on answered", id, restateJSON, []string{notOpen(id), alreadyAnswered(id)}, "restate", id)
	id = withdrawn()
	refuse("restate on withdrawn", id, restateJSON, []string{notOpen(id), withdrawnLine(id)}, "restate", id)

	id = open()
	refuse("reopen on unanswered", id, "", []string{fmt.Sprintf("decision %s has no answer to reopen", id)}, "reopen", id, "--reason", "r")
	id = withdrawn()
	refuse("reopen on withdrawn", id, "", []string{withdrawnLine(id)}, "reopen", id, "--reason", "r")
	id = answered()
	accept("reopen on answered", id, "", "reopened", "reopen", id, "--reason", "wrong answer")

	id = withdrawn()
	refuse("withdraw on withdrawn", id, "", []string{withdrawnLine(id)}, "withdraw", id, "--reason", "again")

	for name, mk := range map[string]func() string{"open": open, "rephrasing": rephrasing, "answered": answered, "withdrawn": withdrawn} {
		id := mk()
		accept("note on "+name, id, "", "note", "note", id, "--text", "for the record")
	}

	id = answered()
	refuse("answer on answered", id, "", []string{alreadyAnswered(id)}, "answer", id, "--choice", "b")
}

func TestDecisionVerbs_NonRootIDNotFound(t *testing.T) {
	_, _, inner := dvSetup(t)
	ctx := context.Background()

	realRoot := dvSeedRoot(t, inner, dvRoot{})
	event := dvEvents(t, inner, realRoot, "raised")[0].ID
	mailID := dvSeedMail(t, inner, "alice", "supervisor")
	forged := func(assignee, parent string) string {
		iss, err := inner.Create(ctx, issuestore.CreateParams{
			Title: dvTitle, Description: `{"v":1}`, Assignee: assignee, Parent: parent, Type: issuestore.TypeTask,
			Labels: []string{"decision:true", "kind:mail", "detected:agent", "raised-by:alice"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return iss.ID
	}
	aliceAssigned := forged("alice", "")
	withParent := forged("operator", realRoot)

	restate := dvJSON(t, map[string]any{"title": "Restated", "question": "Which?", "options": dvOptionsJSON("x", "y")})
	verbs := []struct {
		verb  string
		stdin string
		args  []string
	}{
		{"answer", "", []string{"--choice", "a"}},
		{"rephrase", "", []string{"--asked", "Which?"}},
		{"restate", restate, nil},
		{"note", "", []string{"--text", "a line"}},
		{"withdraw", "", []string{"--reason", "moot"}},
		{"reopen", "", []string{"--reason", "wrong"}},
	}
	ids := map[string]string{
		"event id": event, "mail id": mailID, "decision:true assigned to alice": aliceAssigned,
		"decision:true with a parent": withParent, "unknown id": "mem-9999",
	}
	for what, id := range ids {
		for _, v := range verbs {
			before := dvAllRecords(t, inner)
			want := fmt.Sprintf("decision %s not found", id)
			if _, err := execDecision(t, v.stdin, append([]string{v.verb, id}, v.args...)...); err == nil || err.Error() != want {
				t.Errorf("%s on %s: err = %v, want %q", v.verb, what, err, want)
			}
			if n := dvAllRecords(t, inner); n != before {
				t.Errorf("%s on %s: wrote %d record(s)", v.verb, what, n-before)
			}
		}
	}
}

func TestDecisionWake_SkippedForSupervisorCaller(t *testing.T) {
	root, fake, inner := dvSetup(t)
	id := dvSeedRoot(t, inner, dvRoot{})
	control := dvSeedRoot(t, inner, dvRoot{title: "Control"})

	dvAsSupervisor(t, root, fake, 1)
	out, err := execDecision(t, "", "answer", id, "--choice", "a")
	if err != nil {
		t.Fatalf("supervisor-session answer: %v\n%s", err, out)
	}
	if n := len(dvMailbox(t, inner, "supervisor")); n != 0 {
		t.Errorf("a supervisor-session answer filed %d wake mail(s) to the supervisor itself", n)
	}
	if strings.Contains(out, "Filed for") || strings.Contains(out, "Notified") {
		t.Errorf("a skipped wake reported a delivery:\n%s", out)
	}
	lines := dvLines(out)
	wantLine2 := fmt.Sprintf("Not delivered to supervisor: DECISION %s answered: %s (the caller is the supervisor's own session)", id, dvTitle)
	if len(lines) < 2 || lines[0] != id || lines[1] != wantLine2 {
		t.Errorf("supervisor-session answer stdout = %q, want %q then %q", out, id, wantLine2)
	}

	dvAsOperator(t, root)
	if out, err := execDecision(t, "", "answer", control, "--choice", "b"); err != nil {
		t.Fatalf("operator answer: %v\n%s", err, out)
	}
	wakes := dvMailbox(t, inner, "supervisor")
	if len(wakes) != 1 {
		t.Fatalf("operator answer filed %d wake mail(s), want 1", len(wakes))
	}
	if want := fmt.Sprintf("DECISION %s answered: Control", control); wakes[0].Title != want || !dvHasLabel(wakes[0].Labels, "msg-type:decision-wake") {
		t.Errorf("wake = %q %v, want subject %q with msg-type:decision-wake", wakes[0].Title, wakes[0].Labels, want)
	}
}

func TestDecisionCommandRegistered(t *testing.T) {
	found := false
	for _, c := range rootCmd.Commands() {
		if c.Name() == "decision" {
			found = true
			var names []string
			for _, sub := range c.Commands() {
				names = append(names, sub.Name())
			}
			sort.Strings(names)
			want := "answer,deliver,form,intake,list,note,raise,reopen,rephrase,restate,settle,sweep,track,withdraw"
			if got := strings.Join(names, ","); got != want {
				t.Errorf("decision subcommands = %s, want exactly %s", got, want)
			}
		}
	}
	if !found {
		t.Fatal("rootCmd has no decision command; af decision is unreachable from the CLI")
	}

	viaVerbs := map[string]bool{"answer": true, "rephrase": true}
	for _, verb := range []string{"list", "raise", "track", "answer", "rephrase", "restate", "note", "withdraw", "reopen", "deliver", "intake", "sweep", "settle"} {
		c, _, err := rootCmd.Find([]string{"decision", verb})
		if err != nil || c.Name() != verb {
			t.Errorf("rootCmd.Find(decision %s) = %q, %v", verb, c.Name(), err)
			continue
		}
		if c.RunE == nil {
			t.Errorf("decision %s has no RunE", verb)
		}
		if c.Flags().Lookup("json") == nil {
			t.Errorf("decision %s has no --json", verb)
		}
		if got := c.Flags().Lookup("via") != nil; got != viaVerbs[verb] {
			t.Errorf("decision %s --via present = %v, want %v", verb, got, viaVerbs[verb])
		}
	}
	if c, _, err := rootCmd.Find([]string{"decision", "list"}); err == nil && c.Flags().Lookup("id") == nil {
		t.Error("decision list has no --id")
	}
	if c, _, err := rootCmd.Find([]string{"decision", "deliver"}); err == nil && c.Name() == "deliver" {
		for _, name := range []string{"mail", "commit", "review", "failed", "note"} {
			if c.Flags().Lookup(name) == nil {
				t.Errorf("decision deliver has no --%s", name)
			}
		}
	}
	if c, _, err := rootCmd.Find([]string{"decision", "intake"}); err == nil && c.Name() == "intake" {
		for _, name := range []string{"outline", "section"} {
			if f := c.Flags().Lookup(name); f == nil || f.Value.Type() != "bool" {
				t.Errorf("decision intake --%s must be a bool mode flag whose operands are positional, got %v", name, f)
			}
		}
		for _, name := range []string{"offset", "head"} {
			if c.Flags().Lookup(name) == nil {
				t.Errorf("decision intake has no --%s", name)
			}
		}
	}
	if c, _, err := rootCmd.Find([]string{"decision", "raise"}); err == nil {
		for _, name := range []string{"option", "implication"} {
			if f := c.Flags().Lookup(name); f == nil || f.Value.Type() != "stringArray" {
				t.Errorf("decision raise --%s must be a stringArray flag (RL-13), got %v", name, f)
			}
		}
	}
	if c, _, err := rootCmd.Find([]string{"decision", "settle"}); err != nil || c.Name() != "settle" {
		t.Errorf("rootCmd.Find(decision settle) = %q, %v", c.Name(), err)
	} else {
		if f := c.Flags().Lookup("review"); f == nil || f.Value.Type() != "stringArray" {
			t.Errorf("decision settle --review must be a stringArray flag, because --set-aside names several replies; got %v", f)
		}
		for _, name := range []string{"matches", "set-aside", "note"} {
			if c.Flags().Lookup(name) == nil {
				t.Errorf("decision settle has no --%s", name)
			}
		}
		if c.Flags().Lookup("via") != nil {
			t.Error("decision settle has --via; the caller's door is decided by the session alone")
		}
	}
}
