//go:build linux

package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// readClaudeLaunches reads a literal /proc, never an environment-selected root: the caller
// controls its environment and could point the sweep at an empty tree.
func readClaudeLaunches() ([]claudeLaunch, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self, uid := os.Getpid(), uint32(os.Getuid())
	var launches []claudeLaunch
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		info, err := os.Stat(dir)
		if err != nil || info.Sys().(*syscall.Stat_t).Uid != uid {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil || !isClaudeLaunch(cmdline) {
			continue
		}
		environ, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil {
			environ = nil
		}
		launches = append(launches, claudeLaunch{PID: pid, Cmdline: cmdline, Environ: environ})
	}
	return launches, nil
}
