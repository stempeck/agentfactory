//go:build verifyteardown && linux

package verifyteardown

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// toolEnv runs the snapshot's tmux reads: it carries no TMUX, so -S alone picks the server.
var toolEnv = []string{"PATH=/usr/bin:/bin"}

// noServer is tmux's own answer for a socket nobody listens on. Any other failure is an error,
// because reading it as "no server" would hide a snapshot that was never taken.
func noServer(out string) bool {
	return strings.Contains(out, "no server running") || strings.Contains(out, "error connecting to")
}

func tmuxRead(sock string, args ...string) (out string, running bool, err error) {
	b, err := harnessCmd(toolEnv, "/", "tmux", append([]string{"-S", sock}, args...)...).CombinedOutput()
	if err != nil {
		if noServer(string(b)) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("tmux -S %s %s: %v: %s", sock, strings.Join(args, " "), err, b)
	}
	return string(b), true, nil
}

func tmuxSessions(sock string) ([]sessionEntry, error) {
	out, _, err := tmuxRead(sock, "list-sessions", "-F", "#{session_name} #{session_created}")
	if err != nil {
		return nil, err
	}
	var entries []sessionEntry
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if i := strings.LastIndexByte(line, ' '); i > 0 {
			entries = append(entries, sessionEntry{Server: sock, Name: line[:i], Created: line[i+1:]})
		}
	}
	return entries, nil
}

func panePIDs(sock string) ([]int, error) {
	out, _, err := tmuxRead(sock, "list-panes", "-a", "-F", "#{pane_pid}")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, f := range strings.Fields(out) {
		if pid, err := strconv.Atoi(f); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

type proc struct {
	procInfo
	Start string
	Env   []byte
}

func readProc(pid int) (proc, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return proc{}, false
	}
	// comm is parenthesised and may hold spaces; starttime is field 22, the 20th after it.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return proc{}, false
	}
	p := proc{procInfo: procInfo{PID: pid}, Start: fields[19]}
	if b, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
		p.Cmdline = strings.TrimSpace(string(bytes.ReplaceAll(b, []byte{0}, []byte{' '})))
	}
	p.Exe, _ = os.Readlink(filepath.Join(dir, "exe"))
	p.Cwd, _ = os.Readlink(filepath.Join(dir, "cwd"))
	p.Env, _ = os.ReadFile(filepath.Join(dir, "environ"))
	return p, true
}

func allProcs() ([]proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []proc
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			if p, ok := readProc(pid); ok {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func procEnv(env []byte, key string) string {
	for _, kv := range bytes.Split(env, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte(key+"=")); ok {
			return string(v)
		}
	}
	return ""
}

func registeredStubs(stubsDir string) []int {
	files, _ := filepath.Glob(filepath.Join(stubsDir, "*.pid"))
	var pids []int
	for _, f := range files {
		if pid, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(f), ".pid")); err == nil {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids
}

// takeSnapshot is read with tools separate from af: tmux list-sessions per server, and the ps set
// of every pane, every registered stub and every process running the launch string.
func takeSnapshot(servers []string, stubsDir, launch string) (snapshot, error) {
	var snap snapshot
	want := map[int]bool{}
	for _, sock := range servers {
		sessions, err := tmuxSessions(sock)
		if err != nil {
			return snap, err
		}
		snap.Sessions = append(snap.Sessions, sessions...)
		pids, err := panePIDs(sock)
		if err != nil {
			return snap, err
		}
		for _, pid := range pids {
			want[pid] = true
		}
	}
	if stubsDir != "" {
		for _, pid := range registeredStubs(stubsDir) {
			want[pid] = true
		}
	}
	procs, err := allProcs()
	if err != nil {
		return snap, err
	}
	for _, p := range procs {
		if want[p.PID] || strings.Contains(p.Cmdline, launch) {
			snap.Procs = append(snap.Procs, procEntry{PID: p.PID, Start: p.Start, Cmdline: p.Cmdline})
		}
	}
	return snap, nil
}
