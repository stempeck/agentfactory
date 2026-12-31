package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

// A recovery attempt counts toward the breaker only inside its attempt window: the next attempt
// after the window rewinds the count to zero before adding itself. These tests pin that the
// operator-facing verdict says the same thing on every surface that shows it.

type windowVerdictCase struct {
	name   string
	window string // startup.json recovery.attempt_window_secs; "" leaves startup.json absent, unreadableStartup corrupts it
	state  func(now time.Time) recoveryState
	want   string
}

func windowVerdictCases() []windowVerdictCase {
	return []windowVerdictCase{
		{"one attempt whose default window has passed", "", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-31 * time.Minute))}
		}, recoveryStatusNone},
		{"two attempts whose default window has passed", "", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 2, WindowStart: recoveryStamp(now.Add(-26 * time.Hour))}
		}, recoveryStatusNone},
		{"one attempt inside the default window", "", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-29 * time.Minute))}
		}, recoveryStatusRecovering},
		{"a pending confirmation after the window has passed", "", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-2 * time.Hour)), PendingStepID: "step-1"}
		}, recoveryStatusRecovering},
		{"a latched breaker after the window has passed", "", func(now time.Time) recoveryState {
			return recoveryState{Halted: true, HaltReason: haltReasonMaxAttempts, Attempts: 3,
				WindowStart: recoveryStamp(now.Add(-2 * time.Hour))}
		}, recoveryStatusHalted},
		{"one attempt inside a configured three-hour window", "10800", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-2 * time.Hour))}
		}, recoveryStatusRecovering},
		{"one attempt past a configured ten-minute window", "600", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-11 * time.Minute))}
		}, recoveryStatusNone},
		{"an old attempt when startup.json is unreadable", unreadableStartup, func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-24 * time.Hour))}
		}, recoveryStatusRecovering},
		{"rate-cap pressure past the attempt window", "", func(now time.Time) recoveryState {
			return recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-2 * time.Hour)),
				RateCapCount: 6, RateCapWindowStart: recoveryStamp(now.Add(-10 * time.Hour))}
		}, recoveryStatusNone},
	}
}

const unreadableStartup = "unreadable"

func writeAttemptWindow(t *testing.T, root, window string) {
	t.Helper()
	if window == "" {
		return
	}
	body := `{"recovery":{"attempt_window_secs":` + window + `}}`
	if window == unreadableStartup {
		body = "{not json"
	}
	if err := os.WriteFile(config.StartupConfigPath(root), []byte(body), 0o644); err != nil {
		t.Fatalf("write startup.json: %v", err)
	}
}

func TestRecoveryVerdictEndsWithItsAttemptWindow_AgentsList(t *testing.T) {
	for _, c := range windowVerdictCases() {
		t.Run(c.name, func(t *testing.T) {
			dir := setupTestFactoryForStep(t)
			realDir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatalf("eval symlinks: %v", err)
			}
			t.Chdir(dir)
			writeAgentsJSON(t, dir, `{"agents":{"worker":{"type":"autonomous","description":"d","formula":"minimalworker"}}}`)
			installMemStore(t)
			installFakeTmuxPresent(t, session.SessionName("worker"))
			writeAttemptWindow(t, realDir, c.window)
			if err := saveRecoveryState(realDir, "worker", c.state(time.Now())); err != nil {
				t.Fatalf("plant breaker: %v", err)
			}

			row, ok := decodeAgentRecoveryRows(t, invokeAgentsList(t))["worker"]
			if !ok {
				t.Fatal("af agents list --json has no row for worker")
			}
			if row.Recovery != c.want {
				t.Errorf("af agents list --json recovery = %q, want %q", row.Recovery, c.want)
			}
		})
	}
}

func TestRecoveryVerdictEndsWithItsAttemptWindow_DecisionList(t *testing.T) {
	for _, c := range windowVerdictCases() {
		t.Run(c.name, func(t *testing.T) {
			f := dlSetup(t)
			writeAttemptWindow(t, f.root, c.window)
			if err := saveRecoveryState(f.root, "supervisor", c.state(f.now)); err != nil {
				t.Fatalf("plant breaker: %v", err)
			}
			l, _ := f.list()
			if l.Supervisor.Recovery != c.want {
				t.Errorf("af decision list --json supervisor.recovery = %q, want %q", l.Supervisor.Recovery, c.want)
			}
		})
	}
}

func TestRecoveryVerdictEndsWithItsAttemptWindow_ScheduleSkip(t *testing.T) {
	cron := config.CronSchedule{Name: "patrol", Agent: "af610-patrol", Every: "4h"}
	wantDetail := map[string]string{
		recoveryStatusNone:       "agent af610-patrol is busy",
		recoveryStatusRecovering: "agent af610-patrol is busy (recovery in progress)",
	}
	for _, c := range windowVerdictCases() {
		if c.want == recoveryStatusHalted {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			root := setupCronFactory(t)
			agents, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
			if err != nil {
				t.Fatalf("LoadAgentConfig: %v", err)
			}
			writeAttemptWindow(t, root, c.window)
			now := time.Now()
			fixCronClock(t, now)
			var argvs [][]string
			recordCronSlings(t, &argvs, nil)
			if err := saveRecoveryState(root, "af610-patrol", c.state(now)); err != nil {
				t.Fatalf("plant breaker: %v", err)
			}
			fake := newFakeTmux()
			fake.present[session.SessionName("af610-patrol")] = true
			st := &cronState{Crons: map[string]cronRecord{}}

			cmd, _, _ := phase3Cmd()
			processCrons(cmd, root, fake, cronTestCfg(cron), agents, nil, st, &dispatchCycleStats{start: now}, now)

			if len(argvs) != 0 {
				t.Fatalf("a busy agent's schedule must not fire; got %v", argvs)
			}
			if got := st.Crons["patrol"].LastDetail; got != wantDetail[c.want] {
				t.Errorf("schedule skip detail = %q, want %q", got, wantDetail[c.want])
			}
		})
	}
}

func TestRecoveryVerdictEndsWithItsAttemptWindow_DispatchStatus(t *testing.T) {
	for _, c := range windowVerdictCases() {
		t.Run(c.name, func(t *testing.T) {
			root := dispatchStatusFactory(t)
			state := dispatchState{Dispatched: map[string]dispatchEntry{
				"owner/repo#1": {Agent: "worker", ItemURL: "u1", Source: "issue", DispatchedAt: time.Now().UTC()},
			}}
			if err := saveDispatchState(root, &state); err != nil {
				t.Fatalf("save dispatch state: %v", err)
			}
			writeAttemptWindow(t, root, c.window)
			if err := saveRecoveryState(root, "worker", c.state(time.Now())); err != nil {
				t.Fatalf("plant breaker: %v", err)
			}

			entries := dispatchStatusEntries(t)
			if len(entries) != 1 {
				t.Fatalf("want 1 entry, got %d", len(entries))
			}
			// An agent with nothing to report omits the key, so "none" is its absence.
			var got string
			if raw, ok := entries[0]["recovery"]; ok {
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatalf("recovery is not a string: %v", err)
				}
			} else {
				got = recoveryStatusNone
			}
			if got != c.want {
				t.Errorf("af dispatch status --json recovery = %q, want %q", got, c.want)
			}
		})
	}
}

// The reviewer's breaker from PR #902: the verdict follows the re-stall window alone, while the
// rate cap, which it does not reflect, still halts the very next recycle.
func TestRecoveryVerdict_RateCapPressureIsNotReflectedButStillCounts(t *testing.T) {
	now := time.Now()
	cfg := testRecoveryConfig()
	st := recoveryState{Attempts: 1, WindowStart: recoveryStamp(now.Add(-2 * time.Hour)),
		RateCapCount: 6, RateCapWindowStart: recoveryStamp(now.Add(-10 * time.Hour))}
	window := time.Duration(cfg.AttemptWindowSecs) * time.Second

	if got := recoveryStatus(st, window, now); got != recoveryStatusNone {
		t.Errorf("verdict = %q, want %q: an attempt past the re-stall window no longer counts toward max_attempts",
			got, recoveryStatusNone)
	}
	if got := noteRecoveryAttempt(&st, triggerProgressBackstop, cfg, now); got != haltReasonRateCap {
		t.Errorf("next backstop recycle halts with %q, want %q: the rate cap keeps counting past the attempt window",
			got, haltReasonRateCap)
	}
}
