//go:build !integration

package tmux

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const copyMode788Pane = "%9"

// copyMode788FakeTmux puts a recording `tmux` first and alone on PATH. It answers the
// #{pane_in_mode} query with inMode and every capture-pane with the bypass dialog text, so each
// chokepoint walks its full path. TMUX/TMUX_TMPDIR are blanked so nothing can reach a real server.
// The returned client writes each delay it requests into the same log instead of sleeping, so a
// case reads its delays in order with its tmux calls without paying them.
func copyMode788FakeTmux(t *testing.T, inMode string) (func() [][]string, *Tmux) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "argv.log")
	tx := &Tmux{guard: false, sleep: func(d time.Duration) {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("sleep\x1f" + d.String() + "\x1f\n"); err != nil {
			t.Fatal(err)
		}
	}}
	script := "#!/bin/sh\n" +
		"printf '%s\\037' \"$@\" >> '" + log + "'\n" +
		"printf '\\n' >> '" + log + "'\n" +
		"case \"$1\" in\n" +
		"list-panes) printf '%s\\n' '" + inMode + "' ;;\n" +
		"capture-pane) printf '%s\\n' 'Bypass Permissions mode' ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	return func() [][]string {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var calls [][]string
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			calls = append(calls, strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f"))
		}
		return calls
	}, tx
}

// copyMode788Timeline keeps the calls whose order carries a chokepoint's timing: each requested
// delay and the payload, capture and keys it separates.
func copyMode788Timeline(calls [][]string) []string {
	var out []string
	for _, c := range calls {
		switch {
		case c[0] == "sleep":
			out = append(out, "sleep "+c[1])
		case c[0] == "capture-pane":
			out = append(out, "capture")
		case c[0] == "send-keys" && slices.Contains(c, "-l"):
			out = append(out, "payload")
		case c[0] == "send-keys" && (c[len(c)-1] == "Down" || c[len(c)-1] == "Enter"):
			out = append(out, c[len(c)-1])
		}
	}
	return out
}

func copyMode788Index(calls [][]string, want []string) int {
	return slices.IndexFunc(calls, func(c []string) bool { return slices.Equal(c, want) })
}

func copyMode788IsCancel(c []string) bool {
	return slices.Equal(c, []string{"send-keys", "-t", copyMode788Pane, "-X", "cancel"})
}

func copyMode788FirstPayload(calls [][]string) int {
	return slices.IndexFunc(calls, func(c []string) bool {
		return len(c) > 0 && c[0] == "send-keys" && !copyMode788IsCancel(c)
	})
}

func copyMode788AssertCancelBeforePayload(t *testing.T, calls [][]string) {
	t.Helper()
	query := copyMode788Index(calls, []string{"list-panes", "-t", copyMode788Pane, "-F", "#{pane_in_mode}"})
	cancel := slices.IndexFunc(calls, copyMode788IsCancel)
	payload := copyMode788FirstPayload(calls)
	switch {
	case payload < 0:
		t.Fatalf("no payload send-keys was issued: %q", calls)
	case query < 0 || cancel < 0:
		t.Errorf("the pane was in copy-mode but the chokepoint never left it (query at %d, cancel at %d) before sending %q: %q", query, cancel, calls[payload], calls)
	case !(query < cancel && cancel < payload):
		t.Errorf("want #{pane_in_mode} query < send-keys -X cancel < first payload, got %d < %d < %d: %q", query, cancel, payload, calls)
	}
}

// TestInjectionChokepoints_LeaveCopyModeBeforeSending pins KR-6 / D11: every injection chokepoint,
// SendKeysRaw included, leaves copy-mode before its first payload keystroke. It also pins each
// chokepoint's production delays and where they fall, which the unit tier records rather than pays.
func TestInjectionChokepoints_LeaveCopyModeBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		name     string
		send     func(tx *Tmux) error
		timeline []string
	}{
		{"SendKeys", func(tx *Tmux) error { return tx.SendKeys(copyMode788Pane, "echo hi") },
			[]string{"payload", "sleep 500ms", "Enter"}},
		{"SendKeysDebounced", func(tx *Tmux) error { return tx.SendKeysDebounced(copyMode788Pane, "echo hi", 0) },
			[]string{"payload", "Enter"}},
		{"SendKeysDelayed", func(tx *Tmux) error { return tx.SendKeysDelayed(copyMode788Pane, "echo hi", 0) },
			[]string{"sleep 0s", "payload", "sleep 500ms", "Enter"}},
		{"NudgeSession", func(tx *Tmux) error { return tx.NudgeSession(copyMode788Pane, "Run af prime") },
			[]string{"payload", "sleep 500ms", "Enter"}},
		{"SendNotificationBanner", func(tx *Tmux) error { return tx.SendNotificationBanner(copyMode788Pane, "manager", "hello") },
			[]string{"payload", "sleep 500ms", "Enter"}},
		{"SendKeysRaw", func(tx *Tmux) error { return tx.SendKeysRaw(copyMode788Pane, "C-c") },
			nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, tx := copyMode788FakeTmux(t, "1")
			if err := tc.send(tx); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			got := calls()
			copyMode788AssertCancelBeforePayload(t, got)
			if tl := copyMode788Timeline(got); !slices.Equal(tl, tc.timeline) {
				t.Errorf("%s timeline = %q, want the production delays in place %q", tc.name, tl, tc.timeline)
			}
		})
	}

	t.Run("AcceptBypassPermissionsWarning", func(t *testing.T) {
		calls, tx := copyMode788FakeTmux(t, "1")
		if err := tx.AcceptBypassPermissionsWarning(copyMode788Pane); err != nil {
			t.Fatalf("AcceptBypassPermissionsWarning: %v", err)
		}
		got := calls()
		copyMode788AssertCancelBeforePayload(t, got)
		want := []string{"sleep 5s", "capture", "Down", "sleep 200ms", "Enter"}
		if tl := copyMode788Timeline(got); !slices.Equal(tl, want) {
			t.Errorf("AcceptBypassPermissionsWarning timeline = %q, want the production delays in place %q", tl, want)
		}
		cancel := slices.IndexFunc(got, copyMode788IsCancel)
		capture := copyMode788Index(got, []string{"capture-pane", "-p", "-t", copyMode788Pane, "-S", "-30"})
		down := copyMode788Index(got, []string{"send-keys", "-t", copyMode788Pane, "Down"})
		enter := copyMode788Index(got, []string{"send-keys", "-t", copyMode788Pane, "Enter"})
		if capture < 0 || down < 0 || enter < 0 || !(cancel < capture && capture < down && down < enter) {
			t.Errorf("want cancel < capture-pane -S -30 < Down < Enter, got %d %d %d %d: %q", cancel, capture, down, enter, got)
		}
	})
}

// TestSendKeysRaw_LivePaneSendsNoCancel pins D11's strict no-op: on a live pane SendKeysRaw sends
// no cancel and still delivers its key exactly once.
func TestSendKeysRaw_LivePaneSendsNoCancel(t *testing.T) {
	calls, _ := copyMode788FakeTmux(t, "0")
	if err := (&Tmux{guard: false}).SendKeysRaw(copyMode788Pane, "C-c"); err != nil {
		t.Fatalf("SendKeysRaw: %v", err)
	}
	got := calls()
	if i := slices.IndexFunc(got, copyMode788IsCancel); i >= 0 {
		t.Errorf("a live pane must receive no `send-keys -X cancel`: %q", got)
	}
	interrupt := []string{"send-keys", "-t", copyMode788Pane, "C-c"}
	if n := len(slices.DeleteFunc(slices.Clone(got), func(c []string) bool { return !slices.Equal(c, interrupt) })); n != 1 {
		t.Errorf("send-keys -t %s C-c issued %d times, want exactly once: %q", copyMode788Pane, n, got)
	}
}

// TestSendKeysRaw_GuardPanicsBeforeAnyExec pins ADR-018 for KR-6: the guard still runs before
// the new copy-mode query, so a production target panics with zero real execs.
func TestSendKeysRaw_GuardPanicsBeforeAnyExec(t *testing.T) {
	ResetRealOpCounter()
	msg, panicked := capturePanic(func() { _ = NewTmux().SendKeysRaw("af-manager", "C-c") })
	if !panicked {
		t.Fatal(`SendKeysRaw("af-manager") did not panic under the default-build guard; guardOp("send-keys", target) must stay first`)
	}
	if !strings.Contains(msg, "send-keys") || !strings.Contains(msg, "af-manager") {
		t.Errorf("guard panic must name the op send-keys and the target af-manager:\n%s", msg)
	}
	if n := ProductionRealOpCount(); n != 0 {
		t.Errorf("production real-op count = %d, want 0", n)
	}
}

// TestNewSession_NoGeometryOverride is protective for the pane-width finding: af leaves pane
// geometry to tmux, so new-session carries no -x/-y.
func TestNewSession_NoGeometryOverride(t *testing.T) {
	calls, _ := copyMode788FakeTmux(t, "0")
	if err := (&Tmux{guard: false}).NewSession("af-test-788-geom", "/tmp/w"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	got := calls()
	i := slices.IndexFunc(got, func(c []string) bool { return len(c) > 0 && c[0] == "new-session" })
	if i < 0 {
		t.Fatalf("NewSession ran no new-session: %q", got)
	}
	if slices.Contains(got[i], "-x") || slices.Contains(got[i], "-y") {
		t.Errorf("new-session argv overrides pane geometry: %q", got[i])
	}
}

// TestNewTmux_PausesForReal is protective for production timing: only a client a test builds with its
// own sleeper skips the chokepoint delays.
func TestNewTmux_PausesForReal(t *testing.T) {
	const d = 30 * time.Millisecond
	start := time.Now()
	NewTmux().pause(d)
	if el := time.Since(start); el < d {
		t.Errorf("NewTmux().pause(%v) returned after %v: production clients would skip their delays", d, el)
	}
}
