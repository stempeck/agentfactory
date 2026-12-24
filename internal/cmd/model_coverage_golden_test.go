//go:build !integration

package cmd

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
)

// TestModelCoverageWarning_Golden pins the whole launch-time coverage warning, byte for byte, for
// every branch it has. The other coverage tests match substrings, so a rewording of any branch, or
// a branch quietly falling through to the next one, would pass them all; this is what holds the
// text an operator sees on `af up` fixed while the record reading underneath it is refactored.
func TestModelCoverageWarning_Golden(t *testing.T) {
	const remedy = "; run `af config models check codex`"
	for _, tc := range []struct {
		name string
		// stage writes the coverage record (or not) into a factory whose models.json already exists.
		stage   func(t *testing.T, root string)
		want    string
		wantHit bool
	}{
		{
			name:    "absent",
			stage:   func(t *testing.T, root string) {},
			want:    `model "codex": no coverage check on record for this endpoint profile, so no class coverage is known` + remedy,
			wantHit: true,
		},
		{
			name: "unusable",
			stage: func(t *testing.T, root string) {
				writeCoverageFixture(t, root, "codex", "not json{{{")
			},
			want:    `model "codex": the coverage record is unusable, so no class coverage is known` + remedy,
			wantHit: true,
		},
		{
			name: "stale",
			stage: func(t *testing.T, root string) {
				path := writeCoverageFixture(t, root, "codex", coverageRecordJSON("codex", map[string]bool{"opus": true}))
				old := time.Now().Add(-72 * time.Hour)
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatalf("backdate the coverage record: %v", err)
				}
			},
			want:    `model "codex": the coverage check (2026-08-01T00:00:00Z) predates the current models.json, so its verdicts may no longer describe this profile` + remedy,
			wantHit: true,
		},
		{
			name: "empty",
			stage: func(t *testing.T, root string) {
				writeCoverageFixture(t, root, "codex", coverageRecordJSON("codex", map[string]bool{}))
			},
			want:    `model "codex": the last coverage check (2026-08-01T00:00:00Z) reached no verdicts, so no class coverage is known` + remedy,
			wantHit: true,
		},
		{
			name: "unserved",
			stage: func(t *testing.T, root string) {
				writeCoverageFixture(t, root, "codex", coverageRecordJSON("codex", map[string]bool{
					"opus": true, "fable-class": false, "haiku": false,
				}))
			},
			want:    `model "codex": last coverage check (2026-08-01T00:00:00Z) found fable-class, haiku NOT SERVED` + remedy,
			wantHit: true,
		},
		{
			name: "silent",
			stage: func(t *testing.T, root string) {
				writeCoverageFixture(t, root, "codex", coverageRecordJSON("codex", map[string]bool{
					"small/background": true, "opus": true, "sonnet": true, "haiku": true, "fable-class": true,
				}))
			},
			want:    "",
			wantHit: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinAmbientEndpoint(t, "")
			root := setupTestFactoryForDone(t, "manager")
			writeValidModels(t, root, gatewayLoopbackModels())
			tc.stage(t, root)

			got, hit := modelCoverageWarning(root, "codex")
			if got != tc.want || hit != tc.wantHit {
				t.Errorf("modelCoverageWarning(root, %q) =\n  (%q, %v)\nwant\n  (%q, %v)", "codex", got, hit, tc.want, tc.wantHit)
			}

			// The same text as the launch prints it, so the relay's prefix and newline are pinned too.
			wantPrinted := ""
			if tc.wantHit {
				wantPrinted = "warning: " + tc.want + "\n"
			}
			var warn bytes.Buffer
			if _, _, err := resolveLaunchModelEnv(root, "manager", config.AgentDir(root, "manager"), "codex", "", false, &warn); err != nil {
				t.Fatalf("a coverage warning must never block a launch; got err: %v", err)
			}
			if warn.String() != wantPrinted {
				t.Errorf("launch output =\n  %q\nwant\n  %q", warn.String(), wantPrinted)
			}
		})
	}
}
