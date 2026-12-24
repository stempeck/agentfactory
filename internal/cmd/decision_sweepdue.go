package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
)

const decisionSweepDueSubject = "DECISION SWEEP DUE"

var pollDecisionSweepFn = pollDecisionSweep

// lastDecisionSweepWakeAt is a package var because watchdogTick's signature is frozen, so per-interval
// state has nowhere else to live.
var lastDecisionSweepWakeAt time.Time

// resetDecisionSweepWake clears the interval. Production never calls it, but a test binary runs every
// case in one process, so without it a case that wakes the supervisor silences the next case's poll,
// which would then pass or fail for a reason unrelated to what it asserts.
func resetDecisionSweepWake() { lastDecisionSweepWakeAt = time.Time{} }

// pollDecisionSweep wakes the supervisor when its newest sweep is older than the interval. The cheap
// checks come first, so a factory without a live supervisor of its own never reaches tmux or the store.
func pollDecisionSweep(root string, now time.Time) {
	if !lastDecisionSweepWakeAt.IsZero() && now.Sub(lastDecisionSweepWakeAt) < decisionSweepInterval {
		return
	}
	agents, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		return
	}
	if _, ok := agents.Agents[escalationTarget]; !ok {
		return
	}
	tx := newCmdTmux()
	name := session.SessionName(escalationTarget)
	if live, err := tx.HasSession(name); err != nil || !live || sessionForeignRoot(tx, name, root) {
		return
	}

	ctx := context.Background()
	store, err := newIssueStoreAt(root, os.Getenv("AF_ACTOR"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "watchdog: decision sweep: %v\n", err)
		return
	}
	sweeps, err := unguardedDecisionStore(store).List(ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelSweep}})
	if err != nil {
		fmt.Fprintf(os.Stderr, "watchdog: decision sweep: %v\n", err)
		return
	}
	if newest, found := decisionNewestSweep(sweeps); found && now.Sub(newest.CreatedAt) < decisionSweepInterval {
		return
	}

	_, err = decisionWake(ctx, store, root, decisionSweepDueSubject)
	lastDecisionSweepWakeAt = now
	if err != nil {
		fmt.Fprintf(os.Stderr, "watchdog: decision sweep wake: %v\n", err)
	}
}

var decisionHoldingFn = decisionAgentHolding

// decisionAgentHolding reports whether agent is waiting on a blocking decision it raised from the step
// it is still on. Every error answers false: a missed skip costs one nudge or one progress-backstop
// recycle, a wrong skip leaves a stuck agent unwatched.
func decisionAgentHolding(root, agent string) bool {
	store, err := newIssueStoreAt(root, os.Getenv("AF_ACTOR"))
	if err != nil {
		return false
	}
	ctx := context.Background()
	dstore := unguardedDecisionStore(store)
	records, err := dstore.List(ctx, issuestore.Filter{Assignee: decision.Assignee,
		Labels: []string{decision.LabelDecision, decision.LabelRaisedByPrefix + agent}})
	if err != nil {
		return false
	}
	for _, rec := range records {
		events, err := dstore.List(ctx, issuestore.Filter{Assignee: decision.Assignee, Parent: rec.ID,
			Labels: []string{decision.LabelEvent}})
		if err != nil {
			return false
		}
		d, err := decision.Fold(rec, events)
		if err != nil {
			return false
		}
		if !d.Blocking || (d.Status != decision.StatusOpen && d.Status != decision.StatusRephrasing) {
			continue
		}
		holding, err := decisionHolding(ctx, dstore, root, agent, d.Run)
		if err != nil {
			return false
		}
		if holding {
			return true
		}
	}
	return false
}
