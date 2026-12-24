//go:build !integration

// The integration build's router banners through the real tmux and newIssueStoreAt opens a real store, so a
// wake from these tests could reach an operator's live af-supervisor.

package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
)

// watchdogTick and handleSilenceNudge keep the signatures their many callers pin; the two new seams keep theirs.
var (
	_ func(*cobra.Command, string, map[string]struct{}, map[string]*watchdogAgentState, map[string]int, int) = watchdogTick
	_ func(string, string, map[string]*watchdogAgentState, map[string]int)                                   = handleSilenceNudge
	_ func(string, time.Time)                                                                                = pollDecisionSweep
	_ func(string, string) bool                                                                              = decisionAgentHolding
)

func sweepDueReset(t *testing.T) {
	t.Helper()
	resetDecisionSweepWake()
	t.Cleanup(resetDecisionSweepWake)
}

func sweepDueLiveSupervisor(f *dlFix, afRoot string) {
	name := session.SessionName(escalationTarget)
	f.fake.present[name] = true
	f.fake.env[name] = map[string]string{"AF_ROOT": afRoot}
}

func sweepDueWakes(t *testing.T, f *dlFix) []issuestore.Issue {
	t.Helper()
	return dvList(t, f.store, issuestore.Filter{Assignee: "supervisor", Labels: []string{"msg-type:decision-wake"}})
}

func assertSweepDueWake(t *testing.T, w issuestore.Issue) {
	t.Helper()
	if w.Title != "DECISION SWEEP DUE" {
		t.Errorf("wake subject = %q, want %q", w.Title, "DECISION SWEEP DUE")
	}
	if !dvHasLabel(w.Labels, "from:af") {
		t.Errorf("wake labels = %v, want from:af", w.Labels)
	}
	if w.Priority != issuestore.PriorityNormal || w.Type != issuestore.TypeTask {
		t.Errorf("wake priority=%v type=%v, want a normal task", w.Priority, w.Type)
	}
}

func sweepDueRecord(f *dlFix, at time.Time) {
	f.at(at)
	f.sweep(decision.SweepRecord{V: 1, Sources: map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}})
}

// countStoreOpens wraps whatever newIssueStoreAt is installed now, so call it after dlSetup or f.recorder().
func countStoreOpens(t *testing.T) *int {
	t.Helper()
	opens := 0
	orig := newIssueStoreAt
	newIssueStoreAt = func(r, a string) (issuestore.Store, error) {
		opens++
		return orig(r, a)
	}
	t.Cleanup(func() { newIssueStoreAt = orig })
	return &opens
}

func TestWatchdog_TickCallsDecisionSweepAfterCostSettle(t *testing.T) {
	sweepDueReset(t)

	t.Run("source order", func(t *testing.T) {
		tick := functionBody(t, trigSource(t, "watchdog.go"), "func watchdogTick(")
		if n := strings.Count(tick, "pollDecisionSweepFn("); n != 1 {
			t.Errorf("watchdogTick calls pollDecisionSweepFn %d times, want once", n)
		}
		cost := strings.Index(tick, "pollCostSettleFn(root, now)")
		sweep := strings.Index(tick, "pollDecisionSweepFn(root, now)")
		beat := strings.Index(tick, "writeWatchdogHeartbeat(")
		if cost < 0 || sweep < 0 || beat < 0 || !(cost < sweep && sweep < beat) {
			t.Errorf("watchdogTick must call pollCostSettleFn(root, now) < pollDecisionSweepFn(root, now) < writeWatchdogHeartbeat( "+
				"(indexes cost=%d sweep=%d heartbeat=%d)", cost, sweep, beat)
		}
		if strings.Contains(functionBody(t, trigSource(t, "watchdog.go"), "func pollAgents("), "pollDecisionSweep") {
			t.Error("the decision sweep is per tick, not per agent inside pollAgents")
		}
		if strings.Contains(functionBody(t, trigSource(t, "recovery.go"), "func evaluateAgent("), "pollDecisionSweep") {
			t.Error("the decision sweep must not sit inside evaluateAgent, which returns early for halted recovery")
		}
	})

	t.Run("behaviour: after the cost settle, with the same now, before the heartbeat", func(t *testing.T) {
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
		var startupNow, sweepNow time.Time
		var sweepRoot string
		heartbeatAtSweep := false
		origStartup, origCost, origSweep := pollStartupSignalFn, pollCostSettleFn, pollDecisionSweepFn
		pollStartupSignalFn = func(_ string, now time.Time) { order = append(order, "startup"); startupNow = now }
		pollCostSettleFn = func(string, time.Time) { order = append(order, "cost") }
		pollDecisionSweepFn = func(r string, now time.Time) {
			order = append(order, "sweep")
			sweepRoot, sweepNow = r, now
			_, err := os.Stat(heartbeat)
			heartbeatAtSweep = err == nil
		}
		t.Cleanup(func() { pollStartupSignalFn, pollCostSettleFn, pollDecisionSweepFn = origStartup, origCost, origSweep })

		watchdogTick(&cobra.Command{}, root, buildWatchdogScope([]string{"alpha"}, ""),
			map[string]*watchdogAgentState{}, map[string]int{}, 2)

		if strings.Join(order, ",") != "startup,cost,sweep" {
			t.Fatalf("tick call order = %v, want [startup cost sweep]", order)
		}
		if sweepRoot != root || !sweepNow.Equal(startupNow) {
			t.Errorf("pollDecisionSweepFn(%q, %v), want (%q, %v): the tick's own root and now", sweepRoot, sweepNow, root, startupNow)
		}
		if heartbeatAtSweep {
			t.Error("the heartbeat existed when the sweep poll ran; it must be written after")
		}
		if _, err := os.Stat(heartbeat); err != nil {
			t.Errorf("the tick wrote no heartbeat: %v", err)
		}
	})
}

// sweepDueTickSeams stubs every tick participant except the decision sweep, so the tick reaches the REAL
// pollDecisionSweep through its default seam and nothing else touches the fixture.
func sweepDueTickSeams(t *testing.T) {
	t.Helper()
	stubTelemetryBackendGuard(t, nil)
	stubGatewayBackendGuard(t, nil)
	stubIntegrationServicesGuard(t, nil)
	oldTmux := newWatchdogTmux
	newWatchdogTmux = func() watchdogTmux { return &fakeWatchdogTmux{output: "working"} }
	origOcc, origWin, origStartup, origCost := pollOccupancyFn, detectWindowsFn, pollStartupSignalFn, pollCostSettleFn
	pollOccupancyFn = func(string, *config.AgentConfig, config.RecoveryConfig, time.Time) []recoveryDecision { return nil }
	detectWindowsFn = func(string, windowDetectInput) windowReport { return windowReport{} }
	pollStartupSignalFn = func(string, time.Time) {}
	pollCostSettleFn = func(string, time.Time) {}
	t.Cleanup(func() {
		newWatchdogTmux = oldTmux
		pollOccupancyFn, detectWindowsFn, pollStartupSignalFn, pollCostSettleFn = origOcc, origWin, origStartup, origCost
	})
}

// The behaviour subtest above stubs pollDecisionSweepFn, so it cannot see the default seam's wiring. This
// drives tick → real pollDecisionSweep → filed wake. watchdogTick reads the wall clock, so the newest sweep
// is seeded relative to time.Now() rather than to the fixture's fixed dlNow.
func TestWatchdog_TickFilesOneSweepDueWake(t *testing.T) {
	stubIntegrationServicesGuard(t, nil)
	tick := func(f *dlFix) {
		watchdogTick(&cobra.Command{}, f.root, buildWatchdogScope(nil, ""), map[string]*watchdogAgentState{}, map[string]int{}, 2)
	}

	t.Run("newest sweep older than the interval: one wake, once per interval", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueTickSeams(t)
		sweepDueLiveSupervisor(f, f.root)
		sweepDueRecord(f, time.Now().Add(-(decisionSweepInterval + time.Minute)))

		tick(f)
		wakes := sweepDueWakes(t, f)
		if len(wakes) != 1 {
			t.Fatalf("wakes filed for supervisor after one tick = %d, want 1", len(wakes))
		}
		assertSweepDueWake(t, wakes[0])

		tick(f)
		if n := len(sweepDueWakes(t, f)); n != 1 {
			t.Errorf("a second tick inside the interval left %d wakes, want still 1", n)
		}
	})

	t.Run("control: a fresh sweep draws no wake", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueTickSeams(t)
		sweepDueLiveSupervisor(f, f.root)
		sweepDueRecord(f, time.Now().Add(-time.Minute))

		tick(f)
		if n := len(sweepDueWakes(t, f)); n != 0 {
			t.Errorf("a sweep one minute old drew %d wakes through the tick, want 0", n)
		}
	})

	t.Run("control: no supervisor session draws no wake", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueTickSeams(t)
		sweepDueRecord(f, time.Now().Add(-(decisionSweepInterval + time.Minute)))

		tick(f)
		if n := len(sweepDueWakes(t, f)); n != 0 {
			t.Errorf("with no supervisor session the tick filed %d wakes, want 0", n)
		}
	})
}

func TestPollDecisionSweep_WakesLiveSupervisorWhenDue(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *dlFix)
	}{
		{"no sweep record", func(*dlFix) {}},
		{"sweep record 16 minutes old", func(f *dlFix) { sweepDueRecord(f, dlNow.Add(-16*time.Minute)) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sweepDueReset(t)
			f := dlSetup(t)
			sweepDueLiveSupervisor(f, f.root)
			tc.setup(f)

			pollDecisionSweep(f.root, dlNow)

			wakes := sweepDueWakes(t, f)
			if len(wakes) != 1 {
				t.Fatalf("wakes filed for supervisor = %d, want 1", len(wakes))
			}
			assertSweepDueWake(t, wakes[0])
		})
	}
}

func TestPollDecisionSweep_OncePerInterval(t *testing.T) {
	t0 := dlNow

	t.Run("one wake per interval", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueLiveSupervisor(f, f.root)

		pollDecisionSweep(f.root, t0)
		pollDecisionSweep(f.root, t0.Add(time.Minute))
		if n := len(sweepDueWakes(t, f)); n != 1 {
			t.Fatalf("two polls a minute apart filed %d wakes, want 1", n)
		}
		pollDecisionSweep(f.root, t0.Add(decisionSweepInterval))
		if n := len(sweepDueWakes(t, f)); n != 2 {
			t.Errorf("a poll one interval after the first wake filed %d wakes in total, want 2", n)
		}
	})

	t.Run("a fresh sweep record sends none", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueLiveSupervisor(f, f.root)
		sweepDueRecord(f, t0.Add(-5*time.Minute))

		pollDecisionSweep(f.root, t0)
		if n := len(sweepDueWakes(t, f)); n != 0 {
			t.Errorf("a sweep record 5 minutes old still drew %d wakes, want 0", n)
		}
	})

	t.Run("a failed send starts the interval", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueLiveSupervisor(f, f.root)
		messaging := filepath.Join(f.root, ".agentfactory", "messaging.json")
		if err := os.Remove(messaging); err != nil {
			t.Fatal(err)
		}

		pollDecisionSweep(f.root, t0)
		if n := len(sweepDueWakes(t, f)); n != 0 {
			t.Fatalf("a send without messaging.json filed %d wakes, want 0", n)
		}

		if err := os.WriteFile(messaging, []byte(`{"groups":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := f.recorder()
		opsBefore := len(f.fake.ops)
		pollDecisionSweep(f.root, t0.Add(time.Minute))
		if n := len(sweepDueWakes(t, f)); n != 0 {
			t.Errorf("a poll inside the interval after a failed send filed %d wakes, want 0", n)
		}
		if len(rec.lists) != 0 || len(rec.gets) != 0 || len(f.fake.ops) != opsBefore {
			t.Errorf("a poll inside the interval read lists=%d gets=%d tmux ops=%v, want nothing: the failed send must arm the gate",
				len(rec.lists), len(rec.gets), f.fake.ops[opsBefore:])
		}

		pollDecisionSweep(f.root, t0.Add(decisionSweepInterval))
		if n := len(sweepDueWakes(t, f)); n != 1 {
			t.Errorf("a poll one interval after the failed send filed %d wakes, want 1", n)
		}
	})
}

func TestPollDecisionSweep_NoSupervisorNoStoreRead(t *testing.T) {
	t.Run("no supervisor in the roster", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		writeTestAgentsConfig(t, f.root, `{"agents":{
			"manager":{"type":"interactive","description":"m"},
			"alice":{"type":"autonomous","description":"a"},
			"bob":{"type":"autonomous","description":"b"}}}`)
		sweepDueLiveSupervisor(f, f.root)
		rec := f.recorder()
		opens := countStoreOpens(t)

		pollDecisionSweep(f.root, dlNow)

		if len(f.fake.ops) != 0 || *opens != 0 || len(rec.lists) != 0 || len(rec.gets) != 0 || rec.creates != 0 {
			t.Errorf("with no supervisor in the roster the poll made tmux ops=%v store opens=%d lists=%d gets=%d creates=%d, want none",
				f.fake.ops, *opens, len(rec.lists), len(rec.gets), rec.creates)
		}
	})

	t.Run("positive control: with a supervisor the same poll reads", func(t *testing.T) {
		sweepDueReset(t)
		f := dlSetup(t)
		sweepDueLiveSupervisor(f, f.root)
		rec := f.recorder()

		pollDecisionSweep(f.root, dlNow)

		if len(f.fake.ops) == 0 || len(rec.lists) == 0 {
			t.Errorf("with a live supervisor the poll made tmux ops=%v lists=%d; the no-supervisor half proves nothing unless this reads",
				f.fake.ops, len(rec.lists))
		}
	})
}

func TestPollDecisionSweep_ForeignOrStoppedSessionNoWake(t *testing.T) {
	cases := []struct {
		name     string
		session  func(f *dlFix, t *testing.T)
		wantWake int
	}{
		{"no session", func(*dlFix, *testing.T) {}, 0},
		{"another factory's session", func(f *dlFix, t *testing.T) { sweepDueLiveSupervisor(f, t.TempDir()) }, 0},
		{"positive control: own factory's session", func(f *dlFix, _ *testing.T) { sweepDueLiveSupervisor(f, f.root) }, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sweepDueReset(t)
			f := dlSetup(t)
			tc.session(f, t)
			opens := countStoreOpens(t)

			pollDecisionSweep(f.root, dlNow)

			if n := len(sweepDueWakes(t, f)); n != tc.wantWake {
				t.Errorf("wakes = %d, want %d", n, tc.wantWake)
			}
			if tc.wantWake == 0 && *opens != 0 {
				t.Errorf("the store was opened %d times; the session check must come before any store read", *opens)
			}
		})
	}
}

type nudgeFix struct {
	*dlFix
	nudged    map[string]int
	holding   *int
	inHolding bool
	states    map[string]*watchdogAgentState
	scope     map[string]struct{}
}

// nudgeSetup drives pollAgents over a silent alice whose decisionHoldingFn calls are counted and delegated.
func nudgeSetup(t *testing.T) *nudgeFix {
	t.Helper()
	sweepDueReset(t)
	f := dlSetup(t)
	oldTmux := newWatchdogTmux
	newWatchdogTmux = func() watchdogTmux { return &fakeWatchdogTmux{output: "idle, waiting for input"} }
	nf := &nudgeFix{dlFix: f, nudged: map[string]int{}, holding: new(int),
		states: map[string]*watchdogAgentState{}, scope: buildWatchdogScope([]string{"alice"}, "")}
	oldNudge := watchdogNudgeFn
	watchdogNudgeFn = func(sessionID string) error { nf.nudged[sessionID]++; return nil }
	oldHolding := decisionHoldingFn
	decisionHoldingFn = func(root, agent string) bool {
		*nf.holding++
		nf.inHolding = true
		defer func() { nf.inHolding = false }()
		return oldHolding(root, agent)
	}
	t.Cleanup(func() { newWatchdogTmux, watchdogNudgeFn, decisionHoldingFn = oldTmux, oldNudge, oldHolding })
	return nf
}

func (nf *nudgeFix) poll(n int) {
	for i := 0; i < n; i++ {
		pollAgents(&cobra.Command{}, nf.root, nf.scope, nf.states, map[string]int{}, 2)
	}
}

func (nf *nudgeFix) aliceNudges() int { return nf.nudged[session.SessionName("alice")] }

func (nf *nudgeFix) raiseBlocking(agent string) (string, decision.Run) {
	run := nf.formulaRun(agent, "fable-implement", "")
	return nf.raise(dlSpec(decision.KindMail, "Holding test", agent, run, true)), run
}

func TestWatchdogNudge_SkippedForAgentHoldingOnBlockingDecision(t *testing.T) {
	cases := []struct {
		name  string
		extra func(nf *nudgeFix, id string)
	}{
		{"open", func(*nudgeFix, string) {}},
		{"rephrasing", func(nf *nudgeFix, id string) {
			nf.ev(id, decision.RephraseRequestedEvent{Actor: "operator", Via: decisionViaCLI, Asked: "x", Guidance: "y"})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nf := nudgeSetup(t)
			id, _ := nf.raiseBlocking("alice")
			tc.extra(nf, id)

			nf.poll(2)
			if n := nf.aliceNudges(); n != 0 {
				t.Errorf("alice holding on a blocking decision was nudged %d times, want 0", n)
			}
			if s := nf.states["alice"]; s == nil || s.silenceCount != 0 {
				t.Errorf("alice's silence state after the skip = %+v, want silenceCount 0", s)
			}

			nf.poll(2)
			if n := nf.aliceNudges(); n != 0 {
				t.Errorf("after four polls alice was nudged %d times, want 0", n)
			}
			if *nf.holding != 2 {
				t.Errorf("decisionHoldingFn consulted %d times over four polls at threshold 2, want 2 (once per tripped "+
					"threshold, with the skip resetting the count)", *nf.holding)
			}
		})
	}
}

func TestWatchdogNudge_SentToAgentNotHolding(t *testing.T) {
	cases := []struct {
		name string
		seed func(nf *nudgeFix)
	}{
		{"not blocking", func(nf *nudgeFix) {
			run := nf.formulaRun("alice", "fable-implement", "")
			nf.raise(dlSpec(decision.KindMail, "Holding test", "alice", run, false))
		}},
		{"answered", func(nf *nudgeFix) {
			id, _ := nf.raiseBlocking("alice")
			nf.answer(id, "a")
		}},
		{"step closed", func(nf *nudgeFix) {
			_, run := nf.raiseBlocking("alice")
			nf.close(run.Step, "")
		}},
		{"another agent's decision", func(nf *nudgeFix) { nf.raiseBlocking("bob") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nf := nudgeSetup(t)
			tc.seed(nf)

			nf.poll(2)
			if n := nf.aliceNudges(); n != 1 {
				t.Errorf("alice not holding was nudged %d times, want 1", n)
			}
			if *nf.holding == 0 {
				t.Error("decisionHoldingFn was never consulted; the nudge branch must ask before nudging")
			}
		})
	}
}

func TestWatchdogNudge_HoldingStoreErrorFailsOpen(t *testing.T) {
	t.Run("store open error", func(t *testing.T) {
		nf := nudgeSetup(t)
		nf.raiseBlocking("alice")
		opensInHolding := 0
		orig := newIssueStoreAt
		newIssueStoreAt = func(r, a string) (issuestore.Store, error) {
			if nf.inHolding {
				opensInHolding++
				return nil, errors.New("store down")
			}
			return orig(r, a)
		}
		t.Cleanup(func() { newIssueStoreAt = orig })

		nf.poll(2)
		if n := nf.aliceNudges(); n != 1 {
			t.Errorf("with the store down alice was nudged %d times, want 1 (fail open)", n)
		}
		if opensInHolding == 0 {
			t.Error("the holding check never tried to open the store; the fail-open path was not exercised")
		}
	})

	t.Run("list error", func(t *testing.T) {
		nf := nudgeSetup(t)
		nf.raiseBlocking("alice")
		rec := nf.recorder()
		rec.listErr = errors.New("list failed")

		nf.poll(2)
		if n := nf.aliceNudges(); n != 1 {
			t.Errorf("with List failing alice was nudged %d times, want 1 (fail open)", n)
		}
		holdingLists := 0
		for _, l := range rec.lists {
			if slices.Contains(l.Labels, decision.LabelRaisedByPrefix+"alice") {
				holdingLists++
			}
		}
		if holdingLists == 0 {
			t.Errorf("no List asked for alice's raised decisions (lists: %+v); the fail-open path was not exercised", rec.lists)
		}
	})
}

// A store error means nothing is known to be due, so no wake is sent and the gate stays unarmed: the next tick reads again.
func TestPollDecisionSweep_StoreErrorNoWakeGateUnarmed(t *testing.T) {
	sweepDueReset(t)
	f := dlSetup(t)
	sweepDueLiveSupervisor(f, f.root)
	rec := f.recorder()
	rec.listErr = errors.New("list failed")

	pollDecisionSweep(f.root, dlNow)
	if n := len(sweepDueWakes(t, f)); n != 0 {
		t.Fatalf("a failed sweep read filed %d wakes, want 0", n)
	}
	if !lastDecisionSweepWakeAt.IsZero() {
		t.Errorf("a failed sweep read armed the gate at %v; it must stay unarmed", lastDecisionSweepWakeAt)
	}

	rec.listErr = nil
	pollDecisionSweep(f.root, dlNow.Add(time.Minute))
	if n := len(sweepDueWakes(t, f)); n != 1 {
		t.Errorf("the next poll after the store recovered filed %d wakes, want 1", n)
	}
}
