package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/worktree"
)

// disT anchors every prs_through and PR updatedAt in this file.
var disT = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// disNoRepo answers every decisionGit call the way git does in a directory that is not a
// repository: a dlSetup root is not one, and the real git would otherwise search the host's
// directories above the temp root.
func disNoRepo(t *testing.T) *dp2GitLog {
	t.Helper()
	dp2StubDefaultBranch(t, "main")
	return dp2FakeGit(t, func(dir string, args []string) (string, int, error) {
		return "", 128, fmt.Errorf("git %s: exit status 128: fatal: not a git repository", strings.Join(args, " "))
	})
}

func disPRList(t *testing.T, prs ...openPR) *dp2Log[dp2OpenPRsCall] {
	t.Helper()
	return dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return prs, nil })
}

type disStateCall struct {
	Repo   string
	Num    int
	Source string
}

func disStates(t *testing.T, fn func(num int) (string, error)) *dp2Log[disStateCall] {
	t.Helper()
	calls := &dp2Log[disStateCall]{}
	stubItemStates(t, func(repo string, num int, source string) (string, error) {
		calls.add(disStateCall{Repo: repo, Num: num, Source: source})
		return fn(num)
	})
	return calls
}

func disMail(f *dlFix, to, from, subject string) string {
	f.t.Helper()
	return seedMailFor(f.t, f.store, to, from, subject, "body of "+subject, issuestore.PriorityNormal)
}

func disBadMeta(f *dlFix) {
	f.t.Helper()
	dir := worktree.WorktreesDir(f.root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wt-Z.meta.json"), []byte("{not json"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func disRaise(f *dlFix, kind decision.Kind, title, raiser string, run decision.Run, branch string, pr int) string {
	f.t.Helper()
	spec := dlSpec(kind, title, raiser, run, false)
	spec.Description.Branch = branch
	if pr != 0 {
		spec.Description.PR = &decision.PR{Num: pr}
	}
	return f.raise(spec)
}

// disKeys is the sorted key set of the object at path in an intake document.
func disKeys(t *testing.T, raw []byte, path ...string) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(dlRawSub(t, json.RawMessage(raw), path...), &m); err != nil {
		t.Fatalf("%v is not an object: %v", path, err)
	}
	return dlKeys(m)
}

// disEachKeys is the sorted key set of every object in the array at path.
func disEachKeys(t *testing.T, raw []byte, path ...string) [][]string {
	t.Helper()
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(dlRawSub(t, json.RawMessage(raw), path...), &items); err != nil {
		t.Fatalf("%v is not an array of objects: %v", path, err)
	}
	out := make([][]string, 0, len(items))
	for _, it := range items {
		out = append(out, dlKeys(it))
	}
	return out
}

func disAssertKeys(t *testing.T, raw []byte, want []string, path ...string) {
	t.Helper()
	if got := disKeys(t, raw, path...); !slices.Equal(got, want) {
		t.Errorf("%v keys = %v, want exactly %v", path, got, want)
	}
}

func disAssertEachKeys(t *testing.T, raw []byte, want []string, path ...string) {
	t.Helper()
	for i, got := range disEachKeys(t, raw, path...) {
		if !slices.Equal(got, want) {
			t.Errorf("%v[%d] keys = %v, want exactly %v", path, i, got, want)
		}
	}
}

func disSortedPRs(items []dp2PRItem) []dp2PRItem {
	out := slices.Clone(items)
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

func disStaleIDs(s dp2IntakeStale) []string {
	ids := make([]string, 0, len(s.Items))
	for _, it := range s.Items {
		ids = append(ids, it.ID)
	}
	sort.Strings(ids)
	return ids
}

func disStaleReason(s dp2IntakeStale, id string) (string, bool) {
	for _, it := range s.Items {
		if it.ID == id {
			return it.Reason, true
		}
	}
	return "", false
}

func disMailIDs(m dp2IntakeMail) []string {
	ids := make([]string, 0, len(m.Items))
	for _, it := range m.Items {
		ids = append(ids, it.ID)
	}
	return ids
}

func disBranch(b dp2IntakeBranches, name string) (dp2BranchItem, bool) {
	for _, it := range b.Items {
		if it.Name == name {
			return it, true
		}
	}
	return dp2BranchItem{}, false
}

func disSorted(ids ...string) []string {
	out := slices.Clone(ids)
	sort.Strings(out)
	return out
}

var (
	disPRsKeysOK    = []string{"items", "replies", "resolved", "state", "truncated", "unlinked"}
	disPRsKeysError = []string{"error", "items", "replies", "resolved", "state", "truncated", "unlinked"}
	disPRItemKeys   = []string{"head", "number", "updated", "updated_at"}
)

func TestDecisionIntake_OpenPRsThroughSeam(t *testing.T) {
	t.Run("one seam call, cross-repository heads dropped, a branch maps to its PRs, newer ones marked", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		dp2EmptyDiscussions(t)
		r := dp2NewRepo(t, f)
		r.branch("feat/a", nil)
		r.branch("feat/b", nil)
		review := disRaise(f, decision.KindReview, "Review thread", "supervisor", decision.Run{}, "", 0)
		prev := disT.Format(time.RFC3339)
		dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{PRsThrough: prev}))
		opens := disPRList(t,
			openPR{Number: 10, HeadRefName: "feat/a", UpdatedAt: disT.Add(-time.Hour)},
			openPR{Number: 11, HeadRefName: "feat/a", UpdatedAt: disT.Add(time.Hour)},
			// The fork PRs are the newest, so a prs_through computed before the drop would show it.
			openPR{Number: 12, HeadRefName: "main", UpdatedAt: disT.Add(4 * time.Hour), IsCrossRepository: true},
			openPR{Number: 13, HeadRefName: "feat/a", UpdatedAt: disT.Add(3 * time.Hour), IsCrossRepository: true},
			openPR{Number: 14, HeadRefName: "feat/b", UpdatedAt: disT},
		)
		states := disStates(t, func(int) (string, error) { return "OPEN", nil })

		raw, doc := dp2Intake(t, f)

		if got := opens.all(); !slices.Equal(got, []dp2OpenPRsCall{{Repo: "acme/widgets", Limit: 1000}}) {
			t.Errorf("ghOpenPRs calls = %+v, want exactly one with (acme/widgets, 1000) (File 3, prs)", got)
		}
		sc := states.all()
		if len(sc) == 0 {
			t.Errorf("ghItemState was never called for decision %s, which records pr.num %d", review, dlReviewPR)
		}
		for _, c := range sc {
			if c.Repo != "acme/widgets" || c.Num != dlReviewPR || c.Source != "pr" {
				t.Errorf("ghItemState(%q, %d, %q), want (acme/widgets, %d, pr): the same repo ghOpenPRs got (m-2.3)", c.Repo, c.Num, c.Source, dlReviewPR)
			}
		}

		if doc.PRs.State != decision.SourceStateOK || doc.PRs.Truncated {
			t.Errorf("prs state=%q truncated=%v error=%q, want ok and not truncated", doc.PRs.State, doc.PRs.Truncated, doc.PRs.Error)
		}
		disAssertKeys(t, raw, disPRsKeysOK, "prs")
		disAssertEachKeys(t, raw, disPRItemKeys, "prs", "items")
		want := []dp2PRItem{
			{Number: 10, Head: "feat/a", UpdatedAt: "2026-12-01T08:00:00Z", Updated: false},
			{Number: 11, Head: "feat/a", UpdatedAt: "2026-12-01T10:00:00Z", Updated: true},
			{Number: 14, Head: "feat/b", UpdatedAt: "2026-12-01T09:00:00Z", Updated: false},
		}
		if got := disSortedPRs(doc.PRs.Items); !slices.Equal(got, want) {
			t.Errorf("prs.items = %+v\nwant %+v\n(cross-repository #12 and #13 dropped, Gotcha 16; updated only when after prs_through %s)", got, want, prev)
		}
		if doc.Cursor.PRsThrough != "2026-12-01T10:00:00Z" {
			t.Errorf("cursor.prs_through = %q, want the newest listed updatedAt 2026-12-01T10:00:00Z (File 3, prs)", doc.Cursor.PRsThrough)
		}
		if doc.Cursor.Sources[decision.SourcePRs] != decision.SourceStateOK {
			t.Errorf("cursor.sources.prs = %q, want ok", doc.Cursor.Sources[decision.SourcePRs])
		}

		if doc.Branches.State != decision.SourceStateOK {
			t.Fatalf("branches state = %q (%s), want ok: the PR-to-branch mapping is read from it", doc.Branches.State, doc.Branches.Error)
		}
		for name, wantPRs := range map[string][]int{"feat/a": {10, 11}, "feat/b": {14}} {
			b, ok := disBranch(doc.Branches, name)
			if !ok {
				t.Errorf("branch %s is not listed (no previous head, so it moved): %+v", name, doc.Branches.Items)
				continue
			}
			got := slices.Clone(b.PRs)
			slices.Sort(got)
			if !slices.Equal(got, wantPRs) {
				t.Errorf("branch %s prs = %v, want %v (a branch maps to a LIST of its same-repository PRs)", name, b.PRs, wantPRs)
			}
		}
		if _, ok := disBranch(doc.Branches, "main"); ok {
			t.Errorf("the default branch main is listed; it is excluded, and fork PR #12's head must not map onto it")
		}
	})

	t.Run("no previous prs_through marks every PR updated", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		disNoRepo(t)
		disPRList(t,
			openPR{Number: 10, HeadRefName: "feat/a", UpdatedAt: disT.Add(-time.Hour)},
			openPR{Number: 11, HeadRefName: "feat/a", UpdatedAt: disT.Add(time.Hour)},
			openPR{Number: 12, HeadRefName: "main", UpdatedAt: disT.Add(4 * time.Hour), IsCrossRepository: true},
		)

		_, doc := dp2Intake(t, f)

		want := []dp2PRItem{
			{Number: 10, Head: "feat/a", UpdatedAt: "2026-12-01T08:00:00Z", Updated: true},
			{Number: 11, Head: "feat/a", UpdatedAt: "2026-12-01T10:00:00Z", Updated: true},
		}
		if got := disSortedPRs(doc.PRs.Items); !slices.Equal(got, want) {
			t.Errorf("prs.items = %+v, want %+v (no previous prs_through, so every PR is updated)", got, want)
		}
		if doc.PRs.State != decision.SourceStateOK || doc.Cursor.PRsThrough != "2026-12-01T10:00:00Z" {
			t.Errorf("prs state=%q prs_through=%q, want ok and 2026-12-01T10:00:00Z", doc.PRs.State, doc.Cursor.PRsThrough)
		}
	})

	t.Run("an origin decisionRepo cannot parse makes prs error without calling gh", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		disNoRepo(t)
		f.git.origin = "https://gitlab.com/acme/widgets.git"
		review := disRaise(f, decision.KindReview, "Review thread", "supervisor", decision.Run{}, "", 0)
		prev := disT.Format(time.RFC3339)
		dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{PRsThrough: prev}))
		opens := disPRList(t)
		states := disStates(t, func(int) (string, error) { return "MERGED", nil })

		raw, doc := dp2Intake(t, f)

		if doc.PRs.State != decision.SourceStateError || doc.PRs.Error == "" {
			t.Errorf("prs state=%q error=%q, want error with a text (RL-19 m-2.3: decisionRepo is \"\")", doc.PRs.State, doc.PRs.Error)
		}
		disAssertKeys(t, raw, disPRsKeysError, "prs")
		if n := len(opens.all()); n != 0 {
			t.Errorf("ghOpenPRs called %d times with no parsable repository, want 0", n)
		}
		if n := len(states.all()); n != 0 {
			t.Errorf("ghItemState called %d times with no parsable repository, want 0 (no PR-based stale candidate)", n)
		}
		if _, stale := disStaleReason(doc.Stale, review); stale {
			t.Errorf("decision %s listed stale with no repository to confirm its PR against", review)
		}
		if doc.Cursor.Sources[decision.SourcePRs] != decision.SourceStateError || doc.Cursor.PRsThrough != prev {
			t.Errorf("cursor sources.prs=%q prs_through=%q, want error and the previous %q (m-2.9)",
				doc.Cursor.Sources[decision.SourcePRs], doc.Cursor.PRsThrough, prev)
		}
	})
}

func TestDecisionIntake_PRListAtLimitIsError(t *testing.T) {
	// Ten same-repository PRs and the rest from forks: the limit is judged on gh's raw count, while
	// what is listed stays far inside the 64 KB budget.
	listing := func(total int) []openPR {
		prs := make([]openPR, 0, total)
		for i := 1; i <= 10; i++ {
			prs = append(prs, openPR{Number: i, HeadRefName: fmt.Sprintf("feat/p%d", i), UpdatedAt: disT.Add(time.Duration(i) * time.Minute)})
		}
		for i := 11; i <= total; i++ {
			prs = append(prs, openPR{Number: 1000 + i, HeadRefName: fmt.Sprintf("fork-%d", i), UpdatedAt: disT, IsCrossRepository: true})
		}
		return prs
	}
	wantItems := func(updated bool) []dp2PRItem {
		var out []dp2PRItem
		for i := 1; i <= 10; i++ {
			out = append(out, dp2PRItem{Number: i, Head: fmt.Sprintf("feat/p%d", i),
				UpdatedAt: disT.Add(time.Duration(i) * time.Minute).Format(time.RFC3339), Updated: updated})
		}
		return out
	}
	prev := disT.Add(-time.Hour).Format(time.RFC3339)

	for _, row := range []struct {
		total     int
		state     string
		truncated bool
		through   string
	}{
		{1000, decision.SourceStateError, true, prev},
		{999, decision.SourceStateOK, false, "2026-12-01T09:10:00Z"},
	} {
		t.Run(fmt.Sprintf("%d open PRs", row.total), func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			disNoRepo(t)
			m := disMail(f, "supervisor", "alice", "Question from alice")
			dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{PRsThrough: prev}))
			opens := disPRList(t, listing(row.total)...)

			raw, doc := dp2Intake(t, f)

			if got := opens.all(); !slices.Equal(got, []dp2OpenPRsCall{{Repo: "acme/widgets", Limit: 1000}}) {
				t.Errorf("ghOpenPRs calls = %+v, want exactly one with (acme/widgets, 1000)", got)
			}
			if doc.PRs.State != row.state || doc.PRs.Truncated != row.truncated {
				t.Errorf("prs state=%q truncated=%v, want %q and %v (File 3, prs: a count equal to the limit is error, marked truncated)",
					doc.PRs.State, doc.PRs.Truncated, row.state, row.truncated)
			}
			if row.state == decision.SourceStateError {
				if doc.PRs.Error == "" {
					t.Errorf("prs is error with no error text")
				}
				disAssertKeys(t, raw, disPRsKeysError, "prs")
			} else {
				disAssertKeys(t, raw, disPRsKeysOK, "prs")
			}
			if got, want := disSortedPRs(doc.PRs.Items), wantItems(true); !slices.Equal(got, want) {
				t.Errorf("prs.items = %+v\nwant %+v\n(at the limit the list is kept, marked truncated)", got, want)
			}
			if doc.Cursor.Sources[decision.SourcePRs] != row.state {
				t.Errorf("cursor.sources.prs = %q, want %q", doc.Cursor.Sources[decision.SourcePRs], row.state)
			}
			if doc.Cursor.PRsThrough != row.through {
				t.Errorf("cursor.prs_through = %q, want %q (m-2.9: a source in error carries the previous value)", doc.Cursor.PRsThrough, row.through)
			}
			if doc.Mail.State != decision.SourceStateOK || !slices.Equal(disMailIDs(doc.Mail), []string{m}) {
				t.Errorf("mail state=%q items=%v, want ok and [%s] whatever prs reads", doc.Mail.State, disMailIDs(doc.Mail), m)
			}
		})
	}
}

func TestDecisionIntake_GhUnauthenticatedPRsErrorMailStillReturned(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	disNoRepo(t)
	prev := disT.Add(-24 * time.Hour).Format(time.RFC3339)
	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{PRsThrough: prev}))
	m1 := disMail(f, "supervisor", "alice", "Alice asks")
	m2 := disMail(f, "manager", "bob", "Bob asks")
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) {
		return nil, errors.New("gh auth status: not logged in")
	})

	raw, doc := dp2Intake(t, f)

	if doc.PRs.State != decision.SourceStateError || !strings.Contains(doc.PRs.Error, "not logged in") {
		t.Errorf("prs state=%q error=%q, want error naming gh's failure", doc.PRs.State, doc.PRs.Error)
	}
	if len(doc.PRs.Items) != 0 {
		t.Errorf("prs.items = %+v, want empty: a source in error lists nothing", doc.PRs.Items)
	}
	disAssertKeys(t, raw, disPRsKeysError, "prs")
	want := []dp2MailItem{
		{ID: m1, From: "alice", To: "supervisor", Subject: "Alice asks"},
		{ID: m2, From: "bob", To: "manager", Subject: "Bob asks"},
	}
	if doc.Mail.State != decision.SourceStateOK || !slices.Equal(doc.Mail.Items, want) {
		t.Errorf("mail state=%q items=%+v, want ok and %+v (a gh failure does not cost the mail)", doc.Mail.State, doc.Mail.Items, want)
	}
	if doc.Cursor.Sources[decision.SourcePRs] != decision.SourceStateError || doc.Cursor.Sources[decision.SourceMail] != decision.SourceStateOK {
		t.Errorf("cursor.sources = %v, want prs error and mail ok", doc.Cursor.Sources)
	}
	if doc.Cursor.PRsThrough != prev {
		t.Errorf("cursor.prs_through = %q, want the previous %q carried forward (m-2.9)", doc.Cursor.PRsThrough, prev)
	}
}

func TestDecisionIntake_StaleConfirmedPerItem(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	dp2EmptyDiscussions(t)
	disNoRepo(t)
	alice := f.formulaRun("alice", "fable-implement", "")
	review := func(title string, pr int) string {
		return disRaise(f, decision.KindReview, title, "supervisor", decision.Run{}, "", pr)
	}

	merged := review("Open, PR merged", 1)
	closed := review("Answered, PR closed", 2)
	f.answer(closed, "a")
	rephrasing := review("Rephrasing, PR open", 3)
	f.ev(rephrasing, decision.RephraseRequestedEvent{Actor: "operator", Via: decisionViaCLI, Asked: "clearer?", Guidance: "say what b costs"})
	failed := review("Failed, PR open but absent from the listing", 4)
	f.answer(failed, "a")
	f.ev(failed, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodReview,
		State: decision.DeliveryFailed, Note: "the review thread is locked"})
	posted := review("Posted, PR merged", 5)
	f.answer(posted, "a")
	f.ev(posted, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodReview,
		State: decision.DeliveryPosted, Ref: "https://github.com/acme/widgets/pull/5#discussion_r1"})
	withdrawn := review("Withdrawn, PR merged", 6)
	f.ev(withdrawn, decision.WithdrawnEvent{Actor: "operator", Via: decisionViaCLI, Reason: "no longer needed"})
	delivered := disRaise(f, decision.KindMail, "Delivered by mail, PR merged", "alice", alice, "", 7)
	f.answer(delivered, "a")
	f.deliverMail(delivered, "alice", f.mailTo("alice"))

	disPRList(t, openPR{Number: 3, HeadRefName: "feat/three", UpdatedAt: disT})
	gh := map[int]string{1: "MERGED", 2: "CLOSED", 3: "OPEN", 4: "OPEN", 5: "MERGED", 6: "MERGED", 7: "MERGED"}
	failing := 0
	failErr := errors.New("gh pr view 4: exit status 1")
	calls := disStates(t, func(num int) (string, error) {
		if num == failing {
			return "", failErr
		}
		return gh[num], nil
	})

	raw, doc := dp2Intake(t, f)

	if doc.Stale.State != decision.SourceStateOK {
		t.Errorf("stale state=%q error=%q, want ok", doc.Stale.State, doc.Stale.Error)
	}
	disAssertKeys(t, raw, []string{"items", "state"}, "stale")
	disAssertEachKeys(t, raw, []string{"id", "reason"}, "stale", "items")
	if got, want := disStaleIDs(doc.Stale), disSorted(merged, closed); !slices.Equal(got, want) {
		t.Errorf("stale ids = %v, want %v: #1 MERGED and #2 CLOSED only; #3/#4 read OPEN, and #4's absence from the listing is no evidence (discrepancy 3)", got, want)
	}
	for id, word := range map[string]string{merged: "merged", closed: "closed"} {
		if reason, ok := disStaleReason(doc.Stale, id); ok && !strings.Contains(strings.ToLower(reason), word) {
			t.Errorf("stale %s reason = %q, want it to name the PR state %s", id, reason, strings.ToUpper(word))
		}
	}
	count := map[int]int{}
	for _, c := range calls.all() {
		count[c.Num]++
		if c.Repo != "acme/widgets" || c.Source != "pr" {
			t.Errorf("ghItemState(%q, %d, %q), want (acme/widgets, n, pr)", c.Repo, c.Num, c.Source)
		}
	}
	if want := map[int]int{1: 1, 2: 1, 4: 1}; !maps.Equal(count, want) {
		t.Errorf("ghItemState calls per PR = %v, want %v: once per open/rephrasing/answered/failed candidate absent from the open listing; "+
			"never for #3, which the listing proves open, nor for posted #5, withdrawn #6 or delivered #7 (File 3, stale)", count, want)
	}

	failing = 4
	_, doc = dp2Intake(t, f)

	if want := "could not read pull request #4: " + failErr.Error(); doc.Stale.State != decision.SourceStateError || doc.Stale.Error != want {
		t.Errorf("one failing ghItemState: stale state=%q error=%q, want error %q", doc.Stale.State, doc.Stale.Error, want)
	}
	if got, want := disStaleIDs(doc.Stale), disSorted(merged, closed); !slices.Equal(got, want) {
		t.Errorf("one failing ghItemState: stale ids = %v, want the confirmed %v still listed: one unreadable PR does not hide the others", got, want)
	}
}

// disPolled is the sorted list of pull request numbers ghItemState was asked about.
func disPolled(calls *dp2Log[disStateCall]) []int {
	var nums []int
	for _, c := range calls.all() {
		nums = append(nums, c.Num)
	}
	slices.Sort(nums)
	return nums
}

func TestDecisionIntake_StaleCallsDoNotGrowWithDecisions(t *testing.T) {
	absent := map[int]string{9001: "MERGED", 9002: "CLOSED", 9003: "OPEN"}
	calls := map[int]int{}
	for _, n := range []int{5, 40} {
		t.Run(fmt.Sprintf("%d decisions on listed pull requests", n), func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			dp2EmptyDiscussions(t)
			disNoRepo(t)
			listing := make([]openPR, 0, n)
			for i := 1; i <= n; i++ {
				disRaise(f, decision.KindReview, fmt.Sprintf("Review %02d", i), "supervisor", decision.Run{}, "", i)
				listing = append(listing, openPR{Number: i, HeadRefName: fmt.Sprintf("feat/%d", i), UpdatedAt: disT})
			}
			merged := disRaise(f, decision.KindReview, "PR merged", "supervisor", decision.Run{}, "", 9001)
			closed := disRaise(f, decision.KindReview, "PR closed", "supervisor", decision.Run{}, "", 9002)
			disRaise(f, decision.KindReview, "PR open, absent from the listing", "supervisor", decision.Run{}, "", 9003)
			opens := disPRList(t, listing...)
			states := disStates(t, func(num int) (string, error) {
				if s, ok := absent[num]; ok {
					return s, nil
				}
				return "OPEN", nil
			})

			_, doc := dp2Intake(t, f)

			if got, want := disPolled(states), []int{9001, 9002, 9003}; !slices.Equal(got, want) {
				t.Errorf("ghItemState polled %v, want only %v: a pull request in the round's open listing is open, "+
					"and only one the listing does not hold needs its own call", got, want)
			}
			if got, want := disStaleIDs(doc.Stale), disSorted(merged, closed); doc.Stale.State != decision.SourceStateOK || !slices.Equal(got, want) {
				t.Errorf("stale state=%q ids=%v, want ok and %v: #9001 merged and #9002 closed; #9003 reads OPEN, so its absence from the listing is no evidence",
					doc.Stale.State, got, want)
			}
			calls[n] = len(opens.all()) + len(states.all())
		})
	}
	if len(calls) == 2 && calls[5] != calls[40] {
		t.Errorf("gh calls per round grew with the decisions: 5 → %d, 40 → %d; want a count that does not depend on how many decisions carry a listed pull request",
			calls[5], calls[40])
	}
}

func TestDecisionIntake_StaleOpenListingIsPositiveEvidenceOnly(t *testing.T) {
	setup := func(t *testing.T, prs ...int) (*dlFix, map[int]string) {
		t.Helper()
		f := dlSetup(t)
		dp2Seams(t)
		dp2EmptyDiscussions(t)
		disNoRepo(t)
		ids := map[int]string{}
		for _, pr := range prs {
			ids[pr] = disRaise(f, decision.KindReview, fmt.Sprintf("On pull request #%d", pr), "supervisor", decision.Run{}, "", pr)
		}
		return f, ids
	}
	gh := func(num int) (string, error) {
		if num == 9001 {
			return "MERGED", nil
		}
		return "OPEN", nil
	}

	t.Run("a fork's pull request in the listing is open without a call", func(t *testing.T) {
		f, ids := setup(t, 77, 9001)
		disPRList(t,
			openPR{Number: 77, HeadRefName: "main", UpdatedAt: disT, IsCrossRepository: true},
			openPR{Number: 10, HeadRefName: "feat/a", UpdatedAt: disT})
		states := disStates(t, gh)

		_, doc := dp2Intake(t, f)

		if got, want := disPolled(states), []int{9001}; !slices.Equal(got, want) {
			t.Errorf("ghItemState polled %v, want %v: the open set is the unfiltered listing, cross-repository rows included", got, want)
		}
		if got, want := disStaleIDs(doc.Stale), []string{ids[9001]}; !slices.Equal(got, want) {
			t.Errorf("stale ids = %v, want %v", got, want)
		}
	})

	t.Run("presence in a truncated listing is still evidence of open", func(t *testing.T) {
		f, ids := setup(t, 5, 9001, 9003)
		listing := []openPR{{Number: 5, HeadRefName: "feat/5", UpdatedAt: disT}}
		for i := 1; len(listing) < decisionIntakePRLimit; i++ {
			listing = append(listing, openPR{Number: 2000 + i, HeadRefName: fmt.Sprintf("fork-%d", i), UpdatedAt: disT, IsCrossRepository: true})
		}
		disPRList(t, listing...)
		states := disStates(t, gh)

		_, doc := dp2Intake(t, f)

		if !doc.PRs.Truncated {
			t.Fatalf("fixture: prs truncated = false with %d listed, want the listing at its limit", len(listing))
		}
		if got, want := disPolled(states), []int{9001, 9003}; !slices.Equal(got, want) {
			t.Errorf("ghItemState polled %v, want %v: #5 is in the listing, and a truncated listing still lists only open pull requests; "+
				"#9001 and #9003 are absent, and absence is never evidence", got, want)
		}
		if got, want := disStaleIDs(doc.Stale), []string{ids[9001]}; !slices.Equal(got, want) {
			t.Errorf("stale ids = %v, want %v", got, want)
		}
	})

	t.Run("an unread listing is no evidence: every pull request is checked", func(t *testing.T) {
		f, ids := setup(t, 5, 9001)
		dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return nil, errors.New("gh pr list: HTTP 502") })
		states := disStates(t, gh)

		_, doc := dp2Intake(t, f)

		if got, want := disPolled(states), []int{5, 9001}; !slices.Equal(got, want) {
			t.Errorf("ghItemState polled %v, want %v: with no listing, each pull request is confirmed on its own", got, want)
		}
		if got, want := disStaleIDs(doc.Stale), []string{ids[9001]}; !slices.Equal(got, want) {
			t.Errorf("stale ids = %v, want %v", got, want)
		}
	})

	t.Run("an undecodable sweep record: absent pull requests are still checked", func(t *testing.T) {
		f, ids := setup(t, 5, 9001, 9003)
		bad, err := decision.SweepParams(decision.SweepRecord{})
		if err != nil {
			t.Fatal(err)
		}
		bad.Description = "{not json"
		f.create(bad)
		disPRList(t, openPR{Number: 5, HeadRefName: "feat/5", UpdatedAt: disT})
		states := disStates(t, gh)

		_, doc := dp2Intake(t, f)

		if doc.PRs.State != decision.SourceStateError {
			t.Fatalf("fixture: prs state = %q, want error from the undecodable sweep record", doc.PRs.State)
		}
		polled := disPolled(states)
		for _, pr := range []int{9001, 9003} {
			if !slices.Contains(polled, pr) {
				t.Errorf("ghItemState polled %v, want #%d among them: it is absent from the listing", polled, pr)
			}
		}
		if got, want := disStaleIDs(doc.Stale), []string{ids[9001]}; !slices.Equal(got, want) {
			t.Errorf("stale ids = %v, want %v", got, want)
		}
	})
}

func TestDecisionIntake_AgentsSourceAndToDeliver(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	disNoRepo(t)
	disPRList(t)
	disStates(t, func(int) (string, error) { return "OPEN", nil })
	f.fake.present[session.SessionName("alice")] = true

	f.worktree("wt-a", "alice", "feat/a")
	f.tenant("alice", "wt-a", "wt-a")
	aliceRun := f.formulaRun("alice", "fable-implement", "wt-a")
	bobEnded := f.formulaRun("bob", "fable-implement", "")
	f.close(bobEnded.Instance, config.CloseReasonResetSling)
	carolEnded := f.formulaRun("carol", "fable-implement", "")
	f.close(carolEnded.Instance, config.CloseReasonResetSling)
	f.worktree("wt-x", "bob", "feat/x")
	f.tenant("bob", "wt-x", "wt-x")
	bobX := f.formulaRun("bob", "fable-implement", "wt-x")

	openAlice := disRaise(f, decision.KindMail, "Alice holds", "alice", aliceRun, "feat/a", 0)
	openBob := disRaise(f, decision.KindMail, "Bob's run ended", "bob", bobEnded, "", 0)

	answered := func(kind decision.Kind, title, raiser string, run decision.Run, branch, choice string) string {
		id := disRaise(f, kind, title, raiser, run, branch, 0)
		f.answer(id, choice)
		return id
	}
	noDelivery := answered(decision.KindMail, "No delivery yet", "alice", aliceRun, "", "a")
	recFailed := answered(decision.KindMail, "Recorded failed", "alice", aliceRun, "", "a")
	f.ev(recFailed, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodMail,
		Target: "alice", State: decision.DeliveryFailed, Note: "nothing can receive it"})
	derFailed := answered(decision.KindMail, "Answer mail reset-closed", "alice", aliceRun, "", "a")
	resetMail := f.mailTo("alice")
	f.deliverMail(derFailed, "alice", resetMail)
	f.close(resetMail, config.CloseReasonResetSling)
	delivered := answered(decision.KindMail, "Delivered to a current raiser", "alice", aliceRun, "", "a")
	f.deliverMail(delivered, "alice", f.mailTo("alice"))
	written := answered(decision.KindDoc, "Written", "alice", aliceRun, "", "a")
	f.ev(written, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodDoc,
		Target: dlDocFile, State: decision.DeliveryWritten, Ref: "0123abcd0123abcd0123abcd0123abcd0123abcd"})
	gateRun := aliceRun
	gateRun.Formula = "web-design"
	gate := answered(decision.KindGate, "Gate form", "alice", gateRun, "", "approve")
	rule5 := answered(decision.KindMail, "Nobody waits", "bob", bobEnded, "", "a")
	review := answered(decision.KindReview, "Review thread", "supervisor", decision.Run{}, "", "a")

	twoBPending := answered(decision.KindDoc, "2b, not mailed yet", "carol", carolEnded, "feat/x", "a")
	bobXRun := &decision.Run{Instance: bobX.Instance, Step: bobX.Step, Worktree: "wt-x", Formula: "fable-implement"}
	mail2b := func(id string) string {
		m := f.mailTo("bob")
		f.ev(id, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodMail,
			Target: "bob", State: decision.DeliveryDelivered, Ref: m, Rule: "2b", Run: bobXRun})
		return m
	}
	twoBMailed := answered(decision.KindDoc, "2b, mailed to the co-tenant", "carol", carolEnded, "feat/x", "a")
	mail2b(twoBMailed)
	twoBAck := answered(decision.KindDoc, "2b, mailed and acknowledged", "carol", carolEnded, "feat/x", "a")
	f.close(mail2b(twoBAck), "")

	want := map[string]dp2ToDeliver{
		noDelivery:  {Rule: "2", Method: decision.MethodMail, Target: "alice"},
		recFailed:   {Rule: "2", Method: decision.MethodMail, Target: "alice", Delivery: decision.DeliveryFailed},
		derFailed:   {Rule: "2", Method: decision.MethodMail, Target: "alice", Delivery: decision.DeliveryFailed},
		gate:        {Rule: "1", Method: decision.MethodGate, Target: dlGateForm, File: dlGateForm},
		rule5:       {Rule: "5", Method: decision.MethodMail, Target: ""},
		review:      {Rule: "4", Method: decision.MethodReview, Target: "808"},
		twoBPending: {Rule: "2b", Method: decision.MethodMail, Target: "bob", File: dlDocFile, Section: dlDocSection},
	}
	names := map[string]string{noDelivery: "no delivery", recFailed: "recorded failed", derFailed: "derived failed",
		delivered: "delivered to a current raiser", written: "written", gate: "GATE under rule 1", rule5: "rule 5",
		review: "rule 4", twoBPending: "2b not mailed", twoBMailed: "2b mailed, recipient current",
		twoBAck: "2b acknowledged, recipient current", openAlice: "open (alice)", openBob: "open (bob)"}

	check := func(round string) {
		t.Helper()
		raw, doc := dp2Intake(t, f)
		if doc.Agents.State != decision.SourceStateOK {
			t.Fatalf("%s: agents state=%q error=%q, want ok", round, doc.Agents.State, doc.Agents.Error)
		}
		disAssertKeys(t, raw, []string{"decisions", "state", "to_deliver"}, "agents")
		disAssertEachKeys(t, raw, []string{"delivery", "file", "id", "method", "rule", "section", "target"}, "agents", "to_deliver")
		got := map[string]dp2ToDeliver{}
		for _, e := range doc.Agents.ToDeliver {
			if _, dup := got[e.ID]; dup {
				t.Errorf("%s: %s (%s) listed twice in to_deliver", round, e.ID, names[e.ID])
			}
			got[e.ID] = e
		}
		for id, w := range want {
			w.ID = id
			g, ok := got[id]
			if !ok {
				t.Errorf("%s: %s (%s) missing from to_deliver, want %+v", round, id, names[id], w)
				continue
			}
			if g != w {
				t.Errorf("%s: to_deliver %s (%s) = %+v\nwant %+v", round, id, names[id], g, w)
			}
		}
		for id := range got {
			if _, ok := want[id]; !ok {
				t.Errorf("%s: %s (%s) is in to_deliver; it has nothing to do now (M6)", round, id, names[id])
			}
		}

		l, _ := f.list()
		for _, e := range doc.Agents.ToDeliver {
			it := l.mustFind(t, e.ID)
			if it.Destination.Method != e.Method || it.Destination.Target != e.Target ||
				it.Destination.File != e.File || it.Destination.Section != e.Section {
				t.Errorf("%s: to_deliver %s (%s) destination %s/%q/%q/%q, list --json says %s/%q/%q/%q: one helper (Gotcha 26)",
					round, e.ID, names[e.ID], e.Method, e.Target, e.File, e.Section,
					it.Destination.Method, it.Destination.Target, it.Destination.File, it.Destination.Section)
			}
		}

		disAssertEachKeys(t, raw, []string{"agent", "branch_runs", "holding", "id", "run_current", "running", "step"}, "agents", "decisions")
		byID := map[string]dp2AgentDecision{}
		for _, d := range doc.Agents.Decisions {
			byID[d.ID] = d
		}
		if ids := slices.Sorted(maps.Keys(byID)); !slices.Equal(ids, disSorted(openAlice, openBob)) {
			t.Errorf("%s: agents.decisions ids = %v, want exactly the open decisions %v", round, ids, disSorted(openAlice, openBob))
		}
		a := byID[openAlice]
		if a.Agent != "alice" || !a.RunCurrent || !a.Holding || !a.Running || a.Step != aliceRun.Step {
			t.Errorf("%s: alice's open decision = %+v, want agent alice, run_current, holding, running, step %s (File 3, agents)", round, a, aliceRun.Step)
		}
		wantRuns := []dp2BranchRun{{Agent: "alice", Worktree: "wt-a", Instance: aliceRun.Instance, Creator: true, RunLive: true}}
		if !slices.Equal(a.BranchRuns, wantRuns) {
			t.Errorf("%s: alice's branch_runs = %+v, want %+v (decisionBranchTenants on feat/a)", round, a.BranchRuns, wantRuns)
		}
		var decs []map[string]json.RawMessage
		if err := json.Unmarshal(dlRawSub(t, raw, "agents", "decisions"), &decs); err != nil {
			t.Fatalf("%s: agents.decisions: %v", round, err)
		}
		for _, d := range decs {
			var runs []map[string]json.RawMessage
			if err := json.Unmarshal(d["branch_runs"], &runs); err != nil {
				t.Errorf("%s: branch_runs %s is not an array of objects: %v", round, d["branch_runs"], err)
			}
			for _, run := range runs {
				if got, want := dlKeys(run), []string{"agent", "creator", "instance", "run_live", "worktree"}; !slices.Equal(got, want) {
					t.Errorf("%s: branch_runs entry keys = %v, want exactly %v", round, got, want)
				}
			}
		}
		b := byID[openBob]
		if b.Agent != "bob" || b.RunCurrent || b.Holding || b.Running || b.Step != "" || len(b.BranchRuns) != 0 {
			t.Errorf("%s: bob's open decision = %+v, want agent bob, nothing current, holding or running, no step, no branch runs", round, b)
		}
	}

	check("co-tenant run current")

	f.close(bobX.Instance, config.CloseReasonResetSling)
	want[twoBPending] = dp2ToDeliver{Rule: "3", Method: decision.MethodDoc, Target: dlDocFile, File: dlDocFile, Section: dlDocSection}
	want[twoBMailed] = dp2ToDeliver{Rule: "3", Method: decision.MethodDoc, Target: dlDocFile, File: dlDocFile, Section: dlDocSection,
		Delivery: decision.DeliveryFailed}
	want[twoBAck] = dp2ToDeliver{Rule: "3", Method: decision.MethodDoc, Target: dlDocFile, File: dlDocFile, Section: dlDocSection,
		Delivery: decision.DeliveryAcknowledged}
	check("co-tenant run ended")
}

func TestDecisionIntake_ListMetasErrorIsAgentsError(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)
	disPRList(t)
	gone := r.branch("feat/gone", nil)
	r.fetch()
	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: map[string]string{"feat/gone": gone}}))
	r.deleteRemote("feat/gone")

	aliceRun := f.formulaRun("alice", "fable-implement", "")
	disRaise(f, decision.KindMail, "Open on a branch", "alice", aliceRun, "feat/a", 0)
	answeredID := disRaise(f, decision.KindMail, "Answered, no delivery", "alice", aliceRun, "", 0)
	f.answer(answeredID, "a")
	goneDec := disRaise(f, decision.KindDoc, "On a branch that is gone", "supervisor", decision.Run{}, "feat/gone", 0)
	m := disMail(f, "supervisor", "alice", "Alice asks")
	disBadMeta(f)

	raw, doc := dp2Intake(t, f)

	if doc.Agents.State != decision.SourceStateError || doc.Agents.Error == "" {
		t.Errorf("agents state=%q error=%q, want error with a text (Gotcha 17)", doc.Agents.State, doc.Agents.Error)
	}
	for _, key := range []string{"decisions", "to_deliver"} {
		if got := string(dlRawSub(t, raw, "agents", key)); got != "[]" {
			t.Errorf("agents.%s = %s, want [] (an agents error empties decisions and to_deliver)", key, got)
		}
	}
	if doc.Mail.State != decision.SourceStateOK || !slices.Equal(disMailIDs(doc.Mail), []string{m}) {
		t.Errorf("mail state=%q items=%v, want ok and [%s]", doc.Mail.State, disMailIDs(doc.Mail), m)
	}
	if doc.Cursor.Sources[decision.SourceAgents] != decision.SourceStateError || doc.Cursor.Sources[decision.SourceMail] != decision.SourceStateOK {
		t.Errorf("cursor.sources = %v, want agents error and mail ok", doc.Cursor.Sources)
	}
	if reason, stale := disStaleReason(doc.Stale, goneDec); stale {
		t.Errorf("decision %s listed stale (%q) while tenancy is unknown; C3 needs \"no live run\" to be known (RL-19)", goneDec, reason)
	}
}

func TestDecisionIntake_UnpushedBranchWithLiveRunIsNotStale(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)
	disPRList(t)
	kept := r.branch("feat/kept", nil)
	gone := r.branch("feat/gone", nil)
	r.fetch()
	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: map[string]string{"feat/kept": kept, "feat/gone": gone}}))
	r.deleteRemote("feat/gone")

	// Never pushed, so origin has neither branch and r.worktreeOn (which demands one) does not apply;
	// the stubbed live HEAD still agrees with the meta.
	f.worktree("wt-b1", "bob", "af/bob-x1")
	f.git.setHead(f.wtPath("wt-b1"), "af/bob-x1")
	f.tenant("bob", "wt-b1", "wt-b1")
	liveRun := f.formulaRun("bob", "fable-implement", "wt-b1")
	unpushedLive := disRaise(f, decision.KindDoc, "Unpushed, live run", "bob", liveRun, "af/bob-x1", 0)

	f.worktree("wt-b2", "bob", "af/bob-x2")
	f.git.setHead(f.wtPath("wt-b2"), "af/bob-x2")
	f.tenant("bob", "wt-b2", "wt-b2")
	endedRun := f.formulaRun("bob", "fable-implement", "wt-b2")
	f.close(endedRun.Instance, config.CloseReasonResetSling)
	unpushedEnded := disRaise(f, decision.KindDoc, "Unpushed, no live run", "bob", endedRun, "af/bob-x2", 0)

	keptDec := disRaise(f, decision.KindDoc, "On a branch still on origin", "supervisor", decision.Run{}, "feat/kept", 0)
	goneDec := disRaise(f, decision.KindDoc, "On a branch seen, then deleted", "supervisor", decision.Run{}, "feat/gone", 0)

	_, doc := dp2Intake(t, f)

	if doc.Branches.State != decision.SourceStateOK {
		t.Errorf("branches state=%q (%s), want ok: the pruning fetch succeeded", doc.Branches.State, doc.Branches.Error)
	}
	if got := disStaleIDs(doc.Stale); !slices.Equal(got, []string{goneDec}) {
		t.Errorf("stale ids = %v, want exactly [%s] (the seen-then-deleted control); never-pushed %s (live run) and %s (no live run) and kept %s are not stale (C3)",
			got, goneDec, unpushedLive, unpushedEnded, keptDec)
	}
	if reason, ok := disStaleReason(doc.Stale, goneDec); ok && !strings.Contains(reason, "feat/gone") {
		t.Errorf("stale %s reason = %q, want it to name feat/gone (File 3, stale)", goneDec, reason)
	}
}

func TestDecisionIntake_BranchSeenThenDeletedIsStale(t *testing.T) {
	seed := func(t *testing.T, beforeDelete func(f *dlFix, r *dp2Repo)) (*dlFix, *dp2Repo, string) {
		t.Helper()
		f := dlSetup(t)
		dp2Seams(t)
		r := dp2NewRepo(t, f)
		disPRList(t)
		gone := r.branch("feat/gone", nil)
		r.fetch()
		dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: map[string]string{"feat/gone": gone}}))
		id := disRaise(f, decision.KindDoc, "On feat/gone", "supervisor", decision.Run{}, "feat/gone", 0)
		if beforeDelete != nil {
			beforeDelete(f, r)
		}
		r.deleteRemote("feat/gone")
		return f, r, id
	}

	t.Run("a seen, fetched, absent, no live run: stale naming the branch", func(t *testing.T) {
		f, _, id := seed(t, nil)
		_, doc := dp2Intake(t, f)
		if doc.Branches.State != decision.SourceStateOK || doc.Stale.State != decision.SourceStateOK {
			t.Errorf("branches=%q stale=%q, want both ok", doc.Branches.State, doc.Stale.State)
		}
		reason, ok := disStaleReason(doc.Stale, id)
		if !ok {
			t.Fatalf("decision %s is not stale; feat/gone was in the previous heads, the fetch succeeded, it is gone and no run is live on it (RL-19 C3)\nstale = %+v", id, doc.Stale)
		}
		if !strings.Contains(reason, "feat/gone") {
			t.Errorf("stale reason = %q, want it to name feat/gone (File 3, stale)", reason)
		}
	})

	t.Run("b a live run on the branch: not stale", func(t *testing.T) {
		f, _, id := seed(t, func(f *dlFix, r *dp2Repo) {
			r.worktreeOn("wt-g", "bob", "feat/gone")
			f.tenant("bob", "wt-g", "wt-g")
			f.formulaRun("bob", "fable-implement", "wt-g")
		})
		_, doc := dp2Intake(t, f)
		if doc.Branches.State != decision.SourceStateOK {
			t.Errorf("branches state=%q (%s), want ok", doc.Branches.State, doc.Branches.Error)
		}
		if reason, stale := disStaleReason(doc.Stale, id); stale {
			t.Errorf("decision %s listed stale (%q) while bob's run is live on feat/gone (C3 condition 3)", id, reason)
		}
	})

	t.Run("c origin unreachable: branches error, no candidate", func(t *testing.T) {
		f, r, id := seed(t, nil)
		if err := os.Rename(r.origin, r.origin+".unreachable"); err != nil {
			t.Fatal(err)
		}
		_, doc := dp2Intake(t, f)
		if doc.Branches.State != decision.SourceStateError || doc.Cursor.Sources[decision.SourceBranches] != decision.SourceStateError {
			t.Errorf("branches state=%q, cursor.sources.branches=%q, want both error (the fetch failed)",
				doc.Branches.State, doc.Cursor.Sources[decision.SourceBranches])
		}
		if reason, stale := disStaleReason(doc.Stale, id); stale {
			t.Errorf("decision %s listed stale (%q) though the fetch failed (C3 condition 2)", id, reason)
		}
	})

	t.Run("d tenancy unknown: no candidate", func(t *testing.T) {
		f, _, id := seed(t, nil)
		disBadMeta(f)
		_, doc := dp2Intake(t, f)
		if doc.Agents.State != decision.SourceStateError {
			t.Errorf("agents state=%q, want error (unreadable meta)", doc.Agents.State)
		}
		if doc.Branches.State != decision.SourceStateOK {
			t.Errorf("branches state=%q (%s), want ok: only tenancy is unknown", doc.Branches.State, doc.Branches.Error)
		}
		if reason, stale := disStaleReason(doc.Stale, id); stale {
			t.Errorf("decision %s listed stale (%q) while tenancy is unknown (C3 condition 3)", id, reason)
		}
	})
}

// TestDecisionIntake_ContractRefusals pins that a bare intake is refused with one line and that the
// data document's top level is exactly the six sources, with no state and no v.
func TestDecisionIntake_ContractRefusals(t *testing.T) {
	dlSetup(t)
	dp2Seams(t)
	disNoRepo(t)
	disPRList(t)

	const want = "af decision intake needs --json, --outline <branch> <path> or --section <branch> <path> <n>"
	out, err := execDecision(t, "", "intake")
	if err == nil || err.Error() != want {
		t.Errorf("bare `af decision intake`: err = %v, want exactly %q (exit non-zero)", err, want)
	}
	if strings.TrimSpace(out) != "" {
		t.Errorf("bare `af decision intake` wrote %q; the refusal is the one error line and nothing else", out)
	}

	out, err = execDecision(t, "", "intake", "--json")
	if err != nil {
		t.Fatalf("af decision intake --json: %v\n%s", err, out)
	}
	_, keys := dp2JSON[map[string]json.RawMessage](t, out)
	for _, k := range []string{"state", "v"} {
		if slices.Contains(keys, k) {
			t.Errorf("the intake data document has a top-level %q key; it keeps exactly the six sources", k)
		}
	}
	if !slices.Equal(keys, dp2IntakeTopKeys) {
		t.Errorf("intake top-level keys = %v, want exactly %v (File 3)", keys, dp2IntakeTopKeys)
	}
}
