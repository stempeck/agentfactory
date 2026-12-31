package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

func stubAgentLineage(t *testing.T, l agentLineage) {
	t.Helper()
	orig := readAgentLineage
	readAgentLineage = func() agentLineage { return l }
	t.Cleanup(func() { readAgentLineage = orig })
}

// lineageTestFactory writes a factory root whose roster holds the given agents, so
// resolveAgentName and resolveAgentDir accept them.
func lineageTestFactory(t *testing.T, agents ...string) string {
	t.Helper()
	root := t.TempDir()
	writeAFFile(t, root, "factory.json", `{"type":"factory","version":1,"name":"test"}`)
	var entries []string
	for _, a := range agents {
		entries = append(entries, `"`+a+`":{"type":"autonomous","description":"d"}`)
	}
	writeAFFile(t, root, "agents.json", `{"agents":{`+strings.Join(entries, ",")+`}}`)
	return root
}

func TestCallerAgentRole(t *testing.T) {
	cases := []struct {
		name    string
		afRole  string
		lineage agentLineage
		want    string
	}{
		{"own_AF_ROLE_wins", "solver", agentLineage{Role: "manager", Root: "/f", PID: 7}, "solver"},
		{"lineage_fallback", "", agentLineage{Role: "manager", Root: "/f", PID: 7}, "manager"},
		{"none", "", agentLineage{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AF_ROLE", tc.afRole)
			stubAgentLineage(t, tc.lineage)
			if got := callerAgentRole(); got != tc.want {
				t.Errorf("callerAgentRole() = %q, want %q (AF_ROLE=%q lineage=%+v)", got, tc.want, tc.afRole, tc.lineage)
			}
		})
	}
}

// The text check matters: an unowned-session refusal is also an error with no kill, so only
// the interlock's own wording proves the lineage role reached it.
func TestCallerAgentRole_FeedsStopInterlock(t *testing.T) {
	root := t.TempDir()
	fake, _ := setupHermeticSessions(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{Role: "witness", Root: root, PID: 4321})

	sess := session.SessionName("manager")
	fake.present[sess] = true
	fake.env[sess] = map[string]string{"AF_ROOT": root}

	err := session.NewManager(root, "manager", config.AgentEntry{Type: "interactive", Description: "m"}).Stop()
	if err == nil || !strings.Contains(err.Error(), "refusing to stop interactive agent") {
		t.Errorf("Stop() error = %v, want one containing %q", err, "refusing to stop interactive agent")
	}
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("a lineage-role caller must not kill the interactive manager; ops=%v", fake.ops)
	}
}

func TestCallerAgentRole_LineageRoleRefusesUnownedStop(t *testing.T) {
	root := t.TempDir()
	fake, _ := setupHermeticSessions(t)
	fake.ownerRoot = ""
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{Role: "witness", Root: root, PID: 4321})

	fake.present[session.SessionName("solver")] = true

	err := session.NewManager(root, "solver", config.AgentEntry{Type: "autonomous", Description: "s"}).Stop()
	if !errors.Is(err, session.ErrUnownedSession) {
		t.Errorf("Stop() error = %v, want session.ErrUnownedSession", err)
	}
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("an unrecorded session must not be killed for a lineage-role caller; ops=%v", fake.ops)
	}
}

func TestTeardownRefusedArtifact_LineageFallback(t *testing.T) {
	root := lineageTestFactory(t, "manager")
	installFakeTmuxPresent(t)
	t.Chdir("/")
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{Role: "manager", Root: root, PID: 4321})

	if err := requireOperatorTeardown("af down"); err == nil {
		t.Errorf("requireOperatorTeardown returned nil, want the refusal for a lineage-only agent")
	}
	artifact := filepath.Join(config.AgentDir(root, "manager"), ".runtime", "teardown_refused")
	data, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatalf("reading %s: %v", artifact, err)
	}
	if !strings.Contains(string(data), "lineage=manager") {
		t.Errorf("artifact lacks %q; content:\n%s", "lineage=manager", data)
	}
}

func TestTeardownRefusedArtifact_OwnRoleWinsOverLineage(t *testing.T) {
	rootA := lineageTestFactory(t, "solver")
	rootB := lineageTestFactory(t, "manager")
	installFakeTmuxPresent(t)
	t.Chdir(rootA)
	t.Setenv("AF_ROLE", "solver")
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{Role: "manager", Root: rootB, PID: 4321})

	if err := requireOperatorTeardown("af down"); err == nil {
		t.Fatalf("requireOperatorTeardown returned nil, want the refusal")
	}
	inA := filepath.Join(config.AgentDir(rootA, "solver"), ".runtime", "teardown_refused")
	data, err := os.ReadFile(inA)
	if err != nil {
		t.Fatalf("own AF_ROLE must locate the artifact in factory A: %v", err)
	}
	if !strings.Contains(string(data), "lineage=manager") {
		t.Errorf("A's artifact lacks %q; content:\n%s", "lineage=manager", data)
	}
	inB := filepath.Join(config.AgentDir(rootB, "manager"), ".runtime", "teardown_refused")
	if _, err := os.Stat(inB); !os.IsNotExist(err) {
		t.Errorf("the lineage must not win over the caller's own role: %s exists (stat err=%v)", inB, err)
	}
}

func TestObservedTeardownSignals_Lineage(t *testing.T) {
	installFakeTmuxPresent(t)
	t.Setenv("TMUX", "")

	t.Run("lineage_only", func(t *testing.T) {
		t.Setenv("AF_ROLE", "")
		stubAgentLineage(t, agentLineage{Role: "manager", Root: "/f", PID: 7})
		if got := observedTeardownSignals(); got != "lineage=manager" {
			t.Errorf("observedTeardownSignals() = %q, want %q", got, "lineage=manager")
		}
	})
	t.Run("own_role_and_lineage", func(t *testing.T) {
		t.Setenv("AF_ROLE", "solver")
		stubAgentLineage(t, agentLineage{Role: "manager", Root: "/f", PID: 7})
		got := observedTeardownSignals()
		if !strings.Contains(got, "AF_ROLE=solver") || !strings.Contains(got, "lineage=manager") {
			t.Errorf("observedTeardownSignals() = %q, want both AF_ROLE=solver and lineage=manager", got)
		}
	})
	t.Run("no_lineage", func(t *testing.T) {
		t.Setenv("AF_ROLE", "")
		stubAgentLineage(t, agentLineage{})
		if got := observedTeardownSignals(); got != "" {
			t.Errorf("observedTeardownSignals() = %q, want empty", got)
		}
	})
}

func TestTeardownGrantedArtifact_CarriesLineage(t *testing.T) {
	root := lineageTestFactory(t, "solver", "sibling")
	installFakeTmuxPresent(t)
	t.Chdir(root)
	t.Setenv("AF_ROLE", "solver")
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{Role: "manager", Root: root, PID: 4321})

	writeTeardownGrantedArtifact("dispatcher", "sibling")

	artifact := filepath.Join(config.AgentDir(root, "solver"), ".runtime", "teardown_granted")
	data, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatalf("reading %s: %v", artifact, err)
	}
	if !strings.Contains(string(data), "lineage=manager") {
		t.Errorf("teardown_granted lacks %q; content:\n%s", "lineage=manager", data)
	}
}
