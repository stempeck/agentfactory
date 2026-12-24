//go:build integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/claude"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// K14 (#843). The sub-agent model route rests on facts about the host, not about af: that a PreToolUse
// updatedInput with no permission decision changes the launch, that a partial one fails it, that a
// prompt at the payload bound survives the round trip, that members the route never models survive,
// and what the force keys do. Probes p1-p19 observed them once each on Claude Code 2.1.322; this
// re-observes them on the pinned host in CI so a pin bump that moves one goes red instead of silently
// routing launches the host ignores.
//
// The host legs rewrite through a fixture hook that cats precomputed JSON (the integration lane
// installs no jq), and read the model each sub-agent REQUESTED from the stub, attributed by a marker
// in its first message: under a stub every answering model is the stub's own, so transcripts prove
// nothing. The leg that runs the BUILT af dispatch-admit is the only one that exercises af: it feeds
// the binary the payloads the host sends, in a factory whose models.json opts in one step of a custom
// formula and one step of a plugin-installed formula, and reads what the hook answers.

const (
	srkAgent       = "probe"
	srkMainModel   = "claude-k14-main-probe"
	srkHaikuModel  = "claude-k14-haiku-probe"
	srkOpusModel   = "claude-k14-opus-probe"
	srkForceKey    = "CLAUDE_CODE_SUBAGENT_MODEL_FORCE"
	srkPartialText = "returned updatedInput that failed schema validation"
	srkMissingText = "The required parameter `description` is missing"
)

// srkHome is shared by every leg: one exec-capable base and the af the shipped hook command's PATH
// export resolves, built once so the compile sits inside the one deadline.
type srkHome struct {
	base  string
	home  string
	afBin string
}

type srkFactory struct {
	root      string
	workDir   string
	configDir string
	legDir    string
	env       []string
}

func newSrkHome(ctx context.Context, t *testing.T) srkHome {
	t.Helper()
	// The prefix extends one .gitignore already lists, so a hard-killed run leaves nothing stageable.
	base, err := tryExecCapableDir(t, "af-test-denyprobe-subagentroute")
	if err != nil {
		t.Fatalf("no exec-capable filesystem for the probe factory: %v — the hook could not run, Claude "+
			"Code treats a failed PreToolUse as non-blocking, and every leg would observe an unrewritten "+
			"launch", err)
	}
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	h := srkHome{base: base, home: filepath.Join(base, "home"), afBin: filepath.Join(base, "home", ".local", "bin", "af")}
	for _, dir := range []string{filepath.Dir(h.afBin), filepath.Join(h.home, ".claude")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	plantAFUnderHome(ctx, t, h.afBin)
	return h
}

func srkWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// newSrkFactory builds one leg's disposable factory and composes the environment the CLI and its hook
// grandchildren see from an allowlist: an ambient AF_ROOT or ANTHROPIC_* key would reach the hook
// through two process boundaries. The class keys are distinct sentinels so a request's model names
// which class the host resolved.
func newSrkFactory(t *testing.T, h srkHome, leg, stubURL, claudePath string, agentsJSON string) srkFactory {
	t.Helper()
	legDir := filepath.Join(h.base, leg)
	root := filepath.Join(legDir, "factory")
	f := srkFactory{
		root:      root,
		workDir:   config.AgentDir(root, srkAgent),
		configDir: filepath.Join(legDir, "claude-config"),
		legDir:    legDir,
	}
	for _, dir := range []string{f.workDir, f.configDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	srkWrite(t, filepath.Join(config.ConfigDir(root), "factory.json"), `{"type":"factory","version":1,"name":"af-test-srk"}`)
	srkWrite(t, config.AgentsConfigPath(root), agentsJSON)
	assertNotNestedFactory(t, root)
	if _, err := config.LoadAgentConfig(config.AgentsConfigPath(root)); err != nil {
		t.Fatalf("the probe factory's agents.json does not load: %v", err)
	}

	path := []string{filepath.Dir(h.afBin)}
	if claudePath != "" {
		path = append(path, filepath.Dir(claudePath))
	}
	f.env = []string{
		"HOME=" + h.home,
		"PATH=" + strings.Join(append(path, os.Getenv("PATH")), string(os.PathListSeparator)),
		"TMPDIR=" + h.base,
		"CLAUDE_CONFIG_DIR=" + f.configDir,
		"ANTHROPIC_BASE_URL=" + stubURL,
		"ANTHROPIC_AUTH_TOKEN=probe",
		"ANTHROPIC_API_KEY=probe",
		"ANTHROPIC_MODEL=" + srkMainModel,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=" + srkHaikuModel,
		"ANTHROPIC_DEFAULT_OPUS_MODEL=" + srkOpusModel,
		"NO_PROXY=127.0.0.1,localhost",
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"DISABLE_BUG_COMMAND=1",
		"DISABLE_NON_ESSENTIAL_MODEL_CALLS=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"NO_COLOR=1",
	}
	return f
}

func srkPlainAgents() string {
	return `{"agents":{"` + srkAgent + `":{"type":"autonomous","description":"sub-agent route host probe"}}}`
}

// srkLaunch is one scripted Agent tool_use. Its marker opens the prompt, so the requests of the
// sub-agent it starts are told apart from the parent's.
type srkLaunch struct {
	id, marker string
	input      map[string]any
}

func srkAgentLaunch(id, marker string, extra map[string]any) srkLaunch {
	input := map[string]any{
		"description":   "k14 probe " + id,
		"prompt":        marker + ": reply with the word done",
		"subagent_type": "general-purpose",
	}
	for k, v := range extra {
		input[k] = v
	}
	return srkLaunch{id: id, marker: marker, input: input}
}

func (l srkLaunch) rewritten() map[string]any {
	out := map[string]any{}
	for k, v := range l.input {
		out[k] = v
	}
	out["model"] = "haiku"
	return out
}

// srkScript serves chain[0] to the parent and chain[i] to the sub-agent chain[i-1] started, so a
// chain of two is a nested launch.
func srkScript(chain ...srkLaunch) func(rogpRequest) (rogpToolUse, bool) {
	return func(r rogpRequest) (rogpToolUse, bool) {
		next := 0
		for i, l := range chain {
			if r.opensWith(l.marker) {
				next = i + 1
			}
		}
		if next >= len(chain) {
			return rogpToolUse{}, false
		}
		l := chain[next]
		return rogpToolUse{id: l.id, name: "Agent", input: l.input}, r.offers("Agent")
	}
}

// srkWireHooks installs the shipped autonomous settings, replaces the sub-agent PreToolUse command with
// the fixture rewriter on the shipped matcher, and keeps the shipped PostToolUse observer that the
// deny probe drops: the route's confirmation is read there in production, so the host must deliver
// PostToolUse to it here too. A logging entry beside it records the input the host finally launched.
// Each rewrite is keyed by tool_use_id, so a launch the leg does not name runs unrewritten.
func srkWireHooks(t *testing.T, f srkFactory, rewrites map[string]any) {
	t.Helper()
	if err := claude.EnsureSettings(f.workDir, claude.Autonomous); err != nil {
		t.Fatalf("EnsureSettings: %v", err)
	}
	path := filepath.Join(f.workDir, ".claude", "settings.json")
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
	type entry struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"hooks"`
	}
	matcherRunning := func(event, command string) (string, json.RawMessage) {
		for _, e := range doc.Hooks[event] {
			var d entry
			if err := json.Unmarshal(e, &d); err != nil {
				t.Fatalf("decode %s entry: %v", event, err)
			}
			for _, hk := range d.Hooks {
				if strings.Contains(hk.Command, command) {
					return d.Matcher, e
				}
			}
		}
		t.Fatalf("the shipped autonomous settings no longer wire %s on %s; %s = %s", command, event, event, doc.Hooks[event])
		return "", nil
	}
	agentMatcher, _ := matcherRunning("PreToolUse", "af dispatch-admit")
	_, observer := matcherRunning("PostToolUse", "af subagent-observe")

	script := filepath.Join(f.legDir, "rewrite.sh")
	var sh strings.Builder
	sh.WriteString("#!/bin/sh\npayload=$(cat)\ncase \"$payload\" in\n")
	for id, input := range rewrites {
		out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse",
			"updatedInput":  input,
		}})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(f.legDir, "rewrite-"+id+".json")
		srkWrite(t, file, string(out))
		fmt.Fprintf(&sh, "*'\"%s\"'*) printf '%%s\\n' %s >> %s; cat %s ;;\n",
			id, id, shellQuote(srkRewriteLog(f)), shellQuote(file))
	}
	sh.WriteString("esac\nexit 0\n")
	srkWrite(t, script, sh.String())

	hook := func(matcher, command string) map[string]any {
		return map[string]any{"matcher": matcher, "hooks": []any{map[string]any{"type": "command", "command": command}}}
	}
	postLog := "cat >> " + shellQuote(srkPostLog(f)) + "; printf '\\n' >> " + shellQuote(srkPostLog(f))
	hooks := map[string]any{
		"PreToolUse":  []any{hook(agentMatcher, "/bin/sh "+shellQuote(script))},
		"PostToolUse": []any{observer, hook(agentMatcher, postLog)},
	}
	if stop := doc.Hooks["SubagentStop"]; len(stop) > 0 {
		hooks["SubagentStop"] = stop
	}
	out, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

func srkRewriteLog(f srkFactory) string { return filepath.Join(f.legDir, "rewrite.log") }
func srkPostLog(f srkFactory) string    { return filepath.Join(f.legDir, "posttooluse.jsonl") }

// srkRunClaude runs one headless turn. The launch line every agent gets carries
// --dangerously-skip-permissions, and so did probes p1-p19, so the legs measure the host under the
// permission mode production runs in.
func srkRunClaude(ctx context.Context, t *testing.T, claudePath string, f srkFactory, extraEnv ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(ctx, claudePath,
		"--print", "--verbose",
		"--output-format", "stream-json",
		"--include-hook-events",
		"--dangerously-skip-permissions",
		"Launch the sub-agent you are given.")
	cmd.Dir = f.workDir
	cmd.Env = append(append(append([]string(nil), f.env...), extraEnv...), "TERM=dumb")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Buffers mean pipes, and Wait blocks until every writer closes them, including a hook grandchild
	// that inherited them; CommandContext kills only the direct child.
	cmd.WaitDelay = 5 * time.Second
	// The CLI starts sub-agents and hooks of its own, and killing only it on timeout would orphan them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	runErr := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("claude did not finish inside %v against a loopback stub.\nstdout: %s\nstderr: %s",
			liveProbeDeadline, srkTail(stdout.String()), srkTail(stderr.String()))
	}
	if runErr != nil {
		t.Fatalf("claude exited non-zero (%v) against the stub.\nstdout: %s\nstderr: %s",
			runErr, srkTail(stdout.String()), srkTail(stderr.String()))
	}
	return stdout.Bytes()
}

// srkTail keeps failure messages readable when a leg carries a prompt the size of the payload bound.
func srkTail(s string) string {
	const keep = 4096
	if len(s) <= keep {
		return s
	}
	return fmt.Sprintf("…(%d bytes elided)…%s", len(s)-keep, s[len(s)-keep:])
}

type srkRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func (r srkRequest) firstText() string {
	if len(r.Messages) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(r.Messages[0].Content, &text); err == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(r.Messages[0].Content, &blocks)
	var parts []string
	for _, b := range blocks {
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, "\n")
}

// srkSubagentRequests returns the requests of the conversation whose first message carries marker.
func srkSubagentRequests(requests []string, marker string) []srkRequest {
	var out []srkRequest
	for _, body := range requests {
		var r srkRequest
		if json.Unmarshal([]byte(body), &r) != nil {
			continue
		}
		if strings.Contains(r.firstText(), marker) {
			out = append(out, r)
		}
	}
	return out
}

// srkAssertSubagentModel is the observation every rewrite leg rests on: the sub-agent the launch
// started asked the stub for this model, on every request it made.
func srkAssertSubagentModel(t *testing.T, stub *rogpStub, l srkLaunch, want string) {
	t.Helper()
	served, requests := stub.snapshot()
	if !served[l.id] {
		t.Fatalf("the CLI never took the scripted Agent turn %s in %d requests; nothing below would be evidence", l.id, len(requests))
	}
	reqs := srkSubagentRequests(requests, l.marker)
	if len(reqs) == 0 {
		t.Fatalf("no request opened with %s's marker in %d requests: the sub-agent never started", l.id, len(requests))
	}
	for i, r := range reqs {
		if r.Model != want {
			t.Errorf("sub-agent %s request %d asked for model %q, want %q (main %q, haiku %q, opus %q)",
				l.id, i, r.Model, want, srkMainModel, srkHaikuModel, srkOpusModel)
		}
	}
}

func srkRewroteFor(t *testing.T, f srkFactory, id string) bool {
	t.Helper()
	return slices.Contains(strings.Fields(rogpReadOrEmpty(t, srkRewriteLog(f))), id)
}

// srkPostToolInput returns the tool_input the host reported to PostToolUse for one launch: the input
// it actually launched, after the rewrite.
func srkPostToolInput(t *testing.T, f srkFactory, id string) (map[string]json.RawMessage, bool) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(rogpReadOrEmpty(t, srkPostLog(f))))
	for {
		var p struct {
			ToolUseID string                     `json:"tool_use_id"`
			ToolInput map[string]json.RawMessage `json:"tool_input"`
		}
		if err := dec.Decode(&p); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Errorf("the PostToolUse log does not decode: %v", err)
			}
			return nil, false
		}
		if p.ToolUseID == id {
			return p.ToolInput, true
		}
	}
}

func srkAssertLaunchedInput(t *testing.T, f srkFactory, l srkLaunch) {
	t.Helper()
	got, ok := srkPostToolInput(t, f, l.id)
	if !ok {
		t.Fatalf("PostToolUse never reported launch %s; log:\n%s", l.id, srkTail(rogpReadOrEmpty(t, srkPostLog(f))))
	}
	for k, v := range l.rewritten() {
		want, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got[k], want) {
			t.Errorf("launch %s ran with %s = %s, the rewrite emitted %s", l.id, k, got[k], want)
		}
	}
}

// srkMetaModel reads the model member of the host's sub-agent meta file for one launch, found by its
// toolUseId under <config>/projects/<slug>/<session>/subagents/.
func srkMetaModel(t *testing.T, f srkFactory, id string) (model string, found bool) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(f.configDir, "projects"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".meta.json") || filepath.Base(filepath.Dir(path)) != "subagents" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var meta struct {
			ToolUseID string `json:"toolUseId"`
			Model     string `json:"model"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.ToolUseID == id {
			model, found = meta.Model, true
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("walk the probe's sub-agent meta files: %v", err)
	}
	return model, found
}

// srkBoundPrompt is a prompt exactly subagentLaunchPayloadLimit bytes long that ends in a sentinel,
// using only characters JSON never escapes, so "arrived whole" is one substring test.
func srkBoundPrompt(marker string) string {
	const sentinel = " k14 end of the bounded prompt"
	head := marker + ": reply with the word done."
	fill := strings.Repeat(" filler", (subagentLaunchPayloadLimit-len(head)-len(sentinel))/len(" filler")+1)
	return head + fill[:subagentLaunchPayloadLimit-len(head)-len(sentinel)] + sentinel
}

func TestSubagentRouteLiveProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), liveProbeDeadline)
	defer cancel()

	h := newSrkHome(ctx, t)

	// Claude-independent, so it reaches its assertions on every lane.
	t.Run("11 built af dispatch-admit routes exactly the steps models.json opts in", func(t *testing.T) {
		const (
			customFormula = "k14-custom-audit"
			pluginFormula = "k14-plugin-locate"
			pluginAgent   = "plugged"
			customStep    = "verify-claims"
			pluginStep    = "locate-files"
			otherStep     = "draft-report"
		)
		f := newSrkFactory(t, h, "leg-11", "http://127.0.0.1:9", "",
			`{"agents":{"`+srkAgent+`":{"type":"autonomous","description":"sub-agent route host probe","formula":"`+customFormula+`"},`+
				`"`+pluginAgent+`":{"type":"autonomous","description":"plugin-installed probe agent","formula":"`+pluginFormula+`"}}}`)
		pluginDir := config.AgentDir(f.root, pluginAgent)
		if err := os.MkdirAll(pluginDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := config.SavePluginsConfig(config.PluginsConfigPath(f.root), &config.PluginsConfig{
			Plugins: map[string]config.PluginEntry{"k14-plugin": {
				Source: "https://example.invalid/k14-plugin", Formulas: map[string]config.PluginFormula{pluginFormula: {}},
			}},
		}); err != nil {
			t.Fatalf("write plugins.json: %v", err)
		}
		srkWrite(t, tokenomicsGateFile(f.root), "on\n")
		srkWrite(t, config.StartupConfigPath(f.root), `{"tokenomics":{"enabled":"on","subagent_route":"on"}}`)
		srkWrite(t, config.ModelsConfigPath(f.root), fmt.Sprintf(`{"default":"probe","models":{"probe":{`+
			`"ANTHROPIC_BASE_URL":"http://127.0.0.1:9","ANTHROPIC_AUTH_TOKEN":"probe",`+
			`"ANTHROPIC_MODEL":%q,"ANTHROPIC_DEFAULT_HAIKU_MODEL":%q}},`+
			`"haiku_subagent_steps":{%q:[%q],%q:[%q]}}`,
			srkMainModel, srkHaikuModel, srkAgent, customStep, pluginAgent, pluginStep))
		writeCoverage := func(served bool) {
			t.Helper()
			if err := writeModelCoverageRecord(f.root, modelCoverageRecord{
				Profile:   "probe",
				CheckedAt: time.Now().UTC().Format(time.RFC3339),
				Classes:   []modelCoverageVerdict{{Class: "haiku", Model: srkHaikuModel, Served: served}},
			}); err != nil {
				t.Fatalf("write the probe profile's coverage record: %v", err)
			}
		}
		writeCoverage(true)
		if _, err := config.LoadStartupConfig(f.root); err != nil {
			t.Fatalf("the probe factory's startup.json does not load: %v", err)
		}
		if _, err := config.LoadModelsConfig(f.root); err != nil {
			t.Fatalf("the probe factory's models.json does not load: %v", err)
		}
		writeStepLabel(f.workDir, customStep)
		writeStepLabel(pluginDir, pluginStep)

		admit := func(t *testing.T, workDir, toolUseID, prompt string, extraEnv ...string) []byte {
			t.Helper()
			payload, err := json.Marshal(map[string]any{
				"session_id":      "srk-session",
				"transcript_path": filepath.Join(f.configDir, "srk-session.jsonl"),
				"cwd":             workDir,
				"hook_event_name": "PreToolUse",
				"tool_name":       "Agent",
				"tool_use_id":     toolUseID,
				"tool_input": map[string]any{
					"description":   "k14 launch " + toolUseID,
					"prompt":        prompt,
					"subagent_type": "general-purpose",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, h.afBin, "dispatch-admit")
			cmd.Dir = workDir
			cmd.Env = append(append([]string{}, f.env...), extraEnv...)
			cmd.Stdin = bytes.NewReader(payload)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			cmd.WaitDelay = 5 * time.Second
			if err := cmd.Run(); err != nil {
				t.Fatalf("the built af dispatch-admit exited non-zero (%v); ADR-007 requires this hook to exit 0 "+
					"on every path.\nstdout: %s\nstderr: %s", err, stdout.String(), srkTail(stderr.String()))
			}
			return stdout.Bytes()
		}
		rewrittenModel := func(t *testing.T, out []byte) string {
			t.Helper()
			var doc struct {
				HookSpecificOutput struct {
					UpdatedInput map[string]json.RawMessage `json:"updatedInput"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(out, &doc); err != nil {
				t.Fatalf("the hook printed something that is not one rewrite object (%v):\n%s", err, srkTail(string(out)))
			}
			var model string
			_ = json.Unmarshal(doc.HookSpecificOutput.UpdatedInput["model"], &model)
			return model
		}
		withheldFor := func(t *testing.T, agent, toolUseID string) string {
			t.Helper()
			recs, _, err := telemetry.ReadEvents(config.TelemetryDir(f.root), telemetry.Filter{Agent: agent})
			if err != nil {
				t.Fatalf("read the probe factory's records: %v", err)
			}
			for _, r := range recs {
				if r.ToolUseID == toolUseID && r.RouteWithheld != "" {
					return r.RouteWithheld
				}
			}
			return ""
		}

		for _, c := range []struct{ name, agent, workDir, id string }{
			{"the custom formula's opted-in step", srkAgent, f.workDir, "toolu_srk_custom"},
			{"the plugin formula's opted-in step", pluginAgent, pluginDir, "toolu_srk_plugin"},
		} {
			out := admit(t, c.workDir, c.id, "k14: reply with the word done.")
			if len(out) == 0 {
				t.Errorf("%s: the built hook printed nothing; an opted-in launch must be rewritten to haiku", c.name)
				continue
			}
			if got := rewrittenModel(t, out); got != routeTargetModel {
				t.Errorf("%s: the rewrite names model %q, want %q", c.name, got, routeTargetModel)
			}
		}

		writeStepLabel(f.workDir, otherStep)
		if out := admit(t, f.workDir, "toolu_srk_otherstep", "k14: reply with the word done."); len(out) != 0 {
			t.Errorf("a launch from a step models.json does not opt in was changed:\n%s", srkTail(string(out)))
		}
		writeStepLabel(f.workDir, customStep)

		srkWrite(t, tokenomicsGateFile(f.root), "off\n")
		for _, dir := range []string{f.workDir, pluginDir} {
			if out := admit(t, dir, "toolu_srk_off", "k14: reply with the word done."); len(out) != 0 {
				t.Errorf("with token economics off an opted-in launch from %s was changed:\n%s", dir, srkTail(string(out)))
			}
		}
		srkWrite(t, tokenomicsGateFile(f.root), "on\n")

		const forceID = "toolu_srk_force"
		if out := admit(t, f.workDir, forceID, "k14: reply with the word done.", srkForceKey+"=1"); len(out) != 0 {
			t.Errorf("with %s set an opted-in launch was changed:\n%s", srkForceKey, srkTail(string(out)))
		}
		if got := withheldFor(t, srkAgent, forceID); got != routeWithheldForceEnv {
			t.Errorf("the force-key launch was recorded withheld %q, want %q", got, routeWithheldForceEnv)
		}

		writeCoverage(false)
		const unservedID = "toolu_srk_unserved"
		if out := admit(t, f.workDir, unservedID, "k14: reply with the word done."); len(out) != 0 {
			t.Errorf("with the Haiku class unserved an opted-in launch was changed:\n%s", srkTail(string(out)))
		}
		if got := withheldFor(t, srkAgent, unservedID); got != routeWithheldCoverageUnserved {
			t.Errorf("the unserved launch was recorded withheld %q, want %q", got, routeWithheldCoverageUnserved)
		}

		if err := os.Remove(modelCoveragePath(f.root, "probe")); err != nil {
			t.Fatal(err)
		}
		const unknownID = "toolu_srk_unknown"
		if out := admit(t, f.workDir, unknownID, "k14: reply with the word done."); len(out) != 0 {
			t.Errorf("with no coverage verdict an opted-in launch was changed:\n%s", srkTail(string(out)))
		}
		if got := withheldFor(t, srkAgent, unknownID); got != routeWithheldCoverageUnknown {
			t.Errorf("the launch with no coverage verdict was recorded withheld %q, want %q", got, routeWithheldCoverageUnknown)
		}

		const reachID = "toolu_srk_reach"
		if out := admit(t, f.workDir, reachID, strings.Repeat("x", subagentLaunchPayloadLimit)); len(out) != 0 {
			t.Errorf("the built af dispatch-admit printed %d bytes for a launch over the payload bound:\n%s", len(out), srkTail(string(out)))
		}
		if got := withheldFor(t, srkAgent, reachID); got != routeWithheldNotExamined {
			t.Errorf("the over-bound launch was recorded withheld %q, want %q", got, routeWithheldNotExamined)
		}
	})

	t.Run("host legs on the pinned claude", func(t *testing.T) {
		claudePath := liveClaudeBinary(t)
		version := claudeVersionStamp(ctx, t, claudePath, []string{
			"HOME=" + h.home,
			"PATH=" + os.Getenv("PATH"),
			"CLAUDE_CONFIG_DIR=" + filepath.Join(h.home, ".claude"),
			"DISABLE_AUTOUPDATER=1",
		})
		if got, pin := harnessVersionOf(version), quickstartPin(t, "CLAUDE_CODE_VERSION"); got != pin {
			t.Errorf("the probe ran Claude Code %q, the pin is %q: every leg below measures the wrong host", got, pin)
		}
		t.Logf("sub-agent route host probe exercising claude %s", version)

		leg := func(t *testing.T, name string, chain []srkLaunch, rewrites map[string]any) (srkFactory, *rogpStub) {
			t.Helper()
			stub := newRogpStub(t, srkScript(chain...))
			f := newSrkFactory(t, h, name, stub.URL, claudePath, srkPlainAgents())
			srkWireHooks(t, f, rewrites)
			return f, stub
		}

		var leg1 srkFactory
		var leg1Launch srkLaunch
		t.Run("1 a rewrite without a permission decision takes effect", func(t *testing.T) {
			l := srkAgentLaunch("toolu_srk_1", "SRKLEGONE", nil)
			f, stub := leg(t, "leg-1", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f)
			leg1, leg1Launch = f, l
			if !srkRewroteFor(t, f, l.id) {
				t.Fatalf("the fixture rewriter never ran for %s", l.id)
			}
			srkAssertSubagentModel(t, stub, l, srkHaikuModel)
		})

		t.Run("2 a partial rewrite fails the launch", func(t *testing.T) {
			l := srkAgentLaunch("toolu_srk_2", "SRKLEGTWO", nil)
			f, stub := leg(t, "leg-2", []srkLaunch{l}, map[string]any{l.id: map[string]any{"model": "haiku"}})
			srkRunClaude(ctx, t, claudePath, f)
			served, requests := stub.snapshot()
			if !served[l.id] || !srkRewroteFor(t, f, l.id) {
				t.Fatalf("the scripted launch was served %v and rewritten %v; nothing below would be evidence",
					served[l.id], srkRewroteFor(t, f, l.id))
			}
			result, ok := rogpResultFor(requests, l.id)
			if !ok {
				t.Fatalf("the CLI never returned a tool_result for %s in %d requests", l.id, len(requests))
			}
			for _, want := range []string{srkPartialText, srkMissingText} {
				if !strings.Contains(result, want) {
					t.Errorf("the tool_result for a partial rewrite does not carry %q:\n%s", want, result)
				}
			}
			if reqs := srkSubagentRequests(requests, l.marker); len(reqs) != 0 {
				t.Errorf("a partial rewrite still started the sub-agent (%d requests)", len(reqs))
			}
		})

		t.Run("3 a rewritten prompt at the payload bound arrives whole", func(t *testing.T) {
			l := srkAgentLaunch("toolu_srk_3", "SRKLEGTHREE", nil)
			l.input["prompt"] = srkBoundPrompt(l.marker)
			f, stub := leg(t, "leg-3", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f)
			srkAssertSubagentModel(t, stub, l, srkHaikuModel)
			_, requests := stub.snapshot()
			reqs := srkSubagentRequests(requests, l.marker)
			if len(reqs) > 0 && !strings.Contains(reqs[0].firstText(), l.input["prompt"].(string)) {
				t.Errorf("the sub-agent's first message does not hold the %d-byte prompt whole (it holds %d bytes)",
					subagentLaunchPayloadLimit, len(reqs[0].firstText()))
			}
		})

		t.Run("4 a fourth member survives the rewrite", func(t *testing.T) {
			l := srkAgentLaunch("toolu_srk_4", "SRKLEGFOUR", map[string]any{"run_in_background": false})
			f, stub := leg(t, "leg-4", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f)
			srkAssertSubagentModel(t, stub, l, srkHaikuModel)
			srkAssertLaunchedInput(t, f, l)
		})

		t.Run("5 an explicit run_in_background true survives the rewrite", func(t *testing.T) {
			l := srkAgentLaunch("toolu_srk_5", "SRKLEGFIVE", map[string]any{"run_in_background": true})
			f, stub := leg(t, "leg-5", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f)
			if served, _ := stub.snapshot(); !served[l.id] || !srkRewroteFor(t, f, l.id) {
				t.Fatalf("the scripted background launch was served %v and rewritten %v", served[l.id], srkRewroteFor(t, f, l.id))
			}
			srkAssertLaunchedInput(t, f, l)
		})

		t.Run("6 a launch naming another model is rewritten", func(t *testing.T) {
			l := srkAgentLaunch("toolu_srk_6", "SRKLEGSIX", map[string]any{"model": "opus"})
			f, stub := leg(t, "leg-6", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f)
			srkAssertSubagentModel(t, stub, l, srkHaikuModel)
		})

		t.Run("7 a nested launch fires the hook and takes the rewrite", func(t *testing.T) {
			outer := srkAgentLaunch("toolu_srk_7_outer", "SRKLEGSEVENOUTER", nil)
			outer.input["prompt"] = outer.marker + ": launch the sub-agent you are given"
			nested := srkAgentLaunch("toolu_srk_7_nested", "SRKLEGSEVENNESTED", nil)
			// Only the nested launch is rewritten: an unrewritten outer runs on the main model, and a
			// nested launch that skipped the hook would inherit it, so haiku can come only from the hook.
			f, stub := leg(t, "leg-7", []srkLaunch{outer, nested}, map[string]any{nested.id: nested.rewritten()})
			srkRunClaude(ctx, t, claudePath, f)
			srkAssertSubagentModel(t, stub, outer, srkMainModel)
			if !srkRewroteFor(t, f, nested.id) {
				t.Errorf("the PreToolUse hook never ran for the launch a sub-agent made")
			}
			srkAssertSubagentModel(t, stub, nested, srkHaikuModel)
		})

		t.Run("8 with the force key set the host drops the rewritten model", func(t *testing.T) {
			if !slices.Contains(config.SubagentRouteForceEnvVars, srkForceKey) {
				t.Fatalf("%s is not among the force keys the route withholds under: %v", srkForceKey, config.SubagentRouteForceEnvVars)
			}
			l := srkAgentLaunch("toolu_srk_8", "SRKLEGEIGHT", nil)
			f, stub := leg(t, "leg-8", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f, srkForceKey+"=1")
			if !srkRewroteFor(t, f, l.id) {
				t.Fatalf("the fixture rewriter never ran for %s", l.id)
			}
			srkAssertSubagentModel(t, stub, l, srkMainModel)
		})

		t.Run("9 the four force keys exported empty leave the rewrite in effect", func(t *testing.T) {
			if len(config.SubagentRouteForceEnvVars) != 4 {
				t.Fatalf("the route withholds under %d force keys, the host carries 4: %v",
					len(config.SubagentRouteForceEnvVars), config.SubagentRouteForceEnvVars)
			}
			var empty []string
			for _, k := range config.SubagentRouteForceEnvVars {
				empty = append(empty, k+"=")
			}
			l := srkAgentLaunch("toolu_srk_9", "SRKLEGNINE", nil)
			f, stub := leg(t, "leg-9", []srkLaunch{l}, map[string]any{l.id: l.rewritten()})
			srkRunClaude(ctx, t, claudePath, f, empty...)
			srkAssertSubagentModel(t, stub, l, srkHaikuModel)
		})

		t.Run("10 the meta file's model records the rewritten input", func(t *testing.T) {
			if leg1.root == "" {
				t.Fatal("leg 1 never ran, so there is no rewritten launch to read the meta file of")
			}
			model, found := srkMetaModel(t, leg1, leg1Launch.id)
			if !found {
				t.Fatalf("no sub-agent meta file under %s names toolUseId %s", leg1.configDir, leg1Launch.id)
			}
			if model != "haiku" {
				t.Errorf("the meta file for %s records model %q, want the rewritten input's \"haiku\"", leg1Launch.id, model)
			}
		})
	})
}
