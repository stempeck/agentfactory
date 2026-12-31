//go:build !integration

package cmd

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// CI's integration job is meant to run the integration tier (.github/workflows/test.yml), but a Go
// build tag only adds files to a build, so an untagged test file runs in both jobs. These files
// drive nothing but stubs and fakes: the integration job gains no coverage from them, only their
// time, so they carry //go:build !integration and run once, in the unit job.
//
// Test files that use a helper declared only in one of these carry the same tag and need no entry:
// if one loses it, the integration job's compile goes red.
var unitTierOnlyTestFiles = []string{
	"decision_intake_branches_test.go",
	"formula_ios_design_pro_test.go",
	"integrations_playwright_test.go",
	"publish_manifest_pro_test.go",
	"remoteonly_acceptance_script_pro_test.go",
	"webui_relaunch_test.go",
}

func TestStubOnlyTestFilesRunOnlyInTheUnitTier(t *testing.T) {
	unit := testGoFilesBuiltWithTags(t, "")
	integration := testGoFilesBuiltWithTags(t, "integration")
	for _, f := range unitTierOnlyTestFiles {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		if !slices.Contains(unit, f) {
			t.Errorf("the unit build does not compile %s, so its tests run in neither CI job", f)
		}
		if slices.Contains(integration, f) {
			t.Errorf("the integration build compiles %s, so its tests run in both CI jobs", f)
		}
	}
}

func testGoFilesBuiltWithTags(t *testing.T, tags string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-tags="+tags, "-f", `{{join .TestGoFiles "\n"}}`, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -tags=%s: %v", tags, err)
	}
	return strings.Fields(string(out))
}
