package config

import "testing"

var rendererPin788Keys = []string{"CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN", "CLAUDE_CODE_SESSION_KIND"}

// TestIsAFLaunchKey_RendererPinKeys pins D17: the renderer pin keys are af launch keys, so the
// launch builder never emits an integration's copy of them.
func TestIsAFLaunchKey_RendererPinKeys(t *testing.T) {
	for _, key := range rendererPin788Keys {
		if !IsAFLaunchKey(key) {
			t.Errorf("IsAFLaunchKey(%q) = false; af's launch line owns the renderer pin, so no integration may set it", key)
		}
	}
}

// TestManifestRefusesRendererPinKeys pins D17: an integration manifest naming a renderer pin key
// is refused exactly like the other af launch keys, at any value.
func TestManifestRefusesRendererPinKeys(t *testing.T) {
	for _, key := range rendererPin788Keys {
		for name, value := range map[string]string{
			"opt_out":  "0",
			"bg":       "bg",
			"empty":    "",
			"file_ref": "file:.agentfactory/secrets/x",
		} {
			t.Run(key+"/"+name, func(t *testing.T) { p724cWantLaunchKeyRefusal(t, key, value) })
		}
	}
}

// TestModelProfileMayNameRendererPinKeys is protective for D17: the pin keys are NOT identity
// keys, so a models.json profile naming them still validates (af's later export outranks it).
func TestModelProfileMayNameRendererPinKeys(t *testing.T) {
	for _, key := range rendererPin788Keys {
		if IsAFIdentityKey(key) {
			t.Errorf("IsAFIdentityKey(%q) = true; a profile naming it would be rejected outright", key)
		}
	}
	profile := map[string]string{
		"ANTHROPIC_MODEL":                      "claude-opus-4",
		"CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN": "0",
		"CLAUDE_CODE_SESSION_KIND":             "bg",
	}
	if err := validateModelProfile("classic", profile); err != nil {
		t.Errorf("a profile naming the renderer pin keys must still validate: %v", err)
	}
	cfg := &ModelsConfig{Default: "classic", Models: map[string]map[string]string{"classic": profile}}
	if err := ValidateModelsConfig(cfg); err != nil {
		t.Errorf("a models.json whose profile names the renderer pin keys must still validate: %v", err)
	}
}
