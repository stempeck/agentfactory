package cmd

import (
	"errors"
	"reflect"
	"testing"
)

// authKillGuard only intercepts KillSession; the K3 probe must reach the inner
// client through the embed, or the chat door's attached-clients check would
// read a value no real client produced.
func TestAuthKillGuard_ForwardsAttachedClients(t *testing.T) {
	fake := newFakeTmux()
	fake.attachedClients["af-supervisor"] = 2
	probeErr := errors.New("probe failed")
	fake.attachedClientsErr["af-manager"] = probeErr
	guard := authKillGuard{fake}

	n, err := guard.AttachedClients("af-supervisor")
	if err != nil || n != 2 {
		t.Errorf("authKillGuard.AttachedClients(af-supervisor) = %d, %v; want 2, nil (the inner client's value)", n, err)
	}
	n, err = guard.AttachedClients("af-manager")
	if !errors.Is(err, probeErr) || n != 0 {
		t.Errorf("authKillGuard.AttachedClients(af-manager) = %d, %v; want 0 and the inner client's error", n, err)
	}

	want := []string{"AttachedClients af-supervisor", "AttachedClients af-manager"}
	if !reflect.DeepEqual(fake.ops, want) {
		t.Errorf("inner client ops = %v, want %v", fake.ops, want)
	}
}
