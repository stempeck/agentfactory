//go:build !integration

// The wake that answer/rephrase/raise attempt goes through mail's own tmux seam, which this package
// cannot stub; only the default build's tmux guard keeps it off a real server.

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/session"
)

const (
	authzTMUX            = "/tmp/tmux-1000/default,1,0"
	authzRaiseRefusal    = "af decision raise is for agents; the operator answers on the Decisions page or in af attach supervisor"
	authzNoOperatorLine  = "no operator is attached to this session; an answer given here cannot be recorded as the operator's"
	authzReopenRefusal   = "af decision reopen is for the operator"
	authzViaInSupRefusal = "--via is not accepted in a supervisor session"
	authzViaRuleRefusal  = "--via must match ^[a-z]{1,16}$"
)

func authzForVerb(verb string) string {
	return "af decision " + verb + " is for the supervisor or the operator"
}

func authzH8(verb, sessionName string) string {
	return "af decision " + verb + " was run inside agent session " + sessionName +
		"; only the operator can answer. If this came from the web console, restart the console from an operator shell"
}

type authzFixture struct {
	root  string
	store *memstore.Store
	fake  *fakeTmux
}

func newAuthzFixture(t *testing.T) *authzFixture {
	t.Helper()
	root := setupDecisionFactory(t)
	fake := installFakeTmuxPresent(t)
	store := installGuardedMemStore(t)
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	tick := 0
	store.SetClock(func() time.Time {
		tick++
		return base.Add(time.Duration(tick) * time.Second)
	})
	origGit := runGitDetect
	runGitDetect = func(workDir, name string, args ...string) string {
		if strings.Contains(strings.Join(args, " "), "symbolic-ref") {
			return "main"
		}
		return ""
	}
	t.Cleanup(func() { runGitDetect = origGit })
	t.Setenv("AF_ROOT", "")
	return &authzFixture{root: root, store: store, fake: fake}
}

type authzCaller struct {
	name     string
	afRole   string
	tmux     bool
	session  string
	dir      string
	clients  int
	probeErr bool
}

func authzCallers() []authzCaller {
	sup := session.SessionName(escalationTarget)
	return []authzCaller{
		{name: "operator"},
		{name: "operator-in-agent-dir", dir: "alice"},
		{name: "agent", afRole: "alice", dir: "alice"},
		{name: "agent-via-tmux", tmux: true, session: "af-bob", dir: "bob"},
		{name: "sup-attached", afRole: "supervisor", tmux: true, session: sup, dir: "supervisor", clients: 1},
		{name: "sup-0", afRole: "supervisor", tmux: true, session: sup, dir: "supervisor"},
		{name: "sup-err", afRole: "supervisor", tmux: true, session: sup, dir: "supervisor", probeErr: true},
		{name: "sup-in-alice-dir", afRole: "supervisor", tmux: true, session: sup, dir: "alice", clients: 1},
		// The supervisor door needs both halves (DD:600-602). This row passes the name half and fails only
		// the tmux-session half, so deleting the session check is the one change that opens the door to it.
		{name: "sup-dir-other-session", afRole: "supervisor", tmux: true, session: session.SessionName("alice"), dir: "supervisor", clients: 1},
	}
}

func (f *authzFixture) as(t *testing.T, c authzCaller) {
	t.Helper()
	t.Setenv("AF_ROLE", c.afRole)
	if c.tmux {
		t.Setenv("TMUX", authzTMUX)
	} else {
		t.Setenv("TMUX", "")
	}
	f.fake.currentSession = c.session
	sup := session.SessionName(escalationTarget)
	f.fake.attachedClients[sup] = c.clients
	delete(f.fake.attachedClientsErr, sup)
	if c.probeErr {
		f.fake.attachedClientsErr[sup] = errors.New("list-clients failed")
	}
	if c.dir == "" {
		t.Chdir(f.root)
	} else {
		t.Chdir(filepath.Join(f.root, ".agentfactory", "agents", c.dir))
	}
}

func (f *authzFixture) create(t *testing.T, p issuestore.CreateParams) issuestore.Issue {
	t.Helper()
	iss, err := f.store.Create(context.Background(), p)
	if err != nil {
		t.Fatalf("seeding %q: %v", p.Title, err)
	}
	return iss
}

// seedDecision writes an open decision raised by alice straight into the inner store, bypassing the
// guard on purpose: the builders are what other tests pin, so these tests must not depend on them.
func (f *authzFixture) seedDecision(t *testing.T) string {
	t.Helper()
	desc, err := json.Marshal(decision.RootDescription{
		V:        decision.Version,
		Question: "Ship the parser now?",
		Options: []decision.Option{
			{Key: "a", Label: "Yes"},
			{Key: "b", Label: "No"},
		},
		Source:   decision.Source{Label: "mail"},
		RaisedBy: "alice",
		Branch:   "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	root := f.create(t, issuestore.CreateParams{
		Title:       "Parser release",
		Description: string(desc),
		Assignee:    decision.Assignee,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{decision.LabelDecision, "kind:mail", "detected:agent", "raised-by:alice"},
		Actor:       "alice",
	})
	f.seedEvent(t, root.ID, decision.RaisedEvent{Actor: "alice", Via: "agent"})
	return root.ID
}

func (f *authzFixture) seedEvent(t *testing.T, rootID string, p decision.Payload) {
	t.Helper()
	body, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, via := p.Attribution()
	f.create(t, issuestore.CreateParams{
		Title:       string(p.EventType()),
		Description: string(body),
		Assignee:    decision.Assignee,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Parent:      rootID,
		Labels:      []string{decision.LabelEvent, decision.LabelEventTypePrefix + string(p.EventType()), decision.LabelViaPrefix + via},
	})
}

const authzSettleURL = "https://github.com/stempeck/agentfactory-pro/pull/877#discussion_r5034343819"

// seedSettleable writes the shape the supervisor filed on PR #877 (a src:pr-keyed review root with no link).
// newAuthzFixture's origin is "", where settle stops at check 4, so the seed answers an origin of its own,
// and stubs the discussion read inside the subtest that needs it.
func (f *authzFixture) seedSettleable(t *testing.T) string {
	t.Helper()
	detect := runGitDetect
	runGitDetect = func(workDir, name string, args ...string) string {
		if strings.Join(args, " ") == "remote get-url origin" {
			return "git@github.com:stempeck/agentfactory-pro.git"
		}
		return detect(workDir, name, args...)
	}
	t.Cleanup(func() { runGitDetect = detect })
	dp2Seams(t)
	disc := dsePR877(t)
	dp2StubPRDiscussion(t, func(string, int) (prDiscussion, error) { return disc, nil })

	const q = "Was 0eae9f4f a new operator decision?"
	desc, err := json.Marshal(decision.RootDescription{
		V:           decision.Version,
		Question:    q,
		Options:     []decision.Option{{Key: "a", Label: "Yes"}, {Key: "b", Label: "No"}},
		Source:      decision.Source{Label: "review", Subject: "Review thread on #877"},
		RaisedBy:    "supervisor",
		PR:          &decision.PR{Num: 877},
		Destination: decision.Destination{Method: decision.MethodReview},
	})
	if err != nil {
		t.Fatal(err)
	}
	root := f.create(t, issuestore.CreateParams{
		Title:       "Operator decision record",
		Description: string(desc),
		Assignee:    decision.Assignee,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels: []string{decision.LabelDecision, "kind:review", "detected:scan", "raised-by:supervisor",
			decision.PRSourceKey(877, q)},
		Actor: "supervisor",
	})
	f.seedEvent(t, root.ID, decision.RaisedEvent{Actor: "supervisor", Via: "chat"})
	return root.ID
}

func (f *authzFixture) seedSettled(t *testing.T) string {
	t.Helper()
	id := f.seedSettleable(t)
	f.seedEvent(t, id, decision.SettledEvent{Actor: "supervisor", Via: "chat", Ref: authzSettleURL, Asked: 5034099958,
		Basis: decision.BasisFirstEligibleReply, ByFactoryLogin: true, CommentAt: "2026-12-23T15:02:27Z", PRState: "merged"})
	return id
}

func (f *authzFixture) seedAnswered(t *testing.T) string {
	t.Helper()
	id := f.seedDecision(t)
	f.seedEvent(t, id, decision.AnsweredEvent{Actor: "operator", Via: "cli", Choice: "a"})
	return id
}

func (f *authzFixture) snapshot(t *testing.T) map[string]bool {
	t.Helper()
	all, err := f.store.List(context.Background(), issuestore.Filter{IncludeAllAgents: true, IncludeClosed: true})
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool, len(all))
	for _, iss := range all {
		seen[iss.ID] = true
	}
	return seen
}

func (f *authzFixture) createdSince(t *testing.T, before map[string]bool) []issuestore.Issue {
	t.Helper()
	all, err := f.store.List(context.Background(), issuestore.Filter{IncludeAllAgents: true, IncludeClosed: true})
	if err != nil {
		t.Fatal(err)
	}
	var out []issuestore.Issue
	for _, iss := range all {
		if !before[iss.ID] {
			out = append(out, iss)
		}
	}
	return out
}

func authzHasLabel(iss issuestore.Issue, want string) bool {
	for _, l := range iss.Labels {
		if l == want {
			return true
		}
	}
	return false
}

func authzDecisionEvents(created []issuestore.Issue) []issuestore.Issue {
	var out []issuestore.Issue
	for _, iss := range created {
		if authzHasLabel(iss, decision.LabelEvent) {
			out = append(out, iss)
		}
	}
	return out
}

// expectRefused runs one invocation and asserts the exact refusal line and that the store gained
// nothing at all: no decision record, no event and no wake mail.
func (f *authzFixture) expectRefused(t *testing.T, want, stdin string, args ...string) {
	t.Helper()
	before := f.snapshot(t)
	out, err := execDecision(t, stdin, args...)
	if err == nil {
		t.Errorf("af decision %s: accepted (output %q), want refusal %q", strings.Join(args, " "), out, want)
	} else if err.Error() != want {
		t.Errorf("af decision %s: refusal\n got %q\nwant %q", strings.Join(args, " "), err.Error(), want)
	}
	if created := f.createdSince(t, before); len(created) != 0 {
		t.Errorf("af decision %s: a refusal wrote %d record(s): %+v", strings.Join(args, " "), len(created), created)
	}
}

type authzEvent struct {
	Actor           string `json:"actor"`
	Via             string `json:"via"`
	AttachedClients *int   `json:"attached_clients"`
}

// expectAccepted runs one invocation and returns the single decision event of evType it wrote,
// after asserting the event's actor and via in both the payload and the via: label.
func (f *authzFixture) expectAccepted(t *testing.T, evType, actor, via, stdin string, args ...string) (issuestore.Issue, authzEvent) {
	t.Helper()
	before := f.snapshot(t)
	out, err := execDecision(t, stdin, args...)
	if err != nil {
		t.Errorf("af decision %s: refused with %q, want accepted", strings.Join(args, " "), err.Error())
		return issuestore.Issue{}, authzEvent{}
	}
	events := authzDecisionEvents(f.createdSince(t, before))
	var match []issuestore.Issue
	for _, ev := range events {
		if authzHasLabel(ev, decision.LabelEventTypePrefix+evType) {
			match = append(match, ev)
		}
	}
	if len(match) != 1 {
		t.Errorf("af decision %s: wrote %d %q event(s) (all new events %+v; output %q), want exactly 1",
			strings.Join(args, " "), len(match), evType, events, out)
		return issuestore.Issue{}, authzEvent{}
	}
	ev := match[0]
	var payload authzEvent
	if err := json.Unmarshal([]byte(ev.Description), &payload); err != nil {
		t.Errorf("%q event description is not JSON: %v (%q)", evType, err, ev.Description)
		return ev, payload
	}
	if payload.Actor != actor || payload.Via != via {
		t.Errorf("af decision %s: %q event actor/via = %q/%q, want %q/%q",
			strings.Join(args, " "), evType, payload.Actor, payload.Via, actor, via)
	}
	if !authzHasLabel(ev, decision.LabelViaPrefix+via) {
		t.Errorf("af decision %s: %q event labels %v lack %q", strings.Join(args, " "), evType, ev.Labels, decision.LabelViaPrefix+via)
	}
	return ev, payload
}

const authzTrackJSON = `{"kind":"doc","title":"Cache layout","question":"Which cache layout?",` +
	`"options":[{"key":"a","label":"Flat","implication":""},{"key":"b","label":"Sharded","implication":""}],` +
	`"excerpt":"","source":{"label":"doc","subject":"","file":"docs/cache.md","section":"Layout","mail_id":""},` +
	`"raised_by":"alice","branch":"main","blocking":false,"destination":{"file":"docs/cache.md","section":"Layout"},` +
	`"evidence":"","thread_id":""}`

const authzRestateJSON = `{"title":"Parser release","question":"Release the parser this week?",` +
	`"options":[{"key":"a","label":"Yes"},{"key":"b","label":"No"}]}`

type authzVerb struct {
	name   string
	evType string
	// seed returns the decision id the verb acts on ("" for verbs that create one).
	seed  func(t *testing.T, f *authzFixture) string
	stdin string
	args  func(id string) []string
}

func authzVerbs() []authzVerb {
	open := func(t *testing.T, f *authzFixture) string { return f.seedDecision(t) }
	none := func(t *testing.T, f *authzFixture) string { return "" }
	return []authzVerb{
		{name: "raise", evType: "raised", seed: none, args: func(string) []string {
			return []string{"raise", "--title", "Parser release", "--question", "Ship it?", "--option", "a=Yes", "--option", "b=No"}
		}},
		{name: "track", evType: "raised", seed: none, stdin: authzTrackJSON, args: func(string) []string {
			return []string{"track"}
		}},
		{name: "answer", evType: "answered", seed: open, args: func(id string) []string {
			return []string{"answer", id, "--choice", "a"}
		}},
		{name: "rephrase", evType: "rephrase-requested", seed: open, args: func(id string) []string {
			return []string{"rephrase", id, "--asked", "Say what ship means here"}
		}},
		{name: "restate", evType: "restated", seed: open, stdin: authzRestateJSON, args: func(id string) []string {
			return []string{"restate", id}
		}},
		{name: "note", evType: "note", seed: open, args: func(id string) []string {
			return []string{"note", id, "--text", "Waiting on the benchmark"}
		}},
		{name: "withdraw", evType: "withdrawn", seed: open, args: func(id string) []string {
			return []string{"withdraw", id, "--reason", "no longer needed"}
		}},
		{name: "reopen", evType: "reopened", seed: func(t *testing.T, f *authzFixture) string { return f.seedAnswered(t) },
			args: func(id string) []string {
				return []string{"reopen", id, "--reason", "I meant b"}
			}},
		{name: "settle", evType: "settled", seed: func(t *testing.T, f *authzFixture) string { return f.seedSettleable(t) }, args: func(id string) []string { return []string{"settle", id, "--review", authzSettleURL} }},
	}
}

type authzOutcome struct {
	refusal string
	actor   string
	via     string
}

// authzExpect is the authority table of RL-12.2, RL-13 and M1 for one verb and caller.
func authzExpect(verb string, c authzCaller) authzOutcome {
	operator := c.afRole == "" && !c.tmux
	supSession := c.name == "sup-attached" || c.name == "sup-0" || c.name == "sup-err"
	chat := c.name == "sup-attached"
	agentName := c.dir

	switch verb {
	case "raise":
		if operator {
			return authzOutcome{refusal: authzRaiseRefusal}
		}
		return authzOutcome{actor: agentName, via: "agent"}
	case "reopen":
		if operator {
			return authzOutcome{actor: "operator", via: "cli"}
		}
		return authzOutcome{refusal: authzReopenRefusal}
	case "answer", "rephrase":
		switch {
		case operator:
			return authzOutcome{actor: "operator", via: "cli"}
		case chat:
			return authzOutcome{actor: "supervisor", via: "chat"}
		case supSession:
			return authzOutcome{refusal: authzNoOperatorLine}
		}
		return authzOutcome{refusal: authzForVerb(verb)}
	default:
		switch {
		case operator:
			return authzOutcome{actor: "operator", via: "cli"}
		case supSession:
			return authzOutcome{actor: "supervisor", via: "chat"}
		}
		return authzOutcome{refusal: authzForVerb(verb)}
	}
}

func TestDecisionAuthority_Matrix(t *testing.T) {
	for _, v := range authzVerbs() {
		for _, c := range authzCallers() {
			t.Run(v.name+"/"+c.name, func(t *testing.T) {
				f := newAuthzFixture(t)
				id := v.seed(t, f)
				f.as(t, c)
				want := authzExpect(v.name, c)
				if want.refusal != "" {
					f.expectRefused(t, want.refusal, v.stdin, v.args(id)...)
					return
				}
				ev, payload := f.expectAccepted(t, v.evType, want.actor, want.via, v.stdin, v.args(id)...)
				if ev.ID == "" {
					return
				}
				if id != "" && ev.Parent != id {
					t.Errorf("%s event parent = %q, want the decision %q", v.evType, ev.Parent, id)
				}
				if v.name == "answer" {
					switch {
					case want.via == "chat" && (payload.AttachedClients == nil || *payload.AttachedClients != c.clients):
						t.Errorf("chat-door answered event attached_clients = %v, want %d", payload.AttachedClients, c.clients)
					case want.via != "chat" && payload.AttachedClients != nil:
						t.Errorf("operator answered event carries attached_clients = %d; it is chat door only", *payload.AttachedClients)
					}
				}
			})
		}
	}

	// An agent caller that passes --via gets the H-8 sentence naming its session: the tmux current
	// session, else af-<AF_ROLE>.
	viaCallers := map[string]string{
		"agent":                 session.SessionName("alice"),
		"agent-via-tmux":        "af-bob",
		"sup-in-alice-dir":      session.SessionName(escalationTarget),
		"sup-dir-other-session": session.SessionName("alice"),
	}
	for _, verb := range []string{"answer", "rephrase"} {
		for _, c := range authzCallers() {
			name, ok := viaCallers[c.name]
			if !ok {
				continue
			}
			t.Run(verb+"/"+c.name+"/with-via", func(t *testing.T) {
				f := newAuthzFixture(t)
				id := f.seedDecision(t)
				f.as(t, c)
				args := []string{verb, id, "--via", "web"}
				if verb == "answer" {
					args = append(args, "--choice", "a")
				} else {
					args = append(args, "--asked", "Say what ship means here")
				}
				f.expectRefused(t, authzH8(verb, name), "", args...)
			})
		}
	}

	operator := authzCallers()[0]
	for _, label := range []string{"WEB", "web1", "a b", "abcdefghijklmnopq", ""} {
		for _, verb := range []string{"answer", "rephrase"} {
			t.Run(verb+"/operator/via-out-of-rule-"+label, func(t *testing.T) {
				f := newAuthzFixture(t)
				id := f.seedDecision(t)
				f.as(t, operator)
				args := []string{verb, id, "--via=" + label}
				if verb == "answer" {
					args = append(args, "--choice", "a")
				} else {
					args = append(args, "--asked", "Say what ship means here")
				}
				f.expectRefused(t, authzViaRuleRefusal, "", args...)
			})
		}
	}
	for _, label := range []string{"web", "abcdefghijklmnop"} {
		t.Run("answer/operator/via-label-"+label, func(t *testing.T) {
			f := newAuthzFixture(t)
			id := f.seedDecision(t)
			f.as(t, operator)
			f.expectAccepted(t, "answered", "operator", label, "", "answer", id, "--choice", "a", "--via", label)
		})
	}
	t.Run("rephrase/operator/via-label-web", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedDecision(t)
		f.as(t, operator)
		f.expectAccepted(t, "rephrase-requested", "operator", "web", "", "rephrase", id, "--asked", "Plainer", "--via", "web")
	})
}

func TestDecisionAuthority_AttachedClientRule(t *testing.T) {
	sup := session.SessionName(escalationTarget)
	var supAttached authzCaller
	for _, c := range authzCallers() {
		if c.name == "sup-attached" {
			supAttached = c
		}
	}

	for _, verb := range []string{"answer", "rephrase"} {
		t.Run(verb+"/no-client-refused", func(t *testing.T) {
			f := newAuthzFixture(t)
			id := f.seedDecision(t)
			c := supAttached
			c.clients = 0
			f.as(t, c)
			args := []string{verb, id, "--choice", "a"}
			if verb == "rephrase" {
				args = []string{verb, id, "--asked", "Plainer"}
			}
			f.expectRefused(t, authzNoOperatorLine, "", args...)
			if !authzOpsContain(f.fake, "AttachedClients "+sup) {
				t.Errorf("the refusal did not probe %s through newCmdTmux; fake ops = %v", sup, f.fake.ops)
			}
		})
	}

	t.Run("probe-error-fails-closed", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedDecision(t)
		c := supAttached
		c.probeErr = true
		f.as(t, c)
		f.expectRefused(t, authzNoOperatorLine, "", "answer", id, "--choice", "a")
		if !authzOpsContain(f.fake, "AttachedClients "+sup) {
			t.Errorf("the refusal did not probe %s through newCmdTmux; fake ops = %v", sup, f.fake.ops)
		}
	})

	for _, clients := range []int{1, 3} {
		t.Run("attached-"+strconv.Itoa(clients), func(t *testing.T) {
			f := newAuthzFixture(t)
			id := f.seedDecision(t)
			c := supAttached
			c.clients = clients
			f.as(t, c)
			ev, payload := f.expectAccepted(t, "answered", "supervisor", "chat", "", "answer", id, "--choice", "a")
			if ev.ID == "" {
				return
			}
			if payload.AttachedClients == nil || *payload.AttachedClients != clients {
				t.Errorf("answered event attached_clients = %v, want %d (%s)", payload.AttachedClients, clients, ev.Description)
			}
			if !authzOpsContain(f.fake, "AttachedClients "+sup) {
				t.Errorf("the answer did not probe %s through newCmdTmux; fake ops = %v", sup, f.fake.ops)
			}
		})
	}

	t.Run("clients-on-another-session-do-not-count", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedDecision(t)
		c := supAttached
		c.clients = 0
		f.as(t, c)
		f.fake.attachedClients[session.SessionName("alice")] = 2
		f.expectRefused(t, authzNoOperatorLine, "", "answer", id, "--choice", "a")
	})
}

func authzOpsContain(f *fakeTmux, op string) bool {
	for _, o := range f.ops {
		if o == op {
			return true
		}
	}
	return false
}

func TestDecisionAuthority_ViaRefusedInSupervisorSession(t *testing.T) {
	var supAttached authzCaller
	for _, c := range authzCallers() {
		if c.name == "sup-attached" {
			supAttached = c
		}
	}
	for _, verb := range []string{"answer", "rephrase"} {
		for _, label := range []string{"web", "chat"} {
			t.Run(verb+"/via-"+label, func(t *testing.T) {
				f := newAuthzFixture(t)
				id := f.seedDecision(t)
				f.as(t, supAttached)
				rest := []string{"--choice", "a"}
				evType := "answered"
				if verb == "rephrase" {
					rest = []string{"--asked", "Plainer"}
					evType = "rephrase-requested"
				}
				f.expectRefused(t, authzViaInSupRefusal, "", append([]string{verb, id, "--via", label}, rest...)...)
				// The same caller without --via is accepted, so the refusal came from the flag alone
				// and the flag's Changed state did not leak into the next invocation.
				f.expectAccepted(t, evType, "supervisor", "chat", "", append([]string{verb, id}, rest...)...)
			})
		}
	}
}

type authzListJSON struct {
	State string `json:"state"`
	Open  []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"open"`
	Decided []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"decided"`
}

func TestDecisionAuthority_ReopenOperatorOnly(t *testing.T) {
	callers := map[string]authzCaller{}
	for _, c := range authzCallers() {
		callers[c.name] = c
	}

	for _, name := range []string{"sup-attached", "sup-0", "agent", "agent-via-tmux"} {
		t.Run("answered/"+name+"-refused", func(t *testing.T) {
			f := newAuthzFixture(t)
			id := f.seedAnswered(t)
			f.as(t, callers[name])
			f.expectRefused(t, authzReopenRefusal, "", "reopen", id, "--reason", "I meant b")
		})
	}

	t.Run("answered/operator-reopens", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedAnswered(t)
		f.as(t, callers["operator"])
		ev, _ := f.expectAccepted(t, "reopened", "operator", "cli", "", "reopen", id, "--reason", "I meant b")
		if ev.ID == "" {
			return
		}
		if ev.Parent != id {
			t.Errorf("reopened event parent = %q, want %q", ev.Parent, id)
		}
		out, err := execDecision(t, "", "list", "--json", "--id", id)
		if err != nil {
			t.Fatalf("list --json --id %s: %v", id, err)
		}
		var got authzListJSON
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("list --json is not JSON: %v\n%s", err, out)
		}
		if got.State != "ok" || len(got.Open) != 1 || got.Open[0].ID != id || got.Open[0].Status != "open" || len(got.Decided) != 0 {
			t.Errorf("after reopen, list --id %s = %+v, want the decision under open with status open", id, got)
		}
	})

	t.Run("settled/operator-reopens", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedSettled(t)
		f.as(t, callers["operator"])
		if ev, _ := f.expectAccepted(t, "reopened", "operator", "cli", "", "reopen", id, "--reason", "that reply was not the answer"); ev.ID == "" {
			return
		}
		out, err := execDecision(t, "", "list", "--json", "--id", id)
		if err != nil {
			t.Fatalf("list --json --id %s: %v", id, err)
		}
		var got authzListJSON
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("list --json is not JSON: %v\n%s", err, out)
		}
		if got.State != "ok" || len(got.Open) != 1 || got.Open[0].ID != id || got.Open[0].Status != "open" || len(got.Decided) != 0 {
			t.Errorf("after reopen, list --id %s = %+v, want the settled decision back under open with status open", id, got)
		}
	})

	t.Run("settled/sup-0-refused", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedSettled(t)
		f.as(t, callers["sup-0"])
		f.expectRefused(t, authzReopenRefusal, "", "reopen", id, "--reason", "that reply was not the answer")
	})

	t.Run("unanswered/operator-refused", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedDecision(t)
		f.as(t, callers["operator"])
		f.expectRefused(t, "decision "+id+" has no answer to reopen", "", "reopen", id, "--reason", "I meant b")
	})

	t.Run("withdrawn/operator-refused", func(t *testing.T) {
		f := newAuthzFixture(t)
		id := f.seedAnswered(t)
		f.seedEvent(t, id, decision.WithdrawnEvent{Actor: "supervisor", Via: "chat", Reason: "branch deleted", AnswerUndelivered: true})
		f.as(t, callers["operator"])
		f.expectRefused(t, "decision "+id+" was withdrawn (branch deleted)", "", "reopen", id, "--reason", "I meant b")
	})
}

func TestDecisionAuthority_RaiseRefusedForOperator(t *testing.T) {
	raise := []string{"raise", "--title", "Parser release", "--question", "Ship it?", "--option", "a=Yes", "--option", "b=No"}
	operators := []authzCaller{
		{name: "operator"},
		{name: "operator-in-agent-dir", dir: "alice"},
		{name: "operator-in-non-af-tmux", tmux: true, session: "mysession", dir: "alice"},
		{name: "operator-in-test-session", tmux: true, session: "af-test-abc123-supervisor", dir: "alice"},
	}
	for _, c := range operators {
		t.Run(c.name, func(t *testing.T) {
			f := newAuthzFixture(t)
			f.as(t, c)
			f.expectRefused(t, authzRaiseRefusal, "", raise...)
			if n := len(f.snapshot(t)); n != 0 {
				t.Errorf("store holds %d record(s) after a refused raise, want 0", n)
			}
		})
	}

	t.Run("json-envelope", func(t *testing.T) {
		f := newAuthzFixture(t)
		f.as(t, operators[0])
		out, err := execDecision(t, "", append(raise, "--json")...)
		if err != nil {
			t.Fatalf("raise --json exited non-zero (%v); a --json refusal exits 0 with state refused", err)
		}
		var env decisionVerbJSON
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
			t.Fatalf("raise --json output is not the envelope: %v\n%q", err, out)
		}
		if env.State != decisionStateRefused || env.Reason != authzRaiseRefusal || env.ID != "" {
			t.Errorf("raise --json envelope = %+v, want state %q reason %q id \"\"", env, decisionStateRefused, authzRaiseRefusal)
		}
		if n := len(f.snapshot(t)); n != 0 {
			t.Errorf("store holds %d record(s) after a refused raise, want 0", n)
		}
	})
}
