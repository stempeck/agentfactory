package cmd

import (
	"context"
	"fmt"
	"testing"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// dvCrossingStore writes `other` through the inner store just before the verb's own event of type `trigger`, so
// the verb's pre-write read misses it: the answer/withdraw crossing that DD:821-823 says cannot pass silently.
type dvCrossingStore struct {
	issuestore.Store
	trigger string
	other   decision.Payload
	armed   bool
	crossed issuestore.Issue
}

func (c *dvCrossingStore) Create(ctx context.Context, p issuestore.CreateParams) (issuestore.Issue, error) {
	if c.armed && dvHasLabel(p.Labels, "ev:"+c.trigger) {
		c.armed = false
		params, err := dvEventParams(p.Parent, c.other)
		if err != nil {
			return issuestore.Issue{}, err
		}
		if c.crossed, err = c.Store.Create(ctx, params); err != nil {
			return issuestore.Issue{}, err
		}
	}
	return c.Store.Create(ctx, p)
}

func TestDecisionAnswer_WithdrawalCrossingIsReported(t *testing.T) {
	_, _, inner := dvSetup(t)
	cross := &dvCrossingStore{Store: inner, trigger: "answered",
		other: decision.WithdrawnEvent{Actor: "supervisor", Via: "chat", Reason: "the PR closed"}}
	dvInstallStore(t, cross)

	id := dvSeedRoot(t, inner, dvRoot{})
	cross.armed = true
	_, err := execDecision(t, "", "answer", id, "--choice", "a")
	if cross.crossed.ID == "" {
		t.Fatalf("answer never wrote an answered event through the decision store (err = %v)", err)
	}
	want := fmt.Sprintf("decision %s was withdrawn (the PR closed)", id)
	if err == nil || err.Error() != want {
		t.Errorf("answer crossed by a withdrawal: err = %v, want %q", err, want)
	}
	if n := len(dvMailbox(t, inner, "supervisor")); n != 0 {
		t.Errorf("an answer to a withdrawn decision woke the supervisor (%d mail)", n)
	}

	id2 := dvSeedRoot(t, inner, dvRoot{title: "Second crossing"})
	cross.armed = true
	out, err := execDecision(t, "", "answer", id2, "--choice", "a", "--json")
	if err != nil {
		t.Fatalf("crossed answer --json must exit 0, got %v", err)
	}
	env := dvEnvelope(t, out)
	if env.State != decisionStateRefused || env.Reason != fmt.Sprintf("decision %s was withdrawn (the PR closed)", id2) || env.ID != id2 {
		t.Errorf("crossed answer envelope = %+v, want refused with the withdrawn line and id %s", env, id2)
	}
}

func TestDecisionWithdraw_AnswerCrossingIsReported(t *testing.T) {
	_, _, inner := dvSetup(t)
	cross := &dvCrossingStore{Store: inner, trigger: "withdrawn",
		other: decision.AnsweredEvent{Actor: "operator", Via: "web", Choice: "b"}}
	dvInstallStore(t, cross)

	id := dvSeedRoot(t, inner, dvRoot{})
	cross.armed = true
	_, err := execDecision(t, "", "withdraw", id, "--reason", "no longer needed")
	if cross.crossed.ID == "" {
		t.Fatalf("withdraw never wrote a withdrawn event through the decision store (err = %v)", err)
	}
	want := fmt.Sprintf("decision %s was answered (web, %s) while it was being withdrawn; the answer was not delivered", id, dvAt(cross.crossed))
	if err == nil || err.Error() != want {
		t.Errorf("withdraw crossed by an answer: err = %v, want %q", err, want)
	}
	if n := len(dvEvents(t, inner, id, "withdrawn")); n != 1 {
		t.Errorf("withdrawn events = %d, want the verb's one event kept", n)
	}

	id2 := dvSeedRoot(t, inner, dvRoot{title: "Second crossing"})
	cross.armed = true
	out, err := execDecision(t, "", "withdraw", id2, "--reason", "no longer needed", "--json")
	if err != nil {
		t.Fatalf("crossed withdraw --json must exit 0, got %v", err)
	}
	env := dvEnvelope(t, out)
	wantReason := fmt.Sprintf("decision %s was answered (web, %s) while it was being withdrawn; the answer was not delivered", id2, dvAt(cross.crossed))
	if env.State != decisionStateSuperseded || env.Reason != wantReason || env.ID != id2 {
		t.Errorf("crossed withdraw envelope = %+v, want superseded with %q and id %s", env, wantReason, id2)
	}

	plain := dvSeedRoot(t, inner, dvRoot{title: "Uncrossed"})
	if _, err := execDecision(t, "", "withdraw", plain, "--reason", "no longer needed"); err != nil {
		t.Errorf("an uncrossed withdraw must succeed, got %v", err)
	}
}

// The dvSetup fixture of the two tests above never reaches settle's write: its repository is "" (check 4) and
// dvSeedRoot writes no pull request (check 1), so this crossing runs on a filed PR #877 record instead.
func TestDecisionSettle_AnswerCrossingIsSuperseded(t *testing.T) {
	disc := dsePR877(t)
	f := dlSetup(t)
	f.git.origin = dseOrigin
	dp2Seams(t)
	dp2StubPRDiscussion(t, func(string, int) (prDiscussion, error) { return disc, nil })
	spec := dseSpec("Filed question")
	spec.SourceKey = decision.PRSourceKey(dsePR, spec.Description.Question)
	id := f.raise(spec)

	cross := &dvCrossingStore{Store: f.store, trigger: "settled",
		other: decision.AnsweredEvent{Actor: "operator", Via: "cli", Choice: "a"}}
	dvInstallStore(t, cross)
	cross.armed = true
	out, err := execDecision(t, "", "settle", id, "--review", dseURL(dseF5Reply), "--json")
	if err != nil {
		t.Fatalf("settle --json must exit 0, got %v\n%s", err, out)
	}
	if cross.crossed.ID == "" {
		t.Fatalf("settle never wrote a settled event through the decision store (output %s)", out)
	}
	env := dvEnvelope(t, out)
	want := fmt.Sprintf("decision %s was answered (cli, %s) while it was being settled; the answer stands", id, dvAt(cross.crossed))
	if env.State != decisionStateSuperseded || env.Reason != want || env.ID != id {
		t.Errorf("crossed settle envelope = %+v, want superseded with %q and id %s", env, want, id)
	}
	l, _ := f.list("--id", id)
	if it, where, _ := l.find(id); where != "decided" || it.Status != "answered" {
		t.Errorf("after the crossing, %s is in %q with status %q, want decided and answered: the answer stands", id, where, it.Status)
	}
	if n := len(dvEvents(t, f.store, id, string(decision.EventSettled))); n != 1 {
		t.Errorf("settled events = %d, want the verb's one event kept", n)
	}
}

// A settlement written between settle's checks and its own write stands; the verb's is kept as superseded.
func TestDecisionSettle_SettledFirstIsSuperseded(t *testing.T) {
	disc := dsePR877(t)
	f := dlSetup(t)
	f.git.origin = dseOrigin
	dp2Seams(t)
	dp2StubPRDiscussion(t, func(string, int) (prDiscussion, error) { return disc, nil })
	spec := dseSpec("Filed question")
	spec.SourceKey = decision.PRSourceKey(dsePR, spec.Description.Question)
	id := f.raise(spec)

	cross := &dvCrossingStore{Store: f.store, trigger: "settled",
		other: decision.SettledEvent{Actor: "operator", Via: "cli", Ref: dseURL(dseF1Reply), Asked: dseF1Root,
			Text: "Go with b.", Basis: decision.BasisFirstEligibleReply, CommentAt: "2026-12-23T15:02:27Z", PRState: "merged"}}
	dvInstallStore(t, cross)
	cross.armed = true
	out, err := execDecision(t, "", "settle", id, "--review", dseURL(dseF5Reply), "--json")
	if err != nil {
		t.Fatalf("settle --json must exit 0, got %v\n%s", err, out)
	}
	env := dvEnvelope(t, out)
	want := fmt.Sprintf("decision %s was settled first on %s; this settlement is kept as superseded", id, dseURL(dseF1Reply))
	if env.State != decisionStateSuperseded || env.Reason != want || env.ID != id {
		t.Errorf("crossed settle envelope = %+v, want superseded with %q and id %s", env, want, id)
	}
	if n := len(dvEvents(t, f.store, id, string(decision.EventSettled))); n != 2 {
		t.Errorf("settled events = %d, want both kept (the first stands, the verb's is superseded)", n)
	}
}
