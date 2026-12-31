//go:build linux

package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type lineageFakeProcess struct {
	pid, ppid int
	name      string
	env       []string // nil: no environ file
	envIsDir  bool
}

func lineageWriteProc(t *testing.T, proc string, ps ...lineageFakeProcess) {
	t.Helper()
	for _, p := range ps {
		dir := filepath.Join(proc, strconv.Itoa(p.pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		status := fmt.Sprintf("Name:\t%s\nUmask:\t0022\nState:\tS (sleeping)\nTgid:\t%d\nNgid:\t0\nPid:\t%d\nPPid:\t%d\n",
			p.name, p.pid, p.pid, p.ppid)
		if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o644); err != nil {
			t.Fatal(err)
		}
		switch {
		case p.envIsDir:
			if err := os.MkdirAll(filepath.Join(dir, "environ"), 0o755); err != nil {
				t.Fatal(err)
			}
		case p.env != nil:
			block := strings.Join(p.env, "\x00") + "\x00"
			if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(block), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// lineageParents returns successive pids on each call (repeating the last) and counts the calls.
func lineageParents(seq ...int) (func() int, *int) {
	calls := 0
	return func() int {
		i := calls
		calls++
		if i >= len(seq) {
			i = len(seq) - 1
		}
		return seq[i]
	}, &calls
}

func lineageConst(pid int) func() int { return func() int { return pid } }

func assertLineage(t *testing.T, label string, got, want agentLineage) {
	t.Helper()
	if got != want {
		t.Errorf("%s: walk = %+v, want %+v", label, got, want)
	}
}

func TestAgentLineage_FakeProc(t *testing.T) {
	t.Run("agent_ancestor_found", func(t *testing.T) {
		proc := t.TempDir()
		lineageWriteProc(t, proc,
			lineageFakeProcess{pid: 100, ppid: 1, name: "claude", env: []string{"PATH=/bin", "AF_ROLE=solver", "AF_ROOT=/f/a"}})
		assertLineage(t, "direct agent parent", walkAgentLineage(proc, lineageConst(100)),
			agentLineage{Role: "solver", Root: "/f/a", PID: 100})
	})

	t.Run("ancestor_without_role_passed_over", func(t *testing.T) {
		proc := t.TempDir()
		lineageWriteProc(t, proc,
			lineageFakeProcess{pid: 100, ppid: 200, name: "bash", env: []string{"PATH=/bin", "AF_ROOT=/f/other"}},
			lineageFakeProcess{pid: 200, ppid: 1, name: "claude", env: []string{"AF_ROLE=manager", "AF_ROOT=/f/m"}})
		assertLineage(t, "roleless parent", walkAgentLineage(proc, lineageConst(100)),
			agentLineage{Role: "manager", Root: "/f/m", PID: 200})
	})

	t.Run("unreadable_ancestor_skipped", func(t *testing.T) {
		proc := t.TempDir()
		lineageWriteProc(t, proc,
			lineageFakeProcess{pid: 100, ppid: 200, name: "bash", envIsDir: true},
			lineageFakeProcess{pid: 200, ppid: 1, name: "claude", env: []string{"AF_ROLE=manager", "AF_ROOT=/f/m"}})
		assertLineage(t, "unreadable environ", walkAgentLineage(proc, lineageConst(100)),
			agentLineage{Role: "manager", Root: "/f/m", PID: 200})
	})

	t.Run("walk_ends_at_tmux_server", func(t *testing.T) {
		build := func(serverName string) string {
			proc := t.TempDir()
			lineageWriteProc(t, proc,
				lineageFakeProcess{pid: 100, ppid: 200, name: "bash", env: []string{"PATH=/bin"}},
				lineageFakeProcess{pid: 200, ppid: 300, name: serverName, env: []string{"AF_ROLE=server-shell", "AF_ROOT=/f/s"}},
				lineageFakeProcess{pid: 300, ppid: 1, name: "claude", env: []string{"AF_ROLE=above", "AF_ROOT=/f/above"}})
			return proc
		}
		assertLineage(t, "tmux server between", walkAgentLineage(build("tmux: server"), lineageConst(100)), agentLineage{})
		assertLineage(t, "server renamed", walkAgentLineage(build("bash"), lineageConst(100)),
			agentLineage{Role: "server-shell", Root: "/f/s", PID: 200})
	})

	t.Run("ancestor_gone_mid_walk", func(t *testing.T) {
		proc := t.TempDir()
		lineageWriteProc(t, proc,
			lineageFakeProcess{pid: 100, ppid: 101, name: "bash", env: []string{"PATH=/bin"}},
			lineageFakeProcess{pid: 400, ppid: 1, name: "claude", env: []string{"AF_ROLE=manager", "AF_ROOT=/f/m"}})
		parent, calls := lineageParents(100, 400)
		assertLineage(t, "re-parented", walkAgentLineage(proc, parent), agentLineage{Role: "manager", Root: "/f/m", PID: 400})
		if *calls != 2 {
			t.Errorf("parent() called %d times, want 2 (one fresh walk after a vanish)", *calls)
		}
	})

	t.Run("gone_twice_is_none", func(t *testing.T) {
		proc := t.TempDir()
		lineageWriteProc(t, proc,
			lineageFakeProcess{pid: 100, ppid: 101, name: "bash", env: []string{"PATH=/bin"}},
			lineageFakeProcess{pid: 300, ppid: 301, name: "bash", env: []string{"PATH=/bin"}},
			lineageFakeProcess{pid: 500, ppid: 1, name: "claude", env: []string{"AF_ROLE=third", "AF_ROOT=/f/t"}})
		parent, calls := lineageParents(100, 300, 500)
		assertLineage(t, "vanished twice", walkAgentLineage(proc, parent), agentLineage{})
		if *calls != 2 {
			t.Errorf("parent() called %d times, want 2 (no third walk)", *calls)
		}
	})

	t.Run("depth_limit", func(t *testing.T) {
		chain := func(links, agentAt int) string {
			proc := t.TempDir()
			for i := 0; i < links; i++ {
				p := lineageFakeProcess{pid: 1000 + i, ppid: 1000 + i + 1, name: "sh", env: []string{"PATH=/bin"}}
				if i == links-1 {
					p.ppid = 1
				}
				if i == agentAt {
					p.name, p.env = "claude", []string{"AF_ROLE=deep", "AF_ROOT=/f/d"}
				}
				lineageWriteProc(t, proc, p)
			}
			return proc
		}
		assertLineage(t, "70-link chain", walkAgentLineage(chain(70, 69), lineageConst(1000)), agentLineage{})
		assertLineage(t, "short chain control", walkAgentLineage(chain(11, 10), lineageConst(1000)),
			agentLineage{Role: "deep", Root: "/f/d", PID: 1010})
	})

	t.Run("proc_absent_is_none", func(t *testing.T) {
		proc := t.TempDir()
		lineageWriteProc(t, proc,
			lineageFakeProcess{pid: 100, ppid: 1, name: "claude", env: []string{"AF_ROLE=solver", "AF_ROOT=/f/a"}})
		assertLineage(t, "absent proc", walkAgentLineage(filepath.Join(proc, "absent"), lineageConst(100)), agentLineage{})
		assertLineage(t, "present-proc control", walkAgentLineage(proc, lineageConst(100)),
			agentLineage{Role: "solver", Root: "/f/a", PID: 100})
	})

	t.Run("pid1_not_read", func(t *testing.T) {
		build := func(top int) string {
			proc := t.TempDir()
			lineageWriteProc(t, proc,
				lineageFakeProcess{pid: 100, ppid: top, name: "bash", env: []string{"PATH=/bin"}},
				lineageFakeProcess{pid: top, ppid: 0, name: "init", env: []string{"AF_ROLE=init-role", "AF_ROOT=/f/i"}})
			return proc
		}
		assertLineage(t, "pid 1 ancestor", walkAgentLineage(build(1), lineageConst(100)), agentLineage{})
		assertLineage(t, "pid 1 as parent", walkAgentLineage(build(1), lineageConst(1)), agentLineage{})
		assertLineage(t, "pid 2 control", walkAgentLineage(build(2), lineageConst(100)),
			agentLineage{Role: "init-role", Root: "/f/i", PID: 2})
	})
}

// The `; exit $?` keeps sh from exec-ing into env, so sh stays the grandchild's parent and is the
// nearest ancestor carrying AF_ROLE, nearer than whatever real agent runs this suite.
func TestAgentLineage_RealProcessTree(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(t.TempDir(), "lineage.json")
	script := `env -i PATH="$PATH" TMPDIR="$TMPDIR" LINEAGE_OUT="$LINEAGE_OUT" "$0" -test.run='^TestAgentLineage_RealProcessTreeHelper$' ; exit $?`
	c := exec.Command("sh", "-c", script, os.Args[0])
	c.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"TMPDIR=" + os.TempDir(),
		"LINEAGE_OUT=" + out,
		"AF_ROLE=lineage-child",
		"AF_ROOT=" + root,
	}
	var buf strings.Builder
	c.Stdout, c.Stderr = &buf, &buf
	if err := c.Start(); err != nil {
		t.Fatalf("starting sh: %v", err)
	}
	shPID := c.Process.Pid
	if err := c.Wait(); err != nil {
		t.Fatalf("grandchild run failed: %v\n%s", err, buf.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("grandchild wrote no result: %v\n%s", err, buf.String())
	}
	var got agentLineage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decoding %s: %v", data, err)
	}
	if got.Role != "lineage-child" {
		t.Errorf("grandchild saw lineage %+v, want role %q", got, "lineage-child")
	}
	if got.Root != root {
		t.Errorf("grandchild saw root %q, want %q", got.Root, root)
	}
	if got.PID != shPID {
		t.Errorf("grandchild saw PID %d, want the sh pid %d", got.PID, shPID)
	}
}

func TestAgentLineage_RealProcessTreeHelper(t *testing.T) {
	out := os.Getenv("LINEAGE_OUT")
	if out == "" {
		t.Skip("helper process; runs only under TestAgentLineage_RealProcessTree")
	}
	data, err := json.Marshal(platformAgentLineage())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
