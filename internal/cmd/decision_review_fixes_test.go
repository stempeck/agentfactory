package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// drfLongPRListing is same-repository PRs only, below the listing limit, whose prs items alone do
// not fit the budget: the one shape that forces the prs cut without also marking the listing truncated.
func drfLongPRListing(n int) []openPR {
	prs := make([]openPR, 0, n)
	for i := 1; i <= n; i++ {
		prs = append(prs, openPR{Number: i, HeadRefName: fmt.Sprintf("feat/%04d-%s", i, strings.Repeat("x", 90)),
			UpdatedAt: disT.Add(time.Duration(i) * time.Second)})
	}
	return prs
}

func TestDecisionIntake_MailRefilledAfterFixedSourceCut(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	disNoRepo(t)
	stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
	mails := []string{
		disMail(f, "supervisor", "alice", "Alice asks"),
		disMail(f, "manager", "bob", "Bob asks"),
		disMail(f, "supervisor", "carol", "Carol asks"),
	}
	listing := drfLongPRListing(950)
	if len(listing) >= decisionIntakePRLimit {
		t.Fatalf("fixture has %d PRs; it must stay below the %d limit", len(listing), decisionIntakePRLimit)
	}
	items := make([]dp2PRItem, 0, len(listing))
	for _, pr := range listing {
		items = append(items, dp2PRItem{Number: pr.Number, Head: pr.HeadRefName, UpdatedAt: pr.UpdatedAt.Format(time.RFC3339), Updated: true})
	}
	if b, err := json.Marshal(items); err != nil || len(b) <= 65536 {
		t.Fatalf("fixture prs items encode to %d bytes (err %v); they must exceed the 64 KB budget on their own", len(b), err)
	}
	disPRList(t, listing...)

	out, err := execDecision(t, "", "intake", "--json")
	if err != nil {
		t.Fatalf("af decision intake --json: %v\n%.2000s", err, out)
	}
	if len(out) > 65536 {
		t.Errorf("stdout is %d bytes, want at most 65536", len(out))
	}
	raw := []byte(strings.TrimSpace(out))
	doc := dp2DecodeIntake(t, raw)

	if doc.PRs.State != decision.SourceStateError || !strings.Contains(doc.PRs.Error, "cut by the 64 KB budget") || len(doc.PRs.Items) != 0 {
		t.Errorf("prs state=%q error=%q items=%d, want error naming the 64 KB cut and no items",
			doc.PRs.State, doc.PRs.Error, len(doc.PRs.Items))
	}
	if doc.Mail.State != decision.SourceStateOK || !dimSameSet(disMailIDs(doc.Mail), mails) {
		t.Errorf("mail state=%q items=%v, want ok and all of %v: the prs cut freed the room mail gave up first",
			doc.Mail.State, disMailIDs(doc.Mail), mails)
	}
	if doc.Cursor.Backlog.Mail != 0 {
		t.Errorf("cursor.backlog.mail = %d, want 0", doc.Cursor.Backlog.Mail)
	}
}

func TestDecisionSweep_ThreadsThroughHeldWhenNewestReplyLeavesWindow(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(sec float64) time.Time { return base.Add(time.Duration(sec * float64(time.Second))) }
	stamp := func(ts time.Time) string { return ts.Format("2006-01-02T15:04:05.000000Z") }
	recs := func(ts ...time.Time) []issuestore.Issue {
		out := []issuestore.Issue{}
		for i, ts := range ts {
			out = append(out, issuestore.Issue{ID: fmt.Sprintf("mem-%d", i+1), CreatedAt: ts})
		}
		return out
	}
	// The newest reply at prev was in a thread whose root has since been archived, so only older
	// replies remain readable and intake holds threads_through at prev.
	for _, row := range []struct {
		name    string
		through string
		prev    string
		records []issuestore.Issue
		want    bool
	}{
		{"held at prev while every remaining record is older", stamp(at(5)), stamp(at(5)), recs(at(0)), true},
		{"moved back below prev", stamp(at(0)), stamp(at(5)), recs(at(0)), false},
		{"beyond everything read", stamp(at(6)), stamp(at(5)), recs(at(0), at(5)), false},
		{"newest record truncated to the microsecond", stamp(at(7.5)), stamp(at(5)), recs(at(0), at(7.5).Add(123*time.Nanosecond)), true},
		{"no records, held at prev", stamp(at(5)), stamp(at(5)), recs(), true},
		{"no records, moved past prev", stamp(at(6)), stamp(at(5)), recs(), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := decisionThroughHolds(row.through, row.prev, row.records)
			if err != nil {
				t.Fatalf("decisionThroughHolds(%q, %q): %v", row.through, row.prev, err)
			}
			if got != row.want {
				t.Errorf("decisionThroughHolds(through %q, prev %q, %d records) = %v, want %v",
					row.through, row.prev, len(row.records), got, row.want)
			}
		})
	}
}

func TestDecisionDeliverMail_CoTenantPrefersCreatorWorktree(t *testing.T) {
	d := decision.Decision{RaisedBy: "alice", Run: decision.Run{Instance: "inst-a", Worktree: "wt-a"}}
	r := decisionDeliverRoute{
		tenants: []decisionTenant{
			{Agent: "bob", Worktree: "wt-1", Instance: "inst-b1", RunLive: true},
			{Agent: "bob", Worktree: "wt-2", Instance: "inst-b2", RunLive: true, Creator: true},
			{Agent: "carol", Worktree: "wt-0", Instance: "inst-c", RunLive: true},
		},
		dest: decision.Destination{Method: decision.MethodMail, Target: "bob"},
	}
	if got := decisionCoTenant(d, r); got.Worktree != "wt-2" || got.Instance != "inst-b2" {
		t.Errorf("co-tenant = %s/%s, want bob's creator worktree wt-2/inst-b2 (creator first, as decisionBranchRecipient orders)", got.Worktree, got.Instance)
	}
	r.tenants[1].Creator = false
	if got := decisionCoTenant(d, r); got.Worktree != "wt-1" {
		t.Errorf("co-tenant without a creator = %s, want wt-1 (lowest worktree id)", got.Worktree)
	}
}

// A branches source in error carries text the budget must hold too; reserving it only after the
// other sources were fitted turned a near-full round into a whole-verb failure. Subject lengths are
// swept so some round lands within that text's size of the budget, wherever the mail cut falls.
func TestDecisionIntake_BranchesErrorReservedInBudget(t *testing.T) {
	for n := 990; n < 1030; n++ {
		t.Run(fmt.Sprintf("subject %d bytes", n), func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			disNoRepo(t)
			stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
			for i := 0; i < 30; i++ {
				disMail(f, "supervisor", "alice", fmt.Sprintf("%02d %s", i, strings.Repeat("s", n)))
			}
			disPRList(t, drfLongPRListing(290)...)

			out, err := execDecision(t, "", "intake", "--json")
			if err != nil {
				t.Fatalf("af decision intake --json: %v\n%.400s", err, out)
			}
			if len(out) > 65536 {
				t.Errorf("stdout is %d bytes, want at most 65536", len(out))
			}
			raw := []byte(strings.TrimSpace(out))
			var env struct {
				State  *string `json:"state"`
				Reason string  `json:"reason"`
			}
			if err := json.Unmarshal(raw, &env); err != nil || env.State != nil {
				t.Fatalf("intake printed an envelope (reason %q), want the round document with each source's own state", env.Reason)
			}
			doc := dp2DecodeIntake(t, raw)
			if doc.Branches.State != decision.SourceStateError || doc.Branches.Error == "" {
				t.Errorf("branches state=%q error=%q, want error with its text (no repository)", doc.Branches.State, doc.Branches.Error)
			}
			if doc.Mail.State != decision.SourceStateOK || len(doc.Mail.Items) == 0 {
				t.Errorf("mail state=%q items=%d, want ok with mail listed", doc.Mail.State, len(doc.Mail.Items))
			}
		})
	}
}

// The branches cursor carries backlog counts (the previous record's while branches is in error), and
// their digits must be held in the budget before mail fills it. Large counts and swept subject lengths
// put some round within those digits of the budget.
func TestDecisionIntake_BranchesCursorReservedInBudget(t *testing.T) {
	for n := 990; n < 1390; n++ {
		t.Run(fmt.Sprintf("subject %d bytes", n), func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			disNoRepo(t)
			stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
			dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Backlog: decision.Backlog{Branches: 12345, Bytes: 123456789}}))
			for i := 0; i < 30; i++ {
				disMail(f, "supervisor", "alice", fmt.Sprintf("%02d %s", i, strings.Repeat("s", n)))
			}
			disPRList(t, drfLongPRListing(290)...)

			out, err := execDecision(t, "", "intake", "--json")
			if err != nil {
				t.Fatalf("af decision intake --json: %v\n%.400s", err, out)
			}
			if len(out) > 65536 {
				t.Errorf("stdout is %d bytes, want at most 65536", len(out))
			}
			var env struct {
				State  *string `json:"state"`
				Reason string  `json:"reason"`
			}
			raw := []byte(strings.TrimSpace(out))
			if err := json.Unmarshal(raw, &env); err != nil || env.State != nil {
				t.Fatalf("intake printed an envelope (reason %q), want the round document with each source's own state", env.Reason)
			}
			doc := dp2DecodeIntake(t, raw)
			if doc.Cursor.Backlog.Branches != 12345 || doc.Cursor.Backlog.Bytes != 123456789 {
				t.Errorf("cursor branch backlog = %d/%d, want the previous record's 12345/123456789 while branches is in error",
					doc.Cursor.Backlog.Branches, doc.Cursor.Backlog.Bytes)
			}
		})
	}
}
