//go:build !integration

package cmd

import (
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/session"
)

// Split from session_ownership_test.go because newLiveAgentFixture exists only in the default build.

// --- G5: af up keeps its exit when the watchdog cannot start ---

func TestUp_WatchdogFailureIsWarningOnly(t *testing.T) {
	fx := newLiveAgentFixture(t)
	fx.fake.present[fx.sess] = true
	fx.fake.claudeRunning[fx.sess] = true
	other := writeForeignFactory(t)
	ws := session.WatchdogSessionName()
	fx.fake.present[ws] = true
	fx.fake.running[ws] = true
	fx.fake.paneCommand[ws] = "af"
	recordRoot(fx.fake, ws, other)

	cmd, out := launchCmd(t)
	var err error
	_ = captureStderr(t, func() { err = runUp(cmd, []string{"manager"}) })

	if err != nil {
		t.Errorf("a watchdog that cannot start must not change af up's exit (W1); got %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "warning: watchdog not started: ") || !strings.Contains(out.String(), "in use by another factory") {
		t.Errorf("af up must warn that the watchdog was not started and why; output=%q", out.String())
	}
	if hasOp(fx.fake.ops, "KillSession "+ws) {
		t.Errorf("af up killed another factory's watchdog; ops=%v", fx.fake.ops)
	}
}
