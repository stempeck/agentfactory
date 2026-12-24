//go:build !integration

package tmux

import "testing"

var _ interface {
	AttachedClients(string) (int, error)
} = (*Tmux)(nil)

// K3: AttachedClients is a read-only probe, so under the guarded default build
// it answers the benign zero without exec. A production name is used on
// purpose: routing the probe through guardOp would panic on it, whereas an
// af-test- name would slip through guardOp and hide the mistake.
func TestAttachedClients_GuardedZero(t *testing.T) {
	ResetRealOpCounter()
	for _, session := range []string{"af-supervisor", "af-test-attached-clients"} {
		n, err := NewTmux().AttachedClients(session)
		if err != nil {
			t.Errorf("AttachedClients(%q) under guard returned error %v, want nil", session, err)
		}
		if n != 0 {
			t.Errorf("AttachedClients(%q) under guard = %d, want 0", session, n)
		}
	}
	if got := ProductionRealOpCount(); got != 0 {
		t.Errorf("ProductionRealOpCount() = %d after guarded probes, want 0 (no real exec)", got)
	}
}
