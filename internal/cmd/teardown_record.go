package cmd

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/session"
)

type teardownRecord struct {
	Root     string
	Refused  bool
	Stopped  []string
	Skipped  []string // "<session>(owner=<root>)"
	Signaled []int
}

// appendTeardownRecord is a seam because the suite runs inside a live factory's worktree:
// an un-stubbed refusal there would append to the live factory's log.
var appendTeardownRecord = writeTeardownRecord

// writeTeardownRecord is best-effort: a record that cannot be written never changes the stop.
func writeTeardownRecord(rec teardownRecord) {
	if rec.Root == "" {
		return
	}
	dir := filepath.Join(rec.Root, ".runtime")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "teardown.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintln(f, rec.line(time.Now().UTC()))
}

func (r teardownRecord) line(now time.Time) string {
	class := "operator"
	if callerAuthority() == AuthorityAgent {
		class = "agent"
	}
	pids := "-"
	if len(r.Signaled) > 0 {
		pids = joinPids(r.Signaled)
	}
	return fmt.Sprintf("%s argv=%q class=%s signals=%s pid=%d chain=%q root=%q stopped=%s skipped=%s pids=%s refused=%t",
		now.Format(time.RFC3339), strings.Join(os.Args, " "), class, observedTeardownSignals(), os.Getpid(),
		procParentChain(os.Getppid(), 64), r.Root, teardownList(r.Stopped), teardownList(r.Skipped), pids, r.Refused)
}

func teardownList(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ",")
}

func skippedSession(f *session.ForeignSessionError) string {
	return f.Session + "(owner=" + f.Owner + ")"
}

// procParentChain has its own /proc reader, not the lineage walk's, so the record stays removable
// as a unit. A host without /proc gives "".
func procParentChain(start, max int) string {
	var steps []string
	for pid := start; pid > 0 && len(steps) < max; {
		name, ppid, ok := procStatus(pid)
		if !ok {
			break
		}
		steps = append(steps, strconv.Itoa(pid)+":"+name)
		pid = ppid
	}
	return strings.Join(steps, " ")
}

func procStatus(pid int) (name string, ppid int, ok bool) {
	f, err := os.Open(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return "", 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		key, val, found := strings.Cut(sc.Text(), ":")
		if !found {
			continue
		}
		val = strings.TrimSpace(val)
		switch key {
		case "Name":
			name = val
		case "PPid":
			ppid, err = strconv.Atoi(val)
			if err != nil {
				return "", 0, false
			}
			return name, ppid, true
		}
	}
	return "", 0, false
}
