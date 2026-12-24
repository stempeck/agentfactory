package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// decisionValidatorsFile is shared with the web module (Phase 3), which runs the same cases
// through its own validators; the root lane proves the root's checks agree with it.
const decisionValidatorsFile = "internal/cmd/testdata/decision-validators.json"

type decisionValidatorCases struct {
	Accept []string `json:"accept"`
	Reject []string `json:"reject"`
}

type decisionValidatorsFixture struct {
	Comment   string                 `json:"_comment"`
	ID        decisionValidatorCases `json:"id"`
	OptionKey decisionValidatorCases `json:"option_key"`
	FreeText  decisionValidatorCases `json:"free_text"`
}

func dlAny(cases []string, pred func(string) bool) bool {
	for _, c := range cases {
		if pred(c) {
			return true
		}
	}
	return false
}

func dlNonASCII(s string) bool {
	for _, r := range s {
		if r > utf8.RuneSelf-1 {
			return true
		}
	}
	return false
}

func TestDecisionValidators_RootReadsSharedFixture(t *testing.T) {
	path := filepath.Join(moduleRoot(t), decisionValidatorsFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("shared validator fixture: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var fx decisionValidatorsFixture
	if err := dec.Decode(&fx); err != nil {
		t.Fatalf("%s does not decode as {_comment, id, option_key, free_text}: %v", path, err)
	}

	sections := []struct {
		name  string
		cases decisionValidatorCases
		check func(string) error
	}{
		{"id", fx.ID, validateDecisionID},
		{"option_key", fx.OptionKey, validateDecisionOptionKey},
		{"free_text", fx.FreeText, validateDecisionText},
	}
	for _, s := range sections {
		if len(s.cases.Accept) == 0 || len(s.cases.Reject) == 0 {
			t.Errorf("%s: %d accept and %d reject cases; both must be non-empty", s.name, len(s.cases.Accept), len(s.cases.Reject))
		}
	}

	runes := utf8.RuneCountInString
	required := []struct {
		what  string
		cases []string
		pred  func(string) bool
	}{
		{"id accepts a 64-character id", fx.ID.Accept, func(c string) bool { return len(c) == 64 }},
		{"id rejects a 65-character id", fx.ID.Reject, func(c string) bool { return len(c) == 65 && !strings.ContainsAny(c[:1], "0123456789") }},
		{"id rejects a leading digit", fx.ID.Reject, func(c string) bool { return c != "" && c[0] >= '0' && c[0] <= '9' }},
		{"id rejects a non-ASCII rune", fx.ID.Reject, dlNonASCII},
		{"option_key accepts 32 characters", fx.OptionKey.Accept, func(c string) bool { return len(c) == 32 }},
		{"option_key rejects 33 characters", fx.OptionKey.Reject, func(c string) bool { return len(c) == 33 }},
		{"option_key rejects a non-ASCII rune", fx.OptionKey.Reject, dlNonASCII},
		{"free_text accepts 10000 runes", fx.FreeText.Accept, func(c string) bool { return runes(c) == 10000 }},
		{"free_text accepts 10000 multi-byte runes", fx.FreeText.Accept, func(c string) bool { return runes(c) == 10000 && len(c) > 10000 }},
		{"free_text rejects 10001 runes", fx.FreeText.Reject, func(c string) bool { return runes(c) == 10001 }},
		{"free_text accepts newline and tab", fx.FreeText.Accept, func(c string) bool { return strings.Contains(c, "\n") && strings.Contains(c, "\t") }},
		{"free_text accepts a non-ASCII rune", fx.FreeText.Accept, func(c string) bool { return dlNonASCII(c) && runes(c) < 100 }},
		{"free_text rejects a carriage return", fx.FreeText.Reject, func(c string) bool { return strings.Contains(c, "\r") }},
		{"free_text rejects 0x7f", fx.FreeText.Reject, func(c string) bool { return strings.Contains(c, "\x7f") }},
		{"free_text rejects another C0 control", fx.FreeText.Reject, func(c string) bool {
			return strings.ContainsFunc(c, func(r rune) bool { return r < 0x20 && r != '\t' && r != '\n' && r != '\r' })
		}},
		{"free_text rejects empty", fx.FreeText.Reject, func(c string) bool { return c == "" }},
	}
	for _, r := range required {
		if !dlAny(r.cases, r.pred) {
			t.Errorf("fixture lacks a boundary case: %s", r.what)
		}
	}

	for _, s := range sections {
		for _, c := range s.cases.Accept {
			if err := s.check(c); err != nil {
				t.Errorf("%s: accept case %q (%d runes) refused: %v", s.name, dlAbbrev(c), runes(c), err)
			}
		}
		for _, c := range s.cases.Reject {
			err := s.check(c)
			if err == nil {
				t.Errorf("%s: reject case %q (%d runes) accepted", s.name, dlAbbrev(c), runes(c))
				continue
			}
			// DD:697: the id message never echoes the value it refused.
			if s.name == "id" && err.Error() != dlDecisionIDRefuse {
				t.Errorf("id: reject case %q gave %q, want exactly %q", dlAbbrev(c), err.Error(), dlDecisionIDRefuse)
			}
		}
	}
}

func dlAbbrev(s string) string {
	if utf8.RuneCountInString(s) <= 40 {
		return s
	}
	r := []rune(s)
	return string(r[:20]) + "…" + string(r[len(r)-10:])
}
