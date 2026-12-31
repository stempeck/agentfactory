package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// The literals, not the constants: a test pinned to the constant would still pass if the constant
// were left empty or changed.
const (
	dswRefusal  = "this is not the cursor of an intake; run af decision intake again"
	dswArchived = "decision-archived"
	dswThreadID = "dsw-thread"
)

var (
	dswRecordKeys   = []string{"backlog", "heads", "mail_at_cursor", "mail_through", "prs_through", "sources", "threads_at_cursor", "threads_through", "v"}
	dswEnvelopeKeys = []string{"id", "reason", "state"}
)

// dswRecordJSON decodes a stored sweep record with tags written here, so a renamed production tag
// fails instead of decoding to a zero value.
type dswRecordJSON struct {
	V               int               `json:"v"`
	MailThrough     string            `json:"mail_through"`
	MailAtCursor    []string          `json:"mail_at_cursor"`
	ThreadsThrough  string            `json:"threads_through"`
	ThreadsAtCursor []string          `json:"threads_at_cursor"`
	Heads           map[string]string `json:"heads"`
	PRsThrough      string            `json:"prs_through"`
	Sources         map[string]string `json:"sources"`
	Backlog         dp2Backlog        `json:"backlog"`
}

func dswSetup(t *testing.T) (*dlFix, *dp2Repo) {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)
	f.at(dlBase)
	return f, r
}

// dswStamp formats an instant the way intake writes a cursor time: microseconds, cut not rounded,
// which is the precision sweep compares at (m-2.4).
func dswStamp(ts time.Time) string { return ts.UTC().Format(decision.CursorTimeLayout) }

func dswMail(f *dlFix, to, from string, at time.Time, labels ...string) issuestore.Issue {
	f.t.Helper()
	f.at(at)
	return f.create(issuestore.CreateParams{
		Title:    "mail from " + from,
		Assignee: to,
		Type:     issuestore.TypeTask,
		Priority: issuestore.PriorityNormal,
		Actor:    from,
		Labels:   append([]string{"mail:true", "from:" + from, "to:" + to, "msg-type:notification"}, labels...),
	})
}

type dswThread struct {
	raise string
	root  string
}

// dswThreadRoot is an open root citing alice's raise mail, so replies filed to alice in that mail's
// thread are thread replies in RL-19's sense.
func dswThreadRoot(f *dlFix, at time.Time) dswThread {
	f.t.Helper()
	raise := dswMail(f, "supervisor", "alice", at, "thread:"+dswThreadID)
	spec := dlSpec(decision.KindMail, "Threaded question", "alice", decision.Run{}, false)
	spec.SourceKey = decision.MailSourceKey(raise.ID)
	spec.Description.Source.MailID = raise.ID
	return dswThread{raise: raise.ID, root: f.raise(spec)}
}

func (th dswThread) reply(f *dlFix, at time.Time) issuestore.Issue {
	f.t.Helper()
	return dswMail(f, "alice", "manager", at, "thread:"+dswThreadID, "reply-to:"+th.raise)
}

func dswSweep(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	return execDecision(t, stdin, append([]string{"sweep"}, args...)...)
}

// dswSweeps lists every sweep record, open or closed, by (CreatedAt, ID).
func dswSweeps(t *testing.T, f *dlFix) []issuestore.Issue {
	t.Helper()
	recs, err := f.store.List(context.Background(), issuestore.Filter{
		Assignee:      decision.Assignee,
		Labels:        []string{decision.LabelSweep},
		IncludeClosed: true,
	})
	if err != nil {
		t.Fatalf("listing sweep records: %v", err)
	}
	sort.Slice(recs, func(i, j int) bool {
		if !recs[i].CreatedAt.Equal(recs[j].CreatedAt) {
			return recs[i].CreatedAt.Before(recs[j].CreatedAt)
		}
		return recs[i].ID < recs[j].ID
	})
	return recs
}

func dswOpenIDs(recs []issuestore.Issue) []string {
	var ids []string
	for _, r := range recs {
		if !r.Status.IsTerminal() {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// dswNewSweep returns the one sweep record the run created, reporting (not stopping) when there is
// not exactly one, so a test can go on to its other assertions.
func dswNewSweep(t *testing.T, f *dlFix, before []issuestore.Issue, out string) (issuestore.Issue, bool) {
	t.Helper()
	known := map[string]bool{}
	for _, r := range before {
		known[r.ID] = true
	}
	var fresh []issuestore.Issue
	for _, r := range dswSweeps(t, f) {
		if !known[r.ID] {
			fresh = append(fresh, r)
		}
	}
	if len(fresh) != 1 {
		t.Errorf("sweep created %d new sweep records, want exactly 1; output:\n%s", len(fresh), out)
		return issuestore.Issue{}, false
	}
	return fresh[0], true
}

func dswRecord(t *testing.T, iss issuestore.Issue) dswRecordJSON {
	t.Helper()
	rec, keys := dp2JSON[dswRecordJSON](t, iss.Description)
	if !slices.Equal(keys, dswRecordKeys) {
		t.Errorf("sweep record %s keys = %v, want exactly %v", iss.ID, keys, dswRecordKeys)
	}
	return rec
}

func dswGet(t *testing.T, f *dlFix, id string) issuestore.Issue {
	t.Helper()
	iss, err := f.store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return iss
}

func dswAssertClosed(t *testing.T, f *dlFix, id, reason, what string) {
	t.Helper()
	iss := dswGet(t, f, id)
	if iss.Status != issuestore.StatusClosed || iss.CloseReason != reason {
		t.Errorf("%s %s: status %q reason %q, want closed with reason %q", what, id, iss.Status, iss.CloseReason, reason)
	}
}

func dswAssertOpen(t *testing.T, f *dlFix, id, what string) {
	t.Helper()
	if iss := dswGet(t, f, id); iss.Status.IsTerminal() {
		t.Errorf("%s %s: status %q (reason %q), want open", what, id, iss.Status, iss.CloseReason)
	}
}

// dswAssertCarries checks that the recorded values are the cursor's, heads aside.
func dswAssertCarries(t *testing.T, got dswRecordJSON, c decision.Cursor) {
	t.Helper()
	if got.V != 1 {
		t.Errorf("record v = %d, want 1", got.V)
	}
	if got.MailThrough != c.MailThrough || !slices.Equal(got.MailAtCursor, c.MailAtCursor) {
		t.Errorf("record mail pair = %q %v, want the cursor's %q %v", got.MailThrough, got.MailAtCursor, c.MailThrough, c.MailAtCursor)
	}
	if got.ThreadsThrough != c.ThreadsThrough || !slices.Equal(got.ThreadsAtCursor, c.ThreadsAtCursor) {
		t.Errorf("record thread pair = %q %v, want the cursor's %q %v", got.ThreadsThrough, got.ThreadsAtCursor, c.ThreadsThrough, c.ThreadsAtCursor)
	}
	if got.PRsThrough != c.PRsThrough {
		t.Errorf("record prs_through = %q, want the cursor's %q", got.PRsThrough, c.PRsThrough)
	}
	if !maps.Equal(got.Sources, c.Sources) {
		t.Errorf("record sources = %v, want the cursor's %v", got.Sources, c.Sources)
	}
	if want := (dp2Backlog{Mail: c.Backlog.Mail, Branches: c.Backlog.Branches, Bytes: c.Backlog.Bytes}); got.Backlog != want {
		t.Errorf("record backlog = %+v, want the cursor's %+v", got.Backlog, want)
	}
}

type dswState struct {
	ID     string
	Status issuestore.Status
	Reason string
}

func dswSnapshot(t *testing.T, f *dlFix) []dswState {
	t.Helper()
	all, err := f.store.List(context.Background(), issuestore.Filter{IncludeClosed: true, IncludeAllAgents: true})
	if err != nil {
		t.Fatalf("listing the store: %v", err)
	}
	out := make([]dswState, 0, len(all))
	for _, iss := range all {
		out = append(out, dswState{ID: iss.ID, Status: iss.Status, Reason: iss.CloseReason})
	}
	return out
}

// dswAssertRefused runs stdin through sweep in text and --json modes and requires DD:683's line,
// no record created or closed, and no decisionGit call: every refusal comes from steps 2-4, which
// run before the first git call (step 5).
func dswAssertRefused(t *testing.T, f *dlFix, closes *dp2Store, git *dp2GitLog, stdin string) {
	t.Helper()
	before, nCloses, nGit := dswSnapshot(t, f), len(closes.log()), len(git.all())

	out, err := dswSweep(t, stdin)
	if err == nil || err.Error() != dswRefusal {
		t.Errorf("sweep: err %v, want the refusal %q; output:\n%s", err, dswRefusal, out)
	}
	out, err = dswSweep(t, stdin, "--json")
	if err != nil {
		t.Errorf("sweep --json: err %v, want exit 0 with a refused envelope; output:\n%s", err, out)
	} else {
		env, keys := dp2JSON[dp2Envelope](t, out)
		if !slices.Equal(keys, dswEnvelopeKeys) || env.State != "refused" || env.Reason != dswRefusal {
			t.Errorf("sweep --json = %s (keys %v), want {state refused, reason %q}", strings.TrimSpace(out), keys, dswRefusal)
		}
	}

	if after := dswSnapshot(t, f); !slices.Equal(after, before) {
		t.Errorf("a refused cursor changed the store:\nbefore %v\nafter  %v", before, after)
	}
	if got := closes.log(); len(got) != nCloses {
		t.Errorf("a refused cursor closed records: %+v", got[nCloses:])
	}
	if got := git.argvs(); len(got) != nGit {
		t.Errorf("a refused cursor ran git: %v", got[nGit:])
	}
}

func dswChildren(t *testing.T, f *dlFix, rootID string) []string {
	t.Helper()
	evs, err := f.store.List(context.Background(), issuestore.Filter{Parent: rootID, IncludeClosed: true})
	if err != nil {
		t.Fatalf("listing events of %s: %v", rootID, err)
	}
	var ids []string
	for _, ev := range evs {
		ids = append(ids, ev.ID)
	}
	return ids
}

// dswScan raises a scan decision: it has no run, so no run can end under its mail deliveries and
// list's derived status depends on the delivery alone.
func dswScan(f *dlFix, title string, at time.Time) string {
	f.t.Helper()
	f.at(at)
	return f.raise(dlSpec(decision.KindMail, title, "carol", decision.Run{}, false))
}

func dswDeliver(f *dlFix, id, method, target, state, ref, rule string) string {
	f.t.Helper()
	return f.ev(id, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: method, Target: target,
		State: state, Ref: ref, Rule: rule})
}

func dswAllOK() map[string]string {
	return map[string]string{decision.SourceMail: "ok", decision.SourceBranches: "ok", decision.SourcePRs: "ok", decision.SourceAgents: "ok"}
}

func TestDecisionSweep_RecordsCursorMergesHeadsClosesOlder(t *testing.T) {
	f, r := dswSetup(t)
	h1 := r.branch("a", map[string]string{"docs/a.md": "# A\n"})
	h2 := r.branch("b", map[string]string{"docs/b.md": "# B\n"})
	h3 := r.branch("gone", map[string]string{"docs/gone.md": "# Gone\n"})
	h1Moved := r.commit("a", map[string]string{"docs/a.md": "# A\n\nmoved\n"}, "move a")
	r.push("a")
	h4 := r.branch("c", map[string]string{"docs/c.md": "# C\n"})
	r.deleteRemote("gone")
	r.fetch()

	th := dswThreadRoot(f, dlBase)
	m1 := dswMail(f, "supervisor", "alice", dlBase.Add(10*time.Second+123456789*time.Nanosecond))
	m2 := dswMail(f, "manager", "bob", dlBase.Add(20*time.Second+987654321*time.Nanosecond))
	reply := th.reply(f, dlBase.Add(30*time.Second+555555555*time.Nanosecond))
	if m2.CreatedAt.Nanosecond()%1000 == 0 || reply.CreatedAt.Nanosecond()%1000 == 0 {
		t.Fatalf("fixture: mail CreatedAt must carry nanoseconds (m-2.4): %v %v", m2.CreatedAt, reply.CreatedAt)
	}

	f.at(dlBase.Add(time.Minute))
	r0 := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{MailThrough: dswStamp(dlBase), Heads: map[string]string{"b": h1}}))
	r1 := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{
		MailThrough:    dswStamp(dlBase.Add(5 * time.Second)),
		ThreadsThrough: dswStamp(dlBase.Add(2 * time.Second)),
		Heads:          map[string]string{"a": h1, "b": h2, "gone": h3},
	}))
	cur := dp2Cursor(decision.Cursor{
		MailThrough:     dswStamp(m2.CreatedAt),
		MailAtCursor:    []string{m1.ID, m2.ID},
		ThreadsThrough:  dswStamp(reply.CreatedAt),
		ThreadsAtCursor: []string{reply.ID},
		Heads:           map[string]string{"a": h1Moved, "c": h4},
		PRsThrough:      "2026-12-01T08:30:00Z",
		Sources:         map[string]string{decision.SourceMail: "ok", decision.SourceBranches: "ok", decision.SourcePRs: "error", decision.SourceAgents: "ok"},
		Backlog:         decision.Backlog{Mail: 3, Branches: 1, Bytes: 2048},
	})
	stdin := dp2CursorStdin(t, cur)
	closes := dp2CloseLog(f)

	f.at(dlBase.Add(2 * time.Minute))
	before := dswSweeps(t, f)
	out, err := dswSweep(t, stdin)
	if err != nil {
		t.Fatalf("sweep: %v\n%s", err, out)
	}
	rec, ok := dswNewSweep(t, f, before, out)
	if !ok {
		t.FailNow()
	}
	if out != rec.ID+"\n" {
		t.Errorf("sweep printed %q, want the new record's id %q and a newline", out, rec.ID)
	}
	if rec.Status.IsTerminal() || !slices.Contains(rec.Labels, decision.LabelSweep) {
		t.Errorf("new record %s: status %q labels %v, want an open sweep record", rec.ID, rec.Status, rec.Labels)
	}
	got := dswRecord(t, rec)
	dswAssertCarries(t, got, cur)
	if want := map[string]string{"a": h1Moved, "b": h2, "c": h4}; !maps.Equal(got.Heads, want) {
		t.Errorf("record heads = %v, want %v: the newest record's map, gone dropped, then the cursor's heads", got.Heads, want)
	}
	dswAssertClosed(t, f, r0, "", "older sweep record R0")
	dswAssertClosed(t, f, r1, "", "older sweep record R1")
	var closed []string
	for _, c := range closes.log() {
		if c.Reason != "" || c.Err != nil {
			t.Errorf("close %+v: older records close with an empty reason, and nothing else is closed here", c)
		}
		closed = append(closed, c.ID)
	}
	slices.Sort(closed)
	if want := []string{r0, r1}; !slices.Equal(closed, want) {
		t.Errorf("closed %v, want exactly the older records %v", closed, want)
	}

	f.at(dlBase.Add(3 * time.Minute))
	before = dswSweeps(t, f)
	out, err = dswSweep(t, stdin, "--json")
	if err != nil {
		t.Fatalf("sweep --json: %v\n%s", err, out)
	}
	env, keys := dp2JSON[dp2Envelope](t, out)
	next, ok := dswNewSweep(t, f, before, out)
	if !ok {
		t.FailNow()
	}
	if !slices.Equal(keys, dswEnvelopeKeys) || env.State != "ok" || env.ID != next.ID {
		t.Errorf("sweep --json = %s (keys %v), want the verbs' envelope {state ok, id %q}", strings.TrimSpace(out), keys, next.ID)
	}
	dswAssertClosed(t, f, rec.ID, "", "the first new record after a later sweep")
	if got := dswRecord(t, next); !maps.Equal(got.Heads, map[string]string{"a": h1Moved, "b": h2, "c": h4}) {
		t.Errorf("an idle repeat changed heads: %v", got.Heads)
	}
}

func TestDecisionSweep_RefusesEditedOrForeignCursor(t *testing.T) {
	f, r := dswSetup(t)
	ha := r.branch("a", map[string]string{"docs/a.md": "# A\n"})
	r.fetch()
	upper := strings.ToUpper(ha)
	if upper == ha {
		t.Fatalf("fixture: head %s has no letters to upper-case", ha)
	}

	m1 := dswMail(f, "supervisor", "alice", dlBase.Add(10*time.Second+123456789*time.Nanosecond))
	foreign := dswMail(f, "alice", "bob", dlBase.Add(20*time.Second))
	f.at(dlBase.Add(25 * time.Second))
	notMail := f.create(issuestore.CreateParams{Title: "a task, not mail", Assignee: "supervisor", Type: issuestore.TypeTask,
		Priority: issuestore.PriorityNormal, Labels: []string{"from:alice"}})

	f.at(dlBase.Add(time.Minute))
	prev := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{MailThrough: dswStamp(dlBase)}))
	closes := dp2CloseLog(f)
	git := dp2RecordGit(t)

	good := dp2Cursor(decision.Cursor{MailThrough: dswStamp(m1.CreatedAt), MailAtCursor: []string{m1.ID},
		Heads: map[string]string{"a": ha}})
	goodJSON := dp2CursorStdin(t, good)
	edit := func(change func(m map[string]any)) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(goodJSON), &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	sub := func(m map[string]any, key string) map[string]any { return m[key].(map[string]any) }

	editedBacklog := good
	editedBacklog.Backlog.Mail = 7
	editedHead := good
	editedHead.Heads = map[string]string{"a": strings.Repeat("0", 40)}

	rows := []struct{ name, stdin string }{
		{"digest mismatch: edited backlog", dp2CursorStdin(t, editedBacklog)},
		{"digest mismatch: edited head", dp2CursorStdin(t, editedHead)},
		{"foreign mail id (alice's mailbox)", dp2CursorStdin(t, dp2Cursor(decision.Cursor{
			MailThrough: dswStamp(foreign.CreatedAt), MailAtCursor: []string{foreign.ID}}))},
		{"record that is not mail", dp2CursorStdin(t, dp2Cursor(decision.Cursor{
			MailThrough: dswStamp(notMail.CreatedAt), MailAtCursor: []string{notMail.ID}}))},
		{"mail_through is not the newest listed mail's", dp2CursorStdin(t, dp2Cursor(decision.Cursor{
			MailThrough: dswStamp(m1.CreatedAt.Add(time.Microsecond)), MailAtCursor: []string{m1.ID}}))},
		{"mail_through at nanoseconds, not truncated", dp2CursorStdin(t, dp2Cursor(decision.Cursor{
			MailThrough: m1.CreatedAt.UTC().Format(time.RFC3339Nano), MailAtCursor: []string{m1.ID}}))},
		{"thread id that is not a reply", dp2CursorStdin(t, dp2Cursor(decision.Cursor{
			MailThrough: dswStamp(m1.CreatedAt), MailAtCursor: []string{m1.ID},
			ThreadsThrough: dswStamp(m1.CreatedAt), ThreadsAtCursor: []string{m1.ID}}))},
		{"a v key (the cursor has no version field)", edit(func(m map[string]any) { m["v"] = 1 })},
		{"trailing data after the object", goodJSON + "\n{}"},
		{"unknown key", edit(func(m map[string]any) { m["extra"] = true })},
		{"source value partial", edit(func(m map[string]any) { sub(m, "sources")["mail"] = "partial" })},
		{"unknown source web", edit(func(m map[string]any) { sub(m, "sources")["web"] = "ok" })},
		{"negative backlog", edit(func(m map[string]any) { sub(m, "backlog")["mail"] = -1 })},
		{"unparseable mail_through", edit(func(m map[string]any) { m["mail_through"] = "yesterday" })},
		{"unparseable threads_through", edit(func(m map[string]any) { m["threads_through"] = "yesterday" })},
		{"unparseable prs_through", edit(func(m map[string]any) { m["prs_through"] = "soon" })},
		{"short head", edit(func(m map[string]any) { sub(m, "heads")["a"] = "0123abcd" })},
		{"upper-case 40-hex head", edit(func(m map[string]any) { sub(m, "heads")["a"] = upper })},
		{"unsafe branch name", edit(func(m map[string]any) { m["heads"] = map[string]any{"feat;x": ha} })},
		{"path id in mail_at_cursor", edit(func(m map[string]any) { m["mail_at_cursor"] = []any{"../x"} })},
		{"path id in threads_at_cursor", edit(func(m map[string]any) { m["threads_at_cursor"] = []any{"../x"} })},
		{"empty stdin", ""},
		{"not an object", "[]"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) { dswAssertRefused(t, f, closes, git, row.stdin) })
	}

	before := dswSweeps(t, f)
	out, err := dswSweep(t, goodJSON+"\n")
	if err != nil {
		t.Fatalf("control: the unedited cursor (with a trailing newline) was not accepted: %v\n%s", err, out)
	}
	rec, ok := dswNewSweep(t, f, before, out)
	if !ok {
		t.FailNow()
	}
	if out != rec.ID+"\n" {
		t.Errorf("control: sweep printed %q, want %q", out, rec.ID+"\n")
	}
	got := dswRecord(t, rec)
	dswAssertCarries(t, got, good)
	if !maps.Equal(got.Heads, good.Heads) {
		t.Errorf("control: heads = %v, want %v", got.Heads, good.Heads)
	}
	dswAssertClosed(t, f, prev, "", "control: the previous record")
}

func TestDecisionSweep_MailBetweenIntakeAndSweepListedNext(t *testing.T) {
	f, _ := dswSetup(t)
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return []openPR{}, nil })
	mailIDs := func(items []dp2MailItem) []string {
		ids := []string{}
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		return ids
	}

	m1 := dswMail(f, "supervisor", "alice", dlBase.Add(10*time.Second+123456789*time.Nanosecond))
	raw1, doc1 := dp2Intake(t, f)
	if got := mailIDs(doc1.Mail.Items); !slices.Equal(got, []string{m1.ID}) {
		t.Fatalf("round 1 listed %v, want [%s]", got, m1.ID)
	}

	m2 := dswMail(f, "supervisor", "bob", dlBase.Add(40*time.Second+987654321*time.Nanosecond))
	f.at(dlBase.Add(time.Minute))
	before := dswSweeps(t, f)
	out, err := dswSweep(t, dp2CursorRaw(t, raw1))
	if err != nil {
		t.Fatalf("sweep of round 1's cursor: %v\n%s", err, out)
	}
	if rec, ok := dswNewSweep(t, f, before, out); ok && out != rec.ID+"\n" {
		t.Errorf("sweep printed %q, want %q", out, rec.ID+"\n")
	}

	raw2, doc2 := dp2Intake(t, f)
	if got := mailIDs(doc2.Mail.Items); !slices.Equal(got, []string{m2.ID}) {
		t.Errorf("round 2 listed %v, want exactly [%s]: mail created between intake and sweep is listed next, round 1's is not", got, m2.ID)
	}

	f.at(dlBase.Add(2 * time.Minute))
	before = dswSweeps(t, f)
	out, err = dswSweep(t, dp2CursorRaw(t, raw2))
	if err != nil {
		t.Fatalf("sweep of round 2's cursor: %v\n%s", err, out)
	}
	dswNewSweep(t, f, before, out)
	_, doc3 := dp2Intake(t, f)
	if got := mailIDs(doc3.Mail.Items); len(got) != 0 {
		t.Errorf("round 3 listed %v, want nothing: every mail is listed exactly once", got)
	}
}

func TestDecisionSweep_DropsHeadNotOnRemote(t *testing.T) {
	f, r := dswSetup(t)
	ha0 := r.branch("a", map[string]string{"docs/a.md": "# A\n"})
	hb0 := r.branch("b", map[string]string{"docs/b.md": "# B\n"})
	hc0 := r.branch("c", map[string]string{"docs/c.md": "# C\n"})
	r.branch("d", map[string]string{"docs/d.md": "# D\n"})
	ha1 := r.commit("a", map[string]string{"docs/a.md": "# A\n\nmoved\n"}, "move a")
	r.push("a")
	hb := r.commit("b", map[string]string{"docs/b.md": "# B\n\nto be rewritten\n"}, "rewritten away")
	r.push("b")
	r.fetch()
	r.git(r.work, "reset", "-q", "--hard", hb0)
	hb2 := r.commit("b", map[string]string{"docs/b.md": "# B\n\nrebased\n"}, "rebased")
	r.forcePush("b")
	r.fetch()
	unknown := strings.Repeat("e", 40)

	if r.remoteHead("b") != hb2 {
		t.Fatalf("fixture: origin b = %s, want the force-pushed %s", r.remoteHead("b"), hb2)
	}
	if _, code := r.gitExit(r.root, nil, "merge-base", "--is-ancestor", hb, "origin/b"); code != 1 {
		t.Fatalf("fixture: is-ancestor %s origin/b exit %d, want 1 (known object, not on the branch)", hb, code)
	}
	if _, code := r.gitExit(r.root, nil, "merge-base", "--is-ancestor", unknown, "origin/c"); code != 128 {
		t.Fatalf("fixture: is-ancestor of an unknown object exit %d, want 128 (Gotcha 3)", code)
	}

	f.at(dlBase.Add(time.Minute))
	prev := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{MailThrough: dswStamp(dlBase),
		Heads: map[string]string{"a": ha0, "b": hb0, "c": hc0}}))
	cur := dp2Cursor(decision.Cursor{MailThrough: dswStamp(dlBase),
		Heads: map[string]string{"a": ha1, "b": hb, "c": unknown, "d": unknown}})
	git := dp2RecordGit(t)

	before := dswSweeps(t, f)
	out, err := dswSweep(t, dp2CursorStdin(t, cur))
	if err != nil {
		t.Fatalf("sweep: %v, want a head not on its remote dropped, not refused (discrepancy 8)\n%s", err, out)
	}
	rec, ok := dswNewSweep(t, f, before, out)
	if !ok {
		t.FailNow()
	}
	if out != rec.ID+"\n" {
		t.Errorf("sweep printed %q, want %q", out, rec.ID+"\n")
	}
	got := dswRecord(t, rec)
	if want := map[string]string{"a": ha1, "b": hb0, "c": hc0}; !maps.Equal(got.Heads, want) {
		t.Errorf("record heads = %v, want %v: an unverified head is never recorded, the previous one stays", got.Heads, want)
	}
	argvs := git.argvs()
	for _, want := range []string{
		"merge-base --is-ancestor --end-of-options " + ha1 + " origin/a",
		"merge-base --is-ancestor --end-of-options " + hb + " origin/b",
	} {
		if !slices.Contains(argvs, want) {
			t.Errorf("decisionGit calls %v lack %q", argvs, want)
		}
	}
	dswAssertClosed(t, f, prev, "", "the previous record")
}

func TestDecisionSweep_ArchivesRootThenEvents(t *testing.T) {
	f, _ := dswSetup(t)
	day := 24 * time.Hour
	at15 := dlNow.Add(-15*day - time.Hour)
	at30 := dlNow.Add(-30 * day)
	sha := strings.Repeat("0123456789", 4)

	type row struct {
		name     string
		id       string
		status   string
		archived bool
	}
	var rows []row
	add := func(name, status string, archived bool, at time.Time, finish func(id string)) {
		id := dswScan(f, name, at)
		if finish != nil {
			finish(id)
		}
		rows = append(rows, row{name: name, id: id, status: status, archived: archived})
	}
	mailed := func(target, rule, closeReason string, closeIt bool) func(string) {
		return func(id string) {
			f.answer(id, "a")
			m := f.mailTo(target)
			dswDeliver(f, id, decision.MethodMail, target, decision.DeliveryDelivered, m, rule)
			if closeIt {
				f.close(m, closeReason)
			}
		}
	}
	written := func(id string) {
		f.answer(id, "a")
		dswDeliver(f, id, decision.MethodDoc, "", decision.DeliveryWritten, sha, "3")
	}

	add("written 15 days ago", "written", true, at15, written)
	add("posted 15 days ago", "posted", true, at15.Add(time.Minute), func(id string) {
		f.answer(id, "a")
		dswDeliver(f, id, decision.MethodReview, "", decision.DeliveryPosted, "https://github.com/acme/widgets/pull/808#discussion_r1", "4")
	})
	add("acknowledged 15 days ago", "acknowledged", true, at15.Add(2*time.Minute), mailed("carol", "2", "", true))
	add("delivered under rule 2, 15 days ago", "delivered", true, at15.Add(3*time.Minute), mailed("carol", "2", "", false))
	add("withdrawn 15 days ago", "withdrawn", true, at15.Add(4*time.Minute), func(id string) {
		f.ev(id, decision.WithdrawnEvent{Actor: "operator", Via: decisionViaCLI, Reason: "no longer needed"})
	})
	settled := func(id string) {
		f.ev(id, decision.SettledEvent{Actor: "supervisor", Via: decisionViaChat, Ref: "https://github.com/acme/widgets/pull/808#discussion_r2",
			Asked: 1, Basis: "first-eligible-reply", CommentAt: "2026-11-15T10:00:00Z", PRState: "merged"})
	}
	add("settled 15 days ago", "settled", true, at15.Add(5*time.Minute), settled)
	add("written exactly 14 days ago (archive needs strictly older)", "written", false, dlNow.Add(-14*day-time.Minute), func(id string) {
		f.answer(id, "a")
		f.at(dlNow.Add(-14 * day))
		dswDeliver(f, id, decision.MethodDoc, "", decision.DeliveryWritten, sha, "3")
	})
	add("written 13 days ago", "written", false, dlNow.Add(-13*day), written)
	add("settled 13 days ago", "settled", false, dlNow.Add(-13*day), settled)
	add("answered, undelivered, 30 days ago", "answered", false, at30, func(id string) { f.answer(id, "a") })
	add("mail reset-closed (failed), 30 days ago", "failed", false, at30.Add(time.Minute),
		mailed("carol", "2", config.CloseReasonResetSling, true))
	add("open, 30 days ago", "open", false, at30.Add(2*time.Minute), nil)
	add("rule 2b mail delivered, 30 days ago (still owed a commit)", "delivered", false, at30.Add(3*time.Minute), mailed("bob", "2b", "", false))
	add("rule 2b mail acknowledged, 30 days ago (still owed a commit)", "acknowledged", false, at30.Add(4*time.Minute), mailed("bob", "2b", "", true))

	pre, _ := f.list()
	for _, r := range rows {
		if it := pre.mustFind(t, r.id); it.Status != r.status {
			t.Errorf("fixture %q: list derives %q, want %q", r.name, it.Status, r.status)
		}
	}
	events := map[string][]string{}
	for _, r := range rows {
		events[r.id] = dswChildren(t, f, r.id)
	}

	f.at(dlNow.Add(-time.Hour))
	prev := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{}))
	closes := dp2CloseLog(f)
	f.at(dlNow.Add(-30 * time.Minute))
	before := dswSweeps(t, f)
	out, err := dswSweep(t, dp2CursorStdin(t, dp2Cursor(decision.Cursor{})))
	if err != nil {
		t.Fatalf("sweep: %v\n%s", err, out)
	}
	dswNewSweep(t, f, before, out)

	log := closes.log()
	pos := map[string]int{}
	for i, c := range log {
		if c.Err != nil {
			t.Errorf("close %+v failed", c)
		}
		if _, seen := pos[c.ID]; seen {
			t.Errorf("%s closed twice: %+v", c.ID, log)
		}
		pos[c.ID] = i
	}
	allowed := map[string]bool{prev: true}
	for _, r := range rows {
		if !r.archived {
			continue
		}
		allowed[r.id] = true
		rootAt, ok := pos[r.id]
		if !ok {
			t.Errorf("%s: root %s was not archived; closes %+v", r.name, r.id, log)
			continue
		}
		if log[rootAt].Reason != dswArchived {
			t.Errorf("%s: root closed with %q, want %q", r.name, log[rootAt].Reason, dswArchived)
		}
		for _, ev := range events[r.id] {
			allowed[ev] = true
			at, ok := pos[ev]
			switch {
			case !ok:
				t.Errorf("%s: event %s was not closed", r.name, ev)
			case at < rootAt:
				t.Errorf("%s: event %s closed before its root (M4: the root first)", r.name, ev)
			case log[at].Reason != dswArchived:
				t.Errorf("%s: event %s closed with %q, want %q", r.name, ev, log[at].Reason, dswArchived)
			}
		}
	}
	for _, c := range log {
		if !allowed[c.ID] {
			t.Errorf("closed %s (%q), which is neither the older sweep record nor an archived decision's", c.ID, c.Reason)
		}
	}
	if at, ok := pos[prev]; !ok || log[at].Reason != "" {
		t.Errorf("the older sweep record %s was not closed with an empty reason: %+v", prev, log)
	}

	post, _ := f.list()
	if len(post.Integrity) != 0 {
		t.Errorf("list integrity after the archive = %+v, want []", post.Integrity)
	}
	for _, r := range rows {
		_, where, _ := post.find(r.id)
		if r.archived && where != "" {
			t.Errorf("%s: archived root still listed in %s", r.name, where)
		}
		if !r.archived {
			if where == "" {
				t.Errorf("%s: kept root no longer listed", r.name)
			}
			dswAssertOpen(t, f, r.id, r.name+": root")
			for _, ev := range events[r.id] {
				if _, ok := pos[ev]; ok {
					t.Errorf("%s: event %s of a kept root was closed", r.name, ev)
				}
			}
		}
	}
}

func TestDecisionSweep_ConcurrentSweepsKeepOneOpen(t *testing.T) {
	for _, tc := range []struct {
		name string
		tie  bool
	}{
		{"concurrent record has a later CreatedAt", false},
		{"concurrent record ties on CreatedAt with a larger id", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := dswSetup(t)
			r0 := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{}))
			closes := dp2CloseLog(f)

			var sweepA, sweepB string
			var createdA time.Time
			closes.onCreate = func(created issuestore.Issue) {
				if sweepB != "" || !slices.Contains(created.Labels, decision.LabelSweep) {
					return
				}
				sweepA, createdA = created.ID, created.CreatedAt
				if tc.tie {
					f.clock.cur = created.CreatedAt
				}
				params, err := decision.SweepParams(decision.SweepRecord{Sources: dswAllOK()})
				if err != nil {
					t.Errorf("concurrent record params: %v", err)
					return
				}
				iss, err := f.store.Create(context.Background(), params)
				if err != nil {
					t.Errorf("injecting the concurrent record: %v", err)
					return
				}
				sweepB = iss.ID
			}
			closes.failClose = func(id, _ string) error {
				recs, err := f.store.List(context.Background(), issuestore.Filter{
					Assignee: decision.Assignee, Labels: []string{decision.LabelSweep}})
				if err != nil {
					t.Errorf("listing open sweep records: %v", err)
					return nil
				}
				var others, open []string
				for _, r := range recs {
					open = append(open, r.ID)
					if r.ID != id {
						others = append(others, r.ID)
					}
				}
				if slices.Contains(open, id) && len(others) == 0 {
					t.Errorf("closing %s would leave no sweep record open (discrepancy 12)", id)
				}
				return nil
			}
			stdin := dp2CursorStdin(t, dp2Cursor(decision.Cursor{}))

			f.at(dlBase.Add(time.Minute))
			out, err := dswSweep(t, stdin)
			if err != nil {
				t.Fatalf("sweep A: %v\n%s", err, out)
			}
			if sweepB == "" {
				t.Fatalf("sweep A created no sweep record, so no concurrent record was injected; output:\n%s", out)
			}
			b := dswGet(t, f, sweepB)
			if tc.tie && (!b.CreatedAt.Equal(createdA) || len(sweepB) != len(sweepA) || sweepB <= sweepA) {
				t.Fatalf("fixture: tie case needs equal CreatedAt and a larger id of equal length: A %s@%v B %s@%v",
					sweepA, createdA, sweepB, b.CreatedAt)
			}
			if !tc.tie && !b.CreatedAt.After(createdA) {
				t.Fatalf("fixture: B %v is not later than A %v", b.CreatedAt, createdA)
			}
			if out != sweepA+"\n" {
				t.Errorf("sweep A printed %q, want %q", out, sweepA+"\n")
			}
			dswAssertClosed(t, f, r0, "", "R0, created before A")
			dswAssertOpen(t, f, sweepA, "A's own record")
			dswAssertOpen(t, f, sweepB, "R_B, created after A by (CreatedAt, ID)")

			f.at(dlBase.Add(2 * time.Minute))
			before := dswSweeps(t, f)
			out, err = dswSweep(t, stdin)
			if err != nil {
				t.Fatalf("sweep C: %v\n%s", err, out)
			}
			c, ok := dswNewSweep(t, f, before, out)
			if !ok {
				t.FailNow()
			}
			if open := dswOpenIDs(dswSweeps(t, f)); !slices.Equal(open, []string{c.ID}) {
				t.Errorf("open sweep records after C = %v, want only the newest [%s]", open, c.ID)
			}
			dswAssertClosed(t, f, sweepA, "", "A, created before C")
			dswAssertClosed(t, f, sweepB, "", "R_B, created before C")
		})
	}
}

func TestDecisionSweep_ArchiveResumesAfterCloseError(t *testing.T) {
	f, _ := dswSetup(t)
	x := dswScan(f, "archive me", dlNow.Add(-20*24*time.Hour))
	f.answer(x, "a")
	dswDeliver(f, x, decision.MethodDoc, "", decision.DeliveryWritten, strings.Repeat("0123456789", 4), "3")
	events := dswChildren(t, f, x)
	if len(events) != 3 {
		t.Fatalf("fixture: %d events under %s, want raised, answered, delivery", len(events), x)
	}

	f.at(dlNow.Add(-time.Hour))
	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{}))
	closes := dp2CloseLog(f)
	injected := errors.New("dsw: injected close failure")
	failNext, fired := false, 0
	closes.failClose = func(id, reason string) error {
		if failNext && reason == dswArchived && slices.Contains(events, id) {
			failNext = false
			fired++
			return injected
		}
		return nil
	}
	stdin := dp2CursorStdin(t, dp2Cursor(decision.Cursor{}))
	openEvents := func() int {
		n := 0
		for _, ev := range events {
			if !dswGet(t, f, ev).Status.IsTerminal() {
				n++
			}
		}
		return n
	}
	assertListed := func(when string) {
		t.Helper()
		l, _ := f.list()
		if len(l.Integrity) != 0 {
			t.Errorf("%s: list integrity = %+v, want []: open events under a root closed %s are an archive in progress", when, l.Integrity, dswArchived)
		}
		if _, where, _ := l.find(x); where != "" {
			t.Errorf("%s: archived decision %s still listed in %s", when, x, where)
		}
	}

	failNext = true
	f.at(dlNow.Add(-50 * time.Minute))
	before := dswSweeps(t, f)
	out, err := dswSweep(t, stdin)
	s1, ok := dswNewSweep(t, f, before, out)
	switch {
	case err == nil:
		t.Errorf("sweep 1: exit 0, want an error once a Close fails after the record is created; output:\n%s", out)
	case ok && !strings.Contains(err.Error(), "recorded sweep record "+s1.ID):
		t.Errorf("sweep 1: error %q does not name the recorded sweep record %s", err, s1.ID)
	case !strings.Contains(err.Error(), injected.Error()):
		t.Errorf("sweep 1: error %q does not carry the Close error", err)
	}
	if fired != 1 {
		t.Errorf("sweep 1: the injected event-close failure fired %d times, want 1", fired)
	}
	dswAssertClosed(t, f, x, dswArchived, "sweep 1: the root, closed first")
	if n := openEvents(); n == 0 {
		t.Errorf("sweep 1: no event left open; the injected failure did not leave an archive in progress")
	}
	assertListed("after sweep 1")

	failNext = true
	f.at(dlNow.Add(-40 * time.Minute))
	before = dswSweeps(t, f)
	out, err = dswSweep(t, stdin, "--json")
	if err != nil {
		t.Errorf("sweep 2 --json: err %v, want exit 0 with an error envelope", err)
	} else if s2, ok := dswNewSweep(t, f, before, out); ok {
		env, _ := dp2JSON[dp2Envelope](t, out)
		if env.State != "error" || !strings.Contains(env.Reason, "recorded sweep record "+s2.ID) {
			t.Errorf("sweep 2 --json = %s, want state error naming recorded sweep record %s", strings.TrimSpace(out), s2.ID)
		}
	}
	if fired != 2 {
		t.Errorf("sweep 2: the injected failure fired %d times in all, want 2: sweep 2 finishes the archive in progress first", fired)
	}
	assertListed("after sweep 2")

	f.at(dlNow.Add(-30 * time.Minute))
	before = dswSweeps(t, f)
	out, err = dswSweep(t, stdin)
	if err != nil {
		t.Fatalf("sweep 3 (no failure): %v\n%s", err, out)
	}
	if s3, ok := dswNewSweep(t, f, before, out); ok && out != s3.ID+"\n" {
		t.Errorf("sweep 3 printed %q, want %q", out, s3.ID+"\n")
	}
	for _, ev := range events {
		dswAssertClosed(t, f, ev, dswArchived, "after sweep 3: event")
	}
	rootCloses := 0
	for _, c := range closes.log() {
		if c.ID == x {
			rootCloses++
		}
	}
	if rootCloses != 1 {
		t.Errorf("the root was closed %d times, want once: later sweeps close only its open events", rootCloses)
	}
	assertListed("after sweep 3")
}

func TestDecisionSweep_RefusesRegressingCursor(t *testing.T) {
	f, _ := dswSetup(t)
	th := dswThreadRoot(f, dlBase)
	m1 := dswMail(f, "supervisor", "alice", dlBase.Add(10*time.Second+111111111*time.Nanosecond))
	r1 := th.reply(f, dlBase.Add(20*time.Second+222222222*time.Nanosecond))
	m2 := dswMail(f, "supervisor", "bob", dlBase.Add(30*time.Second+333333333*time.Nanosecond))
	r2 := th.reply(f, dlBase.Add(40*time.Second+444444444*time.Nanosecond))

	f.at(dlBase.Add(time.Minute))
	prev := dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{
		MailThrough: dswStamp(m2.CreatedAt), MailAtCursor: []string{m2.ID},
		ThreadsThrough: dswStamp(r2.CreatedAt), ThreadsAtCursor: []string{r2.ID},
	}))
	closes := dp2CloseLog(f)
	git := dp2RecordGit(t)

	for _, row := range []struct {
		name string
		cur  decision.Cursor
	}{
		{"mail_through earlier than the previous record's", decision.Cursor{
			MailThrough: dswStamp(m1.CreatedAt), MailAtCursor: []string{m1.ID},
			ThreadsThrough: dswStamp(r2.CreatedAt), ThreadsAtCursor: []string{r2.ID}}},
		{"threads_through earlier than the previous record's", decision.Cursor{
			MailThrough: dswStamp(m2.CreatedAt), MailAtCursor: []string{m2.ID},
			ThreadsThrough: dswStamp(r1.CreatedAt), ThreadsAtCursor: []string{r1.ID}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dswAssertRefused(t, f, closes, git, dp2CursorStdin(t, dp2Cursor(row.cur)))
		})
	}

	idle := dp2Cursor(decision.Cursor{
		MailThrough: dswStamp(m2.CreatedAt), MailAtCursor: []string{m2.ID},
		ThreadsThrough: dswStamp(r2.CreatedAt), ThreadsAtCursor: []string{r2.ID},
	})
	before := dswSweeps(t, f)
	out, err := dswSweep(t, dp2CursorStdin(t, idle))
	if err != nil {
		t.Fatalf("control: an idle cursor (values equal to the previous record's) was refused: %v\n%s", err, out)
	}
	rec, ok := dswNewSweep(t, f, before, out)
	if !ok {
		t.FailNow()
	}
	if out != rec.ID+"\n" {
		t.Errorf("control: sweep printed %q, want %q", out, rec.ID+"\n")
	}
	dswAssertCarries(t, dswRecord(t, rec), idle)
	dswAssertClosed(t, f, prev, "", "control: the previous record")
}
