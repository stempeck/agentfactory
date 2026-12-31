//go:build !integration

package tmux

import (
	"slices"
	"testing"
)

// TestKillSession_ExactTarget (PR-3): a bare kill target is a prefix match in tmux, so a session
// that exits between the probe and the kill would hand the kill to a same-prefixed sibling.
func TestKillSession_ExactTarget(t *testing.T) {
	calls := p724d1FakeTmux(t)
	tx := &Tmux{guard: false}
	const name = "af-test-ab12cd34-x"

	if err := tx.KillSession(name); err != nil {
		t.Fatalf("KillSession: %v", err)
	}

	got := calls()
	want := []string{"kill-session", "-t", "=" + name}
	if len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("tmux argv = %q, want exactly one call %q", got, want)
	}
}

// TestGetEnvironment_TargetPassedThrough: the exact read is the ownership rule's choice, made by
// its caller; the read-path callers of GetEnvironment keep the target they pass.
func TestGetEnvironment_TargetPassedThrough(t *testing.T) {
	for _, target := range []string{"=af-test-ab12cd34-x", "af-test-ab12cd34-x"} {
		calls := p724d1FakeTmux(t)
		tx := &Tmux{guard: false}

		if _, err := tx.GetEnvironment(target, "AF_ROOT"); err != nil {
			t.Fatalf("GetEnvironment(%q): %v", target, err)
		}

		got := calls()
		want := []string{"show-environment", "-t", target, "AF_ROOT"}
		if len(got) != 1 || !slices.Equal(got[0], want) {
			t.Errorf("tmux argv = %q, want exactly one call %q", got, want)
		}
	}
}
