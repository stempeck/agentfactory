package cmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// TestEnsureGatewayBackend_BoundAbandonsHungRelaunch pins K7 (issue 934): a gateway relaunch
// script that never returns is abandoned at gatewayRelaunchBound, both when af up calls
// ensureGatewayBackend directly and through the watchdog's single-flight trigger, whose in-flight
// flag must clear so the next tick can try again.
func TestEnsureGatewayBackend_BoundAbandonsHungRelaunch(t *testing.T) {
	root := gatewayBackendFixture(t)
	writeApiKeySecret(t, root)
	writeGatewayRelaunchScript(t, root, "")
	installFakeGatewayTmux(t, false)

	oldBound, oldDo, oldFn := gatewayRelaunchBound, gatewayRelaunchDo, ensureGatewayBackendFn
	t.Cleanup(func() { gatewayRelaunchBound, gatewayRelaunchDo, ensureGatewayBackendFn = oldBound, oldDo, oldFn })
	gatewayRelaunchBound = 50 * time.Millisecond
	ensureGatewayBackendFn = ensureGatewayBackend

	var entered, sawDeadline atomic.Int32
	gatewayRelaunchDo = func(ctx context.Context, _ string) (string, error) {
		entered.Add(1)
		if ctx == nil {
			return "", nil
		}
		select {
		case <-ctx.Done():
			sawDeadline.Add(1)
			return "", ctx.Err()
		case <-time.After(5 * time.Second):
			return "", nil
		}
	}

	returnsWithin := func(t *testing.T, ctx context.Context, within time.Duration) {
		t.Helper()
		done := make(chan struct{})
		start := time.Now()
		go func() {
			defer close(done)
			ensureGatewayBackend(ctx, &cobra.Command{}, root)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("ensureGatewayBackend never returned")
		}
		if elapsed := time.Since(start); elapsed >= within {
			t.Errorf("ensureGatewayBackend returned after %v with a hung relaunch, want under %v (bound %v)", elapsed, within, gatewayRelaunchBound)
		}
	}

	t.Run("direct", func(t *testing.T) {
		before := entered.Load()
		returnsWithin(t, context.Background(), time.Second)
		if entered.Load() != before+1 || sawDeadline.Load() != 1 {
			t.Errorf("relaunch entered %d time(s), deadline seen %d time(s); want 1 and 1", entered.Load()-before, sawDeadline.Load())
		}
	})

	t.Run("nil_context", func(t *testing.T) {
		before := sawDeadline.Load()
		var nilCtx context.Context
		returnsWithin(t, nilCtx, time.Second)
		if sawDeadline.Load() != before+1 {
			t.Error("with a nil caller context the relaunch ran with no bound")
		}
	})

	t.Run("watchdog_trigger_clears_in_flight", func(t *testing.T) {
		waitFlag := func(want bool) {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second)
			for gatewayBackendGuardInFlight.Load() != want {
				if time.Now().After(deadline) {
					t.Fatalf("gatewayBackendGuardInFlight never became %v", want)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		waitFlag(false)
		before := entered.Load()
		start := time.Now()
		triggerGatewayBackendGuard(&cobra.Command{}, root)
		waitFlag(false)
		if entered.Load() != before+1 {
			t.Fatalf("the trigger entered this test's relaunch stub %d times, want 1", entered.Load()-before)
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Errorf("the watchdog trigger stayed in flight %v on a hung relaunch, want under 1s", elapsed)
		}
	})
}

// TestTelemetryBackendKeepsItsTenSecondBound protects the telemetry relaunch bound: only the gateway
// relaunch, which can install and probe LiteLLM, needs the longer gatewayRelaunchBound.
func TestTelemetryBackendKeepsItsTenSecondBound(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(findModuleRoot(t), "internal", "cmd", "telemetry_backend.go"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "context.WithTimeout(ctx, 10*time.Second)"); n != 1 {
		t.Errorf("telemetry_backend.go bounds its relaunch with context.WithTimeout(ctx, 10*time.Second) %d times, want 1", n)
	}
}
