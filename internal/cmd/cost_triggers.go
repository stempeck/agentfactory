package cmd

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

const (
	// costDoneSettleSlice runs inside the closing request's own tool call, so every millisecond of
	// it lands on the between-steps line the settle itself measures; one transcript scan is about
	// 30 ms per 8.4 MB (discovery §6), so 300 ms covers the caller and a few roster agents.
	costDoneSettleSlice = 300 * time.Millisecond

	// costTickSettleSlice must finish well inside the 30 s tick (watchdogTickSecs) because the
	// heartbeat is written after it. Each transcript is read at most up to startupTranscriptScanCap
	// per tick, the startup scan's precedent, so a scope in a larger transcript is left to af done,
	// af improvement complete and the read verbs (RL-6's stated residual).
	costTickSettleSlice = 2 * time.Second
)

const costTickSliceWarning = "warning: the watchdog's %s cost settle slice ran out; the remaining scopes stay pending for a later trigger\n"

type costSettleResult struct {
	Committed      int
	Pending        int
	Exhausted      bool
	SkippedOverCap int
	Warnings       []string
}

func (r *costSettleResult) add(o costSettleResult) {
	r.Committed += o.Committed
	r.Pending += o.Pending
	r.Exhausted = r.Exhausted || o.Exhausted
	r.SkippedOverCap += o.SkippedOverCap
	r.Warnings = append(r.Warnings, o.Warnings...)
}

// settleAgentCost settles the calling agent's owed scopes first, then the roster's oldest pending
// ones, inside budget. Callers settle only with the gate on, because a gate-off verb must do nothing
// new. A settle never fails or crashes the verb that triggered it, so a panic is reported in
// appendTelemetryRecord's form and swallowed.
//
// The deadline is wall-clock from the call, never from now: now is the instant the scopes are
// judged at, which a caller may set anywhere, while the budget is the time this process may spend.
func settleAgentCost(ctx context.Context, root, agent string, now time.Time, budget time.Duration) costSettleResult {
	return settleAgentCostCapped(ctx, root, agent, now, budget, 0)
}

// settleAgentCostCapped is settleAgentCost with a per-transcript size cap (0 = none): only the
// tick passes one, so a transcript past it is left to a trigger that can read it whole.
func settleAgentCostCapped(ctx context.Context, root, agent string, now time.Time, budget time.Duration, maxTranscriptBytes int64) (res costSettleResult) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "warning: could not settle cost telemetry: %v\n", r)
		}
	}()
	deadline := time.Now().Add(budget)

	settleOne := func(name string) {
		got, err := settleAgentScopes(root, name, now, deadline, maxTranscriptBytes)
		res.add(got)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not settle %s cost telemetry: %v\n", name, err)
		}
	}
	if agent != "" {
		settleOne(agent)
	}
	for _, name := range costRosterOldestFirst(config.TelemetryDir(root), agent) {
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			res.Exhausted = true
			break
		}
		settleOne(name)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	return res
}

// costRosterOldestFirst lists the agents with records on disk other than skip, the one
// whose read bound is oldest first; an agent never settled has no bound and so is oldest of all.
func costRosterOldestFirst(telemetryDir, skip string) []string {
	agents, err := telemetry.RecordAgents(telemetryDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not list the agents to settle cost telemetry for: %v\n", err)
		return nil
	}
	type pending struct {
		name string
		from time.Time
	}
	roster := make([]pending, 0, len(agents))
	for _, name := range agents {
		if name == skip {
			continue
		}
		var from time.Time
		if st, ok, err := telemetry.ReadCostState(telemetryDir, name); err == nil && ok {
			from, _ = time.Parse(telemetry.TimestampLayout, st.ReadFrom)
		}
		roster = append(roster, pending{name, from})
	}
	sort.SliceStable(roster, func(i, j int) bool { return roster[i].from.Before(roster[j].from) })
	names := make([]string, len(roster))
	for i, p := range roster {
		names[i] = p.name
	}
	return names
}

var pollCostSettleFn = pollCostSettle

// pollCostSettle is the watchdog tick's settle. It reads the gate itself, once, and returns
// before anything touches the telemetry directory when it is off.
func pollCostSettle(root string, now time.Time) {
	if !telemetryFactoryEnabled(root) {
		return
	}
	if res := settleAgentCostCapped(context.Background(), root, "", now, costTickSettleSlice, startupTranscriptScanCap); res.Exhausted {
		fmt.Fprintf(os.Stderr, costTickSliceWarning, costTickSettleSlice)
	}
}

// recordRunBoundary writes the cost_boundary of a reset that ends the run recorded in agentDir's
// .runtime. It must run before the reset closes the beads and removes .runtime, which are
// the only places the run and its open step are named. No hooked formula means no run in
// progress, and its last session ends it instead.
func recordRunBoundary(root, agentDir, agent, verb string) {
	instanceID := readHookedFormulaID(agentDir)
	if instanceID == "" {
		return
	}
	primed, _, _ := strings.Cut(readStepPrimed(agentDir), ":")
	scope, stepID := costOpenScope(root, agent, instanceID, primed)
	appendCostBoundary(root, agentDir, agent, verb, instanceID, scope, stepID)
}

// costOpenScope names the scope open in the run at this instant. step_primed outlives the
// close of its step until the next prime, so a primed step with a step_end is over and the run is
// in the line after it.
func costOpenScope(root, agent, instanceID, primedStepID string) (scope, stepID string) {
	if primedStepID == "" {
		return telemetry.ScopeBeforeFirstStep, ""
	}
	recs, _, err := telemetry.ReadEvents(config.TelemetryDir(root), telemetry.Filter{Agent: agent, InstanceID: instanceID})
	if err == nil {
		for _, r := range recs {
			if r.Event == telemetry.EventStepEnd && r.StepID == primedStepID {
				return telemetry.ScopeAfterLastStep, ""
			}
		}
	}
	return telemetry.ScopeStep, primedStepID
}

// appendCostBoundary is the one cost_boundary writer. Its verb is what the settle reads to tell a
// boundary that ends only its step ("bead close") from one that ends the run ("down", "sling").
// The ts is the wall clock at the reset, which is the instant the scope ended.
func appendCostBoundary(root, agentDir, agent, verb, instanceID, scope, stepID string) {
	ev := telemetryRecordFor(context.Background(), root, agentDir, agent, instanceID, "")
	ev.Event = telemetry.EventCostBoundary
	ev.Verb = verb
	ev.Scope, ev.StepID = scope, stepID
	if err := telemetry.AppendCostEvent(config.TelemetryDir(root), ev); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not record %s telemetry: %v\n", ev.Event, err)
	}
}
