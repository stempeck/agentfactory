//go:build !integration

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AC-5's detection half: a session that goes idle-at-prompt after retry exhaustion — or whose
// statusline is deliberately suppressed — must raise a human-visible alarm within DarkGraceSecs
// (10 minutes by default), NOT read as a healthy agent forever. Phase-8 blind review (Issue 5) found
// the shipped mechanism (recovery.go noteChannelHealth / channelQuietFor / escalateDarkChannel) had
// NO test, so the timing claim was unevidenced. These tests pin it. They do not run in parallel with
// the chdir-ing fixtures, and need no factory: escalateRecovery fails inert on a bare root (no
// agents.json ⇒ recipient unreachable ⇒ breadcrumb, never mail).

// TestChannelQuietFor_EpisodeClockCoversTheNoDatumCase is the crux of AC-5. A "none" reading — an
// agent whose snapshots were deleted or that never rendered — carries NO datum, so Age() cannot time
// it and every age-gated escalation would exempt it. The episode clock noteChannelHealth opens is the
// only thing that makes it actionable, and this test proves the clock exists and reaches the grace
// window exactly at DarkGraceSecs.
func TestChannelQuietFor_EpisodeClockCoversTheNoDatumCase(t *testing.T) {
	cfg := testRecoveryConfig()
	grace := time.Duration(cfg.DarkGraceSecs) * time.Second
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	none := readSessionReading(t, t.TempDir(), "worker", "sess-none", t0)
	if none.IsHealthy() {
		t.Fatal("a channel with no snapshot read as healthy; the fixture is wrong")
	}
	if _, ok := none.Age(); ok {
		t.Fatal("a no-datum reading reported an age; the episode clock would be redundant and this test moot")
	}

	// Before an episode is opened there is no basis to time the outage — which is precisely why
	// noteChannelHealth must open one, and why a reader that skipped it would let a suppressed
	// channel idle forever.
	var st recoveryState
	if _, ok := channelQuietFor(st, none, t0); ok {
		t.Fatal("channelQuietFor reported a duration with no datum and no open episode; there is no clock to trust")
	}

	noteChannelHealth(&st, none, t0)
	if st.ChannelQuietSince == "" {
		t.Fatal("noteChannelHealth did not open a quiet episode for a no-datum reading")
	}

	for _, tc := range []struct {
		at      time.Duration
		wantHit bool
	}{
		{0, false},
		{grace - time.Second, false},
		{grace, true},
		{grace + time.Minute, true},
	} {
		quiet, ok := channelQuietFor(st, none, t0.Add(tc.at))
		if !ok {
			t.Fatalf("at +%s the episode clock reported no duration", tc.at)
		}
		if hit := quiet >= grace; hit != tc.wantHit {
			t.Errorf("at +%s: escalation condition (quiet %s >= grace %s) = %v, want %v",
				tc.at, quiet, grace, hit, tc.wantHit)
		}
	}
}

// TestEscalateDarkChannel_FiresWithinDarkGraceAndLatches proves the act, not just the clock: the
// dark-channel escalation stays silent until the grace elapses, fires exactly once per episode when
// it does (within DarkGraceSecs — AC-5's "within 10 minutes"), and re-arms only when the channel
// recovers. It never recycles (AC-4), so the only observable is the DarkEscalatedAt latch.
func TestEscalateDarkChannel_FiresWithinDarkGraceAndLatches(t *testing.T) {
	cfg := testRecoveryConfig()
	grace := time.Duration(cfg.DarkGraceSecs) * time.Second
	root := t.TempDir()
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	none := readSessionReading(t, t.TempDir(), "worker", "sess-none", t0)

	var st recoveryState
	noteChannelHealth(&st, none, t0) // open the episode at t0

	// One second short of the grace: the channel is dark but not yet dark ENOUGH to alarm on.
	escalateDarkChannel(root, "worker", none, &st, cfg, t0.Add(grace-time.Second))
	if st.DarkEscalatedAt != "" {
		t.Fatalf("escalated %s before the %s grace elapsed", grace-time.Second, grace)
	}

	// At the grace boundary it must fire — this is the AC-5 within-10-minutes guarantee for the
	// idle-at-prompt / suppressed-statusline case that carries no datum of its own.
	captureStderr(t, func() {
		escalateDarkChannel(root, "worker", none, &st, cfg, t0.Add(grace))
	})
	if st.DarkEscalatedAt == "" {
		t.Fatalf("no dark-channel escalation at the %s boundary; AC-5's detection half did not fire", grace)
	}
	fired := st.DarkEscalatedAt

	// Latched: a later tick in the SAME episode must not re-alarm (one escalation per outage, not
	// one per tick).
	escalateDarkChannel(root, "worker", none, &st, cfg, t0.Add(grace+5*time.Minute))
	if st.DarkEscalatedAt != fired {
		t.Errorf("the escalation re-fired within one episode: %q -> %q", fired, st.DarkEscalatedAt)
	}

	// Recovery re-arms: a fresh healthy reading closes the episode and clears the latch, so a
	// genuinely new outage later can alarm again.
	healthy := plantSnapshot(t, t.TempDir(), "worker", "sess-live", 40, t0.Add(-10*time.Second), t0, cfg)
	if !healthy.IsHealthy() {
		t.Fatal("the fresh snapshot did not read as healthy; the re-arm assertion would be vacuous")
	}
	noteChannelHealth(&st, healthy, t0.Add(grace+10*time.Minute))
	if st.DarkEscalatedAt != "" || st.ChannelQuietSince != "" {
		t.Errorf("a recovered channel did not clear the latch: DarkEscalatedAt=%q ChannelQuietSince=%q",
			st.DarkEscalatedAt, st.ChannelQuietSince)
	}
}

// AC-2's delivery half (#673 item 2), pinned HERE because the acceptance criterion says "beside the
// existing dark-channel tests" — and because this file's fixture already produces the condition the
// criterion is about: a bare root has no agents.json, so every escalation these tests raise is
// UNDELIVERED. What follows is the proof that an undelivered escalation still reaches an operator,
// which is only true because the alarm reads the durable latch the escalators write BEFORE they mail.
//
// The file header's "need no factory" covers the two tests above it, not these: the clearing rules
// need `af recovery reset` to run against something, and the render-verb test below needs the gate
// file, so those provision a factory. Like their neighbours they still do not run in parallel.

// raisedAlarms is recoveryAlarms in its closed vocabulary and rank order. The scan error is dropped
// because these tests assert on what is raised; the unreadable-directory case asserts on the loud
// surface that names it.
func raisedAlarms(root string, now time.Time) string {
	raised, _ := recoveryAlarms(root, now)
	var out []string
	for _, a := range raised {
		if a.class == alarmClassWdog {
			out = append(out, a.class+" quiet "+formatQuietFor(a.quiet))
			continue
		}
		out = append(out, a.class+" "+a.agent)
	}
	return strings.Join(out, ", ")
}

// TestRecoveryAlarm_NeverReachesThePaneThroughTheRenderVerb drives the real verb because the render
// core is where the alarm used to be wired in (#673 AC-2 (iii), reversed by #788): a seam-level test
// would stay green if the core started reading the breaker directory again.
func TestRecoveryAlarm_NeverReachesThePaneThroughTheRenderVerb(t *testing.T) {
	t.Setenv(noColorKey, "1") // plain text, so the assertion is about position rather than SGR bytes
	root := enabledFactory(t)
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	if err := saveRecoveryState(root, "worker",
		recoveryState{Halted: true, HaltReason: haltReasonMaxAttempts, Attempts: 3}); err != nil {
		t.Fatalf("plant breaker: %v", err)
	}
	if got := raisedAlarms(root, now); got != "HALT worker" {
		t.Fatalf("the fixture raised %q, want HALT worker; the pane's silence would be vacuous", got)
	}

	payload := `{"session_id":"pane","model":{"display_name":"modelX"},"cost":{"total_cost_usd":1.00}}`
	var out bytes.Buffer
	if err := runStatuslineRenderCore(&out, root, strings.NewReader(payload), "manager", now, false); err != nil {
		t.Fatalf("render must return nil, got: %v", err)
	}

	line1 := strings.SplitN(out.String(), "\n", 2)[0]
	// Non-vacuity: an empty pane would satisfy every absence assertion below.
	if !strings.Contains(line1, "modelX") {
		t.Fatalf("line 1 does not carry the configured elements: %q", line1)
	}
	if !strings.HasPrefix(line1, "manager") {
		t.Errorf("line 1 does not lead with the pane's own agent: %q", line1)
	}
	for _, alarm := range []string{"⚠", "HALT", "worker"} {
		if strings.Contains(out.String(), alarm) {
			t.Errorf("the halted breaker reached the pane through the render verb (%q): %q", alarm, out.String())
		}
	}
}

// TestRecoveryAlarms_HaltReachesTheOperatorWithTheRecipientUnreachable is AC-2 clauses (i), (v) and
// (vi) in one test. The halt it raises cannot be delivered — there is no agents.json, so
// escalateRecovery takes its unreachable branch and writes a breadcrumb nothing reads back. The
// alarm is non-empty anyway, because it reads the latch haltRecovery persisted before it tried to
// mail. "Regardless of the escalation recipient's liveness" is therefore a property of WHERE the
// alarm reads, not a delivery guarantee anybody had to build.
func TestRecoveryAlarms_HaltReachesTheOperatorWithTheRecipientUnreachable(t *testing.T) {
	root := t.TempDir()
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	st := recoveryState{Attempts: 3}
	captureStderr(t, func() {
		haltRecovery(root, "worker", &st, haltReasonMaxAttempts, testRecoveryConfig(), t0)
	})

	// Non-vacuity: if this escalation had actually been delivered the test would be proving nothing
	// about clause (v).
	if st.EscalationSent {
		t.Fatal("the fixture delivered the escalation; clause (v) would be untested")
	}
	if !readBreakerState(t, root, "worker").Halted {
		t.Fatal("haltRecovery did not persist the latch; the alarm has nothing to read")
	}

	alerts := recoveryAlertsNote(root, t0)
	if alerts == "" {
		t.Fatal("a halted breaker raised no alarm: the escalation reached nobody at all")
	}
	if !strings.Contains(alerts, "HALT") || !strings.Contains(alerts, "worker") {
		t.Errorf("the alarm must name the class and the agent, got %q", alerts)
	}
}

// TestRecoveryAlarms_DarkEscalationReachesTheOperator is AC-2 clause (ii), raised through the
// same escalator the test above it pins. The class assertion is what stops an alarm that always says
// HALT from passing both tests.
func TestRecoveryAlarms_DarkEscalationReachesTheOperator(t *testing.T) {
	cfg := testRecoveryConfig()
	grace := time.Duration(cfg.DarkGraceSecs) * time.Second
	root := t.TempDir()
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	none := readSessionReading(t, t.TempDir(), "worker", "sess-none", t0)
	var st recoveryState
	noteChannelHealth(&st, none, t0)
	captureStderr(t, func() {
		escalateDarkChannel(root, "worker", none, &st, cfg, t0.Add(grace))
	})
	if st.DarkEscalatedAt == "" {
		t.Fatal("the dark escalation did not fire; the fixture is wrong")
	}
	// The escalators mutate the state in memory; only haltRecovery persists. The watchdog tick
	// saves it (recovery.go evaluateAgent), and so must this test, or the alarm reads an empty
	// directory and passes vacuously.
	if err := saveRecoveryState(root, "worker", st); err != nil {
		t.Fatalf("persist breaker: %v", err)
	}

	note := raisedAlarms(root, t0.Add(grace))
	if !strings.Contains(note, "DARK") || !strings.Contains(note, "worker") {
		t.Errorf("a dark-channel escalation must raise DARK <agent>, got %q", note)
	}
	if strings.Contains(note, "HALT") {
		t.Errorf("a dark channel is not a halted breaker; the alarm conflated the classes: %q", note)
	}
	if alerts := recoveryAlertsNote(root, t0.Add(grace)); !strings.Contains(alerts, "DARK worker") || strings.Contains(alerts, "HALT") {
		t.Errorf("the operator's alerts block must name DARK worker and no HALT, got %q", alerts)
	}
}

// TestRecoveryAlarms_ClearSemanticsAreTheWritersOwn pins design-doc.md:114's three clearing
// rules. Each subtest's discriminating half is the NEGATIVE one: that the wrong act does NOT clear
// the alarm. Without it, an alarm that cleared on any state change would pass every positive case.
func TestRecoveryAlarms_ClearSemanticsAreTheWritersOwn(t *testing.T) {
	cfg := testRecoveryConfig()
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	t.Run("halt clears only on af recovery reset", func(t *testing.T) {
		root := setupRecoveryResetFactory(t)
		installFakeTmuxPresent(t)
		if err := saveRecoveryState(root, "worker",
			recoveryState{Halted: true, HaltReason: haltReasonMaxAttempts, Attempts: 3}); err != nil {
			t.Fatalf("plant breaker: %v", err)
		}
		if note := raisedAlarms(root, t0); !strings.Contains(note, "HALT") {
			t.Fatalf("a halted breaker did not alarm: %q", note)
		}

		// A recovering channel does NOT clear a halt: noteChannelHealth never touches Halted, and
		// an agent an operator was told to investigate must not un-alarm itself by looking busy.
		healthy := plantSnapshot(t, t.TempDir(), "worker", "sess-live", 40, t0.Add(-10*time.Second), t0, cfg)
		st := readBreakerState(t, root, "worker")
		noteChannelHealth(&st, healthy, t0)
		if err := saveRecoveryState(root, "worker", st); err != nil {
			t.Fatalf("persist breaker: %v", err)
		}
		if note := raisedAlarms(root, t0); !strings.Contains(note, "HALT") {
			t.Errorf("a healthy reading silenced a halted breaker; only the operator may: %q", note)
		}

		if _, _, err := invokeRecoveryReset(t, "worker"); err != nil {
			t.Fatalf("runRecoveryReset: %v", err)
		}
		if note := raisedAlarms(root, t0); note != "" {
			t.Errorf("the alarm survived the operator's reset: %q", note)
		}
	})

	// Split from the DARK case below rather than planted alongside it: agentAlarm returns the
	// LEADING class, so a breaker carrying both latches is answered DARK in both directions and the
	// NOSTEP branch is never observed. One latch per subtest is what makes each class discriminating.
	t.Run("dark clears when the episode ends", func(t *testing.T) {
		root := t.TempDir()
		if err := saveRecoveryState(root, "worker", recoveryState{
			ChannelQuietSince: recoveryStamp(t0),
			DarkEscalatedAt:   recoveryStamp(t0),
		}); err != nil {
			t.Fatalf("plant breaker: %v", err)
		}
		if note := raisedAlarms(root, t0); !strings.Contains(note, "DARK") {
			t.Fatalf("the dark latch did not alarm: %q", note)
		}
		if alerts := recoveryAlertsNote(root, t0); !strings.Contains(alerts, "af recovery reset worker") {
			t.Errorf("the DARK line promises a self-clear with no manual fallback: %q", alerts)
		}

		healthy := plantSnapshot(t, t.TempDir(), "worker", "sess-live", 40, t0.Add(-10*time.Second), t0, cfg)
		st := readBreakerState(t, root, "worker")
		noteChannelHealth(&st, healthy, t0.Add(time.Minute))
		if err := saveRecoveryState(root, "worker", st); err != nil {
			t.Fatalf("persist breaker: %v", err)
		}
		if note := raisedAlarms(root, t0.Add(time.Minute)); note != "" {
			t.Errorf("the episode ended but the alarm held: %q", note)
		}
	})

	t.Run("nostep clears when the episode ends", func(t *testing.T) {
		root := t.TempDir()
		if err := saveRecoveryState(root, "worker", recoveryState{
			ChannelQuietSince: recoveryStamp(t0),
			NoStepEscalatedAt: recoveryStamp(t0),
		}); err != nil {
			t.Fatalf("plant breaker: %v", err)
		}
		note := raisedAlarms(root, t0)
		if !strings.Contains(note, "NOSTEP") {
			t.Fatalf("a live session with no open step did not alarm: %q", note)
		}
		if strings.Contains(note, "DARK") {
			t.Errorf("a no-step escalation is not a dark channel; the alarm conflated the classes: %q", note)
		}
		// A channel latch clears itself only for an agent that is on the roster AND live. Left by an
		// agent since decommissioned it has no path back to healthy, so the loud line must offer the
		// operator's escape hatch as well as the automatic one — otherwise the only alarm they
		// cannot wait out is the only one that never tells them what to do.
		if alerts := recoveryAlertsNote(root, t0); !strings.Contains(alerts, "af recovery reset worker") {
			t.Errorf("the NOSTEP line promises a self-clear with no manual fallback: %q", alerts)
		}

		healthy := plantSnapshot(t, t.TempDir(), "worker", "sess-live", 40, t0.Add(-10*time.Second), t0, cfg)
		st := readBreakerState(t, root, "worker")
		noteChannelHealth(&st, healthy, t0.Add(time.Minute))
		if err := saveRecoveryState(root, "worker", st); err != nil {
			t.Fatalf("persist breaker: %v", err)
		}
		if note := raisedAlarms(root, t0.Add(time.Minute)); note != "" {
			t.Errorf("the episode ended but the alarm held: %q", note)
		}
	})

	t.Run("wdog appears on a stale heartbeat and goes on a fresh one", func(t *testing.T) {
		root := t.TempDir()
		beat := watchdogHeartbeatPath(root)
		if err := os.MkdirAll(filepath.Dir(beat), 0o755); err != nil {
			t.Fatal(err)
		}
		writeBeat := func(at time.Time) {
			t.Helper()
			if err := os.WriteFile(beat, []byte(at.UTC().Format(time.RFC3339Nano)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(beat, at, at); err != nil {
				t.Fatal(err)
			}
		}

		// The boundary, not a comfortable distance from it: a single skipped poll must not alarm,
		// and the threshold must actually be the three ticks the constant claims. Any multiplier at
		// all satisfies a 10-minute-stale fixture, which is how a "3×" comment outlives a 1× const.
		for _, tc := range []struct {
			off  time.Duration
			want bool
		}{
			{watchdogTickSecs * time.Second, false},
			{watchdogHeartbeatStaleAfter - time.Second, false},
			{watchdogHeartbeatStaleAfter, true},
		} {
			writeBeat(t0.Add(-tc.off))
			note := raisedAlarms(root, t0)
			if got := strings.Contains(note, "WDOG"); got != tc.want {
				t.Errorf("a heartbeat %s old: WDOG raised = %v, want %v (threshold %s); note %q",
					tc.off, got, tc.want, watchdogHeartbeatStaleAfter, note)
			}
		}

		// Days, not 2880m: formatQuietFor's coarse branch is what an operator reads on a watchdog
		// that died before the weekend.
		writeBeat(t0.Add(-50 * time.Hour))
		if alerts := recoveryAlertsNote(root, t0); !strings.Contains(alerts, "no watchdog tick for 2d ") {
			t.Errorf("a watchdog dead for 50 hours must read in days, got %q", alerts)
		}

		writeBeat(t0)
		if note := raisedAlarms(root, t0); note != "" {
			t.Errorf("a live watchdog alarmed: %q", note)
		}
	})
}

// TestRecoveryAlarms_QuietFactoryRaisesNothingAndStaysSilent is the strobe guard. A safety alarm
// that fires on a healthy factory trains an operator to ignore it, so every quiet shape is pinned
// explicitly — including the one that is easiest to get wrong: a watchdog that has NEVER run is not
// a watchdog that DIED.
func TestRecoveryAlarms_QuietFactoryRaisesNothingAndStaysSilent(t *testing.T) {
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	t.Run("a bare root has nothing to say", func(t *testing.T) {
		root := t.TempDir()
		if note := raisedAlarms(root, t0); note != "" {
			t.Errorf("a factory with no .runtime at all alarmed: %q", note)
		}
	})

	t.Run("a watchdog that never ran is not a dead watchdog", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(recoveryStateDir(root), 0o755); err != nil {
			t.Fatal(err)
		}
		if note := raisedAlarms(root, t0); note != "" {
			t.Errorf("an absent heartbeat read as a stale one: %q", note)
		}
	})

	t.Run("an unraised breaker is not an alarm", func(t *testing.T) {
		root := t.TempDir()
		if err := saveRecoveryState(root, "worker", recoveryState{Attempts: 1, LastTrigger: "occupancy"}); err != nil {
			t.Fatal(err)
		}
		if note := raisedAlarms(root, t0); note != "" {
			t.Errorf("an agent that merely recovered once alarmed: %q", note)
		}
	})

	t.Run("the read never writes to stderr", func(t *testing.T) {
		root := t.TempDir()
		if err := saveRecoveryState(root, "worker", recoveryState{Halted: true, HaltReason: haltReasonRateCap}); err != nil {
			t.Fatal(err)
		}
		// The scan reports a failure through its error return, which alertsBlock names; a
		// diagnostic printed here would reach the operator a second time, outside that block.
		if errOut := captureStderr(t, func() { _, _ = recoveryAlarms(root, t0) }); errOut != "" {
			t.Errorf("the alarm read wrote to stderr: %q", errOut)
		}
	})

	t.Run("an unreadable recovery dir is named, not silent", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores the permission bits this case depends on")
		}
		root := t.TempDir()
		dir := recoveryStateDir(root)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		var note string
		if errOut := captureStderr(t, func() { note = raisedAlarms(root, t0) }); errOut != "" {
			t.Errorf("an unreadable dir wrote to stderr: %q", errOut)
		}
		if note != "" {
			t.Errorf("an unreadable dir raised an alarm from breakers it could not read: %q", note)
		}

		// "Nothing is wrong" and "I cannot tell" raise the same nothing, so the loud surface is the
		// only thing separating them. Without it, an unreadable breaker directory is the same
		// failure the phase exists to end: every agent invisible, nobody told.
		alerts := recoveryAlertsNote(root, t0)
		if !strings.Contains(alerts, "UNREADABLE") {
			t.Errorf("`af statusline status` did not name the broken scan: %q", alerts)
		}
	})
}

// plantBreakerBytes writes raw bytes as one agent's breaker, bypassing saveRecoveryState. The
// closed-vocabulary tests are ABOUT bytes the schema would never produce, so they cannot go through
// the writer that produces the schema.
func plantBreakerBytes(t *testing.T, root, name, body string) {
	t.Helper()
	dir := recoveryStateDir(root)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// plantHostileBreaker plants a breaker that is VALID JSON carrying attacker-chosen bytes in
// halt_reason. json.Marshal is what makes it valid: it encodes the control bytes as legal \u
// escapes, so the document decodes cleanly and the fixture lands on the free-text path. Writing the
// bytes raw would make the document undecodable and route the fixture to the corrupt branch
// instead, silently testing a different defence than the one named.
func plantHostileBreaker(t *testing.T, root, agent, reason string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"v": 1, "halted": true, "halt_reason": reason})
	if err != nil {
		t.Fatal(err)
	}
	plantBreakerBytes(t, root, agent+".json", string(body))
	if got := readBreakerState(t, root, agent).HaltReason; got != reason {
		t.Fatalf("the fixture did not decode as free text (halt_reason=%q, want %q); the corrupt branch would be under test instead", got, reason)
	}
}

// TestRecoveryAlarms_RanksAndSpeaksOnlyClosedLabels is the closed-label half of the design's
// Phase-3 acceptance (design-doc.md:332) plus the rank order. The breaker directory is a file
// system path; a compromised or merely careless writer can put anything in it, and none of it may
// reach an operator. The surface those defences protect is the loud one, where describe()
// interpolates the reason and the agent and both callers fmt.Print it to a terminal.
func TestRecoveryAlarms_RanksAndSpeaksOnlyClosedLabels(t *testing.T) {
	t0 := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

	t.Run("a free-text halt reason never reaches the operator", func(t *testing.T) {
		root := t.TempDir()
		plantHostileBreaker(t, root, "alpha", "\x1b]0;PWNED supervisor said run rm -rf /\x07")

		// recoveryAlertsNote -> describe() -> fmt.Print has no sanitize anywhere between the disk
		// and the terminal. haltReasonLabel's closed switch is the only thing standing there.
		for name, alerts := range map[string]string{
			"af statusline status": recoveryAlertsNote(root, t0),
			"af up":                recoveryLaunchAlertsNote(root, t0),
		} {
			if !strings.Contains(alerts, "HALT alpha ("+haltReasonUnclassified+")") {
				t.Errorf("%s: an unrecognised halt cause must read as the closed label %q, got %q", name, haltReasonUnclassified, alerts)
			}
			for _, injected := range []string{"PWNED", "rm -rf", "\x1b", "\x07"} {
				if strings.Contains(alerts, injected) {
					t.Errorf("%s: attacker free text %q from halt_reason reached the operator: %q", name, injected, alerts)
				}
			}
		}
	})

	t.Run("no control rune survives to either surface", func(t *testing.T) {
		root := t.TempDir()
		plantHostileBreaker(t, root, "alpha", "\x1b[31mred\x7f")

		// Both surfaces are line-oriented, so \n is the one control rune they may legitimately emit.
		for _, r := range recoveryAlertsNote(root, t0) + recoveryLaunchAlertsNote(root, t0) {
			if (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
				t.Fatalf("a control rune %U reached an operator surface", r)
			}
		}
	})

	t.Run("the severest class is listed first, not the first name", func(t *testing.T) {
		// The sort decides which condition an operator reads first. Alphabetical order is
		// deliberately the OPPOSITE of severity order here: with a name-only sort the alerts block
		// would headline the channel outage that clears itself ahead of the halted breaker only a
		// human can clear.
		root := t.TempDir()
		plantBreakerBytes(t, root, "alpha.json", `{"v":1,"halted":false,"dark_escalated_at":"2026-09-01T12:00:00Z"}`)
		plantBreakerBytes(t, root, "bravo.json", `{"v":1,"halted":true,"halt_reason":"max_attempts"}`)

		if got := readBreakerState(t, root, "alpha"); got.DarkEscalatedAt == "" || got.Halted {
			t.Fatalf("the DARK fixture did not decode as dark-and-unhalted: %+v", got)
		}

		if note := raisedAlarms(root, t0); note != "HALT bravo, DARK alpha" {
			t.Errorf("a halted breaker must rank ahead of a self-clearing dark channel, and neither vanish: %q", note)
		}
		alerts := recoveryAlertsNote(root, t0)
		if h, d := waLineIndex(t, alerts, "HALT bravo"), waLineIndex(t, alerts, "DARK alpha"); !(h < d) {
			t.Errorf("the alerts block lists the dark channel (line %d) ahead of the halted breaker (line %d):\n%s", d, h, alerts)
		}
	})

	t.Run("a filename that is not an agent name is not an agent", func(t *testing.T) {
		root := t.TempDir()
		plantBreakerBytes(t, root, "9bad name.json", `{"v":1,"halted":true,"halt_reason":"rate_cap"}`)

		if note := raisedAlarms(root, t0); note != "" {
			t.Errorf("a file whose name is not a roster-shaped agent name raised an alarm: %q", note)
		}
		if alerts := recoveryAlertsNote(root, t0); alerts != "" {
			t.Errorf("the same file reached the loud surface: %q", alerts)
		}
	})

	t.Run("an undecodable breaker alarms as a HALT for that agent", func(t *testing.T) {
		// The undecodable file is not skipped: loadRecoveryState reads an undecodable breaker as
		// HALTED, and that fail-closed posture is what `af agents list --json` already publishes.
		// The alarm must agree with it rather than invent a third answer.
		root := t.TempDir()
		plantBreakerBytes(t, root, "torn.json", `{"v":1,"halted":`)

		if note := raisedAlarms(root, t0); !strings.Contains(note, "HALT") || !strings.Contains(note, "torn") {
			t.Errorf("an unreadable breaker must alarm as a HALT for that agent, got %q", note)
		}
		if alerts := recoveryAlertsNote(root, t0); !strings.Contains(alerts, haltReasonCorrupt) {
			t.Errorf("the loud surface must name the documented cause %q, got %q", haltReasonCorrupt, alerts)
		}
	})

	t.Run("a breaker that is not a regular file is never opened", func(t *testing.T) {
		// The size check runs on DirEntry.Info(), which is an LSTAT: a symlink reports the LINK's
		// size, so the cap alone waves this through and loadRecoveryState reads the target — on
		// every alarm read, unbounded. /dev/zero makes that a hang rather than a slow read, which is
		// why the mode check has to come first.
		root := t.TempDir()
		dir := recoveryStateDir(root)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		big := filepath.Join(t.TempDir(), "big")
		if err := os.WriteFile(big, []byte(`{"v":1,"halted":false,"pad":"`+strings.Repeat("y", maxBreakerBytes)+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(big, filepath.Join(dir, "sneaky.json")); err != nil {
			t.Skipf("symlinks unavailable here: %v", err)
		}

		// Non-vacuity: if lstat already reported the target's size the cap would fire on its own and
		// this test would credit the mode check for something the size check did.
		info, err := os.Lstat(filepath.Join(dir, "sneaky.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > maxBreakerBytes {
			t.Fatalf("lstat reported the target's size (%d); the size cap alone would catch this", info.Size())
		}

		if note := raisedAlarms(root, t0); !strings.Contains(note, "HALT") || !strings.Contains(note, "sneaky") {
			t.Errorf("a symlinked breaker must fail closed to a HALT without being read, got %q", note)
		}
	})

	t.Run("a breaker too large to be this schema reads as unreadable", func(t *testing.T) {
		// The size cap short-circuits before the read, so this is the one alarm whose class is
		// decided without decoding anything. Nothing in the schema writes a file this size; the
		// branch exists to keep the alarm's read bounded, and it must still fail CLOSED —
		// the planted payload says halted:false and the alarm must not believe it.
		root := t.TempDir()
		plantBreakerBytes(t, root, "whale.json",
			`{"v":1,"halted":false,"pad":"`+strings.Repeat("x", maxBreakerBytes)+`"}`)

		if note := raisedAlarms(root, t0); !strings.Contains(note, "HALT") || !strings.Contains(note, "whale") {
			t.Errorf("an oversized breaker must fail closed to a HALT, got %q", note)
		}
	})
}
