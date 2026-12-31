package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestExitCode_RefusalIs3(t *testing.T) {
	fake := installFakeTmuxPresent(t)
	t.Chdir(t.TempDir())
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")

	refusal := requireOperatorTeardown("af down")
	guardRefusal := authKillGuard{fake}.KillSession("af-x")
	operatorOnly := requireOperator("plugin install")
	for name, err := range map[string]error{"refusal": refusal, "guard": guardRefusal, "requireOperator": operatorOnly} {
		if err == nil {
			t.Fatalf("precondition: %s returned nil in agent context", name)
		}
	}

	rows := []struct {
		name string
		err  error
		want int
	}{
		{"requireOperatorTeardown", refusal, teardownRefusedExitCode},
		{"authKillGuard_KillSession", guardRefusal, teardownRefusedExitCode},
		{"wrapped_refusal", fmt.Errorf("killing tmux session: %w", refusal), teardownRefusedExitCode},
		{"plain_error", errors.New("x"), 1},
		{"errNoMail", errNoMail{}, 1},
		{"requireOperator", operatorOnly, 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := exitCode(row.err); got != row.want {
				t.Errorf("exitCode(%q) = %d, want %d", refusalFirstLine(row.err.Error()), got, row.want)
			}
		})
	}
	if teardownRefusedExitCode != 3 {
		t.Errorf("teardownRefusedExitCode = %d, want 3", teardownRefusedExitCode)
	}
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("a refused guard kill must not reach tmux; ops=%v", fake.ops)
	}
}

// exitCodeExecute runs the real root command and restores every piece of rootCmd and flag
// state it touched, because later tests in the package drive the same globals.
func exitCodeExecute(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	rootCmd.SetArgs(args)
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errb)
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		downAll, downReset = false, false
	})
	return Execute(), errb.String()
}

func TestExecute_RefusedDownAllExits3(t *testing.T) {
	_, fake := setupDownGateFactory(t)
	sweep := installSweepRecorder(t)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")

	code, stderr := exitCodeExecute(t, "down", "--all")
	if code != 3 {
		t.Errorf("Execute() = %d, want 3", code)
	}
	if n := strings.Count(stderr, "Error: teardown refused: agent context (af down)"); n != 1 {
		t.Errorf("stderr carries the refusal %d times, want exactly once; stderr=%q", n, stderr)
	}
	if opRecorded(fake.ops, "KillSession") || sweep.Lists != 0 {
		t.Errorf("a refused down --all must stop nothing; ops=%v sweep lists=%d", fake.ops, sweep.Lists)
	}
}

func TestExecute_OtherFailureExits1(t *testing.T) {
	setupHermeticSessions(t)
	installSweepRecorder(t)
	t.Chdir(t.TempDir())
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")

	code, stderr := exitCodeExecute(t, "down")
	if code != 1 {
		t.Errorf("Execute() = %d, want 1 for a non-refusal failure; stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "Error: ") {
		t.Errorf("a failure must still be printed; stderr=%q", stderr)
	}
}

func exitCodeRecoverPanic(f func()) (recovered any) {
	defer func() { recovered = recover() }()
	f()
	return nil
}

func TestRealRedeployScriptSeamDefaultsPanic(t *testing.T) {
	const want = "this test reached the real redeploy script; replace the seam"
	cmd := &cobra.Command{}
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)

	got := exitCodeRecoverPanic(func() { _ = installAgentsPipeline(cmd, t.TempDir(), t.TempDir(), nil) })
	if got != want {
		t.Errorf("installAgentsPipeline recovered %v, want the panic %q", got, want)
	}
	got = exitCodeRecoverPanic(func() { _ = runQuickstartScript(cmd, t.TempDir(), t.TempDir(), nil) })
	if got != want {
		t.Errorf("runQuickstartScript recovered %v, want the panic %q", got, want)
	}
}
