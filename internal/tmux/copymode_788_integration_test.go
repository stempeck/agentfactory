//go:build integration

package tmux

import (
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func copyMode788Session(t *testing.T, name string) *Tmux {
	t.Helper()
	if !hasTmux() {
		t.Skip("tmux not available")
	}
	tx := NewTmux()
	_ = tx.KillSession(name)
	if err := tx.NewSession(name, "/tmp"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() { _ = tx.KillSession(name) })
	if err := tx.WaitForShellReady(name, 5*time.Second); err != nil {
		t.Fatalf("WaitForShellReady: %v", err)
	}
	return tx
}

func copyMode788WaitFor(t *testing.T, within time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return cond()
}

func copyMode788EnterCopyMode(t *testing.T, tx *Tmux, name string) {
	t.Helper()
	if _, err := tx.run("copy-mode", "-t", name); err != nil {
		t.Fatalf("enter copy-mode: %v", err)
	}
	if got := paneInMode(t, name); got != "1" {
		t.Fatalf("precondition: pane_in_mode = %q, want \"1\" (pane should be in copy-mode)", got)
	}
}

// TestSendKeysRaw_InterruptReachesProcessFromCopyMode pins KR-6 / D11 on a real server: the
// interrupt sent before a stop reaches the foreground process even when the pane is scrolled back.
func TestSendKeysRaw_InterruptReachesProcessFromCopyMode(t *testing.T) {
	name := "af-test-788-raw-interrupt"
	tx := copyMode788Session(t, name)

	if err := tx.SendKeys(name, "sleep 300"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if !copyMode788WaitFor(t, 5*time.Second, func() bool { c, _ := tx.GetPaneCommand(name); return c == "sleep" }) {
		t.Fatal("precondition: the pane never ran sleep")
	}
	copyMode788EnterCopyMode(t, tx, name)

	if err := tx.SendKeysRaw(name, "C-c"); err != nil {
		t.Fatalf("SendKeysRaw: %v", err)
	}
	if !copyMode788WaitFor(t, 5*time.Second, func() bool {
		c, _ := tx.GetPaneCommand(name)
		return slices.Contains(SupportedShells(), c)
	}) {
		c, _ := tx.GetPaneCommand(name)
		t.Fatalf("C-c never reached the process: pane still runs %q (copy-mode consumed the interrupt)", c)
	}
}

// TestNudgeSession_ReachesStdinFromCopyMode is protective for KR-6: a nudge into a scrolled-back
// pane still reaches the shell.
func TestNudgeSession_ReachesStdinFromCopyMode(t *testing.T) {
	name := "af-test-788-nudge"
	tx := copyMode788Session(t, name)
	copyMode788EnterCopyMode(t, tx, name)

	if err := tx.NudgeSession(name, "echo NUDGEMARKER788"); err != nil {
		t.Fatalf("NudgeSession: %v", err)
	}
	if !copyMode788WaitFor(t, 10*time.Second, func() bool {
		content, _ := tx.CapturePane(name, 50)
		return strings.Contains(content, "NUDGEMARKER788")
	}) {
		t.Fatal("the nudge did not reach stdin: marker NUDGEMARKER788 never appeared (copy-mode swallowed it)")
	}
}

func copyMode788HistorySize(t *testing.T, name string) int {
	t.Helper()
	out, err := exec.Command("tmux", "display-message", "-p", "-t", name, "#{history_size}").CombinedOutput()
	if err != nil {
		t.Fatalf("tmux display-message #{history_size} %s: %v (%s)", name, err, strings.TrimSpace(string(out)))
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("history_size %q: %v", out, err)
	}
	return n
}

// TestRecyclePane_NoPriorSessionRowsInWatchdogWindow_Integration pins KR-5 / D5 on a real grid:
// respawn first, then clear, leaves no row of a still-printing old session in the watchdog's
// CapturePane(pane, 50) window, while the new session's own output survives.
func TestRecyclePane_NoPriorSessionRowsInWatchdogWindow_Integration(t *testing.T) {
	name := "af-test-788-recycle-history"
	tx := copyMode788Session(t, name)
	const printer = `i=0; while :; do i=$((i+1)); echo PRIOR_$i; [ $((i % 200)) -eq 0 ] && sleep 0.01; done`

	for iter := 1; iter <= 5; iter++ {
		if err := tx.RespawnPane(name, printer); err != nil {
			t.Fatalf("iteration %d: RespawnPane(printer): %v", iter, err)
		}
		if !copyMode788WaitFor(t, 10*time.Second, func() bool { return copyMode788HistorySize(t, name) >= 100 }) {
			t.Fatalf("iteration %d: precondition: the printer never filled 100 history rows", iter)
		}
		before, err := tx.CapturePane(name, 50)
		if err != nil {
			t.Fatalf("iteration %d: CapturePane before recycle: %v", iter, err)
		}
		if !strings.Contains(before, "PRIOR_") {
			t.Fatalf("iteration %d: precondition: the watchdog window shows no PRIOR_ row before the recycle:\n%s", iter, before)
		}

		marker := fmt.Sprintf("NEW_SESSION_%d", iter)
		if err := tx.RespawnPane(name, "echo "+marker+"; exec sleep 300"); err != nil {
			t.Fatalf("iteration %d: RespawnPane(new session): %v", iter, err)
		}
		if err := tx.ClearHistory(name); err != nil {
			t.Fatalf("iteration %d: ClearHistory: %v", iter, err)
		}

		var window string
		if !copyMode788WaitFor(t, 5*time.Second, func() bool {
			window, _ = tx.CapturePane(name, 50)
			return strings.Contains(window, marker)
		}) {
			t.Fatalf("iteration %d: the new session's own output %s is missing from the window:\n%s", iter, marker, window)
		}
		if n := strings.Count(window, "PRIOR_"); n != 0 {
			t.Errorf("iteration %d: %d prior-session rows survive into the new session's CapturePane(pane, 50) window:\n%s", iter, n, window)
		}
	}
}
