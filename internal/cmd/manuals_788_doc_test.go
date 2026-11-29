package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	c788WindowOrAlarm = regexp.MustCompile(`\bWINDOW\b|(?i:\balarms?\b)`)
	// A placement ON the pane statusline: "on every agent's status line", "in the statusline", ...
	c788OnStatusLine = regexp.MustCompile(`(?i)\b(?:on|in|to)\s+(?:(?:every|each|all|any|the|an?|its|their|this)\s+)?(?:agents?(?:'s|s'|')?\s+)?(?:own\s+)?(?:pane(?:'s)?\s+)?status[ -]?lines?\b`)
	c788Negated      = regexp.MustCompile(`(?i)\b(?:not|never|nor|no longer)\s*,?\s*$`)
	c788Negation     = regexp.MustCompile(`(?i)\b(?:no|not|never|nor|none|without|cannot)\b|n't\b`)
	c788AfVerbSpan   = regexp.MustCompile("`af [^`]*`")
	c788WindowClass  = regexp.MustCompile(`\bWINDOW\b`)
)

// c788PositiveStatusLinePlacement returns the first un-negated "on/in the status line" placement in s.
func c788PositiveStatusLinePlacement(s string) (string, bool) {
	for _, m := range c788OnStatusLine.FindAllStringIndex(s, -1) {
		if !c788Negated.MatchString(s[:m[0]]) {
			return s[m[0]:m[1]], true
		}
	}
	return "", false
}

// TestUsingRecovery_NoAlarmClaimedOnAgentStatusLine pins KR-7 (D23, D19): USING_RECOVERY.md no longer puts the
// WINDOW alarm on agents' status lines, and still says where it does appear.
func TestUsingRecovery_NoAlarmClaimedOnAgentStatusLine(t *testing.T) {
	sentences := t5RecoverySentences(t)

	t.Run("no alarm is placed on agents' status lines", func(t *testing.T) {
		for _, s := range sentences {
			if strings.Contains(strings.ToLower(s), "every agent's status line") {
				t.Errorf("USING_RECOVERY.md still claims an alarm on every agent's status line:\n%s", s)
				continue
			}
			if !c788WindowOrAlarm.MatchString(s) {
				continue
			}
			if placed, ok := c788PositiveStatusLinePlacement(s); ok {
				t.Errorf("USING_RECOVERY.md pairs the WINDOW alarm with the pane statusline (%q):\n%s", placed, s)
			}
		}
	})

	t.Run("the WINDOW alarm still appears at af up and in af statusline status", func(t *testing.T) {
		for _, s := range sentences {
			if c788WindowClass.MatchString(s) && strings.Contains(s, "`af up`") && strings.Contains(s, "`af statusline status`") {
				return
			}
		}
		t.Error("no sentence of USING_RECOVERY.md says the `WINDOW` alarm appears at `af up` and in `af statusline status`")
	})
}

// TestUsingTelemetry_FirstLineLeadsWithAgentName pins KR-7 (D23, D2, D19): the "Session statusline" section says
// line 1 begins with the running agent's name, `{"elements":[]}` renders only that name, and no alarm is in the pane.
func TestUsingTelemetry_FirstLineLeadsWithAgentName(t *testing.T) {
	const heading = "## Session statusline"
	section, ok := dcSectionTitled(dcReadRepoFile(t, "USING_TELEMETRY.md"), heading)
	if !ok {
		t.Fatalf("USING_TELEMETRY.md has no %q section", heading)
	}
	sentences := t5Sentences(section)

	t.Run("the first line begins with the agent's name", func(t *testing.T) {
		leads := regexp.MustCompile(`(?i)(?:\bfirst\b|\b(?:line|row) 1\b).*\b(?:begins|starts|leads|opens)\s+with\b.*(?:\bname\b.*\bagent\b|\bagent(?:'s)?\s+(?:own\s+)?name\b)`)
		for _, s := range sentences {
			if leads.MatchString(s) {
				return
			}
		}
		t.Error("no sentence of the Session statusline section says the first line begins with the name of the agent running in that pane")
	})

	t.Run(`{"elements":[]} renders only the agent name`, func(t *testing.T) {
		empty := regexp.MustCompile(`\{\s*"elements"\s*:\s*\[\s*\]\s*\}`)
		names := regexp.MustCompile(`(?i)\bagent(?:'s)?\b.*\bname\b|\bname\b.*\bagent\b`)
		var found bool
		for _, s := range sentences {
			if !empty.MatchString(s) {
				continue
			}
			found = true
			if strings.Contains(strings.ToLower(s), "render nothing") {
				t.Errorf(`the {"elements":[]} sentence still says "render nothing", but the agent name survives it:`+"\n%s", s)
			}
			if !names.MatchString(s) {
				t.Errorf(`the {"elements":[]} sentence does not say the agent name is still rendered:`+"\n%s", s)
			}
		}
		if !found {
			t.Error(`the Session statusline section no longer names the {"elements":[]} document`)
		}
	})

	t.Run("no sentence claims an alarm appears in the pane", func(t *testing.T) {
		alarm := regexp.MustCompile(`⚠|\bHALT\b|(?i:\balarms?\b|\balerts?\b)`)
		pane := regexp.MustCompile(`(?i)\b(?:pane|status ?line|first line|line 1|row)s?\b`)
		for _, s := range sentences {
			bare := c788AfVerbSpan.ReplaceAllString(s, "")
			if alarm.MatchString(bare) && pane.MatchString(bare) && !c788Negation.MatchString(bare) {
				t.Errorf("the Session statusline section claims a factory alarm appears in the pane:\n%s", s)
			}
		}
	})
}

// TestUsingAgentfactory_WheelScrollsPaneHistoryAndSaysHowToLeave pins KR-7 (D23): under the classic renderer the
// wheel enters tmux copy-mode over the pane history, and the entry says how to get back.
func TestUsingAgentfactory_WheelScrollsPaneHistoryAndSaysHowToLeave(t *testing.T) {
	var entry string
	for _, s := range dcSections(dcReadRepoFile(t, "USING_AGENTFACTORY.md"), 3) {
		if regexp.MustCompile(`(?i)\bmouse wheel\b`).MatchString(s.heading) {
			entry = dcFlat(strings.ReplaceAll(s.body, "’", "'"))
			break
		}
	}
	if entry == "" {
		t.Fatal("USING_AGENTFACTORY.md has no `### Mouse wheel …` troubleshooting entry")
	}
	if strings.Contains(entry, "Claude's own conversation view") {
		t.Errorf("the mouse-wheel entry still says the wheel scrolls Claude's own conversation view:\n%s", entry)
	}
	if !regexp.MustCompile(`(?i)\bcopy-mode\b`).MatchString(entry) {
		t.Errorf("the mouse-wheel entry does not say the wheel scrolls the pane history in tmux copy-mode:\n%s", entry)
	}
	if !strings.Contains(entry, "`q`") {
		t.Errorf("the mouse-wheel entry does not name `q` as the way back to the live view:\n%s", entry)
	}
	if issue := regexp.MustCompile(`#\d{2,}`).FindString(entry); issue != "" {
		t.Errorf("the mouse-wheel entry cites %s; the operator manual carries no issue numbers:\n%s", issue, entry)
	}
}

// TestOperatorManuals_MakeNoPaneAlarmClaims pins KR-7's scope (D23, D19): no operator-facing manual describes the
// pane alarm that #788 removes.
func TestOperatorManuals_MakeNoPaneAlarmClaims(t *testing.T) {
	root := findModuleRoot(t)
	manuals, err := filepath.Glob(filepath.Join(root, "USING_*.md"))
	if err != nil {
		t.Fatal(err)
	}
	manuals = append(manuals, filepath.Join(root, "README.md"))
	if len(manuals) < 3 {
		t.Fatalf("found only %v; the sweep would pass vacuously", manuals)
	}
	forbidden := map[string]*regexp.Regexp{
		"⚠ HALT":                       regexp.MustCompile(`⚠ HALT`),
		"leading class":                regexp.MustCompile(`(?i)\bleading class\b`),
		"on every agent's status line": regexp.MustCompile(`(?i)\bon every agent'?s status ?line`),
	}
	for _, path := range manuals {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		// Joined across blockquote markers and line wraps, so a phrase split over two lines is still one phrase.
		flat := strings.Join(t5Sentences(string(data)), ". ")
		for phrase, re := range forbidden {
			if re.MatchString(flat) {
				t.Errorf("%s still says %q", filepath.Base(path), phrase)
			}
		}
	}
}

// TestRapidSoldesignStallCheckUnchanged pins DNC-3 (protective): the formula's own stall check reads the visible
// grid of a frozen agent, and #788 leaves that line alone.
func TestRapidSoldesignStallCheckUnchanged(t *testing.T) {
	const check = `tmux capture-pane -p -t "af-<agent>" | grep -v '^[[:space:]]*$' | tail -15 | grep -qE 'API Error|reached your .* limit|usage limit'`
	want := "if `" + check + "`,"
	for _, line := range strings.Split(dcReadRepoFile(t, "internal/cmd/install_formulas/rapid-soldesign-plan.formula.toml"), "\n") {
		if strings.TrimSpace(line) == want {
			return
		}
	}
	t.Errorf("rapid-soldesign-plan.formula.toml no longer carries its stall-check line:\n%s", want)
}
