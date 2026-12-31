package cmd

import (
	"slices"
	"testing"

	"github.com/stempeck/agentfactory/internal/decision"
)

func dseLink(t *testing.T, x *dseFix, id string) int64 {
	t.Helper()
	l, _ := x.list("--id", id)
	it, where, _ := l.find(id)
	if where == "" {
		t.Fatalf("list has no %s", id)
	}
	if it.PR == nil {
		return 0
	}
	return it.PR.Comment
}

func TestDecisionSettle_UndoingAnUnlinkedSettlementUntiesItsThread(t *testing.T) {
	t.Run("a set-aside returns the decision to the unlinked candidates", func(t *testing.T) {
		x := dseSetup(t)
		d1 := x.filed("D1")
		d2 := x.filed("D2")
		dseOK(t, d1, "--review", dseURL(dseF5Reply))
		out, err := execDecision(t, "", "settle", d1, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "not the answer")
		if err != nil {
			t.Fatalf("settle --set-aside: %v\n%s", err, out)
		}
		if got, want := dvLines(out), []string{d1, "next reply to read: " + dseURL(5034264175)}; !slices.Equal(got, want) {
			t.Errorf("settle --set-aside printed %q, want %q", got, want)
		}
		if got := dseLink(t, x, d1); got != 0 {
			t.Errorf("list pr.comment of %s = %d, want 0 once its only settlement is set aside", d1, got)
		}
		dseOK(t, d2, "--review", dseURL(dseF5Reply))
	})

	t.Run("a set-aside decision may settle in another thread", func(t *testing.T) {
		x := dseSetup(t)
		d1 := x.filed("D1")
		dseOK(t, d1, "--review", dseURL(dseF5Reply))
		dseOK(t, d1, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "not the answer")
		dseOK(t, d1, "--review", dseURL(dseF1Reply))
		if got := dseLink(t, x, d1); got != dseF1Root {
			t.Errorf("list pr.comment of %s = %d, want %d, the thread of its standing settlement", d1, got, dseF1Root)
		}
	})

	t.Run("a reopen unties the thread too", func(t *testing.T) {
		x := dseSetup(t)
		d1 := x.filed("D1")
		d2 := x.filed("D2")
		dseOK(t, d1, "--review", dseURL(dseF5Reply))
		if out, err := execDecision(t, "", "reopen", d1, "--reason", "that reply was not the answer", "--json"); err != nil {
			t.Fatalf("reopen --json: %v\n%s", err, out)
		}
		dseOK(t, d1, "--review", dseURL(dseF1Reply))
		dseOK(t, d2, "--review", dseURL(dseF5Reply))
	})

	t.Run("a re-settled decision owns its new thread, so its reply settles nothing else", func(t *testing.T) {
		x := dseSetup(t)
		d1 := x.filed("D1")
		d2 := x.filed("D2")
		x.settledOn(d1, dseF5Root, dseF5Reply, "merged")
		x.ev(d1, decision.SetAsideEvent{Actor: "supervisor", Via: decisionViaChat, Refs: []string{dseURL(dseF5Reply)}, Reason: "not the answer"})
		x.settledOn(d1, dseF1Root, dseF1Reply, "merged")
		if got := dseLink(t, x, d1); got != dseF1Root {
			t.Errorf("list pr.comment of %s = %d, want %d", d1, got, dseF1Root)
		}
		dseRefused(t, "that comment is in decision "+d1+"'s thread", d2, "--review", dseURL(dseF1Reply))
	})

	t.Run("a linked decision keeps its thread after a set-aside", func(t *testing.T) {
		x := dseSetup(t)
		id := x.linked("Linked question", dseF5Root)
		dseOK(t, id, "--review", dseURL(dseF5Reply))
		dseOK(t, id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "not the answer")
		if got := dseLink(t, x, id); got != dseF5Root {
			t.Errorf("list pr.comment of %s = %d, want the stored %d", id, got, dseF5Root)
		}
	})
}

// D-9: only a settlement records the pull request's state; every other decision reads the constant "open".
func TestDecisionList_NonSettledReviewDecisionOnMergedPRReadsOpen(t *testing.T) {
	x := dseSetup(t)
	id := x.filed("Filed question")
	dseOK(t, id, "--review", dseURL(dseF5Reply))
	state := func() string {
		l, _ := x.list("--id", id)
		it, _, _ := l.find(id)
		if it.PR == nil {
			return ""
		}
		return it.PR.State
	}
	if got := state(); got != "merged" {
		t.Errorf("settled pr.state = %q, want the state the settlement read, merged", got)
	}
	dseOK(t, id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "not the answer")
	if got := state(); got != "open" {
		t.Errorf("set-aside pr.state = %q, want the constant open", got)
	}
}
