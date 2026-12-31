//go:build !integration

package cmd

import (
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
)

// TestDecisionStatusReaders_PerStatus is R-2's mitigation (DD:619): the list partition, to_deliver, the stale
// pass and archivable each switch on the status, and one of them treating settled as awaiting, as owing a
// delivery or as never archivable would pass every test that reaches it on its own fixture.
func TestDecisionStatusReaders_PerStatus(t *testing.T) {
	f, _ := dibSetup(t)
	f.git.origin = dseOrigin
	stubItemStates(t, func(repo string, num int, source string) (string, error) {
		if num != 900 {
			t.Errorf("ghItemState(%q, %d, %q), want pull request #900 only", repo, num, source)
		}
		return "MERGED", nil
	})
	dp2StubPRDiscussion(t, func(repo string, pr int) (prDiscussion, error) {
		if pr != 900 {
			t.Errorf("ghPRDiscussion(%q, %d), want #900 only", repo, pr)
		}
		return prDiscussion{State: "merged"}, nil
	})

	raise := func(title string) string {
		spec := dlSpec(decision.KindReview, title, "supervisor", decision.Run{}, false)
		spec.Description.PR = &decision.PR{Num: 900}
		return f.raise(spec)
	}
	f.at(dlNow.Add(-15 * 24 * time.Hour))
	ids := map[string]string{
		"open":      raise("Open on merged #900"),
		"answered":  raise("Answered on merged #900"),
		"withdrawn": raise("Withdrawn on merged #900"),
		"settled":   raise("Settled on merged #900"),
	}
	f.answer(ids["answered"], "a")
	f.ev(ids["withdrawn"], decision.WithdrawnEvent{Actor: "operator", Via: decisionViaCLI, Reason: "no longer needed"})
	f.ev(ids["settled"], decision.SettledEvent{Actor: "supervisor", Via: decisionViaChat,
		Ref: "https://github.com/stempeck/agentfactory-pro/pull/900#discussion_r2", Asked: 1, Matched: "a",
		Basis: decision.BasisFirstEligibleReply, CommentAt: "2026-11-16T10:00:00Z", PRState: "merged"})

	l, _ := f.list()
	_, doc := dp2Intake(t, f)

	f.at(dlNow.Add(-time.Hour))
	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{}))
	closes := dp2CloseLog(f)
	f.at(dlNow.Add(-30 * time.Minute))
	if out, err := dswSweep(t, dp2CursorStdin(t, dp2Cursor(decision.Cursor{}))); err != nil {
		t.Fatalf("sweep: %v\n%s", err, out)
	}
	archived := map[string]bool{}
	for _, c := range closes.log() {
		if c.Err == nil && c.Reason == dswArchived {
			archived[c.ID] = true
		}
	}

	for _, row := range []struct {
		status          string
		where           string
		owed, stale, ar bool
	}{
		{"open", "open", false, true, false},
		{"answered", "decided", true, true, false},
		{"withdrawn", "decided", false, false, true},
		{"settled", "decided", false, false, false},
	} {
		t.Run(row.status, func(t *testing.T) {
			id := ids[row.status]
			it, where, _ := l.find(id)
			if where != row.where || it.Status != row.status {
				t.Errorf("list: %s is in %q with status %q, want %q with status %q", id, where, it.Status, row.where, row.status)
			}
			if row.status == "settled" && it.Answer != nil {
				t.Errorf("list: settled %s carries answer %+v, want null: a matched option is not an answer", id, *it.Answer)
			}
			owed := false
			for _, e := range doc.Agents.ToDeliver {
				owed = owed || e.ID == id
			}
			if owed != row.owed {
				t.Errorf("intake agents.to_deliver lists %s = %v, want %v", id, owed, row.owed)
			}
			reason, stale := disStaleReason(doc.Stale, id)
			if stale != row.stale || (stale && reason != "pull request #900 is merged") {
				t.Errorf("intake stale lists %s = %v (%q), want %v with \"pull request #900 is merged\"", id, stale, reason, row.stale)
			}
			if archived[id] != row.ar {
				t.Errorf("sweep archived %s = %v, want %v", id, archived[id], row.ar)
			}
		})
	}

	// T3: the open review question on #900 held the settled one back; once it is withdrawn, settled archives.
	f.ev(ids["open"], decision.WithdrawnEvent{Actor: "operator", Via: decisionViaCLI, Reason: "no longer needed"})
	f.at(dlNow.Add(-20 * time.Minute))
	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{}))
	f.at(dlNow.Add(-10 * time.Minute))
	if out, err := dswSweep(t, dp2CursorStdin(t, dp2Cursor(decision.Cursor{}))); err != nil {
		t.Fatalf("second sweep: %v\n%s", err, out)
	}
	for _, c := range closes.log() {
		if c.Err == nil && c.Reason == dswArchived {
			archived[c.ID] = true
		}
	}
	if !archived[ids["settled"]] {
		t.Errorf("second sweep archived settled %s = false, want true once nothing on #900 waits", ids["settled"])
	}
}

// D21: the watchdog's holding reader is the fifth status switch; a settled blocking decision holds no agent.
func TestDecisionStatusReaders_SettledHoldsNoAgent(t *testing.T) {
	for _, row := range []struct {
		name    string
		settled bool
		holding bool
	}{
		{"open holds its raiser", false, true},
		{"settled holds no one", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := dlSetup(t)
			run := f.formulaRun("alice", "fable-implement", "")
			id := f.raise(dlSpec(decision.KindReview, "Blocking review question", "alice", run, true))
			if row.settled {
				f.ev(id, decision.SettledEvent{Actor: "supervisor", Via: decisionViaChat,
					Ref: "https://github.com/acme/widgets/pull/808#discussion_r2", Asked: 1,
					Basis: decision.BasisFirstEligibleReply, CommentAt: "2026-12-01T10:00:00Z", PRState: "open"})
			}
			if got := decisionAgentHolding(f.root, "alice"); got != row.holding {
				t.Errorf("decisionAgentHolding(alice) = %v, want %v", got, row.holding)
			}
		})
	}
}
