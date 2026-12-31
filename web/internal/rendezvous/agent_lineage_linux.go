//go:build linux

package rendezvous

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// lineageProcRoot is never selected from the environment: the caller controls its own
// environment and could point the reader at an empty tree.
var lineageProcRoot = "/proc"

const lineageMaxSteps = 64

func platformAgentLineage() agentLineage { return walkAgentLineage(lineageProcRoot, os.Getppid) }

func walkAgentLineage(proc string, parent func() int) agentLineage {
	// An ancestor that exits mid-walk re-parents us; one fresh walk from the current parent settles it.
	for attempt := 0; attempt < 2; attempt++ {
		l, vanished := walkFrom(proc, parent())
		if !vanished {
			return l
		}
	}
	return agentLineage{}
}

func walkFrom(proc string, pid int) (agentLineage, bool) {
	for step := 0; step < lineageMaxSteps && pid > 1; step++ {
		name, ppid, err := readProcStatus(proc, pid)
		if err != nil {
			return agentLineage{}, errors.Is(err, fs.ErrNotExist)
		}
		// The server's children are panes of whoever created each session, and its own environ is
		// whatever shell first started it.
		if name == "tmux: server" {
			return agentLineage{}, false
		}
		if env, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "environ")); err == nil {
			if role, root := lineageVars(env); role != "" {
				return agentLineage{Role: role, Root: root, PID: pid}, false
			}
		}
		pid = ppid
	}
	return agentLineage{}, false
}

func readProcStatus(proc string, pid int) (name string, ppid int, err error) {
	b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "status"))
	if err != nil {
		return "", 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "Name:"); ok {
			name = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "PPid:"); ok {
			if ppid, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				return "", 0, err
			}
		}
	}
	return name, ppid, nil
}

func lineageVars(env []byte) (role, root string) {
	for _, kv := range bytes.Split(env, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte("AF_ROLE=")); ok {
			role = string(v)
		} else if v, ok := bytes.CutPrefix(kv, []byte("AF_ROOT=")); ok {
			root = string(v)
		}
	}
	return role, root
}
