package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
)

const payload788Full = `{"session_id":"s788","model":{"display_name":"Opus 5.5"},"effort":{"level":"xhigh"},` +
	`"workspace":{"project_dir":"/p"},` +
	`"context_window":{"total_input_tokens":1000,"total_output_tokens":500,"context_window_size":200000,"used_percentage":25},` +
	`"cost":{"total_cost_usd":1.23,"total_duration_ms":3900000,"total_lines_added":10,"total_lines_removed":2}}`

// payload788NoLine1 carries no model, no directory and no cost-family line-1 figures, so every
// line-1 element drops while the context and cost rows survive.
const payload788NoLine1 = `{"session_id":"s788c",` +
	`"context_window":{"total_input_tokens":1000,"total_output_tokens":500,"context_window_size":200000,"used_percentage":25},` +
	`"cost":{"total_cost_usd":1.23}}`

var now788 = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

var sgr788 = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// name64788 is the longest name config.ValidateAgentName admits.
const name64788 = "fable-implement-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"

func render788(t *testing.T, root, payload, agent string, now time.Time) string {
	t.Helper()
	var out bytes.Buffer
	if err := runStatuslineRenderCore(&out, root, strings.NewReader(payload), agent, now, false); err != nil {
		t.Fatalf("render core must return nil, got: %v", err)
	}
	return out.String()
}

// paneLines788 is what an operator reads: the watchdog sentinel and the needle-defusing U+200B are
// zero-width, so both are removed before any visible-text assertion.
func paneLines788(out string) []string {
	trimmed := strings.TrimRight(out, "\n")
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	for i, l := range lines {
		lines[i] = strings.ReplaceAll(strings.ReplaceAll(l, statuslineSentinel, ""), zeroWidthSpace, "")
	}
	return lines
}

func firstLine788(out string) string {
	if lines := paneLines788(out); len(lines) > 0 {
		return lines[0]
	}
	return ""
}

func writeStatuslineConfig788(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(config.StatuslineConfigPath(root), []byte(body), 0o644); err != nil {
		t.Fatalf("write statusline.json: %v", err)
	}
}

// maximalPayload788 is the widest line 1 the renderer can produce: model plus effort, a directory
// past the 64-rune element cap, a 64-rune branch read off a real .git/HEAD, a diff and an elapsed.
func maximalPayload788(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "factory-root-agentfactory-worktrees-wt-0a1b2c-agents-fable-dir")
	branch := "af/fable-implement-b9591d-" + strings.Repeat("b", 38)
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"session_id":"s788max","model":{"display_name":"Opus 5.5"},"effort":{"level":"xhigh"},`+
		`"workspace":{"project_dir":%q},`+
		`"context_window":{"total_input_tokens":340000,"total_output_tokens":12000,"context_window_size":1000000,"used_percentage":35},`+
		`"cost":{"total_cost_usd":12.34,"total_duration_ms":3900000,"total_lines_added":1234,"total_lines_removed":567}}`, repo)
}

// TestStatuslineRender_LineOneLeadsWithPaneAgent pins KR-3 (D2, D7, D8) through the real render core:
// line 1 begins with the pane's own agent name, whatever the config, the alarms or the colour.
func TestStatuslineRender_LineOneLeadsWithPaneAgent(t *testing.T) {
	if len(name64788) != 64 || config.ValidateAgentName(name64788) != nil {
		t.Fatalf("name64788 must be a valid 64-char agent name, got %d chars (%v)", len(name64788), config.ValidateAgentName(name64788))
	}

	t.Run("a default config in a quiet factory", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		if line1 := firstLine788(render788(t, root, payload788Full, "worker", now788)); !strings.HasPrefix(line1, "worker | ") {
			t.Errorf("line 1 must begin %q, got %q", "worker | ", line1)
		}
	})

	t.Run("every alarm class raised", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		waRoster(t, root, "manager", "worker")
		x := newWaFixture()
		for _, a := range alarm788All {
			plantAlarm788(t, root, x, a)
		}
		if raised, _ := recoveryAlarms(root, x.now); len(raised) != len(alarm788All) {
			t.Fatalf("the fixture raised %d alarms, want %d: %+v", len(raised), len(alarm788All), raised)
		}
		if line1 := firstLine788(render788(t, root, payload788Full, "worker", x.now)); !strings.HasPrefix(line1, "worker | ") {
			t.Errorf("line 1 must begin %q with every alarm class raised, got %q", "worker | ", line1)
		}
	})

	t.Run("every line-1 element dropped", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		lines := paneLines788(render788(t, root, payload788NoLine1, "worker", now788))
		if len(lines) == 0 || lines[0] != "worker" {
			t.Errorf("the first line must be exactly %q when every line-1 element drops, got %q", "worker", lines)
		}
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "███") {
			t.Errorf("the context row must follow the name, got %q", lines)
		}
	})

	t.Run("a config electing only line-2 elements", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		writeStatuslineConfig788(t, root, `{"elements":["context","session","daily"]}`)
		lines := paneLines788(render788(t, root, payload788Full, "worker", now788))
		if len(lines) == 0 || lines[0] != "worker" {
			t.Errorf("the first line must be exactly %q under a line-2-only config, got %q", "worker", lines)
		}
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "███") {
			t.Errorf("the context row must follow the name, got %q", lines)
		}
	})

	t.Run("colour on", func(t *testing.T) {
		t.Setenv(noColorKey, "")
		root := enabledFactory(t)
		out := render788(t, root, payload788Full, "worker", now788)
		if !strings.ContainsRune(out, 0x1b) {
			t.Fatalf("colour is not on; the unpainted-lead assertion would be vacuous: %q", out)
		}
		if !strings.HasPrefix(out, "worker | ") {
			t.Errorf("a coloured pane must begin with the unpainted bytes %q, got %q", "worker | ", out)
		}
		stripped := sgr788.ReplaceAllString(out, "")
		if strings.ContainsRune(stripped, 0x1b) {
			t.Errorf("an escape that is not an SGR survived: %q", stripped)
		}
		if line1 := firstLine788(stripped); !strings.HasPrefix(line1, "worker | ") {
			t.Errorf("stripped line 1 must begin %q, got %q", "worker | ", line1)
		}
	})

	t.Run("a 64-char name and a maximal line 1 within 78 columns", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		line1 := firstLine788(render788(t, root, maximalPayload788(t), name64788, now788))
		runes := []rune(line1)
		if len(runes) <= 78 {
			t.Fatalf("line 1 is %d runes; the fixture does not reach the truncation it exists to test: %q", len(runes), line1)
		}
		if head := string(runes[:78]); !strings.HasPrefix(head, name64788+" | ") {
			t.Errorf("the first 78 columns do not begin with the full name and its separator:\n head: %q", head)
		}
	})

	t.Run("an empty element list", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		writeStatuslineConfig788(t, root, `{"elements":[]}`)
		if lines := paneLines788(render788(t, root, payload788Full, "worker", now788)); len(lines) != 1 || lines[0] != "worker" {
			t.Errorf(`{"elements":[]} must render exactly %q, got %q`, "worker", lines)
		}
	})
}

// renderVerb788 drives the RunE wrapper, the only place AF_ROLE is read. Its TTY guard returns early
// on a character-device stdin, which /dev/null is under go test, so a pipe stands in for it.
func renderVerb788(t *testing.T, payload string) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	saved := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = saved })
	if _, err := w.WriteString("{}"); err != nil {
		t.Fatalf("seeding stdin: %v", err)
	}
	w.Close()

	var out bytes.Buffer
	statuslineCmd.SetIn(strings.NewReader(payload))
	statuslineCmd.SetOut(&out)
	t.Cleanup(func() { statuslineCmd.SetOut(nil); statuslineCmd.SetIn(nil) })
	if err := runStatuslineRender(statuslineCmd); err != nil {
		t.Fatalf("render must never hard-error, got: %v", err)
	}
	return out.String()
}

// TestStatuslineRender_AFRoleLeadsLineOneThroughTheVerb pins KR-3 / D20: the name on the pane is the
// AF_ROLE the factory launched the session with, carried from the environment to line 1.
func TestStatuslineRender_AFRoleLeadsLineOneThroughTheVerb(t *testing.T) {
	enabledFactory(t)
	t.Setenv(noColorKey, "1")
	t.Setenv("AF_ROLE", "kr3-agent")

	out := renderVerb788(t, payload788Full)
	if out == "" {
		t.Fatal("the verb rendered nothing; the prefix assertion would be vacuous")
	}
	if line1 := firstLine788(out); !strings.HasPrefix(line1, "kr3-agent | ") {
		t.Errorf("line 1 must begin with AF_ROLE %q, got %q", "kr3-agent | ", line1)
	}
}

// TestStatuslineRender_PaneAgentSanitizedAndDefused pins D3 and the D18 seam: a valid name leads, a
// forged AF_ROLE costs zero bytes, a needle-shaped name is defused by the same scrub as every token,
// and an empty one leaves no orphan separator.
func TestStatuslineRender_PaneAgentSanitizedAndDefused(t *testing.T) {
	t.Run("a valid name leads", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		if line1 := firstLine788(render788(t, root, payload788Full, "worker", now788)); !strings.HasPrefix(line1, "worker | ") {
			t.Errorf("line 1 must begin %q, got %q", "worker | ", line1)
		}
	})

	t.Run("a forged AF_ROLE is omitted", func(t *testing.T) {
		enabledFactory(t)
		t.Setenv(noColorKey, "1")
		t.Setenv("AF_ROLE", "\x1b]0;PWN\x07evil\u200b\u2060")

		out := renderVerb788(t, payload788Full)
		if out == "" {
			t.Fatal("the verb rendered nothing; every assertion below would be vacuous")
		}
		if line1 := firstLine788(out); !strings.HasPrefix(line1, "Opus 5.5") {
			t.Errorf("a name ValidateAgentName refuses must cost zero bytes, so line 1 begins with the model; got %q", line1)
		}
		if strings.ContainsRune(out, 0x1b) || strings.ContainsRune(out, 0x07) {
			t.Errorf("an escape or BEL from AF_ROLE reached the pane: %q", out)
		}
		for _, leaked := range []string{"PWN", "evil"} {
			if strings.Contains(out, leaked) {
				t.Errorf("forged AF_ROLE text %q reached the pane: %q", leaked, out)
			}
		}
		for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			if strings.Count(line, statuslineSentinel) != 1 || !strings.HasSuffix(line, statuslineSentinel) ||
				strings.Count(line, "\u2060") != 1 {
				t.Errorf("each line must carry exactly one trailing sentinel and no forged one: %q", line)
			}
		}
	})

	t.Run("a needle-named agent is defused yet still leads", func(t *testing.T) {
		const needle = "unsupported_api_for_model"
		if config.ValidateAgentName(needle) != nil {
			t.Fatalf("%q must be a valid agent name for this leg", needle)
		}
		if bad, _, _ := detectErrorPattern(needle); !bad {
			t.Fatalf("%q must be a watchdog needle or the defuse leg proves nothing", needle)
		}
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		out := render788(t, root, payload788Full, needle, now788)
		if bad, cause, _ := detectErrorPattern(out); bad {
			t.Errorf("the rendered name tripped the watchdog: %s\n%q", cause, out)
		}
		if line1 := firstLine788(out); !strings.HasPrefix(line1, needle+" | ") {
			t.Errorf("the visible name must lead line 1, got %q", line1)
		}
	})

	t.Run("an empty agent leaves no leading separator", func(t *testing.T) {
		t.Setenv(noColorKey, "1")
		root := enabledFactory(t)
		line1 := firstLine788(render788(t, root, payload788Full, "", now788))
		if strings.HasPrefix(line1, " ") || strings.HasPrefix(line1, "|") {
			t.Errorf("an empty agent left a leading artifact: %q", line1)
		}
		if !strings.HasPrefix(line1, "Opus 5.5") {
			t.Errorf("an empty agent must leave line 1 beginning with the model, got %q", line1)
		}
	})
}

// TestRenderCore_PaneAgentLineCarriesSentinel pins DNC-1: a name-only line 1 is still a statusline
// line, so it carries the watchdog sentinel and stripStatuslineLines removes it before the hash.
func TestRenderCore_PaneAgentLineCarriesSentinel(t *testing.T) {
	for _, tc := range []struct{ name, cfg string }{
		{"an empty element list", `{"elements":[]}`},
		{"a line-2-only config", `{"elements":["context","session","daily"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(noColorKey, "1")
			root := enabledFactory(t)
			writeStatuslineConfig788(t, root, tc.cfg)
			out := render788(t, root, payload788Full, "worker", now788)

			if first := strings.SplitN(out, "\n", 2)[0]; first != "worker"+statuslineSentinel {
				t.Errorf("the name-only line 1 must be exactly the name plus the sentinel, got %q", first)
			}
			stripped := stripStatuslineLines(out)
			if strings.Contains(stripped, "worker") || strings.TrimSpace(stripped) != "" {
				t.Errorf("stripStatuslineLines must remove every rendered line, left %q", stripped)
			}
		})
	}
}
