package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const haikuLoadBase = `"default":"gw",` +
	`"models":{"gw":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:4000","ANTHROPIC_AUTH_TOKEN":"tok","ANTHROPIC_MODEL":"gw-main"},` +
	`"main":{"ANTHROPIC_MODEL":"claude-opus-4-5"}},` +
	`"agents":{"auditor":"gw","locator":"main"}`

func writeHaikuLoadDoc(t *testing.T, haikuSteps string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agentfactory"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	raw := `{` + haikuLoadBase + `,"haiku_subagent_steps":` + haikuSteps + `}`
	if err := os.WriteFile(ModelsConfigPath(dir), []byte(raw), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return dir
}

// A hand-edited models.json carrying a bad opt-in must still load every profile: the opt-in list is
// an optional cost list, and failing the whole registry on it moves every agent off its profile.
func TestLoadModelsConfig_BadHaikuSubagentStepsDroppedNotFatal(t *testing.T) {
	wantModels := map[string]map[string]string{
		"gw":   {"ANTHROPIC_BASE_URL": "http://127.0.0.1:4000", "ANTHROPIC_AUTH_TOKEN": "tok", "ANTHROPIC_MODEL": "gw-main"},
		"main": {"ANTHROPIC_MODEL": "claude-opus-4-5"},
	}
	wantAgents := map[string]string{"auditor": "gw", "locator": "main"}

	rows := []struct {
		name      string
		steps     string
		wantSteps map[string][]string
		dropNames []string
	}{
		{"repeated id keeps its first copy", `{"auditor":["verify-claims","verify-claims"],"locator":["locate-files"]}`,
			map[string][]string{"auditor": {"verify-claims"}, "locator": {"locate-files"}},
			[]string{`"auditor"`, `"verify-claims"`}},
		{"trailing-padded id is dropped, not trimmed", `{"auditor":["verify-claims "],"locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{`"auditor"`, `"verify-claims "`}},
		{"leading-padded id is dropped, not trimmed", `{"auditor":[" verify-claims"],"locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{`"auditor"`, `" verify-claims"`}},
		{"empty id is dropped", `{"auditor":[""],"locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{`"auditor"`, `""`}},
		{"empty agent key is dropped", `{"":["verify-claims"],"locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{"empty agent name"}},
		{"blank agent key is dropped", `{"  ":["verify-claims"],"locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{"empty agent name"}},
		{"mixed list keeps only its good ids", `{"auditor":["gather","verify-claims ","gather"],"locator":["locate-files"]}`,
			map[string][]string{"auditor": {"gather"}, "locator": {"locate-files"}},
			[]string{`"verify-claims "`, `"gather"`}},
		{"an agent value that is not a list of strings is dropped", `{"auditor":"verify-claims","locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{`"auditor"`}},
		{"a list holding a non-string is dropped", `{"auditor":[1],"locator":["locate-files"]}`,
			map[string][]string{"locator": {"locate-files"}},
			[]string{`"auditor"`}},
		{"a key that is not an object is dropped whole", `"verify-claims"`,
			nil,
			[]string{"haiku_subagent_steps"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			cfg, err := LoadModelsConfig(writeHaikuLoadDoc(t, row.steps))
			if err != nil {
				t.Fatalf("LoadModelsConfig failed the whole registry on a bad opt-in: %v", err)
			}
			if cfg.Default != "gw" || !reflect.DeepEqual(cfg.Models, wantModels) || !reflect.DeepEqual(cfg.Agents, wantAgents) {
				t.Errorf("the registry did not survive intact: default=%q models=%v agents=%v", cfg.Default, cfg.Models, cfg.Agents)
			}
			if len(row.wantSteps) == 0 {
				if len(cfg.HaikuSubagentSteps) != 0 {
					t.Errorf("HaikuSubagentSteps = %v, want none", cfg.HaikuSubagentSteps)
				}
			} else if !reflect.DeepEqual(cfg.HaikuSubagentSteps, row.wantSteps) {
				t.Errorf("HaikuSubagentSteps = %v, want %v", cfg.HaikuSubagentSteps, row.wantSteps)
			}
			if err := validateHaikuSubagentSteps(cfg.HaikuSubagentSteps); err != nil {
				t.Errorf("what load returns must pass the strict rule: %v", err)
			}
			dropped := cfg.HaikuSubagentStepsDropped()
			if len(dropped) == 0 {
				t.Fatal("no dropped-entry sentence was recorded")
			}
			all := strings.Join(dropped, "\n")
			for _, want := range append(row.dropNames, "haiku_subagent_steps") {
				if !strings.Contains(all, want) {
					t.Errorf("dropped sentences %q do not name %s", dropped, want)
				}
			}
		})
	}

	t.Run("a valid list records nothing", func(t *testing.T) {
		cfg, err := LoadModelsConfig(writeHaikuLoadDoc(t, `{"auditor":["gather","verify-claims"],"locator":["locate-files"]}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.HaikuSubagentStepsDropped(); len(got) != 0 {
			t.Errorf("a valid list recorded drops: %q", got)
		}
		if !cfg.HaikuSubagentStep("auditor", "verify-claims") || !cfg.HaikuSubagentStep("locator", "locate-files") {
			t.Errorf("valid opt-ins were lost: %v", cfg.HaikuSubagentSteps)
		}
	})
}

// The tolerance belongs to the opt-in list only: a real registry defect next to a bad opt-in still
// fails the load.
func TestLoadModelsConfig_BadHaikuStepsDoNotMaskOtherDefects(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `{"models":{"local":{"ANTHROPIC_BASE_URL":"http://x:1"}},"haiku_subagent_steps":{"auditor":["verify-claims "]}}`
	if err := os.WriteFile(ModelsConfigPath(dir), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadModelsConfig(dir)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_AUTH_TOKEN") {
		t.Errorf("an incomplete endpoint profile must still fail the load, got %v", err)
	}
}

// The write paths keep refusing every bad opt-in the load tolerates.
func TestSaveModelsConfig_RejectsBadHaikuSubagentSteps(t *testing.T) {
	rows := []struct {
		name  string
		steps map[string][]string
		want  string
	}{
		{"repeated id", map[string][]string{"auditor": {"verify-claims", "verify-claims"}}, "twice"},
		{"trailing-padded id", map[string][]string{"auditor": {"verify-claims "}}, "no surrounding whitespace"},
		{"leading-padded id", map[string][]string{"auditor": {" verify-claims"}}, "no surrounding whitespace"},
		{"empty id", map[string][]string{"auditor": {""}}, "no surrounding whitespace"},
		{"empty agent key", map[string][]string{"": {"verify-claims"}}, "empty agent name"},
		{"blank agent key", map[string][]string{"  ": {"verify-claims"}}, "empty agent name"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			cfg := &ModelsConfig{
				Models:             map[string]map[string]string{"main": {"ANTHROPIC_MODEL": "claude-opus-4-5"}},
				HaikuSubagentSteps: row.steps,
			}
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, ".agentfactory"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := ModelsConfigPath(dir)
			err := SaveModelsConfig(path, cfg)
			if err == nil || !errors.Is(err, ErrInvalidType) || !strings.Contains(err.Error(), row.want) {
				t.Errorf("SaveModelsConfig err = %v, want ErrInvalidType naming %q", err, row.want)
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Errorf("a refused save wrote models.json (stat err=%v)", statErr)
			}
			if err := ValidateModelsConfig(cfg); err == nil {
				t.Error("ValidateModelsConfig (the starter seed) accepted a bad opt-in")
			}
		})
	}
}
