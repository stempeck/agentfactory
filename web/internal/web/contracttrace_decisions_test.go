package web

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Issue #822 (RL-23, T15): the Decisions page's design contract traced against the shipped shell. It
// is the third contract in this package; like the other two its path is hardcoded, never a glob
// (TestFormulaContractTrace_PathIsNotAGlob), and its bindings go through the one traceContract.
var decisionsContractPath = filepath.Join("..", "..", "..", ".designs", "822-decisions", "final", "design-contract.yaml")

// Eleven contract screens render as states of two shipped hosts: the view section and the counter
// dialog. traceContract requires each host exactly once in index.html.
var decisionsScreenSections = map[string]string{
	"decisions-queue":             "view-decisions",
	"decisions-decided":           "view-decisions",
	"decisions-decide":            "dc",
	"decisions-decide-no-options": "dc",
	"decisions-rephrase":          "dc",
	"decisions-sent":              "dc",
	"decisions-decided-item":      "dc",
	"decisions-all-clear":         "view-decisions",
	"decisions-offline":           "view-decisions",
	"decisions-unreadable":        "view-decisions",
	"decisions-loading":           "view-decisions",
}

// The contract is approved and not amended to suit checkBinding, so the bindings it cannot express
// as a member path are exempt with their reason. Eight elements share the "static" key, so the map
// holds 11 keys for 18 contract elements.
var decisionsExemptBindings = map[string]string{
	"static":                                         "static markup with no view-model member (skip-to-decisions, view-decisions, d-title, dc-answer, dc-life-h, dc-reph-h, d-quiet-h, d-fail-h)",
	"Decision.issue.url":                             "Decision is the ledger record's shape, not a declared view-model object; the issue chip's href is data",
	"Decision.pr.url":                                "Decision is the ledger record's shape, not a declared view-model object; the PR chip's href is data",
	"Decision.branch":                                "Decision is the ledger record's shape, not a declared view-model object; the branch chip's href is data",
	"DecisionsViewModel.bands[halt]":                 "a keyed entry of the computed bands array; checkBinding trims only a trailing [] (B2-16)",
	"DecisionsViewModel.bands[scan]":                 "a keyed entry of the computed bands array; checkBinding trims only a trailing [] (B2-16)",
	"DecisionsViewModel.bands[rephrase]":             "a keyed entry of the computed bands array; checkBinding trims only a trailing [] (B2-16)",
	"DecisionsViewModel.bands[pending]":              "a keyed entry of the computed bands array; checkBinding trims only a trailing [] (B2-16)",
	"DecisionsViewModel.bands[done]":                 "a keyed entry of the computed bands array; checkBinding trims only a trailing [] (B2-16)",
	"DecisionsViewModel.ledgerState == 'empty'":      "a state predicate over ledgerState, not a member path (B2-16)",
	"DecisionsViewModel.ledgerState == 'unreadable'": "a state predicate over ledgerState, not a member path (B2-16)",
}

const (
	decisionsWantScreens  = 11
	decisionsWantElements = 72
	decisionsWantRequired = 41
	decisionsWantExempt   = 18
)

type decisionsElement struct {
	screen, id, role, name, viewmodel string
	required                          bool
}

// The formula trace's reElemName is `[^"]+` and would silently drop the two required elements
// whose contract name is empty (dc-err, offline-banner), so this contract gets its own.
var (
	reDecisionsAccessible = regexp.MustCompile(`^        accessible: \{ role: ([a-z]+), name: "([^"]*)" \}$`)
	reDecisionsViewmodel  = regexp.MustCompile(`^        viewmodel: "([^"]+)"$`)
)

func parseDecisionsContract(yaml string) (screens []string, elems []decisionsElement) {
	inScreens := false
	for _, line := range strings.Split(yaml, "\n") {
		if strings.HasPrefix(line, "screens:") {
			inScreens = true
			continue
		}
		if strings.HasPrefix(line, "viewmodel_contracts:") {
			break
		}
		if !inScreens {
			continue
		}
		if m := reScreenID.FindStringSubmatch(line); m != nil {
			screens = append(screens, m[1])
			continue
		}
		if len(screens) == 0 {
			continue
		}
		if m := reElemID.FindStringSubmatch(line); m != nil {
			elems = append(elems, decisionsElement{screen: screens[len(screens)-1], id: strings.Trim(m[1], `"`)})
			continue
		}
		if len(elems) == 0 {
			continue
		}
		cur := &elems[len(elems)-1]
		if m := reDecisionsAccessible.FindStringSubmatch(line); m != nil {
			cur.role, cur.name = m[1], m[2]
		} else if m := reDecisionsViewmodel.FindStringSubmatch(line); m != nil {
			cur.viewmodel = m[1]
		} else if m := reElemReq.FindStringSubmatch(line); m != nil {
			cur.required = m[1] == "true"
		}
	}
	return screens, elems
}

// decisionsExtractionGuard turns "extracted nothing" or "the contract changed shape" into a failure.
func decisionsExtractionGuard(screens []string, elems []decisionsElement) []string {
	var v []string
	if len(screens) != decisionsWantScreens {
		v = append(v, fmt.Sprintf("contract parsed to %d screens, want %d", len(screens), decisionsWantScreens))
	}
	if len(elems) != decisionsWantElements {
		v = append(v, fmt.Sprintf("contract parsed to %d elements, want %d", len(elems), decisionsWantElements))
	}
	required, withRole, withBinding := 0, 0, 0
	for _, e := range elems {
		if e.required {
			required++
		}
		if e.role != "" {
			withRole++
		}
		if e.viewmodel != "" {
			withBinding++
		}
	}
	if required != decisionsWantRequired {
		v = append(v, fmt.Sprintf("contract parsed to %d required elements, want %d", required, decisionsWantRequired))
	}
	if withRole != len(elems) || withBinding != len(elems) {
		v = append(v, fmt.Sprintf("of %d elements, %d parsed a role and %d a viewmodel — every element carries both", len(elems), withRole, withBinding))
	}
	return v
}

func readDecisionsContract(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(decisionsContractPath)
	if err != nil {
		if os.IsNotExist(err) {
			// The extracted public repo ships web/ without .designs/. The skip must stay at the top
			// level of the test: a skip inside subtests would let wsuite pass with nothing traced.
			t.Skipf("Decisions design contract absent at %s — OSS/extracted checkout; skipping contract trace", decisionsContractPath)
		}
		t.Fatalf("read %s: %v", decisionsContractPath, err)
	}
	return string(raw)
}

// decisionsLocator says where one required contract element lives in the shipped source and what of
// its accessible name the source can prove. names are the literal parts of the name (label text and
// its required/optional tag are separate nodes); nil means the name is a data template or empty and
// is T16's to check at runtime. nameBuilder names the app.js helper whose body alone is searched, for
// names passed into a shared builder rather than written beside the id. texts are literal contents
// the contract asserts in place of a name.
type decisionsLocator struct {
	state       string
	find        func(dx decisionsSources) (decisionsSite, bool)
	expect      string
	names       []string
	nameBuilder string
	texts       []string
}

type decisionsSources struct {
	html, view string // index.html, and the #view-decisions element within it
	code       string // the Decisions code of app.js, comments stripped, \u escapes decoded
	helpers    map[string]string
}

type decisionsSite struct {
	file   string // "index.html" or "app.js"
	tag    string // the opening tag, index.html only
	markup string // the element's own markup, or its builder's text in app.js
}

func decisionsByID(id string) func(decisionsSources) (decisionsSite, bool) {
	return func(dx decisionsSources) (decisionsSite, bool) {
		if at := decisionsTagStart(dx.html, id); at >= 0 {
			return decisionsSite{file: "index.html", tag: reDecisionsOpenTag.FindString(dx.html[at:]), markup: decisionsElementExtent(dx.html, at)}, true
		}
		if off, ok := decisionsBuiltIDOffset(dx.code, id); ok {
			return decisionsSite{file: "app.js", markup: decisionsBuilder(dx, off)}, true
		}
		return decisionsSite{}, false
	}
}

func decisionsByAttr(attr string) func(decisionsSources) (decisionsSite, bool) {
	return func(dx decisionsSources) (decisionsSite, bool) {
		for _, loc := range reDecisionsOpenTag.FindAllStringIndex(dx.view, -1) {
			if tag := dx.view[loc[0]:loc[1]]; strings.Contains(tag, attr) {
				return decisionsSite{file: "index.html", tag: tag, markup: decisionsElementExtent(dx.view, loc[0])}, true
			}
		}
		return decisionsSite{}, false
	}
}

// decisionsGroupHolding finds the innermost role=group element of #view-decisions holding attr.
func decisionsGroupHolding(attr string) func(decisionsSources) (decisionsSite, bool) {
	return func(dx decisionsSources) (decisionsSite, bool) {
		best := decisionsSite{}
		for _, loc := range reDecisionsOpenTag.FindAllStringIndex(dx.view, -1) {
			tag := dx.view[loc[0]:loc[1]]
			if !strings.Contains(tag, `role="group"`) && decisionsTagName(tag) != "fieldset" {
				continue
			}
			ext := decisionsElementExtent(dx.view, loc[0])
			if strings.Contains(ext, attr) && (best.markup == "" || len(ext) < len(best.markup)) {
				best = decisionsSite{file: "index.html", tag: tag, markup: ext}
			}
		}
		return best, best.markup != ""
	}
}

func decisionsLabelledBy(id string) func(decisionsSources) (decisionsSite, bool) {
	return func(dx decisionsSources) (decisionsSite, bool) {
		if loc := regexp.MustCompile(`<[a-zA-Z][a-zA-Z0-9]*\b[^>]*\baria-labelledby="` + regexp.QuoteMeta(id) + `"[^>]*>`).FindStringIndex(dx.html); loc != nil {
			return decisionsSite{file: "index.html", tag: dx.html[loc[0]:loc[1]], markup: decisionsElementExtent(dx.html, loc[0])}, true
		}
		re := regexp.MustCompile(`aria-labelledby['"]?\s*[,:=]\s*['"]` + regexp.QuoteMeta(id) + `['"]`)
		if loc := re.FindStringIndex(dx.code); loc != nil {
			return decisionsSite{file: "app.js", markup: decisionsBuilder(dx, loc[0])}, true
		}
		return decisionsSite{}, false
	}
}

func decisionsWithRole(role string) func(decisionsSources) (decisionsSite, bool) {
	return func(dx decisionsSources) (decisionsSite, bool) {
		for _, loc := range reDecisionsOpenTag.FindAllStringIndex(dx.view, -1) {
			if tag := dx.view[loc[0]:loc[1]]; strings.Contains(tag, `role="`+role+`"`) {
				return decisionsSite{file: "index.html", tag: tag, markup: decisionsElementExtent(dx.view, loc[0])}, true
			}
		}
		if loc := decisionsJSRole(role).FindStringIndex(dx.code); loc != nil {
			return decisionsSite{file: "app.js", markup: decisionsBuilder(dx, loc[0])}, true
		}
		return decisionsSite{}, false
	}
}

// The 21 required contract ids that are DOM ids (B2-17).
var decisionsDOMElements = map[string]decisionsLocator{
	"nav-decisions":  {state: "ok", find: decisionsByID("nav-decisions"), expect: `id="nav-decisions"`},
	"view-decisions": {state: "any", find: decisionsByID("view-decisions"), expect: `id="view-decisions"`, names: []string{"Decisions"}},
	"d-title":        {state: "any", find: decisionsByID("d-title"), expect: `id="d-title"`, names: []string{"Decisions"}},
	"d-halted":       {state: "ok", find: decisionsByID("d-halted"), expect: `id="d-halted"`, names: []string{"Halted only"}},
	"dc-x":           {state: "dialog", find: decisionsByID("dc-x"), expect: `id="dc-x"`, names: []string{"Close and return to the wall"}},
	"dc-answer":      {state: "dialog answer", find: decisionsByID("dc-answer"), expect: `id="dc-answer"`, names: []string{"Your answer"}},
	"dc-note":        {state: "dialog answer, with options", find: decisionsByID("dc-note"), expect: `id="dc-note"`, names: []string{"Note", "optional · sent with your answer"}},
	"dc-reph-open":   {state: "dialog answer", find: decisionsByID("dc-reph-open"), expect: `id="dc-reph-open"`, names: []string{"Rephrase this"}},
	"dc-send":        {state: "dialog answer", find: decisionsByID("dc-send"), expect: `id="dc-send"`, names: []string{"Send to supervisor"}},
	"dc-life-h":      {state: "dialog answer", find: decisionsByID("dc-life-h"), expect: `id="dc-life-h"`, names: []string{"What happens to your answer"}, nameBuilder: "dcOpenBody"},
	"dc-err":         {state: "dialog answer, no options", find: decisionsByID("dc-err"), expect: `id="dc-err"`, texts: []string{"Write your answer. This decision has no options to pick from."}},
	"dc-reph":        {state: "dialog rephrase", find: decisionsByID("dc-reph"), expect: `id="dc-reph"`, names: []string{"Rephrase this"}},
	"dc-reph-h":      {state: "dialog rephrase", find: decisionsByID("dc-reph-h"), expect: `id="dc-reph-h"`, names: []string{"Rephrase this"}},
	"dc-confuse":     {state: "dialog rephrase", find: decisionsByID("dc-confuse"), expect: `id="dc-confuse"`, names: []string{"What’s confusing?", "required"}},
	"dc-guide":       {state: "dialog rephrase", find: decisionsByID("dc-guide"), expect: `id="dc-guide"`, names: []string{"Guidance for the rephrase", "optional"}},
	"dc-reph-cancel": {state: "dialog rephrase", find: decisionsByID("dc-reph-cancel"), expect: `id="dc-reph-cancel"`, names: []string{"Cancel"}},
	"dc-reph-send":   {state: "dialog rephrase", find: decisionsByID("dc-reph-send"), expect: `id="dc-reph-send"`, names: []string{"Send rephrase request"}},
	"dc-done":        {state: "dialog sent", find: decisionsByID("dc-done"), expect: `id="dc-done"`, names: []string{"Back to the wall"}},
	"d-quiet-h":      {state: "empty", find: decisionsByID("d-quiet-h"), expect: `id="d-quiet-h"`, names: []string{"Nothing needs you"}},
	"d-fail-h":       {state: "unreadable", find: decisionsByID("d-fail-h"), expect: `id="d-fail-h"`, names: []string{"Couldn’t read the ledger"}},
	"d-retry":        {state: "unreadable", find: decisionsByID("d-retry"), expect: `id="d-retry"`, names: []string{"Retry"}},
}

// The 20 required contract ids that are not DOM ids (B2-17), each located by selector and state.
var decisionsLocatedElements = map[string]decisionsLocator{
	"skip-to-decisions":     {state: "queue", find: decisionsByID("skip-to-decisions"), expect: `id="skip-to-decisions" (File 7 gives the skip link this DOM id)`, names: []string{"Skip to decisions"}},
	"seg-group":             {state: "queue", find: decisionsGroupHolding(`data-seg="open"`), expect: `the role="group" element of #view-decisions holding data-seg="open"`, names: []string{"Show decisions"}},
	"source-group":          {state: "queue", find: decisionsGroupHolding(`data-src="MAIL"`), expect: `the role="group" element of #view-decisions holding data-src="MAIL"`, names: []string{"Source"}},
	"src-mail":              {state: "queue", find: decisionsByAttr(`data-src="MAIL"`), expect: `the data-src="MAIL" control of #view-decisions`, names: []string{"Mail"}},
	"src-doc":               {state: "queue", find: decisionsByAttr(`data-src="DOC"`), expect: `the data-src="DOC" control of #view-decisions`, names: []string{"Doc"}},
	"src-gate":              {state: "queue", find: decisionsByAttr(`data-src="GATE"`), expect: `the data-src="GATE" control of #view-decisions`, names: []string{"Gate"}},
	"src-review":            {state: "queue", find: decisionsByAttr(`data-src="REVIEW"`), expect: `the data-src="REVIEW" control of #view-decisions`, names: []string{"Review"}},
	"location-group":        {state: "queue", find: decisionsGroupHolding(`data-loc="pr"`), expect: `the role="group" element of #view-decisions holding data-loc="pr"`, names: []string{"Location"}},
	"loc-pr":                {state: "queue", find: decisionsByAttr(`data-loc="pr"`), expect: `the data-loc="pr" control of #view-decisions`, names: []string{"On a PR"}},
	"loc-branch":            {state: "queue", find: decisionsByAttr(`data-loc="branch"`), expect: `the data-loc="branch" control of #view-decisions`, names: []string{"Branch only"}},
	"dc-life":               {state: "dialog answer", find: decisionsLabelledBy("dc-life-h"), expect: `the element labelled by dc-life-h`, names: []string{"What happens to your answer"}, nameBuilder: "dcOpenBody"},
	"dc-note-required":      {state: "dialog answer, no options", find: decisionsByID("dc-note"), expect: `id="dc-note"`, names: []string{"Your answer", "required"}},
	"dc-life-decided":       {state: "dialog readonly", find: decisionsLabelledBy("dc-life-h"), expect: `the element labelled by dc-life-h`, names: []string{"What happened"}, nameBuilder: "dcReadonlyBody"},
	"dc-done-decided":       {state: "dialog readonly", find: decisionsByID("dc-done"), expect: `id="dc-done"`, names: []string{"Back to the wall"}},
	"nav-decisions-none":    {state: "empty", find: decisionsByID("nav-decisions"), expect: `id="nav-decisions"`, names: []string{"Decisions, none open"}, nameBuilder: "dcNavLabel"},
	"d-quiet":               {state: "empty", find: decisionsLabelledBy("d-quiet-h"), expect: `the element labelled by d-quiet-h`, names: []string{"Nothing needs you"}},
	"nav-decisions-unknown": {state: "offline", find: decisionsByID("nav-decisions"), expect: `id="nav-decisions"`, names: []string{"Decisions, count unknown"}, nameBuilder: "dcNavLabel"},
	"offline-banner":        {state: "offline", find: decisionsWithRole("status"), expect: `a role="status" element of the Decisions view`, texts: []string{"The supervisor isn’t running, and answers will wait in its mailbox."}},
	"d-failsign":            {state: "unreadable", find: decisionsLabelledBy("d-fail-h"), expect: `the element labelled by d-fail-h`, names: []string{"Couldn’t read the ledger"}},
	"nav-decisions-loading": {state: "loading", find: decisionsByID("nav-decisions"), expect: `id="nav-decisions"`, names: []string{"Decisions, loading"}},
}

var reDecisionsOpenTag = regexp.MustCompile(`<[a-zA-Z][a-zA-Z0-9]*\b[^>]*>`)

// decisionsTagStart returns the offset of the opening tag carrying id="<id>", or -1. Unlike the
// package's tagWithID it accepts digits in the tag name, so h1/h2 headings are found.
func decisionsTagStart(html, id string) int {
	if loc := regexp.MustCompile(`<[a-zA-Z][a-zA-Z0-9]*\b[^>]*\bid="` + regexp.QuoteMeta(id) + `"`).FindStringIndex(html); loc != nil {
		return loc[0]
	}
	return -1
}

func decisionsTagName(tag string) string {
	if m := regexp.MustCompile(`^<([a-zA-Z][a-zA-Z0-9]*)`).FindStringSubmatch(tag); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

var decisionsVoidTags = map[string]bool{"input": true, "img": true, "br": true, "hr": true, "meta": true, "link": true}

// decisionsElementExtent returns the element whose opening tag starts at html[at], through its
// matching close tag.
func decisionsElementExtent(html string, at int) string {
	if at < 0 || at >= len(html) {
		return ""
	}
	open := reDecisionsOpenTag.FindStringIndex(html[at:])
	if open == nil || open[0] != 0 {
		return ""
	}
	name := decisionsTagName(html[at : at+open[1]])
	if decisionsVoidTags[name] || strings.HasSuffix(html[at:at+open[1]], "/>") {
		return html[at : at+open[1]]
	}
	re := regexp.MustCompile(`(?i)<(/?)` + regexp.QuoteMeta(name) + `\b[^>]*>`)
	depth := 0
	for _, loc := range re.FindAllStringSubmatchIndex(html[at:], -1) {
		if loc[3] > loc[2] {
			depth--
		} else {
			depth++
		}
		if depth == 0 {
			return html[at : at+loc[1]]
		}
	}
	return html[at:]
}

// decisionsBuiltIDOffset finds where the Decisions code gives a node this id. A lookup such as
// byId('x') does not build the node, so it never counts; an id assignment is preferred over the id
// passed as an argument to a builder.
func decisionsBuiltIDOffset(code, id string) (int, bool) {
	q := regexp.QuoteMeta(id)
	assign := regexp.MustCompile(`(?:\.id\s*=\s*|\bid\s*:\s*|['"]id['"]\s*,\s*)['"]` + q + `['"]`)
	if loc := assign.FindStringIndex(code); loc != nil {
		return loc[0], true
	}
	lit := regexp.MustCompile(`['"]` + q + `['"]`)
	lookup := regexp.MustCompile(`(?:byId|getElementById|querySelector(?:All)?|aria-labelledby['"]?\s*[,:=]|aria-describedby['"]?\s*[,:=]|htmlFor\s*=|['"]for['"]\s*,)\s*\(?\s*$`)
	for _, loc := range lit.FindAllStringIndex(code, -1) {
		if !lookup.MatchString(code[:loc[0]]) {
			return loc[0], true
		}
	}
	return 0, false
}

const decisionsBuilderRadius = 12

// decisionsBuilder is the source that builds the node at off: the lines around it plus the body of
// any Decisions helper those lines call, so a name or role written in a shared builder still counts.
func decisionsBuilder(dx decisionsSources, off int) string {
	lines := strings.Split(dx.code, "\n")
	at := strings.Count(dx.code[:off], "\n")
	lo, hi := at-decisionsBuilderRadius, at+decisionsBuilderRadius+1
	if lo < 0 {
		lo = 0
	}
	if hi > len(lines) {
		hi = len(lines)
	}
	window := strings.Join(lines[lo:hi], "\n")
	var b strings.Builder
	b.WriteString(window)
	for _, m := range regexp.MustCompile(`\b(\w+)\s*\(`).FindAllStringSubmatch(window, -1) {
		if body, ok := dx.helpers[m[1]]; ok {
			b.WriteString("\n")
			b.WriteString(body)
		}
	}
	return b.String()
}

var reDecisionsTopFunc = regexp.MustCompile(`(?m)^  function ((?:decision|dc|d)[A-Z]\w*)\s*\(`)

// decisionsCode is the Decisions page's code in app.js: the two view-model literals and every
// top-level helper carrying the decision/dc/d prefix (Gotcha 3). js must already be comment-free.
func decisionsCode(js string) (code string, helpers map[string]string, missing []string) {
	helpers = map[string]string{}
	var parts []string
	for _, vm := range []string{"DecisionsViewModel", "DecisionViewModel"} {
		body := jsObjectLiteral(js, vm)
		if body == "" {
			missing = append(missing, "app.js declares no `var "+vm+" = {`")
			continue
		}
		parts = append(parts, body)
	}
	for _, loc := range reDecisionsTopFunc.FindAllStringSubmatchIndex(js, -1) {
		name := js[loc[2]:loc[3]]
		body := braceBlock(js[loc[0]:])
		helpers[name] = body
		parts = append(parts, body)
	}
	return strings.Join(parts, "\n"), helpers, missing
}

var reDecisionsUnicodeEscape = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)

func decisionsDecodeEscapes(js string) string {
	return reDecisionsUnicodeEscape.ReplaceAllStringFunc(js, func(m string) string {
		r, _ := strconv.ParseUint(m[2:], 16, 32)
		return string(rune(r))
	})
}

func decisionsJSRole(role string) *regexp.Regexp {
	q := regexp.QuoteMeta(role)
	return regexp.MustCompile(`['"]role['"]\s*,\s*['"]` + q + `['"]|\brole\s*[:=]\s*['"]` + q + `['"]`)
}

// decisionsRoleTags maps a contract role to the tags that carry it implicitly.
var decisionsRoleTags = map[string][]string{
	"link":    {"a"},
	"region":  {"section"},
	"heading": {"h1", "h2", "h3", "h4", "h5", "h6"},
	"button":  {"button"},
	"textbox": {"textarea", "input"},
	"group":   {"fieldset"},
	"dialog":  {"dialog"},
	"status":  {"output"},
	"alert":   {},
}

func decisionsRoleOK(site decisionsSite, role string) bool {
	tags := decisionsRoleTags[role]
	labelled := true
	if site.file == "index.html" {
		explicit := strings.Contains(site.tag, `role="`+role+`"`)
		implicit := containsString(tags, decisionsTagName(site.tag))
		if role == "link" && implicit {
			implicit = tagHasAttr(site.tag, "href")
		}
		if role == "region" {
			labelled = tagHasAttr(site.tag, "aria-label") || tagHasAttr(site.tag, "aria-labelledby")
		}
		return (explicit || implicit) && labelled
	}
	ok := decisionsJSRole(role).MatchString(site.markup)
	if len(tags) > 0 {
		ok = ok || regexp.MustCompile(`(?:\bel|createElement)\(\s*['"](?:`+strings.Join(tags, "|")+`)['"]`).MatchString(site.markup)
	}
	if role == "region" {
		labelled = strings.Contains(site.markup, "aria-label")
	}
	return ok && labelled
}

var reDecisionsAttr = regexp.MustCompile(`\b(aria-label|aria-labelledby|id)="([^"]*)"`)

// decisionsNameHaystack is the text an element's accessible name can come from in index.html: its
// aria-label, the elements its aria-labelledby names, the label[for] pointing at it, and its content.
func decisionsNameHaystack(html string, site decisionsSite) string {
	parts := []string{site.markup}
	attrs := map[string]string{}
	for _, m := range reDecisionsAttr.FindAllStringSubmatch(site.tag, -1) {
		attrs[m[1]] = m[2]
	}
	parts = append(parts, attrs["aria-label"])
	for _, ref := range strings.Fields(attrs["aria-labelledby"]) {
		if at := decisionsTagStart(html, ref); at >= 0 {
			parts = append(parts, decisionsElementExtent(html, at))
		}
	}
	if id := attrs["id"]; id != "" {
		if loc := regexp.MustCompile(`<label\b[^>]*\bfor="` + regexp.QuoteMeta(id) + `"[^>]*>`).FindStringIndex(html); loc != nil {
			parts = append(parts, decisionsElementExtent(html, loc[0]))
		}
	}
	text := strings.Join(parts, " ")
	return text + " " + reWhiteRuns.ReplaceAllString(reTagStrip.ReplaceAllString(text, " "), " ")
}

func decisionsLoadSources(t *testing.T) (decisionsSources, []string) {
	t.Helper()
	html := readAsset(t, filepath.Join(staticDir, "index.html"))
	js := decisionsDecodeEscapes(stripJSComments(readAsset(t, filepath.Join(staticDir, "app.js"))))
	code, helpers, missing := decisionsCode(js)
	view := ""
	if at := decisionsTagStart(html, "view-decisions"); at >= 0 {
		view = decisionsElementExtent(html, at)
	} else {
		missing = append(missing, `index.html has no id="view-decisions" section`)
	}
	return decisionsSources{html: html, view: view, code: code, helpers: helpers}, missing
}

func decisionsCheckElement(dx decisionsSources, e decisionsElement, l decisionsLocator) []string {
	where := fmt.Sprintf("contract %s (screen %s, state %s, role %s)", e.id, e.screen, l.state, e.role)
	site, ok := l.find(dx)
	if !ok {
		return []string{fmt.Sprintf("%s: not found in index.html or the Decisions code of app.js — expected %s", where, l.expect)}
	}
	var v []string
	if !decisionsRoleOK(site, e.role) {
		v = append(v, fmt.Sprintf("%s: found in %s but it does not carry role %s (tag %q)", where, site.file, e.role, site.tag))
	}
	hay, from := site.markup, site.file
	if site.file == "index.html" {
		hay = decisionsNameHaystack(dx.html, site)
	}
	if l.nameBuilder != "" {
		body, ok := dx.helpers[l.nameBuilder]
		if !ok {
			v = append(v, fmt.Sprintf("%s: the Decisions code has no %s, the builder that names it", where, l.nameBuilder))
		}
		hay, from = body, l.nameBuilder
	}
	for _, part := range l.names {
		if !strings.Contains(hay, part) {
			v = append(v, fmt.Sprintf("%s: accessible name part %q not found in the element's own %s source", where, part, from))
		}
	}
	for _, text := range l.texts {
		if !strings.Contains(hay, text) && !strings.Contains(dx.code, text) {
			v = append(v, fmt.Sprintf("%s: contracted text %q not found in the Decisions source", where, text))
		}
	}
	return v
}

// TestDecisionsContractTrace_RequiredElements: every required element of the approved Decisions
// contract is present in the shipped shell with its role and, where the contract's name is literal,
// its name — 21 by DOM id, 20 through the explicit locator map (B2-17).
func TestDecisionsContractTrace_RequiredElements(t *testing.T) {
	screens, elems := parseDecisionsContract(readDecisionsContract(t))
	if v := decisionsExtractionGuard(screens, elems); len(v) != 0 {
		t.Fatalf("contract extraction guard: %s — the scanner or the contract shape changed", strings.Join(v, "; "))
	}
	if len(decisionsDOMElements) != 21 || len(decisionsLocatedElements) != 20 {
		t.Fatalf("locator tables hold %d DOM ids and %d located ids, want 21 and 20", len(decisionsDOMElements), len(decisionsLocatedElements))
	}

	required := map[string]decisionsElement{}
	for _, e := range elems {
		if e.required {
			required[e.id] = e
		}
	}
	var unmapped, stale []string
	for id := range required {
		_, dom := decisionsDOMElements[id]
		_, located := decisionsLocatedElements[id]
		if dom == located {
			unmapped = append(unmapped, id)
		}
	}
	for _, table := range []map[string]decisionsLocator{decisionsDOMElements, decisionsLocatedElements} {
		for id := range table {
			if _, ok := required[id]; !ok {
				stale = append(stale, id)
			}
		}
	}
	sort.Strings(unmapped)
	sort.Strings(stale)
	if len(unmapped) != 0 || len(stale) != 0 {
		t.Fatalf("locator tables disagree with the contract's required set: in neither or both tables %v; not a required contract id %v", unmapped, stale)
	}

	dx, missing := decisionsLoadSources(t)
	for _, m := range missing {
		t.Error(m)
	}
	ids := make([]string, 0, len(required))
	for id := range required {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		l, ok := decisionsDOMElements[id]
		if !ok {
			l = decisionsLocatedElements[id]
		}
		for _, v := range decisionsCheckElement(dx, required[id], l) {
			t.Error(v)
		}
	}
}

// TestDecisionsContractTrace_AllBindingsResolveOrExempt: every Decisions binding resolves to a real
// view-model member through the shared traceContract, except the recorded exemptions — and an
// exemption fails as soon as its reason is gone.
func TestDecisionsContractTrace_AllBindingsResolveOrExempt(t *testing.T) {
	contract := readDecisionsContract(t)
	screens, elems := parseDecisionsContract(contract)
	if v := decisionsExtractionGuard(screens, elems); len(v) != 0 {
		t.Fatalf("contract extraction guard: %s", strings.Join(v, "; "))
	}
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	indexHTML := readAsset(t, filepath.Join(staticDir, "index.html"))

	if len(decisionsScreenSections) != decisionsWantScreens {
		t.Errorf("decisionsScreenSections maps %d screens, want %d", len(decisionsScreenSections), decisionsWantScreens)
	}
	for _, s := range screens {
		if sec := decisionsScreenSections[s]; sec != "view-decisions" && sec != "dc" {
			t.Errorf("screen %q maps to %q — every Decisions screen is a state of view-decisions or dc", s, sec)
		}
	}

	exemptElements := 0
	for _, e := range elems {
		if _, ok := decisionsExemptBindings[e.viewmodel]; ok {
			exemptElements++
		}
	}
	if exemptElements != decisionsWantExempt {
		t.Errorf("%d contract elements bind an exempt value, want %d", exemptElements, decisionsWantExempt)
	}
	inContract := map[string]bool{}
	for _, e := range elems {
		inContract[e.viewmodel] = true
	}
	for b, reason := range decisionsExemptBindings {
		if !inContract[b] {
			t.Errorf("exempt binding %q no longer occurs in the contract — drop the exemption (%s)", b, reason)
		}
		if len(checkBinding(b, appJS)) == 0 {
			t.Errorf("exempt binding %q now resolves through checkBinding — drop the exemption (%s)", b, reason)
		}
	}

	for _, v := range traceContract(contract, appJS, indexHTML, decisionsScreenSections, decisionsExemptBindings) {
		t.Error(v)
	}
}

// TestDecisionsContractTrace_ExtractionSelfNegative proves the trace's own helpers are not vacuous:
// an empty contract name survives parsing, a byId lookup is not a build, and an element found with
// the wrong role or without its name is reported.
func TestDecisionsContractTrace_ExtractionSelfNegative(t *testing.T) {
	_, elems := parseDecisionsContract(`screens:
  - id: s
    elements:
      - id: e-alert
        accessible: { role: alert, name: "" }
        required: true
        viewmodel: "X.error"
viewmodel_contracts:
`)
	if len(elems) != 1 || elems[0].role != "alert" || elems[0].name != "" || !elems[0].required || elems[0].viewmodel != "X.error" {
		t.Errorf("an element with an empty contract name must parse with its role, requiredness and binding, got %+v", elems)
	}
	if v := decisionsExtractionGuard(nil, nil); len(v) < 3 {
		t.Errorf("the extraction guard must fail on an empty extraction, got %v", v)
	}

	if _, ok := decisionsBuiltIDOffset("      var n = byId('dc-send');\n", "dc-send"); ok {
		t.Error("a byId lookup must not count as building the node")
	}
	built := "      var b = el('button', 'btn primary', 'Send to supervisor');\n      b.id = 'dc-send';\n"
	dx := decisionsSources{code: built, helpers: map[string]string{}}
	l := decisionsLocator{state: "s", find: decisionsByID("dc-send"), expect: "x", names: []string{"Send to supervisor"}}
	if v := decisionsCheckElement(dx, decisionsElement{id: "dc-send", role: "button"}, l); len(v) != 0 {
		t.Errorf("a button built with its id and name must trace clean, got %v", v)
	}
	if v := decisionsCheckElement(dx, decisionsElement{id: "dc-send", role: "heading"}, l); len(v) == 0 {
		t.Error("a button traced against a heading role must be reported")
	}
	l.names = []string{"Retry"}
	if v := decisionsCheckElement(dx, decisionsElement{id: "dc-send", role: "button"}, l); len(v) == 0 {
		t.Error("a name absent from the element's builder must be reported")
	}

	lifeSource := func(answerHeading string) decisionsSources {
		js := "  function dcLifeSection(heading) {\n    var h = el('h3', 'd-h3', heading);\n    h.id = 'dc-life-h';\n    return h;\n  }\n" +
			"  function dcOpenBody(body) {\n    body.appendChild(dcLifeSection('" + answerHeading + "'));\n  }\n" +
			"  function dcSentBody(body) {\n    body.appendChild(dcLifeSection('What happens to your answer'));\n  }\n"
		code, helpers, _ := decisionsCode(js)
		return decisionsSources{code: code, helpers: helpers}
	}
	lifeH := decisionsElement{id: "dc-life-h", role: "heading"}
	if v := decisionsCheckElement(lifeSource("What happens to your answer"), lifeH, decisionsDOMElements["dc-life-h"]); len(v) != 0 {
		t.Errorf("a heading named by the answer body's call to its shared builder must trace clean, got %v", v)
	}
	if v := decisionsCheckElement(lifeSource("What happens next"), lifeH, decisionsDOMElements["dc-life-h"]); len(v) == 0 {
		t.Error("a name passed only by another builder's call (dcSentBody, not the answer state's dcOpenBody) must be reported")
	}

	html := `<section id="view-decisions" aria-labelledby="d-title"><h1 id="d-title">Decisions</h1>` +
		`<div class="d-seg" role="group" aria-label="Show decisions"><button data-seg="open">Open</button></div></section>`
	hx := decisionsSources{html: html, view: html}
	if v := decisionsCheckElement(hx, decisionsElement{id: "seg-group", role: "group"}, decisionsLocatedElements["seg-group"]); len(v) != 0 {
		t.Errorf("the labelled segment group must trace clean, got %v", v)
	}
	if v := decisionsCheckElement(hx, decisionsElement{id: "view-decisions", role: "region"}, decisionsDOMElements["view-decisions"]); len(v) != 0 {
		t.Errorf("a section labelled by its heading must trace as a region named by it, got %v", v)
	}
	if v := decisionsCheckElement(hx, decisionsElement{id: "d-title", role: "heading"}, decisionsDOMElements["d-title"]); len(v) != 0 {
		t.Errorf("an h1 must trace as a heading (tag names carry digits), got %v", v)
	}
	if v := decisionsCheckElement(hx, decisionsElement{id: "source-group", role: "group"}, decisionsLocatedElements["source-group"]); len(v) == 0 {
		t.Error("a missing source group must be reported")
	}
}
