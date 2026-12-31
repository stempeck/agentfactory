//go:build afinert

package cmd

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/stempeck/agentfactory/internal/tmux"
)

const inertBuild = true

// deliverSignal records and never signals, so it reports success for a pid that no longer exists:
// the sweep's stopped count in the inert stage includes such pids.
func deliverSignal(pid int, sig syscall.Signal) error {
	return tmux.AppendInertEffect(map[string]any{"op": "signal", "target_pid": pid, "signal": int(sig),
		"target_cmdline": procCmdline(pid), "target_af_root": procEnvValue(pid, "AF_ROOT")})
}

// noteRefusalEffect ignores its write error so the refusal's own exit path is unchanged; a missing
// record still shows up downstream as a cell with no refusal line.
func noteRefusalEffect(argv []string, signals string) {
	_ = tmux.AppendInertEffect(map[string]any{"op": "refusal", "argv": argv, "caller": "agent", "signals": signals})
}

func procCmdline(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(string(b), "\x00", " ")
}

func procEnvValue(pid int, key string) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return ""
	}
	return environValue(b, key)
}
