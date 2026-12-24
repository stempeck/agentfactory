package decision

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

var foldT0 = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func foldAt(d time.Duration) time.Time { return foldT0.Add(d) }

func foldRootDescription() RootDescription {
	return RootDescription{
		Question: "Root question?",
		Options: []Option{
			{Key: "a", Label: "Alpha", Implication: "ships now"},
			{Key: "b", Label: "Beta", Implication: "waits a phase"},
		},
		Excerpt:     "the excerpt",
		Source:      Source{Label: "doc", File: "docs/a.md", Anchor: "root question?"},
		RaisedBy:    "alice",
		Branch:      "b1",
		Blocking:    true,
		Destination: Destination{Method: MethodMail, Target: "alice"},
	}
}

func foldRoot(t *testing.T, id string, at time.Time) issuestore.Issue {
	t.Helper()
	desc := foldRootDescription()
	desc.V = Version
	b, err := json.Marshal(desc)
	if err != nil {
		t.Fatalf("marshal root description: %v", err)
	}
	return issuestore.Issue{
		ID:          id,
		Title:       "Root title",
		Description: string(b),
		Assignee:    Assignee,
		Type:        issuestore.TypeTask,
		Status:      issuestore.StatusOpen,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{LabelDecision, LabelKindPrefix + string(KindDoc), LabelDetectedPrefix + string(DetectedScan), LabelRaisedByPrefix + "alice"},
		CreatedAt:   at,
		UpdatedAt:   at,
	}
}

func foldEvent(t *testing.T, rootID, id string, at time.Time, p Payload) issuestore.Issue {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal %s payload: %v", p.EventType(), err)
	}
	_, via := p.Attribution()
	typ := string(p.EventType())
	return issuestore.Issue{
		ID:          id,
		Parent:      rootID,
		Title:       typ,
		Description: string(b),
		Assignee:    Assignee,
		Type:        issuestore.TypeTask,
		Status:      issuestore.StatusOpen,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{LabelEvent, LabelEventTypePrefix + typ, LabelViaPrefix + via},
		CreatedAt:   at,
		UpdatedAt:   at,
	}
}

func mustFold(t *testing.T, root issuestore.Issue, events ...issuestore.Issue) Decision {
	t.Helper()
	d, err := Fold(root, events)
	if err != nil {
		t.Fatalf("Fold: %v", err)
	}
	return d
}

func threadIDs(d Decision) []string {
	ids := make([]string, 0, len(d.Thread))
	for _, e := range d.Thread {
		ids = append(ids, e.EventID)
	}
	return ids
}

func threadEntry(t *testing.T, d Decision, id string) ThreadEntry {
	t.Helper()
	for _, e := range d.Thread {
		if e.EventID == id {
			return e
		}
	}
	t.Fatalf("thread has no entry %s; thread = %v", id, threadIDs(d))
	return ThreadEntry{}
}

func payloadFields(t *testing.T, p Payload) map[string]any {
	t.Helper()
	if p == nil {
		t.Fatalf("thread entry has a nil payload")
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	return m
}

func operatorAnswer(choice string) AnsweredEvent {
	return AnsweredEvent{Actor: "operator", Via: "cli", Choice: choice, Text: "answer " + choice}
}

func TestFold_EventsSortedByTimeThenID(t *testing.T) {
	root := foldRoot(t, "mem-1", foldT0)
	plusOne := time.FixedZone("UTC+1", 3600)

	raised := foldEvent(t, "mem-1", "mem-2", foldAt(time.Second), RaisedEvent{Actor: "alice", Via: "agent"})
	wholeSecond := foldEvent(t, "mem-1", "mem-5", foldAt(5*time.Second), operatorAnswer("a"))
	fractional := foldEvent(t, "mem-1", "mem-4", foldAt(5*time.Second+300*time.Millisecond), operatorAnswer("b"))
	otherZone := foldEvent(t, "mem-1", "mem-6", foldAt(6*time.Second).In(plusOne), NoteEvent{Actor: "operator", Via: "cli", Text: "zone"})
	tieFirst := foldEvent(t, "mem-1", "mem-10", foldAt(7*time.Second), NoteEvent{Actor: "operator", Via: "cli", Text: "tie mem-10"})
	tieSecond := foldEvent(t, "mem-1", "mem-9", foldAt(7*time.Second), NoteEvent{Actor: "operator", Via: "cli", Text: "tie mem-9"})

	d := mustFold(t, root, tieSecond, tieFirst, otherZone, fractional, wholeSecond, raised)

	want := []string{"mem-2", "mem-5", "mem-4", "mem-6", "mem-10", "mem-9"}
	if got := threadIDs(d); !reflect.DeepEqual(got, want) {
		t.Errorf("thread order = %v, want %v (parsed CreatedAt, then id as a string)", got, want)
	}
	if d.Answer == nil {
		t.Fatalf("Answer = nil, want the earliest answered event mem-5")
	}
	if d.Answer.EventID != "mem-5" || d.Answer.Choice != "a" {
		t.Errorf("counted answer = %s/%q, want mem-5/\"a\" (…:05Z precedes …:05.3Z)", d.Answer.EventID, d.Answer.Choice)
	}
	if !d.Answer.At.Equal(foldAt(5 * time.Second)) {
		t.Errorf("Answer.At = %v, want %v", d.Answer.At, foldAt(5*time.Second))
	}
	if len(d.Superseded) != 1 || d.Superseded[0].EventID != "mem-4" {
		t.Errorf("Superseded = %+v, want exactly mem-4", d.Superseded)
	}
	for i, e := range d.Thread {
		if i > 0 && e.At.Before(d.Thread[i-1].At) {
			t.Errorf("thread[%d] at %v precedes thread[%d] at %v", i, e.At, i-1, d.Thread[i-1].At)
		}
	}

	tieAnswerA := foldEvent(t, "mem-1", "mem-10", foldAt(9*time.Second), operatorAnswer("x"))
	tieAnswerB := foldEvent(t, "mem-1", "mem-9", foldAt(9*time.Second), operatorAnswer("y"))
	tie := mustFold(t, root, tieAnswerB, tieAnswerA)
	if tie.Answer == nil || tie.Answer.EventID != "mem-10" || tie.Answer.Choice != "x" {
		t.Errorf("equal-time answers: counted = %+v, want mem-10/\"x\" (id ASC as text: mem-10 < mem-9)", tie.Answer)
	}
	if got := threadIDs(tie); !reflect.DeepEqual(got, []string{"mem-10", "mem-9"}) {
		t.Errorf("equal-time thread order = %v, want [mem-10 mem-9]", got)
	}
}

func TestFold_FirstAnswerWinsLaterSuperseded(t *testing.T) {
	ctx := context.Background()
	store := memstore.New()
	clock := foldT0
	store.SetClock(func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	})

	rootParams, err := RootParams(RootSpec{
		Title:       "Ship the ledger?",
		Kind:        KindDoc,
		Detected:    DetectedScan,
		SourceKey:   "src:doc:aba27b5c58ac",
		Actor:       "alice",
		Description: foldRootDescription(),
	})
	if err != nil {
		t.Fatalf("RootParams: %v", err)
	}
	created, err := store.Create(ctx, rootParams)
	if err != nil {
		t.Fatalf("Create root: %v", err)
	}
	root, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get root: %v", err)
	}

	two := 2
	payloads := []Payload{
		RaisedEvent{Actor: "alice", Via: "agent"},
		AnsweredEvent{Actor: "operator", Via: "cli", Choice: "a", Text: "go with alpha"},
		AnsweredEvent{Actor: "operator", Via: "chat", Choice: "b", Text: "go with beta", AttachedClients: &two},
	}
	var events []issuestore.Issue
	for _, p := range payloads {
		params, err := EventParams(root.ID, p)
		if err != nil {
			t.Fatalf("EventParams(%s): %v", p.EventType(), err)
		}
		c, err := store.Create(ctx, params)
		if err != nil {
			t.Fatalf("Create %s: %v", p.EventType(), err)
		}
		got, err := store.Get(ctx, c.ID)
		if err != nil {
			t.Fatalf("Get %s: %v", c.ID, err)
		}
		events = append(events, got)
	}
	first, second := events[1], events[2]

	d := mustFold(t, root, events...)

	if d.Status != StatusAnswered {
		t.Errorf("Status = %q, want %q", d.Status, StatusAnswered)
	}
	if d.Answer == nil {
		t.Fatalf("Answer = nil, want the first answered event")
	}
	if d.Answer.EventID != first.ID || d.Answer.Choice != "a" || d.Answer.Via != "cli" || d.Answer.Actor != "operator" || d.Answer.Text != "go with alpha" {
		t.Errorf("Answer = %+v, want %s choice a via cli actor operator", *d.Answer, first.ID)
	}
	if !d.Answer.At.Equal(first.CreatedAt) {
		t.Errorf("Answer.At = %v, want %v", d.Answer.At, first.CreatedAt)
	}
	if len(d.Superseded) != 1 {
		t.Fatalf("Superseded = %+v, want exactly the second answer", d.Superseded)
	}
	s := d.Superseded[0]
	if s.EventID != second.ID || s.Choice != "b" || s.Via != "chat" || !s.At.Equal(second.CreatedAt) {
		t.Errorf("Superseded[0] = %+v, want %s choice b via chat at %v", s, second.ID, second.CreatedAt)
	}
	if s.AttachedClients == nil || *s.AttachedClients != 2 {
		t.Errorf("Superseded[0].AttachedClients = %v, want 2", s.AttachedClients)
	}
	if threadEntry(t, d, first.ID).Superseded {
		t.Errorf("thread entry for the counted answer is marked superseded")
	}
	if !threadEntry(t, d, second.ID).Superseded {
		t.Errorf("thread entry for the later answer is not marked superseded")
	}
	if !d.RaisedAt.Equal(root.CreatedAt) {
		t.Errorf("RaisedAt = %v, want root CreatedAt %v", d.RaisedAt, root.CreatedAt)
	}
}

func TestFold_RephraseThenRestate(t *testing.T) {
	root := foldRoot(t, "mem-1", foldT0)
	raised := foldEvent(t, "mem-1", "mem-2", foldAt(time.Second), RaisedEvent{Actor: "alice", Via: "agent"})
	rephrase := foldEvent(t, "mem-1", "mem-3", foldAt(2*time.Second), RephraseRequestedEvent{Actor: "operator", Via: "cli", Asked: "too vague", Guidance: "name the file"})

	d := mustFold(t, root, raised, rephrase)
	if d.Status != StatusRephrasing {
		t.Errorf("after rephrase-requested: Status = %q, want %q", d.Status, StatusRephrasing)
	}
	if d.Rephrase == nil {
		t.Fatalf("Rephrase = nil, want {asked, guidance, at}")
	}
	if d.Rephrase.Asked != "too vague" || d.Rephrase.Guidance != "name the file" || !d.Rephrase.At.Equal(foldAt(2*time.Second)) {
		t.Errorf("Rephrase = %+v, want asked %q guidance %q at %v", *d.Rephrase, "too vague", "name the file", foldAt(2*time.Second))
	}
	if d.Title != "Root title" || d.Question != "Root question?" {
		t.Errorf("before restate: shown = %q/%q, want the root's", d.Title, d.Question)
	}
	if d.Original != nil {
		t.Errorf("before restate: Original = %+v, want nil", *d.Original)
	}

	newOptions := []Option{{Key: "x", Label: "Ship in phase 1", Implication: "ledger lands now"}}
	restated := foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), RestatedEvent{Actor: "supervisor", Via: "agent", Title: "New title", Question: "New question?", Options: newOptions})

	d = mustFold(t, root, raised, rephrase, restated)
	if d.Status != StatusOpen {
		t.Errorf("after restated: Status = %q, want %q", d.Status, StatusOpen)
	}
	if d.Title != "New title" || d.Question != "New question?" || !reflect.DeepEqual(d.Options, newOptions) {
		t.Errorf("shown = %q/%q/%+v, want the restated text", d.Title, d.Question, d.Options)
	}
	if d.Original == nil {
		t.Fatalf("Original = nil, want the root's text after a restate")
	}
	rootDesc := foldRootDescription()
	if d.Original.Title != "Root title" || d.Original.Question != rootDesc.Question || !reflect.DeepEqual(d.Original.Options, rootDesc.Options) {
		t.Errorf("Original = %+v, want the root's title, question and options", *d.Original)
	}
}

func TestFold_RestateUnableReturnsToOpen(t *testing.T) {
	root := foldRoot(t, "mem-1", foldT0)
	rootDesc := foldRootDescription()
	raised := foldEvent(t, "mem-1", "mem-2", foldAt(time.Second), RaisedEvent{Actor: "alice", Via: "agent"})
	rephrase := foldEvent(t, "mem-1", "mem-3", foldAt(2*time.Second), RephraseRequestedEvent{Actor: "operator", Via: "cli", Asked: "too vague", Guidance: "name the file"})
	unable := foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), RestatedEvent{Actor: "supervisor", Via: "agent", Unable: true, Note: "the raiser gave no more context"})

	d := mustFold(t, root, raised, rephrase, unable)
	if d.Status != StatusOpen {
		t.Errorf("after an unable restate: Status = %q, want %q", d.Status, StatusOpen)
	}
	if d.Title != "Root title" || d.Question != rootDesc.Question || !reflect.DeepEqual(d.Options, rootDesc.Options) {
		t.Errorf("after an unable restate: shown = %q/%q/%+v, want the root's", d.Title, d.Question, d.Options)
	}
	if d.Original != nil {
		t.Errorf("after an unable restate: Original = %+v, want nil", *d.Original)
	}
	entry := threadEntry(t, d, "mem-4")
	if entry.Type != EventRestated {
		t.Errorf("thread entry mem-4 type = %q, want %q", entry.Type, EventRestated)
	}
	fields := payloadFields(t, entry.Payload)
	if fields["unable"] != true || fields["note"] != "the raiser gave no more context" {
		t.Errorf("thread entry mem-4 payload = %v, want unable:true and the note", fields)
	}

	goodOptions := []Option{{Key: "x", Label: "Ship", Implication: "now"}}
	good := foldEvent(t, "mem-1", "mem-5", foldAt(4*time.Second), RestatedEvent{Actor: "supervisor", Via: "agent", Title: "Good title", Question: "Good question?", Options: goodOptions})
	d = mustFold(t, root, raised, rephrase, unable, good)
	if d.Title != "Good title" || d.Question != "Good question?" || !reflect.DeepEqual(d.Options, goodOptions) {
		t.Errorf("after a good restate: shown = %q/%q/%+v, want the good restate", d.Title, d.Question, d.Options)
	}

	laterUnable := foldEvent(t, "mem-1", "mem-6", foldAt(5*time.Second), RestatedEvent{Actor: "supervisor", Via: "agent", Unable: true, Note: "cannot improve it"})
	d = mustFold(t, root, raised, rephrase, unable, good, laterUnable)
	if d.Status != StatusOpen {
		t.Errorf("unable after good: Status = %q, want %q", d.Status, StatusOpen)
	}
	if d.Title != "Good title" || d.Question != "Good question?" || !reflect.DeepEqual(d.Options, goodOptions) {
		t.Errorf("unable after good: shown = %q/%q/%+v, want the last non-unable restate kept", d.Title, d.Question, d.Options)
	}
	if d.Original == nil || d.Original.Title != "Root title" {
		t.Errorf("unable after good: Original = %+v, want the root's text", d.Original)
	}
}

func TestFold_WithdrawRecordsAnswerUndelivered(t *testing.T) {
	root := foldRoot(t, "mem-1", foldT0)
	raised := foldEvent(t, "mem-1", "mem-2", foldAt(time.Second), RaisedEvent{Actor: "alice", Via: "agent"})
	answered := foldEvent(t, "mem-1", "mem-3", foldAt(2*time.Second), operatorAnswer("a"))
	withdrawnUndelivered := foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), WithdrawnEvent{Actor: "operator", Via: "cli", Reason: "obsolete", AnswerUndelivered: true})
	laterDelivery := foldEvent(t, "mem-1", "mem-5", foldAt(4*time.Second), DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodMail, Target: "alice", State: DeliveryDelivered, Ref: "mem-99"})

	cases := []struct {
		name            string
		events          []issuestore.Issue
		wantUndelivered bool
		wantReason      string
	}{
		{"answered then withdrawn", []issuestore.Issue{raised, answered, withdrawnUndelivered}, true, "obsolete"},
		{"withdrawn beats a later delivery", []issuestore.Issue{raised, answered, withdrawnUndelivered, laterDelivery}, true, "obsolete"},
		{"withdrawn with no answer", []issuestore.Issue{raised,
			foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), WithdrawnEvent{Actor: "supervisor", Via: "agent", Reason: "superseded", AnswerUndelivered: false})}, false, "superseded"},
		{"the fold reads the recorded flag", []issuestore.Issue{raised, answered,
			foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), WithdrawnEvent{Actor: "operator", Via: "cli", Reason: "recorded false", AnswerUndelivered: false})}, false, "recorded false"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := mustFold(t, root, tc.events...)
			if d.Status != StatusWithdrawn {
				t.Errorf("Status = %q, want %q", d.Status, StatusWithdrawn)
			}
			if d.Withdrawal == nil {
				t.Fatalf("Withdrawal = nil, want the withdrawn event")
			}
			if d.Withdrawal.AnswerUndelivered != tc.wantUndelivered {
				t.Errorf("Withdrawal.AnswerUndelivered = %v, want %v", d.Withdrawal.AnswerUndelivered, tc.wantUndelivered)
			}
			if d.Withdrawal.Reason != tc.wantReason || d.Withdrawal.EventID != "mem-4" || !d.Withdrawal.At.Equal(foldAt(3*time.Second)) {
				t.Errorf("Withdrawal = %+v, want mem-4 reason %q at %v", *d.Withdrawal, tc.wantReason, foldAt(3*time.Second))
			}
		})
	}
}

func TestFold_ReopenVoidsOnlyAnswersAndDeliveries(t *testing.T) {
	root := foldRoot(t, "mem-1", foldT0)
	restatedOptions := []Option{{Key: "r", Label: "Restated option", Implication: "clearer"}}
	before := []issuestore.Issue{
		foldEvent(t, "mem-1", "mem-2", foldAt(1*time.Second), RaisedEvent{Actor: "alice", Via: "agent"}),
		foldEvent(t, "mem-1", "mem-3", foldAt(2*time.Second), LocatedEvent{Actor: "supervisor", Via: "agent", Issue: &Issue{Num: 7, Title: "Issue seven"}, PR: &PR{Num: 9}, Branch: "b2"}),
		foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), RephraseRequestedEvent{Actor: "operator", Via: "cli", Asked: "unclear", Guidance: "say which phase"}),
		foldEvent(t, "mem-1", "mem-5", foldAt(4*time.Second), RestatedEvent{Actor: "supervisor", Via: "agent", Title: "Restated title", Question: "Restated question?", Options: restatedOptions}),
		foldEvent(t, "mem-1", "mem-6", foldAt(5*time.Second), NoteEvent{Actor: "operator", Via: "cli", Text: "context for later"}),
		foldEvent(t, "mem-1", "mem-7", foldAt(6*time.Second), operatorAnswer("a")),
		foldEvent(t, "mem-1", "mem-8", foldAt(7*time.Second), DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodMail, Target: "alice", State: DeliveryDelivered, Ref: "mem-99"}),
		foldEvent(t, "mem-1", "mem-9", foldAt(8*time.Second), ReopenedEvent{Actor: "operator", Via: "cli", Reason: "wrong answer"}),
	}
	answerAfter := foldEvent(t, "mem-1", "mem-10", foldAt(9*time.Second), operatorAnswer("r"))

	assertSurvivors := func(t *testing.T, d Decision) {
		t.Helper()
		if d.Delivery != nil {
			t.Errorf("Delivery = %+v, want nil: reopened voids the earlier delivery", *d.Delivery)
		}
		if d.Title != "Restated title" || d.Question != "Restated question?" || !reflect.DeepEqual(d.Options, restatedOptions) {
			t.Errorf("shown = %q/%q/%+v, want the restated text to survive the reopen", d.Title, d.Question, d.Options)
		}
		if d.Branch != "b2" {
			t.Errorf("Branch = %q, want b2 from the located event", d.Branch)
		}
		if d.Issue == nil || d.Issue.Num != 7 || d.PR == nil || d.PR.Num != 9 {
			t.Errorf("Issue/PR = %+v/%+v, want 7/9 from the located event", d.Issue, d.PR)
		}
		note := threadEntry(t, d, "mem-6")
		if fields := payloadFields(t, note.Payload); fields["text"] != "context for later" {
			t.Errorf("note payload = %v, want text %q", fields, "context for later")
		}
		if !threadEntry(t, d, "mem-7").Superseded {
			t.Errorf("thread entry for the voided answer mem-7 is not marked superseded")
		}
	}

	t.Run("answer after reopen counts", func(t *testing.T) {
		d := mustFold(t, root, append(append([]issuestore.Issue{}, before...), answerAfter)...)
		if d.Status != StatusAnswered {
			t.Errorf("Status = %q, want %q", d.Status, StatusAnswered)
		}
		if d.Answer == nil || d.Answer.EventID != "mem-10" || d.Answer.Choice != "r" {
			t.Fatalf("Answer = %+v, want mem-10 choice r", d.Answer)
		}
		if len(d.Superseded) != 0 {
			t.Errorf("Superseded = %+v, want none: mem-10 is the first answer since the reopen", d.Superseded)
		}
		if threadEntry(t, d, "mem-10").Superseded {
			t.Errorf("thread entry for the counted answer mem-10 is marked superseded")
		}
		if got := len(d.Thread); got != 9 {
			t.Errorf("thread has %d entries, want all 9 events kept as history", got)
		}
		assertSurvivors(t, d)
	})

	t.Run("no answer after reopen is open", func(t *testing.T) {
		d := mustFold(t, root, before...)
		if d.Status != StatusOpen {
			t.Errorf("Status = %q, want %q", d.Status, StatusOpen)
		}
		if d.Answer != nil {
			t.Errorf("Answer = %+v, want nil", *d.Answer)
		}
		assertSurvivors(t, d)
	})
}

func TestFold_NothingChangesWithTime(t *testing.T) {
	foldType := reflect.TypeOf(Fold)
	if foldType.NumIn() != 2 {
		t.Errorf("Fold takes %d parameters, want 2 (root, events): no clock", foldType.NumIn())
	}

	build := func(base time.Time) (issuestore.Issue, []issuestore.Issue) {
		at := func(d time.Duration) time.Time { return base.Add(d) }
		root := foldRoot(t, "mem-1", base)
		return root, []issuestore.Issue{
			foldEvent(t, "mem-1", "mem-2", at(time.Second), RaisedEvent{Actor: "alice", Via: "agent"}),
			foldEvent(t, "mem-1", "mem-3", at(2*time.Second), operatorAnswer("a")),
		}
	}

	root, events := build(foldT0)
	first := mustFold(t, root, events...)
	second := mustFold(t, root, events...)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("folding the same input twice differs:\n%+v\n%+v", first, second)
	}
	if first.Status != StatusAnswered {
		t.Errorf("Status = %q, want %q", first.Status, StatusAnswered)
	}

	oldRoot, oldEvents := build(time.Date(2001, 1, 2, 3, 4, 5, 0, time.UTC))
	old := mustFold(t, oldRoot, oldEvents...)
	if old.Status != first.Status {
		t.Errorf("a 2001 decision folds to %q, a 2026 one to %q: status must not depend on age", old.Status, first.Status)
	}

	oldOpen := mustFold(t, oldRoot, oldEvents[0])
	if oldOpen.Status != StatusOpen {
		t.Errorf("an unanswered 2001 decision folds to %q, want %q: nothing has a deadline", oldOpen.Status, StatusOpen)
	}
}

func TestFold_DeliveryCarriesRuleAndRun(t *testing.T) {
	root := foldRoot(t, "mem-1", foldT0)
	raised := foldEvent(t, "mem-1", "mem-2", foldAt(time.Second), RaisedEvent{Actor: "alice", Via: "agent"})
	answered := foldEvent(t, "mem-1", "mem-3", foldAt(2*time.Second), operatorAnswer("a"))
	first := foldEvent(t, "mem-1", "mem-4", foldAt(3*time.Second), DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodMail, Target: "alice",
		State: DeliveryDelivered, Ref: "mem-90", Rule: "2b", Run: &Run{Instance: "inst-1", Worktree: "wt-1"}})
	latest := foldEvent(t, "mem-1", "mem-5", foldAt(4*time.Second), DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodMail, Target: "bob",
		State: DeliveryDelivered, Ref: "mem-91", Run: &Run{Instance: "inst-2", Worktree: "wt-2"}})

	t.Run("one delivery", func(t *testing.T) {
		d := mustFold(t, root, raised, answered, first)
		if d.Delivery == nil {
			t.Fatalf("Delivery = nil, want mem-4")
		}
		if d.Delivery.Rule != "2b" {
			t.Errorf("Delivery.Rule = %q, want %q", d.Delivery.Rule, "2b")
		}
		if d.Delivery.Run == nil || *d.Delivery.Run != (Run{Instance: "inst-1", Worktree: "wt-1"}) {
			t.Errorf("Delivery.Run = %+v, want instance inst-1 worktree wt-1", d.Delivery.Run)
		}
	})

	t.Run("the latest delivery wins", func(t *testing.T) {
		d := mustFold(t, root, raised, answered, latest, first)
		if d.Delivery == nil || d.Delivery.EventID != "mem-5" {
			t.Fatalf("Delivery = %+v, want mem-5", d.Delivery)
		}
		if d.Delivery.Rule != "" {
			t.Errorf("Delivery.Rule = %q, want \"\": mem-5 was not a rule 2b delivery", d.Delivery.Rule)
		}
		if d.Delivery.Run == nil || *d.Delivery.Run != (Run{Instance: "inst-2", Worktree: "wt-2"}) {
			t.Errorf("Delivery.Run = %+v, want instance inst-2 worktree wt-2", d.Delivery.Run)
		}
	})
}
