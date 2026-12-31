package decision

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	pr877F5Root = 5034099958
	pr877F1Root = 5040530807
	pr877F3Root = 5040530813
	pr877F7Root = 5034099894
)

var pr877DeliveryRefs = []string{pr877Comment(5035932536), pr877Comment(5035948649)}

type pr877Fixture struct {
	PR      int    `json:"pr"`
	State   string `json:"state"`
	Threads []struct {
		ID         string `json:"id"`
		IsResolved bool   `json:"isResolved"`
		Comments   []struct {
			DatabaseID      int64     `json:"databaseId"`
			URL             string    `json:"url"`
			CreatedAt       time.Time `json:"createdAt"`
			ViewerDidAuthor bool      `json:"viewerDidAuthor"`
			Author          struct {
				Typename string `json:"__typename"`
			} `json:"author"`
			ReplyTo *struct {
				DatabaseID int64 `json:"databaseId"`
			} `json:"replyTo"`
			Body string `json:"body"`
		} `json:"comments"`
	} `json:"threads"`
}

// The fixture is the exact stdout of this jq join of the two probes, run from the worktree root. The probes under
// .designs/ do not ship to the public repo, so no test reads them, and the URLs are synthesised, not GitHub's:
//
//	jq -n --slurpfile rest .designs/889/probe/pr877-review-comments.json --slurpfile gql .designs/889/probe/pr877-threads-graphql.json '
//	  ($rest[0] | map({key: (.id|tostring), value: .body}) | from_entries) as $body
//	  | $gql[0].data.repository.pullRequest as $pr
//	  | {pr: 877, state: ($pr.state|ascii_downcase),
//	     threads: [$pr.reviewThreads.nodes[] | {id, isResolved,
//	       comments: [.comments.nodes[] | {databaseId,
//	         url: ("https://github.com/stempeck/agentfactory-pro/pull/877#discussion_r\(.databaseId)"),
//	         createdAt, viewerDidAuthor, author: {__typename: .author.__typename},
//	         replyTo, body: $body[.databaseId|tostring]}]}]}'
func pr877Threads(t *testing.T) map[int64][]Comment {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "pr877", "threads.json"))
	if err != nil {
		t.Fatalf("read the PR #877 fixture: %v", err)
	}
	var f pr877Fixture
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("decode the PR #877 fixture: %v", err)
	}
	threads := map[int64][]Comment{}
	for _, th := range f.Threads {
		var comments []Comment
		for _, c := range th.Comments {
			var replyTo int64
			if c.ReplyTo != nil {
				replyTo = c.ReplyTo.DatabaseID
			}
			comments = append(comments, Comment{ID: c.DatabaseID, URL: c.URL, CreatedAt: c.CreatedAt, ReplyTo: replyTo,
				AuthorType: c.Author.Typename, ViewerDidAuthor: c.ViewerDidAuthor, Body: c.Body})
		}
		if len(comments) == 0 {
			t.Fatalf("thread %s has no comments", th.ID)
		}
		threads[comments[0].ID] = comments
	}
	return threads
}

func pr877Thread(t *testing.T, root int64) []Comment {
	t.Helper()
	thread, ok := pr877Threads(t)[root]
	if !ok {
		t.Fatalf("the PR #877 fixture has no thread rooted at %d", root)
	}
	return thread
}

func candidateID(res CandidateResult) int64 {
	if res.Candidate == nil {
		return 0
	}
	return res.Candidate.ID
}

func TestPR877Fixture_Shape(t *testing.T) {
	threads := pr877Threads(t)
	if len(threads) != 13 {
		t.Errorf("threads = %d, want 13", len(threads))
	}
	comments, viewer, users, roots := 0, 0, 0, 0
	for _, thread := range threads {
		for _, c := range thread {
			comments++
			if c.ViewerDidAuthor {
				viewer++
			}
			if c.AuthorType == "User" {
				users++
			}
			if c.ReplyTo == 0 {
				roots++
			}
		}
	}
	if comments != 37 || viewer != 37 || users != 37 || roots != 13 {
		t.Errorf("comments/viewerDidAuthor/User/roots = %d/%d/%d/%d, want 37/37/37/13", comments, viewer, users, roots)
	}
}

func TestCandidate_PR877FiledThreads(t *testing.T) {
	for _, tc := range []struct {
		root, want int64
	}{
		{pr877F5Root, 5034343819},
		{pr877F1Root, 5040805826},
		{pr877F3Root, 5040819728},
	} {
		t.Run(fmt.Sprint(tc.root), func(t *testing.T) {
			res := SettlementCandidate(CandidateInput{Thread: pr877Thread(t, tc.root), Asked: tc.root, DeliveryRefs: pr877DeliveryRefs})
			if got := candidateID(res); got != tc.want {
				t.Errorf("candidate = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCandidate_PR877RefusedAgentComments(t *testing.T) {
	for _, tc := range []struct {
		root, id int64
		want     Refusal
	}{
		{pr877F5Root, 5034099958, RefusedOpensThread},
		{pr877F1Root, 5040530807, RefusedOpensThread},
		{pr877F3Root, 5040530813, RefusedOpensThread},
		{pr877F5Root, 5035401657, RefusedBehind},
		{pr877F5Root, 5035420061, RefusedBehind},
		{pr877F5Root, 5035932536, RefusedDeliveryRef},
		{pr877F1Root, 5041243791, RefusedBehind},
		{pr877F3Root, 5041243920, RefusedBehind},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.id, tc.want), func(t *testing.T) {
			res := SettlementCandidate(CandidateInput{Thread: pr877Thread(t, tc.root), Asked: tc.root, DeliveryRefs: pr877DeliveryRefs})
			if got := res.Refused[tc.id]; got != tc.want {
				t.Errorf("Refused[%d] = %q, want %q", tc.id, got, tc.want)
			}
		})
	}
}

func TestCandidate_PR877F7Residual(t *testing.T) {
	// The unsigned case is the residual the design states (R-1): only the supervisor's reading stands between this reply and a settlement.
	t.Run("unsigned", func(t *testing.T) {
		res := SettlementCandidate(CandidateInput{Thread: pr877Thread(t, pr877F7Root), Asked: pr877F7Root, DeliveryRefs: pr877DeliveryRefs})
		if got := candidateID(res); got != 5035400240 {
			t.Errorf("candidate = %d, want 5035400240", got)
		}
		if got := res.Refused[5035948649]; got != RefusedDeliveryRef {
			t.Errorf("Refused[5035948649] = %q, want %q", got, RefusedDeliveryRef)
		}
	})

	t.Run("signed", func(t *testing.T) {
		thread := pr877Thread(t, pr877F7Root)
		for i := range thread {
			if thread[i].ID == 5035400240 {
				thread[i].Body += "\n[agent: fable-increment]"
			}
		}
		res := SettlementCandidate(CandidateInput{Thread: thread, Asked: pr877F7Root, DeliveryRefs: pr877DeliveryRefs})
		if res.Candidate != nil {
			t.Errorf("candidate = %d, want none", res.Candidate.ID)
		}
		if got := res.Refused[5035400240]; got != RefusedAgentSignature {
			t.Errorf("Refused[5035400240] = %q, want %q", got, RefusedAgentSignature)
		}
		if got := res.Refused[5035948649]; got != RefusedDeliveryRef {
			t.Errorf("Refused[5035948649] = %q, want %q", got, RefusedDeliveryRef)
		}
	})
}

func TestCandidate_FollowUpAfterAskingComment(t *testing.T) {
	thread := pr877Thread(t, pr877F5Root)
	res := SettlementCandidate(CandidateInput{Thread: thread, Asked: 5035401657, DeliveryRefs: pr877DeliveryRefs})
	if got := candidateID(res); got != 5035420061 {
		t.Fatalf("candidate = %d, want 5035420061", got)
	}
	var asked Comment
	for _, c := range thread {
		if c.ID == 5035401657 {
			asked = c
		}
	}
	if !res.Candidate.CreatedAt.After(asked.CreatedAt) {
		t.Errorf("candidate created %v, want after the asking comment's %v", res.Candidate.CreatedAt, asked.CreatedAt)
	}
	for _, id := range []int64{5034343819, 5035401657} {
		if got := res.Refused[id]; got != RefusedNotAfterAsked {
			t.Errorf("Refused[%d] = %q, want %q", id, got, RefusedNotAfterAsked)
		}
	}

	f5 := SettlementCandidate(CandidateInput{Thread: thread, Asked: pr877F5Root, DeliveryRefs: pr877DeliveryRefs, Linked: map[int64]bool{5035401657: true}})
	if got := candidateID(f5); got != 5034343819 {
		t.Errorf("F-5 candidate = %d, want 5034343819", got)
	}
	if got := f5.Refused[5035401657]; got != RefusedLinked {
		t.Errorf("F-5 Refused[5035401657] = %q, want %q", got, RefusedLinked)
	}
}

func TestCandidate_AskedNotInThreadHasNone(t *testing.T) {
	thread := pr877Thread(t, pr877F5Root)
	for name, in := range map[string]CandidateInput{
		"asked elsewhere": {Thread: thread, Asked: pr877F1Root},
		"asked zero":      {Thread: thread, Asked: 0},
		"empty thread":    {Asked: pr877F5Root},
	} {
		res := SettlementCandidate(in)
		if res.Candidate != nil || len(res.Refused) != 0 {
			t.Errorf("%s: result = %d/%v, want the zero result", name, candidateID(res), res.Refused)
		}
	}
}

func TestCandidate_TieOnCreatedAtOrdersByInt64ID(t *testing.T) {
	at := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	thread := []Comment{
		{ID: 1000, URL: "u#discussion_r1000", CreatedAt: at.Add(time.Minute), ReplyTo: 1, AuthorType: "User"},
		{ID: 1, URL: "u#discussion_r1", CreatedAt: at, AuthorType: "User"},
		{ID: 999, URL: "u#discussion_r999", CreatedAt: at.Add(time.Minute), ReplyTo: 1, AuthorType: "User"},
	}
	res := SettlementCandidate(CandidateInput{Thread: thread, Asked: 1})
	if got := candidateID(res); got != 999 {
		t.Errorf("candidate = %d, want 999: ids compare as int64, never as strings", got)
	}
	if got := res.Refused[1000]; got != RefusedBehind {
		t.Errorf("Refused[1000] = %q, want %q", got, RefusedBehind)
	}
}

func TestCandidate_BotAuthorExcluded(t *testing.T) {
	at := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	thread := []Comment{
		{ID: 1, URL: "u#discussion_r1", CreatedAt: at, AuthorType: "User"},
		{ID: 2, URL: "u#discussion_r2", CreatedAt: at.Add(time.Minute), ReplyTo: 1, AuthorType: "Bot"},
		{ID: 3, URL: "u#discussion_r3", CreatedAt: at.Add(2 * time.Minute), ReplyTo: 1, AuthorType: "User"},
	}
	res := SettlementCandidate(CandidateInput{Thread: thread, Asked: 1})
	if got := candidateID(res); got != 3 {
		t.Errorf("candidate = %d, want 3", got)
	}
	if got := res.Refused[2]; got != RefusedBotAuthor {
		t.Errorf("Refused[2] = %q, want %q", got, RefusedBotAuthor)
	}
}

func TestCandidate_SignatureLastNonBlankLine(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		signed bool
	}{
		{"lf", "Done.\n[agent: fable-increment]", true},
		{"crlf", "Done.\r\n[agent: fable-increment]\r\n", true},
		{"trailing spaces", "Done.\n[agent: fable-increment] \t", true},
		{"trailing blank lines", "Done.\n[agent: fable-increment]\n\n  \n", true},
		{"not last line", "[agent: fable-increment]\nDone.", false},
		{"uppercase name unrecognised", "Done.\n[agent: Fable-Increment]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasAgentSignature(tc.body); got != tc.signed {
				t.Errorf("HasAgentSignature(%q) = %v, want %v", tc.body, got, tc.signed)
			}
			at := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
			res := SettlementCandidate(CandidateInput{Asked: 1, Thread: []Comment{
				{ID: 1, URL: "u#discussion_r1", CreatedAt: at},
				{ID: 2, URL: "u#discussion_r2", CreatedAt: at.Add(time.Minute), ReplyTo: 1, Body: tc.body},
			}})
			if refused := res.Refused[2] == RefusedAgentSignature; refused != tc.signed {
				t.Errorf("Refused[2] = %q, candidate %d; want refused as signed = %v", res.Refused[2], candidateID(res), tc.signed)
			}
		})
	}
}

func TestCandidate_SetAsideAdvancesCandidate(t *testing.T) {
	res := SettlementCandidate(CandidateInput{Thread: pr877Thread(t, pr877F5Root), Asked: pr877F5Root,
		DeliveryRefs: pr877DeliveryRefs, SetAside: []string{pr877Comment(5034343819)}})
	if got := candidateID(res); got != 5035401657 {
		t.Errorf("candidate = %d, want 5035401657", got)
	}
	if got := res.Refused[5034343819]; got != RefusedSetAside {
		t.Errorf("Refused[5034343819] = %q, want %q", got, RefusedSetAside)
	}
}

func TestCandidate_AfterFloorRefusesAtOrBeforeSettlement(t *testing.T) {
	thread := pr877Thread(t, pr877F1Root)
	var settling Comment
	for _, c := range thread {
		if c.ID == 5040805826 {
			settling = c
		}
	}
	in := CandidateInput{Thread: thread, Asked: pr877F1Root, DeliveryRefs: pr877DeliveryRefs}
	in.After.At, in.After.ID = settling.CreatedAt, settling.ID
	res := SettlementCandidate(in)
	if got := candidateID(res); got != 5041243791 {
		t.Errorf("candidate = %d, want 5041243791, the first reply after the settling comment", got)
	}
	if got := res.Refused[5040805826]; got != RefusedNotAfterSettled {
		t.Errorf("Refused[5040805826] = %q, want %q", got, RefusedNotAfterSettled)
	}
	if got := res.Refused[pr877F1Root]; got != RefusedOpensThread {
		t.Errorf("Refused[%d] = %q, want %q", int64(pr877F1Root), got, RefusedOpensThread)
	}

	early := CandidateInput{Thread: pr877Thread(t, pr877F5Root), Asked: 5035401657, DeliveryRefs: pr877DeliveryRefs}
	early.After.At, early.After.ID = time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC), 1
	res = SettlementCandidate(early)
	if got := res.Refused[5034343819]; got != RefusedNotAfterAsked {
		t.Errorf("a floor before the asking comment: Refused[5034343819] = %q, want %q", got, RefusedNotAfterAsked)
	}
}

func TestFactoryWrite_TopLevelComment(t *testing.T) {
	const url = "https://github.com/stempeck/agentfactory-pro/pull/877#issuecomment-7001"
	plain := Comment{ID: 7001, URL: url, AuthorType: "User", Body: "Keep it as it is."}
	signed := plain
	signed.Body += "\n[agent: supervisor]"
	bot := plain
	bot.AuthorType = "Bot"

	for _, tc := range []struct {
		name   string
		c      Comment
		refs   []string
		linked map[int64]bool
		want   Refusal
	}{
		{"delivery ref", plain, []string{url}, nil, RefusedDeliveryRef},
		{"agent signature", signed, nil, nil, RefusedAgentSignature},
		{"linked", plain, nil, map[int64]bool{7001: true}, RefusedLinked},
		{"bot author", bot, nil, nil, RefusedBotAuthor},
		{"delivery ref before signature", signed, []string{url}, nil, RefusedDeliveryRef},
		{"linked before bot", bot, nil, map[int64]bool{7001: true}, RefusedLinked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := FactoryWrite(tc.c, tc.refs, tc.linked)
			if !ok || got != tc.want {
				t.Errorf("FactoryWrite = %q/%v, want %q/true", got, ok, tc.want)
			}
		})
	}

	if got, ok := FactoryWrite(plain, []string{pr877Comment(5035932536)}, map[int64]bool{1: true}); ok {
		t.Errorf("FactoryWrite of the operator's own comment = %q, want no refusal", got)
	}
}

func TestCandidateLedger_DeliveryRefsIncludeVoided(t *testing.T) {
	voidedRef := pr877Comment(5035932536)
	root := foldReviewRoot(t, "mem-1", foldT0, &PR{Num: 877})
	reopened := mustFold(t, root,
		foldEvent(t, "mem-1", "mem-2", foldAt(1*time.Second), operatorAnswer("a")),
		foldEvent(t, "mem-1", "mem-3", foldAt(2*time.Second), DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodReview, Target: "877", State: DeliveryPosted, Ref: voidedRef}),
		foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), ReopenedEvent{Actor: "operator", Via: "cli", Reason: "wrong"}))
	if reopened.Delivery != nil {
		t.Fatalf("Delivery = %+v, want it voided by the reopen", *reopened.Delivery)
	}
	unknown := Decision{ID: "mem-9", Thread: []ThreadEntry{{EventID: "mem-10", Type: "future-event"}}}
	mail := Decision{ID: "mem-11", Thread: []ThreadEntry{{EventID: "mem-12", Type: EventDelivery, Payload: DeliveryEvent{Method: MethodMail, State: DeliveryDelivered}}}}

	got := LedgerDeliveryRefs([]Decision{reopened, unknown, mail})
	if len(got) != 1 || got[0] != voidedRef {
		t.Errorf("LedgerDeliveryRefs = %v, want only the voided rule-4 ref %q", got, voidedRef)
	}
}

func TestCandidateLedger_LinksOfOtherOpenReviewDecisions(t *testing.T) {
	review := func(id string, status Status, comment int64) Decision {
		return Decision{ID: id, Kind: KindReview, Status: status, PR: &PR{Num: 877, Comment: comment}}
	}
	labelled := mustFold(t, foldReviewRoot(t, "mem-20", foldT0, &PR{Num: 877}, "src:review:877:5"))
	ledger := []Decision{
		review("self", StatusOpen, 1),
		review("open", StatusOpen, 2),
		review("answered", StatusAnswered, 3),
		{ID: "doc", Kind: KindDoc, Status: StatusOpen, PR: &PR{Num: 877, Comment: 4}},
		review("unlinked", StatusOpen, 0),
		{ID: "no-pr", Kind: KindReview, Status: StatusOpen},
		review("rephrasing", StatusRephrasing, 6),
		review("settled", StatusSettled, 7),
		labelled,
	}
	got := LedgerLinks(ledger, "self")
	want := map[int64]bool{2: true, 5: true, 6: true}
	if len(got) != len(want) {
		t.Errorf("LedgerLinks = %v, want %v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Errorf("LedgerLinks = %v, missing %d", got, id)
		}
	}
}

func TestEarliestComment_OrdersAsSettlementCandidateDoes(t *testing.T) {
	at := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		cs   []Comment
		want int
	}{
		{"empty", nil, -1},
		{"single", []Comment{{ID: 7, CreatedAt: at}}, 0},
		{"tie on time orders by int64 id", []Comment{{ID: 1000, CreatedAt: at}, {ID: 999, CreatedAt: at}}, 1},
		{"earlier time beats a smaller id", []Comment{{ID: 5, CreatedAt: at.Add(time.Minute)}, {ID: 9, CreatedAt: at}}, 1},
		{"identical positions keep the first", []Comment{{ID: 3, CreatedAt: at, Body: "first"}, {ID: 3, CreatedAt: at, Body: "second"}}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EarliestComment(tc.cs)
			if tc.want < 0 {
				if got != nil {
					t.Fatalf("EarliestComment = %+v, want nil", *got)
				}
				return
			}
			if got != &tc.cs[tc.want] {
				t.Fatalf("EarliestComment = %+v, want a pointer to element %d (%+v)", got, tc.want, tc.cs[tc.want])
			}
		})
	}
}
