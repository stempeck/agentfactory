package web

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Issue #822 page-shape pins over the shipped shell: the nav tab's position, the filter groups'
// class (RL-22, D3), and the moved CSS block's palette (T17).

// TestDecisionsNav_BetweenDispatchAndPrototypes: the Decisions tab sits between Dispatch and
// Prototypes with no other nav anchor between, and it is routed like its neighbours.
func TestDecisionsNav_BetweenDispatchAndPrototypes(t *testing.T) {
	html := readAsset(t, filepath.Join(staticDir, "index.html"))
	at := map[string]int{}
	for _, id := range []string{"nav-dispatch", "nav-decisions", "nav-prototypes"} {
		if n := strings.Count(html, `id="`+id+`"`); n != 1 {
			t.Errorf("index.html: expected exactly one id=%q, found %d", id, n)
			continue
		}
		at[id] = decisionsTagStart(html, id)
	}
	if len(at) == 3 {
		d, x, p := at["nav-dispatch"], at["nav-decisions"], at["nav-prototypes"]
		if !(d < x && x < p) {
			t.Errorf("index.html: #nav-decisions must come after #nav-dispatch and before #nav-prototypes (offsets %d, %d, %d)", d, x, p)
		} else if n := len(regexp.MustCompile(`<a\b`).FindAllString(html[d+1:p], -1)); n != 1 {
			t.Errorf("index.html: exactly one anchor (#nav-decisions) may sit between #nav-dispatch and #nav-prototypes, found %d", n)
		}
		if tag := tagWithID(html, "nav-decisions"); !strings.Contains(tag, `data-route="decisions"`) {
			t.Errorf("index.html: #nav-decisions must carry data-route=\"decisions\" so the nav wiring and syncNav reach it, got %q", tag)
		}
	}
	if n := strings.Count(html, `data-route="decisions"`); n != 1 {
		t.Errorf("index.html: expected exactly one data-route=\"decisions\", found %d", n)
	}
	js := stripJSComments(readAsset(t, filepath.Join(staticDir, "app.js")))
	viewIDs := regexp.MustCompile(`var VIEW_IDS = \[[^\]]*\]`).FindString(js)
	if viewIDs == "" {
		t.Fatal("app.js: `var VIEW_IDS = [...]` not found")
	}
	if !strings.Contains(viewIDs, "'view-decisions'") {
		t.Errorf("app.js: VIEW_IDS must list 'view-decisions' so showView hides and shows it with the other views, got %s", viewIDs)
	}
}

var reDecisionsStringLit = regexp.MustCompile(`'(?:[^'\\\n]|\\.)*'|"(?:[^"\\\n]|\\.)*"`)

// decisionsSegViolations is the RL-22 check over content strings: wire() and syncFilterButtons()
// bind every `.seg button` to the Floor's status filter, so no Decisions control may carry the class
// token seg. view and dialog are the #view-decisions and #dc markup; code is the Decisions code of
// app.js (decisionsCode).
func decisionsSegViolations(view, dialog, code string) []string {
	var v []string
	if view == "" {
		v = append(v, `index.html has no id="view-decisions" section`)
	}
	if dialog == "" {
		v = append(v, `index.html has no id="dc" dialog`)
	}
	for name, markup := range map[string]string{"#view-decisions": view, "#dc": dialog} {
		for _, tag := range reDecisionsOpenTag.FindAllString(markup, -1) {
			if containsString(tagClasses(tag), "seg") {
				v = append(v, fmt.Sprintf("index.html: %s holds %s, which carries class seg — wire() binds every .seg button to the Floor's status filter", name, tag))
			}
		}
	}

	groups := map[string]string{}
	for _, loc := range reDecisionsOpenTag.FindAllStringIndex(view, -1) {
		tag := view[loc[0]:loc[1]]
		if !strings.Contains(tag, `role="group"`) {
			continue
		}
		ext := decisionsElementExtent(view, loc[0])
		for _, holds := range []string{`data-seg=`, `data-src=`, `data-loc=`} {
			if strings.Contains(ext, holds) && (groups[holds] == "" || len(ext) < len(groups[holds])) {
				groups[holds] = ext
			}
		}
	}
	for holds, want := range map[string]string{`data-seg=`: "d-seg", `data-src=`: "d-fgroup", `data-loc=`: "d-fgroup"} {
		ext := groups[holds]
		if ext == "" {
			v = append(v, fmt.Sprintf("#view-decisions has no role=\"group\" element holding the %s controls", strings.TrimSuffix(holds, "=")))
			continue
		}
		cls := tagClasses(reDecisionsOpenTag.FindString(ext))
		if !containsString(cls, want) {
			v = append(v, fmt.Sprintf("the %s group must carry class %s (D3), got %v", strings.TrimSuffix(holds, "="), want, cls))
		}
		if want == "d-fgroup" && containsString(cls, "d-seg") {
			v = append(v, fmt.Sprintf("the %s group must keep the approved d-fgroup toggle look, not d-seg (D3)", strings.TrimSuffix(holds, "=")))
		}
	}

	if code == "" {
		v = append(v, "app.js has no Decisions code (DecisionsViewModel, DecisionViewModel, decision/dc/d helpers)")
	} else if len(callArgs(code, "el")) == 0 {
		v = append(v, "the Decisions code of app.js calls el( nowhere — the class scan would be vacuous")
	}
	for _, lit := range reDecisionsStringLit.FindAllString(code, -1) {
		if containsString(strings.Fields(lit[1:len(lit)-1]), "seg") {
			v = append(v, fmt.Sprintf("app.js: the Decisions code passes the class token seg in %s — wire() would bind that control to the Floor's status filter", lit))
		}
	}
	return v
}

func decisionsMarkupOf(html, id string) string {
	if at := decisionsTagStart(html, id); at >= 0 {
		return decisionsElementExtent(html, at)
	}
	return ""
}

// TestDecisionsView_GroupsDoNotUseSegClass: no element of #view-decisions or #dc, and no class
// string the Decisions code builds, carries seg; the segment group is d-seg and the source and
// location groups keep d-fgroup (D3).
func TestDecisionsView_GroupsDoNotUseSegClass(t *testing.T) {
	html := readAsset(t, filepath.Join(staticDir, "index.html"))
	js := stripJSComments(readAsset(t, filepath.Join(staticDir, "app.js")))
	code, _, missing := decisionsCode(js)
	for _, m := range missing {
		t.Error(m)
	}
	for _, v := range decisionsSegViolations(decisionsMarkupOf(html, "view-decisions"), decisionsMarkupOf(html, "dc"), code) {
		t.Error(v)
	}
}

func TestDecisionsView_GroupsDoNotUseSegClass_SelfNegative(t *testing.T) {
	view := `<section id="view-decisions"><div class="filterbar d-filters">` +
		`<div class="d-seg" role="group" aria-label="Show decisions"><button type="button" data-seg="open">Open</button></div>` +
		`<div class="d-fgroup" role="group" aria-labelledby="d-src-l"><span id="d-src-l">Source</span><button class="d-toggle" data-src="MAIL">Mail</button></div>` +
		`<div class="d-fgroup" role="group" aria-labelledby="d-loc-l"><span id="d-loc-l">Location</span><button class="d-toggle" data-loc="pr">On a PR</button></div>` +
		`</div></section>`
	dialog := `<dialog class="d-counter" id="dc"><form></form></dialog>`
	code := "    var b = el('button', 'btn primary', 'Send to supervisor');\n"
	if v := decisionsSegViolations(view, dialog, code); len(v) != 0 {
		t.Errorf("the approved shape must pass, got %v", v)
	}
	if v := decisionsSegViolations(strings.Replace(view, `class="d-seg"`, `class="seg"`, 1), dialog, code); len(v) == 0 {
		t.Error("a segment group carrying class seg must be reported")
	}
	if v := decisionsSegViolations(strings.Replace(view, `class="d-fgroup" role="group" aria-labelledby="d-src-l"`, `class="d-seg" role="group" aria-labelledby="d-src-l"`, 1), dialog, code); len(v) == 0 {
		t.Error("a source group restyled as d-seg must be reported (D3)")
	}
	if v := decisionsSegViolations(view, dialog, "    var g = el('div', 'seg d-x');\n"); len(v) == 0 {
		t.Error("an el() class string carrying the seg token must be reported")
	}
	if v := decisionsSegViolations("", "", ""); len(v) < 3 {
		t.Errorf("absent markup and code must fail, not pass vacuously, got %v", v)
	}
}

var (
	reDecisionsRawColour = regexp.MustCompile(`(?i)\b(?:rgba?|hsla?)\(`)
	reDecisionsHexColour = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	reCSSComment         = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

const decisionsBanner = "DECISIONS PAGE"

// decisionsPaletteViolations scans main.css from the start of the comment holding the DECISIONS
// PAGE banner to the end of the file. Comments are stripped first because the banner itself names
// issue #822, which reDecisionsHexColour reads as a colour.
func decisionsPaletteViolations(css string) []string {
	at := strings.Index(css, decisionsBanner)
	if at < 0 {
		return []string{"main.css has no " + decisionsBanner + " banner — the Decisions block was not moved"}
	}
	if open := strings.LastIndex(css[:at], "/*"); open >= 0 {
		at = open
	}
	block := reCSSComment.ReplaceAllString(css[at:], "")
	var v []string
	for _, line := range strings.Split(block, "\n") {
		if hits := reDecisionsHexColour.FindAllString(line, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("raw hex %v in the Decisions block: %s", hits, strings.TrimSpace(line)))
		}
		if hits := reDecisionsRawColour.FindAllString(line, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("raw colour function %v in the Decisions block: %s", hits, strings.TrimSpace(line)))
		}
	}
	return v
}

// TestDecisionsPalette_NoRawColourInBlock: the moved Decisions block uses tokens only (T17).
func TestDecisionsPalette_NoRawColourInBlock(t *testing.T) {
	css := readAsset(t, filepath.Join(staticDir, "styles", "main.css"))
	for _, v := range decisionsPaletteViolations(css) {
		t.Error(v)
	}
}

func TestDecisionsPalette_NoRawColourInBlock_SelfNegative(t *testing.T) {
	head := ".app .filterbar{ background:rgba(11,10,20,.85); }\n"
	banner := "/* ====\n   DECISIONS PAGE · \"Halt Meters\" (issue #822, approved in iteration 2)\n   ==== */\n"
	clean := head + banner + ".app .d-sign{ background:var(--sign); }\n#view-decisions code, .d-counter code{ color:var(--neon-cyan); }\n"
	if v := decisionsPaletteViolations(clean); len(v) != 0 {
		t.Errorf("tokens only after the banner (raw colour before it, #822 inside it) must pass, got %v", v)
	}
	if v := decisionsPaletteViolations(clean + ".app .d-x{ color:#fff; }\n"); len(v) != 1 {
		t.Errorf("a planted #fff after the banner must be reported once, got %v", v)
	}
	for _, hex := range []string{"#fff8", "#ffffff80", "#11223344"} {
		if v := decisionsPaletteViolations(clean + ".app .d-x{ background:" + hex + "; }\n"); len(v) != 1 {
			t.Errorf("a planted %s after the banner must be reported once, got %v", hex, v)
		}
	}
	if v := decisionsPaletteViolations(clean + ".app .d-x{ background:rgba(0,0,0,.5); }\n"); len(v) != 1 {
		t.Errorf("a planted rgba( after the banner must be reported once, got %v", v)
	}
	if v := decisionsPaletteViolations(clean + ".app .d-x{ color:hsl(0 0% 100%); }\n"); len(v) != 1 {
		t.Errorf("a planted hsl( after the banner must be reported once, got %v", v)
	}
	if v := decisionsPaletteViolations(head); len(v) != 1 || !strings.Contains(v[0], "no "+decisionsBanner) {
		t.Errorf("a missing banner must be reported, got %v", v)
	}
}

var decisionsAliases = []string{"--meter-halt", "--meter-scan", "--meter-rephrase", "--meter-track", "--sign", "--fail"}

// TestDecisionsPalette_SixAliasesDeclared: the six Decisions tokens are aliases of existing
// accents, declared in an .app{ block, never new hues.
func TestDecisionsPalette_SixAliasesDeclared(t *testing.T) {
	css := reCSSComment.ReplaceAllString(readAsset(t, filepath.Join(staticDir, "styles", "variables.css")), "")
	blocks := regexp.MustCompile(`(?s)(?:^|[\s}])\.app\s*\{([^}]*)\}`).FindAllStringSubmatch(css, -1)
	if len(blocks) == 0 {
		t.Fatal("variables.css has no .app{ block")
	}
	for _, alias := range decisionsAliases {
		re := regexp.MustCompile(`(?m)(?:^|[\s;{])` + regexp.QuoteMeta(alias) + `\s*:\s*var\(--[\w-]+\)\s*;`)
		found := false
		for _, b := range blocks {
			if re.MatchString(b[1]) {
				found = true
			}
		}
		if !found {
			t.Errorf("variables.css: %s must be declared inside an .app{ block as var(--…), an alias of an existing token", alias)
		}
	}
}
