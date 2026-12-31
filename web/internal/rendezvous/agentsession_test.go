package rendezvous

import "testing"

// stubAgentSession replaces every agent signal (environment, tmux session, lineage). Agents run these
// tests inside af-* panes with $TMUX and AF_ROLE set and an agent as an ancestor, so the ambient
// process must never decide an outcome.
func stubAgentSession(t *testing.T, role, tmuxSession, lineageRole string) {
	t.Helper()
	orig := agentSessionFn
	agentSessionFn = func() (string, string) { return role, tmuxSession }
	t.Cleanup(func() { agentSessionFn = orig })
	origLineage := agentLineageFn
	agentLineageFn = func() agentLineage { return agentLineage{Role: lineageRole} }
	t.Cleanup(func() { agentLineageFn = origLineage })
}

type agentSessionCase struct {
	role, tmuxSession string
	lineageRole       string
	wantName          string
	wantInside        bool
}

func checkInsideAgentSession(t *testing.T, cases []agentSessionCase) {
	t.Helper()
	for _, c := range cases {
		stubAgentSession(t, c.role, c.tmuxSession, c.lineageRole)
		name, inside := InsideAgentSession()
		if name != c.wantName || inside != c.wantInside {
			t.Errorf("AF_ROLE=%q tmux=%q lineage=%q: InsideAgentSession() = (%q, %v), want (%q, %v)",
				c.role, c.tmuxSession, c.lineageRole, name, inside, c.wantName, c.wantInside)
		}
	}
}

func TestInsideAgentSession_DeclinesAfPrefix(t *testing.T) {
	checkInsideAgentSession(t, []agentSessionCase{
		{tmuxSession: "af-alice", wantName: "af-alice", wantInside: true},
		{tmuxSession: "af-supervisor", wantName: "af-supervisor", wantInside: true},
	})

	// Every other consumer uses the symbols, so only this test pins RL-24's code and sentence.
	if AgentSessionExitCode != 3 {
		t.Errorf("AgentSessionExitCode = %d, want 3", AgentSessionExitCode)
	}
	const want = "webui: not started: this shell is inside agent session af-alice; start the console from an operator shell"
	if got := AgentSessionDeclineLine("af-alice"); got != want {
		t.Errorf("AgentSessionDeclineLine(%q) = %q, want %q", "af-alice", got, want)
	}
}

func TestInsideAgentSession_AllowsOperatorShellAndTestPrefix(t *testing.T) {
	checkInsideAgentSession(t, []agentSessionCase{
		{},
		{tmuxSession: "main"},
		{tmuxSession: "af-test-x"},
		{tmuxSession: "afx"},
	})
}

func TestInsideAgentSession_DeclinesAgentRoleWithoutTmux(t *testing.T) {
	checkInsideAgentSession(t, []agentSessionCase{
		{role: "bob", wantName: "af-bob", wantInside: true},
		{role: "bob", tmuxSession: "af-test-x", wantName: "af-bob", wantInside: true},
		{role: "bob", tmuxSession: "af-alice", wantName: "af-alice", wantInside: true},
	})
}

// A scrubbed environment does not hide an agent: a shell whose ancestor is an agent still hands that
// agent's context to the console's af children. The pane's session and AF_ROLE keep precedence
// because they name the session the operator has to leave more precisely.
func TestInsideAgentSession_DeclinesAgentAncestorWithoutRoleOrTmux(t *testing.T) {
	checkInsideAgentSession(t, []agentSessionCase{
		{lineageRole: "bob", wantName: "af-bob", wantInside: true},
		{lineageRole: "bob", tmuxSession: "main", wantName: "af-bob", wantInside: true},
		{lineageRole: "bob", tmuxSession: "af-test-x", wantName: "af-bob", wantInside: true},
		{lineageRole: "bob", tmuxSession: "af-alice", wantName: "af-alice", wantInside: true},
		{lineageRole: "bob", role: "carol", wantName: "af-carol", wantInside: true},
	})
}
