//go:build !integration

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

var (
	didReplyKeys    = []string{"by_factory_login", "comment", "created_at", "decision", "id", "pr", "resolved", "url"}
	didAfterKeys    = []string{"after", "by_factory_login", "comment", "created_at", "decision", "id", "pr", "resolved", "url"}
	didUnlinkedKeys = []string{"comments", "decision", "more", "pr", "reason"}
	didResolvedKeys = []string{"comment", "decision", "pr"}
)

// didCandidates877 is each PR #877 thread's first eligible reply counted from its root: what an unlinked
// decision on #877 is offered when no other decision owns a thread.
var didCandidates877 = []int64{5035400240, 5034264175, 5034306967, 5035401212, dseF5Reply, 5034396457, 5035402368,
	5035402666, 5034446822, dseF1Reply, dseF3Reply, 5040862471, 5041244166}

type didFix struct {
	*dseFix
	listing []openPR
	discs   map[int]prDiscussion
	errs    map[int]error
	reads   *dp2Log[dp2DiscussionCall]
}

// didSetup is dibSetup's shape on origin stempeck/agentfactory-pro, with a discussion per pull request; a
// pull request absent from the listing reads MERGED.
func didSetup(t *testing.T) *didFix {
	t.Helper()
	x := &didFix{dseFix: dseSetup(t), discs: map[int]prDiscussion{dsePR: dsePR877(t)}, errs: map[int]error{}}
	dp2NewRepo(t, x.dlFix)
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return x.listing, nil })
	x.reads = dp2StubPRDiscussion(t, func(repo string, pr int) (prDiscussion, error) {
		if repo != dseRepo {
			t.Errorf("ghPRDiscussion repo %q, want %s", repo, dseRepo)
		}
		if err := x.errs[pr]; err != nil {
			return prDiscussion{}, err
		}
		d, ok := x.discs[pr]
		if !ok {
			t.Errorf("ghPRDiscussion(%d): no discussion stubbed", pr)
			return prDiscussion{}, fmt.Errorf("no discussion stubbed for #%d", pr)
		}
		return d, nil
	})
	stubItemStates(t, func(repo string, num int, source string) (string, error) {
		for _, p := range x.listing {
			if p.Number == num {
				return "OPEN", nil
			}
		}
		return "MERGED", nil
	})
	return x
}

func (x *didFix) open(pr int) {
	x.listing = append(x.listing, openPR{Number: pr, HeadRefName: fmt.Sprintf("feat/pr-%d", pr), UpdatedAt: disT})
}

func (x *didFix) readsOf(pr int) int {
	n := 0
	for _, c := range x.reads.all() {
		if c.PR == pr {
			n++
		}
	}
	return n
}

// raiseOn raises a review decision on pull request pr, linked to asked when it is non-zero.
func (x *didFix) raiseOn(title string, pr int, asked int64) string {
	x.t.Helper()
	spec := dseSpec(title)
	spec.Description.PR = &decision.PR{Num: pr, Comment: asked}
	spec.SourceKey = decision.PRSourceKey(pr, spec.Description.Question)
	return x.raise(spec)
}

func didIntake(t *testing.T, x *didFix) ([]byte, dp2IntakeDoc) {
	t.Helper()
	raw, doc := dp2Intake(t, x.dlFix)
	didAssertEntryKeys(t, raw)
	return raw, doc
}

// didAssertEntryKeys pins the three lists' item shapes (File 6, DD:272-279): by_factory_login is always present.
// It reports rather than stops, so a round's other assertions still run.
func didAssertEntryKeys(t *testing.T, raw []byte) {
	t.Helper()
	var prs map[string]json.RawMessage
	if err := json.Unmarshal(dlRawSub(t, json.RawMessage(raw), "prs"), &prs); err != nil {
		t.Fatalf("prs is not an object: %v", err)
	}
	for _, list := range []struct {
		name string
		want [][]string
	}{
		{"replies", [][]string{didReplyKeys, didAfterKeys}},
		{"unlinked", [][]string{didUnlinkedKeys}},
		{"resolved", [][]string{didResolvedKeys}},
	} {
		v, ok := prs[list.name]
		if !ok {
			t.Errorf("prs has no %q list (keys %v); it is always present", list.name, dlKeys(prs))
			continue
		}
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(v, &items); err != nil || items == nil {
			t.Errorf("prs.%s = %s, want an array", list.name, v)
			continue
		}
		for i, it := range items {
			keys := dlKeys(it)
			if !slices.ContainsFunc(list.want, func(w []string) bool { return slices.Equal(keys, w) }) {
				t.Errorf("prs.%s[%d] keys = %v, want exactly %v", list.name, i, keys, list.want[0])
			}
		}
	}
}

func didUnlinked(doc dp2IntakeDoc, id string) (dp2PRUnlinked, bool) {
	for _, u := range doc.PRs.Unlinked {
		if u.Decision == id {
			return u, true
		}
	}
	return dp2PRUnlinked{}, false
}

func didReplies(doc dp2IntakeDoc, id string) []dp2PRReply {
	var out []dp2PRReply
	for _, r := range doc.PRs.Replies {
		if r.Decision == id {
			out = append(out, r)
		}
	}
	return out
}

func didURLs(ids ...int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, dseURL(id))
	}
	return out
}

func didSameSet(got, want []string) bool {
	a, b := slices.Clone(got), slices.Clone(want)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func didAssertListsEmpty(t *testing.T, doc dp2IntakeDoc, round string) {
	t.Helper()
	p := doc.PRs
	if p.Replies == nil || p.Unlinked == nil || p.Resolved == nil || len(p.Replies)+len(p.Unlinked)+len(p.Resolved) != 0 {
		t.Errorf("%s: prs replies %v unlinked %v resolved %v, want all three present and empty", round, p.Replies, p.Unlinked, p.Resolved)
	}
}

func TestDecisionIntake_FiledShapeUnlinkedThenSettled(t *testing.T) {
	x := didSetup(t)
	filed := []struct {
		id    string
		reply int64
	}{
		{x.filed("Filed question F-5"), dseF5Reply},
		{x.filed("Filed question F-1"), dseF1Reply},
		{x.filed("Filed question F-3"), dseF3Reply},
	}

	_, doc := didIntake(t, x)
	if doc.PRs.State != decision.SourceStateOK {
		t.Errorf("prs state %q error %q, want ok", doc.PRs.State, doc.PRs.Error)
	}
	for _, r := range filed {
		if _, stale := disStaleReason(doc.Stale, r.id); stale {
			t.Errorf("filed %s is listed stale although it has replies to read", r.id)
		}
		u, ok := didUnlinked(doc, r.id)
		if !ok {
			t.Errorf("filed %s is not in prs.unlinked %+v", r.id, doc.PRs.Unlinked)
			continue
		}
		// An unlinked decision is offered every thread no other decision owns, its own operator reply among them.
		if u.PR != dsePR || u.More != 0 || u.Reason != "" || !slices.Contains(u.Comments, dseURL(r.reply)) ||
			!didSameSet(u.Comments, didURLs(didCandidates877...)) {
			t.Errorf("unlinked entry of %s = %+v, want pr 877, more 0, no reason and the 13 thread candidates, %s among them", r.id, u, dseURL(r.reply))
		}
	}

	for _, r := range filed {
		dseOK(t, r.id, "--review", dseURL(r.reply))
	}
	l, _ := x.list()
	for _, r := range filed {
		it, where, _ := l.find(r.id)
		if where != "decided" || it.Status != "settled" || it.Answer != nil || it.Settlement == nil {
			t.Errorf("after settle, %s is in %q status %q answer %v settlement %v; want decided, settled, no answer, a settlement",
				r.id, where, it.Status, it.Answer, it.Settlement)
		}
	}
}

func TestDecisionIntake_StaleDefersLinkedCandidate(t *testing.T) {
	x := didSetup(t)
	id := x.raiseOn("Linked question F-1", dsePR, dseF1Root)

	_, doc := didIntake(t, x)
	if got := didReplies(doc, id); len(got) != 1 || got[0].ID != dseF1Reply {
		t.Errorf("prs.replies for %s = %+v, want the candidate %d", id, got, dseF1Reply)
	}
	if _, stale := disStaleReason(doc.Stale, id); stale {
		t.Errorf("%s is listed stale on merged #877 although its candidate is unread", id)
	}

	dseOK(t, id, "--review", dseURL(dseF1Reply), "--review", dseURL(5041243791), "--set-aside", "--note", "reports of work done")
	_, doc = didIntake(t, x)
	if got := didReplies(doc, id); len(got) != 0 {
		t.Errorf("prs.replies for %s = %+v after every reply was set aside, want none", id, got)
	}
	if reason, stale := disStaleReason(doc.Stale, id); !stale || reason != "pull request #877 is merged" {
		t.Errorf("stale for %s = %q listed %v, want listed as \"pull request #877 is merged\" once no reply is left", id, reason, stale)
	}
	if want := (dp2PRResolved{Decision: id, PR: dsePR, Comment: dseF1Root}); !slices.Contains(doc.PRs.Resolved, want) {
		t.Errorf("prs.resolved = %+v, want %+v: the thread is resolved and has no candidate", doc.PRs.Resolved, want)
	}
}

func TestDecisionIntake_DiscussionReadErrorPerPR(t *testing.T) {
	x := didSetup(t)
	prev := disT.Format(time.RFC3339)
	dp2SeedCursor(t, x.dlFix, dp2Cursor(decision.Cursor{PRsThrough: prev}))
	x.listing = []openPR{{Number: 10, HeadRefName: "feat/located", UpdatedAt: disT.Add(time.Hour)}}
	locate := dlSpec(decision.KindMail, "Where is it answered?", "alice", decision.Run{}, false)
	locate.Description.Branch = "feat/located"
	located := x.raise(locate)

	x.discs[879] = prDiscussion{State: "merged"}
	x.errs[878] = errors.New("gh api graphql (pull request #878): exit status 1")
	linked := x.raiseOn("Linked question F-5", dsePR, dseF5Root)
	unread := x.raiseOn("On the unreadable pull request", 878, 0)
	readable := x.raiseOn("On a readable pull request with no replies", 879, 0)

	raw, doc := didIntake(t, x)
	if doc.PRs.State != decision.SourceStateError ||
		doc.PRs.Error != "could not read the replies on pull request #878: gh api graphql (pull request #878): exit status 1" {
		t.Errorf("prs state %q error %q, want error naming #878 only", doc.PRs.State, doc.PRs.Error)
	}
	if len(doc.PRs.Items) != 1 || doc.PRs.Items[0].Number != 10 {
		t.Errorf("prs.items = %+v, want the listing kept", doc.PRs.Items)
	}
	if got := didReplies(doc, linked); len(got) != 1 || got[0].ID != dseF5Reply {
		t.Errorf("prs.replies for %s = %+v, want the readable #877's candidate %d", linked, got, dseF5Reply)
	}
	if _, stale := disStaleReason(doc.Stale, unread); stale {
		t.Errorf("%s on unreadable #878 is listed stale, want it deferred: its replies went unread", unread)
	}
	if reason, stale := disStaleReason(doc.Stale, readable); !stale || reason != "pull request #879 is merged" {
		t.Errorf("stale for %s = %q listed %v, want \"pull request #879 is merged\": only #878's decisions are deferred", readable, reason, stale)
	}
	if doc.Cursor.PRsThrough != prev {
		t.Errorf("cursor.prs_through = %q, want the previous %q: replies went unread", doc.Cursor.PRsThrough, prev)
	}
	var cur struct {
		Located []struct {
			ID     string `json:"id"`
			PR     int    `json:"pr"`
			Branch string `json:"branch"`
		} `json:"located"`
	}
	if err := json.Unmarshal([]byte(dp2CursorRaw(t, raw)), &cur); err != nil {
		t.Fatal(err)
	}
	if len(cur.Located) != 1 || cur.Located[0].ID != located || cur.Located[0].PR != 10 {
		t.Errorf("cursor.located = %+v, want %s on #10: a discussion error keeps the listing complete", cur.Located, located)
	}
}

func TestDecisionIntake_RepliesAfterSettlement(t *testing.T) {
	setup := func(t *testing.T) (*didFix, string) {
		x := didSetup(t)
		id := x.filed("Filed question F-1")
		x.settledOn(id, dseF1Root, dseF1Reply, "open")
		return x, id
	}

	t.Run("open pull request", func(t *testing.T) {
		x, id := setup(t)
		x.open(dsePR)
		d := x.discs[dsePR]
		d.State = "open"
		x.discs[dsePR] = d

		_, doc := didIntake(t, x)
		c := dseComment(t, d, 5041243791)
		want := dp2PRReply{Decision: id, PR: dsePR, Comment: dseF1Root, ID: 5041243791, URL: dseURL(5041243791),
			CreatedAt: decisionWireTime(c.CreatedAt), ByFactoryLogin: true, Resolved: true, After: dseURL(dseF1Reply)}
		if got := didReplies(doc, id); len(got) != 1 || got[0] != want {
			t.Errorf("prs.replies for %s = %+v\nwant [%+v]: the reply after the settling one, to read", id, got, want)
		}
	})

	t.Run("merged pull request", func(t *testing.T) {
		x, id := setup(t)
		raw, doc := didIntake(t, x)
		if n := x.readsOf(dsePR); n != 0 {
			t.Errorf("ghPRDiscussion read #877 %d times, want 0: a settled decision's merged pull request is not read", n)
		}
		disAssertKeys(t, raw, disPRsKeysOK, "prs")
		if got := didReplies(doc, id); len(got) != 0 || doc.PRs.Replies == nil {
			t.Errorf("prs.replies = %v (for %s: %+v), want present and without an entry", doc.PRs.Replies, id, got)
		}
		if _, stale := disStaleReason(doc.Stale, id); stale {
			t.Errorf("settled %s is listed stale; a settled decision is decided", id)
		}
	})
}

// PR-2: a reply after the settlement that the supervisor set aside is not listed again every round.
func TestDecisionIntake_SetAsideAfterReplyNotListedAgain(t *testing.T) {
	x := didSetup(t)
	x.open(dsePR)
	d := x.discs[dsePR]
	d.State = "open"
	x.discs[dsePR] = d
	id := x.filed("Filed question F-1")
	x.settledOn(id, dseF1Root, dseF1Reply, "open")

	_, doc := didIntake(t, x)
	if got := didReplies(doc, id); len(got) != 1 || got[0].ID != 5041243791 || got[0].After != dseURL(dseF1Reply) {
		t.Fatalf("round 1 prs.replies for %s = %+v, want 5041243791 after %s", id, got, dseURL(dseF1Reply))
	}
	dseOK(t, id, "--review", dseURL(5041243791), "--set-aside", "--note", "a report of work done")

	_, doc = didIntake(t, x)
	if got := didReplies(doc, id); len(got) != 0 {
		t.Errorf("round 2 prs.replies for %s = %+v, want none: 5041243791 was set aside", id, got)
	}
	l, _ := x.list("--id", id)
	if it, _, _ := l.find(id); it.Status != "settled" {
		t.Errorf("after setting aside a later reply, %s reads %q, want still settled", id, it.Status)
	}
}

// PR-4: a settled decision owns its thread, so an unlinked decision on the same pull request is not offered it.
func TestDecisionIntake_SettledThreadNotOfferedToUnlinked(t *testing.T) {
	setup := func(t *testing.T, threads ...string) (*didFix, string, string) {
		x := didSetup(t)
		x.open(dsePR)
		full := x.discs[dsePR]
		d := prDiscussion{State: "open"}
		for _, th := range full.Threads {
			if slices.Contains(threads, th.NodeID) {
				d.Threads = append(d.Threads, th)
			}
		}
		x.discs[dsePR] = d
		settled := x.raiseOn("Settled question F-1", dsePR, dseF1Root)
		x.settledOn(settled, dseF1Root, dseF1Reply, "open")
		unlinked := x.filed("Unlinked question")
		return x, settled, unlinked
	}
	const f1, f3 = "PRRT_kwDORt0n_M7IYfNh", "PRRT_kwDORt0n_M7IYfNm"

	t.Run("the settled thread is the only thread", func(t *testing.T) {
		x, _, unlinked := setup(t, f1)
		_, doc := didIntake(t, x)
		u, ok := didUnlinked(doc, unlinked)
		if !ok || u.Comments == nil || len(u.Comments) != 0 {
			t.Errorf("unlinked entry of %s = %+v (listed %v), want comments []", unlinked, u, ok)
		}
	})

	t.Run("another thread is still offered", func(t *testing.T) {
		x, _, unlinked := setup(t, f1, f3)
		_, doc := didIntake(t, x)
		u, ok := didUnlinked(doc, unlinked)
		if !ok || !slices.Equal(u.Comments, []string{dseURL(dseF3Reply)}) {
			t.Errorf("unlinked entry of %s = %+v (listed %v), want only %s: the settled F-1 thread is owned", unlinked, u, ok, dseURL(dseF3Reply))
		}
	})
}

func TestDecisionIntake_DiscussionReadsShareOneDeadline(t *testing.T) {
	t.Run("one read per pull request, each within the round's deadline", func(t *testing.T) {
		x := didSetup(t)
		x.filed("First question on #877")
		x.filed("Second question on #877")
		x.discs[879] = prDiscussion{State: "merged", Threads: []prThread{{NodeID: "PRRT_solo", Resolved: true,
			Comments: []decision.Comment{{ID: 9001, URL: "https://github.com/stempeck/agentfactory-pro/pull/879#discussion_r9001",
				CreatedAt: disT, Body: "Is this still needed?"}}}}}
		solo := x.raiseOn("A question nobody answered", 879, 9001)

		_, doc := didIntake(t, x)
		calls := x.reads.all()
		if x.readsOf(dsePR) != 1 || x.readsOf(879) != 1 || len(calls) != 2 {
			t.Errorf("ghPRDiscussion calls = %+v, want one per pull request (#877 for both of its decisions, and #879)", calls)
		}
		for _, c := range calls {
			if !c.HasDeadline || c.Remaining <= 0 || c.Remaining > decisionIntakeDiscussionDeadline {
				t.Errorf("read of #%d has deadline %v remaining %v, want one within the round's %v", c.PR, c.HasDeadline, c.Remaining, decisionIntakeDiscussionDeadline)
			}
		}
		if want := (dp2PRResolved{Decision: solo, PR: 879, Comment: 9001}); !slices.Equal(doc.PRs.Resolved, []dp2PRResolved{want}) {
			t.Errorf("prs.resolved = %+v, want [%+v]: a resolved thread with no candidate", doc.PRs.Resolved, want)
		}
	})

	t.Run("a pull request not reached before the deadline is unread", func(t *testing.T) {
		orig := decisionIntakeDiscussionDeadline
		decisionIntakeDiscussionDeadline = 50 * time.Millisecond
		t.Cleanup(func() { decisionIntakeDiscussionDeadline = orig })
		x := didSetup(t)
		x.filed("A question on #877")
		x.raiseOn("A question on #878", 878, 0)
		x.discs[878] = prDiscussion{State: "merged"}
		reads := &dp2Log[int]{}
		ghPRDiscussion = func(ctx context.Context, repo string, pr int) (prDiscussion, error) {
			reads.add(pr)
			select {
			case <-ctx.Done():
				return prDiscussion{}, ctx.Err()
			case <-time.After(5 * time.Second):
				return prDiscussion{}, errors.New("the round's deadline never fired")
			}
		}

		_, doc := didIntake(t, x)
		if got := reads.all(); !slices.Equal(got, []int{dsePR}) {
			t.Errorf("reads = %v, want only #877: #878 is not started once the round's deadline has passed", got)
		}
		if doc.PRs.State != decision.SourceStateError || !strings.Contains(doc.PRs.Error, "#878") {
			t.Errorf("prs state %q error %q, want an error naming #878", doc.PRs.State, doc.PRs.Error)
		}
	})
}

func TestDecisionIntake_GuardThreeAndBudget(t *testing.T) {
	t.Run("a linked decision whose comment is not in the read is unlinked", func(t *testing.T) {
		x := didSetup(t)
		id := x.raiseOn("Linked to a deleted comment", dsePR, 123)
		_, doc := didIntake(t, x)
		want := dp2PRUnlinked{Decision: id, PR: dsePR, Comments: []string{}, Reason: "comment 123 is not on pull request #877"}
		if u, ok := didUnlinked(doc, id); !ok || u.PR != want.PR || u.Reason != want.Reason || u.More != 0 || u.Comments == nil || len(u.Comments) != 0 {
			t.Errorf("unlinked entry of %s = %+v (listed %v), want %+v (D2: no candidates the verb would refuse)", id, u, ok, want)
		}
		if got := didReplies(doc, id); len(got) != 0 {
			t.Errorf("prs.replies for %s = %+v, want none", id, got)
		}
	})

	t.Run("an unlinked decision lists twenty thread candidates and counts the rest", func(t *testing.T) {
		x := didSetup(t)
		d := prDiscussion{State: "merged"}
		at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
		for i := range 25 {
			root, reply := int64(8000+2*i), int64(8001+2*i)
			d.Threads = append(d.Threads, prThread{NodeID: fmt.Sprintf("PRRT_%02d", i), Comments: []decision.Comment{
				{ID: root, URL: fmt.Sprintf("https://github.com/stempeck/agentfactory-pro/pull/880#discussion_r%d", root), CreatedAt: at, Body: "Which?"},
				{ID: reply, URL: fmt.Sprintf("https://github.com/stempeck/agentfactory-pro/pull/880#discussion_r%d", reply),
					CreatedAt: at.Add(time.Duration(i+1) * time.Minute), ReplyTo: root, Body: "Go with a."},
			}})
		}
		x.discs[880] = d
		id := x.raiseOn("Many threads", 880, 0)
		_, doc := didIntake(t, x)
		if u, ok := didUnlinked(doc, id); !ok || len(u.Comments) != 20 || u.More != 5 {
			t.Errorf("unlinked entry of %s = %d comments, more %d (listed %v), want 20 and more 5", id, len(u.Comments), u.More, ok)
		}
	})

	oneReply := prDiscussion{State: "merged", Threads: []prThread{{NodeID: "PRRT_one", Comments: []decision.Comment{
		{ID: 9101, URL: "https://github.com/stempeck/agentfactory-pro/pull/960#discussion_r9101", CreatedAt: disT, Body: "Which?"},
		{ID: 9102, URL: "https://github.com/stempeck/agentfactory-pro/pull/960#discussion_r9102", CreatedAt: disT.Add(time.Hour), ReplyTo: 9101, Body: "Go with a."},
	}}}}

	t.Run("a budget cut empties the lists and the deferral stands", func(t *testing.T) {
		x := didSetup(t)
		x.listing = drfLongPRListing(950)
		x.discs[960] = oneReply
		id := x.raiseOn("On merged #960", 960, 0)
		_, doc := didIntake(t, x)
		dyoAssertCut(t, "prs", doc.PRs.State, doc.PRs.Error, len(doc.PRs.Items))
		didAssertListsEmpty(t, doc, "budget cut")
		if n := x.readsOf(960); n != 1 {
			t.Errorf("ghPRDiscussion read #960 %d times, want 1 (the read precedes the cut)", n)
		}
		if _, stale := disStaleReason(doc.Stale, id); stale {
			t.Errorf("%s is listed stale; its reply was read before the cut, so it stays deferred", id)
		}
	})

	t.Run("a sweep record that does not decode empties the lists and the deferral stands", func(t *testing.T) {
		x := didSetup(t)
		x.discs[960] = oneReply
		id := x.raiseOn("On merged #960", 960, 0)
		x.create(issuestore.CreateParams{Title: "sweep", Description: "{not json", Assignee: decision.Assignee,
			Type: issuestore.TypeTask, Priority: issuestore.PriorityNormal, Labels: []string{decision.LabelSweep}})
		_, doc := didIntake(t, x)
		if doc.PRs.State != decision.SourceStateError || !strings.Contains(doc.PRs.Error, "does not decode") {
			t.Errorf("prs state %q error %q, want the undecodable sweep record's error", doc.PRs.State, doc.PRs.Error)
		}
		didAssertListsEmpty(t, doc, "prevErr")
		if n := x.readsOf(960); n != 1 {
			t.Errorf("ghPRDiscussion read #960 %d times, want 1: the open set is still read", n)
		}
		if _, stale := disStaleReason(doc.Stale, id); stale {
			t.Errorf("%s is listed stale; its reply was read, so it stays deferred", id)
		}
	})
}
