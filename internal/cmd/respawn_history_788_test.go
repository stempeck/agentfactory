package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

func c788RespawnOpts(t *testing.T, mock *mockTmux) RespawnOptions {
	t.Helper()
	return RespawnOptions{
		FactoryRoot: t.TempDir(),
		AgentName:   "test-agent",
		AgentEntry:  config.AgentEntry{Type: "autonomous"},
		PaneID:      "%5",
		Tx:          mock,
	}
}

// c788StderrFromRespawn points os.Stderr at a file from the instant RespawnPane runs and returns a reader of
// that file. Wrap the respawn in captureStderr, which restores os.Stderr afterwards.
func c788StderrFromRespawn(t *testing.T, mock *mockTmux) func() string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stderr-after-respawn")
	mock.onRespawn = func() {
		f, err := os.Create(path)
		if err != nil {
			t.Fatalf("creating the post-respawn stderr file: %v", err)
		}
		t.Cleanup(func() { _ = f.Close() })
		os.Stderr = f
	}
	return func() string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading the post-respawn stderr: %v", err)
		}
		return string(data)
	}
}

// c788RecordLines decodes the K6 lines as raw JSON, so an assertion reads the key an operator reads
// rather than a Go field.
func c788RecordLines(t *testing.T, root string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".runtime", "recovery_log.jsonl"))
	if err != nil {
		t.Fatalf("reading recovery log: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("recovery log line is not JSON: %v (%q)", err, line)
		}
		out = append(out, e)
	}
	return out
}

func c788Count(calls []string, name string) int {
	n := 0
	for _, c := range calls {
		if c == name {
			n++
		}
	}
	return n
}

// TestRespawnSession_ClearsHistoryOnlyAfterTheOldProcessIsGone pins KR-5 (D5): history is cleared once the
// old process is gone, never before; a failed respawn keeps it; a failed clear is recorded but not fatal.
func TestRespawnSession_ClearsHistoryOnlyAfterTheOldProcessIsGone(t *testing.T) {
	t.Run("success_clears_after_respawn", func(t *testing.T) {
		mock := &mockTmux{}
		opts := c788RespawnOpts(t, mock)
		afterRespawn := c788StderrFromRespawn(t, mock)
		var err error
		captureStderr(t, func() { err = respawnSession(opts) })
		if err != nil {
			t.Fatalf("respawnSession: %v", err)
		}
		r := slices.Index(mock.calls, "RespawnPane")
		if r < 0 {
			t.Fatalf("RespawnPane never ran; tmux call order: %v", mock.calls)
		}
		// A clear before the respawn races the still-printing old process, whose rows then land in
		// the new session's scan window.
		if n := c788Count(mock.calls[:r], "ClearHistory"); n != 0 {
			t.Errorf("ClearHistory ran %d time(s) before RespawnPane; tmux call order: %v", n, mock.calls)
		}
		if n := c788Count(mock.calls[r+1:], "ClearHistory"); n != 1 {
			t.Errorf("ClearHistory ran %d time(s) after RespawnPane, want exactly 1; tmux call order: %v", n, mock.calls)
		}
		if !slices.Equal(mock.clearHistoryCalls, []string{"%5"}) {
			t.Errorf("ClearHistory targets = %v, want [%%5]", mock.clearHistoryCalls)
		}
		if got := afterRespawn(); got != "" {
			t.Errorf("stderr after RespawnPane = %q, want nothing", got)
		}
		lines := c788RecordLines(t, opts.FactoryRoot)
		if len(lines) != 1 {
			t.Fatalf("recovery log holds %d lines, want the 1 recycle", len(lines))
		}
		if v, has := lines[0]["clear_history_error"]; has {
			t.Errorf("a clear that succeeded left clear_history_error = %v on the record", v)
		}
	})

	t.Run("failed_respawn_keeps_history", func(t *testing.T) {
		sentinel := errors.New("c788 respawn-pane failed")
		mock := &mockTmux{respawnErr: sentinel}
		opts := c788RespawnOpts(t, mock)
		var err error
		captureStderr(t, func() { err = respawnSession(opts) })
		if !errors.Is(err, sentinel) {
			t.Fatalf("respawnSession = %v, want the respawn error %v unchanged", err, sentinel)
		}
		if len(mock.clearHistoryCalls) != 0 {
			t.Errorf("the old session is still the pane's current one, yet its history was cleared; tmux call order: %v", mock.calls)
		}
		lines := c788RecordLines(t, opts.FactoryRoot)
		if len(lines) != 1 {
			t.Fatalf("recovery log holds %d lines, want the 1 failed recycle", len(lines))
		}
		if v, has := lines[0]["clear_history_error"]; has {
			t.Errorf("a failed respawn never runs the clear, yet its record carries clear_history_error = %v", v)
		}
	})

	t.Run("failed_clear_is_recorded_and_respawn_still_succeeds", func(t *testing.T) {
		const clearErr = "c788 clear-history exploded"
		mock := &mockTmux{clearErr: errors.New(clearErr)}
		opts := c788RespawnOpts(t, mock)
		afterRespawn := c788StderrFromRespawn(t, mock)
		var err error
		captureStderr(t, func() { err = respawnSession(opts) })
		if err != nil {
			t.Errorf("a failed clear must not fail a respawn that succeeded; respawnSession = %v", err)
		}
		if len(mock.respawnPaneCalls) != 1 {
			t.Errorf("RespawnPane ran %d times, want 1", len(mock.respawnPaneCalls))
		}
		if got := afterRespawn(); got != "" {
			t.Errorf("stderr after RespawnPane = %q, want nothing: on the compact-handoff route that fd is a "+
				"socket to the claude the respawn just killed, and a write there SIGPIPEs af before the recycle "+
				"is recorded", got)
		}
		lines := c788RecordLines(t, opts.FactoryRoot)
		if len(lines) != 1 {
			t.Fatalf("recovery log holds %d lines, want the 1 recycle", len(lines))
		}
		if lines[0]["outcome"] != "respawned" {
			t.Errorf("outcome = %v, want respawned: the respawn happened, only the clear failed", lines[0]["outcome"])
		}
		if got, _ := lines[0]["clear_history_error"].(string); !strings.Contains(got, clearErr) {
			t.Errorf("clear_history_error = %q, want it to carry the clear error %q", got, clearErr)
		}
		if readBreakerState(t, opts.FactoryRoot, opts.AgentName).LastRecoveryAt == "" {
			t.Error("the fence did not arm, yet the respawn succeeded")
		}
	})
}

type c788CaptureRecorder struct{ captures []string }

func (f *c788CaptureRecorder) HasSession(string) (bool, error) { return true, nil }
func (f *c788CaptureRecorder) IsClaudeRunning(string) bool     { return true }
func (f *c788CaptureRecorder) CapturePane(sess string, lines int) (string, error) {
	f.captures = append(f.captures, fmt.Sprintf("CapturePane %s %d", sess, lines))
	return "working", nil
}
func (f *c788CaptureRecorder) CapturePaneJoined(sess string, lines int) (string, error) {
	f.captures = append(f.captures, fmt.Sprintf("CapturePaneJoined %s %d", sess, lines))
	return "working", nil
}

// TestWatchdog_CaptureDepthsUnchanged pins KR-5 / D5 (protective): the post-respawn clear is the fix, so
// the watchdog's needle and silence scans keep their 50-row history depth.
func TestWatchdog_CaptureDepthsUnchanged(t *testing.T) {
	root := t.TempDir()
	writeTestAgentsConfig(t, root, `{"agents":{"test-worker":{"type":"autonomous","description":"w"}}}`)
	rec := &c788CaptureRecorder{}
	orig := newWatchdogTmux
	newWatchdogTmux = func() watchdogTmux { return rec }
	t.Cleanup(func() { newWatchdogTmux = orig })

	pollAgents(&cobra.Command{}, root, map[string]struct{}{"test-worker": {}},
		map[string]*watchdogAgentState{}, map[string]int{}, 3)

	sess := session.SessionName("test-worker")
	want := []string{"CapturePane " + sess + " 50", "CapturePaneJoined " + sess + " 50"}
	if !slices.Equal(rec.captures, want) {
		t.Errorf("one poll tick captured %v, want %v", rec.captures, want)
	}
}

const (
	c788HistoryRows = 50
	c788GridRows    = 24
)

type c788Tick struct{ elapsed, bar, pct, used, cost, tok, daily, dailyTok string }

var c788Ticks = []c788Tick{
	{"1h 05m", "██░░░░░░░░", "18", "35k", "1.23", "12k", "4.56", "1.2M"},
	{"1h 06m", "███░░░░░░░", "25", "50k", "1.31", "13k", "9.01", "1.3M"},
	{"1h 07m", "████░░░░░░", "38", "76k", "1.40", "14k", "12.30", "1.5M"},
}

func c788StatuslineRows(tk c788Tick, mark string) []string {
	return []string{
		"  test-agent | Opus 5.5 · xhigh | /repo | main | +10 -2 | T " + tk.elapsed + mark,
		"  " + tk.bar + " " + tk.pct + "% (" + tk.used + "/200k) | $ " + tk.cost + " · " + tk.tok + " tok | D $ " + tk.daily + " · " + tk.dailyTok + " tok" + mark,
	}
}

// c788HistoryDepthCapture is what CapturePaneJoined(sess, 50) returns from a classic-renderer pane: 50
// history rows (with a stale statusline redraw that scrolled into them) above the 24-row grid.
// editedRow >= 0 changes that history row, standing in for genuine agent output.
func c788HistoryDepthCapture(tk c788Tick, mark string, editedRow int) string {
	var rows []string
	for i := 0; i < c788HistoryRows-2; i++ {
		row := fmt.Sprintf("agent output row %02d: go test ./internal/cmd/ ok", i)
		if i == editedRow {
			row = fmt.Sprintf("agent output row %02d: go test ./internal/session/ FAIL", i)
		}
		rows = append(rows, row)
		if i == 29 {
			rows = append(rows, c788StatuslineRows(tk, mark)...)
		}
	}
	for i := 0; i < c788GridRows-6; i++ {
		rows = append(rows, fmt.Sprintf("conversation row %02d: waiting for the next instruction", i))
	}
	rows = append(rows, "> ", "", "", "")
	rows = append(rows, c788StatuslineRows(tk, mark)...)
	return strings.Join(rows, "\n")
}

// TestCheckSilence_HistoryDepthCaptureStillTrips pins DNC-1 under KR-1/KR-5 (protective): with the classic
// renderer the silence capture spans history plus grid, and statusline-only churn there still trips.
func TestCheckSilence_HistoryDepthCaptureStillTrips(t *testing.T) {
	trips := func(t *testing.T, mark string, editLastTick int) bool {
		t.Helper()
		state := make(map[string]*watchdogAgentState)
		threshold := len(c788Ticks)
		var captures []string
		for i, tk := range c788Ticks {
			edit := -1
			if i == len(c788Ticks)-1 {
				edit = editLastTick
			}
			captures = append(captures, c788HistoryDepthCapture(tk, mark, edit))
		}
		for i, c := range captures {
			if n := strings.Count(c, "\n") + 1; n != c788HistoryRows+c788GridRows {
				t.Fatalf("capture %d has %d rows, want %d (50 history + 24 grid)", i, n, c788HistoryRows+c788GridRows)
			}
			for j := i + 1; j < len(captures); j++ {
				if captures[i] == captures[j] {
					t.Fatalf("captures %d and %d are identical; the test would pass vacuously", i, j)
				}
			}
		}
		var silent bool
		for i, c := range captures {
			silent = checkSilence("agent1", c, state, threshold)
			if i < threshold-1 && silent {
				t.Fatalf("poll %d: silent before the threshold", i)
			}
		}
		return silent
	}

	t.Run("sentinel_marked_statusline", func(t *testing.T) {
		if !trips(t, statuslineSentinel, -1) {
			t.Error("a 74-row capture changing only in sentinel-marked statusline rows must still trip silence")
		}
	})
	// D16: Claude's display hop strips the sentinel, so only the volatile-render mask stands between
	// statusline churn and a silence hash that never settles.
	t.Run("sentinel_eaten_by_display_hop", func(t *testing.T) {
		if !trips(t, "", -1) {
			t.Error("a 74-row capture changing only in unmarked volatile renders (elapsed, $, daily, context bar) must still trip silence")
		}
	})
	t.Run("history_row_change_is_activity", func(t *testing.T) {
		if trips(t, "", 7) {
			t.Error("a changed history row is genuine output and must not read as silence; the two legs above would pass vacuously")
		}
	})
}
