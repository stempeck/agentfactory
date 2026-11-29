package statusline

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stempeck/agentfactory/internal/config"
)

// The plain golden of TestRender_GoldenFixture2_1_212, restated so the zero-bytes legs below compare
// against a literal rather than against a second call that shares whatever the renderer does.
const golden788 = "Opus 4.8 | /home/dev/project/root | af/soldesign | +210 -47 | T 2m\n" +
	"████░░░░░░ 35% (352k/1.0M) | $ 12.34 · 487k tok | D $ 80.64 · 1.4M tok"

var daily788 = DailyTotals{CostUSD: 80.64, Tokens: 1400000, Sessions: 1}

// invalidAgents788 is every shape config.ValidateAgentName refuses that an ambient AF_ROLE can carry.
var invalidAgents788 = []string{
	"",
	"has space",
	"manager | ⚠ HALT x",
	"\x1b]0;PWN\x07evil",
	"\x1b]0;PWN\x07evil\u200b\u2060",
	strings.Repeat("a", 65),
	"watchdog",
}

// TestRender_PaneAgentLeadsLine1WhateverTheConfigSays pins KR-3 / D2 / D8 / D18: a valid agent name
// leads line 1 as `name | …`, and stands alone when no line-1 token survives.
func TestRender_PaneAgentLeadsLine1WhateverTheConfigSays(t *testing.T) {
	p := loadGoldenPayload(t)

	t.Run("the eight-element golden is untouched beneath it", func(t *testing.T) {
		golden := RenderWith(defaultCfg(), p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000})
		if golden != golden788 {
			t.Fatalf("the agent-less render drifted from the package golden; the comparison below would be against the wrong base:\n got: %q\nwant: %q", golden, golden788)
		}
		got := RenderWith(defaultCfg(), p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000, Agent: "worker"})
		if want := "worker | " + golden788; got != want {
			t.Errorf("the agent did not lead line 1 with the render otherwise byte-identical:\n got: %q\nwant: %q", got, want)
		}
		assertNoOrphanSeparators(t, got)
	})

	t.Run("a nil config renders the name alone", func(t *testing.T) {
		if got := RenderWith(nil, p, "af/soldesign", daily788, RenderOpts{Agent: "worker"}); got != "worker" {
			t.Errorf("a nil config must render exactly the agent name, got %q", got)
		}
	})

	t.Run("an empty element list renders the name alone", func(t *testing.T) {
		cfg := &config.StatuslineConfig{Elements: []string{}}
		if got := RenderWith(cfg, p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000, Agent: "worker"}); got != "worker" {
			t.Errorf(`{"elements":[]} must render exactly the agent name, got %q`, got)
		}
	})

	t.Run("a config electing only line-2 elements", func(t *testing.T) {
		cfg := &config.StatuslineConfig{Elements: []string{"context", "session", "daily"}}
		got := RenderWith(cfg, p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000, Agent: "worker"})
		lines := strings.Split(got, "\n")
		if lines[0] != "worker" {
			t.Errorf("line 1 must be exactly the agent name, got %q (whole render %q)", lines[0], got)
		}
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "████") {
			t.Errorf("line 2 must still be the context row beneath the name, got %q", got)
		}
		assertNoOrphanSeparators(t, got)
	})

	t.Run("every line-1 element dropped by an empty payload", func(t *testing.T) {
		got := RenderWith(defaultCfg(), Payload{}, "", DailyTotals{}, RenderOpts{SessionTokens: 487000, Agent: "worker"})
		lines := strings.Split(got, "\n")
		if lines[0] != "worker" {
			t.Errorf("line 1 must be exactly the agent name when every line-1 element drops, got %q (whole render %q)", lines[0], got)
		}
		if len(lines) != 2 || lines[1] != "487k tok" {
			t.Errorf("line 2 must still carry the surviving session half, got %q", got)
		}
	})
}

// TestRender_PaneAgentInvalidOrEmptyCostsZeroBytes pins D3: an empty name, or one ValidateAgentName
// refuses, adds zero bytes on every config shape, so every pre-existing golden stays true.
func TestRender_PaneAgentInvalidOrEmptyCostsZeroBytes(t *testing.T) {
	p := loadGoldenPayload(t)

	if got := RenderWith(defaultCfg(), p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000, Agent: ""}); got != golden788 {
		t.Errorf("an empty agent changed the golden render:\n got: %q\nwant: %q", got, golden788)
	}

	shapes := []struct {
		name string
		cfg  *config.StatuslineConfig
		opts RenderOpts
	}{
		{"default config", defaultCfg(), RenderOpts{SessionTokens: 487000}},
		{"default config coloured", defaultCfg(), RenderOpts{SessionTokens: 487000, Color: true}},
		{"nil config", nil, RenderOpts{SessionTokens: 487000}},
		{"empty element list", &config.StatuslineConfig{Elements: []string{}}, RenderOpts{SessionTokens: 487000}},
		{"line-2 only", &config.StatuslineConfig{Elements: []string{"context", "session", "daily"}}, RenderOpts{SessionTokens: 487000}},
	}
	for _, name := range invalidAgents788 {
		if name != "" && config.ValidateAgentName(name) == nil {
			t.Fatalf("fixture %q passes ValidateAgentName; it cannot pin the invalid-name leg", name)
		}
		for _, sh := range shapes {
			base := RenderWith(sh.cfg, p, "af/soldesign", daily788, sh.opts)
			withName := sh.opts
			withName.Agent = name
			if got := RenderWith(sh.cfg, p, "af/soldesign", daily788, withName); got != base {
				t.Errorf("%s: agent %q is not zero bytes:\n got: %q\nwant: %q", sh.name, name, got, base)
			}
		}
	}
}

// TestRenderColor_PaneAgentIsUnpaintedAndStripsToPlain pins D7: the name is never painted, so a
// coloured render begins with the plain bytes `name | ` and still reduces to the plain render.
func TestRenderColor_PaneAgentIsUnpaintedAndStripsToPlain(t *testing.T) {
	p := goldenStruct()
	colored := RenderWith(defaultCfg(), p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000, Color: true, Agent: "worker"})
	plain := RenderWith(defaultCfg(), p, "af/soldesign", daily788, RenderOpts{SessionTokens: 487000, Agent: "worker"})

	if !strings.ContainsRune(colored, 0x1b) {
		t.Fatalf("the coloured render carries no ESC byte; the assertions below would be vacuous: %q", colored)
	}
	if !strings.HasPrefix(colored, "worker | ") {
		t.Errorf("a coloured render must begin with the unpainted bytes %q, got %q", "worker | ", colored)
	}
	if residual := stripSGR(colored); strings.ContainsRune(residual, 0x1b) {
		t.Errorf("an SGR outside the palette survived stripSGR: %q", residual)
	}
	if got := stripSGR(colored); got != plain {
		t.Errorf("stripSGR(coloured) != plain:\n strip: %q\n plain: %q", got, plain)
	}
}

// TestRenderColor_PaletteHasNoAlertSGR pins D7 / D19: the alarm's bright red leaves the palette with
// the alarm, and no name colour replaces it.
func TestRenderColor_PaletteHasNoAlertSGR(t *testing.T) {
	for _, code := range paletteSGR {
		if code == "\x1b[91m" {
			t.Errorf("paletteSGR still registers the alarm SGR %q", code)
		}
	}
}

// TestRender_PaneAgentSurvives78ColumnTruncation pins KR-3 at the grid: Claude pads the statusline 2
// columns into an 80-column pane and right-truncates it, so a maximal 64-char name plus a maximal
// line 1 must still show the whole name and its separator within the first 78 runes.
func TestRender_PaneAgentSurvives78ColumnTruncation(t *testing.T) {
	name := "fable-implement-" + strings.Repeat("x", 48)
	if len(name) != 64 || config.ValidateAgentName(name) != nil {
		t.Fatalf("fixture name must be a valid 64-char agent name, got %d chars (%v)", len(name), config.ValidateAgentName(name))
	}
	dir := "/home/dev/af/agentfactory/.agentfactory/worktrees/wt-b9591d/abc"
	if n := utf8.RuneCountInString(dir); n != 63 {
		t.Fatalf("fixture dir must be 63 runes, got %d", n)
	}
	branch := "af/fable-implement-b9591d-" + strings.Repeat("b", 38)

	p := goldenStruct()
	p.Model.DisplayName = "Opus 5.5"
	p.Effort.Level = "xhigh"
	p.Workspace.ProjectDir = dir
	p.Cost.TotalLinesAdded = 1234
	p.Cost.TotalLinesRemoved = 567
	p.Cost.TotalDurationMS = 3900000

	line1 := strings.SplitN(RenderWith(defaultCfg(), p, branch, daily788, RenderOpts{SessionTokens: 487000, Agent: name}), "\n", 2)[0]
	runes := []rune(line1)
	if len(runes) <= 78 {
		t.Fatalf("line 1 is %d runes; the fixture does not reach the truncation it exists to test: %q", len(runes), line1)
	}
	if head := string(runes[:78]); !strings.HasPrefix(head, name+" | ") {
		t.Errorf("the first 78 columns do not begin with the full name and its separator:\n head: %q", head)
	}
}
