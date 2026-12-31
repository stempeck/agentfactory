package cmd

import (
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/session"
)

// TestDecisionAgentSessionRefusal_LineageOnly (D17): an agent recognised only by its lineage has no
// AF_ROLE and no TMUX, and the refusal must still name its session rather than a bare prefix.
func TestDecisionAgentSessionRefusal_LineageOnly(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{Role: "manager", Root: t.TempDir(), PID: 1})

	msg := decisionAgentSessionRefusal("answer")

	if want := "inside agent session " + session.SessionName("manager") + ";"; !strings.Contains(msg, want) {
		t.Errorf("refusal = %q, want it to contain %q", msg, want)
	}
	if bare := "inside agent session " + session.SessionName("") + ";"; strings.Contains(msg, bare) {
		t.Errorf("refusal names the bare prefix %q: %q", session.SessionName(""), msg)
	}
}
