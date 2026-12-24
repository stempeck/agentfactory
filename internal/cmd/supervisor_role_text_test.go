package cmd

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/templates"
)

func renderRoleForSizeAndText(t *testing.T, role string) string {
	t.Helper()
	out, err := templates.New().RenderRole(role, templates.RoleData{
		Role:        "x",
		Description: "d",
		RootDir:     "/factory",
		WorkDir:     "/factory/.agentfactory/agents/x",
	})
	if err != nil {
		t.Fatalf("RenderRole(%s): %v", role, err)
	}
	return out
}

func TestSupervisorRoleTemplateNoLargerThanManager(t *testing.T) {
	sup, mgr := renderRoleForSizeAndText(t, "supervisor"), renderRoleForSizeAndText(t, "manager")
	if len(sup) > len(mgr) {
		t.Errorf("the supervisor renders to %d bytes, larger than the manager's %d", len(sup), len(mgr))
	}
}

// The facilitator tracks what asks the operator and leaves alone what does not. Every class of mail the code
// sends into the supervisor's mailbox is named in its "not a decision" list, or "when unsure, track it" turns
// the unlisted alarm into a phantom operator decision.
func TestSupervisorRoleText_NamesEveryAlarmClass(t *testing.T) {
	out := renderRoleForSizeAndText(t, "supervisor")

	classWord := map[string]string{
		alarmClassHalt:    escalationClassRecovery,
		alarmClassDark:    "RECOVERY",
		alarmClassNoStep:  "NOSTEP",
		alarmClassWindow:  "WINDOW_MISMATCH",
		alarmClassStartup: "STARTUP",
		alarmClassWdog:    "WATCHDOG",
	}
	if got, want := slices.Sorted(maps.Keys(classWord)), slices.Sorted(maps.Keys(alarmClassRank)); !slices.Equal(got, want) {
		t.Fatalf("classWord covers %v, alarmClassRank has %v: name the new class's mail in the role text and here", got, want)
	}
	startupWord, _, _ := strings.Cut(startupSignalSubject, ":")
	advisoryWord, _, _ := strings.Cut(contextAdvisorySubject, ":")

	words := slices.Collect(maps.Values(classWord))
	words = append(words, escalationClassRecovery, startupWord, advisoryWord,
		"WATCHDOG CIRCUIT BREAKER",   // watchdog.go:543
		"COMPACTION RATE ALERT",      // compact_handoff.go:146
		"FIDELITY_ESCALATION",        // hooks/fidelity-gate.sh:354
		"GUARD",                      // done.go:1310
		"IMPROVEMENT",                // improvement.go:1006
		"IMPROVEMENT_REAPED",         // improvement.go:1008
		"WORKFLOW_COMPLETE",          // dispatch.go:1294, :1310
		"WORKFLOW_STALL",             // dispatch.go:1319
		"Integration service",        // integration_services.go:236, "Integration service %s keeps dying"
		"ambiguous formula recovery", // up.go:450
		"HANDOFF",                    // the agent's own handoff mail to itself
		"COMPACTION",                 // the agent's own compaction note to itself
		"QUALITY_GATE",               // hooks/quality-gate.sh:159, mailed to $ROLE
		"GRADER_UNAVAILABLE",         // hooks/quality-gate.sh:25, hooks/fidelity-gate.sh:36
		"STEP_FIDELITY",              // hooks/fidelity-gate.sh:343, mailed to $ROLE
		"WORKTREE_CONTAINMENT",       // containment.go:388, self-addressed
		"MEMORY_HYGIENE",             // memory_nag.go:372
		"INTEGRATION_",               // integration_services.go:139, :152; integration_admission.go:35, :389; plugin_guard.go:70
		"REMOTEONLY_GUARD_DEGRADED",  // remoteonly.go:61
		"TOKENOMICS_",                // subagent_observer.go:179
		"SKILL_MISSING",              // sling.go:399
	)

	for _, w := range words {
		// A short class inside a longer one (RECOVERY in RECOVERY HALTED) must also be named on its own.
		rest := out
		for _, longer := range words {
			if longer != w && strings.Contains(longer, w) {
				rest = strings.ReplaceAll(rest, longer, "")
			}
		}
		if !strings.Contains(rest, w) {
			t.Errorf("the supervisor's role text does not name %q on its own", w)
		}
	}
}
