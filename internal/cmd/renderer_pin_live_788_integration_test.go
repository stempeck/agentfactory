//go:build integration

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"
)

const (
	c788LiveAnswerLines = 120
	c788LiveRows        = 24
	c788LiveDeadline    = 30 * time.Second
	// The harness approves a custom key by its last 20 characters, so the key must be longer than that.
	c788LiveAPIKey     = "sk-ant-api03-af788livepin-0000000000000000000000000000"
	c788PinAssignment  = " CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN='1'"
	c788PinSegment     = c788PinAssignment + " CLAUDE_CODE_SESSION_KIND=''"
	c788LivePaneTarget = "p"
)

// c788TallTurnStub answers every streamed turn with an answer taller than the pane: a one-line turn
// never leaves the 24-row grid, so history stays 0 even when the pin holds.
func c788TallTurnStub(t *testing.T) *httptest.Server {
	t.Helper()
	var lines []string
	for i := 1; i <= c788LiveAnswerLines; i++ {
		lines = append(lines, fmt.Sprintf("probe line %03d", i))
	}
	answer := strings.Join(lines, "\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			serveHarnessProbe(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(body, &req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_probe","type":"message","role":"assistant","model":"claude-probe",` +
				`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,` +
				`"usage":{"input_tokens":1,"output_tokens":1}}`))
			return
		}
		sseStart(w)
		sseEvent(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		sseEvent(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": answer}})
		sseEvent(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		sseEnd(w, "end_turn")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// c788SeedHarnessConfig answers every first-run dialog in advance, so the pane reaches the REPL with
// no keystroke: a test that typed through dialogs would fail a harness bump on wording, not on the pin.
func c788SeedHarnessConfig(t *testing.T, configDir, cwd, statusLineCmd string) {
	t.Helper()
	claudeJSON, err := json.Marshal(map[string]any{
		"hasCompletedOnboarding":        true,
		"theme":                         "dark",
		"numStartups":                   5,
		"customApiKeyResponses":         map[string]any{"approved": []string{c788LiveAPIKey[len(c788LiveAPIKey)-20:]}, "rejected": []string{}},
		"bypassPermissionsModeAccepted": true,
		"projects":                      map[string]any{cwd: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"skipDangerousModePermissionPrompt": true}
	if statusLineCmd != "" {
		settings["statusLine"] = map[string]any{"type": "command", "command": statusLineCmd, "refreshInterval": 30}
	}
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{".claude.json": claudeJSON, "settings.json": settingsJSON} {
		if err := os.WriteFile(filepath.Join(configDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type c788LivePane struct {
	t    *testing.T
	sock string
}

func (p c788LivePane) tmux(args ...string) (string, error) {
	out, err := exec.Command("tmux", append([]string{"-L", p.sock, "-f", os.DevNull}, args...)...).CombinedOutput()
	return strings.TrimRight(string(out), "\n"), err
}

func (p c788LivePane) format(f string) string {
	out, _ := p.tmux("display-message", "-p", "-t", c788LivePaneTarget, f)
	return out
}

func (p c788LivePane) capture(args ...string) string {
	out, _ := p.tmux(append([]string{"capture-pane", "-p", "-t", c788LivePaneTarget}, args...)...)
	return out
}

func (p c788LivePane) historySize() int {
	n, _ := strconv.Atoi(p.format("#{history_size}"))
	return n
}

func (p c788LivePane) state() string {
	return fmt.Sprintf("alternate_on=%s history_size=%s pane_dead=%s; screen:\n%s",
		p.format("#{alternate_on}"), p.format("#{history_size}"), p.format("#{pane_dead}"), p.capture())
}

func (p c788LivePane) waitFor(within time.Duration, what string, cond func() bool) {
	p.t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			p.t.Fatalf("waited %v for %s; %s", within, what, p.state())
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// c788StartLivePane runs the launch line the way a recycle does: respawn-pane -k into an 80×24 pane,
// on a private server so neither the runner's tmux config nor another test's global options can decide
// the screen mode. The pane starts silent so the history it reports is the harness's alone.
func c788StartLivePane(t *testing.T, stubURL, line, statusLineCmd string) c788LivePane {
	t.Helper()
	scratch, err := os.MkdirTemp("", "af788pin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	cwd := filepath.Join(scratch, "proj")
	for _, dir := range []string{filepath.Join(scratch, "home", ".claude"), filepath.Join(scratch, "tmp"), cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	c788SeedHarnessConfig(t, filepath.Join(scratch, "home", ".claude"), cwd, statusLineCmd)
	lineFile := filepath.Join(scratch, "launch.line")
	if err := os.WriteFile(lineFile, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := c788LivePane{t: t, sock: "af-test-788pin-" + hashName(t.Name())}
	_, _ = p.tmux("kill-server")
	if out, err := p.tmux("new-session", "-d", "-s", c788LivePaneTarget, "-x", "80", "-y", strconv.Itoa(c788LiveRows),
		"-c", cwd, "sleep 600"); err != nil {
		t.Fatalf("tmux new-session: %v\n%s", err, out)
	}
	t.Cleanup(func() { c788KillLiveServer(p) })
	if out, err := p.tmux("set-option", "-t", c788LivePaneTarget, "remain-on-exit", "on"); err != nil {
		t.Fatalf("tmux set-option remain-on-exit: %v\n%s", err, out)
	}
	term, err := p.tmux("show-options", "-gv", "default-terminal")
	if err != nil || term == "" {
		t.Fatalf("reading the server's default-terminal: %v %q", err, term)
	}

	env := harnessProbeEnv(nil, scratch, stubURL)
	for i, kv := range env {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") {
			env[i] = "ANTHROPIC_API_KEY=" + c788LiveAPIKey
		}
	}
	paneCmd := []string{"env", "-i", shellQuote("TERM=" + term)}
	for _, kv := range env {
		paneCmd = append(paneCmd, shellQuote(kv))
	}
	paneCmd = append(paneCmd, "/bin/sh", shellQuote(lineFile))
	if out, err := p.tmux("respawn-pane", "-k", "-t", c788LivePaneTarget, "-c", cwd, strings.Join(paneCmd, " ")); err != nil {
		t.Fatalf("tmux respawn-pane: %v\n%s", err, out)
	}
	return p
}

// c788KillLiveServer waits for the harness to exit, so no claude outlives its test and keeps writing
// into a scratch dir that is being removed.
func c788KillLiveServer(p c788LivePane) {
	pid, _ := strconv.Atoi(p.format("#{pane_pid}"))
	_, _ = p.tmux("kill-server")
	if pid <= 0 {
		return
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
	}
}

// c788StatuslineHead is af's real statusline render for the longest admissible agent name.
func c788StatuslineHead(t *testing.T, dir string) string {
	t.Helper()
	root := enabledFactory(t)
	waRoster(t, root, "manager", name64788)
	render := filepath.Join(dir, "statusline.render")
	if err := os.WriteFile(render, []byte(render788(t, root, maximalPayload788(t), name64788, time.Now())), 0o600); err != nil {
		t.Fatal(err)
	}
	return "cat >/dev/null; cat " + shellQuote(render)
}

// c788WithoutFormatChars drops the render's zero-width watchdog sentinel and needle-defusing U+200B,
// which an operator never sees, so a row is compared on its visible text.
func c788WithoutFormatChars(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// TestRendererPin_LiveHarnessKeepsTheClassicScreen_Integration pins what the pinned harness DOES with
// the launch line's renderer pin, which every other #788 test reads only as text: a harness bump that
// reorders its renderer decision fails here instead of turning every pane back into a 24-row screen.
func TestRendererPin_LiveHarnessKeepsTheClassicScreen_Integration(t *testing.T) {
	claude := liveClaudeBinary(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		if afRequireLiveClaude {
			t.Fatalf("%s=1 but tmux is not on PATH; the live renderer pin cannot be measured", liveProbeRequireEnv)
		}
		t.Skip("tmux not available")
	}
	if out, err := exec.Command(claude, "--version").CombinedOutput(); err == nil {
		t.Logf("harness: %s", strings.TrimSpace(string(out)))
	}
	launch := newK14Fixture(t).respawn(t, false)
	if launch.err != nil {
		t.Fatalf("the respawn produced no launch line: %v\n%s", launch.err, launch.output)
	}
	if strings.Count(launch.line, c788PinAssignment) != 1 || !strings.Contains(launch.line, c788PinSegment) {
		t.Fatalf("the production launch line does not carry the renderer pin exactly once: %s", launch.line)
	}
	stub := c788TallTurnStub(t)

	t.Run("pinned", func(t *testing.T) {
		p := c788StartLivePane(t, stub.URL, launch.line, c788StatuslineHead(t, t.TempDir()))
		last := fmt.Sprintf("probe line %03d", c788LiveAnswerLines)
		p.waitFor(c788LiveDeadline, "the harness to render the stub's turn (a first-run dialog or a failed launch blocks it)",
			func() bool { return strings.Contains(p.capture("-S", "-"), last) })
		prev, stable := -1, 0
		p.waitFor(5*time.Second, "history_size to settle", func() bool {
			if n := p.historySize(); n == prev {
				stable++
			} else {
				prev, stable = n, 0
			}
			return stable >= 3
		})
		if p.format("#{pane_dead}") != "0" {
			t.Fatalf("the harness exited, so its screen mode can no longer be read; %s", p.state())
		}
		if alt := p.format("#{alternate_on}"); alt != "0" {
			t.Errorf("#{alternate_on} = %q with the pin, want \"0\": the harness took the alternate screen; %s", alt, p.state())
		}
		if h, want := p.historySize(), c788LiveAnswerLines-c788LiveRows; h < want {
			t.Errorf("#{history_size} = %d after a %d-line turn on a %d-row pane, want at least %d; %s",
				h, c788LiveAnswerLines, c788LiveRows, want, p.state())
		}
		if !strings.Contains(p.capture("-S", "-", "-E", "-1"), "probe line 001") {
			t.Errorf("the turn's first line is not in the pane's scrollback; %s", p.state())
		}

		head := name64788 + " | "
		leads := func() bool {
			for _, row := range strings.Split(p.capture(), "\n") {
				if strings.HasPrefix(strings.TrimLeft(c788WithoutFormatChars(row), " "), head) {
					return true
				}
			}
			return false
		}
		for deadline := time.Now().Add(5 * time.Second); !leads() && time.Now().Before(deadline); {
			time.Sleep(250 * time.Millisecond)
		}
		if !leads() {
			t.Errorf("no statusline row begins with the agent name and separator %q; %s", head, p.state())
		}
	})

	t.Run("control_without_pin", func(t *testing.T) {
		p := c788StartLivePane(t, stub.URL, strings.Replace(launch.line, c788PinAssignment, "", 1), "")
		p.waitFor(c788LiveDeadline, "the harness to take the alternate screen without the pin. If it never does, the "+
			"pinned leg's alternate_on=0 is no evidence that the pin works: check whether the pin is still needed",
			func() bool { return p.format("#{pane_dead}") == "0" && p.format("#{alternate_on}") == "1" })
	})
}
