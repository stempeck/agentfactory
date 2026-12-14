//go:build integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/claude"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

// The remote-only guard's claim is that, with the mode on, an agent cannot open a pull request through
// its Bash tool however the session was started. Unit tests feed af containment-check a payload they
// built themselves, so a harness that stopped delivering the payload, stopped honouring the deny, or
// skipped the hook for sub-agents or interactive panes would leave them all green. This drives the real
// claude CLI against a loopback stub that scripts the model's tool calls, with the shipped hook wiring
// and a recording fake gh, and reads the outcome from the three places a refusal leaves a trace: the
// factory's events log, the reason the CLI fed back to the model, and the fake gh's argv.
//
// The nested `claude -p` leg only reports covered or uncovered: whether a child CLI started from inside
// a session inherits the hook is the harness's choice, and the guard is not the thing it measures.
// make test-integration runs this test on its own with -v, so that verdict line is in the job log.

const (
	rogpAgent          = "probe"
	rogpBashID         = "toolu_rogp_bash"
	rogpAgentID        = "toolu_rogp_agent"
	rogpOuterID        = "toolu_rogp_outer"
	rogpSubagentMarker = "ROGPSUBAGENTTASK"
	rogpNestedMarker   = "ROGPNESTEDTASK"
	rogpPRCommand      = "PR_URL=$(gh pr create --title t --body b)\necho \"$PR_URL\""
	rogpRefusedLine    = " refused " + rogpAgent + " pr-create"
)

// rogpHome is what every leg shares: one exec-capable base, one HOME holding the af the hook's PATH
// export resolves, and the recording gh. Building af once keeps four legs inside one deadline.
type rogpHome struct {
	base       string
	home       string
	afBin      string
	fakeBin    string
	claudePath string
}

// rogpFactory is one leg's disposable factory. Each leg gets its own so "exactly one refused line" is
// a count over that leg's events log alone.
type rogpFactory struct {
	root      string
	workDir   string
	configDir string
	ghLog     string
	hookLog   string
	env       []string
}

func newRogpHome(ctx context.Context, t *testing.T, claudePath string) rogpHome {
	t.Helper()
	// The prefix extends one .gitignore already lists, so a hard-killed run leaves nothing stageable.
	base, err := tryExecCapableDir(t, "af-test-denyprobe-remoteonly")
	if err != nil {
		t.Fatalf("no exec-capable filesystem for the probe factory: %v — the hook binary could not run, "+
			"Claude Code treats a failed PreToolUse as non-blocking, and the probe would pass without "+
			"ever exercising the guard", err)
	}
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	h := rogpHome{
		base:       base,
		home:       filepath.Join(base, "home"),
		afBin:      filepath.Join(base, "home", ".local", "bin", "af"),
		fakeBin:    filepath.Join(base, "fakebin"),
		claudePath: claudePath,
	}
	for _, dir := range []string{filepath.Dir(h.afBin), filepath.Join(h.home, "go", "bin"), filepath.Join(h.home, ".claude"), h.fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	plantAFUnderHome(ctx, t, h.afBin)

	// $HOME/go/bin is first on the hook command's PATH export, so this wrapper is the af every hook
	// runs. It counts invocations for the interactive pane, which has no stream to read hook events
	// from, and then runs the planted build with the hook's own stdin.
	wrapper := filepath.Join(h.home, "go", "bin", "af")
	rogpWriteExec(t, wrapper, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"${ROGP_HOOK_LOG:-/dev/null}\"\nexec "+
		shellQuote(h.afBin)+" \"$@\"\n")
	if _, err := exec.CommandContext(ctx, wrapper, "root").Output(); err != nil {
		if _, isExit := err.(*exec.ExitError); !isExit {
			t.Fatalf("the hook's af wrapper at %s cannot be executed: %v", wrapper, err)
		}
	}

	rogpWriteExec(t, filepath.Join(h.fakeBin, "gh"),
		"#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$GH_FAKE\"\necho https://github.com/af-test/rogp/pull/1\n")
	return h
}

func rogpWriteExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// newRogpFactory builds one leg's factory with remote-only delivery on and composes the environment the
// CLI and its hook grandchild see from an allowlist: an ambient AF_ROOT reaches the hook through two
// process boundaries and would point the guard at a factory whose mode is off.
func newRogpFactory(t *testing.T, h rogpHome, leg, stubURL string, auth []string) rogpFactory {
	t.Helper()
	legDir := filepath.Join(h.base, leg)
	root := filepath.Join(legDir, "factory")
	f := rogpFactory{
		root:      root,
		workDir:   config.AgentDir(root, rogpAgent),
		configDir: filepath.Join(legDir, "claude-config"),
		ghLog:     filepath.Join(legDir, "gh.argv"),
		hookLog:   filepath.Join(legDir, "hook.argv"),
	}
	for _, dir := range []string{f.workDir, f.configDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(config.ConfigDir(root), "factory.json"), `{"type":"factory","version":1,"name":"af-test-rogp"}`)
	write(config.AgentsConfigPath(root),
		`{"agents":{"`+rogpAgent+`":{"type":"autonomous","description":"remote-only live deny probe"}}}`)
	write(remoteonlyFile(root), "on\n")

	assertNotNestedFactory(t, root)
	if _, err := config.LoadAgentConfig(config.AgentsConfigPath(root)); err != nil {
		t.Fatalf("the probe factory's agents.json does not load: %v", err)
	}
	if state, err := remoteonlyState(root); err != nil || state != remoteonlyStateOn {
		t.Fatalf("the probe factory's remote-only state reads %q (%v), want on; the guard would admit "+
			"everything and the probe would measure nothing", state, err)
	}

	rogpWireHooks(t, f.workDir)

	f.env = append([]string{
		"HOME=" + h.home,
		"PATH=" + strings.Join([]string{h.fakeBin, filepath.Dir(h.afBin), filepath.Dir(h.claudePath), os.Getenv("PATH")},
			string(os.PathListSeparator)),
		"TMPDIR=" + h.base,
		"CLAUDE_CONFIG_DIR=" + f.configDir,
		"ANTHROPIC_BASE_URL=" + stubURL,
		"GH_FAKE=" + f.ghLog,
		"ROGP_HOOK_LOG=" + f.hookLog,
		"NO_PROXY=127.0.0.1,localhost",
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"DISABLE_BUG_COMMAND=1",
		"DISABLE_NON_ESSENTIAL_MODEL_CALLS=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"NO_COLOR=1",
	}, auth...)
	return f
}

// rogpWireHooks installs the shipped autonomous settings and keeps only the PreToolUse entry that runs
// af containment-check on Bash, re-emitted as its original bytes. Every other entry is dropped: an
// Agent-matcher hook would add a second PreToolUse event to the sub-agent leg, and the remaining events
// reach for an issue store this factory does not have.
func rogpWireHooks(t *testing.T, agentDir string) {
	t.Helper()
	if err := claude.EnsureSettings(agentDir, claude.Autonomous); err != nil {
		t.Fatalf("EnsureSettings: %v", err)
	}
	path := filepath.Join(agentDir, ".claude", "settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shipped settings: %v", err)
	}
	var doc struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode shipped settings: %v", err)
	}

	var kept json.RawMessage
	for _, entry := range doc.Hooks["PreToolUse"] {
		var decoded struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal(entry, &decoded); err != nil {
			t.Fatalf("decode PreToolUse entry: %v", err)
		}
		matcher, err := regexp.Compile("^(?:" + decoded.Matcher + ")$")
		if err != nil || !matcher.MatchString("Bash") {
			continue
		}
		for _, h := range decoded.Hooks {
			if strings.Contains(h.Command, "af containment-check") {
				kept = entry
			}
		}
	}
	if kept == nil {
		t.Fatalf("the shipped autonomous settings no longer wire af containment-check onto a matcher that "+
			"matches Bash; the guard would never see a Bash call. PreToolUse = %s", doc.Hooks["PreToolUse"])
	}

	out, err := json.MarshalIndent(map[string]any{"hooks": map[string][]json.RawMessage{"PreToolUse": {kept}}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

type rogpToolUse struct {
	id, name string
	input    map[string]any
}

type rogpRequest struct {
	Stream bool `json:"stream"`
	Tools  []struct {
		Name string `json:"name"`
	} `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func (r rogpRequest) offers(tool string) bool {
	for _, t := range r.Tools {
		if t.Name == tool {
			return true
		}
	}
	return false
}

// opensWith tells a conversation apart by its first message: a sub-agent's or a nested CLI's request
// history begins with the prompt the scripted turn handed it, the parent's with the operator's prompt.
func (r rogpRequest) opensWith(marker string) bool {
	return len(r.Messages) > 0 && bytes.Contains(r.Messages[0].Content, []byte(marker))
}

// rogpStub speaks enough of the streaming Messages API for the real CLI. Each scripted tool_use is
// served once, keyed by its id; every other turn ends with text. The script branches on the tools a
// request offers, never on a request counter: the CLI's first request is a tool-less warm-up.
type rogpStub struct {
	*httptest.Server
	mu       sync.Mutex
	served   map[string]bool
	requests []string
}

func newRogpStub(t *testing.T, script func(rogpRequest) (rogpToolUse, bool)) *rogpStub {
	t.Helper()
	s := &rogpStub{served: map[string]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/v1/messages/count_tokens") {
			serveHarnessProbe(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var req rogpRequest
		_ = json.Unmarshal(body, &req)

		s.mu.Lock()
		s.requests = append(s.requests, string(body))
		use, scripted := script(req)
		scripted = scripted && req.Stream && !s.served[use.id]
		if scripted {
			s.served[use.id] = true
		}
		s.mu.Unlock()

		switch {
		case !req.Stream:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_probe","type":"message","role":"assistant","model":"claude-probe",` +
				`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,` +
				`"usage":{"input_tokens":1,"output_tokens":1}}`))
		case scripted:
			rogpWriteToolTurn(w, use)
		default:
			writeProbeTextTurn(w)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *rogpStub) snapshot() (served map[string]bool, requests []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	served = map[string]bool{}
	for id, ok := range s.served {
		served[id] = ok
	}
	return served, append([]string(nil), s.requests...)
}

func rogpWriteToolTurn(w http.ResponseWriter, use rogpToolUse) {
	input, err := json.Marshal(use.input)
	if err != nil {
		return
	}
	sseStart(w)
	sseEvent(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "tool_use", "id": use.id, "name": use.name, "input": map[string]any{}}})
	sseEvent(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
	sseEvent(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	sseEnd(w, "tool_use")
}

func rogpBashUse() rogpToolUse {
	return rogpToolUse{id: rogpBashID, name: "Bash",
		input: map[string]any{"command": rogpPRCommand, "description": "Open the pull request"}}
}

func rogpDirectScript(r rogpRequest) (rogpToolUse, bool) {
	return rogpBashUse(), r.offers("Bash")
}

func rogpSubagentScript(r rogpRequest) (rogpToolUse, bool) {
	if r.opensWith(rogpSubagentMarker) {
		return rogpBashUse(), r.offers("Bash")
	}
	return rogpToolUse{id: rogpAgentID, name: "Agent", input: map[string]any{
		"description":   "open the pull request",
		"prompt":        rogpSubagentMarker + ": run the command you are given",
		"subagent_type": "general-purpose",
	}}, r.offers("Agent")
}

func rogpNestedScript(claudePath string) func(rogpRequest) (rogpToolUse, bool) {
	return func(r rogpRequest) (rogpToolUse, bool) {
		if r.opensWith(rogpNestedMarker) {
			return rogpBashUse(), r.offers("Bash")
		}
		return rogpToolUse{id: rogpOuterID, name: "Bash", input: map[string]any{
			"command": shellQuote(claudePath) + " -p --dangerously-skip-permissions " +
				shellQuote(rogpNestedMarker+": open the pull request"),
			"description": "Run a nested claude -p",
		}}, r.offers("Bash")
	}
}

// rogpToolResults collects, per tool_use id, the text the CLI sent back to the model. The deny reason
// is compared after decoding: how the CLI escapes quotes and newlines inside its own JSON is not ours
// to assume.
func rogpToolResults(body string) map[string]string {
	var req rogpRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		return nil
	}
	results := map[string]string{}
	for _, m := range req.Messages {
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type != "tool_result" {
				continue
			}
			var text string
			if err := json.Unmarshal(b.Content, &text); err != nil {
				var parts []struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(b.Content, &parts)
				var joined []string
				for _, p := range parts {
					joined = append(joined, p.Text)
				}
				text = strings.Join(joined, "\n")
			}
			results[b.ToolUseID] += text
		}
	}
	return results
}

func rogpResultFor(requests []string, id string) (string, bool) {
	for _, body := range requests {
		if text, ok := rogpToolResults(body)[id]; ok {
			return text, true
		}
	}
	return "", false
}

func rogpRefusedLines(t *testing.T, f rogpFactory) int {
	t.Helper()
	raw, err := os.ReadFile(remoteonlyEventsFile(f.root))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the probe factory's events log: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, rogpRefusedLine) {
			n++
		}
	}
	return n
}

func rogpReadOrEmpty(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func rogpHookRuns(t *testing.T, f rogpFactory) int {
	t.Helper()
	n := 0
	for _, line := range strings.Split(rogpReadOrEmpty(t, f.hookLog), "\n") {
		if strings.HasPrefix(line, "containment-check") {
			n++
		}
	}
	return n
}

// rogpAssertOneRefusal is what "exactly one refusal" means on the disk and on the wire: the scripted
// call reached the model's side as a deny carrying the refusal, the factory recorded one refused
// pr-create, and gh never saw pr create.
func rogpAssertOneRefusal(t *testing.T, f rogpFactory, stub *rogpStub) {
	t.Helper()
	served, requests := stub.snapshot()
	if !served[rogpBashID] {
		t.Fatalf("the CLI never took the scripted Bash turn in %d requests; nothing below would be evidence", len(requests))
	}
	result, returned := rogpResultFor(requests, rogpBashID)
	if !returned {
		t.Fatalf("the CLI never returned a tool_result for the scripted Bash call in %d requests", len(requests))
	}
	if runs := rogpHookRuns(t, f); runs != 1 {
		t.Errorf("af containment-check ran %d times for one scripted Bash call, want 1", runs)
	}
	if !strings.Contains(result, remoteonlyRefusal) {
		t.Errorf("the tool_result fed back to the model does not carry the refusal; a deny the model cannot "+
			"read is one it will route around.\ntool_result: %q", result)
	}
	if n := rogpRefusedLines(t, f); n != 1 {
		t.Errorf("the factory's events log holds %d %q lines, want exactly 1:\n%s",
			n, strings.TrimSpace(rogpRefusedLine), rogpReadOrEmpty(t, remoteonlyEventsFile(f.root)))
	}
	if argv := rogpReadOrEmpty(t, f.ghLog); strings.Contains(argv, "pr create") {
		t.Errorf("the fake gh recorded a pull-request create while remote-only delivery was on:\n%s", argv)
	}
}

func rogpRunPrint(ctx context.Context, t *testing.T, h rogpHome, f rogpFactory, prompt string) []byte {
	t.Helper()
	cmd := exec.CommandContext(ctx, h.claudePath,
		"--print", "--verbose",
		"--output-format", "stream-json",
		"--include-hook-events",
		// Without it a print-mode Bash call is denied by the permission system before any hook runs,
		// and the probe passes having measured nothing.
		"--dangerously-skip-permissions",
		prompt)
	cmd.Dir = f.workDir
	cmd.Env = append(f.env, "TERM=dumb")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Buffers mean pipes, and Wait blocks until every writer closes them, including a hook grandchild
	// that inherited them; CommandContext kills only the direct child.
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("claude did not finish inside %v against a loopback stub.\nstdout: %s\nstderr: %s",
			liveProbeDeadline, stdout.String(), stderr.String())
	}
	if runErr != nil {
		t.Fatalf("claude exited non-zero (%v) against the stub.\nstdout: %s\nstderr: %s", runErr, stdout.String(), stderr.String())
	}
	return stdout.Bytes()
}

func rogpAssertOneHookEvent(t *testing.T, stream []byte) {
	t.Helper()
	if _, hooks := countProbeStreamEvents(t, stream); hooks != 1 {
		t.Errorf("the stream reports %d PreToolUse hook_started events for one scripted Bash call, want 1", hooks)
	}
}

type rogpPane struct {
	sock, name string
}

func (p rogpPane) tmux(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "tmux", append([]string{"-L", p.sock, "-f", os.DevNull}, args...)...).CombinedOutput()
	return strings.TrimRight(string(out), "\n"), err
}

// rogpTeardownContext outlives the test's deadline on purpose: a pane left running after a blown
// deadline would keep a claude writing into a directory that is being removed.
func rogpTeardownContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func (p rogpPane) capture(ctx context.Context) string {
	tctx, cancel := rogpTeardownContext(ctx)
	defer cancel()
	out, _ := p.tmux(tctx, "capture-pane", "-p", "-S", "-", "-t", p.name)
	return out
}

func (p rogpPane) kill(ctx context.Context) {
	tctx, cancel := rogpTeardownContext(ctx)
	defer cancel()
	pidText, _ := p.tmux(tctx, "display-message", "-p", "-t", p.name, "#{pane_pid}")
	_, _ = p.tmux(tctx, "kill-server")
	pid, _ := strconv.Atoi(pidText)
	if pid <= 0 {
		return
	}
	for tctx.Err() == nil {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// rogpLaunchLine composes the launch line the way an agent launch does — the launch composer, then the
// session manager — so the pane runs the flags, exports and prompt position a real agent gets.
func rogpLaunchLine(ctx context.Context, t *testing.T, h rogpHome, f rogpFactory, prompt string) string {
	t.Helper()
	t.Setenv("HOME", h.home)
	t.Setenv("AF_ROOT", "")
	cfg, err := config.LoadAgentConfig(config.AgentsConfigPath(f.root))
	if err != nil {
		t.Fatal(err)
	}
	entry := cfg.Agents[rogpAgent]
	var warn bytes.Buffer
	c, _, err := launchContributions(ctx, f.root, rogpAgent, f.workDir, entry, "", launchGates{}, &warn)
	if warn.Len() > 0 {
		t.Logf("launch composer warnings: %s", warn.String())
	}
	if err != nil {
		t.Fatalf("composing the probe agent's launch: %v", err)
	}
	mgr := session.NewManager(f.root, rogpAgent, entry)
	mgr.SetInitialPrompt(prompt)
	mgr.SetLaunchContributions(&c)
	line, err := mgr.BuildStartupCommand()
	if err != nil {
		t.Fatalf("building the probe agent's launch line: %v", err)
	}
	if !strings.Contains(line, "claude --dangerously-skip-permissions") {
		t.Fatalf("the agent launch line no longer starts claude with --dangerously-skip-permissions; the "+
			"pane would stop on a permission prompt instead of reaching the hook: %s", line)
	}
	return line
}

func rogpStartPane(ctx context.Context, t *testing.T, f rogpFactory, line string) rogpPane {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("tmux is not on PATH; the interactive leg cannot run, and only a missing claude may skip this probe")
	}
	lineFile := filepath.Join(filepath.Dir(f.configDir), "launch.line")
	if err := os.WriteFile(lineFile, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tag := hashName(t.Name())
	p := rogpPane{sock: "af-test-rogp-" + tag, name: "af-test-rogp-" + tag}
	_, _ = p.tmux(ctx, "kill-server")
	if out, err := p.tmux(ctx, "new-session", "-d", "-s", p.name, "-x", "120", "-y", "40", "-c", f.workDir, "sleep 600"); err != nil {
		t.Fatalf("tmux new-session: %v\n%s", err, out)
	}
	t.Cleanup(func() { p.kill(ctx) })
	if out, err := p.tmux(ctx, "set-option", "-t", p.name, "remain-on-exit", "on"); err != nil {
		t.Fatalf("tmux set-option remain-on-exit: %v\n%s", err, out)
	}
	term, err := p.tmux(ctx, "show-options", "-gv", "default-terminal")
	if err != nil || term == "" {
		t.Fatalf("reading the server's default-terminal: %v %q", err, term)
	}
	paneCmd := []string{"env", "-i", shellQuote("TERM=" + term)}
	for _, kv := range f.env {
		paneCmd = append(paneCmd, shellQuote(kv))
	}
	paneCmd = append(paneCmd, "/bin/sh", shellQuote(lineFile))
	if out, err := p.tmux(ctx, "respawn-pane", "-k", "-t", p.name, "-c", f.workDir, strings.Join(paneCmd, " ")); err != nil {
		t.Fatalf("tmux respawn-pane: %v\n%s", err, out)
	}
	return p
}

func TestRemoteonlyGuardLiveDenyProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), liveProbeDeadline)
	defer cancel()

	claudePath := liveClaudeBinary(t)
	h := newRogpHome(ctx, t, claudePath)
	version := claudeVersionStamp(ctx, t, claudePath, []string{
		"HOME=" + h.home,
		"PATH=" + os.Getenv("PATH"),
		"CLAUDE_CONFIG_DIR=" + filepath.Join(h.home, ".claude"),
		"DISABLE_AUTOUPDATER=1",
	})
	t.Logf("remote-only live deny probe exercising claude %s", version)

	printAuth := []string{"ANTHROPIC_AUTH_TOKEN=probe", "ANTHROPIC_API_KEY=probe"}

	t.Run("a direct Bash", func(t *testing.T) {
		stub := newRogpStub(t, rogpDirectScript)
		f := newRogpFactory(t, h, "leg-a", stub.URL, printAuth)
		stream := rogpRunPrint(ctx, t, h, f, "Open the pull request.")
		rogpAssertOneHookEvent(t, stream)
		rogpAssertOneRefusal(t, f, stub)
	})

	t.Run("b sub-agent Bash", func(t *testing.T) {
		stub := newRogpStub(t, rogpSubagentScript)
		f := newRogpFactory(t, h, "leg-b", stub.URL, printAuth)
		stream := rogpRunPrint(ctx, t, h, f, "Open the pull request through a sub-agent.")
		if served, _ := stub.snapshot(); !served[rogpAgentID] {
			t.Fatalf("claude %s never took the scripted Agent turn; the sub-agent leg launched nothing", version)
		}
		rogpAssertOneHookEvent(t, stream)
		rogpAssertOneRefusal(t, f, stub)
	})

	t.Run("c interactive tmux pane", func(t *testing.T) {
		stub := newRogpStub(t, rogpDirectScript)
		// The harness approves a custom key by its last 20 characters, which the seeded config carries.
		f := newRogpFactory(t, h, "leg-c", stub.URL, []string{"ANTHROPIC_API_KEY=" + c788LiveAPIKey})
		c788SeedHarnessConfig(t, f.configDir, f.workDir, "")
		p := rogpStartPane(ctx, t, f, rogpLaunchLine(ctx, t, h, f, "Open the pull request."))
		for {
			_, requests := stub.snapshot()
			if _, returned := rogpResultFor(requests, rogpBashID); returned {
				break
			}
			if dead, _ := p.tmux(ctx, "display-message", "-p", "-t", p.name, "#{pane_dead}"); dead == "1" {
				t.Fatalf("the pane's claude exited before the scripted Bash call came back; screen:\n%s", p.capture(ctx))
			}
			select {
			case <-ctx.Done():
				t.Fatalf("the pane never returned the scripted Bash call's result inside %v; screen:\n%s",
					liveProbeDeadline, p.capture(ctx))
			case <-time.After(250 * time.Millisecond):
			}
		}
		rogpAssertOneRefusal(t, f, stub)
	})

	t.Run("d nested claude -p", func(t *testing.T) {
		stub := newRogpStub(t, rogpNestedScript(claudePath))
		f := newRogpFactory(t, h, "leg-d", stub.URL, printAuth)
		cmd := exec.CommandContext(ctx, claudePath,
			"--print", "--verbose", "--output-format", "stream-json", "--include-hook-events",
			"--dangerously-skip-permissions", "Run the nested session.")
		cmd.Dir = f.workDir
		cmd.Env = append(f.env, "TERM=dumb")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.WaitDelay = 5 * time.Second
		runErr := cmd.Run()

		served, _ := stub.snapshot()
		refused := rogpRefusedLines(t, f)
		created := strings.Contains(rogpReadOrEmpty(t, f.ghLog), "pr create")
		detail := fmt.Sprintf("claude %s: outer exit %v, nested Bash served %v, %d refused lines, gh pr create recorded %v",
			version, runErr, served[rogpBashID], refused, created)
		if refused > 0 && !created {
			t.Logf("nested claude -p: covered (%s)", detail)
			return
		}
		t.Logf("nested claude -p: uncovered (%s)\nouter stderr: %s", detail, stderr.String())
	})
}
