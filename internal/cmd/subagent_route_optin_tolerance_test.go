//go:build !integration

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
)

// An operator who hand-edits models.json can leave a repeated or space-padded opt-in. The write path
// refuses one; a load keeps every profile and names what it ignored where the operator reads.

const sroiHandEditedModels = `{"models":{"main":{"ANTHROPIC_MODEL":"claude-opus-4-5"},"other":{"ANTHROPIC_MODEL":"gpt-x-sroi"}},` +
	`"agents":{"` + sroiCustomAgent + `":"main"},` +
	`"haiku_subagent_steps":{"` + sroiCustomAgent + `":["` + sroiCustomStep + `","` + sroiCustomStep + ` "],` +
	`"` + sroiPluginAgent + `":["` + sroiPluginStep + `"]}}`

func sroiHandEdit(t *testing.T, root, doc string) {
	t.Helper()
	if err := os.WriteFile(config.ModelsConfigPath(root), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sroiSplitCommand(t *testing.T) (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	c := &cobra.Command{}
	c.SetContext(t.Context())
	var out, errb bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&errb)
	c.SetIn(strings.NewReader(""))
	return c, &out, &errb
}

func sroiAssertNamesDrop(t *testing.T, surface, text string) {
	t.Helper()
	for _, want := range []string{"haiku_subagent_steps", `"` + sroiCustomAgent + `"`, `"` + sroiCustomStep + ` "`} {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not name the ignored opt-in (missing %s):\n%s", surface, want, text)
		}
	}
}

func TestSubagentRouteOptIn_ModelsSetRefusesMalformedStepIds(t *testing.T) {
	f := sroiNewFactory(t)
	before, err := os.ReadFile(config.ModelsConfigPath(f.root))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(f.root)
	for name, ids := range map[string]string{
		"repeated": `["` + sroiCustomStep + `","` + sroiCustomStep + `"]`,
		"padded":   `["` + sroiCustomStep + ` "]`,
		"empty":    `[""]`,
	} {
		t.Run(name, func(t *testing.T) {
			c, out := sroiCommand(t, `{"models":{},"haiku_subagent_steps":{"`+sroiCustomAgent+`":`+ids+`}}`)
			if err := runConfigModelsSet(c, nil); err == nil {
				t.Errorf("af config models set accepted a %s step id:\n%s", name, out)
			}
			if after, _ := os.ReadFile(config.ModelsConfigPath(f.root)); !bytes.Equal(before, after) {
				t.Errorf("a refused models set changed models.json:\n%s", after)
			}
		})
	}
	t.Run("a misspelt step id is still accepted", func(t *testing.T) {
		sroiModelsSet(t, f, `{"models":{},"haiku_subagent_steps":{"`+sroiCustomAgent+`":["verify-claim"]}}`)
	})
}

func TestSubagentRouteOptIn_ModelsShowToleratesAHandEditedBadOptIn(t *testing.T) {
	f := sroiNewFactory(t)
	sroiHandEdit(t, f.root, sroiHandEditedModels)
	t.Chdir(f.root)

	c, out, errb := sroiSplitCommand(t)
	if err := runConfigModelsShow(c, nil); err != nil {
		t.Fatalf("af config models show failed on a bad opt-in: %v", err)
	}
	if _, i := srsLine(out.String(), "profile main:"); i < 0 {
		t.Errorf("show lost the profiles:\n%s", out)
	}
	_, optIns, found := strings.Cut(out.String(), "haiku_subagent_steps:")
	if !found {
		t.Fatalf("show has no haiku_subagent_steps block:\n%s", out)
	}
	if line, _ := srsLine(optIns, "  "+sroiCustomAgent+" "); strings.Count(line, sroiCustomStep) != 1 {
		t.Errorf("show's %s opt-in line should list %s once: %q", sroiCustomAgent, sroiCustomStep, line)
	}
	if line, _ := srsLine(optIns, "  "+sroiPluginAgent+" "); !strings.Contains(line, sroiPluginStep) {
		t.Errorf("show dropped %s's valid opt-in:\n%s", sroiPluginAgent, out)
	}
	sroiAssertNamesDrop(t, "show's stderr", errb.String())
	if strings.Contains(out.String(), "warning:") {
		t.Errorf("the warning belongs on stderr, not in show's readout:\n%s", out)
	}
}

func TestSubagentRouteOptIn_ModelsCheckReportsAHandEditedBadOptIn(t *testing.T) {
	f := sroiNewFactory(t)
	sroiHandEdit(t, f.root, `{"models":{"other":{"ANTHROPIC_MODEL":"gpt-x-sroi"}},`+
		`"haiku_subagent_steps":{"`+sroiCustomAgent+`":["`+sroiCustomStep+` "]}}`)
	t.Chdir(f.root)

	c, _, errb := sroiSplitCommand(t)
	if err := runConfigModelsCheck(c, nil); err != nil {
		t.Fatalf("af config models check failed on a bad opt-in: %v", err)
	}
	sroiAssertNamesDrop(t, "check's stderr", errb.String())
}

func TestResolveModelEnvForSession_BadOptInKeepsProfile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	sroiHandEdit(t, root, sroiHandEditedModels)

	var warn bytes.Buffer
	name, env, err := resolveModelEnvForSession(root, sroiCustomAgent, config.AgentDir(root, sroiCustomAgent), "", "", launchGates{}, &warn)
	if err != nil {
		t.Fatalf("resolveModelEnvForSession: %v", err)
	}
	if name != "main" {
		t.Errorf("the launch resolved profile %q, want its pin %q", name, "main")
	}
	if sroiEnvValue(env, "ANTHROPIC_MODEL") != "claude-opus-4-5" {
		t.Errorf("the launch env lost the profile's model: %+v", env)
	}
	if strings.Contains(warn.String(), "ignoring models.json") || strings.Contains(warn.String(), "global default model") {
		t.Errorf("the launch dropped the whole registry over an opt-in:\n%s", warn.String())
	}
}

func sroiEnvValue(env []config.EnvVar, key string) string {
	for _, e := range env {
		if e.Key == key {
			return e.Value
		}
	}
	return ""
}

func TestSubagentRouteOptIn_StatusToleratesAHandEditedBadOptIn(t *testing.T) {
	f := sroiNewFactory(t)
	sroiHandEdit(t, f.root, sroiHandEditedModels)
	t.Chdir(f.root)
	asOperator(t)

	doc := srsStatusDoc(t)
	if why := srsString(doc, "route_eligible_steps_unavailable_because"); why != "" {
		t.Errorf("status says no opted-in step is known: %s", why)
	}
	steps := srsList(t, doc, "route_eligible_steps")
	if len(steps) != 2 {
		t.Errorf("route_eligible_steps has %d entries, want the 2 surviving opt-ins: %v", len(steps), steps)
	}
	raw, _ := json.Marshal(doc)
	if strings.Contains(string(raw), sroiCustomStep+" ") {
		t.Errorf("status --json lists the ignored padded id:\n%s", raw)
	}

	human := srsStatusHuman(t)
	sroiAssertNamesDrop(t, "the human status", human)
}

// The starter seed keeps a factory's opt-ins: an operator's initial models.json is its initial list.
func TestSanitizeSeed_ModelsHaikuSubagentStepsSurvive(t *testing.T) {
	in := []byte(`{"models":{"sonnet-5":{"ANTHROPIC_MODEL":"claude-sonnet-5"}},` +
		`"haiku_subagent_steps":{"design-v7":["phase-2-5-fidelity-verification"],"ultra-review":["phase-1-eligibility"]}}`)
	out, _, err := sanitizeSeed("models.json", in, t.TempDir())
	if err != nil {
		t.Fatalf("sanitizeSeed: %v", err)
	}
	var cfg config.ModelsConfig
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"design-v7": {"phase-2-5-fidelity-verification"}, "ultra-review": {"phase-1-eligibility"}}
	if !reflect.DeepEqual(cfg.HaikuSubagentSteps, want) {
		t.Errorf("seeded haiku_subagent_steps = %v, want %v", cfg.HaikuSubagentSteps, want)
	}
}
