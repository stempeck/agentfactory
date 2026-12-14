package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

const slingRemoteonlyDeclaringTOML = `
formula = "ro-declares"
type = "workflow"
version = 1

[inputs.remoteonly]
description = "The formula's own remoteonly input"
type = "string"
required = false
default = "No"

[[steps]]
id = "s1"
title = "Step one"
description = "remoteonly={{remoteonly}}"
`

const slingRemoteonlySilentTOML = `
formula = "ro-silent"
type = "workflow"
version = 1

[[steps]]
id = "s1"
title = "Step one"
description = "keep {{remoteonly}} verbatim"
`

// slingRemoteonlyInstantiate builds a fresh factory per case: a second instantiate in the same agent
// dir is refused while the first formula is still active.
func slingRemoteonlyInstantiate(t *testing.T, formulaName, toml, state string, cliVars []string) (description string, carrier map[string]string) {
	t.Helper()
	mem := installMemStore(t)
	root, agentDir := createTestFormulaFactoryWithTOML(t, formulaName, "ro-agent", toml)
	if state != "" {
		if err := os.WriteFile(filepath.Join(root, ".agentfactory", ".remoteonly"), []byte(state+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var buf bytes.Buffer
	instanceID, stepIDs, _, err := instantiateFormulaWorkflow(InstantiateParams{
		Ctx:         t.Context(),
		FormulaName: formulaName,
		AgentName:   "ro-agent",
		Root:        root,
		WorkDir:     agentDir,
		CLIVars:     cliVars,
	}, &buf)
	if err != nil {
		t.Fatalf("instantiateFormulaWorkflow: %v", err)
	}

	step, err := mem.Get(t.Context(), stepIDs["s1"])
	if err != nil {
		t.Fatalf("store.Get(s1): %v", err)
	}
	return step.Description, slingRemoteonlyCarrier(t, mem, instanceID)
}

func slingRemoteonlyCarrier(t *testing.T, mem *memstore.Store, instanceID string) map[string]string {
	t.Helper()
	carriers, err := mem.List(t.Context(), issuestore.Filter{
		Labels:           []string{resolvedVarsInstanceLabel(instanceID)},
		IncludeAllAgents: true,
		IncludeClosed:    true,
	})
	if err != nil {
		t.Fatalf("list carriers: %v", err)
	}
	if len(carriers) != 1 {
		t.Fatalf("want exactly 1 resolved_vars carrier, got %d", len(carriers))
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(carriers[0].Description), &got); err != nil {
		t.Fatalf("carrier Description is not the resolved_vars JSON map: %q (%v)", carriers[0].Description, err)
	}
	return got
}

func TestSling_RemoteonlyInputIsTheFormulasOwn(t *testing.T) {
	for _, state := range []string{"", "on", "off"} {
		for _, tc := range []struct {
			name    string
			cliVars []string
			want    string
		}{
			{"cli-var", []string{"remoteonly=Yes"}, "Yes"},
			{"default", nil, "No"},
		} {
			t.Run("declared/state="+state+"/"+tc.name, func(t *testing.T) {
				desc, carrier := slingRemoteonlyInstantiate(t, "ro-declares", slingRemoteonlyDeclaringTOML, state, tc.cliVars)
				if desc != "remoteonly="+tc.want {
					t.Errorf("step description = %q, want %q", desc, "remoteonly="+tc.want)
				}
				if carrier["remoteonly"] != tc.want {
					t.Errorf("carrier[remoteonly] = %q, want %q (carrier %v)", carrier["remoteonly"], tc.want, carrier)
				}
			})
		}
	}

	anyRemoteonlyKey := regexp.MustCompile(`(?i)remoteonly`)
	for _, state := range []string{"on", "off"} {
		t.Run("undeclared/state="+state, func(t *testing.T) {
			desc, carrier := slingRemoteonlyInstantiate(t, "ro-silent", slingRemoteonlySilentTOML, state, nil)
			if !strings.Contains(desc, "{{remoteonly}}") {
				t.Errorf("step description = %q, want the literal {{remoteonly}} left in place", desc)
			}
			for k := range carrier {
				if anyRemoteonlyKey.MatchString(k) {
					t.Errorf("carrier has injected key %q (carrier %v)", k, carrier)
				}
			}
			if _, ok := carrier["default_branch"]; !ok {
				t.Errorf("carrier lacks default_branch, so the carrier read proves nothing (carrier %v)", carrier)
			}
		})
	}
}
