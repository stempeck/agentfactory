package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

// An agent that runs `af down --all` (or bare `af down`) from a folder outside any factory must
// get the standard refusal and exit 3, not the root resolver's error: the factory-wide shapes
// need no agents.json, so the gate answers before the root is resolved.
func TestDown_AgentOutsideFactory_RefusedExit3(t *testing.T) {
	cases := []struct {
		name    string
		all     bool
		lineage bool // true: scrubbed environment, the agent is known only by ancestry
	}{
		{"all_afrole", true, false},
		{"all_lineage", true, true},
		{"bare_afrole", false, false},
		{"bare_lineage", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lineageRoot := lineageTestFactory(t, "solver")
			fake, _ := setupHermeticSessions(t)
			sweep := installSweepRecorder(t)
			useTeardownRecord(t)
			outside := t.TempDir()
			t.Chdir(outside)
			t.Setenv("TMUX", "")
			if tc.lineage {
				t.Setenv("AF_ROLE", "")
				stubAgentLineage(t, agentLineage{Role: "solver", Root: lineageRoot, PID: 4321})
			} else {
				t.Setenv("AF_ROLE", "solver")
				stubAgentLineage(t, agentLineage{})
			}
			downAll = tc.all
			t.Cleanup(func() { downAll = false })

			cmd := &cobra.Command{}
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)

			err := runDown(cmd, nil)
			if err == nil || err.Error() != teardownRefusal("af down") {
				t.Errorf("runDown error = %v, want exactly the standard refusal for surface %q", err, "af down")
			}
			var refused *teardownRefusedError
			if !errors.As(err, &refused) {
				t.Errorf("runDown error %T is not a *teardownRefusedError", err)
			}
			if code := exitCode(err); code != 3 {
				t.Errorf("exitCode = %d, want 3", code)
			}
			if opRecorded(fake.ops, "KillSession") || opRecorded(fake.ops, "SendKeysRaw") {
				t.Errorf("a refused teardown must touch no session; ops=%v", fake.ops)
			}
			if sweep.Lists != 0 || len(sweep.Signals) != 0 {
				t.Errorf("a refused teardown must run no orphan sweep; lists=%d signals=%v", sweep.Lists, sweep.Signals)
			}
			// A refusal outside any factory has no invoker root to log in, and the lineage root is
			// deliberately not a substitute.
			for _, dir := range []string{outside, lineageRoot} {
				if _, err := os.Stat(filepath.Join(dir, ".runtime", "teardown.log")); !os.IsNotExist(err) {
					t.Errorf("no teardown.log may be written under %s (stat err=%v)", dir, err)
				}
			}
		})
	}
}
