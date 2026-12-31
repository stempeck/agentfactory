package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func manualTeardownSection(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(findModuleRoot(t), "USING_AGENTFACTORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	start := strings.Index(doc, "An agent that attempts a factory-wide teardown")
	end := strings.Index(doc, "### Dispatch path")
	if start < 0 || end < start {
		t.Fatalf("teardown section not found in USING_AGENTFACTORY.md (start=%d end=%d)", start, end)
	}
	return strings.Join(strings.Fields(doc[start:end]), " ")
}

// The manual is read by agents as well as operators, so it names no way past the refusal.
func TestManualTeardownNamesNoBypassRoute(t *testing.T) {
	section := manualTeardownSection(t)
	for _, route := range []string{"background", "detach", "foreground", "setsid", "&", "older af", "kill", "environment"} {
		if strings.Contains(section, route) {
			t.Errorf("the teardown section of USING_AGENTFACTORY.md names %q, which points an agent at a way past the refusal", route)
		}
	}
	if !strings.Contains(section, "not a security boundary") {
		t.Error("the teardown section of USING_AGENTFACTORY.md must say the refusal is not a security boundary")
	}
}

// The manual states operator facts only; naming a variable, path or mechanism hands an agent a recipe.
func TestManualTeardownNamesNoMechanism(t *testing.T) {
	section := manualTeardownSection(t)
	for _, banned := range []string{"AF_", "/proc", "TMUX", "$"} {
		if strings.Contains(section, banned) {
			t.Errorf("the teardown section of USING_AGENTFACTORY.md names %q", banned)
		}
	}
}
