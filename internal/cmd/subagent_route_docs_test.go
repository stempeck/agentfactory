//go:build !integration

package cmd

import (
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

func srDocFlat(s string) string { return strings.Join(strings.Fields(s), " ") }

func srDocSection(t *testing.T, doc, start, end string) string {
	t.Helper()
	i := strings.Index(doc, start)
	if i < 0 {
		t.Fatalf("doc has no %q", start)
	}
	j := strings.Index(doc[i:], end)
	if j < 0 {
		t.Fatalf("doc has no %q after %q", end, start)
	}
	return srDocFlat(doc[i : i+j])
}

// The opt-in procedure an operator follows: an edit to models.json makes every gateway coverage
// record stale, and a hand-edited bad entry loads but is ignored.
func TestUsingTokenomics_OptInProcedure(t *testing.T) {
	section := srDocSection(t, g4ReadRepoDoc(t, "USING_TOKENOMICS.md"), "**Opting steps in.**", "**The switch.**")
	for _, want := range []string{
		"On a gateway profile, run `af config models check <profile>` after this edit",
		"`coverage-unknown`",
		"`af config models show`",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the opt-in procedure does not say %q:\n%s", want, section)
		}
	}
}

// The route's per-agent files live under the agent's directory, so two hook calls of one launch never
// look in different places.
func TestUsingTokenomics_RouteFileLivesUnderTheAgentDirectory(t *testing.T) {
	doc := srDocFlat(g4ReadRepoDoc(t, "USING_TOKENOMICS.md"))
	if strings.Contains(doc, "two hook calls ran in different working directories") {
		t.Error("USING_TOKENOMICS.md still says a routed launch reads unconfirmed when its hook calls ran in different working directories")
	}
	if strings.Contains(doc, "At a worktree root `.runtime` is a link to the factory root's `.runtime`") {
		t.Error("USING_TOKENOMICS.md still carries the shared worktree-root route-file residual")
	}
	if !strings.Contains(doc, "leaves under the agent's directory") {
		t.Error("USING_TOKENOMICS.md does not say the route file is left under the agent's directory")
	}
}

// The launch line owns the four host keys and a plugin [env] may not set them, whether or not token
// economics is on; an operator keeps one by declaring it in the profile.
func TestForceKeysDocumentedAsProfileOwned(t *testing.T) {
	models := srDocFlat(g4ReadRepoDoc(t, "USING_MODELS.md"))
	for _, doc := range []string{"USING_MODELS.md", "USING_PLUGINS.md", "USING_INTEGRATIONS.md"} {
		text := g4ReadRepoDoc(t, doc)
		for _, k := range config.SubagentRouteForceEnvVars {
			if !strings.Contains(text, k) {
				t.Errorf("%s does not name %s", doc, k)
			}
		}
	}
	for _, want := range []string{"declare it in the profile", "whether or not token economics is on", "`force-env`"} {
		if !strings.Contains(models, want) {
			t.Errorf("USING_MODELS.md does not say %q", want)
		}
	}
}

// The status sentence and the guide row agree: only the first key is known to drop a rewrite.
func TestUsingTokenomics_ForceKeyRowIsAPrecaution(t *testing.T) {
	doc := srDocFlat(g4ReadRepoDoc(t, "USING_TOKENOMICS.md"))
	if !strings.Contains(doc, "as a precaution") {
		t.Error("USING_TOKENOMICS.md does not say the other force keys are withheld as a precaution")
	}
}
