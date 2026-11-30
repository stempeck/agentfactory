package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckedInSubscriptionYamlIsSubscriptionShaped pins what makes the subscription file usable at
// all on the pinned LiteLLM: every lane is a chatgpt/responses/ backend (the Responses route the
// Codex backend serves) and the yaml names the af-owned hook, without which the Codex backend refuses
// every Claude Code turn ("System messages are not allowed"; ADR-024).
func TestCheckedInSubscriptionYamlIsSubscriptionShaped(t *testing.T) {
	moduleRoot := findModuleRoot(t)
	yamlBytes, err := os.ReadFile(filepath.Join(moduleRoot, ".agentfactory", "litellm.codex-subscription.yaml"))
	if err != nil {
		t.Fatalf("read checked-in .agentfactory/litellm.codex-subscription.yaml: %v", err)
	}
	for _, e := range parseLitellmModeEntries(t, yamlBytes) {
		if !strings.HasPrefix(e.backend, "chatgpt/responses/") {
			t.Errorf("entry %q routes to %q; every subscription lane must be chatgpt/responses/<id>", e.name, e.backend)
		}
	}
	if !strings.Contains(string(yamlBytes), "callbacks: af_codex_compat.proxy_handler_instance") {
		t.Error("the subscription yaml must name af_codex_compat.proxy_handler_instance under litellm_settings.callbacks")
	}
}

// TestSubscriptionSeedMatchesCheckedInSubscriptionYaml pins the subscription seed quickstart writes
// on a fresh bootstrap to the checked-in .agentfactory/litellm.codex-subscription.yaml, entry for
// entry (model_name → backend). The seed is written only when the file is absent, so a lane or
// alias added to the checked-in copy alone never reaches a freshly seeded gateway, which then
// refuses every agent whose profile names it.
func TestSubscriptionSeedMatchesCheckedInSubscriptionYaml(t *testing.T) {
	moduleRoot := findModuleRoot(t)

	if !strings.Contains(setupLitellmSource(t, moduleRoot), `if _ensure_mode_yaml "codex-subscription"; then`) {
		t.Fatal("setup_litellm no longer gates the subscription seed on _ensure_mode_yaml; an operator's existing file must never be overwritten")
	}

	checkedIn, err := os.ReadFile(filepath.Join(moduleRoot, ".agentfactory", "litellm.codex-subscription.yaml"))
	if err != nil {
		t.Fatalf("read checked-in .agentfactory/litellm.codex-subscription.yaml: %v", err)
	}
	count := func(yaml string) map[string]int {
		pairs := map[string]int{}
		for _, e := range parseLitellmSeedEntries(t, yaml) {
			pairs[e.name+" → "+e.backend]++
		}
		return pairs
	}
	seed := count(string(subscriptionSeedFileContent(t, moduleRoot)))
	want := count(string(checkedIn))

	for pair, n := range want {
		if seed[pair] != n {
			t.Errorf("the subscription seed has %d of %q, the checked-in litellm.codex-subscription.yaml has %d", seed[pair], pair, n)
		}
	}
	for pair, n := range seed {
		if _, ok := want[pair]; !ok {
			t.Errorf("the subscription seed has %d of %q, which the checked-in litellm.codex-subscription.yaml lacks", n, pair)
		}
	}

	seedRouter := yamlBlockSettings(string(subscriptionSeedFileContent(t, moduleRoot)), "router_settings")
	wantRouter := yamlBlockSettings(string(checkedIn), "router_settings")
	if len(wantRouter) == 0 {
		t.Fatal("the checked-in litellm.codex-subscription.yaml declares no router_settings to compare against")
	}
	if strings.Join(seedRouter, "\n") != strings.Join(wantRouter, "\n") {
		t.Errorf("the subscription seed's router_settings %q differ from the checked-in copy's %q; a freshly seeded gateway runs on LiteLLM's default timeout", seedRouter, wantRouter)
	}
}
