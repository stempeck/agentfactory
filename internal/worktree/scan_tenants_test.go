package worktree

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeTenantPointer(t *testing.T, dir, wtID string) {
	t.Helper()
	runtimeDir := filepath.Join(dir, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "worktree_id"), []byte(wtID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Lift B: ScanTenants is reconstructAgents' dir-scan loop, exported so a
// decision's branch tenants are read the same way a self-heal reads them.
func TestScanTenants(t *testing.T) {
	const wtID = "wt-scan"

	t.Run("missing_agents_dir_is_nil_nil", func(t *testing.T) {
		got, err := ScanTenants(t.TempDir(), wtID)
		if err != nil || got != nil {
			t.Fatalf("ScanTenants(no agents dir) = %v, %v; want nil, nil", got, err)
		}
	})

	t.Run("current_tenants_in_readdir_order", func(t *testing.T) {
		wtPath := t.TempDir()
		agentsDir := filepath.Join(wtPath, ".agentfactory", "agents")
		for _, name := range []string{"zeta", "alpha", "mid"} {
			writeTenantPointer(t, filepath.Join(agentsDir, name), wtID)
		}
		writeTenantPointer(t, filepath.Join(agentsDir, "stale"), "wt-other")
		if err := os.MkdirAll(filepath.Join(agentsDir, "nopointer"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agentsDir, "plainfile"), []byte(wtID), 0o644); err != nil {
			t.Fatal(err)
		}
		// A symlink to a real tenant dir carries a matching pointer when
		// followed; it is still not an agent directory, so it is skipped.
		outside := filepath.Join(t.TempDir(), "elsewhere")
		writeTenantPointer(t, outside, wtID)
		if err := os.Symlink(outside, filepath.Join(agentsDir, "linked")); err != nil {
			t.Fatal(err)
		}

		got, err := ScanTenants(wtPath, wtID)
		if err != nil {
			t.Fatalf("ScanTenants: %v", err)
		}
		want := []string{"alpha", "mid", "zeta"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ScanTenants = %v, want %v (current tenants only, os.ReadDir order)", got, want)
		}

		if agents := reconstructAgents(t.TempDir(), wtPath, wtID, "mid"); !reflect.DeepEqual(agents, []string{"mid", "alpha", "zeta"}) {
			t.Errorf("reconstructAgents = %v, want the owner first then the scan's other tenants", agents)
		}
	})

	t.Run("agents_path_is_a_file", func(t *testing.T) {
		wtPath := t.TempDir()
		if err := os.MkdirAll(filepath.Join(wtPath, ".agentfactory"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wtPath, ".agentfactory", "agents"), []byte("not a dir"), 0o644); err != nil {
			t.Fatal(err)
		}

		got, err := ScanTenants(wtPath, wtID)
		if err == nil {
			t.Errorf("ScanTenants(agents path is a file) = %v, nil; want the ReadDir error returned", got)
		}

		var buf bytes.Buffer
		orig := stderrWriter
		stderrWriter = &buf
		t.Cleanup(func() { stderrWriter = orig })

		agents := reconstructAgents(t.TempDir(), wtPath, wtID, "owner")
		if !reflect.DeepEqual(agents, []string{"owner"}) {
			t.Errorf("reconstructAgents = %v, want [owner]", agents)
		}
		if !strings.Contains(buf.String(), "warning: FindByGitRegistry: reading agent dirs in") {
			t.Errorf("reconstructAgents wrote %q to stderrWriter, want its FindByGitRegistry warning", buf.String())
		}
	})
}
