//go:build !integration

package cmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"syscall"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/testsupport/tmuxisolation"
)

// TestMain redirects this package's default-suite test binary to a private
// throwaway tmux server (#317 Phase 2b out-of-process backstop). The
// //go:build !integration tag keeps it out of the integration build, which must
// reach the operator's real socket. See internal/testsupport/tmuxisolation.
func TestMain(m *testing.M) {
	// The real codex binary is present in dev/CI containers, so any install-agents
	// test that reaches preflightCodexSubscription's CLI-present branch without an
	// explicit seam override would exec `codex login --device-auth` and hang to the
	// test timeout. Default the device-auth seam to a no-op; tests that exercise
	// device-auth behavior override it themselves (D9).
	runCodexDeviceAuth = func(context.Context, io.Writer, io.Writer) error { return nil }
	// The same holds for the window plumbing: a launch would otherwise exec the host's own
	// `claude --version` and probe its harness, `af up` would read the host's ~/.claude/settings.json,
	// and a sling would reach a real tmux to start af-watchdog. Tests that need any of them set the
	// seam and restore it.
	claudeCodeVersionFn = func() string { return "" }
	probeHarnessWindowFn = func(context.Context, map[string]string) (harnessWindowProbe, error) {
		return harnessWindowProbe{}, errHarnessAbsent
	}
	userScopeEnvFn = func() map[string]json.RawMessage { return nil }
	ensureSlingWatchdog = func(*cobra.Command, string) {}
	// `af remoteonly on` and human status compare the af the hook PATH resolves with this binary;
	// under test this binary is cmd.test, so without the default every `on` would refuse.
	remoteonlyHookAfCheck = func() (remoteonlyHookAf, error) { return remoteonlyHookAf{found: true, same: true}, nil }
	// A settle reached by any test would otherwise read the operator's real ~/.claude. The
	// variable is read at call time because tmuxisolation.Setup wipes CLAUDE_* and tests set it
	// later with t.Setenv.
	emptyConfigDir, err := os.MkdirTemp("", "af-cmd-claude-config-")
	if err != nil {
		panic(err)
	}
	portableToolsDir, err = os.MkdirTemp("", "af-cmd-portable-tools-")
	if err != nil {
		panic(err)
	}
	costConfigDirFn = func() string {
		if dir := os.Getenv(claudeConfigDirEnv); dir != "" {
			return dir
		}
		return emptyConfigDir
	}
	afRequirePython3 = os.Getenv("AF_REQUIRE_PYTHON3") == "1"
	// The suite runs inside a live factory: an unstubbed lineage read classifies every test as
	// agent, and a real sweep, signal, redeploy script or teardown log acts on the operator's own
	// factory. The panics name the seam a test must replace.
	readAgentLineage = func() agentLineage { return agentLineage{} }
	listClaudeLaunches = func() ([]claudeLaunch, error) { return nil, nil }
	signalProcess = func(int, syscall.Signal) error { panic("this test reached a real signal; replace the seam") }
	runAgentGenScript = func(*cobra.Command, string, string, bool) error {
		panic("this test reached the real redeploy script; replace the seam")
	}
	runQuickstartScript = func(*cobra.Command, string, string, []string) error {
		panic("this test reached the real redeploy script; replace the seam")
	}
	appendTeardownRecord = func(teardownRecord) {}
	os.Exit(tmuxisolation.Setup(m, emptyConfigDir, portableToolsDir))
}
