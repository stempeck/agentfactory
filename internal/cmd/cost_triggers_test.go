package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// trigFinishedRun writes one whole run of agent starting at base: one step "bd-<inst>" whose own
// pane session has requests inside it and has ended (the host end record), so once base+5m plus the
// grading allowance has passed the step is committable exact. It returns the step's scope key.
func trigFinishedRun(f *costfxFactory, agent, inst, sid string, base time.Time) costfxScopeKey {
	f.t.Helper()
	r := f.run(agent, inst)
	r.instanceStart(base)
	r.sessionStart(base.Add(time.Second), sid)
	r.step(base.Add(10*time.Second), base.Add(5*time.Minute), "bd-"+inst, 1, sid)
	r.instanceEnd(base.Add(5*time.Minute+time.Second), sid)
	u := costfxU(10, 20, 300, 40, 5)
	f.pane(agent, sid, base.Add(6*time.Minute),
		costfxPrompt(base.Add(11*time.Second), "go"),
		costfxAsst("msg-"+inst+"-1", base.Add(20*time.Second), costfxModel, "end_turn", u),
		costfxAsst("msg-"+inst+"-2", base.Add(3*time.Minute), costfxModel, "end_turn", u),
		costfxHostEnd())
	return costfxScopeKey{Instance: inst, Scope: telemetry.ScopeStep, StepID: "bd-" + inst}
}

func trigCommitted(recs []telemetry.StepEvent, key costfxScopeKey) bool {
	_, ok := costfxFold(recs)[key]
	return ok
}

// trigWallBase is a run start far enough in the past that every scope of trigFinishedRun is past
// both the grading allowance and the force horizon at the real clock the verbs settle with.
func trigWallBase() time.Time {
	return time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Millisecond)
}

func trigSource(t *testing.T, file string) string {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	return string(src)
}

// TestDoneSettlesAfterStamp: af done settles on the more-steps branch only, after the step_end is
// stamped and the admission is asked, and before the boundary handoff (DD K6, RL-57, RL-64).
func TestDoneSettlesAfterStamp(t *testing.T) {
	t.Run("source: one settle between the stamp and the handoff, none on the final branch", func(t *testing.T) {
		src := trigSource(t, "done.go")
		body := functionBody(t, src, "func runDoneCore(")
		if n := strings.Count(body, "settleAgentCost("); n != 1 {
			t.Fatalf("runDoneCore calls settleAgentCost %d times, want exactly once", n)
		}
		call := strings.Index(body, "settleAgentCost(")
		adm := strings.Index(body, "stepAdmission(")
		stamp := strings.Index(body, "ev.Event = telemetry.EventStepEnd")
		appendAt := -1
		if stamp >= 0 {
			if i := strings.Index(body[stamp:], "appendTelemetryRecord("); i >= 0 {
				appendAt = stamp + i
			}
		}
		handoff := strings.Index(body, "if shouldBoundaryHandoff(")
		if adm < 0 || appendAt < 0 || handoff < 0 || !(adm < call && appendAt < call && call < handoff) {
			t.Errorf("settleAgentCost( must follow stepAdmission( and the step_end append and precede if shouldBoundaryHandoff( "+
				"(indexes admission=%d append=%d settle=%d handoff=%d)", adm, appendAt, call, handoff)
		}
		if final := strings.Index(body, "// 6. All complete"); final < 0 {
			t.Error("runDoneCore no longer marks its final branch with // 6. All complete; re-anchor this pin")
		} else if strings.Contains(body[final:], "settleAgentCost(") {
			t.Error("the final branch settles; its scopes are not final yet and its teardown removes the session (RL-57)")
		}
		if strings.Contains(functionBody(t, src, "func sendWorkDoneAndCleanup("), "settleAgentCost(") {
			t.Error("sendWorkDoneAndCleanup settles (RL-57)")
		}
	})

	t.Run("the more-steps close settles the caller's and the roster's finished scopes", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		cfg := costfxGateOn(t, fx.root)
		addAgentToRoster(t, fx.root, "other")
		f := wrFactoryAt(t, fx.root, cfg, map[string]string{
			fx.agent: fx.workDir, "other": config.AgentDir(fx.root, "other"),
		})
		base := trigWallBase()
		own := trigFinishedRun(f, fx.agent, "i0", "sess-i0", base)
		roster := trigFinishedRun(f, "other", "o0", "sess-o0", base.Add(time.Minute))
		installNoopLaunchSession(t)

		runLifecycleVerbs(t, fx)

		end := lastStepEnd(t, fx.root, fx.agent)
		ownCost, rosterCost := f.cost(fx.agent), f.cost("other")
		if !trigCommitted(ownCost, own) {
			t.Errorf("the closing agent's finished step %+v was not committed by its af done", own)
		}
		if !trigCommitted(rosterCost, roster) {
			t.Errorf("the roster agent's finished step %+v was not committed by another agent's af done", roster)
		}
		endTS, err := time.Parse(telemetry.TimestampLayout, end.TS)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range append(wrOfKind(ownCost, telemetry.EventCostSettle), wrOfKind(rosterCost, telemetry.EventCostSettle)...) {
			ts, err := time.Parse(telemetry.TimestampLayout, ev.TS)
			if err != nil || ts.Before(endTS) {
				t.Errorf("cost_settle ts %q precedes the step_end it follows (%q): the settle ran inside the step's window", ev.TS, end.TS)
			}
		}
		if span := telemetryStepSpan(fx.root, fx.agent, end.InstanceID, end.StepID, end.TS); end.DurationMS != span.durationMS {
			t.Errorf("step_end duration_ms = %d, want telemetryStepSpan's %d", end.DurationMS, span.durationMS)
		}
	})

	t.Run("the final close does not settle", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		cfg := costfxGateOn(t, fx.root)
		addAgentToRoster(t, fx.root, "other")
		f := wrFactoryAt(t, fx.root, cfg, map[string]string{
			fx.agent: fx.workDir, "other": config.AgentDir(fx.root, "other"),
		})
		roster := trigFinishedRun(f, "other", "o0", "sess-o0", trigWallBase())
		epic, step := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)

		if err := runDoneCore(t.Context(), fx.workDir, false, ""); err != nil {
			t.Fatalf("af done: %v", err)
		}
		findRecord(t, fx, telemetry.EventInstanceEnd)
		for _, agent := range []string{fx.agent, "other"} {
			if n := len(wrOfKind(f.cost(agent), telemetry.EventCostSettle)); n != 0 {
				t.Errorf("the final close committed %d scopes of %s (RL-57)", n, agent)
			}
		}
		// The positive arm: the roster scope was committable, so the silence above is the branch's.
		f.settle("other", time.Now().UTC())
		if !trigCommitted(f.cost("other"), roster) {
			t.Errorf("control: a direct settle did not commit %+v, so the final-close arm proves nothing", roster)
		}
	})

	t.Run("gate off: no settle and no cost directory", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		cfg := t.TempDir()
		t.Setenv(claudeConfigDirEnv, cfg)
		f := wrFactoryAt(t, fx.root, cfg, map[string]string{fx.agent: fx.workDir})
		trigFinishedRun(f, fx.agent, "i0", "sess-i0", trigWallBase())
		installNoopLaunchSession(t)
		runLifecycleVerbs(t, fx)
		wrNoCostDir(t, fx.root)
	})
}

// trigCostEntryPoints is every function declared in the settle and trigger files plus the names the
// spec forbids in prime.go, so a settle reached through a renamed helper is still caught.
func trigCostEntryPoints(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{"settleAgentCost": true, "pollCostSettle": true, "pollCostSettleFn": true}
	for _, file := range []string{"cost_settle.go", "cost_triggers.go"} {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				names[fn.Name.Name] = true
			}
		}
	}
	return names
}

// TestPrimeDoesNotSettle: af prime is not a trigger, because a settle there would run inside the
// window of the step being primed (DD:337, RL-5).
func TestPrimeDoesNotSettle(t *testing.T) {
	// Parsed before the fixture, which changes into the agent's directory.
	forbidden := trigCostEntryPoints(t)
	prime, err := parser.ParseFile(token.NewFileSet(), "prime.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	fx := newLifecycleFixture(t)
	cfg := costfxGateOn(t, fx.root)
	f := wrFactoryAt(t, fx.root, cfg, map[string]string{fx.agent: fx.workDir})
	finished := trigFinishedRun(f, fx.agent, "i0", "sess-i0", trigWallBase())

	t.Run("a plain and a hook prime write nothing to cost", func(t *testing.T) {
		epic, _ := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		if err := runPrimeInFixture(t); err != nil {
			t.Fatalf("af prime: %v", err)
		}
		wrPrimeHook(t, map[string]string{"session_id": "sess-prime"})

		if _, err := os.Stat(filepath.Join(f.TelemetryDir, "cost")); !os.IsNotExist(err) {
			t.Errorf("af prime touched the cost directory (stat err = %v)", err)
		}
		if n := len(f.cost(fx.agent)); n != 0 {
			t.Errorf("af prime wrote %d cost records", n)
		}
		starts, sessions := 0, 0
		for _, ev := range f.steps(fx.agent) {
			if ev.Event == telemetry.EventStepStart && ev.InstanceID == epic.ID {
				starts++
			}
			if ev.Event == telemetry.EventSessionStart && ev.SessionID == "sess-prime" {
				sessions++
			}
		}
		if starts != 1 || sessions != 1 {
			t.Errorf("af prime recorded %d step_start and %d session_start, want 1 and 1: the fixture did not reach the gate-on block", starts, sessions)
		}
	})

	t.Run("prime.go calls no settle entry point", func(t *testing.T) {
		ast.Inspect(prime, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && forbidden[id.Name] {
				t.Errorf("prime.go names %s; af prime must not settle", id.Name)
			}
			return true
		})
	})

	t.Run("control: the seeded scope is committable", func(t *testing.T) {
		f.settle(fx.agent, time.Now().UTC())
		if !trigCommitted(f.cost(fx.agent), finished) {
			t.Errorf("a direct settle did not commit %+v, so the prime arm's silence proves nothing", finished)
		}
	})
}

// TestWatchdog_TickCallsCostSettleBeforeHeartbeat pins RL-58: one synchronous pollCostSettleFn(root,
// now) beside the startup signal and before the heartbeat, so a heartbeat means the settle finished.
func TestWatchdog_TickCallsCostSettleBeforeHeartbeat(t *testing.T) {
	t.Run("source order", func(t *testing.T) {
		tick := functionBody(t, trigSource(t, "watchdog.go"), "func watchdogTick(")
		startup := strings.Index(tick, "pollStartupSignalFn(root, now)")
		cost := strings.Index(tick, "pollCostSettleFn(root, now)")
		beat := strings.Index(tick, "writeWatchdogHeartbeat(")
		if startup < 0 || cost < 0 || beat < 0 || !(startup < cost && cost < beat) {
			t.Errorf("watchdogTick must call pollStartupSignalFn(root, now) < pollCostSettleFn(root, now) < writeWatchdogHeartbeat( "+
				"(indexes startup=%d cost=%d heartbeat=%d)", startup, cost, beat)
		}
		for _, name := range []string{"pollStartupSignalFn(", "pollCostSettleFn(", "writeWatchdogHeartbeat("} {
			if n := strings.Count(tick, name); n != 1 {
				t.Errorf("watchdogTick calls %s %d times, want once", name, n)
			}
		}
		if strings.Contains(functionBody(t, trigSource(t, "watchdog.go"), "func pollAgents("), "pollCostSettle") {
			t.Error("the cost settle is per tick, not per agent inside pollAgents")
		}
		if strings.Contains(functionBody(t, trigSource(t, "recovery.go"), "func evaluateAgent("), "pollCostSettle") {
			t.Error("the cost settle must not sit inside evaluateAgent, which returns early for halted recovery")
		}
	})

	t.Run("behaviour: after the startup signal, with the same now, before the heartbeat", func(t *testing.T) {
		root := newTestFactoryRoot(t)
		writeTestAgentsConfig(t, root, `{"agents":{"alpha":{"type":"autonomous","description":"a"}}}`)
		setupHermeticSessions(t)
		stubTelemetryBackendGuard(t, nil)
		stubGatewayBackendGuard(t, nil)
		stubIntegrationServicesGuard(t, nil)
		oldTmux := newWatchdogTmux
		newWatchdogTmux = func() watchdogTmux { return &fakeWatchdogTmux{output: "working"} }
		t.Cleanup(func() { newWatchdogTmux = oldTmux })

		heartbeat := filepath.Join(root, ".runtime", "watchdog_heartbeat")
		var order []string
		var startupNow, costNow time.Time
		var costRoot string
		heartbeatAtCost := false
		origStartup, origCost := pollStartupSignalFn, pollCostSettleFn
		pollStartupSignalFn = func(_ string, now time.Time) { order = append(order, "startup"); startupNow = now }
		pollCostSettleFn = func(r string, now time.Time) {
			order = append(order, "cost")
			costRoot, costNow = r, now
			_, err := os.Stat(heartbeat)
			heartbeatAtCost = err == nil
		}
		t.Cleanup(func() { pollStartupSignalFn, pollCostSettleFn = origStartup, origCost })

		watchdogTick(&cobra.Command{}, root, buildWatchdogScope([]string{"alpha"}, ""),
			map[string]*watchdogAgentState{}, map[string]int{}, 2)

		if strings.Join(order, ",") != "startup,cost" {
			t.Fatalf("tick call order = %v, want [startup cost]", order)
		}
		if costRoot != root || !costNow.Equal(startupNow) {
			t.Errorf("pollCostSettleFn(%q, %v), want (%q, %v): the tick's own root and now", costRoot, costNow, root, startupNow)
		}
		if heartbeatAtCost {
			t.Error("the heartbeat existed when the settle ran; it must be written after")
		}
		if _, err := os.Stat(heartbeat); err != nil {
			t.Errorf("the tick wrote no heartbeat: %v", err)
		}
	})
}

// trigImprovement is a run whose last step closed more than the grading allowance before the
// completion verb runs, with af improvement complete pending in the same pane session.
type trigImprovement struct {
	root, agentDir string
	f              *costfxFactory
	pane           *costfxTx
	step           costfxScopeKey
}

const (
	trigImpAgent    = "alpha"
	trigImpInstance = "i-imp"
	trigImpSession  = "sess-imp"
)

func newTrigImprovement(t *testing.T, gate, terminate bool) trigImprovement {
	t.Helper()
	root := setupTestFactoryForImprovement(t, map[string]bool{trigImpAgent: true})
	cfg := t.TempDir()
	if gate {
		cfg = costfxGateOn(t, root)
	} else {
		t.Setenv(claudeConfigDirEnv, cfg)
	}
	agentDir := config.AgentDir(root, trigImpAgent)
	f := wrFactoryAt(t, root, cfg, map[string]string{trigImpAgent: agentDir})

	closeAt := time.Now().UTC().Add(-costGradingAllowance - time.Minute).Truncate(time.Millisecond)
	start := closeAt.Add(-30 * time.Minute)
	r := f.run(trigImpAgent, trigImpInstance)
	r.Formula = "fx"
	r.instanceStart(start)
	r.sessionStart(start.Add(time.Second), trigImpSession)
	r.step(start.Add(10*time.Second), closeAt, "bd-imp", 1, trigImpSession)
	r.instanceEnd(closeAt, trigImpSession)
	u := costfxU(10, 20, 300, 40, 5)
	pane := f.pane(trigImpAgent, trigImpSession, closeAt.Add(31*time.Second),
		costfxPrompt(start.Add(11*time.Second), "go"),
		costfxAsst("msg-imp-1", start.Add(time.Minute), costfxModel, "end_turn", u),
		costfxPrompt(closeAt.Add(20*time.Second), "improve the formula"),
		costfxAsst("msg-imp-2", closeAt.Add(30*time.Second), costfxModel, "end_turn", u))

	absFormula := writeFormulaFile(t, root, "fx", true)
	sum, err := formulaSHA256(absFormula)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeImprovementMarker(root, trigImpAgent, improvementMarker{
		InstanceID: trigImpInstance, Formula: "fx", FormulaPath: absFormula, Caller: "manager",
		FormulaSHA256: sum, FiredAt: closeAt.Format(time.RFC3339), TerminateOnComplete: terminate,
	}); err != nil {
		t.Fatal(err)
	}
	writeRuntimeFile(t, agentDir, "session_id", trigImpSession)
	return trigImprovement{root: root, agentDir: agentDir, f: f, pane: pane,
		step: costfxScopeKey{Instance: trigImpInstance, Scope: telemetry.ScopeStep, StepID: "bd-imp"}}
}

// TestImprovementCompleteSettlesRun: af improvement complete settles the run's remaining scopes with
// the gate value recordImprovementSession read; the improvement scope and the run line stay pending
// until their own allowance passes (RL-57, RL-8, G2.4).
func TestImprovementCompleteSettlesRun(t *testing.T) {
	improvementKey := costfxScopeKey{Instance: trigImpInstance, Scope: telemetry.ScopeImprovement}
	runLineKey := costfxScopeKey{Instance: trigImpInstance, Scope: telemetry.ScopeAfterLastStep}

	t.Run("complete commits the last step and leaves the improvement scope and run line pending", func(t *testing.T) {
		x := newTrigImprovement(t, true, false)
		stubTeardownAndMail(t)
		if err := runImprovementCompleteCore(x.agentDir, x.root, false, ""); err != nil {
			t.Fatalf("runImprovementCompleteCore: %v", err)
		}
		rec := onlyImprovementRecord(t, x.root, trigImpAgent)
		if rec.CostRule != telemetry.CostRule {
			t.Errorf("improvement step_end cost_rule = %d, want %d", rec.CostRule, telemetry.CostRule)
		}
		recs := x.f.cost(trigImpAgent)
		if !trigCommitted(recs, x.step) {
			t.Errorf("the last step %+v, closed past its allowance, was not committed", x.step)
		}
		for _, k := range []costfxScopeKey{improvementKey, runLineKey} {
			if trigCommitted(recs, k) {
				t.Errorf("%s was committed at complete time; its allowance cannot have passed (RL-57)", k.Scope)
			}
		}

		impEnd, err := time.Parse(telemetry.TimestampLayout, rec.TS)
		if err != nil {
			t.Fatal(err)
		}
		x.pane.append(impEnd.Add(time.Second), costfxHostEnd())
		x.f.settle(trigImpAgent, impEnd.Add(costGradingAllowance+time.Minute))
		recs = x.f.cost(trigImpAgent)
		for _, k := range []costfxScopeKey{improvementKey, runLineKey} {
			if !trigCommitted(recs, k) {
				t.Errorf("a settle past the improvement scope's allowance did not commit %s", k.Scope)
			}
		}
	})

	t.Run("the watchdog reap path settles without the agent's session", func(t *testing.T) {
		x := newTrigImprovement(t, true, false)
		if err := os.Remove(filepath.Join(x.agentDir, ".runtime", "session_id")); err != nil {
			t.Fatal(err)
		}
		stubTeardownAndMail(t)
		if err := runImprovementCompleteCore(x.agentDir, x.root, true, ""); err != nil {
			t.Fatalf("runImprovementCompleteCore --reap: %v", err)
		}
		if !trigCommitted(x.f.cost(trigImpAgent), x.step) {
			t.Errorf("the reap path did not commit the last step %+v", x.step)
		}
	})

	t.Run("the commit is on disk before the dispatched teardown", func(t *testing.T) {
		x := newTrigImprovement(t, true, true)
		stubTeardownAndMail(t)
		teardowns, committedAtTeardown := 0, false
		orig := finishDispatchedSessionFn
		finishDispatchedSessionFn = func(string, string) {
			teardowns++
			committedAtTeardown = trigCommitted(x.f.cost(trigImpAgent), x.step)
		}
		t.Cleanup(func() { finishDispatchedSessionFn = orig })
		if err := runImprovementCompleteCore(x.agentDir, x.root, false, ""); err != nil {
			t.Fatalf("runImprovementCompleteCore: %v", err)
		}
		if teardowns != 1 {
			t.Fatalf("teardown ran %d times, want 1: the marker's terminate_on_complete did not reach the verb", teardowns)
		}
		if !committedAtTeardown {
			t.Error("the last step was not committed when the teardown ran")
		}
	})

	t.Run("gate off: nothing is settled", func(t *testing.T) {
		x := newTrigImprovement(t, false, false)
		stubTeardownAndMail(t)
		if err := runImprovementCompleteCore(x.agentDir, x.root, false, ""); err != nil {
			t.Fatalf("runImprovementCompleteCore: %v", err)
		}
		wrNoCostDir(t, x.root)
	})

	// improvement.go's other read belongs to af improvement on, so the complete path is pinned by
	// its own body rather than by a file-wide count.
	t.Run("no third gate read", func(t *testing.T) {
		if n := countCallsTo(t, "improvement_efficiency.go", "telemetryFactoryEnabled"); n != 1 {
			t.Errorf("improvement_efficiency.go calls telemetryFactoryEnabled %d times, want 1", n)
		}
		src := trigSource(t, "improvement.go")
		if strings.Contains(functionBody(t, src, "func runImprovementCompleteCore("), "telemetryFactoryEnabled(") {
			t.Error("runImprovementCompleteCore reads the gate itself; the settle takes recordImprovementSession's read (RL-8)")
		}
		if n := strings.Count(functionBody(t, src, "func improvementContextNote("), "telemetryFactoryEnabled("); n != 1 {
			t.Errorf("improvementContextNote reads the gate %d times, want its one existing read", n)
		}
	})
}
