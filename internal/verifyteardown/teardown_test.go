//go:build verifyteardown && linux

package verifyteardown

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type step struct {
	Name string
	Argv []string
}

type teardownDirs struct {
	Run, Stage, Sock, Repo string
	Checkouts              []string
	Final                  bool
}

type procInfo struct {
	PID               int
	Cmdline, Exe, Cwd string
}

// teardownPlan keeps the checkouts until the final teardown: the live stage builds from the same
// checkout the inert stage used. git worktree prune is repository-wide, so only the harness's own
// two checkouts are removed.
func teardownPlan(d teardownDirs) []step {
	plan := []step{
		{Name: "kill-server", Argv: []string{"tmux", "-S", d.Sock, "kill-server"}},
		{Name: "signal-stubs"},
		{Name: "remove-decoys"},
	}
	if d.Final {
		for _, c := range d.Checkouts {
			plan = append(plan, step{Name: "worktree-remove", Argv: []string{"git", "-C", d.Repo, "worktree", "remove", "--force", c}})
		}
	}
	return append(plan, step{Name: "issuestore-wait"}, step{Name: "final-check"})
}

func insideRun(run, path string) bool {
	path = strings.TrimSuffix(path, " (deleted)")
	return path == run || strings.HasPrefix(path, run+"/")
}

func finalCheck(pre, post snapshot, run string, procs []procInfo) error {
	var problems []string
	for _, g := range goneEntries(pre, post) {
		problems = append(problems, "gone: "+g)
	}
	for _, p := range procs {
		if strings.Contains(p.Cmdline, run+"/") || insideRun(run, p.Exe) || insideRun(run, p.Cwd) {
			problems = append(problems, fmt.Sprintf("left inside the run: pid %d exe %s cwd %s cmdline %s", p.PID, p.Exe, p.Cwd, p.Cmdline))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("teardown final check failed:\n  %s\npre-harness snapshot: %+v\nfinal snapshot: %+v",
			strings.Join(problems, "\n  "), pre, post)
	}
	return nil
}

// signalRechecked re-reads a process's identity immediately before signalling it, so a pid that
// was reused since it was recorded is never signalled.
func signalRechecked(pid int, check func(int) error, sig syscall.Signal) error {
	if err := check(pid); err != nil {
		return err
	}
	if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// runResident is a process the run left behind, identified by a cwd inside <run> and the start
// time it had when it was found, so a reused pid is never signalled.
type runResident struct {
	PID         int
	Start       string
	IssueStore  bool
	Description string
}

func runResidents(run string) []runResident {
	procs, _ := allProcs()
	var out []runResident
	for _, p := range procs {
		if insideRun(run, p.Cwd) {
			out = append(out, runResident{p.PID, p.Start, strings.Contains(p.Cmdline, "py.issuestore.server"), fmt.Sprintf("pid %d cwd %s cmdline %s", p.PID, p.Cwd, p.Cmdline)})
		}
	}
	return out
}

func (r runResident) identity(run string) func(int) error {
	return func(pid int) error {
		p, ok := readProc(pid)
		if !ok {
			return os.ErrNotExist
		}
		if p.Start != r.Start || !insideRun(run, p.Cwd) {
			return fmt.Errorf("pid %d is no longer the resident %s", pid, r.Description)
		}
		return nil
	}
}

// teardown executes teardownPlan and nothing else. It keeps going past a failed step, so one
// failure never leaves the rest of the decoys running.
func (h *harness) teardown(st *stage, final bool) error {
	var problems []string
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		problems = append(problems, msg)
		h.logf("teardown: %s", msg)
	}
	d := teardownDirs{Run: h.run, Repo: h.repo, Checkouts: h.checkouts, Final: final}
	if st != nil {
		d.Stage, d.Sock = st.dir, st.sock
	}
	for _, s := range teardownPlan(d) {
		// The server kill is found by its argv, so the plan stays the one place that spells it.
		name := s.Name
		if len(s.Argv) > 0 && s.Argv[0] == "tmux" {
			name = "server"
		}
		switch name {
		case "server":
			if st == nil {
				continue
			}
			if resolved, err := filepath.EvalSymlinks(st.sock); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					fail("resolving %s: %v", st.sock, err)
				}
				continue
			} else if !insideRun(h.run, resolved) {
				fail("socket %s resolves outside the run: %s", st.sock, resolved)
				continue
			}
			o := runBounded(harnessCmd(toolEnv, "/", s.Argv[0], s.Argv[1:]...), "", setupBound)
			if !o.ok() && !noServer(o.Out) {
				fail("%s: %s", strings.Join(s.Argv, " "), o)
			}
		case "signal-stubs":
			if st == nil {
				continue
			}
			for _, pid := range registeredStubs(filepath.Join(st.dir, "stubs")) {
				if err := signalRechecked(pid, st.stubIdentity, syscall.SIGTERM); err == nil {
					h.logf("teardown: SIGTERM stub %d", pid)
				}
			}
			if st.f2StubDone != nil {
				select {
				case <-st.f2StubDone:
				case <-time.After(teardownBound):
					fail("the F2 stub %d did not exit", st.f2Stub.Process.Pid)
				}
			}
		case "remove-decoys":
			if st == nil {
				continue
			}
			for _, dir := range []string{st.f1, st.f2} {
				if insideRun(h.run, dir) {
					if err := os.RemoveAll(dir); err != nil {
						fail("removing %s: %v", dir, err)
					}
				}
			}
		case "worktree-remove":
			if !insideRun(h.run, s.Argv[len(s.Argv)-1]) {
				fail("checkout %s is outside the run", s.Argv[len(s.Argv)-1])
				continue
			}
			if o := runBounded(harnessCmd(h.hostEnv, h.repo, s.Argv[0], s.Argv[1:]...), "", setupBound); !o.ok() {
				fail("%s: %s", strings.Join(s.Argv, " "), o)
			}
		case "issuestore-wait":
			// The decoy dispatcher's loop also outlives kill-server: its HUP trap waits for the
			// interval's sleep. Every resident gets the issue-store servers' treatment (D26).
			_ = waitFor(teardownBound, func() error {
				for _, r := range runResidents(h.run) {
					if r.IssueStore {
						return errors.New("issue-store server still running")
					}
				}
				return nil
			})
			for _, r := range runResidents(h.run) {
				if err := signalRechecked(r.PID, r.identity(h.run), syscall.SIGTERM); err == nil {
					h.logf("teardown: SIGTERM %s", r.Description)
				}
			}
			if err := waitFor(teardownBound, func() error {
				if rs := runResidents(h.run); len(rs) > 0 {
					return fmt.Errorf("still running inside the run: %v", rs)
				}
				return nil
			}); err != nil {
				fail("%v", err)
			}
		case "final-check":
			post, err := takeSnapshot(h.defaultServers(), "", h.launch)
			if err != nil {
				fail("final snapshot: %v", err)
				continue
			}
			procs, err := allProcs()
			if err != nil {
				fail("reading /proc: %v", err)
				continue
			}
			var infos []procInfo
			for _, p := range procs {
				infos = append(infos, p.procInfo)
			}
			if err := finalCheck(h.pre, post, h.run, infos); err != nil {
				fail("%v", err)
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

var keptRunFiles = []string{"results.tsv", "harness.log", "wrapper.log", "summary.txt", "inert_revision"}

func (h *harness) removeRunScratch() error {
	entries, err := os.ReadDir(h.run)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !slices.Contains(keptRunFiles, e.Name()) {
			if err := os.RemoveAll(filepath.Join(h.run, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
