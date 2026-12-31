package cmd

import (
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
)

type dssFix struct {
	*dseFix
}

func dssSetup(t *testing.T) *dssFix {
	t.Helper()
	x := dseSetup(t)
	dp2NewRepo(t, x.dlFix)
	return &dssFix{x}
}

func (x *dssFix) filedAt(title string, at time.Time) string {
	x.t.Helper()
	x.at(at)
	return x.filed(title)
}

func (x *dssFix) filedOnPR(title string, pr int, at time.Time) string {
	x.t.Helper()
	x.at(at)
	spec := dseSpec(title)
	spec.Description.PR = &decision.PR{Num: pr}
	spec.SourceKey = decision.PRSourceKey(pr, spec.Description.Question)
	return x.raise(spec)
}

// settledQuietly is a review decision settled on F-5's reply, long enough ago to pass the archive age.
func (x *dssFix) settledQuietly(title string) string {
	x.t.Helper()
	s := x.filedAt(title, dlNow.Add(-16*24*time.Hour))
	x.settledOn(s, dseF5Root, dseF5Reply, "open")
	return s
}

func (x *dssFix) sweep() {
	x.t.Helper()
	x.at(dlNow.Add(-time.Hour))
	dp2SeedCursor(x.t, x.dlFix, dp2Cursor(decision.Cursor{}))
	x.at(dlNow.Add(-30 * time.Minute))
	if out, err := dswSweep(x.t, dp2CursorStdin(x.t, dp2Cursor(decision.Cursor{}))); err != nil {
		x.t.Fatalf("sweep: %v\n%s", err, out)
	}
}

func TestDecisionSweep_SettledReviewKeptWhileItsPRHasAnOpenQuestion(t *testing.T) {
	t.Run("an open review decision on the PR keeps the settled one", func(t *testing.T) {
		x := dssSetup(t)
		u := x.filedAt("U", dlNow.Add(-30*24*time.Hour))
		s := x.settledQuietly("S")
		x.sweep()
		dswAssertOpen(t, x.dlFix, s, "settled root")
		dseRefused(t, "that comment is in decision "+s+"'s thread", u, "--review", dseURL(dseF5Reply))
	})

	t.Run("a rephrasing review decision on the PR keeps the settled one", func(t *testing.T) {
		x := dssSetup(t)
		u := x.filedAt("U", dlNow.Add(-30*24*time.Hour))
		x.ev(u, decision.RephraseRequestedEvent{Actor: "operator", Via: decisionViaCLI, Asked: "too vague", Guidance: "name the file"})
		s := x.settledQuietly("S")
		if l, _ := x.list("--id", u); func() string { it, _, _ := l.find(u); return it.Status }() != "rephrasing" {
			t.Fatalf("fixture: %s is not rephrasing", u)
		}
		x.sweep()
		dswAssertOpen(t, x.dlFix, s, "settled root")
	})

	t.Run("the hold ends once the open question closes", func(t *testing.T) {
		x := dssSetup(t)
		u := x.filedAt("U", dlNow.Add(-30*24*time.Hour))
		s := x.settledQuietly("S")
		x.sweep()
		dswAssertOpen(t, x.dlFix, s, "settled root")
		x.ev(u, decision.WithdrawnEvent{Actor: "operator", Via: decisionViaCLI, Reason: "no longer needed"})
		x.sweep()
		dswAssertClosed(t, x.dlFix, s, dswArchived, "settled root")
	})
}

func TestDecisionSweep_SettledReviewArchivedWhenNothingWaitsOnItsPR(t *testing.T) {
	t.Run("alone", func(t *testing.T) {
		x := dssSetup(t)
		s := x.settledQuietly("S")
		x.sweep()
		dswAssertClosed(t, x.dlFix, s, dswArchived, "settled root")
	})

	t.Run("an open review decision on another PR", func(t *testing.T) {
		x := dssSetup(t)
		x.filedOnPR("U", 878, dlNow.Add(-30*24*time.Hour))
		s := x.settledQuietly("S")
		x.sweep()
		dswAssertClosed(t, x.dlFix, s, dswArchived, "settled root")
	})

	t.Run("a withdrawn review decision on the PR", func(t *testing.T) {
		x := dssSetup(t)
		u := x.filedAt("U", dlNow.Add(-30*24*time.Hour))
		x.ev(u, decision.WithdrawnEvent{Actor: "operator", Via: decisionViaCLI, Reason: "no longer needed"})
		s := x.settledQuietly("S")
		x.sweep()
		dswAssertClosed(t, x.dlFix, s, dswArchived, "settled root")
	})

	t.Run("an answered review decision on the PR", func(t *testing.T) {
		x := dssSetup(t)
		u := x.filedAt("U", dlNow.Add(-30*24*time.Hour))
		x.answer(u, "a")
		s := x.settledQuietly("S")
		x.sweep()
		dswAssertClosed(t, x.dlFix, s, dswArchived, "settled root")
	})
}
