package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/session"
)

// stoppedFactory builds a factory whose agents have no tmux session, which is every agent's state
// after a restart. The store's actor is another agent, as it is for the console's listing process.
func stoppedFactory(t *testing.T, agents ...string) *memstore.Store {
	t.Helper()
	dir := setupTestFactoryForStep(t)
	t.Chdir(dir)
	writeAgentsJSON(t, dir, agentsBody(agents...))
	mem := installMemStoreWithActor(t, "manager")
	stepClock(mem)
	installFakeTmuxPresent(t)
	return mem
}

func agentsBody(names ...string) string {
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, `"`+n+`":{"type":"autonomous","description":"d","formula":"declared"}`)
	}
	return `{"agents":{` + strings.Join(parts, ",") + `}}`
}

func listRows(t *testing.T) map[string]agentListItem {
	t.Helper()
	out := invokeAgentsList(t)
	var items []agentListItem
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &items); err != nil {
		t.Fatalf("af agents list did not print a JSON array: %q (%v)", out, err)
	}
	rows := make(map[string]agentListItem, len(items))
	for _, it := range items {
		rows[it.Name] = it
	}
	return rows
}

func rowOf(t *testing.T, rows map[string]agentListItem, name string) agentListItem {
	t.Helper()
	row, ok := rows[name]
	if !ok {
		t.Fatalf("no row for %s in %v", name, rows)
	}
	return row
}

func seedInstance(t *testing.T, store issuestore.Store, agent, formula string) issuestore.Issue {
	t.Helper()
	inst, err := store.Create(t.Context(), issuestore.CreateParams{
		Type:     issuestore.TypeEpic,
		Title:    "Formula: " + formula,
		Labels:   []string{"formula-instance"},
		Assignee: agent,
	})
	if err != nil {
		t.Fatalf("seed instance: %v", err)
	}
	return inst
}

func seedStep(t *testing.T, store issuestore.Store, parent, agent, title string) issuestore.Issue {
	t.Helper()
	step, err := store.Create(t.Context(), issuestore.CreateParams{
		Type:     issuestore.TypeTask,
		Parent:   parent,
		Title:    title,
		Labels:   []string{"formula-step"},
		Assignee: agent,
	})
	if err != nil {
		t.Fatalf("seed step: %v", err)
	}
	return step
}

// stepClock gives every stamp a later time than the one before, so the creation order these
// fixtures depend on does not vary with how fast the host creates beads.
func stepClock(mem *memstore.Store) {
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mem.SetClock(func() time.Time {
		stamp = stamp.Add(time.Second)
		return stamp
	})
}

// blockOutside makes step wait on an open bead outside its instance, so no step of the
// instance is ready while the formula is still in flight.
func blockOutside(t *testing.T, store issuestore.Store, agent, stepID string) {
	t.Helper()
	blocker, err := store.Create(t.Context(), issuestore.CreateParams{
		Type:     issuestore.TypeTask,
		Title:    "outside blocker",
		Assignee: agent,
	})
	if err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	if err := store.DepAdd(t.Context(), stepID, blocker.ID); err != nil {
		t.Fatalf("dep add: %v", err)
	}
}

func closeBead(t *testing.T, store issuestore.Store, id string) {
	t.Helper()
	if err := store.Close(t.Context(), id, ""); err != nil {
		t.Fatalf("close %s: %v", id, err)
	}
}

// seedChainedSteps creates an instance of twelve step beads, each depending on the one before,
// with the first four closed and the fifth also waiting on an open bead outside the instance; the
// fifth is the step the instance is waiting at.
func seedChainedSteps(t *testing.T, store issuestore.Store, agent, formula string) []issuestore.Issue {
	t.Helper()
	inst := seedInstance(t, store, agent, formula)
	steps := make([]issuestore.Issue, 12)
	for k := range steps {
		steps[k] = seedStep(t, store, inst.ID, agent, "Step: "+string(rune('A'+k)))
		if k > 0 {
			if err := store.DepAdd(t.Context(), steps[k].ID, steps[k-1].ID); err != nil {
				t.Fatalf("dep add: %v", err)
			}
		}
	}
	// A creation-time tie is broken by id, so with a tie a rule that trusted list order could
	// pass by luck.
	for k := 1; k < len(steps); k++ {
		requireCreatedAfter(t, steps[k-1], steps[k])
	}
	for _, s := range steps[:4] {
		closeBead(t, store, s.ID)
	}
	blockOutside(t, store, agent, steps[4].ID)
	return steps
}

func requireCreatedAfter(t *testing.T, earlier, later issuestore.Issue) {
	t.Helper()
	if !later.CreatedAt.After(earlier.CreatedAt) {
		t.Fatalf("fixture: %s was not created after %s", later.ID, earlier.ID)
	}
}

func assertStopped(t *testing.T, row agentListItem) {
	t.Helper()
	if row.Running || row.Status != "stopped" {
		t.Errorf("%s: running=%v status=%q, want running=false status=stopped", row.Name, row.Running, row.Status)
	}
}

func assertOpenStep(t *testing.T, row agentListItem, id, title string) {
	t.Helper()
	if row.OpenStepID != id || row.OpenStepTitle != title {
		t.Errorf("%s: open_step = (%q, %q), want (%q, %q)", row.Name, row.OpenStepID, row.OpenStepTitle, id, title)
	}
}

func TestAgentsList_StoppedAgent_OpenStep(t *testing.T) {
	t.Run("ready_step", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		inst := seedInstance(t, mem, "alice", "f")
		step := seedStep(t, mem, inst.ID, "alice", "Step: Build it")

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		if row.StepState != "ready" || row.StepID != step.ID || row.StepTitle != step.Title {
			t.Errorf("step = (%q, %q, %q), want (ready, %q, %q)", row.StepState, row.StepID, row.StepTitle, step.ID, step.Title)
		}
		assertOpenStep(t, row, step.ID, step.Title)
	})

	t.Run("blocked_step", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		inst := seedInstance(t, mem, "alice", "f")
		step := seedStep(t, mem, inst.ID, "alice", "Step: Wait for review")
		blockOutside(t, mem, "alice", step.ID)

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		if row.StepState != "blocked" || row.StepID != "" {
			t.Errorf("step_state=%q step_id=%q, want blocked and empty", row.StepState, row.StepID)
		}
		assertOpenStep(t, row, step.ID, step.Title)
	})

	t.Run("twelve_steps_fifth_blocked", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		steps := seedChainedSteps(t, mem, "alice", "f")
		// The in-memory store lists by id string, where mem-10 sorts before mem-6.
		if steps[4].ID != "mem-6" || steps[8].ID != "mem-10" {
			t.Fatalf("fixture ids %s..%s no longer cross mem-9/mem-10", steps[0].ID, steps[11].ID)
		}

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		if row.StepState != "blocked" {
			t.Errorf("step_state = %q, want blocked", row.StepState)
		}
		assertOpenStep(t, row, steps[4].ID, steps[4].Title)
	})

	t.Run("ready_own_step_wins_over_earlier_blocked", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		inst := seedInstance(t, mem, "alice", "f")
		early := seedStep(t, mem, inst.ID, "alice", "Step: early but waiting")
		blockOutside(t, mem, "alice", early.ID)
		late := seedStep(t, mem, inst.ID, "alice", "Step: later and ready")
		requireCreatedAfter(t, early, late)

		row := rowOf(t, listRows(t), "alice")
		if row.StepState != "ready" || row.StepID != late.ID {
			t.Fatalf("step = (%q, %q), want (ready, %q)", row.StepState, row.StepID, late.ID)
		}
		assertOpenStep(t, row, late.ID, late.Title)
	})

	// Ready counts an in_progress step whose blockers are closed as ready, so only a blocked one
	// reaches the not-ready branch, where the child list must count it as the own-steps list does.
	t.Run("in_progress_step_not_ready", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		inst := seedInstance(t, mem, "alice", "f")
		closeBead(t, mem, seedStep(t, mem, inst.ID, "alice", "Step: done").ID)
		step := seedStep(t, mem, inst.ID, "alice", "Step: under way")
		if err := mem.SetStatus(step.ID, issuestore.StatusInProgress); err != nil {
			t.Fatalf("set status: %v", err)
		}
		blockOutside(t, mem, "alice", step.ID)

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		if row.StepState != "blocked" {
			t.Errorf("step_state = %q, want blocked: the row names an open step, so the instance is not complete", row.StepState)
		}
		assertOpenStep(t, row, step.ID, step.Title)
	})

	t.Run("all_complete", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		inst := seedInstance(t, mem, "alice", "f")
		closeBead(t, mem, seedStep(t, mem, inst.ID, "alice", "Step: done").ID)

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		if row.StepState != "all_complete" {
			t.Errorf("step_state = %q, want all_complete", row.StepState)
		}
		assertOpenStep(t, row, "", "")
	})

	t.Run("no_instance", func(t *testing.T) {
		stoppedFactory(t, "alice")

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		if row.StepState != "no_formula" {
			t.Errorf("step_state = %q, want no_formula", row.StepState)
		}
		assertOpenStep(t, row, "", "")
	})

	t.Run("newer_instance_finished", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		older := seedInstance(t, mem, "alice", "older")
		open := seedStep(t, mem, older.ID, "alice", "Step: still open")
		newer := seedInstance(t, mem, "alice", "newer")
		closeBead(t, mem, seedStep(t, mem, newer.ID, "alice", "Step: done").ID)
		requireCreatedAfter(t, older, newer)

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		assertOpenStep(t, row, open.ID, open.Title)
		if row.Formula != "older" {
			t.Errorf("formula = %q, want the in-flight instance's \"older\"", row.Formula)
		}
	})

	t.Run("other_agent_step_only", func(t *testing.T) {
		mem := stoppedFactory(t, "alice")
		inst := seedInstance(t, mem, "alice", "f")
		seedStep(t, mem, inst.ID, "bob", "Step: bob's work")

		row := rowOf(t, listRows(t), "alice")
		assertStopped(t, row)
		assertOpenStep(t, row, "", "")
	})
}

var errInjectedRead = errors.New("injected store read failure")

// stepReadFailStore fails one of populateAgentStep's reads for one agent's instance and counts
// how often it fired, so a predicate that never matches cannot pass for one that works.
type stepReadFailStore struct {
	issuestore.Store
	site   string
	agent  string
	instID string
	fired  int
}

func (s *stepReadFailStore) List(ctx context.Context, f issuestore.Filter) ([]issuestore.Issue, error) {
	if s.failsList(f) {
		s.fired++
		return nil, errInjectedRead
	}
	return s.Store.List(ctx, f)
}

func (s *stepReadFailStore) Ready(ctx context.Context, f issuestore.Filter) (issuestore.ReadyResult, error) {
	if s.site == "ready" && f.MoleculeID == s.instID {
		s.fired++
		return issuestore.ReadyResult{}, errInjectedRead
	}
	return s.Store.Ready(ctx, f)
}

func (s *stepReadFailStore) failsList(f issuestore.Filter) bool {
	switch s.site {
	case "instance_list":
		return slices.Contains(f.Labels, "formula-instance") && f.Assignee == s.agent
	case "own_steps":
		return f.Parent == s.instID && f.Assignee == s.agent && !f.IncludeAllAgents
	case "not_ready_children":
		return f.Parent == s.instID && f.IncludeAllAgents
	case "carrier_list_stays_fail_open":
		return slices.Contains(f.Labels, resolvedVarsInstanceLabel(s.instID))
	}
	return false
}

func TestAgentsList_StepReadFailure_IsError(t *testing.T) {
	cases := []struct {
		site        string
		notReady    bool
		wantFormula string
	}{
		{site: "instance_list", wantFormula: "declared"},
		{site: "own_steps", wantFormula: "declared"},
		{site: "ready", wantFormula: "f-alice"},
		{site: "not_ready_children", notReady: true, wantFormula: "f-alice"},
	}
	for _, c := range cases {
		t.Run(c.site, func(t *testing.T) {
			fs := failingStepStore(t, c.site, "alice", "bob")
			inst := seedInstance(t, fs.Store, "alice", "f-alice")
			fs.instID = inst.ID
			step := seedStep(t, fs.Store, inst.ID, "alice", "Step: alice's work")
			if c.notReady {
				blockOutside(t, fs.Store, "alice", step.ID)
			}
			bobStep := seedHealthyAgent(t, fs.Store, "bob")

			rows := listRows(t)
			if fs.fired == 0 {
				t.Fatalf("%s: the failure was never injected", c.site)
			}
			row := rowOf(t, rows, "alice")
			assertStopped(t, row)
			if row.StepState != "error" {
				t.Errorf("step_state = %q, want error: a failed read must not read as nothing open", row.StepState)
			}
			if row.StepID != "" || row.StepTitle != "" {
				t.Errorf("step = (%q, %q), want empty on an error row", row.StepID, row.StepTitle)
			}
			assertOpenStep(t, row, "", "")
			if row.Formula != c.wantFormula {
				t.Errorf("formula = %q, want %q", row.Formula, c.wantFormula)
			}
			bob := rowOf(t, rows, "bob")
			if bob.StepState != "ready" || bob.OpenStepID != bobStep.ID {
				t.Errorf("bob = (%q, %q), want (ready, %q): one agent's failed read must not touch another row", bob.StepState, bob.OpenStepID, bobStep.ID)
			}
		})
	}

	t.Run("carrier_list_stays_fail_open", func(t *testing.T) {
		fs := failingStepStore(t, "carrier_list_stays_fail_open", "alice")
		inst := seedInstance(t, fs.Store, "alice", "f-alice")
		fs.instID = inst.ID
		step := seedStep(t, fs.Store, inst.ID, "alice", "Step: alice's work")
		if _, err := fs.Store.Create(t.Context(), issuestore.CreateParams{
			Type: issuestore.TypeTask, Title: "resolved-vars",
			Description: `{"issue":"809"}`, Assignee: "alice",
			Labels: []string{resolvedVarsLabel, resolvedVarsInstanceLabel(inst.ID)},
		}); err != nil {
			t.Fatalf("seed carrier: %v", err)
		}

		row := rowOf(t, listRows(t), "alice")
		if fs.fired == 0 {
			t.Fatalf("the carrier read failure was never injected")
		}
		if row.StepState != "ready" || row.StepID != step.ID || row.OpenStepID != step.ID {
			t.Errorf("row = (%q, %q, %q), want (ready, %q, %q): the inputs read stays fail-open", row.StepState, row.StepID, row.OpenStepID, step.ID, step.ID)
		}
		if len(row.Inputs) != 0 {
			t.Errorf("inputs = %v, want the empty fallback after the carrier read failed", row.Inputs)
		}
	})
}

func failingStepStore(t *testing.T, site, agent string, agents ...string) *stepReadFailStore {
	t.Helper()
	dir := setupTestFactoryForStep(t)
	t.Chdir(dir)
	writeAgentsJSON(t, dir, agentsBody(append([]string{agent}, agents...)...))
	fs := &stepReadFailStore{Store: memstore.NewWithActor("manager"), site: site, agent: agent}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(string, string) (issuestore.Store, error) { return fs, nil }
	newIssueStoreAt = func(string, string) (issuestore.Store, error) { return fs, nil }
	t.Cleanup(func() { newIssueStore, newIssueStoreAt = orig, origAt })
	installFakeTmuxPresent(t)
	return fs
}

func seedHealthyAgent(t *testing.T, store issuestore.Store, agent string) issuestore.Issue {
	t.Helper()
	inst := seedInstance(t, store, agent, "f-"+agent)
	return seedStep(t, store, inst.ID, agent, "Step: "+agent+"'s work")
}

// The card offers Up exactly when af up would find open work to resume; the two must ask the
// same question of the store.
func TestAgentsList_OpenStepAgreesWithUpResume(t *testing.T) {
	cases := []struct {
		name     string
		seed     func(t *testing.T, mem *memstore.Store) string
		wantOpen bool
	}{
		{"in_flight", func(t *testing.T, mem *memstore.Store) string {
			return seedStep(t, mem, seedInstance(t, mem, "alice", "f").ID, "alice", "Step: a").ID
		}, true},
		{"finished", func(t *testing.T, mem *memstore.Store) string {
			inst := seedInstance(t, mem, "alice", "f")
			closeBead(t, mem, seedStep(t, mem, inst.ID, "alice", "Step: a").ID)
			closeBead(t, mem, inst.ID)
			return ""
		}, false},
		{"legacy_open_all_children_closed", func(t *testing.T, mem *memstore.Store) string {
			inst := seedInstance(t, mem, "alice", "f")
			closeBead(t, mem, seedStep(t, mem, inst.ID, "alice", "Step: a").ID)
			return ""
		}, false},
		{"newer_finished_older_in_flight", func(t *testing.T, mem *memstore.Store) string {
			older := seedInstance(t, mem, "alice", "older")
			open := seedStep(t, mem, older.ID, "alice", "Step: a")
			newer := seedInstance(t, mem, "alice", "newer")
			requireCreatedAfter(t, older, newer)
			closeBead(t, mem, seedStep(t, mem, newer.ID, "alice", "Step: b").ID)
			return open.ID
		}, true},
		{"step_assigned_to_another_agent", func(t *testing.T, mem *memstore.Store) string {
			seedStep(t, mem, seedInstance(t, mem, "alice", "f").ID, "bob", "Step: bob's")
			return ""
		}, false},
		{"two_in_flight", func(t *testing.T, mem *memstore.Store) string {
			first := seedInstance(t, mem, "alice", "first")
			seedStep(t, mem, first.ID, "alice", "Step: a")
			second := seedInstance(t, mem, "alice", "second")
			requireCreatedAfter(t, first, second)
			return seedStep(t, mem, second.ID, "alice", "Step: b").ID
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mem := installMemStoreWithActor(t, "manager")
			stepClock(mem)
			wantStep := c.seed(t, mem)

			item := agentListItem{StepState: "no_formula", Inputs: map[string]string{}}
			populateAgentStep(context.Background(), mem, "alice", &item)
			res := reconstructHookedFormula(context.Background(), t.TempDir(), "alice", io.Discard, io.Discard)

			if (item.OpenStepID != "") != (res.OpenCount >= 1) {
				t.Errorf("open_step_id=%q but af up found %d in-flight instance(s): the card and the start disagree", item.OpenStepID, res.OpenCount)
			}
			if (item.OpenStepID != "") != c.wantOpen {
				t.Errorf("open_step_id=%q, want open=%v", item.OpenStepID, c.wantOpen)
			}
			if wantStep != "" && item.OpenStepID != wantStep {
				t.Errorf("open_step_id = %q, want %q", item.OpenStepID, wantStep)
			}
			if c.name == "two_in_flight" && (!res.Ambiguous || res.OpenCount != 2) {
				t.Errorf("af up = %+v, want Ambiguous with OpenCount 2", res)
			}
		})
	}
}

// An older open instance with an unfinished own step is the agent's in-flight work even when a
// newer instance has nothing left open; the row describes it, for a running agent too.
func TestAgentsList_InFlightInstanceChosen_RunningRow(t *testing.T) {
	dir := setupTestFactoryForStep(t)
	t.Chdir(dir)
	writeAgentsJSON(t, dir, agentsBody("alice"))
	mem := installMemStoreWithActor(t, "manager")
	stepClock(mem)
	installFakeTmuxPresent(t, session.SessionName("alice"))

	older := seedInstance(t, mem, "alice", "older")
	step := seedStep(t, mem, older.ID, "alice", "Step: in flight")
	newer := seedInstance(t, mem, "alice", "newer")
	closeBead(t, mem, seedStep(t, mem, newer.ID, "alice", "Step: done").ID)
	requireCreatedAfter(t, older, newer)

	row := rowOf(t, listRows(t), "alice")
	if !row.Running || row.Status != "working" {
		t.Errorf("running=%v status=%q, want running working", row.Running, row.Status)
	}
	if row.StepState != "ready" || row.StepID != step.ID || row.OpenStepID != step.ID {
		t.Errorf("row = (%q, %q, %q), want (ready, %q, %q)", row.StepState, row.StepID, row.OpenStepID, step.ID, step.ID)
	}
	if row.Formula != "older" {
		t.Errorf("formula = %q, want \"older\"", row.Formula)
	}
}
