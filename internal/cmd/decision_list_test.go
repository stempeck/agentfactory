package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/worktree"
)

const (
	decisionListGoldenDir   = "internal/cmd/testdata/decision-list"
	decisionListGoldenRegen = `export TMPDIR="$HOME/.cache/af-test" GOTMPDIR="$HOME/.cache/af-test" CGO_ENABLED=0; ` +
		`go test ./internal/cmd -count=1 -run '^TestDecisionList_GoldenFixtures$' -update-decision-golden`
)

var updateDecisionGolden = flag.Bool("update-decision-golden", false,
	"rewrite the goldens under "+decisionListGoldenDir+" from seeded memstores")

var (
	dlBase = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	dlNow  = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
)

const (
	dlGateForm         = ".designs/822/prototype-v2/feedback-form.md"
	dlResetNote        = "the answer mail was closed by a reset before it was acknowledged"
	dlRunEndedNote     = "the run that asked has ended before reading the answer"
	dlDocFile          = "docs/design.md"
	dlDocSection       = "Open questions"
	dlReviewPR         = 808
	dlDecisionIDRefuse = "decision id is not valid"
)

// dlClock hands memstore one stamp per Create/Close and advances by step, so a test sets the
// times it depends on and everything in between stays strictly increasing.
type dlClock struct {
	cur  time.Time
	step time.Duration
}

func (c *dlClock) now() time.Time {
	t := c.cur
	c.cur = c.cur.Add(c.step)
	return t
}

type dlGitCall struct {
	dir  string
	name string
	args []string
}

// dlGit is the runGitDetect stub: it answers the origin read and the live-HEAD read, whatever
// spelling of the work directory the caller uses (cmd.Dir or `git -C`), and records every call.
type dlGit struct {
	origin string
	heads  map[string]string
	calls  []dlGitCall
}

func (g *dlGit) run(workDir, name string, args ...string) string {
	dir, rest := workDir, args
	if len(rest) >= 2 && rest[0] == "-C" {
		dir, rest = rest[1], rest[2:]
	}
	dir = dlCanon(dir)
	g.calls = append(g.calls, dlGitCall{dir: dir, name: name, args: append([]string(nil), args...)})
	if name != "git" {
		return ""
	}
	switch {
	case slices.Equal(rest, []string{"remote", "get-url", "origin"}):
		return g.origin
	case len(rest) > 0 && rest[0] == "symbolic-ref":
		return g.heads[dir]
	}
	return ""
}

// dlCanon keys work directories by their resolved path, so the stub matches however the caller
// spelled a symlinked temp directory.
func dlCanon(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func (g *dlGit) setHead(dir, branch string) { g.heads[dlCanon(dir)] = branch }

func (g *dlGit) headReads() map[string]int {
	n := map[string]int{}
	for _, c := range g.calls {
		if slices.Contains(c.args, "symbolic-ref") {
			n[c.dir]++
		}
	}
	return n
}

// dlRecStore records what the read asks of the store. It sits UNDER the guard, so the bypass
// (unguardedDecisionStore) returns it and decision reads are observed too.
type dlRecStore struct {
	issuestore.Store
	gets    []string
	lists   []issuestore.Filter
	creates int
	closes  int
	patches int
	depAdds int
	listErr error
}

func (r *dlRecStore) Get(ctx context.Context, id string) (issuestore.Issue, error) {
	r.gets = append(r.gets, id)
	return r.Store.Get(ctx, id)
}

func (r *dlRecStore) List(ctx context.Context, f issuestore.Filter) ([]issuestore.Issue, error) {
	r.lists = append(r.lists, f)
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.Store.List(ctx, f)
}

func (r *dlRecStore) Create(ctx context.Context, p issuestore.CreateParams) (issuestore.Issue, error) {
	r.creates++
	return r.Store.Create(ctx, p)
}

func (r *dlRecStore) Close(ctx context.Context, id, reason string) error {
	r.closes++
	return r.Store.Close(ctx, id, reason)
}

func (r *dlRecStore) Patch(ctx context.Context, id string, p issuestore.Patch) error {
	r.patches++
	forward := r.Store.Patch
	return forward(ctx, id, p)
}

func (r *dlRecStore) DepAdd(ctx context.Context, issueID, dependsOnID string) error {
	r.depAdds++
	return r.Store.DepAdd(ctx, issueID, dependsOnID)
}

func (r *dlRecStore) getsOf(id string) int {
	n := 0
	for _, g := range r.gets {
		if g == id {
			n++
		}
	}
	return n
}

type dlFix struct {
	t     *testing.T
	root  string
	store *memstore.Store
	fake  *fakeTmux
	clock *dlClock
	git   *dlGit
	now   time.Time
}

// dlSetup is the read's fixture: a factory naming supervisor/manager/alice/bob, the fake tmux on
// newCmdTmux, one guarded memstore on a controlled clock, a fixed decisionListNow, a stubbed
// runGitDetect, operator env, and cwd = the factory root.
func dlSetup(t *testing.T) *dlFix {
	t.Helper()
	root := setupDecisionFactory(t)
	f := &dlFix{
		t:     t,
		root:  root,
		fake:  installFakeTmuxPresent(t),
		store: installGuardedMemStore(t),
		clock: &dlClock{cur: dlBase, step: time.Second},
		git:   &dlGit{origin: "git@github.com:acme/widgets.git", heads: map[string]string{}},
		now:   dlNow,
	}
	f.store.SetClock(f.clock.now)

	origNow, origGit := decisionListNow, runGitDetect
	decisionListNow = func() time.Time { return f.now }
	runGitDetect = f.git.run
	t.Cleanup(func() { decisionListNow, runGitDetect = origNow, origGit })

	for _, k := range []string{"AF_ROLE", "TMUX", "AF_ROOT", "AF_ACTOR"} {
		t.Setenv(k, "")
	}
	t.Chdir(root)
	return f
}

// recorder re-installs the guard over a recording store around the same inner memstore.
func (f *dlFix) recorder() *dlRecStore {
	f.t.Helper()
	rec := &dlRecStore{Store: f.store}
	guarded := decisionRecordGuard{rec}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(wd, actor string) (issuestore.Store, error) { return guarded, nil }
	newIssueStoreAt = func(root, actor string) (issuestore.Store, error) { return guarded, nil }
	f.t.Cleanup(func() { newIssueStore, newIssueStoreAt = orig, origAt })
	return rec
}

func (f *dlFix) at(ts time.Time) { f.clock.cur = ts }

func (f *dlFix) create(p issuestore.CreateParams) issuestore.Issue {
	f.t.Helper()
	iss, err := f.store.Create(context.Background(), p)
	if err != nil {
		f.t.Fatalf("seeding %q: %v", p.Title, err)
	}
	return iss
}

func (f *dlFix) close(id, reason string) {
	f.t.Helper()
	if err := f.store.Close(context.Background(), id, reason); err != nil {
		f.t.Fatalf("closing %s: %v", id, err)
	}
}

func (f *dlFix) createdAt(id string) string {
	f.t.Helper()
	iss, err := f.store.Get(context.Background(), id)
	if err != nil {
		f.t.Fatalf("get %s: %v", id, err)
	}
	return iss.CreatedAt.UTC().Format(time.RFC3339)
}

// raise seeds a root and its raised event through the decision builders, straight into the
// inner store (Phase 1 writers are tested elsewhere; this is the read's input).
func (f *dlFix) raise(spec decision.RootSpec) string {
	f.t.Helper()
	params, err := decision.RootParams(spec)
	if err != nil {
		f.t.Fatalf("decision.RootParams(%q): %v", spec.Title, err)
	}
	root := f.create(params)
	actor, via := spec.Actor, decisionViaAgent
	if spec.Detected == decision.DetectedScan {
		actor, via = "supervisor", decisionViaChat
	}
	f.ev(root.ID, decision.RaisedEvent{Actor: actor, Via: via})
	return root.ID
}

func (f *dlFix) ev(rootID string, p decision.Payload) string {
	f.t.Helper()
	params, err := decision.EventParams(rootID, p)
	if err != nil {
		f.t.Fatalf("decision.EventParams(%s, %s): %v", rootID, p.EventType(), err)
	}
	return f.create(params).ID
}

func (f *dlFix) sweep(rec decision.SweepRecord) string {
	f.t.Helper()
	params, err := decision.SweepParams(rec)
	if err != nil {
		f.t.Fatalf("decision.SweepParams: %v", err)
	}
	return f.create(params).ID
}

func (f *dlFix) answer(rootID, choice string) string {
	return f.ev(rootID, decision.AnsweredEvent{Actor: "operator", Via: decisionViaCLI, Choice: choice, Text: "go with " + choice})
}

func (f *dlFix) mailTo(agent string) string {
	return f.create(issuestore.CreateParams{
		Title:    "DECISION answered",
		Assignee: agent,
		Type:     issuestore.TypeTask,
		Priority: issuestore.PriorityNormal,
		Labels:   []string{"mail:true", "from:supervisor"},
	}).ID
}

func (f *dlFix) deliverMail(rootID, agent, mailID string) string {
	return f.ev(rootID, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodMail,
		Target: agent, State: decision.DeliveryDelivered, Ref: mailID, Notified: true})
}

func (f *dlFix) wtPath(id string) string {
	return filepath.Join(worktree.WorktreesDir(f.root), id)
}

func (f *dlFix) agentDir(agent, wt string) string {
	if wt == "" {
		return config.AgentDir(f.root, agent)
	}
	return config.AgentDir(f.wtPath(wt), agent)
}

func (f *dlFix) worktree(id, owner, branch string, agents ...string) {
	f.t.Helper()
	if len(agents) == 0 {
		agents = []string{owner}
	}
	meta := &worktree.Meta{ID: id, Owner: owner, Branch: branch, Path: filepath.Join(".agentfactory", "worktrees", id),
		Agents: agents, CreatedAt: dlBase.Format(time.RFC3339), FactoryRoot: f.root}
	if err := worktree.WriteMeta(f.root, meta); err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.wtPath(id), ".agentfactory", "agents"), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// tenant makes an agent directory inside a worktree whose .runtime/worktree_id says wtID.
func (f *dlFix) tenant(agent, wt, wtID string) {
	f.t.Helper()
	dir := f.agentDir(agent, wt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	writeRuntimeFile(f.t, dir, "worktree_id", wtID)
}

func (f *dlFix) instance(agent, formula string) string {
	return f.create(issuestore.CreateParams{Title: "Formula: " + formula, Assignee: agent, Type: issuestore.TypeEpic,
		Priority: issuestore.PriorityNormal, Labels: []string{"formula-instance"}}).ID
}

// formulaRun seeds an open instance and an open step for agent and points the agent's
// hooked_formula (in the worktree's agent dir when wt is set) at the instance.
func (f *dlFix) formulaRun(agent, formula, wt string) decision.Run {
	f.t.Helper()
	inst := f.instance(agent, formula)
	step := f.create(issuestore.CreateParams{Title: "Step 1", Assignee: agent, Type: issuestore.TypeTask,
		Priority: issuestore.PriorityNormal, Parent: inst}).ID
	dir := f.agentDir(agent, wt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	writeRuntimeFile(f.t, dir, "hooked_formula", inst)
	return decision.Run{Instance: inst, Step: step, Worktree: wt, Formula: formula}
}

func dlOptions(kind decision.Kind) []decision.Option {
	if kind == decision.KindGate {
		return []decision.Option{
			{Key: "approve", Label: "Approve the prototype", Implication: "the formula continues"},
			{Key: "changes", Label: "Request changes", Implication: "the designer iterates"},
			{Key: "reject", Label: "Reject", Implication: "the formula stops"},
		}
	}
	return []decision.Option{
		{Key: "a", Label: "Per profile", Implication: "one entry per profile"},
		{Key: "b", Label: "Global", Implication: "one shared entry"},
	}
}

// dlSpec is a well-formed root for kind: an agent raise when run names an instance, a scan
// otherwise; source and recorded destination follow the kind.
func dlSpec(kind decision.Kind, title, raisedBy string, run decision.Run, blocking bool) decision.RootSpec {
	detected := decision.DetectedAgent
	if run.Instance == "" {
		detected = decision.DetectedScan
	}
	d := decision.RootDescription{
		V:        decision.Version,
		Question: strings.TrimSuffix(title, "?") + "?",
		Options:  dlOptions(kind),
		Excerpt:  "Excerpt for " + title,
		RaisedBy: raisedBy,
		Run:      run,
		Blocking: blocking,
	}
	switch kind {
	case decision.KindMail:
		d.Source = decision.Source{Label: "mail", Subject: "DECISION NEEDED: " + title}
		d.Destination = decision.Destination{Method: decision.MethodMail, Target: raisedBy}
	case decision.KindDoc:
		d.Source = decision.Source{Label: "doc", File: dlDocFile, Section: dlDocSection}
		d.Destination = decision.Destination{Method: decision.MethodDoc, File: dlDocFile, Section: dlDocSection}
	case decision.KindGate:
		d.Source = decision.Source{Label: "gate", File: dlGateForm}
		d.Destination = decision.Destination{Method: decision.MethodGate, File: dlGateForm}
	case decision.KindReview:
		d.Source = decision.Source{Label: "review", Subject: "Review thread on #808"}
		d.Destination = decision.Destination{Method: decision.MethodReview}
		d.PR = &decision.PR{Num: dlReviewPR}
	}
	return decision.RootSpec{Title: title, Kind: kind, Detected: detected, Actor: raisedBy, Description: d}
}

// The wire, decoded with tags written here, not the production DTO's, so a renamed tag fails.
type dlListJSON struct {
	State       string `json:"state"`
	V           int    `json:"v"`
	Error       string `json:"error"`
	GeneratedAt string `json:"generated_at"`
	Repo        string `json:"repo"`
	Caller      struct {
		Authority string `json:"authority"`
		Session   string `json:"session"`
	} `json:"caller"`
	Supervisor struct {
		Agent    string `json:"agent"`
		Running  bool   `json:"running"`
		Recovery string `json:"recovery"`
		Sweep    struct {
			At       *string           `json:"at"`
			Stale    bool              `json:"stale"`
			Complete bool              `json:"complete"`
			Backlog  map[string]int    `json:"backlog"`
			Sources  map[string]string `json:"sources"`
		} `json:"sweep"`
	} `json:"supervisor"`
	Integrity []struct {
		ID          string `json:"id"`
		CloseReason string `json:"close_reason"`
	} `json:"integrity"`
	Open    []dlItemJSON `json:"open"`
	Decided []dlItemJSON `json:"decided"`
}

type dlItemJSON struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Detected string `json:"detected"`
	Blocking bool   `json:"blocking"`
	Status   string `json:"status"`
	RaisedAt string `json:"raised_at"`
	Title    string `json:"title"`
	Question string `json:"question"`
	Original *struct {
		Title    string `json:"title"`
		Question string `json:"question"`
	} `json:"original"`
	RaisedBy struct {
		Agent      string `json:"agent"`
		Running    bool   `json:"running"`
		RunCurrent bool   `json:"run_current"`
		Holding    bool   `json:"holding"`
	} `json:"raised_by"`
	Branch  string `json:"branch"`
	Options []struct {
		Key         string `json:"key"`
		Label       string `json:"label"`
		Implication string `json:"implication"`
	} `json:"options"`
	Rephrase *struct {
		Asked    string `json:"asked"`
		Guidance string `json:"guidance"`
		At       string `json:"at"`
	} `json:"rephrase"`
	Destination struct {
		Method  string `json:"method"`
		Target  string `json:"target"`
		File    string `json:"file"`
		Section string `json:"section"`
	} `json:"destination"`
	Answer *struct {
		Choice string `json:"choice"`
		Text   string `json:"text"`
		Via    string `json:"via"`
		At     string `json:"at"`
	} `json:"answer"`
	Delivery *struct {
		Method string  `json:"method"`
		Target string  `json:"target"`
		State  string  `json:"state"`
		Ref    string  `json:"ref"`
		At     *string `json:"at"`
		Note   string  `json:"note"`
	} `json:"delivery"`
	PR *struct {
		Num     int    `json:"num"`
		State   string `json:"state"`
		Comment int64  `json:"comment"`
	} `json:"pr"`
	Settlement *struct {
		Ref            string `json:"ref"`
		Comment        int64  `json:"comment"`
		Matched        string `json:"matched"`
		Text           string `json:"text"`
		Basis          string `json:"basis"`
		ByFactoryLogin bool   `json:"by_factory_login"`
		At             string `json:"at"`
	} `json:"settlement"`
}

func (l dlListJSON) find(id string) (dlItemJSON, string, int) {
	for i, it := range l.Open {
		if it.ID == id {
			return it, "open", i
		}
	}
	for i, it := range l.Decided {
		if it.ID == id {
			return it, "decided", i
		}
	}
	return dlItemJSON{}, "", -1
}

func (l dlListJSON) mustFind(t *testing.T, id string) dlItemJSON {
	t.Helper()
	it, where, _ := l.find(id)
	if where == "" {
		t.Fatalf("decision %s is in neither open %v nor decided %v", id, dlIDs(l.Open), dlIDs(l.Decided))
	}
	return it
}

func dlIDs(items []dlItemJSON) []string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

// dlDecode requires the output to be exactly one JSON document.
func dlDecode(t *testing.T, out string) (dlListJSON, map[string]json.RawMessage) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &raw); err != nil {
		t.Fatalf("output is not exactly one JSON object: %v\n%s", err, out)
	}
	var l dlListJSON
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &l); err != nil {
		t.Fatalf("decoding the wire: %v\n%s", err, out)
	}
	return l, raw
}

func (f *dlFix) listOut(args ...string) string {
	f.t.Helper()
	out, err := execDecision(f.t, "", append([]string{"list", "--json"}, args...)...)
	if err != nil {
		f.t.Fatalf("af decision list --json %v: %v\n%s", args, err, out)
	}
	return out
}

func (f *dlFix) list(args ...string) (dlListJSON, map[string]json.RawMessage) {
	f.t.Helper()
	l, raw := dlDecode(f.t, f.listOut(args...))
	if l.State != "ok" {
		f.t.Fatalf("state = %q (error %q), want ok", l.State, l.Error)
	}
	return l, raw
}

func dlRawItems(t *testing.T, raw map[string]json.RawMessage, section string) []map[string]json.RawMessage {
	t.Helper()
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw[section], &items); err != nil {
		t.Fatalf("%s is not an array of objects: %v (%s)", section, err, raw[section])
	}
	return items
}

func dlRawItem(t *testing.T, raw map[string]json.RawMessage, id string) map[string]json.RawMessage {
	t.Helper()
	for _, section := range []string{"open", "decided"} {
		for _, it := range dlRawItems(t, raw, section) {
			var got string
			_ = json.Unmarshal(it["id"], &got)
			if got == id {
				return it
			}
		}
	}
	t.Fatalf("decision %s not on the wire", id)
	return nil
}

func dlKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dlRawSub(t *testing.T, raw json.RawMessage, path ...string) json.RawMessage {
	t.Helper()
	cur := raw
	for _, p := range path {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(cur, &m); err != nil {
			t.Fatalf("%v: %s is not an object: %v", path, cur, err)
		}
		v, ok := m[p]
		if !ok {
			t.Fatalf("%v: key %q missing (have %v)", path, p, dlKeys(m))
		}
		cur = v
	}
	return cur
}

func dlRFC(ts time.Time) string { return ts.UTC().Format(time.RFC3339) }

// TestDecisionList_EmptyStoreOK pins the empty wire: ok/v1, arrays that are [] not null, and the
// no-sweep-record supervisor block.
func TestDecisionList_EmptyStoreOK(t *testing.T) {
	f := dlSetup(t)
	for _, args := range [][]string{nil, {"--id", "mem-404"}} {
		l, raw := f.list(args...)
		wantKeys := []string{"caller", "decided", "generated_at", "integrity", "open", "repo", "state", "supervisor", "v"}
		if got := dlKeys(raw); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("%v: top-level keys = %v, want %v", args, got, wantKeys)
		}
		if l.V != 1 {
			t.Errorf("%v: v = %d, want 1", args, l.V)
		}
		for _, k := range []string{"open", "decided", "integrity"} {
			if got := strings.TrimSpace(string(raw[k])); got != "[]" {
				t.Errorf("%v: raw %s = %s, want [] (an empty array, never null)", args, k, got)
			}
		}
		if got := string(dlRawSub(t, raw["supervisor"], "sweep", "at")); got != "null" {
			t.Errorf("%v: supervisor.sweep.at = %s, want null", args, got)
		}
		if l.GeneratedAt != dlRFC(dlNow) {
			t.Errorf("%v: generated_at = %q, want %q (decisionListNow, RFC3339 UTC)", args, l.GeneratedAt, dlRFC(dlNow))
		}
		if l.Repo != "acme/widgets" {
			t.Errorf("%v: repo = %q, want acme/widgets", args, l.Repo)
		}
		if l.Caller.Authority != "operator" || l.Caller.Session != "" {
			t.Errorf("%v: caller = %+v, want {operator, \"\"}", args, l.Caller)
		}
		sup := l.Supervisor
		if sup.Agent != "supervisor" || sup.Running || sup.Recovery != "none" {
			t.Errorf("%v: supervisor = {%q running=%v recovery=%q}, want {supervisor false none}", args, sup.Agent, sup.Running, sup.Recovery)
		}
		if !sup.Sweep.Stale || sup.Sweep.Complete {
			t.Errorf("%v: no sweep record must read stale=true complete=false, got stale=%v complete=%v", args, sup.Sweep.Stale, sup.Sweep.Complete)
		}
		wantSources := map[string]string{"mail": "none", "branches": "none", "prs": "none", "agents": "none"}
		if !reflect.DeepEqual(sup.Sweep.Sources, wantSources) {
			t.Errorf("%v: sweep.sources = %v, want %v", args, sup.Sweep.Sources, wantSources)
		}
		wantBacklog := map[string]int{"mail": 0, "branches": 0, "bytes": 0}
		if !reflect.DeepEqual(sup.Sweep.Backlog, wantBacklog) {
			t.Errorf("%v: sweep.backlog = %v, want %v", args, sup.Sweep.Backlog, wantBacklog)
		}
	}
}

type dlFileStat struct {
	size  int64
	mode  fs.FileMode
	mtime time.Time
}

func dlTreeSnapshot(t *testing.T, root string) map[string]dlFileStat {
	t.Helper()
	snap := map[string]dlFileStat{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		snap[p] = dlFileStat{size: info.Size(), mode: info.Mode(), mtime: info.ModTime()}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	return snap
}

func TestDecisionList_WritesNothing(t *testing.T) {
	f := dlSetup(t)
	run := f.formulaRun("alice", "fable-implement", "")
	open := f.raise(dlSpec(decision.KindMail, "Cache key", "alice", run, true))
	decided := f.raise(dlSpec(decision.KindMail, "Log level", "alice", run, false))
	f.answer(decided, "a")
	f.deliverMail(decided, "alice", f.mailTo("alice"))
	f.sweep(decision.SweepRecord{V: 1, Sources: map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}})

	rec := f.recorder()
	before := dlTreeSnapshot(t, f.root)

	l, _ := f.list()
	if _, where, _ := l.find(open); where != "open" {
		t.Errorf("seeded open decision %s not in open: the read must have run for this test to mean anything", open)
	}
	out, err := execDecision(t, "", "list")
	if err != nil {
		t.Errorf("af decision list (text): %v", err)
	}
	if !strings.Contains(out, open) || !strings.Contains(out, decided) {
		t.Errorf("text list does not name both decisions %s and %s:\n%s", open, decided, out)
	}
	f.list("--id", decided)

	if len(rec.lists) == 0 {
		t.Errorf("the recorder saw no List: decision reads must go through the inner store the guard wraps")
	}
	if rec.creates+rec.closes+rec.patches+rec.depAdds != 0 {
		t.Errorf("list wrote to the store: Create=%d Close=%d Patch=%d DepAdd=%d, want all 0",
			rec.creates, rec.closes, rec.patches, rec.depAdds)
	}
	after := dlTreeSnapshot(t, f.root)
	if !reflect.DeepEqual(before, after) {
		for p, s := range after {
			if b, ok := before[p]; !ok || b != s {
				t.Errorf("list changed the factory tree at %s", p)
			}
		}
		for p := range before {
			if _, ok := after[p]; !ok {
				t.Errorf("list removed %s from the factory tree", p)
			}
		}
	}
	for _, op := range f.fake.ops {
		if !strings.HasPrefix(op, "HasSession ") && !strings.HasPrefix(op, "GetEnvironment ") && op != "CurrentSessionName" {
			t.Errorf("list made a tmux op that is not a read probe: %q", op)
		}
	}
}

func TestDecisionList_IntegrityReportsClosedRoot(t *testing.T) {
	t.Run("closed root with open events is reported once", func(t *testing.T) {
		f := dlSetup(t)
		closedRoot := f.raise(dlSpec(decision.KindMail, "Closed outside", "alice", decision.Run{}, false))
		f.ev(closedRoot, decision.NoteEvent{Actor: "supervisor", Via: decisionViaChat, Text: "second event"})
		f.close(closedRoot, "x")
		live := f.raise(dlSpec(decision.KindDoc, "Still listed", "bob", decision.Run{}, false))
		missingParent := "mem-999"
		f.ev(missingParent, decision.NoteEvent{Actor: "supervisor", Via: decisionViaChat, Text: "orphan of a missing root"})

		rec := f.recorder()
		l, raw := f.list()
		if _, where, _ := l.find(closedRoot); where != "" {
			t.Errorf("closed root %s is listed in %s; it must only appear in integrity", closedRoot, where)
		}
		if _, where, _ := l.find(live); where != "open" {
			t.Errorf("live decision %s not in open", live)
		}
		var got []map[string]any
		if err := json.Unmarshal(raw["integrity"], &got); err != nil {
			t.Fatalf("integrity: %v", err)
		}
		want := []map[string]any{
			{"id": closedRoot, "close_reason": "x"},
			{"id": missingParent, "close_reason": ""},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("integrity = %v, want %v (one entry per distinct parent, sorted by id, NotFound → \"\")", got, want)
		}
		if n := rec.getsOf(closedRoot); n != 1 {
			t.Errorf("Get(%s) called %d times for two orphan events, want exactly 1", closedRoot, n)
		}

		l, _ = f.list("--id", live)
		if len(l.Integrity) != 2 {
			t.Errorf("--id narrowed integrity to %v; integrity is ledger health and is not narrowed", l.Integrity)
		}
	})

	t.Run("root closed with all its events is not seen", func(t *testing.T) {
		f := dlSetup(t)
		root := f.raise(dlSpec(decision.KindMail, "Archived", "alice", decision.Run{}, false))
		note := f.ev(root, decision.NoteEvent{Actor: "supervisor", Via: decisionViaChat, Text: "n"})
		iss, err := f.store.List(context.Background(), issuestore.Filter{Parent: root, IncludeAllAgents: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(iss) != 2 {
			t.Fatalf("seeded %d events under %s, want 2 (raised, note %s)", len(iss), root, note)
		}
		for _, e := range iss {
			f.close(e.ID, "decision-archived")
		}
		f.close(root, "decision-archived")
		l, raw := f.list()
		if got := strings.TrimSpace(string(raw["integrity"])); got != "[]" {
			t.Errorf("integrity = %s, want [] (a root closed together with its events leaves no open orphan)", got)
		}
		if _, where, _ := l.find(root); where != "" {
			t.Errorf("archived root %s listed in %s", root, where)
		}
	})
}

func TestDecisionList_OrphanedInstanceNotHalted(t *testing.T) {
	f := dlSetup(t)
	aliceRun := f.formulaRun("alice", "fable-implement", "")
	orphan := f.raise(dlSpec(decision.KindMail, "Orphaned", "alice", aliceRun, true))
	bobRun := f.formulaRun("bob", "fable-implement", "")
	holder := f.raise(dlSpec(decision.KindMail, "Still holding", "bob", bobRun, true))

	l, _ := f.list()
	it := l.mustFind(t, orphan)
	if !it.RaisedBy.RunCurrent || !it.RaisedBy.Holding || !it.Blocking {
		t.Fatalf("control: before the re-sling %s must read run_current/holding/blocking true, got %+v blocking=%v",
			orphan, it.RaisedBy, it.Blocking)
	}
	if got := dlIDs(l.Open); !reflect.DeepEqual(got, []string{orphan, holder}) {
		t.Fatalf("control: open = %v, want [%s %s] (both blocking, oldest first)", got, orphan, holder)
	}

	rows := []struct {
		name   string
		mutate func()
	}{
		{"re-sling without --reset rewrites hooked_formula", func() {
			writeRuntimeFile(t, f.agentDir("alice", ""), "hooked_formula", f.instance("alice", "fable-implement"))
		}},
		{"hooked_formula removed", func() {
			if err := os.Remove(filepath.Join(f.agentDir("alice", ""), ".runtime", "hooked_formula")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, row := range rows {
		row.mutate()
		l, _ := f.list()
		it := l.mustFind(t, orphan)
		if it.RaisedBy.RunCurrent || it.RaisedBy.Holding {
			t.Errorf("%s: run_current=%v holding=%v, want both false (the open instance is orphaned)",
				row.name, it.RaisedBy.RunCurrent, it.RaisedBy.Holding)
		}
		if it.Blocking {
			t.Errorf("%s: wire blocking = true for a recorded-blocking decision whose run ended; wire blocking is recorded AND holding", row.name)
		}
		if got := dlIDs(l.Open); !reflect.DeepEqual(got, []string{holder, orphan}) {
			t.Errorf("%s: open = %v, want [%s %s]: the orphan must leave the blocking-first slot", row.name, got, holder, orphan)
		}
	}
}

func TestDecisionList_RunCurrentAndHolding(t *testing.T) {
	type want struct{ current, holding bool }
	rows := []struct {
		name     string
		recorded bool
		seed     func(f *dlFix) decision.Run
		want     want
	}{
		{"a instance and step open, hooked names it", true, func(f *dlFix) decision.Run {
			return f.formulaRun("alice", "fable-implement", "")
		}, want{true, true}},
		{"a2 recorded non-blocking stays non-blocking", false, func(f *dlFix) decision.Run {
			return f.formulaRun("alice", "fable-implement", "")
		}, want{true, true}},
		{"b step closed", true, func(f *dlFix) decision.Run {
			r := f.formulaRun("alice", "fable-implement", "")
			f.close(r.Step, "")
			return r
		}, want{true, false}},
		{"c instance closed", true, func(f *dlFix) decision.Run {
			r := f.formulaRun("alice", "fable-implement", "")
			f.close(r.Instance, config.CloseReasonFormulaComplete)
			return r
		}, want{false, false}},
		{"d worktree recorded, agent dir under its meta path", true, func(f *dlFix) decision.Run {
			f.worktree("wt-aaaa", "alice", "feat/a")
			return f.formulaRun("alice", "fable-implement", "wt-aaaa")
		}, want{true, true}},
		{"e worktree recorded, meta missing", true, func(f *dlFix) decision.Run {
			r := f.formulaRun("alice", "fable-implement", "wt-gone")
			writeRuntimeFile(f.t, f.agentDir("alice", ""), "hooked_formula", r.Instance)
			return r
		}, want{false, false}},
		{"f two metas name alice; the recorded one holds the run (resolveAgentDir trap)", true, func(f *dlFix) decision.Run {
			f.worktree("wt-aaaa", "alice", "feat/a")
			f.worktree("wt-bbbb", "alice", "feat/b")
			return f.formulaRun("alice", "fable-implement", "wt-bbbb")
		}, want{true, true}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := dlSetup(t)
			run := row.seed(f)
			id := f.raise(dlSpec(decision.KindMail, "Run test", "alice", run, row.recorded))
			l, _ := f.list()
			it := l.mustFind(t, id)
			if it.RaisedBy.RunCurrent != row.want.current || it.RaisedBy.Holding != row.want.holding {
				t.Errorf("run_current=%v holding=%v, want %v/%v", it.RaisedBy.RunCurrent, it.RaisedBy.Holding,
					row.want.current, row.want.holding)
			}
			if wantBlocking := row.recorded && row.want.holding; it.Blocking != wantBlocking {
				t.Errorf("wire blocking = %v, want %v (recorded %v AND holding %v)", it.Blocking, wantBlocking, row.recorded, row.want.holding)
			}
			if it.RaisedBy.Agent != "alice" {
				t.Errorf("raised_by.agent = %q, want alice", it.RaisedBy.Agent)
			}
			if row.want.current && (it.Destination.Method != decision.MethodMail || it.Destination.Target != "alice") {
				t.Errorf("a current raising run is delivered by mail to the raiser (rule 2), got %+v", it.Destination)
			}
		})
	}
}

func TestDecisionList_BranchTenancyMetaOrHead(t *testing.T) {
	// endedDoc is a DOC decision on feat/x whose raiser (alice in wt-A) has finished its run.
	endedDoc := func(f *dlFix) string {
		f.worktree("wt-A", "alice", "feat/x")
		f.tenant("alice", "wt-A", "wt-A")
		r := f.formulaRun("alice", "fable-implement", "wt-A")
		f.close(r.Instance, config.CloseReasonFormulaComplete)
		spec := dlSpec(decision.KindDoc, "Doc question", "alice", r, false)
		spec.Description.Branch = "feat/x"
		return f.raise(spec)
	}

	t.Run("live HEAD puts wt-B on the branch; 2b mails its live tenant", func(t *testing.T) {
		f := dlSetup(t)
		id := endedDoc(f)
		f.worktree("wt-B", "carol", "other")
		f.git.setHead(f.wtPath("wt-B"), "feat/x")
		f.tenant("bob", "wt-B", "wt-B")
		f.formulaRun("bob", "fable-implement", "wt-B")
		// aaron sorts before bob and has a live run, but his worktree_id is stale: a lingering
		// deregistered dir. Counting him as a tenant would make him the 2b recipient.
		f.tenant("aaron", "wt-B", "wt-OLD")
		f.formulaRun("aaron", "fable-implement", "wt-B")
		second := dlSpec(decision.KindDoc, "Second doc question", "supervisor", decision.Run{}, false)
		second.Description.Branch = "feat/x"
		f.raise(second)

		f.git.calls = nil
		l, _ := f.list()
		it := l.mustFind(t, id)
		if it.Destination.Method != decision.MethodMail || it.Destination.Target != "bob" {
			t.Errorf("destination = %+v, want mail to bob (rule 2b: another run is live on the branch)", it.Destination)
		}
		reads := f.git.headReads()
		if reads[dlCanon(f.wtPath("wt-B"))] == 0 {
			t.Errorf("wt-B's live HEAD was never read; its meta says \"other\", so only the HEAD puts it on feat/x (reads %v)", reads)
		}
		for dir, n := range reads {
			if n > 1 {
				t.Errorf("live HEAD of %s read %d times in one list call, want at most 1 (m-1.7)", dir, n)
			}
		}
		tenants, err := worktree.ScanTenants(f.wtPath("wt-B"), "wt-B")
		if err != nil || !reflect.DeepEqual(tenants, []string{"bob"}) {
			t.Errorf("worktree.ScanTenants(wt-B) = %v, %v; want [bob] — the exported scan list's tenancy is built on", tenants, err)
		}
		if !slices.Contains(tenants, it.Destination.Target) {
			t.Errorf("2b recipient %q is not among ScanTenants' tenants %v", it.Destination.Target, tenants)
		}
	})

	t.Run("detached HEAD falls back to Meta.Branch", func(t *testing.T) {
		f := dlSetup(t)
		id := endedDoc(f)
		f.git.setHead(f.wtPath("wt-A"), "")
		f.tenant("bob", "wt-A", "wt-A")
		f.formulaRun("bob", "fable-implement", "wt-A")
		l, _ := f.list()
		it := l.mustFind(t, id)
		if it.Destination.Method != decision.MethodMail || it.Destination.Target != "bob" {
			t.Errorf("destination = %+v, want mail to bob (wt-A is on feat/x by Meta.Branch)", it.Destination)
		}
	})

	t.Run("unreadable meta makes tenancy unknown", func(t *testing.T) {
		f := dlSetup(t)
		id := endedDoc(f)
		f.tenant("bob", "wt-A", "wt-A")
		f.formulaRun("bob", "fable-implement", "wt-A")
		if err := os.WriteFile(filepath.Join(worktree.WorktreesDir(f.root), "wt-Z.meta.json"), []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		l, _ := f.list()
		it := l.mustFind(t, id)
		if it.Destination.Method != decision.MethodDoc || it.Destination.Target != "" {
			t.Errorf("destination = %+v, want the recorded method doc with target \"\" (not known yet)", it.Destination)
		}
	})

	t.Run("rule 4: REVIEW goes to its pull request", func(t *testing.T) {
		f := dlSetup(t)
		id := f.raise(dlSpec(decision.KindReview, "Review question", "supervisor", decision.Run{}, false))
		l, _ := f.list()
		it := l.mustFind(t, id)
		if it.Destination.Method != decision.MethodReview || it.Destination.Target != "808" {
			t.Errorf("destination = %+v, want review with target \"808\"", it.Destination)
		}
	})

	// A MAIL decision, so only the recorded-PR half of rule 4's test (DD:260) can route it.
	t.Run("rule 4: an ended run's recorded pull request", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		r := f.formulaRun("alice", "fable-implement", "")
		f.close(r.Instance, config.CloseReasonFormulaComplete)
		id := disRaise(f, decision.KindMail, "Run ended, PR open", "alice", r, "feat/x", 41)
		l, _ := f.list()
		it := l.mustFind(t, id)
		if it.Destination.Method != decision.MethodReview || it.Destination.Target != "41" {
			t.Errorf("destination = %+v, want review with target \"41\"", it.Destination)
		}

		f.answer(id, "a")
		out, err := execDecision(t, "", "deliver", id, "--json", "--failed", "--note", "the thread is locked")
		if err != nil {
			t.Fatalf("af decision deliver %s --failed: %v\n%s", id, err, out)
		}
		if env, _ := dp2JSON[dp2Envelope](t, out); env.State != "ok" {
			t.Fatalf("deliver --failed envelope = %+v, want state ok", env)
		}
		evs := dp2DeliveryEvents(t, f, id)
		if len(evs) != 1 || evs[0].Payload.Method != decision.MethodReview || evs[0].Payload.Target != "41" {
			t.Errorf("delivery events = %+v, want one recording method review and target \"41\" (deliver routes by the same rule)", evs)
		}
	})

	t.Run("rule 5: run ended, no document, no pull request", func(t *testing.T) {
		f := dlSetup(t)
		r := f.formulaRun("alice", "fable-implement", "")
		f.close(r.Instance, config.CloseReasonFormulaComplete)
		id := f.raise(dlSpec(decision.KindMail, "Nobody waits", "alice", r, false))
		l, _ := f.list()
		it := l.mustFind(t, id)
		if it.Destination.Method != decision.MethodMail || it.Destination.Target != "" {
			t.Errorf("destination = %+v, want the recorded method mail with target \"\"", it.Destination)
		}
	})
}

func TestDecisionList_DeliveryStateDerivations(t *testing.T) {
	f := dlSetup(t)
	current := f.formulaRun("alice", "fable-implement", "")
	ended := f.formulaRun("bob", "fable-implement", "")
	f.close(ended.Instance, config.CloseReasonResetSling)
	completed := f.formulaRun("manager", "fable-implement", "")
	f.close(completed.Instance, config.CloseReasonFormulaComplete)

	type row struct {
		name     string
		id       string
		mail     string // the one mail the read should Get, "" when none
		status   string
		state    string
		note     string
		ref      string
		atEvent  string
		inOpen   bool
		pending  bool
		noAnswer bool
	}
	var rows []row
	var supersededMail string
	mailDecision := func(name string, run decision.Run, raiser string) string {
		id := f.raise(dlSpec(decision.KindMail, name, raiser, run, false))
		f.answer(id, "a")
		return id
	}

	{
		id := mailDecision("delivered", current, "alice")
		m := f.mailTo("alice")
		ev := f.deliverMail(id, "alice", m)
		rows = append(rows, row{name: "mail open, run current", id: id, mail: m, status: "delivered", state: "delivered", ref: m, atEvent: ev})
	}
	{
		id := mailDecision("acknowledged", current, "alice")
		m := f.mailTo("alice")
		f.deliverMail(id, "alice", m)
		f.close(m, "")
		rows = append(rows, row{name: "mail closed with empty reason", id: id, mail: m, status: "acknowledged", state: "acknowledged", ref: m})
	}
	for _, reason := range []string{config.CloseReasonResetSling, config.CloseReasonResetFormulaSling, config.CloseReasonResetDown, "zzz"} {
		id := mailDecision("reset "+reason, current, "alice")
		m := f.mailTo("alice")
		f.deliverMail(id, "alice", m)
		f.close(m, reason)
		rows = append(rows, row{name: "mail closed with " + reason, id: id, mail: m, status: "failed", state: "failed", note: dlResetNote, ref: m})
	}
	{
		id := mailDecision("re-slung", ended, "bob")
		m := f.mailTo("bob")
		f.deliverMail(id, "bob", m)
		rows = append(rows, row{name: "mail open, raiser's run ended", id: id, mail: m, status: "failed", state: "failed", note: dlRunEndedNote, ref: m})
	}
	{
		id := mailDecision("completed", completed, "manager")
		m := f.mailTo("manager")
		f.deliverMail(id, "manager", m)
		rows = append(rows, row{name: "mail open, recipient run completed", id: id, mail: m, status: "delivered", state: "delivered", ref: m})
	}
	{
		id := mailDecision("closed-empty beats run-ended", ended, "bob")
		m := f.mailTo("bob")
		f.deliverMail(id, "bob", m)
		f.close(m, "")
		rows = append(rows, row{name: "mail closed empty after the run ended", id: id, mail: m, status: "acknowledged", state: "acknowledged", ref: m})
	}
	{
		id := mailDecision("superseded mail", current, "alice")
		old := f.mailTo("alice")
		f.deliverMail(id, "alice", old)
		f.close(old, config.CloseReasonResetDown)
		m := f.mailTo("alice")
		f.deliverMail(id, "alice", m)
		rows = append(rows, row{name: "a later delivery supersedes the reset mail", id: id, mail: m, status: "delivered", state: "delivered", ref: m})
		supersededMail = old
	}
	{
		id := mailDecision("reopened", current, "alice")
		m := f.mailTo("alice")
		f.deliverMail(id, "alice", m)
		f.ev(id, decision.ReopenedEvent{Actor: "operator", Via: decisionViaCLI, Reason: "changed my mind"})
		rows = append(rows, row{name: "reopened voids the delivery", id: id, status: "open", inOpen: true, noAnswer: true})
	}
	for _, d := range []struct{ state, method, ref, note string }{
		{decision.DeliveryWritten, decision.MethodDoc, "0123abcd", ""},
		{decision.DeliveryPosted, decision.MethodReview, "https://github.com/acme/widgets/pull/808#discussion_r1", ""},
		{decision.DeliveryFailed, decision.MethodMail, "", "nothing can receive it"},
	} {
		id := mailDecision("recorded "+d.state, current, "alice")
		f.ev(id, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: d.method, State: d.state, Ref: d.ref, Note: d.note})
		rows = append(rows, row{name: "recorded " + d.state + " carries through", id: id, status: d.state, state: d.state, note: d.note, ref: d.ref})
	}
	{
		id := f.raise(dlSpec(decision.KindMail, "scan", "carol", decision.Run{}, false))
		f.answer(id, "a")
		m := f.mailTo("carol")
		f.deliverMail(id, "carol", m)
		rows = append(rows, row{name: "a scan decision has no run to end", id: id, mail: m, status: "delivered", state: "delivered", ref: m})
	}
	{
		id := mailDecision("missing mail", current, "alice")
		f.deliverMail(id, "alice", "mem-9999")
		rows = append(rows, row{name: "answer mail not found keeps the recorded state", id: id, mail: "mem-9999", status: "delivered", state: "delivered", ref: "mem-9999"})
	}
	{
		id := mailDecision("pending", current, "alice")
		rows = append(rows, row{name: "answered, no delivery event", id: id, status: "answered", state: decision.DeliveryPending, pending: true})
	}
	unanswered := f.raise(dlSpec(decision.KindMail, "unanswered", "alice", current, false))

	rec := f.recorder()
	l, raw := f.list()

	for _, r := range rows {
		it, where, _ := l.find(r.id)
		if where == "" {
			t.Errorf("%s: %s not listed", r.name, r.id)
			continue
		}
		if r.inOpen != (where == "open") {
			t.Errorf("%s: listed in %s", r.name, where)
		}
		if it.Status != r.status {
			t.Errorf("%s: status = %q, want %q (status follows the derived delivery state)", r.name, it.Status, r.status)
		}
		if r.noAnswer {
			if it.Answer != nil || it.Delivery != nil {
				t.Errorf("%s: answer=%+v delivery=%+v, want both null (reopen voids them)", r.name, it.Answer, it.Delivery)
			}
			continue
		}
		if it.Delivery == nil {
			t.Errorf("%s: delivery is null, want state %q", r.name, r.state)
			continue
		}
		if it.Delivery.State != r.state || it.Delivery.Note != r.note || it.Delivery.Ref != r.ref {
			t.Errorf("%s: delivery = {state %q note %q ref %q}, want {%q %q %q}", r.name,
				it.Delivery.State, it.Delivery.Note, it.Delivery.Ref, r.state, r.note, r.ref)
		}
		if r.atEvent != "" && (it.Delivery.At == nil || *it.Delivery.At != f.createdAt(r.atEvent)) {
			t.Errorf("%s: delivery.at = %v, want the delivery event's time %s", r.name, it.Delivery.At, f.createdAt(r.atEvent))
		}
		if r.pending {
			if it.Delivery.At != nil || it.Delivery.Ref != "" || it.Delivery.Note != "" {
				t.Errorf("%s: pending delivery = %+v, want ref \"\", at null, note \"\"", r.name, it.Delivery)
			}
			if it.Delivery.Method != it.Destination.Method || it.Delivery.Target != it.Destination.Target {
				t.Errorf("%s: pending delivery method/target %q/%q, want the current destination %q/%q", r.name,
					it.Delivery.Method, it.Delivery.Target, it.Destination.Method, it.Destination.Target)
			}
		}
		if r.mail != "" {
			if n := rec.getsOf(r.mail); n != 1 {
				t.Errorf("%s: Get(%s) = %d calls, want exactly 1 per decided item delivered by mail", r.name, r.mail, n)
			}
		}
	}
	if got := string(dlRawItem(t, raw, unanswered)["delivery"]); got != "null" {
		t.Errorf("an unanswered decision's delivery = %s, want null", got)
	}
	if n := rec.getsOf(supersededMail); n != 0 {
		t.Errorf("Get(%s) = %d: a mail a later delivery superseded is not read back", supersededMail, n)
	}
	for _, g := range rec.gets {
		if strings.HasPrefix(g, "0123") || strings.HasPrefix(g, "https://") {
			t.Errorf("Get(%q): only mail deliveries are read back", g)
		}
	}
}

func TestDecisionList_SupervisorSweepAndRecovery(t *testing.T) {
	allOK := func() map[string]string {
		return map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}
	}

	t.Run("newest open record by time, not by id string", func(t *testing.T) {
		f := dlSetup(t)
		var newest string
		for i := 1; i <= 10; i++ {
			f.at(dlBase.Add(time.Duration(i) * time.Minute))
			newest = f.sweep(decision.SweepRecord{V: 1, Sources: allOK(), Backlog: decision.Backlog{Mail: i}})
		}
		if newest != "mem-10" {
			t.Fatalf("fixture: the newest record is %s, want mem-10 so that id-string order (mem-10 < mem-9) would pick the wrong one", newest)
		}
		f.at(dlBase.Add(time.Hour))
		closed := f.sweep(decision.SweepRecord{V: 1, Sources: allOK(), Backlog: decision.Backlog{Mail: 99}})
		f.close(closed, "")

		l, _ := f.list()
		sw := l.Supervisor.Sweep
		if sw.Backlog["mail"] != 10 {
			t.Errorf("chosen sweep record has backlog.mail %d, want 10 (the newest OPEN record, %s)", sw.Backlog["mail"], newest)
		}
		if want := f.createdAt(newest); sw.At == nil || *sw.At != want {
			t.Errorf("sweep.at = %v, want %s (the record's CreatedAt)", sw.At, want)
		}
	})

	t.Run("stale boundary at 45 minutes", func(t *testing.T) {
		f := dlSetup(t)
		f.at(dlBase)
		id := f.sweep(decision.SweepRecord{V: 1, Sources: allOK()})
		at, _ := time.Parse(time.RFC3339, f.createdAt(id))
		for _, c := range []struct {
			age   time.Duration
			stale bool
		}{{45 * time.Minute, false}, {45*time.Minute + time.Second, true}} {
			f.now = at.Add(c.age)
			l, _ := f.list()
			if l.Supervisor.Sweep.Stale != c.stale {
				t.Errorf("now − at = %v: stale = %v, want %v", c.age, l.Supervisor.Sweep.Stale, c.stale)
			}
		}
	})

	complete := []struct {
		name string
		mut  func(*decision.SweepRecord)
		want bool
	}{
		{"all ok, no backlog", func(*decision.SweepRecord) {}, true},
		{"mail error", func(r *decision.SweepRecord) { r.Sources["mail"] = "error" }, false},
		{"branches error", func(r *decision.SweepRecord) { r.Sources["branches"] = "error" }, false},
		{"prs error", func(r *decision.SweepRecord) { r.Sources["prs"] = "error" }, false},
		{"agents error", func(r *decision.SweepRecord) { r.Sources["agents"] = "error" }, false},
		{"agents missing", func(r *decision.SweepRecord) { delete(r.Sources, "agents") }, false},
		{"mail backlog", func(r *decision.SweepRecord) { r.Backlog.Mail = 1 }, false},
		{"branches backlog", func(r *decision.SweepRecord) { r.Backlog.Branches = 1 }, false},
		{"bytes backlog", func(r *decision.SweepRecord) { r.Backlog.Bytes = 1 }, false},
	}
	for _, c := range complete {
		t.Run("complete: "+c.name, func(t *testing.T) {
			f := dlSetup(t)
			rec := decision.SweepRecord{V: 1, Sources: allOK()}
			c.mut(&rec)
			f.at(dlNow.Add(-5 * time.Minute))
			f.sweep(rec)
			l, _ := f.list()
			sw := l.Supervisor.Sweep
			if sw.Complete != c.want {
				t.Errorf("complete = %v, want %v", sw.Complete, c.want)
			}
			for _, name := range []string{"mail", "branches", "prs", "agents"} {
				want := rec.Sources[name]
				if want == "" {
					continue
				}
				if sw.Sources[name] != want {
					t.Errorf("sources.%s = %q, want %q", name, sw.Sources[name], want)
				}
			}
			wantBacklog := map[string]int{"mail": rec.Backlog.Mail, "branches": rec.Backlog.Branches, "bytes": rec.Backlog.Bytes}
			if !reflect.DeepEqual(sw.Backlog, wantBacklog) {
				t.Errorf("backlog = %v, want %v", sw.Backlog, wantBacklog)
			}
			if sw.Stale {
				t.Errorf("a 5-minute-old record reads stale")
			}
		})
	}

	t.Run("no sweep record", func(t *testing.T) {
		f := dlSetup(t)
		l, raw := f.list()
		sw := l.Supervisor.Sweep
		if got := string(dlRawSub(t, raw["supervisor"], "sweep", "at")); got != "null" || !sw.Stale || sw.Complete {
			t.Errorf("at=%s stale=%v complete=%v, want null/true/false", got, sw.Stale, sw.Complete)
		}
		for _, name := range []string{"mail", "branches", "prs", "agents"} {
			if sw.Sources[name] != "none" {
				t.Errorf("sources.%s = %q, want none", name, sw.Sources[name])
			}
		}
	})

	recovery := []struct {
		name string
		body string // "" = no file
		want string
	}{
		{"absent", "", "none"},
		{"halted", `{"v":1,"halted":true,"halt_reason":"x"}`, "halted"},
		{"attempts", `{"v":1,"attempts":2}`, "recovering"},
		{"pending step", `{"v":1,"pending_step_id":"mem-1"}`, "recovering"},
		{"garbage", "\x00not json", "halted"},
	}
	for _, c := range recovery {
		t.Run("recovery: "+c.name, func(t *testing.T) {
			f := dlSetup(t)
			if c.body != "" {
				p := recoveryStatePath(f.root, "supervisor")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			l, _ := f.list()
			if l.Supervisor.Recovery != c.want {
				t.Errorf("supervisor.recovery = %q, want %q", l.Supervisor.Recovery, c.want)
			}
		})
	}

	t.Run("running follows the factory's liveness scope", func(t *testing.T) {
		f := dlSetup(t)
		sess := session.SessionName("supervisor")
		l, _ := f.list()
		if l.Supervisor.Running {
			t.Errorf("no session: running = true")
		}
		f.fake.present[sess] = true
		l, _ = f.list()
		if !l.Supervisor.Running {
			t.Errorf("live session: running = false")
		}
		other := t.TempDir()
		if err := os.MkdirAll(filepath.Join(other, ".agentfactory"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, ".agentfactory", "factory.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		f.fake.env[sess] = map[string]string{"AF_ROOT": other}
		l, _ = f.list()
		if l.Supervisor.Running {
			t.Errorf("a live session whose AF_ROOT is another factory reads running = true, want false (m-1.4)")
		}
	})
}

func TestDecisionList_CallerAuthorityAndSession(t *testing.T) {
	rows := []struct {
		name, role  string
		tmux        bool
		sessionName string
		authority   string
		session     string
	}{
		{"no env", "", false, "", "operator", ""},
		{"AF_ROLE, no tmux", "alice", false, "", "agent", ""},
		{"tmux af identity", "", true, "af-manager", "agent", "af-manager"},
		{"tmux foreign session", "", true, "mysession", "operator", "mysession"},
		{"tmux hermetic test session", "", true, "af-test-abc123-manager", "operator", "af-test-abc123-manager"},
		{"session ignored without TMUX", "", false, "af-manager", "operator", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := dlSetup(t)
			t.Setenv("AF_ROLE", row.role)
			if row.tmux {
				t.Setenv("TMUX", "/tmp/tmux-1000/default,1,0")
			}
			f.fake.currentSession = row.sessionName
			l, _ := f.list()
			if l.Caller.Authority != row.authority || l.Caller.Session != row.session {
				t.Errorf("caller = {%q %q}, want {%q %q}", l.Caller.Authority, l.Caller.Session, row.authority, row.session)
			}
		})
	}
}

func TestDecisionList_Ordering(t *testing.T) {
	f := dlSetup(t)
	alice := f.formulaRun("alice", "fable-implement", "")
	bob := f.formulaRun("bob", "fable-implement", "")
	f.close(bob.Step, "")

	at := func(min int) time.Time { return dlBase.Add(time.Duration(min) * 10 * time.Minute) }
	raiseAt := func(min int, title string, run decision.Run, blocking bool) string {
		f.at(at(min))
		raiser := "carol"
		if run.Instance == alice.Instance {
			raiser = "alice"
		} else if run.Instance == bob.Instance {
			raiser = "bob"
		}
		return f.raise(dlSpec(decision.KindMail, title, raiser, run, blocking))
	}
	rephrase := func(id string) {
		f.ev(id, decision.RephraseRequestedEvent{Actor: "operator", Via: decisionViaCLI, Asked: "simpler please", Guidance: "one sentence"})
	}

	o5 := raiseAt(0, "recorded blocking, not holding", bob, true)
	o1 := raiseAt(1, "open", decision.Run{}, false)
	o3 := raiseAt(2, "rephrasing and blocking", alice, true)
	rephrase(o3)
	o4 := raiseAt(3, "rephrasing", decision.Run{}, false)
	rephrase(o4)
	f.at(at(4))
	o6 := f.raise(dlSpec(decision.KindMail, "tie one", "carol", decision.Run{}, false))
	f.at(at(4))
	o7 := f.raise(dlSpec(decision.KindMail, "tie two", "carol", decision.Run{}, false))
	o2 := raiseAt(5, "blocking", alice, true)

	decidedAt := func(raised int, title string) string { return raiseAt(raised, title, decision.Run{}, false) }
	answerAt := func(id string, min int) {
		f.at(at(min))
		f.answer(id, "a")
	}
	recordDelivery := func(id, state, method string) {
		f.ev(id, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: method, State: state, Ref: "ref-" + state})
	}
	d1 := decidedAt(6, "pending")
	answerAt(d1, 10)
	d2 := decidedAt(6, "failed")
	answerAt(d2, 12)
	recordDelivery(d2, decision.DeliveryFailed, decision.MethodMail)
	d3 := decidedAt(6, "written")
	answerAt(d3, 11)
	recordDelivery(d3, decision.DeliveryWritten, decision.MethodDoc)
	d4 := decidedAt(6, "posted")
	answerAt(d4, 13)
	recordDelivery(d4, decision.DeliveryPosted, decision.MethodReview)
	d5 := decidedAt(6, "withdrawn unanswered")
	f.at(at(14))
	f.ev(d5, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "pull request merged"})
	d6 := decidedAt(6, "delivered by mail")
	answerAt(d6, 9)
	f.deliverMail(d6, "carol", f.mailTo("carol"))
	d7 := decidedAt(6, "answered then withdrawn")
	answerAt(d7, 8)
	f.at(at(15))
	f.ev(d7, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "branch gone", AnswerUndelivered: true})

	l, _ := f.list()
	tieLo, tieHi := o6, o7
	if tieHi < tieLo {
		tieLo, tieHi = tieHi, tieLo
	}
	wantOpen := []string{o3, o2, o5, o1, tieLo, tieHi, o4}
	if got := dlIDs(l.Open); !reflect.DeepEqual(got, wantOpen) {
		t.Errorf("open = %v\nwant   %v\n(wire-blocking first whatever the status, then open, then rephrasing; oldest raised_at first; ties by id)", got, wantOpen)
	}
	wantDecided := []string{d2, d1, d5, d4, d3, d6, d7}
	if got := dlIDs(l.Decided); !reflect.DeepEqual(got, wantDecided) {
		t.Errorf("decided = %v\nwant      %v\n(not confirmed first, then confirmed; newest answer — or withdrawal when unanswered — first)", got, wantDecided)
	}
	if it, where, _ := l.find(o5); where != "" && it.Blocking {
		t.Errorf("%s is recorded blocking but its step is closed: wire blocking must be false", o5)
	}
	if it, where, _ := l.find(o1); where != "" && it.RaisedAt != dlRFC(at(1)) {
		t.Errorf("raised_at = %q, want the root's CreatedAt %q", it.RaisedAt, dlRFC(at(1)))
	}
}

func TestDecisionList_ErrorEnvelope(t *testing.T) {
	assertEnvelope := func(t *testing.T, out string) {
		t.Helper()
		l, raw := dlDecode(t, out)
		if got := dlKeys(raw); !reflect.DeepEqual(got, []string{"error", "state", "v"}) {
			t.Errorf("error envelope keys = %v, want [error state v]", got)
		}
		if l.State != "error" || l.V != 1 || l.Error == "" {
			t.Errorf("envelope = {state %q v %d error %q}, want {error 1 <non-empty>}", l.State, l.V, l.Error)
		}
	}

	t.Run("not a factory", func(t *testing.T) {
		dlSetup(t)
		t.Chdir(t.TempDir())
		out, err := execDecision(t, "", "list", "--json")
		if err != nil {
			t.Fatalf("--json must exit 0 on an infrastructure error, got %v", err)
		}
		assertEnvelope(t, out)
		if _, err := execDecision(t, "", "list"); err == nil {
			t.Errorf("text mode outside a factory returned nil; want a non-nil error")
		}
	})

	t.Run("store unavailable", func(t *testing.T) {
		dlSetup(t)
		orig, origAt := newIssueStore, newIssueStoreAt
		storeErr := errors.New("store unavailable")
		newIssueStore = func(string, string) (issuestore.Store, error) { return nil, storeErr }
		newIssueStoreAt = func(string, string) (issuestore.Store, error) { return nil, storeErr }
		t.Cleanup(func() { newIssueStore, newIssueStoreAt = orig, origAt })
		out, err := execDecision(t, "", "list", "--json")
		if err != nil {
			t.Fatalf("--json must exit 0 when the store cannot be opened, got %v", err)
		}
		assertEnvelope(t, out)
	})

	t.Run("AF_ROOT names another factory: downgraded with a warning", func(t *testing.T) {
		dlSetup(t)
		other := t.TempDir()
		if err := os.MkdirAll(filepath.Join(other, ".agentfactory"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, ".agentfactory", "factory.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AF_ROOT", other)
		var out string
		var err error
		stderr := captureStderr(t, func() { out, err = execDecision(t, "", "list", "--json") })
		if err != nil {
			t.Fatalf("list --json under a root mismatch: %v", err)
		}
		l, _ := dlDecode(t, out)
		if l.State != "ok" {
			t.Errorf("state = %q (%q), want ok: a read-only command downgrades a root mismatch", l.State, l.Error)
		}
		if !strings.Contains(stderr, "factory root mismatch") {
			t.Errorf("stderr = %q, want the root-mismatch warning", stderr)
		}
	})
}

func dlReadGolden(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden %s: %v\nregenerate with: %s", path, err, decisionListGoldenRegen)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("golden %s does not parse: %v", path, err)
	}
	return doc
}

func dlWriteGolden(t *testing.T, path, out string) {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(strings.TrimSpace(out)), "", "  "); err != nil {
		t.Fatalf("indenting %s: %v", path, err)
	}
	buf.WriteByte('\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dlSeedWall is wall.json: every kind, every band, every delivery state (recorded, reset-derived
// and re-sling-derived failed), a rephrase, a restate's original, and GATE fixtures per M11.
func dlSeedWall(f *dlFix) {
	f.fake.present[session.SessionName("supervisor")] = true
	f.fake.present[session.SessionName("alice")] = true
	alice := f.formulaRun("alice", "web-design", "")
	bob := f.formulaRun("bob", "fable-implement", "")
	f.close(bob.Instance, config.CloseReasonResetSling)
	f.at(dlNow.Add(-10 * time.Minute))
	f.sweep(decision.SweepRecord{V: 1, MailThrough: "2026-12-01T11:49:00Z", Heads: map[string]string{"feat/ui": "0123abcd"},
		PRsThrough: "2026-12-01T11:49:00Z", Sources: map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}})

	step := 0
	next := func() { step++; f.at(dlBase.Add(time.Duration(step) * 4 * time.Minute)) }
	mail := func(title, raiser string, run decision.Run, blocking bool) string {
		next()
		return f.raise(dlSpec(decision.KindMail, title, raiser, run, blocking))
	}
	scan := func(kind decision.Kind, title string) string {
		next()
		spec := dlSpec(kind, title, "supervisor", decision.Run{}, false)
		spec.Description.Branch = "feat/docs"
		return f.raise(spec)
	}
	gate := func(title string) string {
		next()
		spec := dlSpec(decision.KindGate, title, "alice", alice, false)
		spec.Description.Branch = "feat/ui"
		return f.raise(spec)
	}
	answer := func(id, choice string) { next(); f.answer(id, choice) }
	deliver := func(id, method, state, ref, note string) {
		next()
		f.ev(id, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: method, State: state, Ref: ref, Note: note})
	}
	deliverMail := func(id, to string) string {
		next()
		m := f.mailTo(to)
		f.deliverMail(id, to, m)
		return m
	}

	mail("Which cache key?", "alice", alice, true)
	scan(decision.KindDoc, "Which retention period?")
	rev := scan(decision.KindReview, "Rename the flag?")
	next()
	f.ev(rev, decision.RephraseRequestedEvent{Actor: "operator", Via: "web", Asked: "What does each option break?", Guidance: "Name the callers."})
	gate("Approve the prototype?")
	restated := mail("Which log level?", "alice", alice, false)
	next()
	f.ev(restated, decision.RestatedEvent{Actor: "supervisor", Via: decisionViaChat, Title: "Default log level",
		Question: "Should the default log level be info or debug?", Options: dlOptions(decision.KindMail)})

	answer(mail("Pending answer", "alice", alice, false), "a")
	failedDoc := scan(decision.KindDoc, "Recorded failure")
	answer(failedDoc, "b")
	deliver(failedDoc, decision.MethodDoc, decision.DeliveryFailed, "", "the branch is gone")
	resetMail := mail("Reset mail", "alice", alice, false)
	answer(resetMail, "a")
	f.close(deliverMail(resetMail, "alice"), config.CloseReasonResetDown)
	reslung := mail("Re-slung", "bob", bob, false)
	answer(reslung, "a")
	deliverMail(reslung, "bob")
	delivered := mail("Delivered", "alice", alice, false)
	answer(delivered, "b")
	deliverMail(delivered, "alice")
	acked := mail("Acknowledged", "alice", alice, false)
	answer(acked, "a")
	f.close(deliverMail(acked, "alice"), "")
	written := scan(decision.KindDoc, "Written")
	answer(written, "a")
	deliver(written, decision.MethodDoc, decision.DeliveryWritten, "0123abcd", "")
	posted := scan(decision.KindReview, "Posted")
	answer(posted, "b")
	deliver(posted, decision.MethodReview, decision.DeliveryPosted, "https://github.com/acme/widgets/pull/808#discussion_r1", "")
	gateDone := gate("Approve the second prototype?")
	answer(gateDone, "approve")
	deliver(gateDone, decision.MethodGate, decision.DeliveryWritten, "4567cdef", "")
	withdrawn := scan(decision.KindDoc, "Withdrawn")
	next()
	f.ev(withdrawn, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "the document now answers it"})
	undelivered := mail("Withdrawn before delivery", "bob", bob, false)
	answer(undelivered, "a")
	next()
	f.ev(undelivered, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "pull request merged", AnswerUndelivered: true})
	reopened := mail("Reopened", "alice", alice, false)
	answer(reopened, "a")
	next()
	f.ev(reopened, decision.ReopenedEvent{Actor: "operator", Via: decisionViaCLI, Reason: "wrong option"})
	next()
	f.ev(reopened, decision.NoteEvent{Actor: "supervisor", Via: decisionViaChat, Text: "Waiting for a new answer."})
	// Appended last, so every earlier record keeps the mem-N id the web tests pin.
	settled := scan(decision.KindReview, "Settled on the pull request")
	next()
	f.ev(settled, decision.SettledEvent{Actor: "supervisor", Via: decisionViaChat,
		Ref: "https://github.com/acme/widgets/pull/808#discussion_r3", Asked: 2, Matched: "a", Text: "Go with a.",
		Basis: "first-eligible-reply", ByFactoryLogin: true, CommentAt: "2026-12-01T11:56:00Z", PRState: "merged"})
}

func dlSeedOffline(f *dlFix) {
	alice := f.formulaRun("alice", "fable-implement", "")
	f.at(dlNow.Add(-3 * time.Hour))
	f.sweep(decision.SweepRecord{V: 1, Sources: map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}})
	f.at(dlBase.Add(5 * time.Minute))
	f.raise(dlSpec(decision.KindMail, "Which cache key?", "alice", alice, true))
	f.at(dlBase.Add(10 * time.Minute))
	spec := dlSpec(decision.KindDoc, "Which retention period?", "supervisor", decision.Run{}, false)
	spec.Description.Branch = "feat/docs"
	f.raise(spec)
	f.at(dlBase.Add(15 * time.Minute))
	d := f.raise(dlSpec(decision.KindMail, "Delivered", "alice", alice, false))
	f.answer(d, "a")
	f.deliverMail(d, "alice", f.mailTo("alice"))
}

func dlAssertWall(t *testing.T, l dlListJSON) {
	t.Helper()
	all := append(append([]dlItemJSON(nil), l.Open...), l.Decided...)
	kinds := map[string]bool{}
	states := map[string]bool{}
	statuses := map[string]bool{}
	var original, rephrase, halted bool
	for _, it := range all {
		kinds[it.Kind] = true
		statuses[it.Status] = true
		if it.Delivery != nil {
			states[it.Delivery.State] = true
		}
		original = original || it.Original != nil
		rephrase = rephrase || it.Rephrase != nil
		halted = halted || it.Blocking
		if it.Kind == "GATE" {
			if !dlGateFormRe(it.Destination.File) {
				t.Errorf("GATE %s destination.file %q is not .designs/<id>/prototype-v<N>/feedback-form.md", it.ID, it.Destination.File)
			}
			var keys []string
			for _, o := range it.Options {
				keys = append(keys, o.Key)
			}
			if !reflect.DeepEqual(keys, []string{"approve", "changes", "reject"}) {
				t.Errorf("GATE %s options %v, want [approve changes reject]", it.ID, keys)
			}
		}
	}
	if !reflect.DeepEqual(kinds, map[string]bool{"MAIL": true, "DOC": true, "GATE": true, "REVIEW": true}) {
		t.Errorf("kinds = %v, want exactly MAIL DOC GATE REVIEW", kinds)
	}
	for _, s := range []string{"pending", "delivered", "acknowledged", "written", "posted", "failed"} {
		if !states[s] {
			t.Errorf("no delivery in state %q", s)
		}
	}
	for _, s := range []string{"open", "rephrasing", "answered", "failed", "withdrawn", "settled"} {
		if !statuses[s] {
			t.Errorf("no decision with status %q", s)
		}
	}
	var settled []dlItemJSON
	for _, it := range l.Decided {
		if it.Status == "settled" {
			settled = append(settled, it)
		}
	}
	if len(settled) != 1 {
		t.Errorf("decided holds %d settled decisions, want exactly 1", len(settled))
	}
	for _, it := range settled {
		if it.Answer != nil || it.Delivery != nil || it.Settlement == nil {
			t.Errorf("settled %s: answer %v, delivery %v, settlement %v; want no answer, no delivery and a settlement (a matched option is not an answer)",
				it.ID, it.Answer, it.Delivery, it.Settlement)
		}
	}
	for _, it := range l.Open {
		if it.Settlement != nil {
			t.Errorf("open %s carries a settlement %+v; only a settled decision does", it.ID, *it.Settlement)
		}
	}
	if !original || !rephrase || !halted {
		t.Errorf("original=%v rephrase=%v blocking=%v; wall needs all three", original, rephrase, halted)
	}
}

func dlGateFormRe(p string) bool {
	parts := strings.Split(p, "/")
	if len(parts) != 4 || parts[0] != ".designs" || parts[1] == "" || parts[3] != "feedback-form.md" {
		return false
	}
	n := strings.TrimPrefix(parts[2], "prototype-v")
	if n == parts[2] || n == "" {
		return false
	}
	return strings.Trim(n, "0123456789") == ""
}

func TestDecisionList_GoldenFixtures(t *testing.T) {
	dir := filepath.Join(moduleRoot(t), decisionListGoldenDir)

	scenarios := []struct {
		name  string
		build func(t *testing.T) string
	}{
		{"empty.json", func(t *testing.T) string {
			f := dlSetup(t)
			out := f.listOut()
			if l, _ := dlDecode(t, out); l.State != "ok" || len(l.Open)+len(l.Decided)+len(l.Integrity) != 0 || l.Supervisor.Sweep.At != nil {
				t.Errorf("empty scenario is not empty: %s", out)
			}
			return out
		}},
		{"wall.json", func(t *testing.T) string {
			f := dlSetup(t)
			dlSeedWall(f)
			out := f.listOut()
			l, _ := dlDecode(t, out)
			dlAssertWall(t, l)
			return out
		}},
		{"offline-supervisor-stopped.json", func(t *testing.T) string {
			f := dlSetup(t)
			dlSeedOffline(f)
			out := f.listOut()
			if l, _ := dlDecode(t, out); l.Supervisor.Running || len(l.Open) == 0 {
				t.Errorf("offline scenario needs supervisor.running false and an open decision: %s", out)
			}
			return out
		}},
		{"error.json", func(t *testing.T) string {
			f := dlSetup(t)
			f.recorder().listErr = errors.New("store unavailable")
			out, err := execDecision(t, "", "list", "--json")
			if err != nil {
				t.Fatalf("--json must exit 0 on a store error: %v", err)
			}
			if l, _ := dlDecode(t, out); l.State != "error" || l.V != 1 || !strings.Contains(l.Error, "store unavailable") {
				t.Errorf("error scenario envelope: %s", out)
			}
			return out
		}},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			path := filepath.Join(dir, sc.name)
			var want any
			if !*updateDecisionGolden {
				want = dlReadGolden(t, path)
			}
			out := sc.build(t)
			if *updateDecisionGolden {
				dlWriteGolden(t, path, out)
				return
			}
			var got any
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); err != nil {
				t.Fatalf("emitter output does not parse: %v\n%s", err, out)
			}
			compareJSON(t, "decision-list/"+sc.name, "", want, got)
		})
	}

	t.Run("repo", func(t *testing.T) {
		for _, c := range []struct{ origin, want string }{
			{"git@github.com:acme/widgets.git", "acme/widgets"},
			{"git@github.com:acme/widgets", "acme/widgets"},
			{"https://github.com/acme/widgets.git", "acme/widgets"},
			{"https://github.com/acme/widgets", "acme/widgets"},
			{"ssh://git@github.com/acme/widgets.git", "acme/widgets"},
			{"ssh://git@github.com/acme/widgets", "acme/widgets"},
			{"https://gitlab.com/acme/widgets.git", ""},
			{"https://user:token@github.com/acme/widgets.git", ""},
			{"", ""},
		} {
			f := dlSetup(t)
			f.git.origin = c.origin
			l, _ := f.list()
			if l.Repo != c.want {
				t.Errorf("origin %q: repo = %q, want %q", c.origin, l.Repo, c.want)
			}
		}
	})
}

func TestDecisionList_ReadIsBoundedAndLocal(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	f.worktree("wt-r", "carol", "feat/r")
	f.tenant("bob", "wt-r", "wt-r")

	openDoc := dlSpec(decision.KindDoc, "Open doc", "supervisor", decision.Run{}, false)
	openDoc.Description.Branch = "feat/r"
	f.raise(openDoc)
	f.raise(dlSpec(decision.KindMail, "Open mail", "alice", decision.Run{}, false))

	byMail := f.raise(dlSpec(decision.KindMail, "Delivered", "alice", decision.Run{}, false))
	f.answer(byMail, "a")
	m1 := f.mailTo("alice")
	f.deliverMail(byMail, "alice", m1)
	acked := f.raise(dlSpec(decision.KindMail, "Acknowledged", "alice", decision.Run{}, false))
	f.answer(acked, "a")
	m2 := f.mailTo("alice")
	f.deliverMail(acked, "alice", m2)
	f.close(m2, "")
	written := f.raise(dlSpec(decision.KindDoc, "Written", "supervisor", decision.Run{}, false))
	f.answer(written, "a")
	f.ev(written, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodDoc, State: decision.DeliveryWritten, Ref: "0123abcd"})

	orphanParent := f.raise(dlSpec(decision.KindMail, "Closed outside", "alice", decision.Run{}, false))
	f.ev(orphanParent, decision.NoteEvent{Actor: "supervisor", Via: decisionViaChat, Text: "x"})
	f.close(orphanParent, "x")
	f.sweep(decision.SweepRecord{V: 1, Sources: map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}})

	rec := f.recorder()
	f.git.calls = nil
	f.fake.ops = nil
	l, _ := f.list()
	if len(l.Open)+len(l.Decided) != 5 {
		t.Fatalf("listed %d decisions, want 5 — the read must have run for its bounds to mean anything", len(l.Open)+len(l.Decided))
	}

	if len(rec.lists) == 0 || len(rec.lists) > 3 {
		t.Errorf("List called %d times, want 1..3 (roots, events, sweep)", len(rec.lists))
	}
	decisionLabels := []string{decision.LabelDecision, decision.LabelEvent, decision.LabelSweep}
	for i, flt := range rec.lists {
		if flt.Assignee != decision.Assignee {
			t.Errorf("List #%d Assignee = %q, want operator", i, flt.Assignee)
		}
		n := 0
		for _, lab := range flt.Labels {
			if slices.Contains(decisionLabels, lab) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("List #%d labels %v, want exactly one of %v", i, flt.Labels, decisionLabels)
		}
		if flt.IncludeAllAgents || flt.IncludeClosed {
			t.Errorf("List #%d IncludeAllAgents=%v IncludeClosed=%v, want both false", i, flt.IncludeAllAgents, flt.IncludeClosed)
		}
	}
	gets := append([]string(nil), rec.gets...)
	sort.Strings(gets)
	wantGets := []string{m1, m2, orphanParent}
	sort.Strings(wantGets)
	if !reflect.DeepEqual(gets, wantGets) {
		t.Errorf("Gets = %v, want %v (one per decided item delivered by mail, one per integrity parent)", gets, wantGets)
	}

	origin := 0
	for _, c := range f.git.calls {
		rest := c.args
		if len(rest) >= 2 && rest[0] == "-C" {
			rest = rest[2:]
		}
		switch {
		case c.name == "git" && slices.Equal(rest, []string{"remote", "get-url", "origin"}):
			origin++
		case c.name == "git" && len(rest) > 0 && rest[0] == "symbolic-ref":
		default:
			t.Errorf("list ran %s %v; only the origin URL and live-HEAD reads are local and allowed", c.name, c.args)
		}
	}
	if origin == 0 {
		t.Errorf("the origin URL was never read: repo comes from runGitDetect")
	}
	for dir, n := range f.git.headReads() {
		if n > 1 {
			t.Errorf("live HEAD of %s read %d times, want at most 1", dir, n)
		}
	}
	hasSession := map[string]int{}
	for _, op := range f.fake.ops {
		if name, ok := strings.CutPrefix(op, "HasSession "); ok {
			hasSession[name]++
		}
	}
	if hasSession[session.SessionName("supervisor")] != 1 {
		t.Errorf("HasSession(%s) = %d calls, want 1", session.SessionName("supervisor"), hasSession[session.SessionName("supervisor")])
	}
	for name, n := range hasSession {
		if n > 1 {
			t.Errorf("HasSession(%s) called %d times in one list call, want at most 1 (m-1.7)", name, n)
		}
	}
}
