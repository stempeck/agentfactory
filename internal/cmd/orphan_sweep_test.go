package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stempeck/agentfactory/internal/session"
)

func installSweepSeams(t *testing.T, cands ...claudeLaunch) *sweepLog {
	t.Helper()
	return installSweepRecorder(t, cands...)
}

// procArgv builds /proc-shaped bytes: every field NUL-terminated, as the kernel writes cmdline and
// environ.
func procArgv(fields ...string) []byte {
	return []byte(strings.Join(fields, "\x00") + "\x00")
}

func launchCmdline(extra ...string) []byte {
	return procArgv(append(strings.Fields(session.LaunchCommand), extra...)...)
}

func sweepFactory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeAFFile(t, root, "factory.json", `{"type":"factory","version":1,"name":"sweep"}`)
	return root
}

func TestSweepSelection_Table(t *testing.T) {
	root := sweepFactory(t)
	other := writeForeignFactory(t)
	own := procArgv("HOME=/home/x", "AF_ROOT="+root, "PATH=/usr/bin")
	control := claudeLaunch{PID: 100, Cmdline: launchCmdline(), Environ: own}

	link := filepath.Join(t.TempDir(), "factory-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	hardlinked := t.TempDir()
	if err := os.MkdirAll(filepath.Join(hardlinked, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(root, ".agentfactory", "factory.json"), filepath.Join(hardlinked, ".agentfactory", "factory.json")); err != nil {
		t.Fatal(err)
	}
	wt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wt, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".agentfactory", ".factory-root"), []byte(root+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_ROOT", "")
	wtCallerRoot, err := resolveInvokerRoot(wt)
	if err != nil {
		t.Fatalf("resolving the worktree caller's root: %v", err)
	}
	flags := strings.Fields(session.LaunchCommand)[1:]
	// From inside the factory a relative AF_ROOT resolves to it, which is how a foreign launch
	// with AF_ROOT=. was taken for this factory's.
	t.Chdir(root)

	for _, tc := range []struct {
		name  string
		root  string
		cands []claudeLaunch
		want  []int
	}{
		{"own_root", root, []claudeLaunch{{PID: 101, Cmdline: launchCmdline(), Environ: own}}, []int{101}},
		{"other_root", root, []claudeLaunch{control, {PID: 102, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + other)}}, []int{100}},
		{"no_af_root", root, []claudeLaunch{control, {PID: 103, Cmdline: launchCmdline(), Environ: procArgv("HOME=/h", "AF_ROOTX="+root, "XAF_ROOT="+root)}}, []int{100}},
		{"unreadable_environ", root, []claudeLaunch{control, {PID: 104, Cmdline: launchCmdline(), Environ: nil}}, []int{100}},
		{"symlinked_root", root, []claudeLaunch{{PID: 105, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + link)}}, []int{105}},
		{"hardlinked_factory_json", root, []claudeLaunch{{PID: 106, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + hardlinked)}}, []int{106}},
		{"worktree_caller_root", wtCallerRoot, []claudeLaunch{{PID: 107, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + root)}}, []int{107}},
		{"respawn_shell_and_claude", root, []claudeLaunch{
			{PID: 108, Cmdline: procArgv("sh", "-c", "export AF_ROOT="+root+" && "+session.LaunchCommand+" 'af prime'"), Environ: own},
			{PID: 109, Cmdline: launchCmdline("af prime"), Environ: own},
		}, []int{108, 109}},
		{"formula_child_claude_p", root, []claudeLaunch{{PID: 110, Cmdline: procArgv(append(append([]string{"claude", "-p"}, flags...), "run the step")...), Environ: own}}, []int{110}},
		{"non_claude_with_af_root", root, []claudeLaunch{control, {PID: 111, Cmdline: procArgv("bash", "-l"), Environ: own}}, []int{100}},
		{"relative_af_root", root, []claudeLaunch{control,
			{PID: 112, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=.")},
			{PID: 113, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=.agentfactory/..")},
		}, []int{100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := selectFactoryLaunches(tc.cands, tc.root); !slices.Equal(got, tc.want) {
				t.Errorf("selectFactoryLaunches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSweep_OperatorSignalsOnlyOwnRoot(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	root := sweepFactory(t)
	other := writeForeignFactory(t)
	rec := installSweepSeams(t,
		claudeLaunch{PID: 201, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + root)},
		claudeLaunch{PID: 202, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + other)},
		claudeLaunch{PID: 203, Cmdline: launchCmdline(), Environ: procArgv("HOME=/h")},
	)
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, root)

	if rec.Lists != 1 {
		t.Errorf("listings = %d, want 1", rec.Lists)
	}
	if want := []sweepSignal{{pid: 201, sig: syscall.SIGKILL}}; !slices.Equal(rec.Signals, want) {
		t.Errorf("signals = %v, want %v: only this factory's Claude process may be signalled", rec.Signals, want)
	}
	if !slices.Equal(got, []int{201}) {
		t.Errorf("returned pids = %v, want [201]", got)
	}
	if want := "orphan sweep: stopped 1 Claude process(es): 201\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

func TestSweep_AgentContext_ZeroSignals(t *testing.T) {
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")
	root := sweepFactory(t)
	rec := installSweepSeams(t, claudeLaunch{PID: 211, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + root)})
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, root)

	if rec.Lists != 0 || len(rec.Signals) != 0 || got != nil || out.Len() != 0 {
		t.Errorf("an agent context never sweeps: lists=%d signals=%v pids=%v output=%q", rec.Lists, rec.Signals, got, out.String())
	}
}

func TestSweep_ESRCHIgnored(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	root := sweepFactory(t)
	installSweepSeams(t, claudeLaunch{PID: 301, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + root)})
	var attempts []int
	orig := signalProcess
	signalProcess = func(pid int, _ syscall.Signal) error {
		attempts = append(attempts, pid)
		return syscall.ESRCH
	}
	t.Cleanup(func() { signalProcess = orig })
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, root)

	if !slices.Equal(attempts, []int{301}) {
		t.Errorf("signal attempts = %v, want [301]", attempts)
	}
	if out.Len() != 0 {
		t.Errorf("a process that already exited is not an error; output = %q", out.String())
	}
	if len(got) != 0 {
		t.Errorf("returned pids = %v, want none: nothing was stopped", got)
	}
}

func TestSweep_SignalFailureReported(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	root := sweepFactory(t)
	installSweepSeams(t, claudeLaunch{PID: 401, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + root)})
	var attempts []int
	orig := signalProcess
	signalProcess = func(pid int, _ syscall.Signal) error {
		attempts = append(attempts, pid)
		return syscall.EPERM
	}
	t.Cleanup(func() { signalProcess = orig })
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, root)

	if !slices.Equal(attempts, []int{401}) {
		t.Errorf("signal attempts = %v, want [401]", attempts)
	}
	if want := "orphan sweep: pid 401: " + syscall.EPERM.Error() + "\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if len(got) != 0 {
		t.Errorf("returned pids = %v, want none", got)
	}
}

func TestSweep_NoOutputWhenNothingSignalled(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	root := sweepFactory(t)
	other := writeForeignFactory(t)
	rec := installSweepSeams(t, claudeLaunch{PID: 501, Cmdline: launchCmdline(), Environ: procArgv("AF_ROOT=" + other)})
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, root)

	if rec.Lists != 1 {
		t.Errorf("listings = %d, want 1: the sweep must have looked before saying nothing", rec.Lists)
	}
	if len(rec.Signals) != 0 || len(got) != 0 {
		t.Errorf("signals = %v, pids = %v, want none", rec.Signals, got)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none when nothing was signalled", out.String())
	}
}

func TestSweep_UnsupportedPlatformMessage(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	rec := installSweepSeams(t)
	orig := listClaudeLaunches
	listClaudeLaunches = func() ([]claudeLaunch, error) { return nil, errSweepUnsupported }
	t.Cleanup(func() { listClaudeLaunches = orig })
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, sweepFactory(t))

	if want := "orphan sweep skipped: not supported on this platform\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if len(rec.Signals) != 0 || got != nil {
		t.Errorf("signals = %v, pids = %v, want none", rec.Signals, got)
	}
}

func TestSweep_ListingErrorReported(t *testing.T) {
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	rec := installSweepSeams(t)
	orig := listClaudeLaunches
	listClaudeLaunches = func() ([]claudeLaunch, error) { return nil, errors.New("reading /proc: permission denied") }
	t.Cleanup(func() { listClaudeLaunches = orig })
	var out bytes.Buffer

	got := killOrphanedClaudeProcesses(&out, sweepFactory(t))

	if want := "orphan sweep skipped: reading /proc: permission denied\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if len(rec.Signals) != 0 || got != nil {
		t.Errorf("signals = %v, pids = %v, want none", rec.Signals, got)
	}
}

func TestSignalProcessDefaultPanicsUnderTest(t *testing.T) {
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = signalProcess(os.Getpid(), 0)
	}()
	if recovered != "this test reached a real signal; replace the seam" {
		t.Fatalf("signalProcess default under test = %v, want the TestMain panic", recovered)
	}
}
