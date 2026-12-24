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

// decisionValidatorFixture decodes only the three rule sections this module's copies answer to; the
// root's test is the strict reader of the whole file.
type decisionValidatorFixture struct {
	ID        decisionValidatorCases `json:"id"`
	OptionKey decisionValidatorCases `json:"option_key"`
	FreeText  decisionValidatorCases `json:"free_text"`
}

type decisionValidatorCases struct {
	Accept []string `json:"accept"`
	Reject []string `json:"reject"`
}

// TestDecisionValidators_SharedFixture reads the SAME lists the root's decision validators are tested
// against, so a copy that drifts from the CLI on a listed value turns this lane red.
func TestDecisionValidators_SharedFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "cmd", "testdata", "decision-validators.json"))
	if err != nil {
		t.Fatalf("reading the shared decision-validators.json fixture: %v", err)
	}
	var fx decisionValidatorFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("decoding the shared decision-validators.json fixture: %v", err)
	}
	for name, c := range map[string]decisionValidatorCases{"id": fx.ID, "option_key": fx.OptionKey, "free_text": fx.FreeText} {
		if len(c.Accept) == 0 || len(c.Reject) == 0 {
			t.Fatalf("the shared fixture's %s section has an empty list: %+v", name, c)
		}
	}

	for _, id := range fx.ID.Accept {
		if err := ValidateDecisionID(id); err != nil {
			t.Errorf("ValidateDecisionID(%q) = %v, want accepted", id, err)
		}
	}
	for _, id := range fx.ID.Reject {
		err := ValidateDecisionID(id)
		if err == nil {
			t.Errorf("ValidateDecisionID(%q) = nil, want rejected", id)
			continue
		}
		if err.Error() != "decision id is not valid" {
			t.Errorf("ValidateDecisionID(%q) = %q, want %q", id, err, "decision id is not valid")
		}
		if id != "" && strings.Contains(err.Error(), id) {
			t.Errorf("ValidateDecisionID(%q) echoes the rejected value: %q", id, err)
		}
	}

	const choiceRefusal = "choice must match ^[A-Za-z0-9_-]{1,32}$"
	for _, key := range fx.OptionKey.Accept {
		if err := ValidateDecisionChoice(key); err != nil {
			t.Errorf("ValidateDecisionChoice(%q) = %v, want accepted", key, err)
		}
	}
	for _, key := range fx.OptionKey.Reject {
		err := ValidateDecisionChoice(key)
		if err == nil {
			t.Errorf("ValidateDecisionChoice(%q) = nil, want rejected", key)
			continue
		}
		if err.Error() != choiceRefusal {
			t.Errorf("ValidateDecisionChoice(%q) = %q, want %q (no echo of the value)", key, err, choiceRefusal)
		}
	}

	for _, field := range []string{"note", "asked", "guidance"} {
		for _, text := range fx.FreeText.Accept {
			if err := ValidateDecisionText(field, text); err != nil {
				t.Errorf("ValidateDecisionText(%q, %.40q) = %v, want accepted", field, text, err)
			}
		}
		for _, text := range fx.FreeText.Reject {
			err := ValidateDecisionText(field, text)
			if err == nil {
				t.Errorf("ValidateDecisionText(%q, %.40q) = nil, want rejected", field, text)
				continue
			}
			if !strings.HasPrefix(err.Error(), field) || strings.Contains(err.Error(), "mail body") {
				t.Errorf("ValidateDecisionText(%q, %.40q) = %q, want a refusal that names %s and not the mail body", field, text, err, field)
			}
		}
	}

	for _, tc := range []struct{ field, text, want string }{
		{"asked", "", "asked must not be empty"},
		{"note", strings.Repeat("x", 10001), "note must be at most 10000 characters"},
		{"guidance", "a\rb", "guidance: control characters other than newline and tab are not allowed"},
	} {
		if err := ValidateDecisionText(tc.field, tc.text); err == nil || err.Error() != tc.want {
			t.Errorf("ValidateDecisionText(%q, %.40q) = %v, want %q", tc.field, tc.text, err, tc.want)
		}
	}
}
