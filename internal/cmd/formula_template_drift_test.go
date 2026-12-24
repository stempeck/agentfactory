package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

func TestFormulaTemplateDrift(t *testing.T) {
	const (
		formulaDir  = "install_formulas"
		templateDir = "../templates/roles"
	)

	formulaFiles := listFormulas(t, formulaDir)

	for _, name := range formulaFiles {
		data, err := os.ReadFile(filepath.Join(formulaDir, name))
		if err != nil {
			t.Fatalf("read formula %s: %v", name, err)
		}
		f, err := formula.Parse(data)
		if err != nil {
			t.Fatalf("parse formula %s: %v", name, err)
		}

		tmplPath := filepath.Join(templateDir, f.Name+".md.tmpl")
		committed, err := os.ReadFile(tmplPath)
		if err != nil {
			if os.IsNotExist(err) {
				t.Errorf("formula %q has no committed template at %s — run agent-gen-all.sh", f.Name, tmplPath)
				continue
			}
			t.Fatalf("read template %s: %v", tmplPath, err)
		}

		regenerated := generateAgentTemplate(f, f.Name, "autonomous")

		if string(committed) != regenerated {
			t.Errorf("template drift: %s.md.tmpl does not match regenerated output from %s — run agent-gen-all.sh to resync", f.Name, name)
		}
	}

	entries, err := os.ReadDir(templateDir)
	if err != nil {
		t.Fatalf("read template dir %s: %v", templateDir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		tmplName := e.Name()
		if filepath.Ext(tmplName) != ".tmpl" {
			continue
		}
		baseName := strings.TrimSuffix(tmplName, ".md.tmpl")
		switch baseName {
		case "manager", "supervisor", "autonomous":
			continue
		}
		formulaPath := filepath.Join(formulaDir, baseName+".formula.toml")
		if _, err := os.Stat(formulaPath); os.IsNotExist(err) {
			t.Errorf("orphan template %s has no corresponding formula in %s", tmplName, formulaDir)
		}
	}
}

// templateSection returns text from "\n"+heading+"\n" to the next "\n## " (or EOF), or "" when absent.
func templateSection(text, heading string) string {
	start := strings.Index(text, "\n"+heading+"\n")
	if start < 0 {
		return ""
	}
	rest := text[start+1:]
	if end := strings.Index(rest[len(heading):], "\n## "); end >= 0 {
		return rest[:len(heading)+end]
	}
	return rest
}

// The Startup Protocol is left out on purpose: the generated agent's protocol is scoped to its own
// formula, so it differs from the generic text by design.
func TestAgentGenHandCopyMatchesAutonomousTemplate(t *testing.T) {
	gen := generateAgentTemplate(embeddedFormula(t, "fable-implement.formula.toml"), "fable-implement", "autonomous")
	raw, err := os.ReadFile("../templates/roles/autonomous.md.tmpl")
	if err != nil {
		t.Fatalf("read the generic autonomous template: %v", err)
	}
	for _, heading := range []string{"## Mail Protocol", "## Constraints", "## Memory Protocol"} {
		want := templateSection(string(raw), heading)
		got := templateSection(gen, heading)
		if want == "" || got == "" {
			t.Errorf("%s missing: in autonomous.md.tmpl=%t, in generateAgentTemplate=%t", heading, want != "", got != "")
			continue
		}
		if got != want {
			t.Errorf("generateAgentTemplate's %s differs from autonomous.md.tmpl's:\n got: %q\nwant: %q", heading, got, want)
		}
	}
}
