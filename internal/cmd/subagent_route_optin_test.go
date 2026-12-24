//go:build !integration

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
)

// The opt-in fixture factory is a repository's own agent on a formula agentfactory does not ship, and
// a plugin-installed agent on a formula a plugin staged. Each runs a real sling and prime, opts one of
// its steps in through af config models set, and has its launches answered by the real hook entry
// point, so what the tests read is what the host would receive.
const (
	sroiCustomAgent   = "auditor"
	sroiCustomFormula = "acme-audit"
	sroiCustomStep    = "verify-claims"
	sroiCustomFirst   = "gather"
	sroiPluginAgent   = "locator"
	sroiPluginFormula = "plug-locate"
	sroiPluginStep    = "locate-files"
	sroiMain          = "claude-main-sroi"
	sroiHaiku         = "claude-haiku-sroi"
	sroiGatewayURL    = "http://127.0.0.1:4000"
	sroiGatewayMain   = "gw-main-sroi"
	sroiGatewayHaiku  = "gw-haiku-sroi"
	sroiProfile       = "sroi-gw"
)

const sroiCustomTOML = `
formula = "acme-audit"
type = "workflow"
version = 1
[[steps]]
id = "gather"
title = "Gather"
description = "Gather the evidence"
[[steps]]
id = "verify-claims"
title = "Verify claims"
description = "Verify every claim"
needs = ["gather"]
`

const sroiPluginTOML = `
formula = "plug-locate"
type = "workflow"
version = 1
[[steps]]
id = "locate-files"
title = "Locate files"
description = "Locate the files"
[[steps]]
id = "summarize"
title = "Summarize"
description = "Summarize what was found"
needs = ["locate-files"]
`

type sroiFactory struct {
	root, customDir, pluginDir string
}

func sroiCommand(t *testing.T, stdin string) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	c := &cobra.Command{}
	c.SetContext(t.Context())
	var out bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&out)
	c.SetIn(strings.NewReader(stdin))
	return c, &out
}

func sroiSlingAndPrime(t *testing.T, workDir, formula, agent string) {
	t.Helper()
	t.Chdir(workDir)
	t.Setenv("AF_ACTOR", agent)
	setSlingFlagsForTest(t, formula, agent)
	c, out := sroiCommand(t, "")
	if err := runSling(c, nil); err != nil {
		t.Fatalf("af sling %s: %v\n%s", formula, err, out)
	}
	sroiPrime(t, workDir)
}

func sroiPrime(t *testing.T, workDir string) {
	t.Helper()
	t.Chdir(workDir)
	c, out := sroiCommand(t, "")
	if err := runPrime(c, nil); err != nil {
		t.Fatalf("af prime: %v\n%s", err, out)
	}
}

// sroiModelsSet is the operator's opt-in procedure: a models.json document on stdin to af config
// models set.
func sroiModelsSet(t *testing.T, f sroiFactory, doc string) {
	t.Helper()
	t.Chdir(f.root)
	c, out := sroiCommand(t, doc)
	if err := runConfigModelsSet(c, nil); err != nil {
		t.Fatalf("af config models set: %v\n%s", err, out)
	}
}

func sroiNewFactory(t *testing.T) sroiFactory {
	t.Helper()
	root, customDir := createTestFormulaFactoryWithTOML(t, sroiCustomFormula, sroiCustomAgent, sroiCustomTOML)
	if err := os.WriteFile(filepath.Join(config.FormulasDir(root), sroiPluginFormula+".formula.toml"),
		[]byte(sroiPluginTOML), 0o644); err != nil {
		t.Fatalf("stage the plugin formula: %v", err)
	}
	if err := config.SavePluginsConfig(config.PluginsConfigPath(root), &config.PluginsConfig{
		Plugins: map[string]config.PluginEntry{"sroi-plugin": {
			Source:   "https://example.invalid/sroi-plugin",
			Formulas: map[string]config.PluginFormula{sroiPluginFormula: {}},
		}},
	}); err != nil {
		t.Fatalf("write plugins.json: %v", err)
	}
	writeTestJSON(t, config.AgentsConfigPath(root), map[string]any{"agents": map[string]any{
		sroiCustomAgent: map[string]string{"type": "autonomous", "description": "custom agent", "formula": sroiCustomFormula},
		sroiPluginAgent: map[string]string{"type": "autonomous", "description": "plugin agent", "formula": sroiPluginFormula},
	}})
	pluginDir := config.AgentDir(root, sroiPluginAgent)
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.StoreDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	installMemStore(t)

	resolve := func(dir string) string {
		t.Helper()
		got, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	f := sroiFactory{root: resolve(root), customDir: resolve(customDir), pluginDir: resolve(pluginDir)}

	sroiSlingAndPrime(t, f.customDir, sroiCustomFormula, sroiCustomAgent)
	sroiSlingAndPrime(t, f.pluginDir, sroiPluginFormula, sroiPluginAgent)
	if got := readStepLabel(f.customDir); got != sroiCustomFirst {
		t.Fatalf("the custom agent primed %q, want its first step %q", got, sroiCustomFirst)
	}
	if got := readStepLabel(f.pluginDir); got != sroiPluginStep {
		t.Fatalf("the plugin agent primed %q, want %q", got, sroiPluginStep)
	}

	sroiModelsSet(t, f, `{"models":{},"haiku_subagent_steps":{`+
		`"`+sroiCustomAgent+`":["`+sroiCustomStep+`"],"`+sroiPluginAgent+`":["`+sroiPluginStep+`"]}}`)
	sroiTokenomics(t, f.root, "on", `{"tokenomics":{"enabled":"on"}}`)
	sroiDirectEnv(t)
	return f
}

func sroiTokenomics(t *testing.T, root, gate, startup string) {
	t.Helper()
	if err := os.WriteFile(tokenomicsGateFile(root), []byte(gate+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.StartupConfigPath(root), []byte(startup), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadStartupConfig(root); err != nil {
		t.Fatalf("the fixture's startup.json does not load: %v", err)
	}
}

func sroiDirectEnv(t *testing.T) {
	t.Helper()
	t.Setenv(baseURLKey, "")
	t.Setenv(modelKey, sroiMain)
	t.Setenv(haikuModelKey, sroiHaiku)
	for _, k := range config.SubagentRouteForceEnvVars {
		t.Setenv(k, "")
	}
}

// sroiLaunch sends one Agent launch through the hook and returns the tool_input as the host would
// run it: the rewrite's updatedInput when the hook printed one, the launch as written otherwise.
func sroiLaunch(t *testing.T, workDir, id string, input map[string]any) (sent, received map[string]any) {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	out := srcRunCarrier(t, srdLaunchPayload(t, "Agent", workDir, id, string(raw)))
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		return sent, sent
	}
	var doc struct {
		HookSpecificOutput struct {
			UpdatedInput map[string]any `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || doc.HookSpecificOutput.UpdatedInput == nil {
		t.Fatalf("the hook printed something other than one rewrite (%v):\n%s", err, out)
	}
	return sent, doc.HookSpecificOutput.UpdatedInput
}

func sroiLaunches() map[string]map[string]any {
	return map[string]map[string]any{
		"general-purpose": {"description": "Verify claim 3", "prompt": "check the claim", "subagent_type": "general-purpose"},
		"typed":           {"description": "Find the callers", "prompt": "find them", "subagent_type": "Explore"},
		"untyped":         {"description": "Read the doc", "prompt": "read it"},
		"names opus":      {"description": "Score finding 1", "prompt": "score it", "model": "opus"},
	}
}

func sroiAssertRouted(t *testing.T, workDir, label string) {
	t.Helper()
	for name, input := range sroiLaunches() {
		_, got := sroiLaunch(t, workDir, "toolu_sroi_"+strings.ReplaceAll(label+"_"+name, " ", "_"), input)
		if got["model"] != routeTargetModel {
			t.Errorf("%s, %s launch: the host receives model %v, want %q", label, name, got["model"], routeTargetModel)
		}
	}
}

func sroiAssertUnchanged(t *testing.T, workDir, label string) {
	t.Helper()
	for name, input := range sroiLaunches() {
		sent, got := sroiLaunch(t, workDir, "toolu_sroi_"+strings.ReplaceAll(label+"_"+name, " ", "_"), input)
		gotJSON, _ := json.Marshal(got)
		sentJSON, _ := json.Marshal(sent)
		if !bytes.Equal(gotJSON, sentJSON) {
			t.Errorf("%s, %s launch: the host receives %s, want it exactly as written %s", label, name, gotJSON, sentJSON)
		}
	}
}

func TestSubagentRouteOptIn_OptedInStepsRouteWithTokenomicsOn(t *testing.T) {
	f := sroiNewFactory(t)

	sroiAssertUnchanged(t, f.customDir, "custom agent before its opted-in step")

	if err := runDoneCore(t.Context(), f.customDir, false, ""); err != nil {
		t.Fatalf("af done: %v", err)
	}
	sroiPrime(t, f.customDir)
	if got := readStepLabel(f.customDir); got != sroiCustomStep {
		t.Fatalf("after af done and af prime the custom agent is on %q, want %q", got, sroiCustomStep)
	}

	sroiAssertRouted(t, f.customDir, "custom formula's opted-in step")
	sroiAssertRouted(t, f.pluginDir, "plugin formula's opted-in step")
}

func TestSubagentRouteOptIn_ClosedStepIsNotRoutedBeforeNextPrime(t *testing.T) {
	f := sroiNewFactory(t)
	t.Setenv("AF_ACTOR", sroiPluginAgent)

	sroiAssertRouted(t, f.pluginDir, "plugin agent inside its open opted-in step")

	if err := runDoneCore(t.Context(), f.pluginDir, false, ""); err != nil {
		t.Fatalf("af done: %v", err)
	}
	if got := readStepLabel(f.pluginDir); got != "" {
		t.Errorf("after af done closed %q the step label reads %q, want it cleared until the next prime", sroiPluginStep, got)
	}
	sroiAssertUnchanged(t, f.pluginDir, "plugin agent between af done and af prime")

	sroiPrime(t, f.pluginDir)
	if got := readStepLabel(f.pluginDir); got != "summarize" {
		t.Fatalf("after af prime the plugin agent is on %q, want %q", got, "summarize")
	}
	sroiAssertUnchanged(t, f.pluginDir, "plugin agent on its next, unopted step")
}

func TestSubagentRouteOptIn_TokenomicsOffLeavesLaunchesAsWritten(t *testing.T) {
	f := sroiNewFactory(t)
	writeStepLabel(f.customDir, sroiCustomStep)

	sroiTokenomics(t, f.root, "off", `{"tokenomics":{"enabled":"on"}}`)
	sroiAssertUnchanged(t, f.customDir, "custom, umbrella toggle off")
	sroiAssertUnchanged(t, f.pluginDir, "plugin, umbrella toggle off")

	sroiTokenomics(t, f.root, "on", `{"tokenomics":{"enabled":"off"}}`)
	sroiAssertUnchanged(t, f.customDir, "custom, tokenomics.enabled off")
	sroiAssertUnchanged(t, f.pluginDir, "plugin, tokenomics.enabled off")

	sroiTokenomics(t, f.root, "on", `{"tokenomics":{"enabled":"on","subagent_route":"off"}}`)
	sroiAssertUnchanged(t, f.customDir, "custom, subagent_route off")
	sroiAssertUnchanged(t, f.pluginDir, "plugin, subagent_route off")
}

func TestSubagentRouteOptIn_StepsOutsideTheOptInsLeaveLaunchesAsWritten(t *testing.T) {
	f := sroiNewFactory(t)

	sroiAssertUnchanged(t, f.customDir, "custom agent's first step")
	writeStepLabel(f.pluginDir, "summarize")
	sroiAssertUnchanged(t, f.pluginDir, "plugin agent's second step")

	writeStepLabel(f.customDir, sroiPluginStep)
	sroiAssertUnchanged(t, f.customDir, "custom agent on a step id opted in only for the plugin agent")
}

func TestSubagentRouteOptIn_WithholdConditionsKeepTheSessionModel(t *testing.T) {
	f := sroiNewFactory(t)
	writeStepLabel(f.customDir, sroiCustomStep)

	t.Run("a model-forcing host key set", func(t *testing.T) {
		t.Setenv(config.SubagentRouteForceEnvVars[0], "1")
		sroiAssertUnchanged(t, f.customDir, "force key")
	})

	gateway := `{"agents":{"` + sroiCustomAgent + `":"` + sroiProfile + `"},"models":{"` + sroiProfile + `":{` +
		`"ANTHROPIC_BASE_URL":"` + sroiGatewayURL + `","ANTHROPIC_AUTH_TOKEN":"tok",` +
		`"ANTHROPIC_MODEL":"` + sroiGatewayMain + `","ANTHROPIC_DEFAULT_HAIKU_MODEL":"` + sroiGatewayHaiku + `"}},` +
		`"haiku_subagent_steps":{"` + sroiCustomAgent + `":["` + sroiCustomStep + `"]}}`
	sroiModelsSet(t, f, gateway)
	t.Setenv(baseURLKey, sroiGatewayURL)
	t.Setenv(modelKey, sroiGatewayMain)
	t.Setenv(haikuModelKey, sroiGatewayHaiku)
	coverage := func(t *testing.T, served bool) {
		t.Helper()
		if err := writeModelCoverageRecord(f.root, modelCoverageRecord{Profile: sroiProfile, CheckedAt: "2026-12-01T00:00:00Z",
			Classes: []modelCoverageVerdict{{Class: "haiku", Model: sroiGatewayHaiku, Served: served}}}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("control: a served Haiku class routes", func(t *testing.T) {
		coverage(t, true)
		sroiAssertRouted(t, f.customDir, "served")
	})
	t.Run("Haiku-class coverage unserved", func(t *testing.T) {
		coverage(t, false)
		sroiAssertUnchanged(t, f.customDir, "unserved")
	})
	t.Run("Haiku-class coverage unknown", func(t *testing.T) {
		if err := os.Remove(modelCoveragePath(f.root, sroiProfile)); err != nil {
			t.Fatal(err)
		}
		sroiAssertUnchanged(t, f.customDir, "unknown")
	})
}

func TestSubagentRouteOptIn_StatusListsEveryOptedInStep(t *testing.T) {
	f := sroiNewFactory(t)
	t.Chdir(f.root)
	asOperator(t)

	want := map[string]string{sroiCustomAgent: sroiCustomStep, sroiPluginAgent: sroiPluginStep}
	formulas := map[string]string{sroiCustomAgent: sroiCustomFormula, sroiPluginAgent: sroiPluginFormula}

	doc := srsStatusDoc(t)
	steps := srsList(t, doc, "route_eligible_steps")
	if len(steps) != len(want) {
		t.Errorf("route_eligible_steps has %d entries, want %d: %v", len(steps), len(want), steps)
	}
	for _, e := range steps {
		m, _ := e.(map[string]any)
		agent := srsString(m, "agent")
		if srsString(m, "step") != want[agent] || srsString(m, "formula") != formulas[agent] {
			t.Errorf("route_eligible_steps entry %v, want agent %s step %s formula %s", m, agent, want[agent], formulas[agent])
		}
	}

	human := srsStatusHuman(t)
	for agent, step := range want {
		if _, i := srsLine(human, agent+" step "+step+" (formula "+formulas[agent]+")"); i < 0 {
			t.Errorf("the human status does not list %s's opted-in step %s:\n%s", agent, step, human)
		}
	}
	if line, _ := srsLine(human, "sub-agent model routing:"); !strings.Contains(line, "the 2 eligible step(s)") {
		t.Errorf("the switch line does not count the 2 eligible steps: %q", line)
	}
}

func TestSubagentRouteOptIn_ModelsSetRefusesAnUnknownAgent(t *testing.T) {
	f := sroiNewFactory(t)
	before, err := os.ReadFile(config.ModelsConfigPath(f.root))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(f.root)
	c, _ := sroiCommand(t, `{"models":{},"haiku_subagent_steps":{"audtor":["`+sroiCustomStep+`"]}}`)
	if err := runConfigModelsSet(c, nil); err == nil || !strings.Contains(err.Error(), `"audtor"`) {
		t.Errorf("af config models set accepted an opt-in for an agent agents.json does not define (err %v)", err)
	}
	if after, _ := os.ReadFile(config.ModelsConfigPath(f.root)); !bytes.Equal(before, after) {
		t.Errorf("a refused models set changed models.json:\n%s", after)
	}
}

func TestSubagentRouteOptIn_ModelsShowListsTheOptIns(t *testing.T) {
	f := sroiNewFactory(t)
	t.Chdir(f.root)
	c, out := sroiCommand(t, "")
	if err := runConfigModelsShow(c, nil); err != nil {
		t.Fatalf("af config models show: %v", err)
	}
	if _, i := srsLine(out.String(), "haiku_subagent_steps:"); i < 0 {
		t.Fatalf("af config models show has no haiku_subagent_steps block:\n%s", out)
	}
	for agent, step := range map[string]string{sroiCustomAgent: sroiCustomStep, sroiPluginAgent: sroiPluginStep} {
		if line, _ := srsLine(out.String(), "  "+agent+" "); !strings.Contains(line, step) {
			t.Errorf("af config models show does not list %s's opted-in step %s:\n%s", agent, step, out)
		}
	}
}
