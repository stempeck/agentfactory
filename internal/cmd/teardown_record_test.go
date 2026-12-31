package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/session"
)

// useTeardownRecord restores the real writer that TestMain stubs out, for tests that read the log.
func useTeardownRecord(t *testing.T) {
	t.Helper()
	orig := appendTeardownRecord
	appendTeardownRecord = writeTeardownRecord
	t.Cleanup(func() { appendTeardownRecord = orig })
}

func teardownLogLines(t *testing.T, root string) []string {
	t.Helper()
	path := filepath.Join(root, ".runtime", "teardown.log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func teardownOneLine(t *testing.T, root string) string {
	t.Helper()
	lines := teardownLogLines(t, root)
	if len(lines) != 1 {
		t.Fatalf("teardown.log has %d lines, want exactly 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return lines[0]
}

// teardownLogField returns the value of a key=value field whose value holds no space.
func teardownLogField(line, key string) string {
	i := strings.Index(line, " "+key+"=")
	if i < 0 {
		return ""
	}
	v := line[i+len(key)+2:]
	if j := strings.IndexByte(v, ' '); j >= 0 {
		v = v[:j]
	}
	return v
}

func teardownAssertField(t *testing.T, line, key, want string) {
	t.Helper()
	if got := teardownLogField(line, key); got != want {
		t.Errorf("%s=%q, want %q; line:\n%s", key, got, want, line)
	}
}

func teardownRecordCmd() (*cobra.Command, *bytes.Buffer) {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	return cmd, &out
}

func TestTeardownRecord_LineFields(t *testing.T) {
	installFakeTmuxPresent(t)
	t.Setenv("TMUX", "")
	stubAgentLineage(t, agentLineage{})
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	quoted := `"(?:[^"\\]|\\.)*"`

	t.Run("operator", func(t *testing.T) {
		t.Setenv("AF_ROLE", "")
		got := teardownRecord{
			Root:     "/r",
			Stopped:  []string{"a", "b"},
			Skipped:  []string{"s(owner=/o)"},
			Signaled: []int{1, 2},
		}.line(now)
		want := regexp.MustCompile(`^2026-03-04T05:06:07Z argv=` + quoted + ` class=operator signals= pid=` +
			fmt.Sprint(os.Getpid()) + ` chain=` + quoted + ` root="/r" stopped=a,b skipped=s\(owner=/o\) pids=1,2 refused=false$`)
		if !want.MatchString(got) {
			t.Errorf("line() = %q, want match %s", got, want)
		}
		if runtime.GOOS == "linux" && !strings.Contains(got, fmt.Sprintf("%d:", os.Getppid())) {
			t.Errorf("chain does not name the parent process %d; line=%q", os.Getppid(), got)
		}
	})
	t.Run("agent_refused_empty_lists", func(t *testing.T) {
		t.Setenv("AF_ROLE", "manager")
		got := teardownRecord{Root: "/r", Refused: true}.line(now)
		want := regexp.MustCompile(`^2026-03-04T05:06:07Z argv=` + quoted + ` class=agent signals=AF_ROLE=manager pid=` +
			fmt.Sprint(os.Getpid()) + ` chain=` + quoted + ` root="/r" stopped=- skipped=- pids=- refused=true$`)
		if !want.MatchString(got) {
			t.Errorf("line() = %q, want match %s", got, want)
		}
	})
}

func TestTeardownRecord_EmptyRootWritesNothing(t *testing.T) {
	useTeardownRecord(t)
	cwd := t.TempDir()
	t.Chdir(cwd)

	appendTeardownRecord(teardownRecord{Refused: true})
	for _, p := range []string{filepath.Join(cwd, ".runtime"), filepath.Join(cwd, "teardown.log")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("an empty root must write nothing, but %s exists (stat err=%v)", p, err)
		}
	}

	other := t.TempDir()
	appendTeardownRecord(teardownRecord{Root: other, Refused: true})
	teardownAssertField(t, teardownOneLine(t, other), "refused", "true")
}

func TestTeardownRecord_RefusedDownOneLine(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	useTeardownRecord(t)
	sweep := installSweepRecorder(t)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")
	downAll = true
	t.Cleanup(func() { downAll = false })

	cmd, _ := teardownRecordCmd()
	assertTeardownRefused(t, runDown(cmd, nil), "af down")
	if opRecorded(fake.ops, "KillSession") || sweep.Lists != 0 {
		t.Errorf("refused down must stop nothing; ops=%v sweep lists=%d", fake.ops, sweep.Lists)
	}

	line := teardownOneLine(t, root)
	teardownAssertField(t, line, "refused", "true")
	teardownAssertField(t, line, "class", "agent")
	teardownAssertField(t, line, "stopped", "-")
	if !strings.Contains(teardownLogField(line, "signals"), "AF_ROLE=manager") {
		t.Errorf("signals lacks AF_ROLE=manager; line:\n%s", line)
	}
	if !strings.Contains(line, fmt.Sprintf(" root=%q ", root)) {
		t.Errorf("line lacks root=%q; line:\n%s", root, line)
	}
}

func TestTeardownRecord_OperatorDownAllOneLine(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	other := t.TempDir()
	fake.ownerRoot = root
	roster := []string{"manager", "solver", "sibling"}
	for _, name := range roster {
		fake.present[session.SessionName(name)] = true
	}
	fake.present[session.WatchdogSessionName()] = true
	fake.present[session.DispatchSessionName()] = true
	fake.env[session.DispatchSessionName()] = map[string]string{"AF_ROOT": other}
	const ownPID = 4242
	installSweepRecorder(t, claudeLaunch{
		PID:     ownPID,
		Cmdline: []byte(strings.ReplaceAll(session.LaunchCommand, " ", "\x00") + "\x00"),
		Environ: []byte("PATH=/bin\x00AF_ROLE=solver\x00AF_ROOT=" + root + "\x00"),
	})
	useTeardownRecord(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	downAll = true
	t.Cleanup(func() { downAll = false })

	cmd, out := teardownRecordCmd()
	if err := runDown(cmd, nil); err != nil {
		t.Fatalf("operator down --all: %v\n%s", err, out.String())
	}

	line := teardownOneLine(t, root)
	teardownAssertField(t, line, "class", "operator")
	teardownAssertField(t, line, "refused", "false")
	teardownAssertField(t, line, "pids", fmt.Sprint(ownPID))
	teardownAssertField(t, line, "skipped", session.DispatchSessionName()+"(owner="+other+")")
	if !strings.Contains(line, fmt.Sprintf(" root=%q ", root)) {
		t.Errorf("line lacks root=%q; line:\n%s", root, line)
	}
	var want []string
	for _, name := range roster {
		want = append(want, session.SessionName(name))
	}
	want = append(want, session.WatchdogSessionName())
	got := strings.Split(teardownLogField(line, "stopped"), ",")
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("stopped = %v, want %v (roster + watchdog); line:\n%s", got, want, line)
	}
}

func TestTeardownRecord_UnwritableLogChangesNothing(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	fake.ownerRoot = root
	fake.present[session.SessionName("solver")] = true
	useTeardownRecord(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	logPath := filepath.Join(root, ".runtime", "teardown.log")

	run := func() (string, []string, string) {
		fake.ops = nil
		cmd, out := teardownRecordCmd()
		err := runDown(cmd, []string{"solver"})
		return fmt.Sprint(err), append([]string(nil), fake.ops...), out.String()
	}

	if err := os.MkdirAll(logPath, 0o755); err != nil {
		t.Fatal(err)
	}
	errU, opsU, outU := run()
	if err := os.RemoveAll(logPath); err != nil {
		t.Fatal(err)
	}
	errC, opsC, outC := run()

	if errU != errC {
		t.Errorf("unwritable log changed the error: %q, control %q", errU, errC)
	}
	if strings.Join(opsU, "\n") != strings.Join(opsC, "\n") {
		t.Errorf("unwritable log changed the tmux ops:\n%v\ncontrol:\n%v", opsU, opsC)
	}
	if outU != outC {
		t.Errorf("unwritable log changed the output: %q, control %q", outU, outC)
	}
	teardownAssertField(t, teardownOneLine(t, root), "stopped", session.SessionName("solver"))
}

func TestTeardownRecord_DispatchStopOneLine(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	fake.ownerRoot = root
	fake.present[dispatchSessionName] = true
	useTeardownRecord(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")

	cmd, out := teardownRecordCmd()
	if err := runDispatchStop(cmd, nil); err != nil {
		t.Fatalf("operator dispatch stop: %v\n%s", err, out.String())
	}

	line := teardownOneLine(t, root)
	teardownAssertField(t, line, "stopped", dispatchSessionName)
	teardownAssertField(t, line, "skipped", "-")
	teardownAssertField(t, line, "class", "operator")
	teardownAssertField(t, line, "refused", "false")
	if !strings.Contains(line, fmt.Sprintf(" root=%q ", root)) {
		t.Errorf("line lacks root=%q; line:\n%s", root, line)
	}
}

func TestTeardownRecord_SlingResetOneLine(t *testing.T) {
	root, _ := createTestFormulaFactory(t, "test-specialist-formula", "specialist-agent")
	fake, _ := setupHermeticSessions(t)
	fake.ownerRoot = root
	writeSpecialistAgentsJSON(t, root, "specialist-agent", "test-specialist-formula")
	installNoopLaunchSession(t)
	useTeardownRecord(t)
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory", "agents", "specialist-agent", ".runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake.present[session.SessionName("specialist-agent")] = true
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")

	origReset := slingReset
	slingReset = true
	t.Cleanup(func() { slingReset = origReset })

	cmd, _ := teardownRecordCmd()
	cmd.SetContext(t.Context())
	callerWd := filepath.Join(root, ".agentfactory", "agents", "caller-agent")
	if err := os.MkdirAll(callerWd, 0o755); err != nil {
		t.Fatal(err)
	}
	// A malformed factory.json ends the dispatch at the config load right after the reset stop,
	// before the worktree step, which here would turn this root's .runtime into a symlink to itself.
	if err := os.WriteFile(filepath.Join(root, ".agentfactory", "factory.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := dispatchToSpecialist(cmd, root, callerWd, "specialist-agent", "test task")
	if err == nil || !strings.Contains(err.Error(), "loading factory config") {
		t.Fatalf("precondition: dispatch must stop at the factory config load; got %v", err)
	}
	if !opRecorded(fake.ops, "KillSession "+session.SessionName("specialist-agent")) {
		t.Fatalf("precondition: the reset must stop the running target; ops=%v", fake.ops)
	}

	line := teardownOneLine(t, root)
	teardownAssertField(t, line, "stopped", session.SessionName("specialist-agent"))
	teardownAssertField(t, line, "refused", "false")
	if !strings.Contains(line, fmt.Sprintf(" root=%q ", root)) {
		t.Errorf("line lacks root=%q; line:\n%s", root, line)
	}
}
