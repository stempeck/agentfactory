package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

type alarm788 struct{ class, agent string }

// alarm788All is one alarm of every class, each on a different agent, so a leaked name is as
// detectable as a leaked class.
var alarm788All = []alarm788{
	{alarmClassHalt, "bravo"},
	{alarmClassDark, "alpha"},
	{alarmClassNoStep, "charlie"},
	{alarmClassWindow, "manager"},
	{alarmClassStartup, "manager"},
	{alarmClassWdog, ""},
}

// plantAlarm788 writes breakers through waWrite rather than plantBreakerBytes so the fixture also
// compiles under the integration tag, where the 80-column pane test reuses it.
func plantAlarm788(t *testing.T, root string, x waFixture, a alarm788) {
	t.Helper()
	breaker := func(body string) {
		waWrite(t, filepath.Join(recoveryStateDir(root), a.agent+".json"), []byte(body))
	}
	switch a.class {
	case alarmClassHalt:
		breaker(`{"v":1,"halted":true,"halt_reason":"max_attempts"}`)
	case alarmClassDark:
		breaker(`{"v":1,"halted":false,"dark_escalated_at":"2026-09-01T12:00:00Z"}`)
	case alarmClassNoStep:
		breaker(`{"v":1,"halted":false,"no_step_escalated_at":"2026-09-01T12:00:00Z"}`)
	case alarmClassWindow:
		waPlantMismatch(t, root, x, nil)
	case alarmClassStartup:
		ssPlant(t, root, a.agent, ssTurn(104233, 90000, "2.1.322", "present"))
	case alarmClassWdog:
		waStaleHeartbeat(t, root, x.now)
	default:
		t.Fatalf("no planter for class %q", a.class)
	}
}

func raisedPairs788(t *testing.T, root string, now time.Time) []string {
	t.Helper()
	raised, err := recoveryAlarms(root, now)
	if err != nil {
		t.Fatalf("recoveryAlarms: %v", err)
	}
	var got []string
	for _, a := range raised {
		got = append(got, a.class+" "+a.agent)
	}
	return got
}

const payload788Neutral = `{"session_id":"noalarm","model":{"display_name":"modelX"},"workspace":{"project_dir":"/p"},"cost":{"total_cost_usd":1.00}}`

var alarmTokens788 = []string{"⚠", "×", "HALT", "DARK", "NOSTEP", "WINDOW", "STARTUP", "WDOG",
	"alpha", "bravo", "charlie", "manager", "debugger"}

// TestStatuslinePane_NoAlarmTokenUnderEveryAlarmCombination pins KR-4 / D19 over the whole power set
// of the six classes: the pane names its own agent and nothing an alarm would say.
func TestStatuslinePane_NoAlarmTokenUnderEveryAlarmCombination(t *testing.T) {
	for mask := 0; mask < 1<<len(alarm788All); mask++ {
		var planted []alarm788
		var label []string
		for i, a := range alarm788All {
			if mask&(1<<i) != 0 {
				planted = append(planted, a)
				label = append(label, a.class)
			}
		}
		name := "none"
		if len(label) > 0 {
			name = strings.Join(label, "+")
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv(noColorKey, "1")
			root := enabledFactory(t)
			waRoster(t, root, "manager", "worker")
			x := newWaFixture()
			var want []string
			for _, a := range planted {
				plantAlarm788(t, root, x, a)
				want = append(want, a.class+" "+a.agent)
			}

			got := raisedPairs788(t, root, x.now)
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("the fixture raised %q, want exactly %q", got, want)
			}

			out := render788(t, root, payload788Neutral, "worker", x.now)
			var leaked []string
			for _, tok := range alarmTokens788 {
				if strings.Contains(out, tok) {
					leaked = append(leaked, tok)
				}
			}
			if len(leaked) > 0 {
				t.Errorf("the pane carries alarm tokens or other agents' names %q: %q", leaked, out)
			}
			if line1 := firstLine788(out); !strings.HasPrefix(line1, "worker | ") {
				t.Errorf("line 1 must lead with the pane's own agent, got %q", line1)
			}
		})
	}
}

// TestStatuslinePane_OwnAlarmNotShownEither pins D19 option [a]: the running agent's own alarm stays
// off its pane too, and its name appears once, as the lead.
func TestStatuslinePane_OwnAlarmNotShownEither(t *testing.T) {
	t.Setenv(noColorKey, "1")
	root := enabledFactory(t)
	plantAlarm788(t, root, newWaFixture(), alarm788{alarmClassHalt, "worker"})
	if got := raisedPairs788(t, root, now788); len(got) != 1 || got[0] != "HALT worker" {
		t.Fatalf("the fixture raised %q, want exactly [HALT worker]", got)
	}

	out := render788(t, root, payload788Neutral, "worker", now788)
	for _, tok := range []string{"HALT", "⚠"} {
		if strings.Contains(out, tok) {
			t.Errorf("the pane carries its own agent's alarm token %q: %q", tok, out)
		}
	}
	line1 := firstLine788(out)
	if !strings.HasPrefix(line1, "worker | ") {
		t.Errorf("line 1 must lead with the pane's own agent, got %q", line1)
	}
	if n := strings.Count(line1, "worker"); n != 1 {
		t.Errorf("the agent name must appear exactly once on line 1 (the lead), got %d in %q", n, line1)
	}
}

// TestRenderCore_ReadsNoAlarmSource pins D19 structurally: the render hot path reads no alarm, so no
// future alarm class can reach the pane by being added to the scan.
func TestRenderCore_ReadsNoAlarmSource(t *testing.T) {
	body := funcBody(t, "statusline.go", "func runStatuslineRenderCore(")
	if strings.Contains(body, "recoveryAlarm") {
		t.Errorf("runStatuslineRenderCore still reads an alarm source (recoveryAlarm*) on the render path")
	}
}

// TestStatuslineStatus_AlertsBlockMakesNoPaneClaim pins D6: the status alerts header stops claiming
// the pane carries a class, while the alarm lines, the `af up` header and the scan-error line stay.
func TestStatuslineStatus_AlertsBlockMakesNoPaneClaim(t *testing.T) {
	root := t.TempDir()
	plantAlarm788(t, root, newWaFixture(), alarm788{alarmClassHalt, "worker"})

	alerts := recoveryAlertsNote(root, now788)
	if !strings.Contains(alerts, "alerts: 1 raised (agent statuslines do not show alarms)\n") {
		t.Errorf("the status header must say agent statuslines do not show alarms:\n%s", alerts)
	}
	if strings.Contains(alerts, "statusline pane carries") {
		t.Errorf("the status header still claims the pane carries a class:\n%s", alerts)
	}
	if line := findLineWith(alerts, "HALT worker (max_attempts)", "af recovery reset worker"); line == "" {
		t.Errorf("the class/agent/reason/clearing-verb line is gone:\n%s", alerts)
	}

	if launch := recoveryLaunchAlertsNote(root, now788); !strings.Contains(launch, "alerts: 1 raised (watchdog alarms omitted; this command starts it)\n") {
		t.Errorf("the af up header changed:\n%s", launch)
	}

	t.Run("the scan-error line is unchanged", func(t *testing.T) {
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
		if alerts := recoveryAlertsNote(root, now788); !strings.Contains(alerts,
			"  no agent can be reported on until this is fixed; the statusline pane is silent about it by design\n") {
			t.Errorf("the scan-error line changed:\n%s", alerts)
		}
	})
}

// TestRecoveryAlarms_ComputationUnchangedAcrossClasses pins DNC-5: what is raised, in what order, and
// what each loud line says, captured literally from HEAD 5a6e96c2 for an all-classes fixture.
func TestRecoveryAlarms_ComputationUnchangedAcrossClasses(t *testing.T) {
	root := t.TempDir()
	waRoster(t, root, "manager", "worker")
	x := newWaFixture()
	for _, a := range alarm788All {
		plantAlarm788(t, root, x, a)
	}

	raised, err := recoveryAlarms(root, x.now)
	if err != nil {
		t.Fatalf("recoveryAlarms: %v", err)
	}
	var got []string
	for _, a := range raised {
		got = append(got, fmt.Sprintf("%s|%s|%s", a.class, a.agent, a.describe()))
	}

	want := []string{
		"HALT|bravo|HALT bravo (max_attempts) — no further automatic recovery; run 'af recovery reset bravo' after investigating",
		"DARK|alpha|DARK alpha — occupancy channel silent; clears itself once the channel reads fresh again, " +
			"or run 'af recovery reset alpha' if the agent is gone for good",
		"NOSTEP|charlie|NOSTEP charlie — session with no open step; clears itself once the channel reads fresh again, " +
			"or run 'af recovery reset charlie' if the agent is gone for good",
		"WINDOW|manager|WINDOW manager (mismatch) — agent \"manager\": profile \"fable-5-2\" declares a 1000000-token window, but Claude Code 2.1.308\n" +
			"    applied 200000 to model \"claude-fable-5-2\" (first seen 2026-11-10, 44 sessions). " +
			"Clears when this agent's session reports the declared window, or at its next launch on another identity: " +
			"install a Claude Code version that knows the model or change the profile's CLAUDE_CODE_MAX_CONTEXT_TOKENS (af config models set), " +
			"then relaunch it from an operator shell with 'tmux kill-session -t =af-manager' and 'af up manager'; editing models.json alone ends nothing.",
		"STARTUP|manager|STARTUP manager — startup turn 104233 > 90000 tokens (harness 2.1.322). " +
			"Clears when this agent's next measured startup is within budget with its rulings block delivered, " +
			"or run 'af recovery reset manager' if the agent is gone for good.",
		"WDOG||WDOG no watchdog tick for 2h — recovery is unsupervised; check the watchdog session and re-run 'af up'",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the alarm computation moved:\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
