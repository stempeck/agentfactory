package exec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoRoot walks up from the package dir (the test's CWD) to the directory that holds quickstart.sh.
//
// Copied from web/internal/telemetryview/telemetryview_test.go rather than shared: a _test.go helper
// in another package cannot be imported. The walk is how this module's test reaches the ROOT
// module's committed fixture — Go's module system gates imports, not os.ReadFile.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "quickstart.sh")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("could not locate quickstart.sh by walking up from %q", dir)
	return ""
}

// modelIDRule is the subset of the shared fixture this module's copy of the rule answers to. The
// modifier lists belong to the root's reducer; no web validator takes a modifier.
type modelIDRule struct {
	Accepted []string `json:"accepted"`
	Rejected []string `json:"rejected"`
}

// TestValidateTelemetryModel reads the SAME accept and reject lists the root's TestReducerModelIDRule
// reads, so a change to either copy of the rule that disagrees with a listed id turns its own lane
// red. Two hand-written lists would let the copies drift with both lanes green.
func TestValidateTelemetryModel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "cost", "testdata", "model-id-rule.json"))
	if err != nil {
		t.Fatalf("reading the shared model-id-rule.json fixture: %v", err)
	}
	var rule modelIDRule
	if err := json.Unmarshal(raw, &rule); err != nil {
		t.Fatalf("decoding the shared model-id-rule.json fixture: %v", err)
	}
	if len(rule.Accepted) == 0 || len(rule.Rejected) == 0 {
		t.Fatalf("the shared fixture has an empty list: %+v", rule)
	}
	for _, id := range rule.Accepted {
		if err := ValidateTelemetryModel(id); err != nil {
			t.Errorf("ValidateTelemetryModel(%q) = %v, want accepted", id, err)
		}
	}
	for _, id := range rule.Rejected {
		err := ValidateTelemetryModel(id)
		if err == nil {
			t.Errorf("ValidateTelemetryModel(%q) = nil, want rejected", id)
			continue
		}
		if id != "" && strings.Contains(err.Error(), id) {
			t.Errorf("ValidateTelemetryModel(%q) echoes the rejected value: %q", id, err.Error())
		}
	}

	hostile := "<script>alert(1)</script>"
	if err := ValidateTelemetryModel(hostile); err == nil || strings.Contains(err.Error(), "script") {
		t.Errorf("ValidateTelemetryModel(%q) = %v, want a refusal that does not echo the value", hostile, err)
	}
}

// TestValidateTelemetryStep pins the copied step rule: a run-line name, or two instance-rule parts
// joined by exactly one "/". The run-line names are the only values without a slash, because a bare
// step label is ambiguous across formulas.
func TestValidateTelemetryStep(t *testing.T) {
	valid := []string{
		"before_first_step", "between_steps", "after_last_step", "improvement",
		"fable-implement/load-context",
		"a/b",
		"Formula_9/step-2",
		strings.Repeat("a", 64) + "/" + strings.Repeat("b", 64),
	}
	for _, v := range valid {
		if err := ValidateTelemetryStep(v); err != nil {
			t.Errorf("ValidateTelemetryStep(%q) = %v, want nil", v, err)
		}
	}

	invalid := []string{
		"",
		"load-context",
		"unattributed",
		"loadcontext",
		"/load-context",
		"fable-implement/",
		"a/b/c",
		"1formula/step",
		"formula/-step",
		"formula/has space",
		"formula/has.dot",
		"formula/has'quote",
		strings.Repeat("a", 65) + "/b",
		"--requests",
		"between_steps\n",
	}
	for _, v := range invalid {
		err := ValidateTelemetryStep(v)
		if err == nil {
			t.Errorf("ValidateTelemetryStep(%q) = nil, want error", v)
			continue
		}
		if v != "" && strings.Contains(err.Error(), v) {
			t.Errorf("ValidateTelemetryStep(%q) echoes the rejected value: %q", v, err.Error())
		}
	}
}

// TestValidateTelemetryInstant pins the shape check: what the root's RFC 3339 parse accepts passes,
// within a 40-byte bound. The order of since and until is the root's refusal, not this one.
func TestValidateTelemetryInstant(t *testing.T) {
	valid := []string{
		"2026-11-20T00:00:00Z",
		"2026-11-20T00:00:00.000Z",
		"2026-11-20T09:15:00.123456789Z",
		"2026-11-20T09:15:00+05:30",
		"2026-11-20T09:15:00.123456789-08:00",
	}
	for _, v := range valid {
		if err := ValidateTelemetryInstant(v); err != nil {
			t.Errorf("ValidateTelemetryInstant(%q) = %v, want nil", v, err)
		}
	}

	invalid := []string{
		"",
		"2026-11-20",
		"2026-11-20 00:00:00Z",
		"2026-11-20t00:00:00z",
		"2026-11-20T00:00Z",
		"2026-13-20T00:00:00Z",
		"yesterday",
		"-x",
		"1732060800",
		// 41+ bytes that Go's RFC 3339 parse would accept: only the length bound refuses it.
		"2026-11-20T00:00:00.0000000000000000000000Z",
	}
	for _, v := range invalid {
		err := ValidateTelemetryInstant(v)
		if err == nil {
			t.Errorf("ValidateTelemetryInstant(%q) = nil, want error", v)
			continue
		}
		if v != "" && strings.Contains(err.Error(), v) {
			t.Errorf("ValidateTelemetryInstant(%q) echoes the rejected value: %q", v, err.Error())
		}
	}
}
