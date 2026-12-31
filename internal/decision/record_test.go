package decision

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

func decodeObject(t *testing.T, what, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%s is not one JSON object: %v (%q)", what, err, s)
	}
	return m
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func TestEvents_CarryActorAndVia(t *testing.T) {
	ctx := context.Background()
	store := memstore.New()
	const rootID = "mem-root"
	one := 1

	cases := []struct {
		payload    Payload
		actor, via string
		wantKeys   []string
		exactKeys  bool
		wantValues map[string]any
	}{
		{RaisedEvent{Actor: "alice", Via: "agent"}, "alice", "agent", []string{"actor", "via"}, true, nil},
		{LocatedEvent{Actor: "supervisor", Via: "agent", Issue: &Issue{Num: 7, Title: "seven"}, PR: &PR{Num: 9}, Branch: "b2"}, "supervisor", "agent",
			[]string{"actor", "branch", "issue", "pr", "via"}, true, map[string]any{"branch": "b2"}},
		{LocatedEvent{Actor: "supervisor", Via: "agent", Issue: &Issue{Num: 7, Title: "seven"}, PR: &PR{Num: 9, Comment: 5034099958}, Branch: "b2"}, "supervisor", "agent",
			[]string{"actor", "branch", "issue", "pr", "via"}, true, map[string]any{"pr": map[string]any{"num": float64(9), "comment": float64(5034099958)}}},
		{ObservedEvent{Actor: "supervisor", Via: "agent", Blocking: true, Evidence: "holding step"}, "supervisor", "agent",
			[]string{"actor", "blocking", "evidence", "via"}, true, map[string]any{"blocking": true, "evidence": "holding step"}},
		{RephraseRequestedEvent{Actor: "operator", Via: "cli", Asked: "too vague", Guidance: "name it"}, "operator", "cli",
			[]string{"actor", "asked", "guidance", "via"}, true, map[string]any{"asked": "too vague", "guidance": "name it"}},
		{RestatedEvent{Actor: "supervisor", Via: "agent", Title: "T", Question: "Q?", Options: []Option{{Key: "a", Label: "A", Implication: "i"}}}, "supervisor", "agent",
			[]string{"actor", "options", "question", "title", "via"}, false, map[string]any{"title": "T", "question": "Q?"}},
		{RestatedEvent{Actor: "supervisor", Via: "agent", Unable: true, Note: "no context"}, "supervisor", "agent",
			[]string{"actor", "note", "unable", "via"}, false, map[string]any{"unable": true, "note": "no context"}},
		{AnsweredEvent{Actor: "operator", Via: "cli", Choice: "a", Text: "alpha"}, "operator", "cli",
			[]string{"actor", "choice", "text", "via"}, true, map[string]any{"choice": "a", "text": "alpha"}},
		{AnsweredEvent{Actor: "operator", Via: "chat", Choice: "b", Text: "beta", AttachedClients: &one}, "operator", "chat",
			[]string{"actor", "attached_clients", "choice", "text", "via"}, true, map[string]any{"attached_clients": float64(1)}},
		{DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodMail, Target: "alice", State: DeliveryDelivered, Ref: "mem-9", Note: "sent", Notified: true}, "supervisor", "agent",
			[]string{"actor", "method", "note", "notified", "ref", "rule", "state", "target", "via"}, true, map[string]any{"state": "delivered", "notified": true, "rule": ""}},
		{DeliveryEvent{Actor: "supervisor", Via: "agent", Method: MethodMail, Target: "alice", State: DeliveryDelivered, Ref: "mem-10", Note: "sent", Notified: true, Rule: "2b", Run: &Run{Instance: "inst-1", Worktree: "wt-1"}}, "supervisor", "agent",
			[]string{"actor", "method", "note", "notified", "ref", "rule", "run", "state", "target", "via"}, true,
			map[string]any{"rule": "2b", "run": map[string]any{"instance": "inst-1", "step": "", "worktree": "wt-1", "formula": ""}}},
		{WithdrawnEvent{Actor: "operator", Via: "cli", Reason: "obsolete", AnswerUndelivered: true}, "operator", "cli",
			[]string{"actor", "answer_undelivered", "reason", "via"}, true, map[string]any{"answer_undelivered": true}},
		{ReopenedEvent{Actor: "operator", Via: "cli", Reason: "wrong"}, "operator", "cli",
			[]string{"actor", "reason", "via"}, true, map[string]any{"reason": "wrong"}},
		{NoteEvent{Actor: "operator", Via: "chat", Text: "context"}, "operator", "chat",
			[]string{"actor", "text", "via"}, true, map[string]any{"text": "context"}},
		{SettledEvent{Actor: "supervisor", Via: "chat", Ref: "https://github.com/stempeck/agentfactory-pro/pull/877#discussion_r5034343819", Asked: 5034099958, Matched: "a", Text: "…", Basis: BasisFirstEligibleReply, ByFactoryLogin: true, CommentAt: "2026-12-23T15:02:27Z", PRState: "merged"}, "supervisor", "chat",
			[]string{"actor", "asked", "basis", "by_factory_login", "comment_at", "matched", "pr_state", "ref", "text", "via"}, true,
			map[string]any{"asked": float64(5034099958), "basis": "first-eligible-reply", "by_factory_login": true, "comment_at": "2026-12-23T15:02:27Z", "pr_state": "merged"}},
		{SetAsideEvent{Actor: "supervisor", Via: "chat", Refs: []string{"https://github.com/stempeck/agentfactory-pro/pull/877#discussion_r5035400240"}, Reason: "a report of work done, not an answer"}, "supervisor", "chat",
			[]string{"actor", "reason", "refs", "via"}, true,
			map[string]any{"refs": []any{"https://github.com/stempeck/agentfactory-pro/pull/877#discussion_r5035400240"}, "reason": "a report of work done, not an answer"}},
	}

	seen := map[EventType]bool{}
	for _, tc := range cases {
		typ := tc.payload.EventType()
		seen[typ] = true
		t.Run(string(typ)+"/"+tc.via, func(t *testing.T) {
			params, err := EventParams(rootID, tc.payload)
			if err != nil {
				t.Fatalf("EventParams: %v", err)
			}
			if params.Parent != rootID || params.Assignee != Assignee || params.Type != issuestore.TypeTask || params.Priority != issuestore.PriorityNormal {
				t.Errorf("params Parent/Assignee/Type/Priority = %q/%q/%q/%v, want %q/operator/task/normal",
					params.Parent, params.Assignee, params.Type, params.Priority, rootID)
			}
			if params.Title != string(typ) {
				t.Errorf("Title = %q, want %q", params.Title, typ)
			}
			for _, want := range []string{LabelEvent, LabelEventTypePrefix + string(typ), LabelViaPrefix + tc.via} {
				if !hasLabel(params.Labels, want) {
					t.Errorf("Labels = %v, missing %q", params.Labels, want)
				}
			}

			desc := decodeObject(t, "event Description", params.Description)
			if desc["actor"] != tc.actor || tc.actor == "" {
				t.Errorf("Description actor = %v, want non-empty %q", desc["actor"], tc.actor)
			}
			if desc["via"] != tc.via || tc.via == "" {
				t.Errorf("Description via = %v, want non-empty %q", desc["via"], tc.via)
			}
			if tc.exactKeys {
				if got := sortedKeys(desc); !reflect.DeepEqual(got, tc.wantKeys) {
					t.Errorf("Description keys = %v, want exactly %v", got, tc.wantKeys)
				}
			} else {
				for _, k := range tc.wantKeys {
					if _, ok := desc[k]; !ok {
						t.Errorf("Description %v lacks key %q", sortedKeys(desc), k)
					}
				}
			}
			for k, v := range tc.wantValues {
				if !reflect.DeepEqual(desc[k], v) {
					t.Errorf("Description[%q] = %v, want %v", k, desc[k], v)
				}
			}

			created, err := store.Create(ctx, params)
			if err != nil {
				t.Fatalf("memstore Create: %v", err)
			}
			got, err := store.Get(ctx, created.ID)
			if err != nil {
				t.Fatalf("memstore Get: %v", err)
			}
			decoded, err := DecodeEvent(got)
			if err != nil {
				t.Fatalf("DecodeEvent: %v", err)
			}
			if decoded.EventType() != typ {
				t.Errorf("decoded type = %q, want %q", decoded.EventType(), typ)
			}
			if actor, via := decoded.Attribution(); actor != tc.actor || via != tc.via {
				t.Errorf("decoded attribution = %q/%q, want %q/%q", actor, via, tc.actor, tc.via)
			}
		})
	}

	all := []EventType{EventRaised, EventLocated, EventObserved, EventRephraseRequested, EventRestated,
		EventAnswered, EventDelivery, EventWithdrawn, EventReopened, EventNote, EventSettled, EventSetAside}
	for _, typ := range all {
		if !seen[typ] {
			t.Errorf("table does not cover event type %q", typ)
		}
	}

	rootDesc := RootDescription{
		Question:    "Ship the ledger?",
		Options:     []Option{{Key: "a", Label: "Alpha", Implication: "now"}},
		Excerpt:     "excerpt",
		Source:      Source{Label: "doc", File: "docs/a.md", Anchor: "ship the ledger?"},
		RaisedBy:    "alice",
		Run:         Run{Instance: "af-inst1", Step: "af-step1", Worktree: "wt-1", Formula: "fable-implement"},
		Branch:      "b1",
		Blocking:    true,
		Destination: Destination{Method: MethodMail, Target: "alice"},
	}
	t.Run("root with a source key", func(t *testing.T) {
		params, err := RootParams(RootSpec{Title: "Ship it?", Kind: KindDoc, Detected: DetectedScan, SourceKey: "src:doc:aba27b5c58ac", Actor: "alice", Description: rootDesc})
		if err != nil {
			t.Fatalf("RootParams: %v", err)
		}
		if params.Title != "Ship it?" || params.Actor != "alice" || params.Assignee != Assignee || params.Type != issuestore.TypeTask || params.Priority != issuestore.PriorityNormal || params.Parent != "" {
			t.Errorf("root params = %+v, want title/actor set, operator, task, normal, no parent", params)
		}
		for _, want := range []string{LabelDecision, "kind:doc", "detected:scan", "raised-by:alice", "src:doc:aba27b5c58ac"} {
			if !hasLabel(params.Labels, want) {
				t.Errorf("Labels = %v, missing %q", params.Labels, want)
			}
		}
		desc := decodeObject(t, "root Description", params.Description)
		wantKeys := []string{"blocking", "branch", "destination", "excerpt", "issue", "options", "pr", "question", "raised_by", "run", "source", "v"}
		if got := sortedKeys(desc); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("root Description keys = %v, want %v", got, wantKeys)
		}
		if desc["v"] != float64(1) || desc["raised_by"] != "alice" {
			t.Errorf("root Description v/raised_by = %v/%v, want 1/alice", desc["v"], desc["raised_by"])
		}
		run, _ := desc["run"].(map[string]any)
		if run["instance"] != "af-inst1" || run["formula"] != "fable-implement" {
			t.Errorf("root Description run = %v, want instance af-inst1 and formula fable-implement", desc["run"])
		}

		created, err := store.Create(ctx, params)
		if err != nil {
			t.Fatalf("memstore Create root: %v", err)
		}
		got, err := store.Get(ctx, created.ID)
		if err != nil {
			t.Fatalf("memstore Get root: %v", err)
		}
		decoded, err := DecodeRoot(got)
		if err != nil {
			t.Fatalf("DecodeRoot: %v", err)
		}
		want := rootDesc
		want.V = Version
		if !reflect.DeepEqual(decoded, want) {
			t.Errorf("DecodeRoot = %+v, want %+v", decoded, want)
		}
	})

	t.Run("typed raise has no source label", func(t *testing.T) {
		params, err := RootParams(RootSpec{Title: "Typed", Kind: KindMail, Detected: DetectedAgent, Actor: "alice", Description: rootDesc})
		if err != nil {
			t.Fatalf("RootParams: %v", err)
		}
		if !hasLabel(params.Labels, "kind:mail") || !hasLabel(params.Labels, "detected:agent") {
			t.Errorf("Labels = %v, want kind:mail and detected:agent", params.Labels)
		}
		for _, l := range params.Labels {
			if strings.HasPrefix(l, LabelSourcePrefix) {
				t.Errorf("Labels = %v, want no %q label when there is no source key", params.Labels, LabelSourcePrefix)
			}
		}
	})
}

func TestRootParams_CapsExcerptAt4000Runes(t *testing.T) {
	long := strings.Repeat("é", ExcerptMaxRunes+1)
	capped := CapExcerpt(long)
	if n := utf8.RuneCountInString(capped); n != ExcerptMaxRunes {
		t.Errorf("CapExcerpt of %d runes has %d runes, want %d", ExcerptMaxRunes+1, n, ExcerptMaxRunes)
	}
	if capped != strings.Repeat("é", ExcerptMaxRunes) {
		t.Errorf("CapExcerpt must keep the first %d runes whole, with no marker", ExcerptMaxRunes)
	}

	exact := strings.Repeat("ü", ExcerptMaxRunes)
	if got := CapExcerpt(exact); got != exact {
		t.Errorf("CapExcerpt changed a %d-rune excerpt", ExcerptMaxRunes)
	}
	if got := CapExcerpt("short excerpt"); got != "short excerpt" {
		t.Errorf("CapExcerpt(%q) = %q, want it unchanged", "short excerpt", got)
	}

	params, err := RootParams(RootSpec{
		Title:       "Long",
		Kind:        KindDoc,
		Detected:    DetectedScan,
		Actor:       "alice",
		Description: RootDescription{Question: "Q?", RaisedBy: "alice", Excerpt: strings.Repeat("x", 5000)},
	})
	if err != nil {
		t.Fatalf("RootParams: %v", err)
	}
	desc := decodeObject(t, "root Description", params.Description)
	excerpt, _ := desc["excerpt"].(string)
	if n := utf8.RuneCountInString(excerpt); n != ExcerptMaxRunes {
		t.Errorf("RootParams stored a %d-rune excerpt, want it capped at %d", n, ExcerptMaxRunes)
	}
}

func TestDeliveryEvent_DecodesRuleAndRun(t *testing.T) {
	decode := func(t *testing.T, description string) DeliveryEvent {
		t.Helper()
		p, err := DecodeEvent(issuestore.Issue{ID: "mem-7", Title: string(EventDelivery), Description: description})
		if err != nil {
			t.Fatalf("DecodeEvent: %v", err)
		}
		ev, ok := p.(DeliveryEvent)
		if !ok {
			t.Fatalf("DecodeEvent = %T, want DeliveryEvent", p)
		}
		return ev
	}

	t.Run("phase 1 payload without rule or run", func(t *testing.T) {
		ev := decode(t, `{"actor":"supervisor","via":"agent","method":"mail","target":"alice","state":"delivered","ref":"mem-9","note":"sent","notified":true}`)
		if ev.Rule != "" || ev.Run != nil {
			t.Errorf("Rule/Run = %q/%+v, want \"\"/nil for a record written before the fields existed", ev.Rule, ev.Run)
		}
		if ev.Target != "alice" || ev.Ref != "mem-9" || !ev.Notified {
			t.Errorf("decoded = %+v, want the Phase 1 fields kept", ev)
		}
	})

	t.Run("rule 2b payload with its recipient run", func(t *testing.T) {
		ev := decode(t, `{"actor":"supervisor","via":"agent","method":"mail","target":"alice","state":"delivered","ref":"mem-9","note":"sent","notified":true,"rule":"2b","run":{"instance":"inst-1","step":"","worktree":"wt-1","formula":""}}`)
		if ev.Rule != "2b" {
			t.Errorf("Rule = %q, want %q", ev.Rule, "2b")
		}
		if ev.Run == nil || *ev.Run != (Run{Instance: "inst-1", Worktree: "wt-1"}) {
			t.Errorf("Run = %+v, want instance inst-1 worktree wt-1", ev.Run)
		}
	})
}

func TestPR_CommentOmittedWhenZero(t *testing.T) {
	b, err := json.Marshal(PR{Num: 9})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if string(b) != `{"num":9}` {
		t.Errorf("json.Marshal(PR{Num: 9}) = %s, want {\"num\":9}", b)
	}
	var old PR
	if err := json.Unmarshal([]byte(`{"num":9}`), &old); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if old != (PR{Num: 9}) {
		t.Errorf("an old record decodes to %+v, want Num 9 and no comment link", old)
	}
}

// A version bump changes how every stored root is read, yet the round-trip test compares Version to itself.
func TestRecordVersionPinned(t *testing.T) {
	if Version != 1 {
		t.Fatalf("Version = %d, want 1: settlement adds optional members, never a new record version", Version)
	}
	_, err := DecodeRoot(issuestore.Issue{ID: "mem-v2", Description: `{"v":2,"question":"Q?"}`})
	if err == nil {
		t.Fatal("DecodeRoot accepted a v2 root, want it refused")
	}
}
