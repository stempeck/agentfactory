package cmd

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

// The operator's model configuration can reroute fable-review's Phase 9 gap-hunter, so the formula must
// not promise that sub-agent the session's model anywhere it describes spawning or re-spawning it.
func TestFableReviewGapHunterDefersToModelConfiguration(t *testing.T) {
	const name = "fable-review.formula.toml"
	copies := map[string]string{
		"source":    "install_formulas/" + name,
		"installed": "../../.agentfactory/store/formulas/" + name,
	}
	sessionModelPromise := regexp.MustCompile(`(?i)inherit\s+(this\s+session's|the\s+session)\s+model`)
	for label, path := range copies {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if m := sessionModelPromise.FindAllString(string(raw), -1); len(m) > 0 {
			t.Errorf("the %s copy still promises a sub-agent the session model: %q", label, m)
		}
		f, err := formula.ParseFile(path)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		var desc string
		for _, s := range f.Steps {
			if s.ID == "phase-9-self-audit" {
				desc = strings.Join(strings.Fields(s.Description), " ")
			}
		}
		if desc == "" {
			t.Fatalf("the %s copy has no phase-9-self-audit step", label)
		}
		for _, want := range []string{"with no model parameter or alias", "the operator's model configuration decides what runs it"} {
			if !strings.Contains(desc, want) {
				t.Errorf("the %s copy's phase-9-self-audit lacks Phase 3's model wording %q", label, want)
			}
		}
	}
}
