//go:build !integration

package cmd

import (
	"context"
	"errors"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

// The spec-named entry points that later phases call directly (File 4, File 6; Phase 2's M12 needs
// decisionHolding for the gate delivery rule) are pinned here, since no Phase 1 verb reaches them by name.

func TestDecisionHolding_RunCurrentAndStepOpen(t *testing.T) {
	f := dlSetup(t)
	ctx := context.Background()
	run := f.formulaRun("alice", "web-design", "")

	holding, err := decisionHolding(ctx, f.store, f.root, "alice", run)
	if err != nil || !holding {
		t.Fatalf("open instance and open step: holding = %v, %v; want true", holding, err)
	}
	if holding, err := decisionHolding(ctx, f.store, f.root, "bob", run); err != nil || holding {
		t.Errorf("an agent whose hooked_formula is not the run: holding = %v, %v; want false", holding, err)
	}
	f.close(run.Step, "")
	if holding, err := decisionHolding(ctx, f.store, f.root, "alice", run); err != nil || holding {
		t.Errorf("step closed, run still current: holding = %v, %v; want false", holding, err)
	}
	f.close(run.Instance, config.CloseReasonFormulaComplete)
	if holding, err := decisionHolding(ctx, f.store, f.root, "alice", run); err != nil || holding {
		t.Errorf("instance closed: holding = %v, %v; want false", holding, err)
	}
}

func TestDecisionBranchTenants_ByMetaBranch(t *testing.T) {
	f := dlSetup(t)
	f.worktree("wt-1", "alice", "feat/x", "alice", "bob")
	f.tenant("alice", "wt-1", "wt-1")
	f.tenant("bob", "wt-1", "wt-1")
	f.tenant("carol", "wt-1", "wt-stale")

	tenants, err := decisionBranchTenants(context.Background(), f.store, f.root, "feat/x")
	if err != nil {
		t.Fatalf("decisionBranchTenants: %v", err)
	}
	got := map[string]bool{}
	for _, tn := range tenants {
		got[tn.Agent] = tn.Creator
	}
	if len(got) != 2 || !got["alice"] || got["bob"] {
		t.Errorf("tenants of feat/x = %+v, want alice (the creator) and bob, not carol (stale worktree_id)", tenants)
	}
	if other, err := decisionBranchTenants(context.Background(), f.store, f.root, "feat/other"); err != nil || len(other) != 0 {
		t.Errorf("tenants of an unworked branch = %+v, %v; want none", other, err)
	}
}

func TestChatDoor_NeedsAnAttachedClient(t *testing.T) {
	root, fake, _ := dvSetup(t)
	wd := dvAgentDir(root, "supervisor")
	sess := session.SessionName("supervisor")

	dvAsSupervisor(t, root, fake, 0)
	if !supervisorSession(wd, root) || chatDoor(wd, root) {
		t.Errorf("0 clients: supervisorSession = %v, chatDoor = %v; want true, false (M1)", supervisorSession(wd, root), chatDoor(wd, root))
	}
	fake.attachedClients[sess] = 1
	if !chatDoor(wd, root) {
		t.Errorf("1 client: chatDoor = false, want true")
	}
	fake.attachedClientsErr[sess] = errors.New("probe failed")
	if chatDoor(wd, root) {
		t.Errorf("probe error: chatDoor = true, want false (fails closed, RL-16)")
	}
}

func TestDecisionCaller_OperatorContext(t *testing.T) {
	root, _, _ := dvSetup(t)
	dvAsOperator(t, root)
	cmd, _, err := rootCmd.Find([]string{"decision", "note"})
	if err != nil {
		t.Fatal(err)
	}
	door, actor, via, err := decisionCaller(cmd, "note")
	if err != nil || door != decisionDoorOperator || actor != "operator" || via != "cli" {
		t.Errorf("decisionCaller in operator context = %q, %q, %q, %v; want operator, operator, cli", door, actor, via, err)
	}
}
