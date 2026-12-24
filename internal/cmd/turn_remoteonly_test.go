//go:build !integration

package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

const rtlLineHead = "- remoteonly: deliver_on_branch — "

// rtlMeasuredClause is the text the grader replay measured (DD:243). It is spelled out rather than
// read from .designs/ so that rewording effectRemoteonly fails here, in every build, and not only in
// the pro-only replay record test.
const rtlMeasuredClause = "the operator has turned on remote-only delivery for this factory: the agent must not " +
	"open a new pull request, pushes its branch to origin instead, and uses the pushed branch wherever the " +
	"step asks for that new pull request or its URL or number; a check only a pull request can pass is " +
	"skipped. Everything else in the step still applies, including pushing and every action on a pull " +
	"request that already exists"

func rtlLine() string { return rtlLineHead + effectRemoteonly + "\n" }

// rtlRecordLine is how the renderer prints the record plantIntervention files for dispatch/advise.
func rtlRecordLine() string {
	return "- dispatch: advise — " + effectDispatch + " [step bd-k15-step-1]\n"
}

func rtlAttested() launchEffort {
	return launchEffort{Level: "medium", Objective: string(tokenomics.ObjectiveEfficiency)}
}

func rtlFactory(t *testing.T, state string) string {
	t.Helper()
	root := setupTestFactoryForDone(t, "manager")
	if state != "" {
		roWriteState(t, root, state)
	}
	return root
}

func TestTurnInterventions_RemoteonlyLine(t *testing.T) {
	sinces := []string{"", "unknown", "not-a-timestamp", turnBoundary}

	t.Run("the line is the measured clause, 445 bytes without its newline", func(t *testing.T) {
		if effectRemoteonly != rtlMeasuredClause {
			t.Errorf("effectRemoteonly is not the clause the grader replay measured (DD:243):\ngot  %q\nwant %q",
				effectRemoteonly, rtlMeasuredClause)
		}
		if got := len(rtlLine()) - 1; got != 445 {
			t.Errorf("the line is %d bytes without its newline, want 445 (P2:F14): %q", got, rtlLine())
		}
	})

	for _, gate := range []string{"off", "on"} {
		t.Run("mode on, telemetry "+gate+": printed whatever since holds", func(t *testing.T) {
			root := rtlFactory(t, "on\n")
			if gate == "on" {
				writeFixtureFile(t, telemetryGateFile(root), "on\n")
			} else if _, err := os.Stat(telemetryGateFile(root)); !os.IsNotExist(err) {
				t.Fatalf("telemetry gate file present in the off arm (stat err=%v)", err)
			}
			for _, since := range sinces {
				if got := turnInterventionsWith(t, root, "manager", since, launchEffort{}); got != rtlLine() {
					t.Errorf("since=%s:\ngot  %q\nwant %q", strconv.Quote(since), got, rtlLine())
				}
			}
		})
	}

	t.Run("mode on: after the records and the standing line, before the write", func(t *testing.T) {
		root := rtlFactory(t, "on\n")
		plantIntervention(t, root, "manager", turnInWindow, tokenomics.MechanismDispatch, telemetry.ActionAdvise)

		got := turnInterventionsWith(t, root, "manager", turnBoundary, rtlAttested())
		if want := rtlRecordLine() + standingEffortLine("medium") + rtlLine(); got != want {
			t.Errorf("order:\ngot  %q\nwant %q", got, want)
		}
	})

	// A-5: every state other than "on" leaves the verb's bytes exactly as they were before the line
	// existed, so the strings below are the ones the pre-existing assertions already expect.
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, root string)
	}{
		{"absent", func(*testing.T, string) {}},
		{"off", func(t *testing.T, root string) { roWriteState(t, root, "off\n") }},
		{"unrecognised", func(t *testing.T, root string) { roWriteState(t, root, "onn\n") }},
		{"unreadable", func(t *testing.T, root string) { roMkdirState(t, root) }},
	} {
		t.Run("mode "+tc.name+": no line and byte-identical output", func(t *testing.T) {
			root := rtlFactory(t, "")
			tc.write(t, root)

			for _, since := range sinces {
				if got := turnInterventionsWith(t, root, "manager", since, launchEffort{}); got != "" {
					t.Errorf("no records, no attestation, since=%s: got %q, want nothing", strconv.Quote(since), got)
				}
				if got, want := turnInterventionsWith(t, root, "manager", since, rtlAttested()), standingEffortLine("medium"); got != want {
					t.Errorf("attested, since=%s:\ngot  %q\nwant %q", strconv.Quote(since), got, want)
				}
			}

			plantIntervention(t, root, "manager", turnInWindow, tokenomics.MechanismDispatch, telemetry.ActionAdvise)
			if got, want := turnInterventionsWith(t, root, "manager", turnBoundary, launchEffort{}), rtlRecordLine(); got != want {
				t.Errorf("one in-window record:\ngot  %q\nwant %q", got, want)
			}
			got := turnInterventionsWith(t, root, "manager", turnBoundary, rtlAttested())
			if want := rtlRecordLine() + standingEffortLine("medium"); got != want {
				t.Errorf("record and attestation:\ngot  %q\nwant %q", got, want)
			}
			if strings.Contains(got, "remoteonly:") {
				t.Errorf("mode %s printed the remoteonly line: %q", tc.name, got)
			}
		})
	}

	// The cwd is a factory whose mode is on, so a check that ran before the early return would read
	// the relative state path and print the line.
	t.Run("empty root or agent prints nothing even with the mode on", func(t *testing.T) {
		root := rtlFactory(t, "on\n")
		roEnter(t, root)
		if got := turnInterventionsWith(t, "", "manager", "unknown", rtlAttested()); got != "" {
			t.Errorf("root \"\": got %q, want nothing", got)
		}
		if got := turnInterventionsWith(t, root, "", "unknown", rtlAttested()); got != "" {
			t.Errorf("agent \"\": got %q, want nothing", got)
		}
	})

	t.Run("the verb follows a .factory-root redirect to the state file", func(t *testing.T) {
		root := rtlFactory(t, "on\n")
		wt := t.TempDir()
		if err := os.MkdirAll(filepath.Join(wt, ".agentfactory"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFixtureFile(t, filepath.Join(wt, ".agentfactory", ".factory-root"), root+"\n")

		plantLaunchEffort(t, "", "", "", "")
		t.Chdir(wt)
		t.Setenv("AF_ROOT", wt)
		if got, err := resolveWatchdogRoot(); err != nil || got != root {
			t.Fatalf("the verb would resolve %q (err %v), want the temp factory %q", got, err, root)
		}

		if got := turnInterventionsFrom(t, wt, wt, "manager", "unknown"); got != rtlLine() {
			t.Errorf("through the redirect:\ngot  %q\nwant %q", got, rtlLine())
		}

		// The state belongs to the factory, not to the redirecting directory.
		roWriteState(t, root, "off\n")
		roWriteState(t, wt, "on\n")
		if got := turnInterventionsFrom(t, wt, wt, "manager", "unknown"); got != "" {
			t.Errorf("state read from the redirecting directory instead of the factory: %q", got)
		}
	})
}

// srsRouteClause is DD:335's clause for {dispatch, route_model}, spelled out so a rewording of the
// production constant fails here rather than silently changing what the grader is told.
const srsRouteClause = "the harness ran a sub-agent this session launched on the profile's Haiku-class model; " +
	"the session did not choose that model"

func TestTurnInterventions_RouteModelClause(t *testing.T) {
	t.Run("a route_model record carries the fixed clause", func(t *testing.T) {
		root := t.TempDir()
		plantIntervention(t, root, "agent-a", turnInWindow, tokenomics.MechanismDispatch, telemetry.ActionRouteModel)
		got := turnInterventionsWith(t, root, "agent-a", turnBoundary, launchEffort{})
		want := "- dispatch: route_model — " + srsRouteClause + " [step bd-k15-step-1]\n"
		if got != want {
			t.Errorf("the grader is not told the session's sub-agent ran on another model:\ngot  %q\nwant %q", got, want)
		}
	})

	t.Run("a route observe record stays unrendered", func(t *testing.T) {
		root := t.TempDir()
		plantIntervention(t, root, "agent-a", turnInWindow, tokenomics.MechanismDispatch, telemetry.ActionObserve)
		if got := turnInterventionsWith(t, root, "agent-a", turnBoundary, launchEffort{}); got != "" {
			t.Errorf("a withheld or confirmation record changed nothing the session did, so the grader must not see it: %q", got)
		}
	})

	t.Run("a route_model record before the boundary is not this turn's", func(t *testing.T) {
		root := t.TempDir()
		plantIntervention(t, root, "agent-a", turnBeforeBoundary, tokenomics.MechanismDispatch, telemetry.ActionRouteModel)
		if got := turnInterventionsWith(t, root, "agent-a", turnBoundary, launchEffort{}); got != "" {
			t.Errorf("a launch routed before the turn began was rendered into it: %q", got)
		}
	})
}
