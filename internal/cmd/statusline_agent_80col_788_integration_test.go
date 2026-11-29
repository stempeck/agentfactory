//go:build integration

package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/tmux"
)

// TestStatuslinePaneAgentLeads80ColumnRow_Integration pins KR-3 on a real 80-column grid: the
// coloured, maximal, alarm-laden render wraps at the pane edge, and its first physical row still
// begins with the full agent name and separator.
func TestStatuslinePaneAgentLeads80ColumnRow_Integration(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	t.Setenv(noColorKey, "")
	root := enabledFactory(t)
	waRoster(t, root, "manager", name64788)
	x := newWaFixture()
	for _, a := range alarm788All {
		plantAlarm788(t, root, x, a)
	}
	if raised, _ := recoveryAlarms(root, x.now); len(raised) != len(alarm788All) {
		t.Fatalf("the fixture raised %d alarms, want %d: %+v", len(raised), len(alarm788All), raised)
	}

	out := render788(t, root, maximalPayload788(t), name64788, x.now)
	if !strings.ContainsRune(out, 0x1b) {
		t.Fatalf("colour is not on; the pane would not see the coloured bytes this test is about: %q", out)
	}
	if n := len([]rune(firstLine788(sgr788.ReplaceAllString(out, "")))); n <= 80 {
		t.Fatalf("line 1 is %d runes; it does not wrap at 80 columns and the row assertion would be vacuous", n)
	}

	const ready = "END788"
	captured := capturePaneAt80(t, "af-test-"+hashName(t.Name()), out+ready+"\n", ready)

	var row string
	for _, r := range strings.Split(captured, "\n") {
		if strings.TrimSpace(r) != "" {
			row = r
			break
		}
	}
	if !strings.HasPrefix(row, name64788+" | ") {
		t.Errorf("the first 80-column row does not begin with the full agent name and separator:\n row: %q\ncaptured: %q", row, captured)
	}
}

// capturePaneAt80 is capturePaneRoundTrip on the factory's real pane geometry, read back as physical
// rows (no -J) so a wrapped line 1 shows exactly what the first 80 columns hold.
func capturePaneAt80(t *testing.T, session, content, readyMarker string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "pane.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write pane content: %v", err)
	}

	killStaleTmuxSession(t, session)
	if out, err := exec.Command("tmux", "new-session", "-d", "-s", session,
		"-x", "80", "-y", "24", "cat "+path+"; sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session %s: %s\n%s", session, err, out)
	}
	t.Cleanup(func() { exec.Command("tmux", "kill-session", "-t", session).Run() })

	tx := tmux.NewTmux()
	var captured string
	for i := 0; i < 25; i++ {
		out, err := tx.CapturePane(session, 50)
		if err == nil {
			captured = out
			if strings.Contains(captured, readyMarker) {
				return captured
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("pane content never appeared in %s within 5s (marker %q); last capture=%q", session, readyMarker, captured)
	return ""
}
