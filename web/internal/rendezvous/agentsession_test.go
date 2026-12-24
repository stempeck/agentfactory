package rendezvous

import "testing"

// stubAgentSession replaces both K19 signals. Agents run these tests inside af-* panes with $TMUX and
// AF_ROLE set, so the ambient environment must never decide an outcome.
func stubAgentSession(t *testing.T, role, tmuxSession string) {
	t.Helper()
	orig := agentSessionFn
	agentSessionFn = func() (string, string) { return role, tmuxSession }
	t.Cleanup(func() { agentSessionFn = orig })
}

type agentSessionCase struct {
	role, tmuxSession string
	wantName          string
	wantInside        bool
}

func checkInsideAgentSession(t *testing.T, cases []agentSessionCase) {
	t.Helper()
	for _, c := range cases {
		stubAgentSession(t, c.role, c.tmuxSession)
		name, inside := InsideAgentSession()
		if name != c.wantName || inside != c.wantInside {
			t.Errorf("AF_ROLE=%q tmux=%q: InsideAgentSession() = (%q, %v), want (%q, %v)",
				c.role, c.tmuxSession, name, inside, c.wantName, c.wantInside)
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
