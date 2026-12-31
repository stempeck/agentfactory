package cmd

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stempeck/agentfactory/internal/decision"
)

// The review keys of DD:788: a review thread is keyed by its thread id, a pull-request question without one by
// the hash of its normalised first line (RL-11). 22bdad517fc7 is `printf '%s' 'rename the flag?' | sha1sum`.
const (
	dtrQuestion  = "Rename the  FLAG?\nsecond line"
	dtrPRLabel   = "src:pr:808:22bdad517fc7"
	dtrDigitLine = "thread_id must be the review comment's numeric id"
)

type dtrFix struct {
	*dlFix
	comments *dp2Log[dp2CommentCall]
	answer   func(url string) (int, error)
}

// dtrSetup tracks as the supervisor against origin acme/widgets, so the link confirmation is reached; under
// dvSetup the repository is "" and every track would be unconfirmed.
func dtrSetup(t *testing.T) *dtrFix {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	x := &dtrFix{dlFix: f, answer: func(string) (int, error) { return dlReviewPR, nil }}
	x.comments = dp2StubCommentPR(t, func(_, url string) (int, error) { return x.answer(url) })
	dvAsSupervisor(t, f.root, f.fake, 1)
	return x
}

func dtrInput(t *testing.T, question, threadID string, comment int64) string {
	t.Helper()
	pr := map[string]any{"num": dlReviewPR}
	if comment != 0 {
		pr["comment"] = comment
	}
	in := map[string]any{
		"kind":      "review",
		"title":     "Flag name",
		"question":  question,
		"options":   dvOptionsJSON("a", "b"),
		"source":    map[string]any{"label": "review"},
		"raised_by": "reviewer",
		"pr":        pr,
		"branch":    "feat/flag",
	}
	if threadID != "" {
		in["thread_id"] = threadID
	}
	return dvJSON(t, in)
}

func (x *dtrFix) track(t *testing.T, threadID string, comment int64) ([]string, error) {
	t.Helper()
	out, err := execDecision(t, dtrInput(t, dtrQuestion, threadID, comment), "track")
	return dvLines(out), err
}

func (x *dtrFix) mustTrack(t *testing.T, threadID string, comment int64) []string {
	t.Helper()
	lines, err := x.track(t, threadID, comment)
	if err != nil {
		t.Fatalf("track thread_id %q pr.comment %d: %v", threadID, comment, err)
	}
	return lines
}

func (x *dtrFix) refused(t *testing.T, threadID string, comment int64, want string) {
	t.Helper()
	lines, err := x.track(t, threadID, comment)
	var refusal decisionRefusal
	if err == nil || !errors.As(err, &refusal) || err.Error() != want {
		t.Errorf("track thread_id %q pr.comment %d = %q, %v; want the refusal %q", threadID, comment, lines, err, want)
	}
	if n := len(dvRoots(t, x.store)); n != 0 {
		t.Errorf("a refused track left %d decision root(s), want none", n)
	}
}

func (x *dtrFix) storedComment(t *testing.T, id string) int64 {
	t.Helper()
	pr := dvRootDesc(t, x.store, id).PR
	if pr == nil {
		t.Fatalf("decision %s records no pull request", id)
	}
	return pr.Comment
}

func (x *dtrFix) located(t *testing.T, id string) []decision.LocatedEvent {
	t.Helper()
	var out []decision.LocatedEvent
	for _, ev := range dvEvents(t, x.store, id, string(decision.EventLocated)) {
		var p decision.LocatedEvent
		if err := json.Unmarshal([]byte(ev.Description), &p); err != nil {
			t.Fatalf("located event %s does not decode: %v", ev.ID, err)
		}
		out = append(out, p)
	}
	return out
}

func TestDecisionTrack_ReviewThreadGuards(t *testing.T) {
	t.Run("thread_id not digits", func(t *testing.T) {
		x := dtrSetup(t)
		x.refused(t, "PRRT_kwDOabc", 0, dtrDigitLine)
		if n := len(x.comments.all()); n != 0 {
			t.Errorf("ghCommentPR called %d times for a refused thread_id, want 0", n)
		}
	})

	t.Run("not on the named pull request", func(t *testing.T) {
		x := dtrSetup(t)
		x.answer = func(string) (int, error) { return 809, nil }
		x.refused(t, "77", 0, "thread_id 77 is not a review comment on acme/widgets pull request #808")
		if got := x.comments.all(); len(got) != 1 || got[0].URL != "https://github.com/acme/widgets/pull/808#discussion_r77" {
			t.Errorf("ghCommentPR calls = %+v, want one for https://github.com/acme/widgets/pull/808#discussion_r77", got)
		}
	})

	t.Run("same first line with thread_id added adopts", func(t *testing.T) {
		x := dtrSetup(t)
		id := x.mustTrack(t, "", 0)[0]
		lines := x.mustTrack(t, "77", 0)
		if len(lines) < 2 || lines[0] != id || lines[1] != "existing" {
			t.Errorf("re-track with thread_id 77 printed %q, want %s then existing: the record tracked without it is adopted", lines, id)
		}
		if n := len(dvRoots(t, x.store)); n != 1 {
			t.Errorf("decision roots = %d, want 1 (one question, one record)", n)
		}
		loc := x.located(t, id)
		if len(loc) != 1 || loc[0].PR == nil || loc[0].PR.Num != dlReviewPR || loc[0].PR.Comment != 77 {
			t.Errorf("located events of %s = %+v, want exactly one recording pr {808, comment 77}", id, loc)
		}
	})

	t.Run("unconfirmed is keyed src:pr", func(t *testing.T) {
		x := dtrSetup(t)
		x.answer = func(string) (int, error) { return 0, errors.New("gh api: exit status 1") }
		lines := x.mustTrack(t, "77", 0)
		if len(lines) != 2 || lines[1] != "link unconfirmed" {
			t.Fatalf("track printed %q, want the id then link unconfirmed", lines)
		}
		iss, err := x.store.Get(t.Context(), lines[0])
		if err != nil {
			t.Fatal(err)
		}
		if !dvHasLabel(iss.Labels, dtrPRLabel) {
			t.Errorf("root labels = %v, want %s: a src:review:808:77 key would be re-linked by the fold's label derivation", iss.Labels, dtrPRLabel)
		}
		if c := x.storedComment(t, lines[0]); c != 0 {
			t.Errorf("unconfirmed root stores pr.comment %d, want none", c)
		}

		out, err := execDecision(t, dtrInput(t, "Rename the other flag?", "78", 0), "track", "--json")
		if err != nil {
			t.Fatalf("track --json: %v\n%s", err, out)
		}
		if env := dvEnvelope(t, out); env.State != decisionStateOK || env.Reason != "link unconfirmed" {
			t.Errorf("track --json envelope = %+v, want state ok with reason \"link unconfirmed\"", env)
		}
	})

	t.Run("a re-track without comment keeps the link", func(t *testing.T) {
		x := dtrSetup(t)
		id := x.mustTrack(t, "", 77)[0]
		if c := x.storedComment(t, id); c != 77 {
			t.Fatalf("a confirmed track stores pr.comment %d, want 77", c)
		}
		events := len(dvEvents(t, x.store, id, ""))
		lines := x.mustTrack(t, "", 0)
		if len(lines) < 2 || lines[0] != id || lines[1] != "existing" {
			t.Errorf("re-track without a comment printed %q, want %s then existing", lines, id)
		}
		if n := len(dvEvents(t, x.store, id, "")); n != events {
			t.Errorf("re-track without a comment wrote %d event(s), want none: a re-track never clears a link", n-events)
		}
		if n := len(dvRoots(t, x.store)); n != 1 {
			t.Errorf("decision roots = %d, want 1", n)
		}
	})

	t.Run("a twin first line in another thread creates", func(t *testing.T) {
		x := dtrSetup(t)
		first := x.mustTrack(t, "77", 0)[0]
		second := x.mustTrack(t, "78", 0)
		if second[0] == first || (len(second) > 1 && second[1] == "existing") {
			t.Fatalf("track in thread 78 printed %q, want a new record beside %s", second, first)
		}
		if n := len(dvRoots(t, x.store)); n != 2 {
			t.Errorf("decision roots = %d, want 2: two findings with one first line in two threads stay two (DX-9)", n)
		}
		for id, want := range map[string]int64{first: 77, second[0]: 78} {
			if c := x.storedComment(t, id); c != want {
				t.Errorf("decision %s stores pr.comment %d, want %d", id, c, want)
			}
		}
		if n := len(x.comments.all()); n != 2 {
			t.Errorf("ghCommentPR called %d times, want 2: each new link is confirmed", n)
		}
	})

	t.Run("thread_id and pr.comment disagree", func(t *testing.T) {
		x := dtrSetup(t)
		x.refused(t, "77", 78, "thread_id 77 and pr.comment 78 name different comments")
	})

	t.Run("confirms only a new link", func(t *testing.T) {
		x := dtrSetup(t)
		id := x.mustTrack(t, "77", 0)[0]
		for range 2 {
			if lines := x.mustTrack(t, "77", 0); len(lines) < 2 || lines[0] != id || lines[1] != "existing" {
				t.Errorf("repeat track printed %q, want %s then existing", lines, id)
			}
		}
		if n := len(x.comments.all()); n != 1 {
			t.Errorf("ghCommentPR called %d times over three identical tracks, want 1 (DX-31: only a newly written link is confirmed)", n)
		}
	})
}

// D3: a re-track that names no thread cannot merge two threads, so it adopts the linked record of
// its first line instead of opening a second record for one question.
func TestDecisionTrack_RetrackNamingNoThreadAdopts(t *testing.T) {
	x := dtrSetup(t)
	id := x.mustTrack(t, "77", 0)[0]
	events := len(dvEvents(t, x.store, id, ""))
	if lines := x.mustTrack(t, "", 0); len(lines) < 2 || lines[0] != id || lines[1] != "existing" {
		t.Errorf("re-track without thread_id printed %q, want %s then existing", lines, id)
	}
	if n := len(dvRoots(t, x.store)); n != 1 {
		t.Errorf("decision roots = %d, want 1", n)
	}
	if n := len(dvEvents(t, x.store, id, "")); n != events {
		t.Errorf("the adopting re-track wrote %d event(s), want none", n-events)
	}
	if c := x.storedComment(t, id); c != 77 {
		t.Errorf("decision %s stores pr.comment %d after the re-track, want 77", id, c)
	}
}

// D6: a zero, padded or out-of-range id names no comment the label can carry canonically.
func TestDecisionTrack_ThreadIDMustBeCanonical(t *testing.T) {
	for _, id := range []string{"0", "0077", "99999999999999999999"} {
		t.Run(id, func(t *testing.T) {
			x := dtrSetup(t)
			x.refused(t, id, 0, dtrDigitLine)
			if n := len(x.comments.all()); n != 0 {
				t.Errorf("ghCommentPR called %d times for thread_id %q, want 0", n, id)
			}
		})
	}
}
