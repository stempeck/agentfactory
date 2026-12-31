package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// dimLayout is spelled out here rather than read from the production constant, so a drifted
// constant fails these tests instead of moving with them.
const dimLayout = "2006-01-02T15:04:05.000000Z"

var dimBase = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func dimStamp(ts time.Time) string { return ts.UTC().Format(dimLayout) }

func dimAt(sec float64) time.Time { return dimBase.Add(time.Duration(sec * float64(time.Second))) }

type dimSent struct{ from, to, subject string }

type dimFix struct {
	*dlFix
	rec   *dlRecStore
	sent  map[string]dimSent
	seeds int
}

// dimSetup holds branches, prs and stale neutral (fetch fails, no PRs, every PR open), so no
// mail assertion depends on those sources.
func dimSetup(t *testing.T) *dimFix {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	dp2FakeGit(t, func(dir string, args []string) (string, int, error) {
		return "fatal: the mail fixture has no repository\n", 128, errors.New("exit status 128")
	})
	dp2StubDefaultBranch(t, "main")
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return nil, nil })
	stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
	return &dimFix{dlFix: f, rec: f.recorder(), sent: map[string]dimSent{}}
}

// mail files a record shaped as the mail router files it (translate.go buildLabels). A msg-type
// label is added unless extra brings its own.
func (d *dimFix) mail(at time.Time, from, to, subject string, extra ...string) string {
	d.t.Helper()
	labels := []string{"mail:true", "from:" + from, "to:" + to}
	if !slices.ContainsFunc(extra, func(l string) bool { return strings.HasPrefix(l, "msg-type:") }) {
		labels = append(labels, "msg-type:notification")
	}
	d.at(at)
	id := d.create(issuestore.CreateParams{Title: subject, Description: "body of " + subject, Assignee: to,
		Type: issuestore.TypeTask, Priority: issuestore.PriorityNormal, Labels: append(labels, extra...), Actor: from}).ID
	d.sent[id] = dimSent{from: from, to: to, subject: subject}
	return id
}

// seed stores c as the newest open sweep record. Its own stamp is placed an hour apart from every
// earlier seed and away from the mail, so "newest" never depends on where the mail clock stands.
func (d *dimFix) seed(c dp2IntakeCursor) string {
	d.t.Helper()
	saved := d.clock.cur
	d.seeds++
	d.at(dlNow.Add(time.Duration(d.seeds) * time.Hour))
	id := dp2SeedCursor(d.t, d.dlFix, c.decision())
	d.at(saved)
	return id
}

func (d *dimFix) seedThrough(through string, atCursor ...string) string {
	d.t.Helper()
	return d.seed(dp2IntakeCursor{MailThrough: through, MailAtCursor: atCursor})
}

// cite raises a mail-kind root that tracks mailID the way track does (src:mail:<id> + source.mail_id).
func (d *dimFix) cite(mailID, raiser, title string) string {
	d.t.Helper()
	saved := d.clock.cur
	d.at(dimBase.Add(-2 * time.Hour))
	spec := dlSpec(decision.KindMail, title, raiser, decision.Run{}, false)
	spec.SourceKey = decision.MailSourceKey(mailID)
	spec.Description.Source.MailID = mailID
	id := d.raise(spec)
	d.at(saved)
	return id
}

func (d *dimFix) round() ([]byte, dp2IntakeDoc) {
	d.t.Helper()
	raw, doc := dp2Intake(d.t, d.dlFix)
	if doc.Mail.State != decision.SourceStateOK || doc.Mail.Error != "" {
		d.t.Fatalf("mail source = state %q error %q, want ok with no error\n%s", doc.Mail.State, doc.Mail.Error, raw)
	}
	return raw, doc
}

func (d *dimFix) checkItems(items []dp2MailItem) {
	d.t.Helper()
	for _, it := range items {
		want, ok := d.sent[it.ID]
		if !ok {
			d.t.Errorf("listed %s, which the test never filed as mail", it.ID)
			continue
		}
		if got := (dimSent{from: it.From, to: it.To, subject: it.Subject}); got != want {
			d.t.Errorf("item %s = from %q to %q subject %q, want %+v", it.ID, it.From, it.To, it.Subject, want)
		}
	}
}

func dimIDs(items []dp2MailItem) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func dimReplyIDs(items []dp2ReplyItem) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func dimSameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func dimHasThreadLabel(f issuestore.Filter) bool {
	return slices.ContainsFunc(f.Labels, func(l string) bool { return strings.HasPrefix(l, "thread:") })
}

// mailboxReads are the escalation-mailbox reads among the recorded Lists from index from on: mail
// reads that carry no thread label (the thread-reply reads carry one).
func (d *dimFix) mailboxReads(from int) []issuestore.Filter {
	var out []issuestore.Filter
	for _, f := range d.rec.lists[from:] {
		if slices.Contains(f.Labels, "mail:true") && !dimHasThreadLabel(f) {
			out = append(out, f)
		}
	}
	return out
}

func (d *dimFix) threadReads(from int) []issuestore.Filter {
	var out []issuestore.Filter
	for _, f := range d.rec.lists[from:] {
		if dimHasThreadLabel(f) {
			out = append(out, f)
		}
	}
	return out
}

// checkBoundedReads pins File 3's mail step 2: one read per escalation target, bare assignee,
// mail:true, history (closed included), never IncludeAllAgents, and the bound as given.
func (d *dimFix) checkBoundedReads(from int, bound string) {
	d.t.Helper()
	reads := d.mailboxReads(from)
	var who []string
	for _, f := range reads {
		who = append(who, f.Assignee)
		if !f.IncludeClosed {
			d.t.Errorf("mailbox read %+v: IncludeClosed is false; intake reads history, not the unread set", f)
		}
		if f.IncludeAllAgents {
			d.t.Errorf("mailbox read %+v sets IncludeAllAgents", f)
		}
		if f.CreatedAfter != bound {
			d.t.Errorf("mailbox read of %q: CreatedAfter = %q, want %q", f.Assignee, f.CreatedAfter, bound)
		}
	}
	if !dimSameSet(who, []string{"supervisor", "manager"}) {
		d.t.Errorf("mailbox reads by assignee = %q, want exactly one each for supervisor and manager (bare names)", who)
	}
}

func dimRawObject(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, raw)
	}
	return m
}

// dimMailKeys returns the mail object's keys and each item's and reply's keys, from the raw wire.
func dimMailKeys(t *testing.T, raw []byte) (mail []string, items, replies [][]string) {
	t.Helper()
	m := dimRawObject(t, dimRawObject(t, raw)["mail"])
	mail = dlKeys(m)
	for _, part := range []struct {
		key string
		dst *[][]string
	}{{"items", &items}, {"replies", &replies}} {
		var arr []map[string]json.RawMessage
		if err := json.Unmarshal(m[part.key], &arr); err != nil {
			t.Fatalf("mail.%s is not an array of objects: %v\n%s", part.key, err, raw)
		}
		for _, o := range arr {
			*part.dst = append(*part.dst, dlKeys(o))
		}
	}
	return mail, items, replies
}

func TestDecisionIntake_MailCursorBothMailboxes(t *testing.T) {
	d := dimSetup(t)
	// Filed in id order, stamped out of it, past mem-10, so string-id order, memstore order and time
	// order all differ.
	m1 := d.mail(dimAt(5), "alice", "supervisor", "s1")
	m2 := d.mail(dimAt(3), "bob", "manager", "s2")
	before := d.mail(dimAt(-20), "alice", "supervisor", "before the floored bound")
	underBound := d.mail(dimAt(-9.5), "bob", "supervisor", "after the floored bound, before the exact one")
	m5 := d.mail(dimAt(1), "alice", "manager", "s5 read and closed")
	d.close(m5, "")
	toAlice := d.mail(dimAt(2), "bob", "alice", "not an escalation mailbox")
	held := d.mail(dimAt(-2), "alice", "supervisor", "held by the previous cursor")
	m8 := d.mail(dimAt(12), "bob", "supervisor", "s8")
	m9 := d.mail(dimAt(4), "alice", "manager", "s9")
	m10 := d.mail(dimAt(0.9), "bob", "supervisor", "s10")
	m11 := d.mail(dimAt(20), "alice", "manager", "s11")
	d.seedThrough(dimStamp(dimAt(0.7)), held)

	from := len(d.rec.lists)
	raw, doc := d.round()

	want := []string{m10, m5, m2, m9, m1, m8, m11}
	if got := dimIDs(doc.Mail.Items); !slices.Equal(got, want) {
		t.Errorf("mail.items = %v, want %v (both mailboxes, closed mail included, sorted by (CreatedAt, ID); "+
			"%s before the bound, %s before the exact bound, %s outside the escalation mailboxes, %s held by the previous cursor)",
			got, want, before, underBound, toAlice, held)
	}
	d.checkItems(doc.Mail.Items)
	d.checkBoundedReads(from, "2026-12-01T09:59:50.000000Z")

	mailKeys, itemKeys, _ := dimMailKeys(t, raw)
	if !slices.Equal(mailKeys, []string{"items", "replies", "state"}) {
		t.Errorf("mail keys = %v, want exactly [items replies state] (error only on error, backlog only in the cursor)", mailKeys)
	}
	for i, k := range itemKeys {
		if !slices.Equal(k, []string{"from", "id", "subject", "to"}) {
			t.Errorf("mail.items[%d] keys = %v, want exactly [from id subject to] (no body)", i, k)
		}
	}
	if doc.Cursor.MailThrough != "2026-12-01T10:00:20.000000Z" {
		t.Errorf("cursor.mail_through = %q, want the newest listed instant 2026-12-01T10:00:20.000000Z", doc.Cursor.MailThrough)
	}
	if !dimSameSet(doc.Cursor.MailAtCursor, []string{m8, m11}) {
		t.Errorf("cursor.mail_at_cursor = %v, want {%s %s}: the READ ids in [mail_through-10s, mail_through]", doc.Cursor.MailAtCursor, m8, m11)
	}
	if doc.Cursor.Backlog.Mail != 0 {
		t.Errorf("cursor.backlog.mail = %d, want 0", doc.Cursor.Backlog.Mail)
	}
}

func TestDecisionIntake_LeavesOutTrackedWakeAndSelfMail(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T10:00:00.000000Z")

	wake := d.mail(dimAt(1), "bob", "supervisor", "wake", "msg-type:decision-wake")
	tracked := d.mail(dimAt(2), "alice", "supervisor", "tracked raise", "thread:thread-tracked")
	d.cite(tracked, "alice", "Tracked open")
	trackedAnswered := d.mail(dimAt(3), "alice", "supervisor", "tracked, answered", "thread:thread-answered")
	answeredRoot := d.cite(trackedAnswered, "alice", "Tracked answered")
	d.answer(answeredRoot, "a")
	self := d.mail(dimAt(4), "supervisor", "supervisor", "handoff self-mail")
	answerMail := d.mail(dimAt(5), "supervisor", "manager", "DECISION answered")
	d.at(dimAt(6))
	notMail := d.create(issuestore.CreateParams{Title: "a task, not mail", Assignee: "supervisor", Type: issuestore.TypeTask,
		Priority: issuestore.PriorityNormal, Labels: []string{"from:alice"}}).ID
	// "Open root" is the root's store status. A closed (archived) root no longer owns its mail.
	closedCite := d.mail(dimAt(6.5), "bob", "manager", "cited by a closed root", "thread:thread-closed")
	closedRoot := d.cite(closedCite, "bob", "Tracked closed")
	d.close(closedRoot, "decision-archived")
	listed := d.mail(dimAt(7), "alice", "supervisor", "ordinary")
	laterWake := d.mail(dimAt(9), "bob", "manager", "later wake", "msg-type:decision-wake")
	laterAnswer := d.mail(dimAt(9.5), "supervisor", "manager", "later answer mail")

	_, doc := d.round()
	if got, want := dimIDs(doc.Mail.Items), []string{closedCite, listed}; !slices.Equal(got, want) {
		t.Errorf("mail.items = %v, want %v; left out: wake %s, tracked by an open root %s, tracked by an answered (open) root %s, "+
			"supervisor self-mail %s, supervisor-to-manager answer mail %s, record without mail:true %s, later wake %s, later answer %s",
			got, want, wake, tracked, trackedAnswered, self, answerMail, notMail, laterWake, laterAnswer)
	}
	d.checkItems(doc.Mail.Items)
	if doc.Cursor.MailThrough != "2026-12-01T10:00:07.000000Z" {
		t.Errorf("cursor.mail_through = %q, want the newest LISTED instant 2026-12-01T10:00:07.000000Z (left-out mail does not advance it)",
			doc.Cursor.MailThrough)
	}
	wantHeld := []string{wake, tracked, trackedAnswered, self, answerMail, closedCite, listed}
	if !dimSameSet(doc.Cursor.MailAtCursor, wantHeld) {
		t.Errorf("cursor.mail_at_cursor = %v, want %v: every READ id in the window, the left-out ones included, "+
			"never %s (not mail) nor the later %s %s", doc.Cursor.MailAtCursor, wantHeld, notMail, laterWake, laterAnswer)
	}
}

func TestDecisionIntake_BoundFormattedWithMicroseconds(t *testing.T) {
	if decision.CursorTimeLayout != gateFlagsBoundLayout {
		t.Errorf("decision.CursorTimeLayout = %q, want gateFlagsBoundLayout %q", decision.CursorTimeLayout, gateFlagsBoundLayout)
	}
	if decision.CursorTimeLayout != dimLayout {
		t.Errorf("decision.CursorTimeLayout = %q, want %q", decision.CursorTimeLayout, dimLayout)
	}
	rows := []struct {
		name        string
		prevThrough string
		mailAt      time.Time
		bound       string
		through     string
	}{
		{"microseconds, truncated not rounded", "2026-12-01T10:00:05.123456Z",
			dimBase.Add(7*time.Second + 123456789*time.Nanosecond), "2026-12-01T09:59:55.000000Z", "2026-12-01T10:00:07.123456Z"},
		{"whole second keeps six zeros", "2026-12-01T10:00:05.000000Z",
			dimBase.Add(7 * time.Second), "2026-12-01T09:59:55.000000Z", "2026-12-01T10:00:07.000000Z"},
		{"trailing zeros kept", "2026-12-01T10:00:05.100000Z",
			dimBase.Add(7*time.Second + 100*time.Millisecond), "2026-12-01T09:59:55.000000Z", "2026-12-01T10:00:07.100000Z"},
		{"floor crosses the minute", "2026-12-01T10:00:09.999999Z",
			dimBase.Add(11*time.Second + 999999999*time.Nanosecond), "2026-12-01T09:59:59.000000Z", "2026-12-01T10:00:11.999999Z"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			d := dimSetup(t)
			d.seedThrough(row.prevThrough)
			id := d.mail(row.mailAt, "alice", "supervisor", "nanosecond stamp")
			from := len(d.rec.lists)
			_, doc := d.round()
			d.checkBoundedReads(from, row.bound)
			if got := dimIDs(doc.Mail.Items); !slices.Equal(got, []string{id}) {
				t.Errorf("mail.items = %v, want [%s]", got, id)
			}
			if doc.Cursor.MailThrough != row.through {
				t.Errorf("cursor.mail_through = %q, want %q (layout %s, truncated to the microsecond)", doc.Cursor.MailThrough, row.through, dimLayout)
			}
			if !dimSameSet(doc.Cursor.MailAtCursor, []string{id}) {
				t.Errorf("cursor.mail_at_cursor = %v, want [%s]", doc.Cursor.MailAtCursor, id)
			}
		})
	}
}

func TestDecisionIntake_GraceWindowListsLateCommitOnce(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T10:00:00.000000Z")
	m1 := d.mail(dimAt(12), "alice", "supervisor", "M1")
	listed := map[string]int{}

	_, r1 := d.round()
	if got := dimIDs(r1.Mail.Items); !slices.Equal(got, []string{m1}) {
		t.Fatalf("round 1 mail.items = %v, want [%s]", got, m1)
	}
	for _, id := range dimIDs(r1.Mail.Items) {
		listed[id]++
	}
	if r1.Cursor.MailThrough != "2026-12-01T10:00:12.000000Z" || !dimSameSet(r1.Cursor.MailAtCursor, []string{m1}) {
		t.Errorf("round 1 cursor = through %q at %v, want 2026-12-01T10:00:12.000000Z [%s]", r1.Cursor.MailThrough, r1.Cursor.MailAtCursor, m1)
	}
	d.seed(r1.Cursor)

	// Stamped before M1, committed after round 1 read past it (Gotcha 9).
	m0 := d.mail(dimAt(8), "bob", "manager", "M0 committed late")
	_, r2 := d.round()
	if got := dimIDs(r2.Mail.Items); !slices.Equal(got, []string{m0}) {
		t.Errorf("round 2 mail.items = %v, want [%s] (the late commit once, %s held by the cursor)", got, m0, m1)
	}
	for _, id := range dimIDs(r2.Mail.Items) {
		listed[id]++
	}
	if r2.Cursor.MailThrough != "2026-12-01T10:00:12.000000Z" {
		t.Errorf("round 2 cursor.mail_through = %q, want 2026-12-01T10:00:12.000000Z (never moves back)", r2.Cursor.MailThrough)
	}
	if !dimSameSet(r2.Cursor.MailAtCursor, []string{m1, m0}) {
		t.Errorf("round 2 cursor.mail_at_cursor = %v, want {%s %s}", r2.Cursor.MailAtCursor, m1, m0)
	}
	d.seed(r2.Cursor)

	_, r3 := d.round()
	if got := dimIDs(r3.Mail.Items); len(got) != 0 {
		t.Errorf("round 3 mail.items = %v, want none", got)
	}
	for _, id := range dimIDs(r3.Mail.Items) {
		listed[id]++
	}
	if want := map[string]int{m1: 1, m0: 1}; !reflect.DeepEqual(listed, want) {
		t.Errorf("times listed over three rounds = %v, want each exactly once %v", listed, want)
	}
}

func TestDecisionIntake_FiftyMailSliceInGoOrder(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T09:59:00.000000Z")
	type sent struct {
		id string
		at time.Time
	}
	var all []sent
	var pair []string
	// Mail k is stamped base+(60-k)s, decreasing as ids grow; k=7 and k=8 (mem-9 and mem-10) share
	// the earliest stamp, so their tie is broken by "mem-10" < "mem-9".
	for k := 0; k < 60; k++ {
		at := dimAt(float64(60 - k))
		if k == 7 || k == 8 {
			at = dimBase
		}
		to := []string{"supervisor", "manager"}[k%2]
		id := d.mail(at, "alice", to, fmt.Sprintf("mail %d", k))
		all = append(all, sent{id, at})
		if k == 7 || k == 8 {
			pair = append(pair, id)
		}
	}
	if !slices.Equal(pair, []string{"mem-9", "mem-10"}) {
		t.Fatalf("fixture drift: the equal-stamp pair is %v, want [mem-9 mem-10]", pair)
	}
	slices.SortFunc(all, func(a, b sent) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	var want, backlog []string
	for i, s := range all {
		if i < 50 {
			want = append(want, s.id)
		} else {
			backlog = append(backlog, s.id)
		}
	}

	_, doc := d.round()
	got := dimIDs(doc.Mail.Items)
	if !slices.Equal(got, want) {
		t.Errorf("mail.items = %v, want the first 50 by (CreatedAt, ID) %v", got, want)
	}
	if len(got) >= 2 && (got[0] != "mem-10" || got[1] != "mem-9") {
		t.Errorf("equal-stamp pair listed as %v, want [mem-10 mem-9] (ID compared as a string)", got[:2])
	}
	if doc.Cursor.Backlog.Mail != 10 {
		t.Errorf("cursor.backlog.mail = %d, want 10", doc.Cursor.Backlog.Mail)
	}
	if wantThrough := dimStamp(all[49].at); doc.Cursor.MailThrough != wantThrough {
		t.Errorf("cursor.mail_through = %q, want the 50th item's instant %q", doc.Cursor.MailThrough, wantThrough)
	}
	for _, id := range backlog {
		if slices.Contains(doc.Cursor.MailAtCursor, id) {
			t.Errorf("cursor.mail_at_cursor holds backlog mail %s", id)
		}
	}
}

func TestDecisionIntake_FloorWithoutSweepRecord(t *testing.T) {
	floorCase := func(t *testing.T, previous bool) {
		d := dimSetup(t)
		if previous {
			d.seed(dp2IntakeCursor{MailThrough: "", Heads: map[string]string{"feat/x": strings.Repeat("a", 40)}})
		}
		d.mail(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), "bob", "alice", "open, but not an escalation mailbox")
		closedEarly := d.mail(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), "alice", "supervisor", "closed before the floor")
		d.close(closedEarly, "")
		oldestOpen := d.mail(time.Date(2026, 12, 1, 9, 0, 5, 600_000_000, time.UTC), "bob", "manager", "oldest open")
		closedLater := d.mail(time.Date(2026, 12, 1, 9, 0, 10, 0, time.UTC), "alice", "supervisor", "closed after the floor")
		d.close(closedLater, "")
		newest := d.mail(time.Date(2026, 12, 1, 9, 0, 20, 0, time.UTC), "alice", "manager", "newest")

		from := len(d.rec.lists)
		_, doc := d.round()
		var bounded []issuestore.Filter
		for _, f := range d.mailboxReads(from) {
			if f.IncludeClosed && f.CreatedAfter != "" {
				bounded = append(bounded, f)
			}
		}
		var who []string
		for _, f := range bounded {
			who = append(who, f.Assignee)
			if f.CreatedAfter != "2026-12-01T09:00:05.000000Z" {
				t.Errorf("bounded read of %q: CreatedAfter = %q, want the oldest open mail floored, 2026-12-01T09:00:05.000000Z", f.Assignee, f.CreatedAfter)
			}
		}
		if !dimSameSet(who, []string{"supervisor", "manager"}) {
			t.Errorf("bounded history reads by assignee = %q, want one each for supervisor and manager", who)
		}
		if got, want := dimIDs(doc.Mail.Items), []string{oldestOpen, closedLater, newest}; !slices.Equal(got, want) {
			t.Errorf("mail.items = %v, want %v (%s is before the floor)", got, want, closedEarly)
		}
		if doc.Cursor.MailThrough != "2026-12-01T09:00:20.000000Z" {
			t.Errorf("cursor.mail_through = %q, want 2026-12-01T09:00:20.000000Z", doc.Cursor.MailThrough)
		}
	}
	t.Run("A no sweep record: oldest open mail floors the bound", func(t *testing.T) { floorCase(t, false) })
	t.Run("C previous record with empty mail_through counts as none", func(t *testing.T) { floorCase(t, true) })
	t.Run("B no sweep record and only closed mail: nothing listed", func(t *testing.T) {
		d := dimSetup(t)
		for i, at := range []time.Time{time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 9, 0, 10, 0, time.UTC)} {
			id := d.mail(at, "alice", []string{"supervisor", "manager"}[i], "acknowledged")
			d.close(id, "")
		}
		_, doc := d.round()
		if got := dimIDs(doc.Mail.Items); len(got) != 0 {
			t.Errorf("mail.items = %v, want none: with no open mail there is no floor", got)
		}
		if doc.Cursor.MailThrough != "" {
			t.Errorf("cursor.mail_through = %q, want \"\" (stays as it was)", doc.Cursor.MailThrough)
		}
		if len(doc.Cursor.MailAtCursor) != 0 {
			t.Errorf("cursor.mail_at_cursor = %v, want empty", doc.Cursor.MailAtCursor)
		}
	})
}

func TestDecisionIntake_ThreadReplies(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T09:59:00.000000Z")
	raise := d.mail(dimAt(0.4), "alice", "supervisor", "DECISION NEEDED: cache key", "thread:thread-abc")
	root := d.cite(raise, "alice", "Cache key")
	// A cited mail without a thread label, and a cited id that does not exist, are skipped.
	noThread := d.mail(dimAt(1), "bob", "supervisor", "DECISION NEEDED: no thread label")
	d.cite(noThread, "bob", "No thread")
	d.cite("mem-999", "bob", "Missing raise mail")

	rp1 := d.mail(dimAt(30), "manager", "alice", "Re: cache key", "thread:thread-abc", "msg-type:reply", "reply-to:"+raise)
	other := d.mail(dimAt(40), "manager", "alice", "another thread", "thread:thread-other")
	notRaiser := d.mail(dimAt(45), "manager", "bob", "same thread, not the raiser's mailbox", "thread:thread-abc")
	rp2 := d.mail(dimAt(60), "bob", "alice", "Re: cache key again", "thread:thread-abc", "msg-type:reply")

	from := len(d.rec.lists)
	raw, r1 := d.round()
	if got, want := dimReplyIDs(r1.Mail.Replies), []string{rp1, rp2}; !slices.Equal(got, want) {
		t.Errorf("round 1 mail.replies = %v, want %v (never %s, %s, the raise mail %s)", got, want, other, notRaiser, raise)
	}
	for _, rp := range r1.Mail.Replies {
		if rp.Decision != root {
			t.Errorf("reply %s decision = %q, want %s", rp.ID, rp.Decision, root)
		}
		if want := d.sent[rp.ID]; (dimSent{from: rp.From, to: rp.To, subject: rp.Subject}) != want {
			t.Errorf("reply %s = %+v, want %+v", rp.ID, rp, want)
		}
	}
	_, _, replyKeys := dimMailKeys(t, raw)
	for i, k := range replyKeys {
		if !slices.Equal(k, []string{"decision", "from", "id", "subject", "to"}) {
			t.Errorf("mail.replies[%d] keys = %v, want exactly [decision from id subject to]", i, k)
		}
	}
	if got := dimIDs(r1.Mail.Items); len(got) != 0 {
		t.Errorf("round 1 mail.items = %v, want none: both raise mails are tracked", got)
	}
	if d.rec.getsOf(raise) == 0 {
		t.Errorf("intake never read the cited raise mail %s", raise)
	}
	reads := d.threadReads(from)
	if len(reads) != 1 {
		t.Fatalf("round 1 thread reads = %+v, want exactly one (the raiser's mailbox for thread-abc)", reads)
	}
	tr := reads[0]
	if tr.Assignee != "alice" || !slices.Contains(tr.Labels, "mail:true") || !slices.Contains(tr.Labels, "thread:thread-abc") ||
		!tr.IncludeClosed || tr.IncludeAllAgents || tr.CreatedAfter != "2026-12-01T10:00:00.000000Z" {
		t.Errorf("round 1 thread read = %+v, want assignee alice, labels mail:true + thread:thread-abc, IncludeClosed, "+
			"no IncludeAllAgents, CreatedAfter the raise mail floored 2026-12-01T10:00:00.000000Z", tr)
	}
	if r1.Cursor.ThreadsThrough != "2026-12-01T10:01:00.000000Z" {
		t.Errorf("round 1 cursor.threads_through = %q, want 2026-12-01T10:01:00.000000Z", r1.Cursor.ThreadsThrough)
	}
	if !dimSameSet(r1.Cursor.ThreadsAtCursor, []string{rp2}) {
		t.Errorf("round 1 cursor.threads_at_cursor = %v, want [%s]", r1.Cursor.ThreadsAtCursor, rp2)
	}
	for _, id := range []string{rp1, rp2} {
		if slices.Contains(r1.Cursor.MailAtCursor, id) {
			t.Errorf("reply %s entered cursor.mail_at_cursor %v", id, r1.Cursor.MailAtCursor)
		}
	}
	d.seed(r1.Cursor)

	rp3 := d.mail(dimAt(65), "manager", "alice", "Re: cache key, third", "thread:thread-abc", "msg-type:reply")
	from = len(d.rec.lists)
	_, r2 := d.round()
	if got := dimReplyIDs(r2.Mail.Replies); !slices.Equal(got, []string{rp3}) {
		t.Errorf("round 2 mail.replies = %v, want only the new reply [%s]", got, rp3)
	}
	if reads := d.threadReads(from); len(reads) != 1 || reads[0].CreatedAfter != "2026-12-01T10:00:50.000000Z" {
		t.Errorf("round 2 thread reads = %+v, want one bounded at threads_through-10s, 2026-12-01T10:00:50.000000Z", reads)
	}
	if r2.Cursor.ThreadsThrough != "2026-12-01T10:01:05.000000Z" || !dimSameSet(r2.Cursor.ThreadsAtCursor, []string{rp2, rp3}) {
		t.Errorf("round 2 thread cursor = %q %v, want 2026-12-01T10:01:05.000000Z {%s %s}",
			r2.Cursor.ThreadsThrough, r2.Cursor.ThreadsAtCursor, rp2, rp3)
	}
}

func TestDecisionIntake_IdleRoundKeepsCursor(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T09:59:00.000000Z")
	// Boundary row: a is stamped exactly 10 s before the mail_through round 1 sets (c's instant).
	// The carry window is [mail_through-10s, mail_through], so a is carried and an idle round,
	// whose read starts exactly at a, does not list it again.
	a := d.mail(dimAt(-2), "alice", "supervisor", "exactly mail_through - 10s")
	b := d.mail(dimAt(3), "bob", "manager", "b")
	c := d.mail(dimAt(8), "alice", "manager", "c")
	window := []string{a, b, c}

	_, r1 := d.round()
	if got := dimIDs(r1.Mail.Items); !slices.Equal(got, window) {
		t.Fatalf("round 1 mail.items = %v, want %v", got, window)
	}
	if r1.Cursor.MailThrough != "2026-12-01T10:00:08.000000Z" {
		t.Errorf("round 1 cursor.mail_through = %q, want 2026-12-01T10:00:08.000000Z", r1.Cursor.MailThrough)
	}
	if !dimSameSet(r1.Cursor.MailAtCursor, window) {
		t.Errorf("round 1 cursor.mail_at_cursor = %v, want %v (%s at exactly mail_through-10s is inside the window)",
			r1.Cursor.MailAtCursor, window, a)
	}
	d.seed(r1.Cursor)

	for round := 2; round <= 3; round++ {
		_, r := d.round()
		if got := dimIDs(r.Mail.Items); len(got) != 0 {
			t.Errorf("idle round %d mail.items = %v, want none (boundary mail %s must not come back)", round, got, a)
		}
		if r.Cursor.MailThrough != r1.Cursor.MailThrough {
			t.Errorf("idle round %d cursor.mail_through = %q, want unchanged %q", round, r.Cursor.MailThrough, r1.Cursor.MailThrough)
		}
		if !dimSameSet(r.Cursor.MailAtCursor, window) {
			t.Errorf("idle round %d cursor.mail_at_cursor = %v, want the window carried forward %v", round, r.Cursor.MailAtCursor, window)
		}
		d.seed(r.Cursor)
	}
}

// dimDrain runs rounds until one lists nothing (at most limit), seeding each cursor, and returns
// each round's listed ids and cursor.
func (d *dimFix) drain(limit int) ([][]string, []dp2IntakeCursor) {
	d.t.Helper()
	var lists [][]string
	var cursors []dp2IntakeCursor
	for i := 0; i < limit; i++ {
		_, doc := d.round()
		ids := dimIDs(doc.Mail.Items)
		lists = append(lists, ids)
		cursors = append(cursors, doc.Cursor)
		d.seed(doc.Cursor)
		if len(ids) == 0 {
			break
		}
	}
	return lists, cursors
}

func dimOnce(t *testing.T, lists [][]string, all []string) {
	t.Helper()
	seen := map[string]int{}
	for _, l := range lists {
		for _, id := range l {
			seen[id]++
		}
	}
	for _, id := range all {
		if seen[id] != 1 {
			t.Errorf("mail %s listed %d times over %d rounds, want exactly once", id, seen[id], len(lists))
		}
		delete(seen, id)
	}
	for id, n := range seen {
		t.Errorf("listed %s (%d times), which is not one of the seeded mails", id, n)
	}
}

func TestDecisionIntake_SubWindowSliceListsEachOnce(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T09:59:00.000000Z")
	var all []string
	for i := 0; i < 60; i++ {
		at := dimAt(float64(i) * 0.5)
		if i == 50 {
			at = dimAt(49 * 0.5)
		}
		all = append(all, d.mail(at, "bob", []string{"supervisor", "manager"}[i%2], fmt.Sprintf("slice %d", i)))
	}
	cutAtThrough := all[50]

	lists, cursors := d.drain(5)
	if len(lists) < 1 || !slices.Equal(lists[0], all[:50]) {
		t.Fatalf("round 1 listed %v, want the first 50 %v", lists, all[:50])
	}
	if want := dimStamp(dimAt(49 * 0.5)); cursors[0].MailThrough != want {
		t.Errorf("round 1 cursor.mail_through = %q, want %q", cursors[0].MailThrough, want)
	}
	if cursors[0].Backlog.Mail != 10 {
		t.Errorf("round 1 cursor.backlog.mail = %d, want 10", cursors[0].Backlog.Mail)
	}
	if slices.Contains(cursors[0].MailAtCursor, cutAtThrough) {
		t.Errorf("round 1 cursor.mail_at_cursor holds %s, the backlog mail stamped at mail_through: it was cut, not handled", cutAtThrough)
	}
	if !slices.Contains(cursors[0].MailAtCursor, all[49]) {
		t.Errorf("round 1 cursor.mail_at_cursor lacks %s, the 50th listed mail at mail_through", all[49])
	}
	if len(lists) < 2 || !slices.Equal(lists[1], all[50:]) {
		t.Errorf("round 2 listed %v, want the remaining 10 %v (the cut mail at mail_through first)", lists[1:], all[50:])
	}
	if len(lists) != 3 || len(lists[2]) != 0 {
		t.Errorf("rounds = %v, want three: 50, 10, then none", lists)
	}
	dimOnce(t, lists, all)
}

func TestDecisionIntake_BurstOverFiftyInsideWindow(t *testing.T) {
	d := dimSetup(t)
	d.seedThrough("2026-12-01T09:59:00.000000Z")
	var all []string
	for i := 0; i < 120; i++ {
		all = append(all, d.mail(dimAt(float64(i)*0.05), "alice", []string{"supervisor", "manager"}[i%2], fmt.Sprintf("burst %d", i)))
	}

	lists, cursors := d.drain(6)
	for k, l := range lists {
		if len(l) > 50 {
			t.Errorf("round %d listed %d mails, want at most 50", k+1, len(l))
		}
	}
	if len(lists) != 4 || len(lists[3]) != 0 {
		t.Errorf("rounds listed %d/%v, want 50, 50, 20, then none", len(lists), lists)
	}
	wantSlices := [][]string{all[:50], all[50:100], all[100:]}
	for k, want := range wantSlices {
		if k < len(lists) && !slices.Equal(lists[k], want) {
			t.Errorf("round %d listed %v, want %v", k+1, lists[k], want)
		}
	}
	for k, backlog := range []int{70, 20, 0} {
		if k < len(cursors) && cursors[k].Backlog.Mail != backlog {
			t.Errorf("round %d cursor.backlog.mail = %d, want %d", k+1, cursors[k].Backlog.Mail, backlog)
		}
	}
	for k := 1; k < len(cursors) && k < 3; k++ {
		if cursors[k].MailThrough <= cursors[k-1].MailThrough {
			t.Errorf("round %d cursor.mail_through %q is not later than round %d's %q while backlog remained",
				k+1, cursors[k].MailThrough, k, cursors[k-1].MailThrough)
		}
	}
	dimOnce(t, lists, all)
}

type dimTree struct {
	work map[string]dlFileStat
	git  map[string]dlFileStat
}

// dimSnapshot splits the root into the work tree (every entry) and .git (files only: a directory's
// mtime moves whenever fetch adds a ref beneath it).
func dimSnapshot(t *testing.T, root string) dimTree {
	t.Helper()
	tree := dimTree{work: map[string]dlFileStat{}, git: map[string]dlFileStat{}}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		stat := dlFileStat{size: info.Size(), mode: info.Mode(), mtime: info.ModTime()}
		switch {
		case rel == ".git":
			return nil
		case strings.HasPrefix(rel, ".git/"):
			if !d.IsDir() {
				tree.git[strings.TrimPrefix(rel, ".git/")] = stat
			}
		default:
			tree.work[rel] = stat
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	return tree
}

func dimChanged(before, after map[string]dlFileStat) []string {
	var out []string
	for p, s := range after {
		if b, ok := before[p]; !ok || b != s {
			out = append(out, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// dimGitMayMove is what intake may change under .git: the fetch's ref, reflog and object updates.
func dimGitMayMove(rel string) bool {
	for _, prefix := range []string{"refs/", "logs/", "objects/"} {
		if strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return rel == "FETCH_HEAD" || rel == "packed-refs"
}

func TestDecisionIntake_WritesNothing(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)
	head := r.branch("feat/doc", map[string]string{dlDocFile: "# Design\n\n## Open questions\n\nWhich cache key?\n"})
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) {
		return []openPR{{Number: dlReviewPR, HeadRefName: "feat/doc", UpdatedAt: dimBase}}, nil
	})
	stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
	dp2EmptyDiscussions(t)

	f.at(dimBase)
	mailID := f.create(issuestore.CreateParams{Title: "DECISION NEEDED: cache key", Description: "body", Assignee: "supervisor",
		Type: issuestore.TypeTask, Priority: issuestore.PriorityNormal,
		Labels: []string{"mail:true", "from:alice", "to:supervisor", "thread:thread-w", "msg-type:notification"}, Actor: "alice"}).ID
	run := f.formulaRun("alice", "fable-implement", "")
	open := f.raise(dlSpec(decision.KindMail, "Cache key", "alice", run, true))
	answered := f.raise(dlSpec(decision.KindMail, "Log level", "alice", run, false))
	f.answer(answered, "a")
	f.raise(dlSpec(decision.KindReview, "Review thread", "alice", run, false))

	rec := f.recorder()
	before := dimSnapshot(t, f.root)
	opsBefore := len(f.fake.ops)

	_, doc := dp2Intake(t, f)
	if !slices.Contains(dimIDs(doc.Mail.Items), mailID) {
		t.Errorf("mail.items = %v, want %s listed: the read must have run for this test to mean anything", dimIDs(doc.Mail.Items), mailID)
	}
	if doc.Branches.State != decision.SourceStateOK || len(doc.Branches.Items) != 1 || doc.Branches.Items[0].Head != head {
		t.Errorf("branches = %+v, want ok listing feat/doc at %s: the fetch must have run", doc.Branches, head)
	}
	if !slices.ContainsFunc(doc.Agents.Decisions, func(a dp2AgentDecision) bool { return a.ID == open }) {
		t.Errorf("agents.decisions = %+v, want the open decision %s", doc.Agents.Decisions, open)
	}

	out, err := execDecision(t, "", "intake", "--outline", "feat/doc", dlDocFile)
	if err != nil {
		t.Errorf("af decision intake --outline: %v\n%s", err, out)
	} else if o, _ := dp2JSON[dp2OutlineDoc](t, out); o.Branch != "feat/doc" || o.Head != head || len(o.Headings) == 0 {
		t.Errorf("outline = %+v, want feat/doc at %s with headings", o, head)
	}
	out, err = execDecision(t, "", "intake", "--section", "feat/doc", dlDocFile, "2")
	if err != nil {
		t.Errorf("af decision intake --section: %v\n%s", err, out)
	} else if s, _ := dp2JSON[dp2SectionDoc](t, out); s.Head != head || !strings.Contains(s.Text, "Which cache key?") {
		t.Errorf("section = %+v, want the text added under heading 2 at %s", s, head)
	}

	if len(rec.lists) == 0 {
		t.Errorf("the recorder saw no List: intake must read through the inner store the guard wraps")
	}
	if rec.creates+rec.closes+rec.patches+rec.depAdds != 0 {
		t.Errorf("intake wrote to the store: Create=%d Close=%d Patch=%d DepAdd=%d, want all 0",
			rec.creates, rec.closes, rec.patches, rec.depAdds)
	}
	after := dimSnapshot(t, f.root)
	for _, p := range dimChanged(before.work, after.work) {
		t.Errorf("intake changed the factory tree outside .git at %s", p)
	}
	for _, p := range dimChanged(before.git, after.git) {
		if !dimGitMayMove(p) {
			t.Errorf("intake changed .git/%s; only refs/, logs/, objects/, FETCH_HEAD and packed-refs may move", p)
		}
	}
	if got, code := r.gitExit(r.root, nil, "rev-parse", "--verify", "-q", "refs/remotes/origin/feat/doc"); code != 0 || strings.TrimSpace(got) != head {
		t.Errorf("root refs/remotes/origin/feat/doc = %q (exit %d), want %s: intake's fetch is the one write allowed", strings.TrimSpace(got), code, head)
	}
	for _, op := range f.fake.ops[opsBefore:] {
		if !strings.HasPrefix(op, "HasSession ") && !strings.HasPrefix(op, "GetEnvironment ") && op != "CurrentSessionName" {
			t.Errorf("intake made a tmux op that is not a read probe: %q", op)
		}
	}
}
