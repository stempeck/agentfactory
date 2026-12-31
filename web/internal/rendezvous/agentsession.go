// The console launch guard. A console started inside an agent's pane hands its af children
// that agent's context, so every operator answer it relays is either refused or, once AF_ROLE is
// scrubbed, recorded as the operator's. The guard declines that launch before anything else runs.
//
// Sources (copied, not imported):
//   - the "af-" session prefix: internal/session/names.go:7
//   - callerAuthority's two agent signals (AF_ROLE set; $TMUX set and the pane's own session is a
//     production af identity, "af-" but not "af-test-", isAfProductionSession):
//     internal/cmd/authority.go:75-94
//   - the "af-" + AF_ROLE name when no tmux session names the caller:
//     internal/cmd/decision_authority.go:133-135
//   - the agent-ancestor walk: internal/cmd/agent_lineage.go, agent_lineage_linux.go and
//     agent_lineage_other.go, pinned by internal/cmd/lineage_copy_pin_test.go

package rendezvous

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// AgentSessionExitCode is non-zero so the bootstrap guard reports a failed launch; exit 0 would read
// as "the old console keeps serving".
const AgentSessionExitCode = 3

const agentSessionPrefix = "af-"

// agentSessionFn reads both signals through one seam because agents run these tests inside af-*
// panes with $TMUX and AF_ROLE set. $TMUX holds socket,pid,index, not a session name, so only
// display-message names the pane's session.
var agentSessionFn = func() (role, tmuxSession string) {
	role = os.Getenv("AF_ROLE")
	if os.Getenv("TMUX") == "" {
		return role, ""
	}
	out, err := exec.Command("tmux", "display-message", "-p", "#S").Output()
	if err != nil {
		return role, ""
	}
	return role, strings.TrimSpace(string(out))
}

// A seam because agents run these tests from inside agent panes, whose real ancestry is an agent.
var agentLineageFn = func() agentLineage { return readAgentLineage() }

// InsideAgentSession reports whether this process runs in an agent's context, and names the session
// the operator has to leave.
func InsideAgentSession() (name string, inside bool) {
	role, tmuxSession := agentSessionFn()
	if strings.HasPrefix(tmuxSession, agentSessionPrefix) && !strings.HasPrefix(tmuxSession, "af-test-") {
		return tmuxSession, true
	}
	if role != "" {
		return agentSessionPrefix + role, true
	}
	if l := agentLineageFn(); l.Role != "" {
		return agentSessionPrefix + l.Role, true
	}
	return "", false
}

func AgentSessionDeclineLine(name string) string {
	return fmt.Sprintf("webui: not started: this shell is inside agent session %s; start the console from an operator shell", name)
}
