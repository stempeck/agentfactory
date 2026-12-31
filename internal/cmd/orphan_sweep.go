package cmd

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

type claudeLaunch struct {
	PID     int
	Cmdline []byte // raw /proc/<pid>/cmdline
	Environ []byte // raw /proc/<pid>/environ; nil when unreadable
}

type sweepSignal struct {
	pid int
	sig syscall.Signal
}

var errSweepUnsupported = errors.New("not supported on this platform")

// listClaudeLaunches is a seam because the suite runs inside a live factory: a real scan
// would hand tests the operator's own Claude processes.
var listClaudeLaunches = readClaudeLaunches

// signalProcess is a seam because a real SIGKILL from a test reaches the operator's processes.
var signalProcess = deliverSignal

// launchPattern allows anything between the program and its flags, so `claude -p <flags>`
// children that a formula step starts inside an agent pane are matched too.
func launchPattern(launch string) *regexp.Regexp {
	prog, flags, _ := strings.Cut(launch, " ")
	return regexp.MustCompile(regexp.QuoteMeta(prog) + ".*" + regexp.QuoteMeta(flags))
}

var claudeLaunchPatterns = []*regexp.Regexp{launchPattern(session.LaunchCommand)}

func isClaudeLaunch(cmdline []byte) bool {
	// /proc separates argv with NUL; the launch constant is written with spaces.
	line := strings.ReplaceAll(string(cmdline), "\x00", " ")
	for _, p := range claudeLaunchPatterns {
		if p.MatchString(line) {
			return true
		}
	}
	return false
}

func environValue(environ []byte, key string) string {
	for _, kv := range strings.Split(string(environ), "\x00") {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

func selectFactoryLaunches(cands []claudeLaunch, root string) []int {
	var pids []int
	for _, c := range cands {
		if !isClaudeLaunch(c.Cmdline) {
			continue
		}
		afRoot := environValue(c.Environ, "AF_ROOT")
		// A relative AF_ROOT names a folder relative to the candidate's cwd, which af does not
		// know; resolving it against af's own cwd would take a foreign launch for this factory's.
		if filepath.IsAbs(afRoot) && config.SameResolvedRoot(afRoot, root) {
			pids = append(pids, c.PID)
		}
	}
	return pids
}

func killOrphanedClaudeProcesses(w io.Writer, root string) []int {
	// The af down gate already refuses an agent's --all; this keeps an omission of that gate from
	// letting an agent kill its own factory's Claude processes.
	if callerAuthority() == AuthorityAgent {
		return nil
	}
	cands, err := listClaudeLaunches()
	if errors.Is(err, errSweepUnsupported) {
		fmt.Fprintln(w, "orphan sweep skipped: not supported on this platform")
		return nil
	}
	if err != nil {
		fmt.Fprintf(w, "orphan sweep skipped: %v\n", err)
		return nil
	}
	var stopped []int
	for _, pid := range selectFactoryLaunches(cands, root) {
		err := signalProcess(pid, syscall.SIGKILL) //af:teardown:dispatch
		if err == nil {
			stopped = append(stopped, pid)
		} else if !errors.Is(err, syscall.ESRCH) {
			fmt.Fprintf(w, "orphan sweep: pid %d: %v\n", pid, err)
		}
	}
	if len(stopped) > 0 {
		fmt.Fprintf(w, "orphan sweep: stopped %d Claude process(es): %s\n", len(stopped), joinPids(stopped))
	}
	return stopped
}

func joinPids(pids []int) string {
	s := make([]string, len(pids))
	for i, pid := range pids {
		s[i] = strconv.Itoa(pid)
	}
	return strings.Join(s, ",")
}
