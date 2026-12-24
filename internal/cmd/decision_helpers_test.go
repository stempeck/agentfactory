package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

// installGuardedMemStore installs ONE memstore behind exactly one decisionRecordGuard on both store
// seams and returns the inner store, so a test can seed decision records past the guard on purpose
// and drive SetClock. Call it AFTER setupHermeticSessions, which installs its own unguarded store.
func installGuardedMemStore(t *testing.T) *memstore.Store {
	t.Helper()
	inner := memstore.New()
	guarded := decisionRecordGuard{inner}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(wd, actor string) (issuestore.Store, error) { return guarded, nil }
	newIssueStoreAt = func(root, actor string) (issuestore.Store, error) { return guarded, nil }
	t.Cleanup(func() { newIssueStore = orig; newIssueStoreAt = origAt })
	return inner
}

// execDecision drives `af decision <args…>` through the real cobra root with stdin, and returns
// everything written to the command's writer and to os.Stdout. Flag state persists across
// rootCmd.Execute(), so every flag under `decision` is reset afterwards, whatever its verb.
func execDecision(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	rootCmd.SetOut(&buf)
	rootCmd.SetErr(&buf)
	rootCmd.SetIn(strings.NewReader(stdin))
	rootCmd.SetArgs(append([]string{"decision"}, args...))
	var err error
	stdout := captureStdout(t, func() { err = rootCmd.Execute() })
	resetDecisionFlags(t)
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	rootCmd.SetIn(nil)
	rootCmd.SetArgs(nil)
	return buf.String() + stdout, err
}

func resetDecisionFlags(t *testing.T) {
	t.Helper()
	c, _, err := rootCmd.Find([]string{"decision"})
	if err != nil || c == rootCmd {
		return
	}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		c.Flags().VisitAll(func(f *pflag.Flag) {
			if sv, ok := f.Value.(pflag.SliceValue); ok {
				// A StringArray appends rather than replaces, so Set(DefValue) would grow it.
				if err := sv.Replace(nil); err != nil {
					t.Fatalf("resetting --%s: %v", f.Name, err)
				}
			} else if err := f.Value.Set(f.DefValue); err != nil {
				t.Fatalf("resetting --%s: %v", f.Name, err)
			}
			f.Changed = false
		})
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(c)
}

// setupDecisionFactory builds a factory whose agents.json names the escalation targets (supervisor,
// manager) beside alice and bob, with the messaging.json mail.NewRouter requires and an agent
// directory per member. It returns the factory root.
func setupDecisionFactory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	afDir := filepath.Join(root, ".agentfactory")
	for _, a := range []string{"supervisor", "manager", "alice", "bob"} {
		if err := os.MkdirAll(filepath.Join(afDir, "agents", a), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"factory.json":   `{}`,
		"agents.json":    `{"agents":{"supervisor":{"type":"autonomous","description":"test"},"manager":{"type":"interactive","description":"test"},"alice":{"type":"autonomous","description":"test"},"bob":{"type":"autonomous","description":"test"}}}`,
		"messaging.json": `{"groups":{}}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(afDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
