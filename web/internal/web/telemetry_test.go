package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Issue #580 Phase 4: the Telemetry panel. The web module is pure-Go with no JS/DOM runtime
// (web/go.mod has no require block), so — following the source-scan precedent in nav_test.go and
// agentdetail_test.go — these are SOURCE-LEVEL structural assertions over the embedded static
// assets. `readAsset` and `staticDir` are package-level helpers declared in nav_test.go; `funcBody`
// comes from agentdetail_layout_test.go and `vmObjectBody` from contracttrace_test.go. None of them
// is redeclared here.
//
// WHAT THESE TESTS PROVE. Inside the named renderer, on comment-stripped code:
//   - each state's discriminating DTO fields are read (a renderer emitting one line cannot read
//     every leaf's discriminator);
//   - each state's copy and its next step are arguments to the SAME telLine() call, so a literal in
//     a comment, an unused constant, or another state's line cannot satisfy it;
//   - the three axes are branched on in the fixed order installed -> recording -> backend, measured
//     from the PREDICATES rather than from prose;
//   - no state's copy is contained in another's (containment, not inequality — if A's copy is a
//     substring of B's, one render of B satisfies both presence checks);
//   - root-owned sentences are relayed, never re-typed, and the transport-error branch keys on the
//     value probeOne actually leaves;
//   - every surface carries loading / failed / empty copy, and the shell paints before any fetch.
//
// WHAT THEY DO NOT PROVE, stated plainly because the gap is real. These are source assertions, and
// source assertions cannot establish runtime reachability. A guard inserted with a non-constant
// truthy condition — `if (vm) { return; }` at the top of the banner — short-circuits every leaf and
// this suite stays green; verified by mutation, not assumed. The constant-true form IS caught, and
// so are: a blank banner via a deleted fallback, a dropped synchronous paint, a swapped axis order,
// an inverted join verdict, a dead recovery branch, and a re-introduced count fabrication (eight
// mutations run, seven caught). What remains uncovered is execution itself: no branch is taken here,
// no node is appended, no CSS is applied, and nothing observes real ordering. web/go.mod
// deliberately has no DOM runtime, so execution is covered outside this module by the Node
// harnesses under web/conformance/ (test-telemetry-banner.js, test-telemetry-panes.js), which run
// the shipped functions; this file stays the structural net over the source they run.

// ---------------------------------------------------------------------------
// Literals — every one VERBATIM from the CLI, at its live anchor. ux.md:113-114 makes reuse
// normative: "do not invent new phrasings for states the CLI already words".
// ---------------------------------------------------------------------------

const (
	// internal/cmd/telemetry.go:132 — the not-installed copy.
	copyNotInstalled = "no telemetry.json found"
	nextNotInstalled = "run quickstart.sh with telemetry or create .agentfactory/telemetry.json to export"

	// internal/cmd/telemetry.go:284 — healthy-empty.
	copyHealthyEmpty = "No step records yet. Enable telemetry with 'af telemetry on' and run a formula."

	// internal/cmd/telemetry.go:279-280 — the loss note.
	copyLossSkipped = "unreadable lines skipped"
	copyLossDropped = "never reached a backend"

	// internal/telemetry/probe.go:41-44 — per-signal probe verdicts.
	copyProbe404       = "reachable but the address is not served (HTTP 404) — data sent here is discarded"
	copyProbeCredental = "reachable but the credential was rejected"

	// design-doc.md:148 / D24 — the backend-down recovery next step. fable-implement Step 1
	// (issue #584, decisions.md D6) gave `af up` and the watchdog's periodic tick an autonomous
	// relaunch path, so the login shell is now a MANUAL FALLBACK for the one case they cannot
	// autonomously clear (a session that is alive but wedged, not exited — decisions.md D2) rather
	// than the sole recovery route.
	nextBackendDown = "start a login shell"

	// design-doc.md:149 — the credential-rejected next step.
	nextCredential = ".agentfactory/secrets/telemetry.root"

	// design-doc.md:153 / D10 — two-truths honesty, worded to name the ARTIFACT rather than a
	// Settings control, because the Settings page renders no telemetry control at all
	// (renderSettings, app.js — verified: zero `telemetry` occurrences in app.js before this phase).
	copyCurrentRecording = "current recording state"
	copyStartupDefault   = "startup default"
)

// The renderer function names this file ties its assertions to. Extracting a named function's body
// (funcBody) is what lets an assertion be bound to ONE function without the >1000-char bounded
// regex window RE2 forbids (agentdetail_layout_test.go:42-45).
const (
	fnBanner = "renderTelemetryBanner"
	fnSteps  = "renderTelemetrySteps"
)

// ---------------------------------------------------------------------------
// Structural regexes. Each is exercised by a self-negative below.
// ---------------------------------------------------------------------------

// The nav anchor carries data-route="telemetry" (that attribute, not the href, is what syncNav
// matches on and what the click interceptor selects).
var reNavTelemetryDataRoute = regexp.MustCompile(`id="nav-telemetry"[^>]*data-route="telemetry"|data-route="telemetry"[^>]*id="nav-telemetry"`)

// The section ships WITH `hidden`. boot() never calls showView, so first-paint visibility is
// governed solely by this attribute; without it the panel renders stacked under the Floor.
var reViewTelemetryHidden = regexp.MustCompile(`<section[^>]*id="view-telemetry"[^>]*\bhidden\b|<section[^>]*\bhidden\b[^>]*id="view-telemetry"`)

// The telemetry branch in navigate() must sit AFTER syncNav(route), so the highlight moves. Note
// nav_test.go's reNavigateCallsSyncNav cannot catch a violation here: its non-greedy range
// terminates on the earlier syncNav('floor') in the agent/ branch and never reaches syncNav(route).
var reNavigateTelemetryBranch = regexp.MustCompile(`syncNav\(route\)[\s\S]*?route === 'telemetry'[\s\S]*?TelemetryViewModel\.activate`)

// A zero rendered where an unknown belongs — the silent fallback decisions.md D5 bans outright. The
// key set covers every figure the report carries (RL-122): a null token count, request count,
// dollar string or duration coerced to 0 states a measurement nobody made.
var reZeroFallback = regexp.MustCompile(`\b(?:total_tokens|input_tokens|output_tokens|duration_ms|in_tokens|out_tokens|think_tokens|cache_read_tokens|cache_write_tokens|cache_write_1h_tokens|requests|usd|active_ms|pane_sessions|nested_sessions|grader_runs)\s*\|\|\s*(?:0\b|'0[^']*'|"0[^"]*")`)

// Any timer registration.
var reTimerCall = regexp.MustCompile(`\b(?:window\.)?set(?:Interval|Timeout)\s*\(`)

// ---------------------------------------------------------------------------
// The state catalogue. `detect` entries are the DTO field reads that DISCRIMINATE the leaves —
// this is the layer that defeats "define seven constants, render one of them", because a renderer
// that emits a single line cannot read seven discriminating fields.
// ---------------------------------------------------------------------------

type telemetryState struct {
	id     string
	detect []string
	copy   string
	next   string
}

func telemetryStateCatalogue() []telemetryState {
	return []telemetryState{
		{
			id:     "not-installed",
			detect: []string{"installed", "present", "valid", "endpoint"},
			copy:   copyNotInstalled,
			next:   nextNotInstalled,
		},
		{
			id:     "recording-off",
			detect: []string{"recording", "enabled"},
			copy:   copyCurrentRecording,
			next:   "af telemetry on",
		},
		// backend-unreachable is likewise NOT here: its sentence is signal.summary, owned by the
		// root. Keeping it in this catalogue produced a cross-state FALSE PASS — the word
		// "unreachable" was satisfied by an unrelated line's copy elsewhere in the function while
		// the leaf itself was never checked. checkProbeVerdicts covers it at the emission.
		// NOTE: the probe-driven leaves (credential-rejected, address-not-served, refused) are NOT
		// in this catalogue, because their visible sentence is not the panel's to write — it arrives
		// in the payload as signal.summary, already rendered root-side by ProbeResult.Summary().
		// Asserting those sentences as source literals here would MANDATE the anti-pattern:
		// a hardcoded re-derivation that then drifts silently from the root's wording. They are
		// checked by checkProbeVerdicts below, which asserts a strictly stronger property.
		{
			id:     "unprobed-credential-cause",
			detect: []string{"unprobed_cause"},
			copy:   "was not probed",
			next:   nextCredential,
		},
		{
			id:     "external-endpoint",
			detect: []string{"127.0.0.1", "localhost"},
			copy:   "your endpoint is external",
			next:   "use that backend's own UI",
		},
		{
			id:     "healthy-empty",
			detect: []string{"rows"},
			copy:   copyHealthyEmpty,
			next:   "af telemetry on",
		},
		{
			id:     "loss",
			detect: []string{"malformed", "dropped"},
			copy:   copyLossSkipped,
			next:   copyLossDropped,
		},
		{
			id:     "error-envelope",
			detect: []string{"'error'"},
			copy:   "could not read this factory's telemetry",
			next:   "from inside an agentfactory workspace",
		},
	}
}

// stripJSComments removes // and /* */ comments while respecting string literals, so an assertion
// can be bound to CODE rather than to prose. This matters concretely: without it, indexing the
// banner body for "installed"/"recording" finds them inside an explanatory comment ~1400 chars
// above the code that emits either line, and the axis-ORDER assertion silently measures the comment
// instead of the emission. The string-literal handling is not optional — the loopback test contains
// the literal '//127.0.0.1', which a naive stripper would treat as a comment and delete.
func stripJSComments(src string) string {
	var out []byte
	inS, inD, inLine, inBlock := false, false, false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case inLine:
			if c == '\n' {
				inLine = false
				out = append(out, c)
			}
		case inBlock:
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlock = false
				i++
			}
		case inS:
			out = append(out, c)
			if c == '\\' && i+1 < len(src) {
				i++
				out = append(out, src[i])
			} else if c == '\'' {
				inS = false
			}
		case inD:
			out = append(out, c)
			if c == '\\' && i+1 < len(src) {
				i++
				out = append(out, src[i])
			} else if c == '"' {
				inD = false
			}
		case c == '\'':
			inS = true
			out = append(out, c)
		case c == '"':
			inD = true
			out = append(out, c)
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			inLine = true
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			inBlock = true
			i++
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

// callArgs returns the argument text of every `name(` call in src, by paren matching. This is what
// turns "the literal exists somewhere in the function" into "the literal is passed to the emitter" —
// the difference between a dead constant and a rendered line.
func callArgs(src, name string) []string {
	var out []string
	needle := name + "("
	for i := 0; i+len(needle) <= len(src); {
		j := strings.Index(src[i:], needle)
		if j < 0 {
			break
		}
		start := i + j + len(needle)
		depth := 1
		k := start
		for ; k < len(src) && depth > 0; k++ {
			switch src[k] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		if depth != 0 {
			break
		}
		out = append(out, src[start:k-1])
		i = k
	}
	return out
}

// checkProbeVerdicts covers the probe-driven backend leaves. Their sentence is owned by the ROOT
// module (ProbeResult.Summary(), internal/telemetry/probe.go:36-50) and travels in the payload, so
// the honest requirement is not "the panel contains this sentence" but "the panel renders the
// payload's sentence and does not invent its own". This checks four things where a source-literal
// assertion would have checked one — and it actively FORBIDS the hardcoding that a literal
// assertion would have required.
func checkProbeVerdicts(body string) []string {
	var v []string

	// (a) the payload's own sentence is what reaches the operator.
	if !strings.Contains(body, ".summary") {
		v = append(v, "the backend axis must render signal.summary verbatim — that sentence is the root module's, and re-wording it here would let the two drift apart")
	}
	// (b) and it is NOT re-derived. A hardcoded copy of a root-owned string is the drift itself.
	for _, hardcoded := range []string{copyProbe404, copyProbeCredental, "reachable but refused the data"} {
		if strings.Contains(body, hardcoded) {
			v = append(v, fmt.Sprintf("the banner hardcodes the probe sentence %q instead of rendering signal.summary — this copy will silently drift from ProbeResult.Summary()", hardcoded))
		}
	}
	// (c0) the transport-error discriminator is `status === 0` specifically. probeOne never assigns
	// res.Status when Err != nil, so 0 is the transport case; changing the constant makes the PRIMARY
	// backend-down recovery dead code while its sentence stays in the file satisfying a presence check.
	if !regexp.MustCompile(`sig\.status\s*===\s*0\b`).MatchString(body) {
		v = append(v, "the transport-error branch must key on `sig.status === 0` — that is the value probeOne leaves when Err != nil, and any other constant makes the login-shell recovery unreachable")
	}
	// (c) the NEXT STEP is the panel's own, and it is keyed on the status the probe discriminates.
	for _, code := range []string{"401", "403", "404"} {
		if !strings.Contains(body, code) {
			v = append(v, fmt.Sprintf("the backend axis must branch on HTTP %s — the probe discriminates these and the recovery differs per class", code))
		}
	}
	// (d) each class names a DISTINCT recovery. A shared next step would collapse leaves the probe
	// went to the trouble of telling apart.
	steps := map[string]string{
		"transport":  nextBackendDown,
		"credential": nextCredential,
		"not-served": "/api/default",
	}
	for id, step := range steps {
		if !strings.Contains(body, step) {
			v = append(v, fmt.Sprintf("backend leaf %q must name its own next step %q", id, step))
		}
	}
	// ... and the summary must be emitted WITH a next step, in one call. The per-class strings are
	// built into a variable first, so the pairing is proved at the telLine call rather than by the
	// three literals merely coexisting in the function.
	paired := false
	for _, c := range callArgs(body, "telLine") {
		if strings.Contains(c, ".summary") && strings.Contains(c, "next") {
			paired = true
		}
	}
	if len(callArgs(body, "telLine")) > 0 && !paired {
		v = append(v, "the backend axis must emit signal.summary together with its per-class next step in one telLine() call")
	}
	for a, sa := range steps {
		for b, sb := range steps {
			if a != b && strings.Contains(sa, sb) {
				v = append(v, fmt.Sprintf("backend leaf %q next step contains leaf %q next step — the two recoveries are not distinguishable", a, b))
			}
		}
	}
	return v
}

// checkTelemetryStates is a PURE checker over content strings, so the self-negative fixtures drive
// exactly the same code path as the real asset (the traceContract precedent, contracttrace_test.go).
func checkTelemetryStates(appJS string, states []telemetryState) []string {
	var v []string

	raw := funcBody(appJS, fnBanner)
	if raw == "" {
		return []string{fmt.Sprintf("app.js: no function %s — the banner stack has no renderer, so no state can render", fnBanner)}
	}
	// Every assertion below runs on comment-stripped CODE. A guarantee that a comment can satisfy is
	// not a guarantee.
	body := stripJSComments(raw)

	v = append(v, checkProbeVerdicts(body)...)

	// A constant-truth guard is how a renderer gets short-circuited into painting nothing while every
	// literal below survives as dead code. Static analysis cannot prove runtime reachability, but it
	// can refuse the one shape that fakes it.
	if regexp.MustCompile(`if\s*\(\s*(?:true|1)\s*\)`).MatchString(body) {
		v = append(v, "the banner renderer contains a constant-true condition — that is how every leaf becomes dead code while the literals below still satisfy a source scan")
	}

	// Layer A — reachability. The discriminating field reads must be INSIDE the renderer.
	for _, s := range states {
		for _, d := range s.detect {
			if !strings.Contains(body, d) {
				v = append(v, fmt.Sprintf("state %q: %s does not read %q — the leaf is unreachable, so its copy is a dead constant", s.id, fnBanner, d))
			}
		}
	}

	// Layer B — vocabulary and actionability, bound to the EMITTER. `telLine(` is the only thing
	// that puts a line on screen, so requiring the copy to be one of its arguments is what separates
	// "the sentence exists in this function" from "the sentence is rendered". A literal sitting in a
	// dead branch, a comment, or an unused constant no longer satisfies this.
	calls := callArgs(body, "telLine")
	if len(calls) < len(states) {
		v = append(v, fmt.Sprintf("the banner has %d telLine() call sites for %d states — at least one state cannot be emitted", len(calls), len(states)))
	}
	for _, s := range states {
		paired := false
		for _, c := range calls {
			if strings.Contains(c, s.copy) && strings.Contains(c, s.next) {
				paired = true
				break
			}
		}
		if !paired {
			v = append(v, fmt.Sprintf("state %q: no single telLine() call carries BOTH its copy %q and its next step %q — checking them separately lets one state's line satisfy another's check", s.id, s.copy, s.next))
		}
	}

	// Layer C — distinctness as NON-CONTAINMENT. Pairwise inequality is vacuous: the test author
	// writes the table, so inequality is a property of the test. Containment is the real hole — if
	// leaf A's copy is a substring of leaf B's, one render of B satisfies A's presence check too,
	// and the suite claims N distinct states while the code ships one.
	for i := range states {
		for j := range states {
			if i == j {
				continue
			}
			if strings.Contains(states[i].copy, states[j].copy) {
				v = append(v, fmt.Sprintf("state %q copy contains state %q copy — one render satisfies both checks, so these states cannot be distinguished", states[i].id, states[j].id))
			}
		}
	}

	// Layer D — composition order (T-5): the banner is a STACK in the fixed order
	// installed -> recording -> backend. The offsets are taken from the axis PREDICATES in
	// comment-stripped code, not from the bare axis words. Indexing the bare words is what let an
	// explanatory comment satisfy this check while the emission blocks were in the wrong order.
	iInst := strings.Index(body, "degradedInstalled")
	iRec := strings.Index(body, "recording.enabled === false")
	iBack := strings.Index(body, "backend.probed === true")
	switch {
	case iInst < 0:
		v = append(v, "banner must branch on a degraded-installed predicate")
	case iRec < 0:
		v = append(v, "banner must branch on `recording.enabled === false`")
	case iBack < 0:
		v = append(v, "banner must branch on `backend.probed === true`")
	case !(iInst < iRec && iRec < iBack):
		v = append(v, fmt.Sprintf("banner axes must be EMITTED in the fixed order installed -> recording -> backend (predicate offsets %d/%d/%d) — T-5 requires a stack in a fixed order", iInst, iRec, iBack))
	}

	// Healthy-empty must be gated on what the axes actually emitted, not on a proxy. Keying it on a
	// single axis (e.g. `backend.probed === true`) renders "everything is wired" directly beneath a
	// 404 line, and ignoring the filter renders "run a formula" when the operator merely filtered to
	// a run with no rows.
	if !strings.Contains(body, "host.children.length") {
		v = append(v, "healthy-empty must be gated on how many axis lines were emitted (host.children.length), not on a single axis standing in for all three")
	}
	if !strings.Contains(body, "vm.agent") || !strings.Contains(body, "vm.instance") {
		v = append(v, "healthy-empty must be suppressed when a filter is active — otherwise a filter matching nothing reports the factory as empty")
	}
	// The fabrication guard: a stand-in where an integer belongs contradicts the exact counts the
	// steps pane prints from the same payload on the same screen.
	if regexp.MustCompile(`(?:malformed|dropped)\s*\|\|`).MatchString(body) {
		v = append(v, "the loss line must render the integers from stats, never a `||` stand-in — a fabricated count is exactly the confident false statement this panel exists to remove")
	}

	return v
}

// ---------------------------------------------------------------------------
// AC 1 / AC 7 — the view is assimilated into the pinned navigation model.
// ---------------------------------------------------------------------------

// Mirrors the view-agent pin at agentdetail_test.go:57-66. Forgetting the VIEW_IDS entry blanks the
// page: showView hides every id in the list except its target, so a section absent from the list is
// never shown.
func TestTelemetryPanel_ViewRegistered(t *testing.T) {
	indexHTML := readAsset(t, filepath.Join(staticDir, "index.html"))
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))

	if c := strings.Count(indexHTML, `id="view-telemetry"`); c != 1 {
		t.Errorf(`index.html: exactly one id="view-telemetry" section expected, got %d`, c)
	}
	if c := strings.Count(indexHTML, `data-route="telemetry"`); c != 1 {
		t.Errorf(`index.html: exactly one data-route="telemetry" expected, got %d`, c)
	}
	if !reNavTelemetryDataRoute.MatchString(indexHTML) {
		t.Error(`index.html: #nav-telemetry must carry data-route="telemetry" — syncNav matches on that attribute and the click interceptor selects on it`)
	}
	if !reViewTelemetryHidden.MatchString(indexHTML) {
		t.Error(`index.html: #view-telemetry must ship with the hidden attribute — boot() never calls showView, so first paint is governed by the raw attribute and the panel would otherwise render under the Floor`)
	}
	if !strings.Contains(appJS, `'view-telemetry'`) {
		t.Error("app.js: VIEW_IDS must contain 'view-telemetry' — else showView('view-telemetry') hides every section and the page blanks")
	}
	if !reNavigateTelemetryBranch.MatchString(appJS) {
		t.Error("app.js: navigate() must dispatch the telemetry route AFTER syncNav(route), so the tab highlight moves with the route")
	}
	if !strings.Contains(appJS, "window.TelemetryViewModel") {
		t.Error("app.js: TelemetryViewModel must be exposed on window alongside the other view-models (the logical view-model contract)")
	}
}

// Both ends of the JS<->HTML contract. Every renderer opens with `var host = byId('…'); if (!host)
// return;` — the file's universal idiom — so a typo'd id makes the pane SILENTLY no-op.
// TestIndexHTML_DarkGroupHostPresent (agentdetail_test.go:124-135) exists for exactly this reason
// and is the template here.
func TestTelemetryPanel_HostsPresent(t *testing.T) {
	indexHTML := readAsset(t, filepath.Join(staticDir, "index.html"))
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))

	for _, id := range []string{
		"tel-banner", "tel-gate", "tel-endpoint",
		"tel-agent", "tel-instance", "tel-filter-err",
		"tel-fresh", "tel-refresh",
		"tel-steps", "tel-steps-note",
		"tel-tokens", "tel-tokens-note", "tel-window",
		"tel-metrics", "tel-metrics-note",
		"tel-model", "tel-model-note", "tel-step", "tel-since", "tel-until",
		"tel-range-24h", "tel-range-7d", "tel-range-30d", "tel-range-all",
		"tel-compat", "tel-breakdowns", "tel-breakdowns-note",
	} {
		if c := strings.Count(indexHTML, `id="`+id+`"`); c != 1 {
			t.Errorf(`index.html: exactly one id=%q expected, got %d`, id, c)
		}
		if !strings.Contains(appJS, `byId('`+id+`')`) {
			t.Errorf("app.js: must bind #%s by name — an unbound host makes its pane silently no-op", id)
		}
	}
}

// ---------------------------------------------------------------------------
// AC 2 — no hash/popstate router was introduced.
// ---------------------------------------------------------------------------

// The console has NO hash router: every nav click is preventDefault()-ed into
// AppViewModel.navigate() and the URL never changes. Three design artifacts (ux.md:8,
// codebase-snapshot.md:272, source.md:288) describe navigation as "hash-routed" and are wrong; the
// design-doc (L99) is the correct source. Introducing a router would be a navigation-model
// departure landing outside every pinned test.
//
// The pin is per alternative, not a total: a total of two would let a router be traded for the
// comment, and RL-164's one build reload is the only `window.location` use the console may hold.
func TestTelemetryPanel_NoHashRouterIntroduced(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	const why = "two uses: the comment denying a router and the one build reload (RL-164)"
	for _, pin := range []struct {
		pattern string
		want    int
	}{
		{`popstate`, 1},
		{`hashchange`, 0},
		{`location\.hash`, 0},
		{`window\.location`, 1},
	} {
		if n := len(regexp.MustCompile(pin.pattern).FindAllString(appJS, -1)); n != pin.want {
			t.Errorf("app.js: %s must occur exactly %d time(s), got %d — %s; no routing machinery may be introduced", pin.pattern, pin.want, n, why)
		}
	}
	re := regexp.MustCompile(`hashchange|popstate|location\.hash|window\.location`)
	if n := len(re.FindAllString(appJS, -1)); n != 2 {
		t.Errorf("app.js: expected exactly 2 hash/popstate/window.location occurrences, got %d — %s", n, why)
	}
}

// ---------------------------------------------------------------------------
// AC 3b — the telemetry view-model registers no timer.
// ---------------------------------------------------------------------------

// Scoping note. The outline originally proposed
//
//	awk '/TelemetryViewModel/,/^  };/' app.js | grep -c 'setInterval|setTimeout'
//
// and peer review falsified it. The falsification's CONCLUSION is right and its stated mechanism is
// wrong: the view-model literals do close with a 2-space `};` (twelve such terminators exist), so
// the end anchor is fine. The real defect is that an awk range RE-TRIGGERS on every later mention of
// the start pattern, and the last mention has no following terminator, so the range runs to EOF and
// sweeps in boot()'s timers. An ANCHORED extraction has no such behaviour, which is why this test
// uses vmObjectBody — already package-level, already documented, already used by the contract trace.
func TestTelemetryPanel_NoTimerRegistered(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))

	body, ok := vmObjectBody(appJS, "TelemetryViewModel")
	if !ok {
		t.Fatal("app.js: TelemetryViewModel is not declared as a top-level `var TelemetryViewModel = {` object literal")
	}
	if hits := reTimerCall.FindAllString(body, -1); len(hits) != 0 {
		t.Errorf("TelemetryViewModel must register no timer, found %v — Decision 9: on-demand plus Refresh, no auto-poll and no auto-retry against a rendered dark state", hits)
	}
	for _, fn := range []string{fnBanner, fnSteps} {
		if hits := reTimerCall.FindAllString(funcBody(appJS, fn), -1); len(hits) != 0 {
			t.Errorf("%s must register no timer, found %v", fn, hits)
		}
	}

	// Repo-wide PINS, not bans: both counts are legitimate pre-existing call sites (boot()'s 5s
	// Floor poll and the 1s staleness clock; the toast dismissal and the boot-class removal). A ban
	// would false-fail on all four; a pin catches any telemetry addition anywhere in the file,
	// including in helpers outside the view-model literal.
	if n := strings.Count(appJS, "setInterval"); n != 2 {
		t.Errorf("app.js: setInterval count must stay at 2 (the 5s Floor poll and the 1s staleness clock), got %d", n)
	}
	if n := strings.Count(appJS, "setTimeout"); n != 2 {
		t.Errorf("app.js: setTimeout count must stay at 2 (the toast dismissal and the boot-class removal), got %d", n)
	}
}

// ---------------------------------------------------------------------------
// AC 5 — every state renders distinctly, none renders an empty pane.
// ---------------------------------------------------------------------------

func TestTelemetryPanel_EveryStateRendersDistinctly(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	for _, v := range checkTelemetryStates(appJS, telemetryStateCatalogue()) {
		t.Error(v)
	}
}

// ---------------------------------------------------------------------------
// AC 5, filter axis — an empty breakdown is not an idle factory (RL-124).
// ---------------------------------------------------------------------------

// Session metrics is read from the report's breakdowns (D-3 (a)). An empty `by_agent` has two
// honest readings the payload's `coverage` tells apart: nothing closed in the range, or every step
// in it was recorded before the upgrade and so carries no figure. The idle sentence collapses both
// into "the factory did nothing", which is false for the second.
func TestTelemetryPanel_MetricsEmptyIsNotRenderedAsIdle(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	for _, v := range checkMetricsEmpty(funcBody(appJS, "renderTelemetryMetrics")) {
		t.Error(v)
	}
}

// Corruption must never render as "no records yet". This guards a defect that the structural
// assertions above did NOT catch and that only executing the renderer against report-corrupt.json
// revealed: the pane emitted a bare "No step records yet" for a payload with zero rows but
// malformed=2 / dropped=7, which is a false statement to an operator whose records exist and cannot
// be read. The CLI is explicit that loss is "reported before the empty check, not after it"
// (internal/cmd/telemetry.go:277-280), so the ordering is the assertion.
func TestTelemetryPanel_CorruptionNeverReadsAsEmpty(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	body := funcBody(appJS, fnSteps)
	if body == "" {
		t.Fatalf("app.js: no function %s", fnSteps)
	}
	for _, counter := range []string{"malformed", "dropped", "dropped_unexported"} {
		if !strings.Contains(body, counter) {
			t.Errorf("%s must read stats.%s — all three counters count, including the never-exported one the CLI's own degraded predicate omits", fnSteps, counter)
		}
	}
	iLoss := strings.Index(body, "malformed")
	iEmpty := strings.Index(body, copyHealthyEmpty)
	if iEmpty >= 0 && iLoss >= 0 && iLoss > iEmpty {
		t.Error("the loss check must precede the empty-state copy — a log whose every line is corrupt renders no rows, and 'no records yet' is exactly the wrong thing to tell that operator")
	}
	if iEmpty < 0 {
		t.Errorf("%s must carry the pinned unfiltered-empty copy verbatim", fnSteps)
	}
}

// "Never a blank pane" is a guarantee about EVERY surface, not just the one with an acceptance
// criterion. Each pane renderer must carry an empty-state sentence, a not-yet-loaded sentence, and a
// read-failure sentence, and must paint its shell before any fetch resolves.
func TestTelemetryPanel_NoSurfaceRendersBlank(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))

	for _, fn := range []string{"renderTelemetrySteps", "renderTelemetryBreakdowns", "renderTelemetryTokens", "renderTelemetryMetrics"} {
		body := stripJSComments(funcBody(appJS, fn))
		if body == "" {
			t.Errorf("app.js: no function %s", fn)
			continue
		}
		// Every early exit must have painted something first: an empty pane is the failure this
		// feature exists to remove, so a bare `return` before any appendChild is the shape to refuse.
		if !strings.Contains(body, "appendChild") {
			t.Errorf("%s never appends a node — it can only render blank", fn)
		}
		if n := len(callArgs(body, "el")); n < 3 {
			t.Errorf("%s builds only %d elements; it cannot cover loading / failed / empty / populated", fn, n)
		}
		for _, needed := range []string{"Fail", "still loading", "could not"} {
			if !strings.Contains(body, needed) {
				t.Errorf("%s must render a distinct state for %q rather than falling through to an empty pane", fn, needed)
			}
		}
		// The zero-row case is the one that actually renders nothing if its guard is deleted, so it
		// is pinned per surface rather than inferred from the presence of other states.
		if !regexp.MustCompile(`(?:rows\.length === 0|length === 0)`).MatchString(body) {
			t.Errorf("%s must branch on an empty row set — without that guard the pane renders nothing at all", fn)
		}
		if !strings.Contains(body, "No ") {
			t.Errorf("%s must carry an explicit empty-state sentence beginning \"No \" — a pane with rows deleted must still say something", fn)
		}
	}

	// The banner's own all-green fallback: when no axis emitted a line, something must still be said.
	banner := stripJSComments(funcBody(appJS, fnBanner))
	if !strings.Contains(banner, "!host.firstChild") {
		t.Error("the banner must carry an all-green fallback keyed on an empty host — otherwise a fully healthy factory renders a blank banner, which is the blank pane this feature exists to remove")
	}

	// The shell is painted SYNCHRONOUSLY on activate, before any fetch resolves — otherwise the
	// panel is blank for up to 35 seconds on exactly the dead-backend path it exists to serve.
	act := stripJSComments(funcBody(appJS, "") + appJS)
	if !regexp.MustCompile(`activate:\s*function[\s\S]{0,400}?renderTelemetry\(\)[\s\S]{0,200}?refresh\(\)`).MatchString(act) {
		t.Error("TelemetryViewModel.activate must call renderTelemetry() synchronously BEFORE refresh() — otherwise nothing paints until the slowest fetch returns")
	}
}

// The two-truths half that names the STARTUP DEFAULT lives in the chrome renderer, not the banner.
// Asserting it against the banner would silently never fire, which is how an unreferenced constant
// leaves a required guarantee unenforced.
func TestTelemetryPanel_TwoTruthsLabelled(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	body := stripJSComments(funcBody(appJS, "renderTelemetryChrome"))
	if body == "" {
		t.Fatal("app.js: no function renderTelemetryChrome")
	}
	if !strings.Contains(strings.ToLower(body), copyCurrentRecording) {
		t.Errorf("the gate must be labelled %q — never a bare on/off", copyCurrentRecording)
	}
	if !strings.Contains(body, copyStartupDefault) {
		t.Errorf("the chrome must name the %q as a separate artifact — the two can legitimately disagree and an operator reads one as a bug otherwise", copyStartupDefault)
	}
	if !strings.Contains(body, "startup.json") {
		t.Error("the cross-reference must name startup.json — the Settings page renders no telemetry control, so pointing at it would be a dead pointer")
	}
}

// ---------------------------------------------------------------------------
// Protective assertions — the DO-NOT-CHANGE list. These pass BEFORE the implementation and must
// keep passing; they exist to prove the new panel did not disturb what it sits beside.
// ---------------------------------------------------------------------------

func TestTelemetryPanel_ProtectsPinnedInvariants(t *testing.T) {
	indexHTML := readAsset(t, filepath.Join(staticDir, "index.html"))
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	varsCSS := readAsset(t, filepath.Join(staticDir, "styles", "variables.css"))

	// #nav-floor keeps BOTH frozen attributes; it is the one anchor that does.
	if !regexp.MustCompile(`id="nav-floor"[^>]*href="/"`).MatchString(indexHTML) {
		t.Error(`index.html: #nav-floor must keep href="/"`)
	}
	if !regexp.MustCompile(`id="nav-floor"[^>]*aria-current="page"`).MatchString(indexHTML) {
		t.Error(`index.html: #nav-floor must keep its initial aria-current="page" for the pre-JS first paint`)
	}
	// The new anchor must NOT carry a second frozen aria-current — syncNav owns the attribute.
	if regexp.MustCompile(`id="nav-telemetry"[^>]*aria-current`).MatchString(indexHTML) {
		t.Error(`index.html: #nav-telemetry must not hardcode aria-current — JS owns the highlight`)
	}

	// variables.css pins (palette_audit_test.go) survive: additive tokens only.
	if !strings.Contains(varsCSS, "@import") {
		t.Error("variables.css: the @import must stay (identical-stacks fallback, Decision 7)")
	}
	if strings.Contains(varsCSS, "@font-face") {
		t.Error("variables.css: no @font-face this phase")
	}
	for _, tok := range []string{"--font-display:", "--font-body:", "--font-mono:", "--rarity-legendary:", "--rarity-epic:", "--rarity-rare:", "--rarity-common:"} {
		if !strings.Contains(varsCSS, tok) {
			t.Errorf("variables.css: token %q must remain declared", tok)
		}
	}

	// The shared refresh strip stays Floor-bound; the telemetry section carries its OWN controls.
	if !strings.Contains(appJS, "refresh: function () { return FloorViewModel.refresh(); }") {
		t.Error("app.js: AppViewModel.refresh must stay bound to the Floor — the telemetry section owns a separate Refresh, and reworking the shared strip is out of scope")
	}

	// No rarity class token may enter via the new markup (palette_audit_test.go:67-80).
	reRarity := regexp.MustCompile(`r-(legendary|epic|rare|common)`)
	for name, src := range map[string]string{"index.html": indexHTML, "app.js": appJS} {
		if hits := reRarity.FindAllString(src, -1); len(hits) != 0 {
			t.Errorf("%s must not carry a literal rarity class token, found %v", name, hits)
		}
	}
}

// The silent-fallback ban (decisions.md D5) applied to the telemetry path specifically: coercing a
// missing DTO value to zero or to an empty string converts an unknown into a confident false
// statement, which is the precise defect this whole feature exists to remove.
func TestTelemetryPanel_NoSilentFallbacks(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	body, ok := vmObjectBody(appJS, "TelemetryViewModel")
	if !ok {
		t.Fatal("app.js: TelemetryViewModel is not declared")
	}
	scopes := []string{body, funcBody(appJS, fnBanner), funcBody(appJS, fnSteps)}
	for _, sc := range scopes {
		if hits := reZeroFallback.FindAllString(sc, -1); len(hits) != 0 {
			t.Errorf("telemetry path must not coerce an unknown to zero, found %v", hits)
		}
	}
}

// ---------------------------------------------------------------------------
// Self-negatives — each proves its checker matches the FIXED form and rejects the OLD one, so a
// green run cannot be vacuous. Templates: nav_test.go:108-168, agentdetail_test.go:100-119.
// ---------------------------------------------------------------------------

func TestTelemetryPanelSelfNegative_ViewRegistration(t *testing.T) {
	oldNav := `<a id="nav-settings" href="#settings" data-route="settings">Settings</a>`
	newNav := `<a id="nav-telemetry" href="#telemetry" data-route="telemetry">Telemetry</a>`
	if reNavTelemetryDataRoute.MatchString(oldNav) {
		t.Error("reNavTelemetryDataRoute false-positive on the OLD nav block (no telemetry anchor)")
	}
	if !reNavTelemetryDataRoute.MatchString(newNav) {
		t.Error("reNavTelemetryDataRoute failed to match the FIXED nav anchor")
	}
	if !reNavTelemetryDataRoute.MatchString(`<a data-route="telemetry" id="nav-telemetry">Telemetry</a>`) {
		t.Error("reNavTelemetryDataRoute must match regardless of id/data-route attribute order")
	}

	if reViewTelemetryHidden.MatchString(`<section id="view-telemetry">`) {
		t.Error("reViewTelemetryHidden false-positive on a section shipped WITHOUT hidden")
	}
	if !reViewTelemetryHidden.MatchString(`<section id="view-telemetry" hidden>`) {
		t.Error("reViewTelemetryHidden failed to match the FIXED hidden section")
	}

	// Placement: a branch ABOVE syncNav(route) must be rejected. nav_test.go cannot catch this —
	// its range terminates on the earlier syncNav('floor') — so this self-negative is the only
	// thing standing between the correct placement and a tab whose highlight never moves.
	badPlacement := `navigate: function (route) {
      if (route === 'telemetry') { TelemetryViewModel.activate(); return; }
      this.currentRoute = route;
      syncNav(route);
    }`
	goodPlacement := `navigate: function (route) {
      this.currentRoute = route;
      syncNav(route);
      if (route === 'telemetry') { TelemetryViewModel.activate(); return; }
      this.goHome();
    }`
	if reNavigateTelemetryBranch.MatchString(badPlacement) {
		t.Error("reNavigateTelemetryBranch false-positive on a branch placed ABOVE syncNav(route) — that ships a tab whose highlight never moves")
	}
	if !reNavigateTelemetryBranch.MatchString(goodPlacement) {
		t.Error("reNavigateTelemetryBranch failed to match the correct placement below syncNav(route)")
	}
}

func TestTelemetryPanelSelfNegative_TimerScoping(t *testing.T) {
	// The anchored extraction is BOUNDED — this is the property the awk range lacked.
	fixture := `  var TelemetryViewModel = {
    data: null,
    refresh: function () { return API.get('/api/telemetry'); }
  };

  function boot() {
    setInterval(tickStale, 1000);
    window.setTimeout(function () {}, 1400);
  }`
	body, ok := vmObjectBody(fixture, "TelemetryViewModel")
	if !ok {
		t.Fatal("vmObjectBody failed to find the simulated TelemetryViewModel")
	}
	if strings.Contains(body, "boot()") || reTimerCall.MatchString(body) {
		t.Errorf("vmObjectBody over-ran the literal into boot() — the extraction is not bounded; got:\n%s", body)
	}

	planted := `  var TelemetryViewModel = {
    refresh: function () { setInterval(this.poll, 5000); }
  };`
	pbody, ok := vmObjectBody(planted, "TelemetryViewModel")
	if !ok {
		t.Fatal("vmObjectBody failed on the planted fixture")
	}
	if !reTimerCall.MatchString(pbody) {
		t.Error("reTimerCall failed to catch a timer planted inside the view-model — the check would be vacuous")
	}
}

func TestTelemetryPanelSelfNegative_StateDistinctness(t *testing.T) {
	// A collapsed renderer: one message for every degraded state. It must read RED.
	collapsed := `function renderTelemetryBanner(status) {
    var host = byId('tel-banner');
    host.innerHTML = '';
    host.appendChild(el('p', '', 'Telemetry is unavailable.'));
  }`
	if len(checkTelemetryStates(collapsed, telemetryStateCatalogue())) == 0 {
		t.Error("checkTelemetryStates passed a COLLAPSED renderer that emits one message for every state — the checker is vacuous")
	}

	// A renderer missing only the banner function entirely.
	if len(checkTelemetryStates(`function somethingElse() {}`, telemetryStateCatalogue())) == 0 {
		t.Error("checkTelemetryStates passed a source with no banner renderer at all")
	}

	// Containment: leaf A's copy is a substring of leaf B's, so one render satisfies both presence
	// checks. This is the vacuity hole that pairwise INEQUALITY would miss entirely.
	contained := []telemetryState{
		{id: "a", detect: []string{"x"}, copy: "backend unreachable", next: "n"},
		{id: "b", detect: []string{"x"}, copy: "backend unreachable — credential rejected", next: "n"},
	}
	src := `function renderTelemetryBanner() { x; 'backend unreachable — credential rejected'; 'n'; installed; recording; probed; }`
	vs := checkTelemetryStates(src, contained)
	found := false
	for _, v := range vs {
		if strings.Contains(v, "contains state") {
			found = true
		}
	}
	if !found {
		t.Errorf("checkTelemetryStates failed to flag CONTAINMENT between two states' copy — got %v", vs)
	}

	// Axis order: recording emitted before installed must read RED (T-5 fixes the order).
	misordered := `function renderTelemetryBanner() { if (recording.enabled === false) {} if (degradedInstalled) {} if (backend.probed === true) {} }`
	ordered := false
	for _, v := range checkTelemetryStates(misordered, nil) {
		if strings.Contains(v, "fixed order") {
			ordered = true
		}
	}
	if !ordered {
		t.Error("checkTelemetryStates failed to flag a misordered axis emission — the stack order is normative (T-5)")
	}
}

// The probe-verdict checker replaces two source-literal rows that would have MANDATED hardcoding a
// root-owned sentence. These fixtures prove the replacement is stricter, not looser: it rejects the
// hardcoding the old rows would have required, and it rejects a renderer that drops the payload's
// sentence entirely.
func TestTelemetryPanelSelfNegative_ProbeVerdicts(t *testing.T) {
	hardcoded := `{
    if (sig.status === 404) { line('token usage: reachable but the address is not served (HTTP 404) — data sent here is discarded'); }
  }`
	sawHardcode := false
	for _, v := range checkProbeVerdicts(hardcoded) {
		if strings.Contains(v, "hardcodes the probe sentence") {
			sawHardcode = true
		}
	}
	if !sawHardcode {
		t.Error("checkProbeVerdicts failed to reject a renderer that hardcodes the root's probe sentence — that copy would drift from ProbeResult.Summary() unnoticed")
	}

	dropped := `{ if (sig.status === 401) { line('something went wrong'); } }`
	sawDropped := false
	for _, v := range checkProbeVerdicts(dropped) {
		if strings.Contains(v, "render signal.summary verbatim") {
			sawDropped = true
		}
	}
	if !sawDropped {
		t.Error("checkProbeVerdicts failed to reject a renderer that discards the payload's own verdict sentence")
	}

	good := `{
    if (sig.status === 401 || sig.status === 403) { next = 'Check .agentfactory/secrets/telemetry.root, or re-run the quickstart credential step.'; }
    else if (sig.status === 404) { next = 'Check that the configured endpoint ends in /api/default.'; }
    else if (sig.status === 0) { next = 'Next: start a login shell (bash -l).'; }
    telLine(host, sig.summary, next);
  }`
	if v := checkProbeVerdicts(good); len(v) != 0 {
		t.Errorf("checkProbeVerdicts must accept a renderer that shows signal.summary verbatim with per-class next steps; got %v", v)
	}
}

// ---------------------------------------------------------------------------
// Issue #584 (contributing gap #7): correlated-failure dedup in the banner.
// ---------------------------------------------------------------------------

// reBackendSignalsForEach anchors the per-signal loop checkBannerCollapse protects
// — it must remain reachable for the MIXED-status case (DO-NOT-CHANGE).
var reBackendSignalsForEach = regexp.MustCompile(`\(backend\.signals\s*\|\|\s*\[\]\)\.forEach`)

// reBannerConstantOperand catches a boolean literal used as an operand of && or ||.
// `length > 0 &&` is a comparison and does not match; `false &&` does.
//
// It is applied to the collapse predicate's own statement, with comparisons against boolean
// literals removed first (reBannerBoolComparison). Both narrowings are deliberate: a bare
// whole-body scan fires on a perfectly ordinary `backend.probed === true && …` elsewhere in
// the renderer, and reports it as a broken collapse predicate — a test failing far from the
// edit with a message pointing somewhere else, which is the exact pathology thread T5 exists
// to document.
var reBannerConstantOperand = regexp.MustCompile(`\b(?:true|false)\s*(?:&&|\|\|)|(?:&&|\|\|)\s*(?:true|false)\b`)

// reBannerBoolComparison matches `=== true`, `!== false`, `== true`, … — a comparison whose
// right-hand side is a boolean literal, which is not a constant operand.
var reBannerBoolComparison = regexp.MustCompile(`[=!]==?\s*(?:true|false)\b`)

// bannerCollapsePredicate returns the statement that assigns the collapse predicate, scoping
// the constant-operand check to it rather than to the whole renderer.
//
// It anchors on the `.every(` whose callback tests the transport status — not merely the
// first `.every(` in the body — so an unrelated `.every(` added earlier cannot unbind the
// check and let a constant operand back in. The statement's end is found with quote- and
// brace-awareness: the `;` inside the callback body (`return sig.status === 0;`) is NOT the
// end of the statement, and stopping there would leave any trailing operand unscanned.
func bannerCollapsePredicate(body string) string {
	at := -1
	for _, idx := range everyCallOffsets(body) {
		if arg := callArgAt(body, idx); strings.Contains(arg, "status ===") {
			at = idx
			break
		}
	}
	if at < 0 {
		return ""
	}
	start := strings.LastIndex(body[:at], ";")
	if start < 0 {
		start = 0
	} else {
		start++
	}
	depth, inString := 0, byte(0)
	for i := at; i < len(body); i++ {
		ch := body[i]
		if inString != 0 {
			if ch == '\\' {
				i++
			} else if ch == inString {
				inString = 0
			}
			continue
		}
		switch ch {
		case '\'', '"':
			inString = ch
		case '{', '(':
			depth++
		case '}', ')':
			depth--
		case ';':
			if depth <= 0 {
				return body[start : i+1]
			}
		}
	}
	return body[start:]
}

// everyCallOffsets lists the byte offsets of each `.every(` in body.
func everyCallOffsets(body string) []int {
	var out []int
	for i := 0; ; {
		j := strings.Index(body[i:], ".every(")
		if j < 0 {
			return out
		}
		out = append(out, i+j)
		i += j + len(".every(")
	}
}

// callArgAt returns the parenthesised argument text of the call beginning at off.
func callArgAt(body string, off int) string {
	open := strings.Index(body[off:], "(")
	if open < 0 {
		return ""
	}
	start := off + open + 1
	depth := 1
	for i := start; i < len(body); i++ {
		switch body[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return body[start:i]
			}
		}
	}
	return ""
}

// checkBannerCollapse pins Step 5b's all-refused collapse: exactly one line, carrying every
// signal's own cause, when every backend signal reports status === 0 — while the per-signal
// path stays unconditionally reachable for any MIXED-status combination (DO-NOT-CHANGE —
// the dedup applies ONLY to the all-refused case).
//
// The constant is checked INSIDE the .every( callback, not anywhere in the body. That
// distinction is the whole protection: `status === 0` appears twice in this renderer — once
// in the collapse predicate and once in the per-signal transport branch — so a whole-body
// containment test is satisfied by the arm the collapse REPLACES. Two mutations were
// reproduced walking straight through the containment version with the suite green
// (PR #585, S3): `var allRefused = false && …`, and the predicate's constant changed to 999.
// `.some(` vs `.every(` was caught, so the shape was pinned and the value was not.
func checkBannerCollapse(body string) []string {
	var v []string
	if body == "" {
		return []string{fmt.Sprintf("app.js: no function %s — cannot check the banner collapse shape", fnBanner)}
	}
	body = stripJSComments(body)

	if !strings.Contains(body, ".every(") {
		v = append(v, "no `.every(` predicate found — the banner must test whether ALL backend signals report status === 0 before it can collapse them into one line instead of iterating per-signal (issue #584: connection refused on all three probes)")
	}

	// The predicate's own constant, read out of the .every( callback's source.
	pinned := false
	for _, arg := range callArgs(body, ".every") {
		if strings.Contains(arg, "status === 0") {
			pinned = true
			break
		}
	}
	if !pinned {
		v = append(v, "the collapse predicate does not test `status === 0` inside its own `.every(` callback — status === 0 is the value probeOne leaves when the request never completed (probe.go:145-148), and any other constant makes the collapsed line unreachable while the literal survives in the per-signal branch, satisfying a whole-body scan")
	}

	// A constant operand short-circuits the predicate while every literal below survives as
	// dead code — the assignment-shaped sibling of the constant-true guard checked above.
	// Scoped to the predicate's own statement, and comparisons against booleans are removed
	// first, so only a genuine constant operand is reported.
	predicate := reBannerBoolComparison.ReplaceAllString(bannerCollapsePredicate(body), "")
	if loc := reBannerConstantOperand.FindString(predicate); loc != "" {
		v = append(v, fmt.Sprintf("the collapse predicate contains the constant boolean operand %q — a predicate that can never be true renders the per-signal lines forever while the collapsed branch stays in the file satisfying every source scan", strings.TrimSpace(loc)))
	}

	if !reBackendSignalsForEach.MatchString(body) {
		v = append(v, "the per-signal (backend.signals || []).forEach(...) path must remain present and unconditionally reachable — it is the only path for MIXED-status failures, which the collapse must never swallow")
	}
	return v
}

func TestTelemetryPanel_BannerCollapsesAllThreeStatusZero(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	for _, v := range checkBannerCollapse(funcBody(appJS, fnBanner)) {
		t.Error(v)
	}
}

// TestTelemetryPanelSelfNegative_BannerCollapse proves checkBannerCollapse
// distinguishes today's always-N-lines shape from a correct collapsed one.
func TestTelemetryPanelSelfNegative_BannerCollapse(t *testing.T) {
	current := `function renderTelemetryBanner(vm) {
    if (backend.probed === true) {
      (backend.signals || []).forEach(function (sig) {
        if (sig.ok) { return; }
        telLine(host, sig.summary, next);
      });
    }
  }`
	v := checkBannerCollapse(funcBody(current, fnBanner))
	if len(v) == 0 {
		t.Error("checkBannerCollapse accepted the current always-per-signal shape, which has no .every( collapse at all")
	}

	fixed := `function renderTelemetryBanner(vm) {
    if (backend.probed === true) {
      var allZero = (backend.signals || []).length === 3 && (backend.signals || []).every(function (s) { return s.status === 0; });
      if (allZero) {
        telLine(host, 'backend unreachable — all three signals', 'Next: start a login shell, or wait for the next af up/watchdog tick.');
      } else {
        (backend.signals || []).forEach(function (sig) {
          if (sig.ok) { return; }
          telLine(host, sig.summary, next);
        });
      }
    }
  }`
	if v := checkBannerCollapse(funcBody(fixed, fnBanner)); len(v) != 0 {
		t.Errorf("checkBannerCollapse rejected a correct collapsed shape: %v", v)
	}

	if v := checkBannerCollapse(""); len(v) == 0 {
		t.Error("checkBannerCollapse passed an absent renderer")
	}
}

// TestTelemetryPanel_BannerMixedStatusStillPerSignal is the negative half of the
// DO-NOT-CHANGE protection: an OVER-EAGER implementation that collapses on 1-of-3
// or 2-of-3 failures too must be rejected, not merely one that collapses correctly
// on 3-of-3. checkBannerCollapse's structural checks (above) cannot by themselves
// tell "collapses only on all-three" from "collapses too eagerly" — both contain
// .every(, status === 0, and the forEach fallback — so this is recorded as a
// documented LIMIT of the structural checker rather than papered over: closing it
// requires either an execution-level check (which this DOM-runtime-less module
// cannot do) or a stricter regex demanding the exact `sigs.length === 3` guard,
// which Phase 6 is not yet obligated to spell exactly this way. Tracked here so a
// reviewer sees the gap rather than assuming the checker already covers it.
func TestTelemetryPanel_BannerMixedStatusStillPerSignal(t *testing.T) {
	t.Skip("structural (non-DOM) checking cannot distinguish 'collapses only on all-three' " +
		"from 'collapses too eagerly' — see the doc comment on this test for the limitation " +
		"and what would close it; the forEach-survives assertion inside checkBannerCollapse is " +
		"the partial protection available at this module's level")
}

// --- Content-hash goldens over the Token usage and Session metrics panes: a change
// to either body cannot land without a re-pin here, so it cannot land unreviewed.
// Hashes rather than a hand-copied literal, since the bodies are large; each is
// computed over the comment-stripped source, matching this file's own normalization
// convention (stripJSComments) so a comment-only edit does not spuriously fail.

func TestTelemetryPanel_TokensAndMetricsPanesUnchangedByDedup(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	assertFuncBodyHash(t, appJS, "renderTelemetryTokens", "b6e1096d9ad1f0a8714474b971d982c764d88d37070e5de00c27c1dfd3c7e5ce")
	assertFuncBodyHash(t, appJS, "renderTelemetryMetrics", "391a1560295378e0caf2403b89c5d00fb09d8b89d6cd60a32b89bceb5fdc1407")
}

func assertFuncBodyHash(t *testing.T, src, name, wantHex string) {
	t.Helper()
	body := funcBody(src, name)
	if body == "" {
		t.Fatalf("app.js: no function %s", name)
	}
	sum := sha256.Sum256([]byte(stripJSComments(body)))
	if got := hex.EncodeToString(sum[:]); got != wantHex {
		t.Errorf("%s changed (comment-stripped sha256 = %s, want %s) — re-pin this hash only together "+
			"with a reviewed change to the pane", name, got, wantHex)
	}
}

// ---------------------------------------------------------------------------
// Phase 4 (#780): five filters, the Breakdowns pane, and panes sourced from the report. Copy is
// VERBATIM and carries the anchor that words it (RL-128); js_contract.md binds the console to
// exactly these strings.
// ---------------------------------------------------------------------------

const (
	// RL-122 — the seven cost_reason labels.
	copyReasonTranscriptExpired     = "not measurable: its transcript is no longer on the host"                      // ux.md:80
	copyReasonNoOpening             = "not measurable: its opening was never recorded"                               // ux.md:80
	copyReasonOpenedBeforeRecording = "covers this step only from when recording was turned on"                      // ux.md:79
	copyReasonUnverifiedShape       = "measured on a transcript shape this release does not know"                    // DD:252
	copyReasonForcedHorizon         = "unverified: settled at the time limit before all of its records were written" // RL-122
	copyReasonTranscriptNotFound    = "not measured yet: its transcript was not found from this process"             // DD:270
	copyReasonHistoryExpired        = "no figure: its cost record was deleted with history older than 13 months"     // RL-70

	// DD:393, ux.md:76-78 — the cost-state labels (decisions.md D25).
	copyStateExact         = "exact"
	copyStateSettling      = "settling: can still grow until the step's grading is in"
	copyStateOpen          = "open"
	copyStateBeforeUpgrade = "recorded before the upgrade"
	copyStatePartial       = "partial: part of it covers its step only from when recording was turned on"
	copyStateUnverified    = "unverified: part of it was settled without proof that every record was complete, or on a shape this release does not know"
	copyStateUnmeasured    = "incomplete: part of it has no figure"

	// DD:393, ux.md:75, D-6 (b) — dollar cells (decisions.md D20).
	copyNoRate         = "no rate"
	copyNoRateGateway  = "no rate: ran through a gateway"
	copyNoSum          = "no sum: "
	copyNoRateFor      = "no rate for "
	copyPartHasNoRate  = "part of it has no rate"
	copyViaGatewayTail = "; ran through a gateway"

	// DD:394, ux.md:89-96, RL-126 — headings and captions (decisions.md D24).
	copyDollarHeading     = "List-price equivalent (USD)"
	copyDollarCaptionHead = "list-price equivalent at the provider's published rates as of "
	copyDollarCaptionTail = "; not your bill"
	copyAsOfUnknown       = "an unknown date"
	copyActiveTimeCaption = "working time summed over the agent's sessions, sub-agents, nested sessions and graders; idle excluded; can exceed elapsed time when sub-agents run in parallel"
	copyConfiguredProfile = "Configured profile"
	copyModelHeading      = "Model"

	// DD:393, RL-122 — the oldest date every total covers (decisions.md D21).
	copyCoverSince = "figures cover records since "
	copyCoverNone  = "figures cover records since — no record is retained yet"

	// DD:596, DD:756 — the date figures are exact from (decisions.md D29, escalated, provisional).
	copyExactNone            = "no step has been settled since the upgrade yet"
	copyBeforeUpgradeLeftOut = " steps recorded before the upgrade are left out; figures are exact from "

	// RL-104 — a read that did not finish inside its budget (decisions.md D26).
	copyUnfinishedRead = "This read was cut short by its time or size budget; the figures below cover part of the records."

	// DD:395, RL-117 — the older-af explanation and the pane sentence (decisions.md D14).
	copyOlderAf     = "This af is older than the console: it reports no filter options or cost figures, so the model, step and time-range filters are turned off. Upgrade af to use them."
	copyOlderAfPane = "this af reports no cost"

	// ux.md:55-58 — the model note and the range line (decisions.md D13).
	copyModelNote = "A step matches when any of its requests reported this model; its figures then count only that model's requests, so a row shows less than the step's full total."
	copyRangeLine = "steps and run lines that closed in this range"

	// DD:391, decisions.md D21 — the tel-window text.
	copyRangeAll      = "all retained records, since "
	copyRangeAllNone  = "all retained records (none retained yet)"
	copyRangeFromOpen = "the oldest record"

	// RL-124 — the external-endpoint next step and the Session metrics empty states.
	copyExternalNext            = "Next: Token usage and session metrics are read from local records; use that backend's own UI for its dashboards."
	copyMetricsNoneClosed       = "No step closed in the selected range"
	copyMetricsAllBeforeUpgrade = "Every step in this range was recorded before the upgrade; figures are exact from "
	copyMetricsIdle             = "No session metrics in this window"

	// RL-119, decisions.md D27 — the head of the step pane's filtered empty text.
	copyStepsFilteredHead = `No step records match the filters you applied (agent "`

	// RL-6, ux.md:58 — the preset labels.
	copyPreset24h = "Last 24 hours"
	copyPreset7d  = "7 days"
	copyPreset30d = "30 days"
	copyPresetAll = "All retained"

	// RL-125, decisions.md D27 — the subtitle and the window line.
	copySubtitle   = "Step timings, cost breakdowns, token usage and session metrics, read from this factory's local records for the range you choose. Degradation is reported as data — every state below names what is wrong and what to do about it."
	copyWindowLine = `range <span class="tel-mono" id="tel-window">`
)

type telPair struct{ code, label string }

var telReasonLabels = []telPair{
	{"transcript_expired", copyReasonTranscriptExpired},
	{"no_opening", copyReasonNoOpening},
	{"opened_before_recording", copyReasonOpenedBeforeRecording},
	{"unverified_shape", copyReasonUnverifiedShape},
	{"forced_horizon", copyReasonForcedHorizon},
	{"transcript_not_found", copyReasonTranscriptNotFound},
	{"history_expired", copyReasonHistoryExpired},
}

var telStateLabels = []telPair{
	{"exact", copyStateExact},
	{"settling", copyStateSettling},
	{"open", copyStateOpen},
	{"before_upgrade", copyStateBeforeUpgrade},
	{"partial", copyStatePartial},
	{"unverified", copyStateUnverified},
	{"unmeasured", copyStateUnmeasured},
}

// decisions.md D16.
var telPartWords = []telPair{
	{"own", "own work"}, {"subagent", "sub-agents"}, {"nested", "nested sessions"}, {"grading", "grading"},
}

// decisions.md D11.
var telRunlineWords = []telPair{
	{"before_first_step", "before the first step"}, {"between_steps", "between steps"},
	{"after_last_step", "after the last step"}, {"improvement", "improvement session"},
}

// RL-125: the statements this phase removes, each absent from app.js AND index.html with
// comment markers stripped and lines joined — the AC's hasntflat reading, so a phrase kept in a
// comment, or wrapped across two comment lines, still counts.
var telRemovedStatements = []string{
	"no per-step figure can be derived honestly",                    // app.js:2347 (AC check 5)
	"no token data arrived for this step",                           // app.js:2338, :2265-2266 (AC check 5)
	"do not honour the window above",                                // app.js:2461 (AC check 5)
	"use that backend's own UI for token usage and session metrics", // app.js:2184 (AC check 5)
	"recorded for this run, not attributable to a step",             // app.js:2340
	"Token data",     // app.js:2285, :2347
	"rows capped at", // app.js:2364
	"no query window — nothing was queried",                              // app.js:2364
	"No token rows for agent",                                            // app.js:2378
	"No token rows in this window.",                                      // app.js:2379
	"(tail — work that continued after the step closed)",                 // app.js:2396
	"This list is not the total.",                                        // app.js:2409
	"No session metric returned a value, though every one was queried",   // app.js:2442
	"No step records match the filter you applied",                       // app.js:2256
	"Step timings, token usage, and session metrics for this factory.",   // index.html:463
	`<p class="tel-meta">window <span class="tel-mono" id="tel-window">`, // index.html:500
}

var telNewControlIDs = []string{"tel-model", "tel-step", "tel-since", "tel-until"}

var telPresets = []struct{ id, key, label string }{
	{"tel-range-24h", "24h", copyPreset24h},
	{"tel-range-7d", "7d", copyPreset7d},
	{"tel-range-30d", "30d", copyPreset30d},
	{"tel-range-all", "all", copyPresetAll},
}

// The at-close keys DD:392 forbids on screen. out_tokens is also a cost.total/parts key (RL-122),
// so it is only forbidden where it would be read off a report row.
var telAtCloseOnlyKeys = []string{"think_tokens_est", "peak_ctx_tokens", "subagent_tokens", "cum_tokens_delta"}

var (
	reKindStep        = regexp.MustCompile(`\.kind\s*===\s*['"]step['"]`)
	reKindMissing     = regexp.MustCompile(`!\s*\(\s*['"]kind['"]\s+in\s+[\w$]+\s*\)|!\s*[\w$.]+\.kind\b|\.kind\s*===?\s*(?:undefined|null)\b|typeof\s+[\w$.]+\.kind\b`)
	reKindNotRunLine  = regexp.MustCompile(`\.kind\s*!==?\s*['"]run_line['"]`)
	reInnerHTMLFilled = regexp.MustCompile(`innerHTML\s*=\s*(?:[^'"\s]|'[^']|"[^"])`)
	reFiltersIn       = regexp.MustCompile(`['"]filters['"]\s+in\s+[\w$]+`)
	reProfileIn       = regexp.MustCompile(`['"]profile['"]\s+in\s+[\w$]+`)
	reModelRead       = regexp.MustCompile(`([\w$]+)\.model\b`)
	reRangeReanchor   = regexp.MustCompile(`\.(?:since|until)\s*=\s*(?:[^'"\s=]|'[^']|"[^"])`)
	reReceivedAtStamp = regexp.MustCompile(`receivedAt\s*=\s*Date\.now\(\)`)
	reBrowserMath     = regexp.MustCompile(`\b(?:parseFloat|parseInt|Number)\s*\(|\.toFixed\s*\(`)
	reObjMember       = regexp.MustCompile(`(?:^|[{,\s])([A-Za-z_$][\w$]*)\s*:\s*(?:'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")`)
	reRenderEntry     = regexp.MustCompile(`function renderTelemetry\(\)\s*\{[^}]*\}`)
	reLeadingComment  = regexp.MustCompile(`(?m)^[ \t]*(?://|#)+[ \t]?`)
	reWhitespaceRun   = regexp.MustCompile(`\s+`)
)

// hasJSLit reports whether src carries s as a JavaScript string literal in either quote style, so a
// check binds to an emitted literal rather than to a word inside some longer string.
func hasJSLit(src, s string) bool {
	return strings.Contains(src, "'"+strings.ReplaceAll(s, "'", `\'`)+"'") ||
		strings.Contains(src, `"`+strings.ReplaceAll(s, `"`, `\"`)+`"`)
}

// flattenStatements is the AC's hasntflat reading: comment markers stripped per line, every
// whitespace run joined to one space.
func flattenStatements(src string) string {
	return reWhitespaceRun.ReplaceAllString(reLeadingComment.ReplaceAllString(src, ""), " ")
}

func stripped(appJS, fn string) string { return stripJSComments(funcBody(appJS, fn)) }

// braceBlock returns src from its first '{' to the matching '}'.
func braceBlock(src string) string {
	open := strings.IndexByte(src, '{')
	if open < 0 {
		return ""
	}
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[open : i+1]
			}
		}
	}
	return ""
}

// vmMemberBody returns the body of a direct `name: function (…) {` member of a view-model literal
// (members sit at a four-space indent, contracttrace_test.go:89).
func vmMemberBody(vm, name string) string {
	loc := regexp.MustCompile(`\n    ` + regexp.QuoteMeta(name) + `:\s*function\s*\(`).FindStringIndex(vm)
	if loc == nil {
		return ""
	}
	return braceBlock(vm[loc[0]:])
}

func jsObjectLiteral(src, name string) string {
	at := strings.Index(src, "var "+name+" = {")
	if at < 0 {
		return ""
	}
	return braceBlock(src[at:])
}

func lineContaining(src, needle string) string {
	at := strings.Index(src, needle)
	if at < 0 {
		return ""
	}
	start := strings.LastIndexByte(src[:at], '\n') + 1
	end := strings.IndexByte(src[at:], '\n')
	if end < 0 {
		return src[start:]
	}
	return src[start : at+end]
}

// tagWithID returns the opening tag that carries id="<id>".
func tagWithID(html, id string) string {
	return regexp.MustCompile(`<[a-zA-Z]+\b[^>]*\bid="` + regexp.QuoteMeta(id) + `"[^>]*>`).FindString(html)
}

func tagName(tag string) string {
	if m := regexp.MustCompile(`^<([a-zA-Z]+)`).FindStringSubmatch(tag); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

func tagHasAttr(tag, attr string) bool {
	return regexp.MustCompile(`\s` + regexp.QuoteMeta(attr) + `(?:[\s>=/]|$)`).MatchString(tag)
}

func tagClasses(tag string) []string {
	if m := regexp.MustCompile(`\bclass="([^"]*)"`).FindStringSubmatch(tag); m != nil {
		return strings.Fields(m[1])
	}
	return nil
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// stepRowLoop returns the callback of the forEach that builds the step pane's rows (tr.tel-step-row),
// so a per-row assertion is bound to the row loop and not to code that runs once before it.
func stepRowLoop(steps string) string {
	for _, a := range callArgs(steps, ".forEach") {
		if strings.Contains(a, "tel-step-row") {
			return a
		}
	}
	return ""
}

// queryArgsAfter returns the telQuery argument text of `<url> + telQuery(…)` in src.
func queryArgsAfter(src, url string) string {
	loc := regexp.MustCompile(regexp.QuoteMeta(url) + `\s*\+\s*telQuery\(`).FindStringIndex(src)
	if loc == nil {
		return ""
	}
	return callArgAt(src, loc[1]-1)
}

func needAll(v []string, scope, body string, needles ...string) []string {
	for _, n := range needles {
		if !strings.Contains(body, n) {
			v = append(v, fmt.Sprintf("%s must contain %q", scope, n))
		}
	}
	return v
}

// checkFiveFilters pins RL-111/RL-118: the four new controls exist and are wired, the report
// request carries all six values and the usage request only agent and instance (RL-113, RL-121),
// and the options come from filters.options.
func checkFiveFilters(appJS, indexHTML string) []string {
	if appJS == "" || indexHTML == "" {
		return []string{"app.js or index.html is empty — no filter control can exist"}
	}
	var v []string
	for _, id := range append([]string{"tel-model-note"}, telNewControlIDs...) {
		if c := strings.Count(indexHTML, `id="`+id+`"`); c != 1 {
			v = append(v, fmt.Sprintf(`index.html: exactly one id=%q expected, got %d`, id, c))
		}
		if !strings.Contains(appJS, `byId('`+id+`')`) {
			v = append(v, fmt.Sprintf("app.js: must bind #%s by a literal byId('%s')", id, id))
		}
	}
	for _, id := range []string{"tel-model", "tel-step"} {
		if tagName(tagWithID(indexHTML, id)) != "select" {
			v = append(v, fmt.Sprintf("index.html: #%s must be a <select> filled from filters.options (RL-118)", id))
		}
	}
	for _, id := range []string{"tel-since", "tel-until"} {
		tag := tagWithID(indexHTML, id)
		if tagName(tag) != "input" || !strings.Contains(tag, `type="datetime-local"`) {
			v = append(v, fmt.Sprintf(`index.html: #%s must be an <input type="datetime-local"> (decisions.md D8)`, id))
		}
	}

	vm, ok := vmObjectBody(appJS, "TelemetryViewModel")
	if !ok {
		return append(v, "app.js: TelemetryViewModel is not declared")
	}
	vm = stripJSComments(vm)
	for _, f := range []struct{ name, init string }{
		{"model", "''"}, {"step", "''"}, {"since", "''"}, {"until", "''"}, {"preset", "'all'"}, {"olderAf", "false"},
	} {
		if !regexp.MustCompile(`\n\s+` + f.name + `:\s*` + regexp.QuoteMeta(f.init) + `\s*,`).MatchString(vm) {
			v = append(v, fmt.Sprintf("TelemetryViewModel must declare `%s: %s` — an unset filter is stored as the empty value it sends", f.name, f.init))
		}
	}
	if rq := queryArgsAfter(vm, "'/api/telemetry/report'"); rq == "" {
		v = append(v, "the report request must be '/api/telemetry/report' + telQuery([...]) — one builder, so no filter can be dropped from the request")
	} else {
		for _, n := range []string{"agent", "instance", "model", "step", "since", "until"} {
			if !hasJSLit(rq, n) {
				v = append(v, fmt.Sprintf("the report query must carry %q (the report reads six filters)", n))
			}
		}
	}
	if uq := queryArgsAfter(vm, "'/api/telemetry/usage'"); uq == "" {
		v = append(v, "the usage request must be '/api/telemetry/usage' + telQuery([...]) carrying agent and instance only (RL-113, RL-121)")
	} else {
		for _, n := range []string{"agent", "instance"} {
			if !hasJSLit(uq, n) {
				v = append(v, fmt.Sprintf("the usage query must still carry %q — the banner's backend lines read it (RL-121)", n))
			}
		}
		for _, n := range []string{"model", "step", "since", "until"} {
			if hasJSLit(uq, n) {
				v = append(v, fmt.Sprintf("the usage query carries %q — usage keeps two filters (RL-113)", n))
			}
		}
	}
	if q := stripped(appJS, "telQuery"); q == "" {
		v = append(v, "app.js: no function telQuery — the query builder js_contract.md names")
	} else if !strings.Contains(q, "encodeURIComponent") {
		v = append(v, "telQuery must pass every value through encodeURIComponent")
	}
	if sync := stripped(appJS, "telSyncOptions"); sync == "" {
		v = append(v, "app.js: no function telSyncOptions")
	} else {
		v = needAll(v, "telSyncOptions", sync, ".agents", ".runs", ".models", ".steps", ".run_lines", "telFillStepSelect(")
	}
	if fill := stripped(appJS, "telFillStepSelect"); fill == "" {
		v = append(v, "app.js: no function telFillStepSelect — step options are shown by title with their value beside it (decisions.md D11)")
	} else {
		v = needAll(v, "telFillStepSelect", fill, ".value", ".label", "TEL_RUNLINE_WORDS")
		if !regexp.MustCompile(`\.title\s*!==\s*''`).MatchString(fill) {
			v = append(v, "telFillStepSelect must test `title !== ''` explicitly before falling back to the label")
		}
		for _, s := range []string{"All steps", " (unknown)"} {
			if !hasJSLit(fill, s) {
				v = append(v, fmt.Sprintf("telFillStepSelect must emit %q", s))
			}
		}
	}
	if rt := stripped(appJS, "telRangeText"); rt == "" {
		v = append(v, "app.js: no function telRangeText — the range line has no source")
	} else {
		for _, s := range []string{copyRangeAll, copyRangeAllNone, copyRangeFromOpen, " to ", "now"} {
			if !hasJSLit(rt, s) {
				v = append(v, fmt.Sprintf("telRangeText must emit %q (decisions.md D21)", s))
			}
		}
	}
	wire := stripped(appJS, "wire(")
	for _, id := range telNewControlIDs {
		line := lineContaining(wire, "byId('"+id+"')")
		if !strings.Contains(line, "addEventListener('change'") || !strings.Contains(line, "setFilter(") {
			v = append(v, fmt.Sprintf("wire() must bind a 'change' listener on #%s that calls setFilter", id))
		}
	}
	if !strings.Contains(flattenStatements(stripJSComments(appJS)), copyModelNote) && !strings.Contains(flattenStatements(indexHTML), copyModelNote) {
		v = append(v, fmt.Sprintf("the model note must say %q (ux.md:57)", copyModelNote))
	}
	return v
}

// checkPresets pins RL-123: a preset computes two UTC instants once, when chosen; Refresh re-sends
// them and never reads the clock; choosing the preset again re-anchors, which only a click target
// can do (a <select> fires no change on re-choosing the same option).
func checkPresets(appJS, indexHTML string) []string {
	if appJS == "" || indexHTML == "" {
		return []string{"app.js or index.html is empty — no preset can exist"}
	}
	var v []string
	wire := stripped(appJS, "wire(")
	for _, p := range telPresets {
		tag := tagWithID(indexHTML, p.id)
		if tagName(tag) != "button" {
			v = append(v, fmt.Sprintf("index.html: #%s must be a <button> — re-choosing a preset re-anchors it, and a <select> fires no change for that", p.id))
			continue
		}
		if !strings.Contains(tag, `type="button"`) {
			v = append(v, fmt.Sprintf(`index.html: #%s must carry type="button"`, p.id))
		}
		cls := tagClasses(tag)
		if !containsString(cls, "tel-preset") {
			v = append(v, fmt.Sprintf("index.html: #%s must carry class tel-preset", p.id))
		}
		if containsString(cls, "seg") {
			v = append(v, fmt.Sprintf("index.html: #%s must not carry class seg — wire() binds every .seg button to the Floor's status filter", p.id))
		}
		m := regexp.MustCompile(`<button\b[^>]*\bid="` + regexp.QuoteMeta(p.id) + `"[^>]*>([^<]*)</button>`).FindStringSubmatch(indexHTML)
		if m == nil || strings.TrimSpace(m[1]) != p.label {
			v = append(v, fmt.Sprintf("index.html: #%s must read %q", p.id, p.label))
		}
		line := lineContaining(wire, "byId('"+p.id+"')")
		if !strings.Contains(line, "addEventListener('click'") || !strings.Contains(line, "choosePreset(") || !hasJSLit(line, p.key) {
			v = append(v, fmt.Sprintf("wire() must bind a 'click' listener on #%s that calls choosePreset('%s')", p.id, p.key))
		}
	}

	vm, ok := vmObjectBody(appJS, "TelemetryViewModel")
	if !ok {
		return append(v, "app.js: TelemetryViewModel is not declared")
	}
	vm = stripJSComments(vm)
	if choose := vmMemberBody(vm, "choosePreset"); choose == "" {
		v = append(v, "TelemetryViewModel must have a choosePreset member — the one place a preset reads the clock")
	} else {
		v = needAll(v, "choosePreset", choose, "telPresetRange(", "refresh(")
		if n := strings.Count(choose, "Date.now()"); n != 1 {
			v = append(v, fmt.Sprintf("choosePreset must read the clock exactly once (Date.now() count %d) — both instants come from one reading", n))
		}
		for _, f := range []string{"since", "until", "preset"} {
			if !regexp.MustCompile(`\.` + f + `\s*=`).MatchString(choose) {
				v = append(v, fmt.Sprintf("choosePreset must store .%s", f))
			}
		}
		if reTimerCall.MatchString(choose) {
			v = append(v, "choosePreset registers a timer — presets anchor once, with no timer (RL-123)")
		}
	}
	if refresh := vmMemberBody(vm, "refresh"); refresh == "" {
		v = append(v, "TelemetryViewModel must keep a direct refresh member")
	} else {
		r := reReceivedAtStamp.ReplaceAllString(refresh, "")
		for _, bad := range []string{"Date.now", "new Date", "telPresetRange(", "toISOString"} {
			if strings.Contains(r, bad) {
				v = append(v, fmt.Sprintf("refresh reads the clock (%q) — Refresh re-sends the chosen instants and never re-anchors them (RL-123)", bad))
			}
		}
		if reRangeReanchor.MatchString(r) {
			v = append(v, "refresh assigns since/until a value other than '' — only choosePreset and the from/to inputs may set the range (RL-123)")
		}
	}
	if rng := stripped(appJS, "telPresetRange"); rng == "" {
		v = append(v, "app.js: no function telPresetRange(preset, nowMs)")
	} else {
		v = needAll(v, "telPresetRange", rng, "new Date(", "toISOString()")
		if !strings.Contains(rng, "86400000") && !strings.Contains(rng, "24 * 60 * 60 * 1000") {
			v = append(v, "telPresetRange must count a day as 86400000 ms (UTC durations, decisions.md D10)")
		}
		for _, k := range []string{"24h", "7d", "30d", "all"} {
			if !hasJSLit(rng, k) {
				v = append(v, fmt.Sprintf("telPresetRange must handle the %q preset", k))
			}
		}
		if strings.Contains(rng, "Date.now") {
			v = append(v, "telPresetRange reads the clock itself — it takes nowMs, so the caller reads the clock once")
		}
		if !regexp.MustCompile(`since:\s*''`).MatchString(rng) || !regexp.MustCompile(`until:\s*''`).MatchString(rng) {
			v = append(v, "telPresetRange('all') must clear both instants to '' — all retained sends neither")
		}
		if reTimerCall.MatchString(rng) {
			v = append(v, "telPresetRange registers a timer")
		}
	}
	return v
}

// checkOlderAf pins RL-117: the older-af verdict is reached only after the relay failure and the
// error envelope are ruled out, it turns the four new controls and the presets off and says why,
// and freezeOptions runs only on a payload with no filters key (RL-118).
func checkOlderAf(appJS, indexHTML string) []string {
	if appJS == "" || indexHTML == "" {
		return []string{"app.js or index.html is empty — no older-af check can exist"}
	}
	var v []string
	if fn := stripped(appJS, "telOlderAf"); fn == "" {
		v = append(v, "app.js: no function telOlderAf(vm) — the older-af predicate")
	} else {
		iFail, iErr, iOld := strings.Index(fn, "reportFail"), strings.Index(fn, "'error'"), strings.Index(fn, "olderAf")
		if iFail < 0 || iErr < 0 || iOld < 0 || !(iFail < iErr && iErr < iOld) {
			v = append(v, fmt.Sprintf("telOlderAf must test reportFail, then state 'error', then olderAf, in that order (offsets %d/%d/%d) — a relay failure and an error envelope also lack filters and are not an older af (RL-117)", iFail, iErr, iOld))
		}
	}
	chrome := stripped(appJS, "renderTelemetryChrome") + stripped(appJS, "telSyncOptions")
	if chrome == "" {
		v = append(v, "app.js: no function renderTelemetryChrome")
	} else {
		v = needAll(v, "renderTelemetryChrome", chrome, "telOlderAf(")
		if !regexp.MustCompile(`\.disabled\s*=`).MatchString(chrome) {
			v = append(v, "renderTelemetryChrome must set .disabled on the new controls")
		}
		for _, id := range append(append([]string{}, telNewControlIDs...), "tel-range-24h", "tel-range-7d", "tel-range-30d", "tel-range-all", "tel-compat") {
			if !hasJSLit(chrome, id) {
				v = append(v, fmt.Sprintf("renderTelemetryChrome must name #%s — it turns the new controls on and off and shows the explanation", id))
			}
		}
		if !regexp.MustCompile(`\.hidden\s*=`).MatchString(chrome) {
			v = append(v, "renderTelemetryChrome must toggle #tel-compat's hidden")
		}
	}

	vm, ok := vmObjectBody(appJS, "TelemetryViewModel")
	if !ok {
		return append(v, "app.js: TelemetryViewModel is not declared")
	}
	vm = stripJSComments(vm)
	if !strings.Contains(vm, "freezeOptions: function") {
		v = append(v, "freezeOptions must stay as the older-af fallback (RL-118)")
	}
	p := reFiltersIn.FindStringIndex(vm)
	if p == nil {
		v = append(v, "TelemetryViewModel must test `'filters' in <payload>` — no filters key is what marks an older af (DD:395)")
	} else {
		iURL := strings.Index(vm, "'/api/telemetry/report'")
		iErr := -1
		if iURL >= 0 {
			if j := strings.Index(vm[iURL:], "'error'"); j >= 0 {
				iErr = iURL + j
			}
		}
		if iURL < 0 || iErr < 0 || iErr > p[0] {
			v = append(v, "the report handler must rule out state 'error' before its filters test — options and the older-af flag come only from a fresh non-error report (RL-117, K-j)")
		}
		if !regexp.MustCompile(`\.options\s*=\s*[\w$.]*\.filters\.options`).MatchString(vm[p[0]:]) {
			v = append(v, "options must come from filters.options when the payload carries them (RL-118)")
		}
		if !regexp.MustCompile(`olderAf\s*=\s*false`).MatchString(vm) {
			v = append(v, "a payload with filters must set olderAf = false")
		}
		calls := 0
		for i := 0; ; {
			j := strings.Index(vm[i:], "freezeOptions(")
			if j < 0 {
				break
			}
			at := i + j
			calls++
			if at < p[0] {
				v = append(v, "freezeOptions is called before the filters test — it would replace filters.options on every payload (RL-118)")
			} else {
				seg := vm[p[0]:at]
				if !regexp.MustCompile(`olderAf\s*=\s*true`).MatchString(seg) {
					v = append(v, "freezeOptions must be reached only on the no-filters branch, after olderAf = true")
				}
				for _, f := range []string{`\.model\s*=\s*''`, `\.step\s*=\s*''`, `\.since\s*=\s*''`, `\.until\s*=\s*''`, `\.preset\s*=\s*'all'`} {
					if !regexp.MustCompile(f).MatchString(seg) {
						v = append(v, fmt.Sprintf("the older-af branch must clear the new filters (missing %s) — an older af rejects the flags, so every refresh would fail and the branch would never be reached again (K-j)", f))
					}
				}
			}
			i = at + len("freezeOptions(")
		}
		if calls == 0 {
			v = append(v, "freezeOptions is never called — against an older af the agent and run selects would empty (RL-118)")
		}
	}

	for _, id := range append(append([]string{}, telNewControlIDs...), "tel-range-24h", "tel-range-7d", "tel-range-30d", "tel-range-all") {
		tag := tagWithID(indexHTML, id)
		if tag == "" {
			v = append(v, fmt.Sprintf("index.html: no #%s", id))
		} else if !tagHasAttr(tag, "disabled") {
			v = append(v, fmt.Sprintf("index.html: #%s must ship disabled — enabled only once a report carrying filters arrives, so no flag reaches an older af", id))
		}
	}
	if compat := tagWithID(indexHTML, "tel-compat"); compat == "" {
		v = append(v, "index.html: no #tel-compat — the older-af explanation has no host")
	} else if !tagHasAttr(compat, "hidden") {
		v = append(v, "index.html: #tel-compat must ship hidden")
	}
	if !strings.Contains(flattenStatements(stripJSComments(appJS)), copyOlderAf) && !strings.Contains(flattenStatements(indexHTML), copyOlderAf) {
		v = append(v, fmt.Sprintf("the older-af explanation must read %q", copyOlderAf))
	}
	for _, fn := range []string{fnSteps, "renderTelemetryBreakdowns", "renderTelemetryTokens", "renderTelemetryMetrics"} {
		body := stripped(appJS, fn)
		if !strings.Contains(body, copyOlderAfPane) {
			v = append(v, fmt.Sprintf("%s must say %q against an older af — never a blank cell and never a zero", fn, copyOlderAfPane))
		}
		if fn != fnSteps && !strings.Contains(body, "telOlderAf(") {
			v = append(v, fmt.Sprintf("%s must branch on telOlderAf(vm)", fn))
		}
	}
	return v
}

// checkStateLabels pins RL-122's one table of cost_reason labels and the state, part and run-line
// tables beside it, each an object literal whose members are exactly the contract's pairs.
func checkStateLabels(appJS string) []string {
	if appJS == "" {
		return []string{"app.js is empty — no label table can exist"}
	}
	var v []string
	src := stripJSComments(appJS)
	for _, tbl := range []struct {
		name  string
		pairs []telPair
	}{
		{"TEL_REASON_LABELS", telReasonLabels}, {"TEL_STATE_LABELS", telStateLabels},
		{"TEL_PART_WORDS", telPartWords}, {"TEL_RUNLINE_WORDS", telRunlineWords},
	} {
		body := jsObjectLiteral(src, tbl.name)
		if body == "" {
			v = append(v, fmt.Sprintf("app.js: no `var %s = {` table", tbl.name))
			continue
		}
		if n := len(reObjMember.FindAllString(body, -1)); n != len(tbl.pairs) {
			v = append(v, fmt.Sprintf("%s has %d members, want exactly %d", tbl.name, n, len(tbl.pairs)))
		}
		for _, p := range tbl.pairs {
			re := regexp.MustCompile(`(?:^|[{,\s])` + regexp.QuoteMeta(p.code) + `\s*:\s*(?:'` +
				regexp.QuoteMeta(strings.ReplaceAll(p.label, "'", `\'`)) + `'|"` + regexp.QuoteMeta(p.label) + `")`)
			if !re.MatchString(body) {
				v = append(v, fmt.Sprintf("%s must map %s to %q verbatim", tbl.name, p.code, p.label))
			}
		}
	}
	if fn := stripped(appJS, "telStateLabel"); fn == "" {
		v = append(v, "app.js: no function telStateLabel(cost)")
	} else {
		v = needAll(v, "telStateLabel", fn, "TEL_REASON_LABELS", "TEL_STATE_LABELS")
		if !hasJSLit(fn, " (reason ") {
			v = append(v, "telStateLabel must print an unknown code as `<state> (reason <code>)`, never drop it")
		}
	}
	for _, fn := range []string{fnSteps, "renderTelemetryTokens"} {
		if !strings.Contains(stripped(appJS, fn), "telStateLabel(") {
			v = append(v, fmt.Sprintf("%s must label each cost state through telStateLabel", fn))
		}
	}
	return v
}

// checkModelHeadings pins RL-126: "Model" heads reported ids only; the profile is "Configured
// profile". Reading `.model` off a row is allowed only as the older-af fallback for the profile
// column, behind an explicit `'profile' in` test (decisions.md D14).
func checkModelHeadings(appJS string) []string {
	if appJS == "" {
		return []string{"app.js is empty — no heading can exist"}
	}
	var v []string
	for _, fn := range []string{fnSteps, "renderTelemetryTokens"} {
		body := stripped(appJS, fn)
		if body == "" {
			v = append(v, fmt.Sprintf("app.js: no function %s", fn))
			continue
		}
		if !hasJSLit(body, copyConfiguredProfile) {
			v = append(v, fmt.Sprintf("%s must head the profile column %q (RL-126)", fn, copyConfiguredProfile))
		}
		if !regexp.MustCompile(`\.profile\b`).MatchString(body) {
			v = append(v, fmt.Sprintf("%s must read the row's profile", fn))
		}
		if !hasJSLit(body, copyModelHeading) {
			v = append(v, fmt.Sprintf("%s must keep a %q column for the reported ids", fn, copyModelHeading))
		}
		for _, m := range reModelRead.FindAllStringSubmatchIndex(body, -1) {
			owner := body[m[2]:m[3]]
			if owner == "vm" || owner == "this" || owner == "self" {
				continue
			}
			if !reProfileIn.MatchString(body[max(0, m[0]-160):m[0]]) {
				v = append(v, fmt.Sprintf("%s reads %s.model outside a `'profile' in` fallback — the profile shown under \"Model\" is what RL-126 removes", fn, owner))
			}
		}
	}
	for _, fn := range []string{fnSteps, "renderTelemetryBreakdowns", "renderTelemetryTokens", "renderTelemetryMetrics"} {
		body := stripped(appJS, fn)
		if body == "" {
			v = append(v, fmt.Sprintf("app.js: no function %s", fn))
			continue
		}
		if hasJSLit(body, copyModelHeading) && !strings.Contains(body, ".models") && !strings.Contains(body, "reported_model") {
			v = append(v, fmt.Sprintf("%s heads a column %q but reads neither models nor reported_model — \"Model\" heads reported ids only (DD:394)", fn, copyModelHeading))
		}
	}
	return v
}

// checkNoAtCloseFigure pins DD:392: no at-close figure is printed. The positive leg is what keeps
// it from passing vacuously on a pane that prints no figure at all.
func checkNoAtCloseFigure(appJS string) []string {
	if appJS == "" {
		return []string{"app.js is empty — no pane can exist"}
	}
	var v []string
	vm, _ := vmObjectBody(appJS, "TelemetryViewModel")
	scopes := map[string]string{"TelemetryViewModel": stripJSComments(vm)}
	for _, fn := range []string{fnBanner, fnSteps, "renderTelemetryBreakdowns", "renderTelemetryTokens", "renderTelemetryMetrics", "renderTelemetryChrome", "telUSD", "telStateLabel"} {
		scopes[fn] = stripped(appJS, fn)
	}
	for name, body := range scopes {
		for _, k := range telAtCloseOnlyKeys {
			if strings.Contains(body, k) {
				v = append(v, fmt.Sprintf("%s reads the at-close key %q — at-close figures are not shown (DD:392)", name, k))
			}
		}
	}
	steps := scopes[fnSteps]
	if steps == "" {
		return append(v, fmt.Sprintf("app.js: no function %s", fnSteps))
	}
	if loop := stepRowLoop(steps); loop == "" {
		v = append(v, "the step pane has no row loop building tr.tel-step-row")
	} else if m := regexp.MustCompile(`^\s*function\s*\(\s*([\w$]+)`).FindStringSubmatch(loop); m != nil {
		for _, k := range append([]string{"out_tokens"}, telAtCloseOnlyKeys...) {
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(m[1]) + `\.` + k + `\b`).MatchString(loop) {
				v = append(v, fmt.Sprintf("the step pane reads %s.%s off the report row — that is the at-close figure; tokens come from the row's cost (RL-122)", m[1], k))
			}
		}
	}
	if !regexp.MustCompile(`\.cost\b`).MatchString(steps) || !strings.Contains(steps, ".parts") {
		v = append(v, "the step pane must read each row's cost and its parts — the figures it shows are the settled cost, not the at-close counts")
	}
	tokens := scopes["renderTelemetryTokens"]
	if !strings.Contains(tokens, ".parts") || !(strings.Contains(tokens, ".total") || strings.Contains(tokens, "totals")) {
		v = append(v, "Token usage must read cost parts and totals from the report")
	}
	return v
}

// checkPanesFromReport pins D-3 (a) and RL-121: Token usage and Session metrics read the report;
// the usage payload is fetched for the banner only.
func checkPanesFromReport(appJS string) []string {
	if appJS == "" {
		return []string{"app.js is empty — no pane can exist"}
	}
	var v []string
	if vm, ok := vmObjectBody(appJS, "TelemetryViewModel"); !ok || !strings.Contains(vm, "'/api/telemetry/usage'") {
		v = append(v, "TelemetryViewModel must still fetch '/api/telemetry/usage' — the banner's backend lines read it (RL-121)")
	}
	if !strings.Contains(stripped(appJS, fnBanner), "vm.usage") {
		v = append(v, "the banner must still read vm.usage (RL-121) — otherwise its external-endpoint entry passes vacuously")
	}
	for _, fn := range []string{fnSteps, "renderTelemetryBreakdowns", "renderTelemetryTokens", "renderTelemetryMetrics", "renderTelemetryChrome"} {
		body := stripped(appJS, fn)
		for _, bad := range []string{"vm.usage", "usageFail", ".tokens.rows", ".metrics.rows"} {
			if strings.Contains(body, bad) {
				v = append(v, fmt.Sprintf("%s reads the usage payload (%q) — no pane reads it (RL-121)", fn, bad))
			}
		}
	}
	if strings.Contains(appJS, "telUsageStateText") {
		v = append(v, "telUsageStateText is retired with its three callers (RL-124)")
	}
	if tok := stripped(appJS, "renderTelemetryTokens"); tok == "" {
		v = append(v, "app.js: no function renderTelemetryTokens")
	} else {
		v = needAll(v, "renderTelemetryTokens", tok, "vm.report", "rows", "run_lines", "unattributed", "totals", ".parts",
			"tel-tok-row", "tel-total", "telUSD(", "telStateLabel(", "telCoverSince(", "byId('tel-window')", "telRangeText(", copyDollarCaptionHead)
		if !regexp.MustCompile(`kind\s*(?:===\s*['"]step['"]|!==\s*['"]run_line['"])`).MatchString(tok) {
			v = append(v, "Token usage must leave out the kind run_line row — its cost is the run_lines entry, and listing both counts it twice (K-k)")
		}
		if !hasJSLit(tok, copyDollarHeading) {
			v = append(v, fmt.Sprintf("Token usage must head its dollar column %q", copyDollarHeading))
		}
		if hits := reZeroFallback.FindAllString(tok, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("Token usage coerces an unknown to zero: %v", hits))
		}
	}
	if met := stripped(appJS, "renderTelemetryMetrics"); met == "" {
		v = append(v, "app.js: no function renderTelemetryMetrics")
	} else {
		v = needAll(v, "renderTelemetryMetrics", met, "breakdowns", "by_agent", "by_run", "pane_sessions", "nested_sessions",
			"grader_runs", "active_ms", ".models", "reported_model", "tel-met-row", "tel-model-row", "telUSD(", "telCoverSince(",
			copyActiveTimeCaption, copyDollarCaptionHead)
		if !regexp.MustCompile(`grader_runs\s*===\s*null`).MatchString(met) {
			v = append(v, "Session metrics must print a null grader_runs as unknown, never 0 (decisions.md D18)")
		}
		if !hasJSLit(met, copyDollarHeading) {
			v = append(v, fmt.Sprintf("Session metrics must head its dollar column %q", copyDollarHeading))
		}
		if hits := reZeroFallback.FindAllString(met, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("Session metrics coerces an unknown to zero: %v", hits))
		}
	}
	return v
}

// checkBreakdowns pins the new pane (DD:538, K13): four tables from report.breakdowns, the header
// from coverage and rates, every figure verbatim.
func checkBreakdowns(appJS, indexHTML, css string) []string {
	raw := funcBody(appJS, "renderTelemetryBreakdowns")
	if raw == "" {
		return []string{"app.js: no function renderTelemetryBreakdowns — the Breakdowns pane has no renderer"}
	}
	var v []string
	iSteps, iBd, iTok := strings.Index(appJS, "function "+fnSteps), strings.Index(appJS, "function renderTelemetryBreakdowns"), strings.Index(appJS, "function renderTelemetryTokens")
	if !(iSteps >= 0 && iSteps < iBd && iBd < iTok) {
		v = append(v, "renderTelemetryBreakdowns must be declared after renderTelemetrySteps and before renderTelemetryTokens (K-a: funcBody binds by prefix)")
	}
	entry := reRenderEntry.FindString(appJS)
	cSteps, cBd, cTok := strings.Index(entry, fnSteps+"("), strings.Index(entry, "renderTelemetryBreakdowns("), strings.Index(entry, "renderTelemetryTokens(")
	if !(cSteps >= 0 && cSteps < cBd && cBd < cTok) {
		v = append(v, "renderTelemetry() must call renderTelemetryBreakdowns between the step and token panes")
	}
	b := stripJSComments(raw)
	v = needAll(v, "renderTelemetryBreakdowns", b,
		"byId('tel-breakdowns')", "byId('tel-breakdowns-note')", "breakdowns", "by_agent", "by_model", "by_run", "by_step",
		".lines", ".grading", "duration_ms", "active_ms", "reported_model", "coverage", "before_upgrade_steps", "read_finished",
		"as_of", "telExactFrom(", "telCoverSince(", "telUSD(", "telOlderAf(", "TEL_RUNLINE_WORDS",
		"tel-bd-grid", "tel-bd-agent", "tel-bd-model", "tel-bd-run", "tel-bd-step", "tel-bd-row", "tel-bd-line", "tel-bd-grading",
		copyBeforeUpgradeLeftOut, copyUnfinishedRead, copyDollarCaptionHead, copyDollarCaptionTail, copyActiveTimeCaption, copyAsOfUnknown)
	if n := len(regexp.MustCompile(`el\(\s*['"]table['"]`).FindAllString(b, -1)); n < 4 {
		v = append(v, fmt.Sprintf("renderTelemetryBreakdowns builds %d tables, want the four of by_agent, by_model, by_run and by_step", n))
	}
	for _, s := range []string{copyDollarHeading, copyModelHeading} {
		if !hasJSLit(b, s) {
			v = append(v, fmt.Sprintf("renderTelemetryBreakdowns must head a column %q", s))
		}
	}
	if hits := reBrowserMath.FindAllString(b, -1); len(hits) != 0 {
		v = append(v, fmt.Sprintf("renderTelemetryBreakdowns does arithmetic on payload figures %v — the browser only renders (RL-96, DD:392)", hits))
	}
	if hits := reZeroFallback.FindAllString(b, -1); len(hits) != 0 {
		v = append(v, fmt.Sprintf("renderTelemetryBreakdowns coerces an unknown to zero: %v", hits))
	}

	if usd := stripped(appJS, "telUSD"); usd == "" {
		v = append(v, "app.js: no function telUSD(fig, names) — the one dollar-cell writer")
	} else {
		v = needAll(v, "telUSD", usd, "usd !== null", "via_gateway", copyNoSum, copyNoRateFor, copyPartHasNoRate, copyViaGatewayTail)
		for _, s := range []string{"$", copyNoRate, copyNoRateGateway, "partial"} {
			if !hasJSLit(usd, s) {
				v = append(v, fmt.Sprintf("telUSD must emit or test %q (decisions.md D20)", s))
			}
		}
		if !regexp.MustCompile(`rate_state\s*===\s*['"]no_rate['"]`).MatchString(usd) {
			v = append(v, "telUSD must branch on rate_state === 'no_rate'")
		}
		if hits := reBrowserMath.FindAllString(usd, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("telUSD does arithmetic on the dollar string %v — it is printed verbatim", hits))
		}
		if hits := reZeroFallback.FindAllString(usd, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("telUSD coerces an unknown to zero: %v", hits))
		}
	}
	if ex := stripped(appJS, "telExactFrom"); ex == "" {
		v = append(v, "app.js: no function telExactFrom(cov) — the one place the escalated D29 date is chosen")
	} else {
		v = needAll(v, "telExactFrom", ex, "retention", "oldest_retained_ts")
		for _, s := range []string{"; ", copyExactNone} {
			if !hasJSLit(ex, s) {
				v = append(v, fmt.Sprintf("telExactFrom must emit %q", s))
			}
		}
	}
	if cs := stripped(appJS, "telCoverSince"); cs == "" {
		v = append(v, "app.js: no function telCoverSince(cov)")
	} else {
		v = needAll(v, "telCoverSince", cs, copyCoverSince, copyCoverNone, "oldest_retained_ts")
	}

	if !regexp.MustCompile(`<section[^>]*aria-label="Breakdowns"[^>]*>\s*<h2>Breakdowns</h2>`).MatchString(indexHTML) {
		v = append(v, `index.html: a <section aria-label="Breakdowns"> headed <h2>Breakdowns</h2> is required`)
	}
	for _, id := range []string{"tel-breakdowns", "tel-breakdowns-note"} {
		if c := strings.Count(indexHTML, `id="`+id+`"`); c != 1 {
			v = append(v, fmt.Sprintf(`index.html: exactly one id=%q expected, got %d`, id, c))
		}
	}
	hSteps, hBd, hTok := strings.Index(indexHTML, `aria-label="Step timings"`), strings.Index(indexHTML, `aria-label="Breakdowns"`), strings.Index(indexHTML, `aria-label="Token usage"`)
	hHost := strings.Index(indexHTML, `id="tel-breakdowns"`)
	if !(hSteps >= 0 && hSteps < hBd && hBd < hHost && hHost < hTok) {
		v = append(v, "index.html: the Breakdowns section, holding #tel-breakdowns, must sit between Step timings and Token usage")
	}
	rule := regexp.MustCompile(`\.tel-bd-grid\s*\{[^}]*\}`).FindString(css)
	if rule == "" || !regexp.MustCompile(`flex-wrap:\s*wrap|auto-fit|auto-fill`).MatchString(rule) {
		v = append(v, "main.css: .tel-bd-grid must lay the four tables side by side and wrap (flex-wrap: wrap, or an auto-fit/auto-fill grid)")
	}
	return v
}

// checkStatementInventory is TestTelemetryStatementInventory's checker (RL-125, KR-12).
func checkStatementInventory(appJS, indexHTML string) []string {
	if appJS == "" || indexHTML == "" {
		return []string{"app.js or index.html is empty — no statement can be present"}
	}
	var v []string
	flatJS, flatHTML := flattenStatements(appJS), flattenStatements(indexHTML)
	for _, s := range telRemovedStatements {
		if strings.Contains(flatJS, s) {
			v = append(v, fmt.Sprintf("app.js still says %q (comments and line wraps included) — the statement is removed (RL-125)", s))
		}
		if strings.Contains(flatHTML, s) {
			v = append(v, fmt.Sprintf("index.html still says %q — the statement is removed (RL-125)", s))
		}
	}
	code := flattenStatements(stripJSComments(appJS))
	for _, s := range []string{
		copyExternalNext, copyDollarHeading, copyDollarCaptionHead, copyDollarCaptionTail, copyActiveTimeCaption,
		copyCoverSince, copyNoRateGateway, copyConfiguredProfile, copyUnfinishedRead, copyOlderAfPane,
		copyMetricsNoneClosed, copyMetricsAllBeforeUpgrade, copyBeforeUpgradeLeftOut, copyStepsFilteredHead,
	} {
		if !strings.Contains(code, s) {
			v = append(v, fmt.Sprintf("app.js (code, not comments) must say %q", s))
		}
	}
	if !hasJSLit(code, copyNoRate) {
		v = append(v, fmt.Sprintf("app.js must emit %q as its own literal", copyNoRate))
	}
	for _, s := range []string{copyRangeLine, copyModelNote, copyOlderAf} {
		if !strings.Contains(code, s) && !strings.Contains(flatHTML, s) {
			v = append(v, fmt.Sprintf("the console must say %q", s))
		}
	}
	for _, s := range []string{copySubtitle, copyWindowLine} {
		if !strings.Contains(flatHTML, s) {
			v = append(v, fmt.Sprintf("index.html must say %q", s))
		}
	}
	return v
}

// checkEmptyStates pins RL-119: both empty states account for all five filters. The banner's
// predicate stays inline and reads plain fields by truthiness, because the banner harness compiles
// renderTelemetryBanner alone over view models that lack the new fields (K-b).
func checkEmptyStates(appJS string) []string {
	if appJS == "" {
		return []string{"app.js is empty — no empty state can exist"}
	}
	var v []string
	fields := []string{"vm.agent", "vm.instance", "vm.model", "vm.step", "vm.since", "vm.until"}
	if banner := stripped(appJS, fnBanner); banner == "" {
		v = append(v, fmt.Sprintf("app.js: no function %s", fnBanner))
	} else if loc := regexp.MustCompile(`var filtered\s*=`).FindStringIndex(banner); loc == nil {
		v = append(v, "the banner must keep its `var filtered = …` predicate")
	} else {
		stmt := banner[loc[0]:]
		if end := strings.IndexByte(stmt, ';'); end >= 0 {
			stmt = stmt[:end]
		}
		v = needAll(v, "the banner's filtered predicate", stmt, fields...)
		if regexp.MustCompile(`[!=]==?\s*''`).MatchString(stmt) {
			v = append(v, "the banner's filtered predicate compares against '' — a view model without the new fields reads undefined !== '' as filtered; test by truthiness")
		}
		if regexp.MustCompile(`\bvm\.[\w$]+\.`).MatchString(stmt) {
			v = append(v, "the banner's filtered predicate dereferences a nested field — it throws on a view model without it")
		}
		if regexp.MustCompile(`[A-Za-z_$][\w$]*\s*\(`).MatchString(strings.TrimPrefix(stmt, "var filtered")) {
			v = append(v, "the banner's filtered predicate calls a function — the banner harness supplies only telLine, byId and el")
		}
	}
	steps := stripped(appJS, fnSteps)
	if steps == "" {
		return append(v, fmt.Sprintf("app.js: no function %s", fnSteps))
	}
	var call string
	for _, a := range callArgs(steps, "el") {
		if strings.Contains(a, copyStepsFilteredHead) {
			call = a
		}
	}
	if call == "" {
		return append(v, fmt.Sprintf("the step pane must emit %q… when filters match nothing", copyStepsFilteredHead))
	}
	v = needAll(v, "the step pane's filtered empty text", call,
		`", model "`, `", run "`, `", step "`, `", range `, "vm.agent", "vm.model", "vm.instance", "vm.step", "telRangeText(")
	head := strings.Index(steps, copyStepsFilteredHead)
	ifAt := strings.LastIndex(steps[:head], "if (")
	if ifAt < 0 {
		return append(v, "the step pane's filtered empty text is not under a condition")
	}
	cond := callArgAt(steps, ifAt)
	if m := regexp.MustCompile(`^\s*!*\s*([A-Za-z_$][\w$]*)\s*$`).FindStringSubmatch(cond); m != nil {
		if d := regexp.MustCompile(`var ` + regexp.QuoteMeta(m[1]) + `\s*=([^;]*);`).FindStringSubmatch(steps); d != nil {
			cond = d[1]
		}
	}
	v = needAll(v, "the step pane's filtered-empty condition", cond, fields...)
	return v
}

// checkStepPaneKind replaces the joinless checker (RL-120, RL-124): the step list shows rows of
// kind step, and a row with no kind (an older af) is a step.
func checkStepPaneKind(body string) []string {
	if body == "" {
		return []string{fmt.Sprintf("app.js: no function %s — nothing renders the step list", fnSteps)}
	}
	var v []string
	b := stripJSComments(body)
	filtered, missing := false, false
	for _, a := range callArgs(b, ".filter") {
		if reKindStep.MatchString(a) {
			filtered = true
			if reKindMissing.MatchString(a) {
				missing = true
			}
		}
	}
	switch {
	case !filtered:
		v = append(v, "the step pane must filter its rows with `kind === 'step'` inside a .filter( callback (RL-120) — today the run_line row renders as a step")
	case !missing:
		v = append(v, "the kind filter must keep a row with no kind — an older af's rows carry none, and they would vanish from the list (RL-120)")
	}
	if reKindNotRunLine.MatchString(b) {
		v = append(v, "the step pane excludes `kind !== 'run_line'` — RL-120 shows kind step, so a future kind must not leak in as a step")
	}
	for _, bad := range []string{"vm.usage", "telUsageStateText"} {
		if strings.Contains(b, bad) {
			v = append(v, fmt.Sprintf("the step pane reads %s — its figures come from the row's cost (D-3 (a))", bad))
		}
	}
	return v
}

// checkStepPaneCostState replaces the dark-state rowSpan checker (RL-124): every row states its own
// cost state, with its parts behind a details element, inside the row loop.
func checkStepPaneCostState(body string) []string {
	if body == "" {
		return []string{fmt.Sprintf("app.js: no function %s — nothing renders a cost state", fnSteps)}
	}
	var v []string
	b := stripJSComments(body)
	if loop := stepRowLoop(b); loop == "" {
		v = append(v, "the step pane has no row loop building tr.tel-step-row, so no per-row cost state can be bound")
	} else {
		v = needAll(v, "the step row loop", loop, ".cost", "telStateLabel(", "tel-state", "tel-part", "telUSD(", "tel-usd", "TEL_PART_WORDS")
		for _, tag := range []string{"details", "summary"} {
			if !regexp.MustCompile(`el\(\s*['"]` + tag + `['"]`).MatchString(loop) {
				v = append(v, fmt.Sprintf("the step row loop must build el('%s', …) — a row's parts sit behind its state label", tag))
			}
		}
	}
	if strings.Contains(b, "rowSpan") {
		v = append(v, "the step pane spans one stamp over every row (rowSpan) — each row has its own cost state")
	}
	if reInnerHTMLFilled.MatchString(b) {
		v = append(v, "the step pane assigns innerHTML a markup string — nodes are built through el() only (RL-129)")
	}
	if hits := reZeroFallback.FindAllString(b, -1); len(hits) != 0 {
		v = append(v, fmt.Sprintf("the step pane coerces an unknown to zero: %v", hits))
	}
	if !hasJSLit(b, copyDollarHeading) {
		v = append(v, fmt.Sprintf("the step pane must head its dollar column %q", copyDollarHeading))
	}
	if !strings.Contains(b, copyDollarCaptionHead) {
		v = append(v, "the step pane shows dollars, so it carries the dollar caption once (decisions.md D24)")
	}
	return v
}

// checkMetricsEmpty is the re-pinned MetricsEmptyIsNotRenderedAsIdle checker (RL-124).
func checkMetricsEmpty(body string) []string {
	if body == "" {
		return []string{"app.js: no function renderTelemetryMetrics — nothing renders the session metrics"}
	}
	var v []string
	b := stripJSComments(body)
	at := strings.Index(b, "by_agent.length === 0")
	if at < 0 {
		return append(v, "renderTelemetryMetrics must branch on `breakdowns.by_agent.length === 0` — the pane reads the report's breakdowns, and the assertions below bind to that branch")
	}
	tail := b[at:]
	if !strings.Contains(b, "coverage") || !strings.Contains(tail, "scopes_by_state") {
		v = append(v, "the empty branch must read coverage.scopes_by_state — it is what tells 'nothing closed' from 'every step predates the upgrade'")
	}
	v = needAll(v, "the empty branch", tail, copyMetricsNoneClosed, copyMetricsAllBeforeUpgrade, "telExactFrom(")
	if strings.Contains(b, copyMetricsIdle) {
		v = append(v, fmt.Sprintf("renderTelemetryMetrics still says %q — that reports an idle factory for a range whose steps all predate the upgrade", copyMetricsIdle))
	}
	if regexp.MustCompile(`\|\|\s*['"]No session metrics`).MatchString(b) {
		v = append(v, "a `|| 'No session metrics…'` fallback reinstates the idle sentence under version skew")
	}
	return v
}

func telAssets(t *testing.T) (appJS, indexHTML string) {
	t.Helper()
	return readAsset(t, filepath.Join(staticDir, "app.js")), readAsset(t, filepath.Join(staticDir, "index.html"))
}

func reportViolations(t *testing.T, v []string) {
	t.Helper()
	for _, s := range v {
		t.Error(s)
	}
}

func TestTelemetryPanel_FiveFilters(t *testing.T) {
	appJS, indexHTML := telAssets(t)
	reportViolations(t, checkFiveFilters(appJS, indexHTML))
}

func TestTelemetryPanel_Breakdowns(t *testing.T) {
	appJS, indexHTML := telAssets(t)
	css := readAsset(t, filepath.Join(staticDir, "styles", "main.css"))
	reportViolations(t, checkBreakdowns(appJS, indexHTML, css))
}

func TestTelemetryPanel_TokenAndMetricsFromReport(t *testing.T) {
	appJS, _ := telAssets(t)
	reportViolations(t, checkPanesFromReport(appJS))
}

func TestTelemetryPanel_NoAtCloseFigureRendered(t *testing.T) {
	appJS, _ := telAssets(t)
	reportViolations(t, checkNoAtCloseFigure(appJS))
}

func TestTelemetryPanel_StateLabels(t *testing.T) {
	// Containment, not inequality: if one label is a substring of another, one render satisfies
	// both presence checks. "open" is exempt by construction — it is a word of the no_opening label.
	for _, a := range telReasonLabels {
		for _, b := range telReasonLabels {
			if a.code != b.code && strings.Contains(a.label, b.label) {
				t.Errorf("reason label %s contains reason label %s — the two cannot be told apart on screen", a.code, b.code)
			}
		}
	}
	appJS, _ := telAssets(t)
	reportViolations(t, checkStateLabels(appJS))
}

func TestTelemetryPanel_ModelColumnHeadings(t *testing.T) {
	appJS, _ := telAssets(t)
	reportViolations(t, checkModelHeadings(appJS))
	// The settings page's model-profile select is out of scope and must not be swept up.
	if n := strings.Count(appJS, "Model profile"); n != 1 {
		t.Errorf("app.js: \"Model profile\" (the settings select's label) count must stay 1, got %d", n)
	}
}

func TestTelemetryPanel_OlderAfDisablesNewControls(t *testing.T) {
	appJS, indexHTML := telAssets(t)
	reportViolations(t, checkOlderAf(appJS, indexHTML))
}

func TestTelemetryStatementInventory(t *testing.T) {
	appJS, indexHTML := telAssets(t)
	reportViolations(t, checkStatementInventory(appJS, indexHTML))
}

func TestTelemetryPanel_EmptyStatesNameFiveFilters(t *testing.T) {
	appJS, _ := telAssets(t)
	reportViolations(t, checkEmptyStates(appJS))
}

func TestTelemetryPanel_PresetsComputeInstantsOnce(t *testing.T) {
	appJS, indexHTML := telAssets(t)
	reportViolations(t, checkPresets(appJS, indexHTML))
}

func TestTelemetryPanel_StepPaneListsKindStep(t *testing.T) {
	appJS, _ := telAssets(t)
	reportViolations(t, checkStepPaneKind(funcBody(appJS, fnSteps)))
}

func TestTelemetryPanel_StepPaneCostStatePerRow(t *testing.T) {
	appJS, _ := telAssets(t)
	reportViolations(t, checkStepPaneCostState(funcBody(appJS, fnSteps)))
}

// ---------------------------------------------------------------------------
// Phase 4 self-negatives. Each checker must reject the shape app.js had before this phase, accept
// the shape js_contract.md describes, and reject an empty source — otherwise a green run proves
// nothing. The correct shape is one fixture shared by every checker, so the checkers are also
// proven mutually satisfiable.
// ---------------------------------------------------------------------------

func assertCheckerShape(t *testing.T, name string, old, good, empty []string) {
	t.Helper()
	if len(old) == 0 {
		t.Errorf("%s accepted the pre-Phase-4 shape — the checker is vacuous", name)
	}
	if len(good) != 0 {
		t.Errorf("%s rejected the contract shape:\n  %s", name, strings.Join(good, "\n  "))
	}
	if len(empty) == 0 {
		t.Errorf("%s passed an empty source", name)
	}
}

func mutate(t *testing.T, src, from, to string) string {
	t.Helper()
	if !strings.Contains(src, from) {
		t.Fatalf("fixture mutation anchor %q not found — the mutation would prove nothing", from)
	}
	return strings.Replace(src, from, to, 1)
}

func wantViolation(t *testing.T, name string, v []string, contains, what string) {
	t.Helper()
	for _, s := range v {
		if strings.Contains(s, contains) {
			return
		}
	}
	t.Errorf("%s accepted %s (want a violation containing %q); got %v", name, what, contains, v)
}

func TestTelemetryPanelSelfNegative_FiveFilters(t *testing.T) {
	assertCheckerShape(t, "checkFiveFilters",
		checkFiveFilters(telFixtureOldJS, telFixtureOldHTML), checkFiveFilters(telFixtureGoodJS, telFixtureGoodHTML), checkFiveFilters("", ""))
	usageSix := mutate(t, telFixtureGoodJS, "telQuery([['agent', this.agent], ['instance', this.instance]])",
		"telQuery([['agent', this.agent], ['instance', this.instance], ['model', this.model]])")
	wantViolation(t, "checkFiveFilters", checkFiveFilters(usageSix, telFixtureGoodHTML), "usage keeps two filters", "a usage query carrying model")
}

func TestTelemetryPanelSelfNegative_Breakdowns(t *testing.T) {
	assertCheckerShape(t, "checkBreakdowns",
		checkBreakdowns(telFixtureOldJS, telFixtureOldHTML, telFixtureOldCSS), checkBreakdowns(telFixtureGoodJS, telFixtureGoodHTML, telFixtureGoodCSS), checkBreakdowns("", "", ""))
	rounded := mutate(t, telFixtureGoodJS, "return '$' + fig.usd;", "return '$' + Number(fig.usd).toFixed(2);")
	wantViolation(t, "checkBreakdowns", checkBreakdowns(rounded, telFixtureGoodHTML, telFixtureGoodCSS), "printed verbatim", "a dollar cell that rounds the payload's string")
	wantViolation(t, "checkBreakdowns", checkBreakdowns(telFixtureGoodJS, telFixtureGoodHTML, ".tel-bd-grid { display: flex; }"), "side by side", "a grid that never wraps")
}

func TestTelemetryPanelSelfNegative_PanesFromReport(t *testing.T) {
	assertCheckerShape(t, "checkPanesFromReport",
		checkPanesFromReport(telFixtureOldJS), checkPanesFromReport(telFixtureGoodJS), checkPanesFromReport(""))
	usageRead := mutate(t, telFixtureGoodJS, "var rep = vm.report;\n    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Token usage still loading…')); return; }",
		"var rep = vm.report; var u = vm.usage;\n    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Token usage still loading…')); return; }")
	wantViolation(t, "checkPanesFromReport", checkPanesFromReport(usageRead), "reads the usage payload", "a Token usage pane reading vm.usage")
}

func TestTelemetryPanelSelfNegative_NoAtCloseFigure(t *testing.T) {
	assertCheckerShape(t, "checkNoAtCloseFigure",
		checkNoAtCloseFigure(telFixtureOldJS), checkNoAtCloseFigure(telFixtureGoodJS), checkNoAtCloseFigure(""))
	flat := mutate(t, telFixtureGoodJS, "String(t.out_tokens)", "String(r.out_tokens)")
	wantViolation(t, "checkNoAtCloseFigure", checkNoAtCloseFigure(flat), "r.out_tokens", "a step row printing the flat at-close out_tokens")
	think := mutate(t, telFixtureGoodJS, "tr.appendChild(el('td', '', r.agent));", "tr.appendChild(el('td', '', r.agent + String(r.think_tokens_est)));")
	wantViolation(t, "checkNoAtCloseFigure", checkNoAtCloseFigure(think), "think_tokens_est", "a step row printing think_tokens_est")
}

func TestTelemetryPanelSelfNegative_StateLabels(t *testing.T) {
	assertCheckerShape(t, "checkStateLabels",
		checkStateLabels(telFixtureOldJS), checkStateLabels(telFixtureGoodJS), checkStateLabels(""))
	reworded := mutate(t, telFixtureGoodJS, "'not measurable: its opening was never recorded'", "'not measurable: opening missing'")
	wantViolation(t, "checkStateLabels", checkStateLabels(reworded), "no_opening", "a reworded reason label")
	extra := mutate(t, telFixtureGoodJS, "    history_expired:", "    made_up: 'invented',\n    history_expired:")
	wantViolation(t, "checkStateLabels", checkStateLabels(extra), "want exactly 7", "an eighth reason code")
}

func TestTelemetryPanelSelfNegative_ModelHeadings(t *testing.T) {
	assertCheckerShape(t, "checkModelHeadings",
		checkModelHeadings(telFixtureOldJS), checkModelHeadings(telFixtureGoodJS), checkModelHeadings(""))
	profileAsModel := mutate(t, telFixtureGoodJS, "tr.appendChild(el('td', '', p.reported_model));", "tr.appendChild(el('td', '', r.model));")
	wantViolation(t, "checkModelHeadings", checkModelHeadings(profileAsModel), "r.model outside", "the profile printed under Model")
}

func TestTelemetryPanelSelfNegative_OlderAf(t *testing.T) {
	assertCheckerShape(t, "checkOlderAf",
		checkOlderAf(telFixtureOldJS, telFixtureOldHTML), checkOlderAf(telFixtureGoodJS, telFixtureGoodHTML), checkOlderAf("", ""))
	misordered := mutate(t, telFixtureGoodJS,
		"return vm.reportFail === '' && !!vm.report && vm.report.state !== 'error' && vm.olderAf === true;",
		"return vm.olderAf === true && vm.reportFail === '' && !!vm.report && vm.report.state !== 'error';")
	wantViolation(t, "checkOlderAf", checkOlderAf(misordered, telFixtureGoodHTML), "in that order", "an olderAf test placed before the error checks")
	eager := mutate(t, telFixtureGoodJS, "          self.report = d;\n", "          self.report = d;\n          self.freezeOptions(d);\n")
	wantViolation(t, "checkOlderAf", checkOlderAf(eager, telFixtureGoodHTML), "before the filters test", "freezeOptions run on every payload")
	enabled := mutate(t, telFixtureGoodHTML, `id="tel-range-7d" disabled>`, `id="tel-range-7d">`)
	wantViolation(t, "checkOlderAf", checkOlderAf(telFixtureGoodJS, enabled), "ship disabled", "a preset that ships enabled")
}

func TestTelemetryPanelSelfNegative_StatementInventory(t *testing.T) {
	assertCheckerShape(t, "checkStatementInventory",
		checkStatementInventory(telFixtureOldJS, telFixtureOldHTML), checkStatementInventory(telFixtureGoodJS, telFixtureGoodHTML), checkStatementInventory("", ""))
	// The app.js:2265-2266 shape: a removed phrase kept in a comment, wrapped across two lines.
	wrapped := telFixtureGoodJS + "\n  // the old note said no token data arrived\n  // for this step\n"
	wantViolation(t, "checkStatementInventory", checkStatementInventory(wrapped, telFixtureGoodHTML), "no token data arrived for this step", "a removed phrase wrapped across two comment lines")
	commentOnly := mutate(t, telFixtureGoodJS, `"Next: Token usage and session metrics are read from local records; use that backend's own UI for its dashboards."`, "'' /* Next: Token usage and session metrics are read from local records; use that backend's own UI for its dashboards. */")
	wantViolation(t, "checkStatementInventory", checkStatementInventory(commentOnly, telFixtureGoodHTML), "Next: Token usage", "a new statement present only in a comment")
}

func TestTelemetryPanelSelfNegative_EmptyStates(t *testing.T) {
	assertCheckerShape(t, "checkEmptyStates",
		checkEmptyStates(telFixtureOldJS), checkEmptyStates(telFixtureGoodJS), checkEmptyStates(""))
	strict := mutate(t, telFixtureGoodJS, "var filtered = !!(vm.agent || vm.instance || vm.model || vm.step || vm.since || vm.until);\n    if (rep",
		"var filtered = vm.agent !== '' || vm.instance !== '' || vm.model !== '' || vm.step !== '' || vm.since !== '' || vm.until !== '';\n    if (rep")
	wantViolation(t, "checkEmptyStates", checkEmptyStates(strict), "by truthiness", "a banner predicate comparing against ''")
	nested := mutate(t, telFixtureGoodJS, "|| vm.since || vm.until);\n    if (rep", "|| vm.range.since || vm.until);\n    if (rep")
	wantViolation(t, "checkEmptyStates", checkEmptyStates(nested), "nested field", "a banner predicate dereferencing vm.range.since")
	twoNamed := mutate(t, telFixtureGoodJS, `", step "' + (vm.step || 'any') + '`, "")
	wantViolation(t, "checkEmptyStates", checkEmptyStates(twoNamed), "vm.step", "a filtered empty text that does not name the step filter")
}

func TestTelemetryPanelSelfNegative_Presets(t *testing.T) {
	assertCheckerShape(t, "checkPresets",
		checkPresets(telFixtureOldJS, telFixtureOldHTML), checkPresets(telFixtureGoodJS, telFixtureGoodHTML), checkPresets("", ""))
	reanchor := mutate(t, telFixtureGoodJS, "      var self = this;\n      this.seq += 1;",
		"      var self = this;\n      var range = telPresetRange(this.preset, Date.now()); this.since = range.since; this.until = range.until;\n      this.seq += 1;")
	wantViolation(t, "checkPresets", checkPresets(reanchor, telFixtureGoodHTML), "never re-anchors", "a refresh that re-anchors the preset")
	seg := mutate(t, telFixtureGoodHTML, `class="ghost inline tel-preset" type="button" id="tel-range-30d"`, `class="ghost inline tel-preset seg" type="button" id="tel-range-30d"`)
	wantViolation(t, "checkPresets", checkPresets(telFixtureGoodJS, seg), "class seg", "a preset carrying the Floor's seg class")
}

func TestTelemetryPanelSelfNegative_StepPaneKind(t *testing.T) {
	good := funcBody(telFixtureGoodJS, fnSteps)
	assertCheckerShape(t, "checkStepPaneKind", checkStepPaneKind(funcBody(telFixtureOldJS, fnSteps)), checkStepPaneKind(good), checkStepPaneKind(""))
	noMissing := mutate(t, good, "!('kind' in r) || r.kind === 'step'", "r.kind === 'step'")
	wantViolation(t, "checkStepPaneKind", checkStepPaneKind(noMissing), "older af", "a kind filter that drops rows with no kind")
	notRunLine := mutate(t, good, "!('kind' in r) || r.kind === 'step'", "r.kind !== 'run_line'")
	wantViolation(t, "checkStepPaneKind", checkStepPaneKind(notRunLine), "future kind", "a filter excluding run_line instead of selecting step")
	commented := mutate(t, good, "!('kind' in r) || r.kind === 'step'", "true /* !('kind' in r) || r.kind === 'step' */")
	wantViolation(t, "checkStepPaneKind", checkStepPaneKind(commented), "kind === 'step'", "a kind filter present only in a comment")
}

func TestTelemetryPanelSelfNegative_StepPaneCostState(t *testing.T) {
	good := funcBody(telFixtureGoodJS, fnSteps)
	assertCheckerShape(t, "checkStepPaneCostState", checkStepPaneCostState(funcBody(telFixtureOldJS, fnSteps)), checkStepPaneCostState(good), checkStepPaneCostState(""))
	spanned := mutate(t, good, "var cell = el('td', 'tel-state');", "var cell = el('td', 'tel-state'); cell.rowSpan = rows.length;")
	wantViolation(t, "checkStepPaneCostState", checkStepPaneCostState(spanned), "rowSpan", "one stamp spanned over every row")
	commentedState := strings.ReplaceAll(good, "telStateLabel(r.cost)", "'' /* telStateLabel(r.cost) */")
	wantViolation(t, "checkStepPaneCostState", checkStepPaneCostState(commentedState), "telStateLabel(", "a cost state read only in a comment")
	markup := mutate(t, good, "det.appendChild(el('div', 'tel-part', TEL_PART_WORDS[p.part] + ' ' + p.reported_model + ' ' + String(p.out_tokens) + ' ' + telUSD(p, [])));",
		"det.innerHTML = '<div class=\"tel-part\">' + TEL_PART_WORDS[p.part] + telUSD(p, []) + '</div>';")
	wantViolation(t, "checkStepPaneCostState", checkStepPaneCostState(markup), "innerHTML", "parts built from a markup string")
}

func TestTelemetryPanelSelfNegative_MetricsEmpty(t *testing.T) {
	good := funcBody(telFixtureGoodJS, "renderTelemetryMetrics")
	assertCheckerShape(t, "checkMetricsEmpty", checkMetricsEmpty(funcBody(telFixtureOldJS, "renderTelemetryMetrics")), checkMetricsEmpty(good), checkMetricsEmpty(""))
	idle := mutate(t, good, "'No step closed in the selected range'", "'No session metrics in this window.'")
	wantViolation(t, "checkMetricsEmpty", checkMetricsEmpty(idle), "idle factory", "the idle sentence in the empty branch")
	commentCoverage := strings.ReplaceAll(good, "cov.scopes_by_state", "{} /* cov.scopes_by_state */")
	wantViolation(t, "checkMetricsEmpty", checkMetricsEmpty(commentCoverage), "scopes_by_state", "a coverage read present only in a comment")
}

func TestTelemetryPanelSelfNegative_ZeroFallback(t *testing.T) {
	for _, bad := range []string{"t.in_tokens || 0", "fig.usd || '0.00'", "(e.requests || 0)", "x.active_ms||0", `p.grader_runs || "0"`, "r.duration_ms || 0"} {
		if !reZeroFallback.MatchString(bad) {
			t.Errorf("reZeroFallback missed the zero fallback %q", bad)
		}
	}
	for _, ok := range []string{"x.in_tokens === 0", "(a || b)", "fig.usd || 'no rate'", "subrequests || 0", "(rep.rows || [])"} {
		if reZeroFallback.MatchString(ok) {
			t.Errorf("reZeroFallback false-positive on %q", ok)
		}
	}
}

// telFixtureOldJS is the pre-Phase-4 shape of the telemetry section, reduced to what the checkers
// read: two filters, panes joined to the usage payload, the rowSpan stamp, the retired copy.
const telFixtureOldJS = `
  var TelemetryViewModel = {
    seq: 0,
    report: null,
    usage: null,
    reportFail: '',
    usageFail: '',
    receivedAt: 0,
    agent: '',
    instance: '',
    options: null,

    activate: function () {
      showTelemetry();
      renderTelemetry();
      return this.refresh();
    },

    refresh: function () {
      var self = this;
      var q = '';
      if (this.agent) { q += (q ? '&' : '?') + 'agent=' + encodeURIComponent(this.agent); }
      if (this.instance) { q += (q ? '&' : '?') + 'instance=' + encodeURIComponent(this.instance); }
      var r = API.get('/api/telemetry/report' + q).then(function (env) {
        var d = env.data; if (d) { self.report = d; self.freezeOptions(d); }
        renderTelemetry();
      });
      var u = API.get('/api/telemetry/usage' + q).then(function (env) {
        self.usage = env.data;
        renderTelemetry();
      });
      return Promise.all([r, u]);
    },

    freezeOptions: function (rep) {
      if (this.agent || this.instance) { return; }
      this.options = { agents: [], runs: [] };
    },

    setFilter: function (agent, instance) {
      this.agent = agent;
      this.instance = instance;
      return this.refresh();
    }
  };

  function renderTelemetryBanner(vm) {
    var host = byId('tel-banner'); if (!host) return;
    var usage = vm.usage;
    if (usage && usage.state !== 'ok') {
      telLine(host, "your endpoint is external, which may be why this query failed.",
        "Next: use that backend's own UI for token usage and session metrics.", 'unknown');
    }
    var filtered = vm.agent !== '' || vm.instance !== '';
  }

  function renderTelemetrySteps(vm) {
    var host = byId('tel-steps'); if (!host) return;
    var rep = vm.report;
    var rows = rep.rows || [];
    if (rows.length === 0) {
      if (vm.agent || vm.instance) {
        host.appendChild(el('p', 'tel-empty', 'No step records match the filter you applied (agent "' + (vm.agent || 'any') + '", run "' + (vm.instance || 'any') + '").'));
      }
      return;
    }
    var tok = vm.usage.tokens;
    var table = el('table', 'tel-table');
    ['Agent', 'Step', 'Status', 'Duration', 'Model', 'Token data'].forEach(function (h) { table.appendChild(el('th', '', h)); });
    var stepsDarkText = telUsageStateText(tok.state, vm.usage.cause || tok.detail);
    rows.forEach(function (r) {
      var tr = el('tr');
      tr.appendChild(el('td', '', r.model === '' ? '—' : r.model));
      var dark = el('td', 'tel-unknown', stepsDarkText);
      dark.rowSpan = rows.length;
      tr.appendChild(dark);
      tr.appendChild(el('td', 'tel-unknown', 'no token data arrived for this step'));
      table.appendChild(tr);
    });
    host.appendChild(table);
    byId('tel-steps-note').textContent = 'so no per-step figure can be derived honestly.';
  }

  function renderTelemetryTokens(vm) {
    var host = byId('tel-tokens'); if (!host) return;
    var win = byId('tel-window');
    var u = vm.usage;
    if (win) { win.textContent = (u.window && u.window.limit > 0) ? ('rows capped at ' + u.window.limit) : 'no query window — nothing was queried'; }
    var tok = u.tokens || {};
    if (tok.state !== 'ok') { host.appendChild(el('p', 'tel-empty', telUsageStateText(tok.state, u.cause || tok.detail))); return; }
    var table = el('table', 'tel-table');
    ['Run', 'Agent', 'Model', 'Step bucket', 'Requests'].forEach(function (h) { table.appendChild(el('th', '', h)); });
    tok.rows.forEach(function (t) {
      var tr = el('tr');
      tr.appendChild(el('td', '', t.model));
      tr.appendChild(el('td', '', String(t.total_tokens)));
      table.appendChild(tr);
    });
    host.appendChild(table);
  }

  function renderTelemetryMetrics(vm) {
    var host = byId('tel-metrics'); if (!host) return;
    var u = vm.usage;
    var m = u.metrics || {};
    var rows = m.rows || [];
    if (rows.length === 0) {
      host.appendChild(el('p', 'tel-empty', m.detail ? 'No session metric returned a value, though every one was queried. (' + m.detail + ')' : 'No session metric returned a value, though every one was queried.'));
      return;
    }
    byId('tel-metrics-note').textContent = 'Session metrics are an instant reading and do not honour the window above.';
  }

  function telUsageStateText(state, detail) {
    return 'The query did not complete.';
  }

  function renderTelemetryChrome(vm) {
    var err = byId('tel-filter-err');
    if (err) { err.hidden = !vm.filterFail; }
    telSyncOptions(vm);
  }

  function telSyncOptions(vm) {
    var opts = vm.options;
    if (!opts) { return; }
    telFillSelect(byId('tel-agent'), opts.agents, vm.agent, 'All agents');
    telFillSelect(byId('tel-instance'), opts.runs, vm.instance, 'All runs');
  }

  function renderTelemetry() {
    var vm = TelemetryViewModel;
    renderTelemetryChrome(vm);
    renderTelemetryBanner(vm);
    renderTelemetrySteps(vm);
    renderTelemetryTokens(vm);
    renderTelemetryMetrics(vm);
  }

  function wire() {
    var ta = byId('tel-agent'); if (ta) ta.addEventListener('change', function () { TelemetryViewModel.setFilter(ta.value, TelemetryViewModel.instance); });
    var ti = byId('tel-instance'); if (ti) ti.addEventListener('change', function () { TelemetryViewModel.setFilter(TelemetryViewModel.agent, ti.value); });
  }
`

const telFixtureOldHTML = `<section id="view-telemetry" hidden>
  <div class="view-head">
    <h1 class="view-title">Telemetry</h1>
    <p class="view-sub">Step timings, token usage, and session metrics for this factory. Degradation is reported as data — every state below names what is wrong and what to do about it.</p>
  </div>
  <section class="panel" aria-label="Telemetry controls">
    <select class="field" id="tel-agent"><option value="">All agents</option></select>
    <select class="field" id="tel-instance"><option value="">All runs</option></select>
  </section>
  <section class="panel" aria-label="Step timings">
    <h2>Step timings</h2>
    <div class="tel-pane" id="tel-steps" aria-live="polite"></div>
  </section>
  <section class="panel" aria-label="Token usage">
    <h2>Token usage</h2>
    <p class="tel-meta">window <span class="tel-mono" id="tel-window">—</span></p>
    <div class="tel-pane" id="tel-tokens" aria-live="polite"></div>
  </section>
</section>`

const telFixtureOldCSS = `.tel-table { width: 100%; }`

// telFixtureGoodJS is the js_contract.md shape, written once so that every Phase 4 checker is
// proven to accept the same implementation.
const telFixtureGoodJS = `
  var TEL_REASON_LABELS = {
    transcript_expired: 'not measurable: its transcript is no longer on the host',
    no_opening: 'not measurable: its opening was never recorded',
    opened_before_recording: 'covers this step only from when recording was turned on',
    unverified_shape: 'measured on a transcript shape this release does not know',
    forced_horizon: 'unverified: settled at the time limit before all of its records were written',
    transcript_not_found: 'not measured yet: its transcript was not found from this process',
    history_expired: 'no figure: its cost record was deleted with history older than 13 months'
  };

  var TEL_STATE_LABELS = {
    exact: 'exact',
    settling: "settling: can still grow until the step's grading is in",
    open: 'open',
    before_upgrade: 'recorded before the upgrade',
    partial: 'partial: part of it covers its step only from when recording was turned on',
    unverified: 'unverified: part of it was settled without proof that every record was complete, or on a shape this release does not know',
    unmeasured: 'incomplete: part of it has no figure'
  };

  var TEL_PART_WORDS = { own: 'own work', subagent: 'sub-agents', nested: 'nested sessions', grading: 'grading' };

  var TEL_RUNLINE_WORDS = { before_first_step: 'before the first step', between_steps: 'between steps', after_last_step: 'after the last step', improvement: 'improvement session' };

  var TelemetryViewModel = {
    seq: 0,
    report: null,
    usage: null,
    reportFail: '',
    usageFail: '',
    receivedAt: 0,
    agent: '',
    instance: '',
    model: '',
    step: '',
    since: '',
    until: '',
    preset: 'all',
    olderAf: false,
    options: null,

    activate: function () {
      showTelemetry();
      renderTelemetry();
      return this.refresh();
    },

    refresh: function () {
      var self = this;
      this.seq += 1;
      var mine = this.seq;
      var fresh = function (env, kind) {
        if (self.seq !== mine) { return null; }
        if (!env || env.ok !== true) { self[kind] = 'the telemetry command could not be read'; return null; }
        self[kind] = '';
        self.receivedAt = Date.now();
        return env.data || null;
      };
      var r = API.get('/api/telemetry/report' + telQuery([['agent', this.agent], ['instance', this.instance], ['model', this.model], ['step', this.step], ['since', this.since], ['until', this.until]])).then(function (env) {
        var d = fresh(env, 'reportFail');
        if (d) {
          self.report = d;
          if (d.state !== 'error') {
            if ('filters' in d) {
              self.options = d.filters.options;
              self.olderAf = false;
            } else {
              self.olderAf = true;
              self.model = '';
              self.step = '';
              self.since = '';
              self.until = '';
              self.preset = 'all';
              self.freezeOptions(d);
            }
          }
        }
        renderTelemetry();
      });
      var u = API.get('/api/telemetry/usage' + telQuery([['agent', this.agent], ['instance', this.instance]])).then(function (env) {
        var d = fresh(env, 'usageFail'); if (d) { self.usage = d; }
        renderTelemetry();
      });
      return Promise.all([r, u]);
    },

    freezeOptions: function (rep) {
      var agents = [], runs = [];
      (rep.rows || []).forEach(function (row) {
        if (row.agent && agents.indexOf(row.agent) < 0) { agents.push(row.agent); }
        if (row.instance_id && runs.indexOf(row.instance_id) < 0) { runs.push(row.instance_id); }
      });
      this.options = { agents: agents.sort(), runs: runs.sort() };
    },

    setFilter: function (patch) {
      var self = this;
      Object.keys(patch).forEach(function (k) { self[k] = patch[k]; });
      return this.refresh();
    },

    choosePreset: function (id) {
      var range = telPresetRange(id, Date.now());
      this.since = range.since;
      this.until = range.until;
      this.preset = id;
      return this.refresh();
    }
  };

  function telQuery(pairs) {
    var parts = [];
    pairs.forEach(function (p) {
      if (p[1] !== '') { parts.push(p[0] + '=' + encodeURIComponent(p[1])); }
    });
    return parts.length === 0 ? '' : '?' + parts.join('&');
  }

  function telPresetRange(preset, nowMs) {
    var day = 86400000;
    var spans = { '24h': day, '7d': 7 * day, '30d': 30 * day };
    if (preset === 'all') { return { since: '', until: '' }; }
    return { since: new Date(nowMs - spans[preset]).toISOString(), until: new Date(nowMs).toISOString() };
  }

  function telOlderAf(vm) {
    return vm.reportFail === '' && !!vm.report && vm.report.state !== 'error' && vm.olderAf === true;
  }

  function telStateLabel(cost) {
    if (cost.reason !== null && cost.reason !== undefined) {
      if (TEL_REASON_LABELS.hasOwnProperty(cost.reason)) { return TEL_REASON_LABELS[cost.reason]; }
      return cost.state + ' (reason ' + cost.reason + ')';
    }
    return TEL_STATE_LABELS.hasOwnProperty(cost.state) ? TEL_STATE_LABELS[cost.state] : cost.state;
  }

  function telUSD(fig, names) {
    if (fig.usd !== null) { return '$' + fig.usd; }
    if (fig.rate_state === 'no_rate') { return fig.via_gateway ? 'no rate: ran through a gateway' : 'no rate'; }
    if (fig.rate_state === 'partial') {
      var why = names.length > 0 ? names.map(function (m) { return 'no rate for ' + m; }).join(', ') : 'part of it has no rate';
      return 'no sum: ' + why + (fig.via_gateway ? '; ran through a gateway' : '');
    }
    return '—';
  }

  function telExactFrom(cov) {
    var dates = [];
    (cov.retention || []).forEach(function (r) {
      if (r.cost && r.cost.oldest_retained_ts !== null) { dates.push(r.agent + ': ' + r.cost.oldest_retained_ts); }
    });
    return dates.length > 0 ? dates.join('; ') : 'no step has been settled since the upgrade yet';
  }

  function telCoverSince(cov) {
    if (cov && cov.oldest_retained_ts) { return 'figures cover records since ' + cov.oldest_retained_ts; }
    return 'figures cover records since — no record is retained yet';
  }

  function telRangeText(vm) {
    if (vm.since === '' && vm.until === '') {
      var cov = vm.report && vm.report.coverage;
      var oldest = cov ? cov.oldest_retained_ts : null;
      return oldest ? 'all retained records, since ' + oldest : 'all retained records (none retained yet)';
    }
    return (vm.since || 'the oldest record') + ' to ' + (vm.until || 'now');
  }

  function renderTelemetryBanner(vm) {
    var host = byId('tel-banner'); if (!host) return;
    host.innerHTML = '';
    var usage = vm.usage;
    if (usage && usage.state !== 'ok') {
      telLine(host, "The console's telemetry views expect the bundled backend; your endpoint is external, which may be why this query failed.",
        "Next: Token usage and session metrics are read from local records; use that backend's own UI for its dashboards.", 'unknown');
    }
    var rep = vm.report;
    var filtered = !!(vm.agent || vm.instance || vm.model || vm.step || vm.since || vm.until);
    if (rep && (rep.rows || []).length === 0 && !filtered) {
      telLine(host, "No step records yet. Enable telemetry with 'af telemetry on' and run a formula.", 'Everything is wired.', 'ok');
    }
  }

  function renderTelemetrySteps(vm) {
    var host = byId('tel-steps'); if (!host) return;
    var note = byId('tel-steps-note');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }
    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read the step timings: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Step timings still loading…')); return; }
    var rst = rep.stats || {};
    var lost = rst.malformed > 0 || rst.dropped > 0;
    if (lost) { host.appendChild(el('p', 'tel-empty', rst.malformed + ' unreadable lines skipped; ' + rst.dropped + ' records dropped (' + rst.dropped_unexported + ' never reached a backend).')); }
    var rows = (rep.rows || []).filter(function (r) { return !('kind' in r) || r.kind === 'step'; });
    var filtered = !!(vm.agent || vm.instance || vm.model || vm.step || vm.since || vm.until);
    if (rows.length === 0) {
      if (lost) {
        host.appendChild(el('p', 'tel-empty', 'No readable step records.'));
      } else if (filtered) {
        host.appendChild(el('p', 'tel-empty', 'No step records match the filters you applied (agent "' + (vm.agent || 'any') + '", model "' + (vm.model || 'any') + '", run "' + (vm.instance || 'any') + '", step "' + (vm.step || 'any') + '", range ' + telRangeText(vm) + ').'));
      } else {
        host.appendChild(el('p', 'tel-empty', "No step records yet. Enable telemetry with 'af telemetry on' and run a formula."));
      }
      return;
    }
    var table = el('table', 'tel-table');
    var head = el('tr');
    ['Agent', 'Step', 'Status', 'Duration', 'Model', 'Configured profile', 'In', 'Out', 'Requests', 'List-price equivalent (USD)', 'Cost state'].forEach(function (h) { head.appendChild(el('th', '', h)); });
    table.appendChild(head);
    rows.forEach(function (r) {
      var tr = el('tr', 'tel-step-row');
      tr.appendChild(el('td', '', r.agent));
      tr.appendChild(el('td', '', r.step));
      tr.appendChild(el('td', '', formatMs(r.duration_ms)));
      tr.appendChild(el('td', '', (r.models || []).length > 0 ? r.models.join(', ') : '—'));
      tr.appendChild(el('td', '', 'profile' in r ? (r.profile === null ? '—' : r.profile) : r.model));
      if (!r.cost) {
        tr.appendChild(el('td', 'tel-state', 'this af reports no cost'));
        table.appendChild(tr);
        return;
      }
      var t = r.cost.total;
      tr.appendChild(el('td', '', t === null ? '—' : String(t.in_tokens)));
      tr.appendChild(el('td', '', t === null ? '—' : String(t.out_tokens)));
      tr.appendChild(el('td', 'tel-usd', t === null ? '—' : telUSD(t, [])));
      var cell = el('td', 'tel-state');
      if (r.cost.parts.length > 0) {
        var det = el('details');
        det.appendChild(el('summary', '', telStateLabel(r.cost)));
        r.cost.parts.forEach(function (p) {
          det.appendChild(el('div', 'tel-part', TEL_PART_WORDS[p.part] + ' ' + p.reported_model + ' ' + String(p.out_tokens) + ' ' + telUSD(p, [])));
        });
        cell.appendChild(det);
      } else {
        cell.textContent = telStateLabel(r.cost);
      }
      tr.appendChild(cell);
      table.appendChild(tr);
    });
    host.appendChild(table);
    if (note) { note.textContent = "list-price equivalent at the provider's published rates as of " + (rep.rates.as_of === null ? 'an unknown date' : rep.rates.as_of) + '; not your bill'; }
  }

  function renderTelemetryBreakdowns(vm) {
    var host = byId('tel-breakdowns'); if (!host) return;
    var note = byId('tel-breakdowns-note');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }
    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read the breakdowns: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Breakdowns still loading…')); return; }
    if (telOlderAf(vm)) { host.appendChild(el('p', 'tel-empty', 'this af reports no cost')); return; }
    var bd = rep.breakdowns;
    var cov = rep.coverage;
    if (cov.read_finished === false) { host.appendChild(el('p', 'tel-note', 'This read was cut short by its time or size budget; the figures below cover part of the records.')); }
    host.appendChild(el('p', 'tel-note', String(cov.before_upgrade_steps) + ' steps recorded before the upgrade are left out; figures are exact from ' + telExactFrom(cov)));
    host.appendChild(el('p', 'tel-note', telCoverSince(cov)));
    if (bd.by_agent.length === 0) { host.appendChild(el('p', 'tel-empty', 'No step closed in the selected range')); return; }
    var grid = el('div', 'tel-bd-grid');
    var byAgent = el('table', 'tel-table tel-bd-agent');
    bd.by_agent.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.agent));
      tr.appendChild(el('td', '', formatMs(e.active_ms)));
      tr.appendChild(el('td', 'tel-usd', telUSD(e, [])));
      byAgent.appendChild(tr);
    });
    var byModel = el('table', 'tel-table tel-bd-model');
    ['Model', 'List-price equivalent (USD)'].forEach(function (h) { byModel.appendChild(el('th', '', h)); });
    bd.by_model.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.reported_model));
      tr.appendChild(el('td', 'tel-usd', telUSD(e, [])));
      byModel.appendChild(tr);
    });
    var byRun = el('table', 'tel-table tel-bd-run');
    bd.by_run.forEach(function (e) {
      byRun.appendChild(el('tr', 'tel-bd-row', e.instance_id + ' ' + e.agent));
      byRun.appendChild(el('tr', 'tel-bd-line', 'steps ' + telUSD(e.steps, [])));
      e.lines.forEach(function (l) { byRun.appendChild(el('tr', 'tel-bd-line', TEL_RUNLINE_WORDS[l.scope] + ' ' + telUSD(l, []))); });
      byRun.appendChild(el('tr', 'tel-bd-grading', 'grading ' + telUSD(e.grading, [])));
    });
    var byStep = el('table', 'tel-table tel-bd-step');
    bd.by_step.forEach(function (e) {
      var tr = el('tr', 'tel-bd-row');
      tr.appendChild(el('td', '', e.formula + '/' + e.step_label));
      tr.appendChild(el('td', '', formatMs(e.duration_ms)));
      byStep.appendChild(tr);
    });
    grid.appendChild(byAgent);
    grid.appendChild(byModel);
    grid.appendChild(byRun);
    grid.appendChild(byStep);
    host.appendChild(grid);
    host.appendChild(el('p', 'tel-note', "list-price equivalent at the provider's published rates as of " + (rep.rates.as_of === null ? 'an unknown date' : rep.rates.as_of) + '; not your bill'));
    host.appendChild(el('p', 'tel-note', "working time summed over the agent's sessions, sub-agents, nested sessions and graders; idle excluded; can exceed elapsed time when sub-agents run in parallel"));
  }

  function renderTelemetryTokens(vm) {
    var host = byId('tel-tokens'); if (!host) return;
    var note = byId('tel-tokens-note');
    var win = byId('tel-window');
    host.innerHTML = '';
    if (win) { win.textContent = telRangeText(vm); }
    if (note) { note.textContent = 'steps and run lines that closed in this range'; }
    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read token usage: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Token usage still loading…')); return; }
    if (telOlderAf(vm)) { host.appendChild(el('p', 'tel-empty', 'this af reports no cost')); return; }
    var lines = (rep.rows || []).filter(function (r) { return r.kind === 'step'; }).concat(rep.run_lines, rep.unattributed);
    if (lines.length === 0) { host.appendChild(el('p', 'tel-empty', 'No step closed in the selected range')); return; }
    var table = el('table', 'tel-table');
    var head = el('tr');
    ['Run', 'Agent', 'Part', 'Model', 'Configured profile', 'Requests', 'List-price equivalent (USD)'].forEach(function (h) { head.appendChild(el('th', '', h)); });
    table.appendChild(head);
    lines.forEach(function (r) {
      r.cost.parts.forEach(function (p) {
        var tr = el('tr', 'tel-tok-row');
        tr.appendChild(el('td', '', TEL_PART_WORDS[p.part]));
        tr.appendChild(el('td', '', p.reported_model));
        tr.appendChild(el('td', '', r.profile === null ? '—' : r.profile));
        tr.appendChild(el('td', '', String(p.requests)));
        tr.appendChild(el('td', 'tel-usd', telUSD(p, [])));
        table.appendChild(tr);
      });
    });
    var tot = el('tr', 'tel-total');
    tot.appendChild(el('td', '', telStateLabel(rep.totals) + '; ' + telCoverSince(rep.coverage)));
    tot.appendChild(el('td', 'tel-usd', rep.totals.total === null ? '—' : telUSD(rep.totals.total, rep.rates.no_rate_models)));
    table.appendChild(tot);
    host.appendChild(table);
    host.appendChild(el('p', 'tel-note', "list-price equivalent at the provider's published rates as of " + (rep.rates.as_of === null ? 'an unknown date' : rep.rates.as_of) + '; not your bill'));
  }

  function renderTelemetryMetrics(vm) {
    var host = byId('tel-metrics'); if (!host) return;
    var note = byId('tel-metrics-note');
    host.innerHTML = '';
    if (note) { note.textContent = ''; }
    if (vm.reportFail) { host.appendChild(el('p', 'tel-empty', 'The console could not read session metrics: ' + vm.reportFail)); return; }
    var rep = vm.report;
    if (!rep) { host.appendChild(el('p', 'tel-empty', 'Session metrics still loading…')); return; }
    if (telOlderAf(vm)) { host.appendChild(el('p', 'tel-empty', 'this af reports no cost')); return; }
    var bd = rep.breakdowns;
    var cov = rep.coverage;
    if (bd.by_agent.length === 0) {
      var sbs = cov.scopes_by_state;
      var closed = ['exact', 'settling', 'before_upgrade', 'partial', 'unverified', 'unmeasured'].filter(function (k) { return sbs[k] > 0; });
      if (closed.length === 0) {
        host.appendChild(el('p', 'tel-empty', 'No step closed in the selected range'));
      } else if (closed.length === 1 && closed[0] === 'before_upgrade') {
        host.appendChild(el('p', 'tel-empty', 'Every step in this range was recorded before the upgrade; figures are exact from ' + telExactFrom(cov)));
      } else {
        host.appendChild(el('p', 'tel-empty', 'No step in this range has a figure yet.'));
      }
      return;
    }
    host.appendChild(el('p', 'tel-note', telCoverSince(cov)));
    [bd.by_agent, bd.by_run].forEach(function (entries) {
      var table = el('table', 'tel-table');
      var head = el('tr');
      ['Pane sessions', 'Nested sessions', 'Grader runs', 'Active time', 'List-price equivalent (USD)'].forEach(function (h) { head.appendChild(el('th', '', h)); });
      table.appendChild(head);
      entries.forEach(function (e) {
        var tr = el('tr', 'tel-met-row');
        tr.appendChild(el('td', '', String(e.pane_sessions)));
        tr.appendChild(el('td', '', String(e.nested_sessions)));
        tr.appendChild(el('td', '', e.grader_runs === null ? 'unknown' : String(e.grader_runs)));
        tr.appendChild(el('td', '', formatMs(e.active_ms)));
        tr.appendChild(el('td', 'tel-usd', telUSD(e, [])));
        table.appendChild(tr);
        e.models.forEach(function (m) {
          var mr = el('tr', 'tel-model-row');
          mr.appendChild(el('td', '', 'Model'));
          mr.appendChild(el('td', '', m.reported_model));
          mr.appendChild(el('td', 'tel-usd', telUSD(m, [])));
          table.appendChild(mr);
        });
      });
      host.appendChild(table);
    });
    host.appendChild(el('p', 'tel-note', "working time summed over the agent's sessions, sub-agents, nested sessions and graders; idle excluded; can exceed elapsed time when sub-agents run in parallel"));
    host.appendChild(el('p', 'tel-note', "list-price equivalent at the provider's published rates as of " + (rep.rates.as_of === null ? 'an unknown date' : rep.rates.as_of) + '; not your bill'));
  }

  function renderTelemetryChrome(vm) {
    var older = telOlderAf(vm);
    var live = !!(vm.report && vm.report.filters) && !older;
    ['tel-model', 'tel-step', 'tel-since', 'tel-until', 'tel-range-24h', 'tel-range-7d', 'tel-range-30d', 'tel-range-all'].forEach(function (id) {
      var c = byId(id);
      if (c) { c.disabled = !live; }
    });
    var compat = byId('tel-compat');
    if (compat) { compat.hidden = !older; }
    var mn = byId('tel-model-note');
    if (mn) { mn.textContent = vm.model ? "A step matches when any of its requests reported this model; its figures then count only that model's requests, so a row shows less than the step's full total." : ''; }
    telSyncOptions(vm);
  }

  function telSyncOptions(vm) {
    var opts = vm.options;
    if (!opts) { return; }
    telFillSelect(byId('tel-agent'), opts.agents, vm.agent, 'All agents');
    telFillSelect(byId('tel-instance'), opts.runs, vm.instance, 'All runs');
    if (!vm.olderAf) {
      telFillSelect(byId('tel-model'), opts.models, vm.model, 'All models');
      telFillStepSelect(byId('tel-step'), opts.steps, opts.run_lines, vm.step);
    }
  }

  function telFillStepSelect(sel, steps, runLines, current) {
    if (!sel) { return; }
    sel.innerHTML = '';
    sel.appendChild(el('option', '', 'All steps'));
    sel.firstChild.value = '';
    var seen = false;
    steps.forEach(function (s) {
      var o = el('option', '', (s.title !== '' ? s.title : s.label) + ' (' + s.value + ')');
      o.value = s.value;
      if (s.value === current) { o.selected = true; seen = true; }
      sel.appendChild(o);
    });
    runLines.forEach(function (n) {
      var o = el('option', '', TEL_RUNLINE_WORDS[n]);
      o.value = n;
      if (n === current) { o.selected = true; seen = true; }
      sel.appendChild(o);
    });
    if (current && !seen) {
      var u = el('option', '', current + ' (unknown)');
      u.value = current;
      u.selected = true;
      sel.appendChild(u);
    }
  }

  function renderTelemetry() {
    var vm = TelemetryViewModel;
    renderTelemetryChrome(vm);
    renderTelemetryBanner(vm);
    renderTelemetrySteps(vm);
    renderTelemetryBreakdowns(vm);
    renderTelemetryTokens(vm);
    renderTelemetryMetrics(vm);
  }

  function wire() {
    var tm = byId('tel-model'); if (tm) tm.addEventListener('change', function () { TelemetryViewModel.setFilter({ model: tm.value }); });
    var tst = byId('tel-step'); if (tst) tst.addEventListener('change', function () { TelemetryViewModel.setFilter({ step: tst.value }); });
    var tsi = byId('tel-since'); if (tsi) tsi.addEventListener('change', function () { TelemetryViewModel.setFilter({ since: tsi.value === '' ? '' : new Date(tsi.value).toISOString(), preset: 'custom' }); });
    var tun = byId('tel-until'); if (tun) tun.addEventListener('change', function () { TelemetryViewModel.setFilter({ until: tun.value === '' ? '' : new Date(tun.value).toISOString(), preset: 'custom' }); });
    var r24 = byId('tel-range-24h'); if (r24) r24.addEventListener('click', function () { TelemetryViewModel.choosePreset('24h'); });
    var r7 = byId('tel-range-7d'); if (r7) r7.addEventListener('click', function () { TelemetryViewModel.choosePreset('7d'); });
    var r30 = byId('tel-range-30d'); if (r30) r30.addEventListener('click', function () { TelemetryViewModel.choosePreset('30d'); });
    var rall = byId('tel-range-all'); if (rall) rall.addEventListener('click', function () { TelemetryViewModel.choosePreset('all'); });
  }
`

const telFixtureGoodHTML = `<section id="view-telemetry" hidden>
  <div class="view-head">
    <h1 class="view-title">Telemetry</h1>
    <p class="view-sub">Step timings, cost breakdowns, token usage and session metrics, read from this factory's local records for the range you choose. Degradation is reported as data — every state below names what is wrong and what to do about it.</p>
  </div>
  <section class="panel" aria-label="Telemetry controls">
    <select class="field" id="tel-agent"><option value="">All agents</option></select>
    <select class="field" id="tel-instance"><option value="">All runs</option></select>
    <select class="field" id="tel-model" disabled><option value="">All models</option></select>
    <p class="tel-note" id="tel-model-note"></p>
    <select class="field" id="tel-step" disabled><option value="">All steps</option></select>
    <input class="field" type="datetime-local" id="tel-since" disabled>
    <input class="field" type="datetime-local" id="tel-until" disabled>
    <button class="ghost inline tel-preset" type="button" id="tel-range-24h" disabled>Last 24 hours</button>
    <button class="ghost inline tel-preset" type="button" id="tel-range-7d" disabled>7 days</button>
    <button class="ghost inline tel-preset" type="button" id="tel-range-30d" disabled>30 days</button>
    <button class="ghost inline tel-preset" type="button" id="tel-range-all" disabled>All retained</button>
    <p class="tel-note" id="tel-compat" hidden>This af is older than the console: it reports no filter options or cost figures, so the model, step and time-range filters are turned off. Upgrade af to use them.</p>
  </section>
  <section class="panel" aria-label="Step timings">
    <h2>Step timings</h2>
    <div class="tel-pane" id="tel-steps" aria-live="polite"></div>
  </section>
  <section class="panel" aria-label="Breakdowns">
    <h2>Breakdowns</h2>
    <div class="tel-pane" id="tel-breakdowns" aria-live="polite"></div>
    <p class="tel-note" id="tel-breakdowns-note"></p>
  </section>
  <section class="panel" aria-label="Token usage">
    <h2>Token usage</h2>
    <p class="tel-meta">range <span class="tel-mono" id="tel-window">—</span></p>
    <div class="tel-pane" id="tel-tokens" aria-live="polite"></div>
  </section>
</section>`

const telFixtureGoodCSS = `.tel-table { width: 100%; }
.tel-bd-grid { display: flex; flex-wrap: wrap; gap: var(--space-3); }`

// ---------------------------------------------------------------------------
// RL-164 — the page knows its own build and reloads once, only on the operator's own request.
// ---------------------------------------------------------------------------

// Each checker binds to the literals inside the function it names rather than through a shared
// helper, because a helper that finds a literal anywhere would let it satisfy two checks from one
// misplaced site. Every checker runs over the real app.js and over planted mutations of a contract
// fixture, so a checker that cannot fail is caught by its own self-negative.

const (
	buildMetaSelector  = `meta[name="af-build"]`
	buildMetaPlacehold = `<meta name="af-build" content="">`
)

var (
	reBuildHeaderSet  = regexp.MustCompile(`\[\s*['"]X-AF-Build['"]\s*\]\s*=\s*PAGE_BUILD\b|['"]X-AF-Build['"]\s*:\s*PAGE_BUILD\b`)
	reBuildHeaderRead = regexp.MustCompile(`headers\.get\(\s*['"]X-AF-Build['"]\s*\)`)
	reReloadCall      = regexp.MustCompile(`\breloadForBuild\s*\(`)
	reObserveCall     = regexp.MustCompile(`\bobserveBuild\s*\(`)
	reStatus401       = regexp.MustCompile(`status\s*[!=]==?\s*401\b|\b401\s*[!=]==?\s*[\w.]*status`)
	reRefreshTrue     = regexp.MustCompile(`\.refresh\(\s*true\s*\)`)
	reShellRealmEvent = regexp.MustCompile(`\bnew\s+Event\s*\(`)
	reFuncDecl        = regexp.MustCompile(`function\s+(\w+)\s*\(`)
)

// declParams returns the parameter names of `function <name>(…)`.
func declParams(js, name string) []string {
	m := regexp.MustCompile(`function\s+` + regexp.QuoteMeta(name) + `\s*\(([^)]*)\)`).FindStringSubmatch(js)
	if m == nil {
		return nil
	}
	var out []string
	for _, p := range strings.Split(m[1], ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitArgs splits a call's argument text at top-level commas.
func splitArgs(args string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case '(', '{', '[':
			depth++
		case ')', '}', ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(args[start:i]))
				start = i + 1
			}
		}
	}
	if s := strings.TrimSpace(args[start:]); s != "" || len(out) > 0 {
		out = append(out, s)
	}
	return out
}

// apiGetBody returns the body of the `get:` member of `var API = {`.
func apiGetBody(js string) string { return vmMemberBody(jsObjectLiteral(js, "API"), "get") }

// declSpan returns the text of the top-level `var <name> =` declaration up to the next top-level
// declaration, so a read can be bound to the declaration statement itself.
func declSpan(js, name string) string {
	at := strings.Index(js, "var "+name+" =")
	if at < 0 {
		return ""
	}
	rest := js[at:]
	end := len(rest)
	for _, next := range []string{"\n  var ", "\n  function "} {
		if i := strings.Index(rest[1:], next); i >= 0 && i+1 < end {
			end = i + 1
		}
	}
	return rest[:end]
}

// catchBlocks returns the body of every `catch (…) { … }` in src.
func catchBlocks(src string) []string {
	var out []string
	for _, loc := range regexp.MustCompile(`\bcatch\s*\([^)]*\)\s*`).FindAllStringIndex(src, -1) {
		out = append(out, braceBlock(src[loc[1]:]))
	}
	return out
}

// tryBlockSpans returns the [open, close] offsets of every `try { … }` block in src.
func tryBlockSpans(src string) [][2]int {
	var out [][2]int
	for _, loc := range regexp.MustCompile(`\btry\s*\{`).FindAllStringIndex(src, -1) {
		b := braceBlock(src[loc[1]-1:])
		out = append(out, [2]int{loc[1] - 1, loc[1] - 1 + len(b)})
	}
	return out
}

// namedFuncContaining returns the name of the innermost `function <name>(…) { … }` whose body holds
// offset off.
func namedFuncContaining(js string, off int) string {
	best, bestLen := "", len(js)+1
	for _, m := range reFuncDecl.FindAllStringSubmatchIndex(js, -1) {
		open := strings.IndexByte(js[m[1]:], '{')
		if open < 0 {
			continue
		}
		open += m[1]
		body := braceBlock(js[open:])
		if off > open && off < open+len(body) && len(body) < bestLen {
			best, bestLen = js[m[2]:m[3]], len(body)
		}
	}
	return best
}

// checkBuildMeta: the page reads its build once, at declaration time, from the served meta.
func checkBuildMeta(js string) []string {
	js = stripJSComments(js)
	var v []string
	if n := strings.Count(js, buildMetaSelector); n != 1 {
		v = append(v, fmt.Sprintf("app.js must read %s exactly once, got %d", buildMetaSelector, n))
	}
	if n := len(regexp.MustCompile(`\bPAGE_BUILD\s*=[^=]`).FindAllString(js, -1)); n != 1 {
		v = append(v, fmt.Sprintf("PAGE_BUILD must be assigned exactly once (its declaration), got %d", n))
	}
	decl := declSpan(js, "PAGE_BUILD")
	if !strings.Contains(decl, buildMetaSelector) {
		v = append(v, "var PAGE_BUILD must be read from document.querySelector('"+buildMetaSelector+"') in its own declaration")
	}
	if !strings.Contains(decl, "''") && !strings.Contains(decl, `""`) {
		v = append(v, "var PAGE_BUILD must fall back to '' when the meta is missing")
	}
	for scope, body := range map[string]string{
		"sendWrite": funcBody(js, "sendWrite("), "API.get": apiGetBody(js), "parse": funcBody(js, "parse("),
		"observeBuild": funcBody(js, "observeBuild("), "reloadForBuild": funcBody(js, "reloadForBuild("),
	} {
		if strings.Contains(body, buildMetaSelector) {
			v = append(v, fmt.Sprintf("%s must not query %s per request — the page reads its build once", scope, buildMetaSelector))
		}
	}
	return v
}

// checkBuildHeader: both fetch sites send the page's build.
func checkBuildHeader(js string) []string {
	js = stripJSComments(js)
	var v []string
	for scope, body := range map[string]string{"sendWrite": funcBody(js, "sendWrite("), "API.get": apiGetBody(js)} {
		set := reBuildHeaderSet.FindStringIndex(body)
		fetchAt := strings.Index(body, "fetch(")
		switch {
		case fetchAt < 0:
			v = append(v, scope+" must hold a fetch( site")
		case set == nil:
			v = append(v, scope+" must set header 'X-AF-Build' to PAGE_BUILD")
		case set[0] > fetchAt:
			v = append(v, scope+" must set header 'X-AF-Build' before its fetch(")
		}
	}
	return v
}

// checkBuildObserver: one place reads the response's build, and every fetch site reaches it.
func checkBuildObserver(js string) []string {
	js = stripJSComments(js)
	var v []string
	obs := funcBody(js, "observeBuild(")
	if obs == "" {
		return append(v, "app.js must declare function observeBuild(res, background)")
	}
	params := declParams(js, "observeBuild")
	if len(params) != 2 {
		return append(v, fmt.Sprintf("observeBuild must take (res, background), got %v", params))
	}
	res, bg := params[0], params[1]
	if n := len(reBuildHeaderRead.FindAllString(js, -1)); n != 1 {
		v = append(v, fmt.Sprintf("app.js must read headers.get('X-AF-Build') exactly once, got %d", n))
	}
	if !reBuildHeaderRead.MatchString(obs) {
		v = append(v, "observeBuild must be the place that reads headers.get('X-AF-Build')")
	}
	guard := res + " && " + res + ".headers && " + res + ".headers.get"
	if !strings.Contains(obs, guard) {
		v = append(v, fmt.Sprintf("observeBuild must guard the header read with %q", guard))
	}
	call := reReloadCall.FindStringIndex(obs)
	if call == nil {
		return append(v, "observeBuild must call reloadForBuild for an operator's response")
	}
	before := obs[:call[0]]
	if !regexp.MustCompile(`\b` + regexp.QuoteMeta(bg) + `\b`).MatchString(before) {
		v = append(v, "observeBuild must branch on its background flag before calling reloadForBuild — a timer's response never reloads")
	}
	if !reStatus401.MatchString(before) {
		v = append(v, "observeBuild must exclude a 401 response before calling reloadForBuild — the token prompt owns that path")
	}
	if m := regexp.MustCompile(`(\w+)\s*=\s*\w+\.headers\.get\(\s*['"]X-AF-Build['"]\s*\)`).FindStringSubmatch(obs); m != nil {
		if args := callArgs(obs, "reloadForBuild"); len(args) == 0 || strings.TrimSpace(args[0]) != m[1] {
			v = append(v, fmt.Sprintf("observeBuild must pass the response's build (%s) to reloadForBuild", m[1]))
		}
	} else {
		v = append(v, "observeBuild must hold the response's X-AF-Build value in a variable it passes to reloadForBuild")
	}
	for scope, body := range map[string]string{"sendWrite": funcBody(js, "sendWrite("), "API.get": apiGetBody(js)} {
		if !reObserveCall.MatchString(body) {
			v = append(v, scope+" must pass its response to observeBuild")
		}
	}
	return v
}

// checkSingleReload: exactly one reload, spelled window.location.reload(, inside reloadForBuild.
func checkSingleReload(js string) []string {
	js = stripJSComments(js)
	var v []string
	if n := strings.Count(js, "location.reload("); n != 1 {
		v = append(v, fmt.Sprintf("app.js must hold exactly one location.reload(, got %d", n))
	}
	if n := strings.Count(js, "window.location"); n != 1 {
		v = append(v, fmt.Sprintf("app.js must hold exactly one window.location use (the build reload), got %d", n))
	}
	if n := strings.Count(js, "function reloadForBuild("); n != 1 {
		v = append(v, fmt.Sprintf("app.js must declare function reloadForBuild( exactly once, got %d", n))
	}
	if !strings.Contains(funcBody(js, "reloadForBuild("), "window.location.reload(") {
		v = append(v, "reloadForBuild must be the one place calling window.location.reload(")
	}
	return v
}

// checkReloadHeldBack: the reload waits while anything the shell holds would be lost.
func checkReloadHeldBack(js string) []string {
	js = stripJSComments(js)
	var v []string
	rb := funcBody(js, "reloadForBuild(")
	reloadAt := strings.Index(rb, "location.reload(")
	if reloadAt < 0 {
		v = append(v, "reloadForBuild must call window.location.reload(")
	} else if at := strings.Index(rb, "pageHoldsUnsavedInput()"); at < 0 || at > reloadAt {
		v = append(v, "reloadForBuild must consult pageHoldsUnsavedInput() before window.location.reload(")
	}
	held := funcBody(js, "pageHoldsUnsavedInput(")
	if held == "" {
		return append(v, "app.js must declare function pageHoldsUnsavedInput()")
	}
	for _, need := range []struct{ what, pattern string }{
		{"the settings dirty state", `\bsettingsDiff\b`},
		{"every writable settings panel", `\bSETTINGS_WRITABLE\b`},
		{"never-loaded settings read as clean", `SettingsViewModel\.(?:data|baselines)\b`},
		{"the mail subject", `['"]agent-mail-subject['"]`},
		{"the mail body", `['"]agent-mail-body['"]`},
		{"the review notes", `['"]proto-notes['"]`},
		{"the checked review verdict", `proto-verdict['"]?\]?:checked`},
		{"the Sling form's task and var fields", `sling-field-|sling-form`},
		{"the editor frame", `['"]formulaFrame['"]`},
		{"a frame with no src reads clean", `getAttribute\(\s*['"]src['"]\s*\)|\.src\b`},
		{"the wizard line name's value", `\blineName\b[^;]*\.value\b`},
		{"the wizard description's value", `\blineDesc\b[^;]*\.value\b`},
		{"the editor's beforeunload probe", `['"]beforeunload['"]`},
		{"a cancelable probe event", `cancelable\s*:\s*true`},
		{"the probe's verdict", `\.defaultPrevented\b`},
		{"an event built in the frame's realm", `contentWindow\.Event\s*\(|contentWindow\.document\.createEvent\s*\(`},
		{"the event dispatched on the frame's window", `contentWindow\.dispatchEvent\s*\(`},
	} {
		if !regexp.MustCompile(need.pattern).MatchString(held) {
			v = append(v, fmt.Sprintf("pageHoldsUnsavedInput must check %s (want /%s/)", need.what, need.pattern))
		}
	}
	if reShellRealmEvent.MatchString(held) {
		v = append(v, "pageHoldsUnsavedInput must not build the beforeunload event in the shell's realm (new Event(…)); only an event from the frame's realm reaches the editor's listener")
	}
	dirtyOnThrow := false
	for _, c := range catchBlocks(held) {
		if regexp.MustCompile(`return\s+true\b`).MatchString(c) {
			dirtyOnThrow = true
		}
	}
	if !dirtyOnThrow {
		v = append(v, "pageHoldsUnsavedInput must treat any exception as dirty (a catch that returns true)")
	}
	return v
}

// checkStoredBuild: the stored value is the build reloaded for, never a flag, and the reload needs
// a non-empty build that differs from both the page's and the stored one.
func checkStoredBuild(js string) []string {
	js = stripJSComments(js)
	var v []string
	if !strings.Contains(js, "var BUILD_RELOAD_KEY = 'af-build-reloaded-for';") {
		v = append(v, "app.js must declare var BUILD_RELOAD_KEY = 'af-build-reloaded-for';")
	}
	if !strings.Contains(js, "var BUILD_ROUTE_KEY = 'af-build-route';") {
		v = append(v, "app.js must declare var BUILD_ROUTE_KEY = 'af-build-route';")
	}
	rb := funcBody(js, "reloadForBuild(")
	params := declParams(js, "reloadForBuild")
	if rb == "" || len(params) != 1 {
		return append(v, fmt.Sprintf("app.js must declare function reloadForBuild(serverBuild), got params %v", params))
	}
	sb := regexp.QuoteMeta(params[0])
	reloadAt := strings.Index(rb, "location.reload(")
	if reloadAt < 0 {
		return append(v, "reloadForBuild must call window.location.reload(")
	}
	set := regexp.MustCompile(`sessionStorage\.setItem\(\s*BUILD_RELOAD_KEY\s*,\s*([^)]*?)\s*\)`).FindStringSubmatchIndex(rb)
	switch {
	case set == nil:
		v = append(v, "reloadForBuild must store sessionStorage.setItem(BUILD_RELOAD_KEY, "+params[0]+")")
	case rb[set[2]:set[3]] != params[0]:
		v = append(v, fmt.Sprintf("reloadForBuild must store the server build %s under BUILD_RELOAD_KEY, not %s — a flag blocks the next upgrade", params[0], rb[set[2]:set[3]]))
	case set[0] > reloadAt:
		v = append(v, "reloadForBuild must store BUILD_RELOAD_KEY before window.location.reload(")
	}
	route := regexp.MustCompile(`sessionStorage\.setItem\(\s*BUILD_ROUTE_KEY\s*,\s*AppViewModel\.currentRoute\s*\)`).FindStringIndex(rb)
	if route == nil || route[0] > reloadAt {
		v = append(v, "reloadForBuild must store sessionStorage.setItem(BUILD_ROUTE_KEY, AppViewModel.currentRoute) before window.location.reload(")
	}
	pre := rb[:reloadAt]
	if !regexp.MustCompile(`!\s*` + sb + `\b|\b` + sb + `\s*===?\s*(?:''|"")`).MatchString(pre) {
		v = append(v, "reloadForBuild must refuse an empty server build — a response without X-AF-Build never reloads")
	}
	if !regexp.MustCompile(`\b` + sb + `\s*[!=]==?\s*PAGE_BUILD\b|\bPAGE_BUILD\s*[!=]==?\s*` + sb + `\b`).MatchString(pre) {
		v = append(v, "reloadForBuild must compare the server build with PAGE_BUILD")
	}
	storedCompare := regexp.MustCompile(`\b` + sb + `\s*[!=]==?\s*(?:window\.)?sessionStorage\.getItem\(\s*BUILD_RELOAD_KEY\s*\)|(?:window\.)?sessionStorage\.getItem\(\s*BUILD_RELOAD_KEY\s*\)\s*[!=]==?\s*` + sb + `\b`).MatchString(pre)
	if m := regexp.MustCompile(`(\w+)\s*=\s*(?:window\.)?sessionStorage\.getItem\(\s*BUILD_RELOAD_KEY\s*\)`).FindStringSubmatch(pre); m != nil {
		id := regexp.QuoteMeta(m[1])
		storedCompare = storedCompare || regexp.MustCompile(`\b`+sb+`\s*[!=]==?\s*`+id+`\b|\b`+id+`\s*[!=]==?\s*`+sb+`\b`).MatchString(pre)
	}
	if !storedCompare {
		v = append(v, "reloadForBuild must compare the server build with the stored BUILD_RELOAD_KEY value — without it a reload loops")
	}
	unusable := false
	for _, span := range tryBlockSpans(rb) {
		if reloadAt > span[0] && reloadAt < span[1] {
			unusable = true
		}
	}
	for _, loc := range regexp.MustCompile(`\bcatch\s*\([^)]*\)\s*`).FindAllStringIndex(pre, -1) {
		if regexp.MustCompile(`\breturn\b`).MatchString(braceBlock(rb[loc[1]:])) {
			unusable = true
		}
	}
	if !unusable {
		v = append(v, "reloadForBuild must not reload when sessionStorage is unusable (reload inside the try, or a catch that returns before it)")
	}
	return v
}

// checkTimerProvenance: a timer's response can never reach the reload; only the 5 s poll and boot's
// first Floor refresh mark their requests as background.
func checkTimerProvenance(js string) []string {
	js = stripJSComments(js)
	var v []string
	var calls []int
	for _, loc := range reReloadCall.FindAllStringIndex(js, -1) {
		if !strings.HasSuffix(strings.TrimSpace(js[:loc[0]]), "function") {
			calls = append(calls, loc[0])
		}
	}
	if len(calls) != 1 {
		v = append(v, fmt.Sprintf("reloadForBuild must have exactly one call site (in observeBuild), got %d", len(calls)))
	}
	for _, at := range calls {
		if fn := namedFuncContaining(js, at); fn != "observeBuild" {
			v = append(v, fmt.Sprintf("reloadForBuild is called from %q; only observeBuild may call it", fn))
		}
	}
	tick := funcBody(js, "tickStale(")
	if reReloadCall.MatchString(tick) || reObserveCall.MatchString(tick) {
		v = append(v, "tickStale must call neither reloadForBuild nor observeBuild — it runs on a timer")
	}
	get := apiGetBody(js)
	if !regexp.MustCompile(`\.background\s*===\s*true\b`).MatchString(get) {
		v = append(v, "API.get must mark a request background only when opts.background === true")
	}
	if args := callArgs(get, "observeBuild"); len(args) == 0 {
		v = append(v, "API.get must pass its response and its background flag to observeBuild")
	} else if a := splitArgs(args[0]); len(a) != 2 || a[1] == "true" || a[1] == "false" {
		v = append(v, fmt.Sprintf("API.get must pass its computed background flag to observeBuild, got (%s)", args[0]))
	}
	for _, vm := range []string{"FloorViewModel", "DispatchViewModel", "AgentDetailViewModel"} {
		lit, _ := vmObjectBody(js, vm)
		m := regexp.MustCompile(`\n    refresh:\s*function\s*\(\s*(\w+)\s*\)`).FindStringSubmatch(lit)
		if m == nil {
			v = append(v, vm+".refresh must take a background argument")
			continue
		}
		passed := false
		for _, a := range callArgs(vmMemberBody(lit, "refresh"), "API.get") {
			if regexp.MustCompile(`background\s*:\s*` + regexp.QuoteMeta(m[1]) + `\b`).MatchString(a) {
				passed = true
			}
		}
		if !passed {
			v = append(v, fmt.Sprintf("%s.refresh must pass { background: %s } to API.get", vm, m[1]))
		}
	}
	boot := funcBody(js, "boot(")
	firstInterval := strings.Index(boot, "setInterval(")
	if at := strings.Index(boot, "FloorViewModel.refresh(true)"); at < 0 || (firstInterval >= 0 && at > firstInterval) {
		v = append(v, "boot's first FloorViewModel.refresh must pass true (background) before the poll starts")
	}
	poll := ""
	for _, a := range callArgs(boot, "setInterval") {
		if strings.Contains(a, "5000") {
			poll = a
		}
	}
	refreshes := callArgs(poll, ".refresh")
	if len(refreshes) == 0 {
		v = append(v, "boot's 5 s setInterval callback must hold its refresh calls")
	}
	for _, a := range refreshes {
		if strings.TrimSpace(a) != "true" {
			v = append(v, fmt.Sprintf("every .refresh( in boot's 5 s setInterval must pass true (background), got .refresh(%s)", a))
		}
	}
	for _, loc := range reRefreshTrue.FindAllStringIndex(js, -1) {
		if fn := namedFuncContaining(js, loc[0]); fn != "boot" {
			v = append(v, fmt.Sprintf(".refresh(true) appears in %q; only boot's timer and first refresh are background", fn))
		}
	}
	return v
}

// checkOperatorPaths: requests the operator starts stay non-background, so their responses can
// trigger the reload.
func checkOperatorPaths(js string) []string {
	js = stripJSComments(js)
	var v []string
	if args := callArgs(funcBody(js, "sendWrite("), "observeBuild"); len(args) == 0 {
		v = append(v, "sendWrite must pass its response to observeBuild — writes come only from operator actions")
	} else if a := splitArgs(args[0]); len(a) == 2 && a[1] != "false" {
		v = append(v, fmt.Sprintf("sendWrite's responses are never background, got observeBuild(%s)", args[0]))
	}
	nav := vmMemberBody(jsObjectLiteral(js, "AppViewModel"), "navigate")
	for scope, body := range map[string]string{"wire": funcBody(js, "wire("), "AppViewModel.navigate": nav} {
		if body == "" {
			v = append(v, scope+" not found")
			continue
		}
		if strings.Contains(body, "background") || reRefreshTrue.MatchString(body) {
			v = append(v, scope+" is an operator path; it must not mark its requests background")
		}
	}
	if n := len(regexp.MustCompile(`background\s*:\s*true\b`).FindAllString(js, -1)); n != 0 {
		v = append(v, fmt.Sprintf("no request may pass a literal background: true, got %d", n))
	}
	return v
}

// checkNoNewTimer: the reload registers no timer.
func checkNoNewTimer(js string) []string {
	js = stripJSComments(js)
	var v []string
	for _, fn := range []string{"observeBuild(", "reloadForBuild(", "pageHoldsUnsavedInput("} {
		body := funcBody(js, fn)
		if body == "" {
			v = append(v, fmt.Sprintf("app.js must declare function %s", strings.TrimSuffix(fn, "(")))
		}
		if hits := reTimerCall.FindAllString(body, -1); len(hits) != 0 {
			v = append(v, fmt.Sprintf("%s must register no timer, got %v", strings.TrimSuffix(fn, "("), hits))
		}
	}
	return v
}

// checkBootRouteRestore: after the reload the operator lands on the route they asked for, once.
func checkBootRouteRestore(js string) []string {
	js = stripJSComments(js)
	var v []string
	getRe := regexp.MustCompile(`sessionStorage\.getItem\(\s*BUILD_ROUTE_KEY\s*\)`)
	rmRe := regexp.MustCompile(`sessionStorage\.removeItem\(\s*BUILD_ROUTE_KEY\s*\)`)
	gets, rms := getRe.FindAllStringIndex(js, -1), rmRe.FindAllStringIndex(js, -1)
	if len(gets) != 1 || len(rms) != 1 {
		return append(v, fmt.Sprintf("app.js must read and remove BUILD_ROUTE_KEY exactly once each, got getItem %d, removeItem %d", len(gets), len(rms)))
	}
	fn := namedFuncContaining(js, gets[0][0])
	if fn == "" || namedFuncContaining(js, rms[0][0]) != fn {
		return append(v, "the BUILD_ROUTE_KEY getItem and removeItem must sit in one named function")
	}
	if fn != "boot" && !strings.Contains(funcBody(js, "boot("), fn+"(") {
		v = append(v, fmt.Sprintf("the BUILD_ROUTE_KEY restore in %q must run from boot", fn))
	}
	body := funcBody(js, fn+"(")
	g, r := getRe.FindStringIndex(body), rmRe.FindStringIndex(body)
	if g == nil || r == nil || r[0] < g[0] {
		v = append(v, "the BUILD_ROUTE_KEY restore must getItem before removeItem")
		return v
	}
	nav := strings.Index(body[g[0]:], "AppViewModel.navigate(")
	if nav < 0 {
		return append(v, "the BUILD_ROUTE_KEY restore must AppViewModel.navigate( to the stored route")
	}
	if !regexp.MustCompile(`\bif\s*\(`).MatchString(body[g[0] : g[0]+nav]) {
		v = append(v, "the BUILD_ROUTE_KEY restore must navigate only when the stored route is non-empty")
	}
	inTry := false
	for _, span := range tryBlockSpans(body) {
		if g[0] > span[0] && g[0] < span[1] {
			inTry = true
		}
	}
	if !inTry {
		v = append(v, "the BUILD_ROUTE_KEY sessionStorage access must sit in a try block")
	}
	return v
}

// checkShellHead: one empty af-build placeholder in the shell's <head>; the byte-identical editor
// subtree carries none.
func checkShellHead(indexHTML string, editor map[string]string) []string {
	var v []string
	if n := strings.Count(indexHTML, buildMetaPlacehold); n != 1 {
		v = append(v, fmt.Sprintf("index.html must carry exactly one %s placeholder, got %d", buildMetaPlacehold, n))
	}
	if n := strings.Count(indexHTML, "af-build"); n != 1 {
		v = append(v, fmt.Sprintf("index.html must mention af-build exactly once (the placeholder), got %d", n))
	}
	open, closeAt := strings.Index(indexHTML, "<head>"), strings.Index(indexHTML, "</head>")
	at := strings.Index(indexHTML, buildMetaPlacehold)
	if open < 0 || closeAt < 0 || at < open || at > closeAt {
		v = append(v, "the af-build placeholder must sit inside <head>")
	}
	for path, body := range editor {
		if strings.Contains(body, "af-build") {
			v = append(v, fmt.Sprintf("%s must not mention af-build — the editor subtree stays byte-identical", path))
		}
	}
	return v
}

func editorSubtree(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := fs.WalkDir(Static(), "formula-editor", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(Static(), p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatalf("walk formula-editor: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("formula-editor subtree is empty — the editor scan would prove nothing")
	}
	return out
}

// buildReloadFixture is the RL-164 shape the contract names, small enough to mutate one clause at a
// time. It keeps app.js's indentation, which vmObjectBody and vmMemberBody key on.
const buildReloadFixture = `(function () {
  'use strict';
  var byId = function (id) { return document.getElementById(id); };
  var PAGE_BUILD = (function () {
    var m = document.querySelector('meta[name="af-build"]');
    return (m && m.getAttribute('content')) || '';
  })();
  var BUILD_RELOAD_KEY = 'af-build-reloaded-for';
  var BUILD_ROUTE_KEY = 'af-build-route';

  function sendWrite(method, path, body, extra) {
    var h = { 'Content-Type': 'application/json' };
    h['X-AF-Build'] = PAGE_BUILD;
    return fetch(path, { method: method, headers: h, credentials: 'same-origin' })
      .then(function (res) { observeBuild(res, false); return parse(res); });
  }
  var API = {
    get: function (path, opts) {
      var h = {};
      h['X-AF-Build'] = PAGE_BUILD;
      var background = !!(opts && opts.background === true);
      return fetch(path, { headers: h, credentials: 'same-origin' })
        .then(function (res) { observeBuild(res, background); return parse(res); });
    },
    post: function (path, body) { return sendWrite('POST', path, body); }
  };
  function parse(res) {
    return res.json().then(function (env) { env._status = res.status; return env; });
  }
  function observeBuild(res, background) {
    if (!(res && res.headers && res.headers.get)) return;
    var serverBuild = res.headers.get('X-AF-Build') || '';
    if (background) return;
    if (res.status === 401) return;
    reloadForBuild(serverBuild);
  }
  function pageHoldsUnsavedInput() {
    try {
      if (SettingsViewModel.data && SETTINGS_WRITABLE.some(function (f) { return settingsDiff(f).length > 0; })) return true;
      var held = ['agent-mail-subject', 'agent-mail-body', 'proto-notes'].some(function (id) {
        var box = byId(id);
        return !!(box && String(box.value || '').trim());
      });
      if (held) return true;
      if (document.querySelector('input[name="proto-verdict"]:checked')) return true;
      var sling = document.querySelectorAll('[id^="sling-field-"]');
      for (var i = 0; i < sling.length; i++) { if (String(sling[i].value || '').trim()) return true; }
      var frame = byId('formulaFrame');
      if (!frame || !frame.getAttribute('src')) return false;
      var doc = frame.contentWindow.document;
      var lineName = doc.getElementById('lineName');
      var lineDesc = doc.getElementById('lineDesc');
      if ((lineName && lineName.value.trim()) || (lineDesc && lineDesc.value.trim())) return true;
      var probe = new frame.contentWindow.Event('beforeunload', { cancelable: true });
      frame.contentWindow.dispatchEvent(probe);
      return probe.defaultPrevented;
    } catch (e) {
      return true;
    }
  }
  function reloadForBuild(serverBuild) {
    if (!serverBuild || serverBuild === PAGE_BUILD) return;
    try {
      if (serverBuild === window.sessionStorage.getItem(BUILD_RELOAD_KEY)) return;
      if (pageHoldsUnsavedInput()) return;
      window.sessionStorage.setItem(BUILD_RELOAD_KEY, serverBuild);
      window.sessionStorage.setItem(BUILD_ROUTE_KEY, AppViewModel.currentRoute);
    } catch (e) { return; }
    window.location.reload();
  }
  var FloorViewModel = {
    refresh: function (background) {
      return API.get('/api/agents', { background: background }).then(function () { tickStale(); });
    }
  };
  var DispatchViewModel = {
    refresh: function (background) {
      return API.get('/api/dispatch', { background: background }).then(function () { tickStale(); });
    }
  };
  var AgentDetailViewModel = {
    name: '',
    refresh: function (background) {
      return API.get('/api/agents/' + this.name + '/detail', { background: background });
    }
  };
  var AppViewModel = {
    currentRoute: 'floor',
    navigate: function (route) { this.currentRoute = route; AgentDetailViewModel.refresh(); },
    refresh: function () { return FloorViewModel.refresh(); }
  };
  function tickStale() {
    var s = byId('stale'); if (s) s.textContent = 'just now';
  }
  function wire() {
    byId('refresh').addEventListener('click', function () { AppViewModel.refresh(); });
  }
  function boot() {
    wire();
    var route = '';
    try {
      route = window.sessionStorage.getItem(BUILD_ROUTE_KEY) || '';
      window.sessionStorage.removeItem(BUILD_ROUTE_KEY);
    } catch (e) { route = ''; }
    FloorViewModel.refresh(true);
    if (route) { AppViewModel.navigate(route); }
    setInterval(function () {
      FloorViewModel.refresh(true);
      if (AppViewModel.currentRoute === 'dispatch') { DispatchViewModel.refresh(true); }
      if (AppViewModel.currentRoute.indexOf('agent/') === 0) { AgentDetailViewModel.refresh(true); }
    }, 5000);
    setInterval(tickStale, 1000);
    window.setTimeout(function () { document.body.classList.remove('boot'); }, 1400);
  }
  boot();
})();`

const buildShellFixture = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="af-build" content="">
<title>Floor · AgentFactory</title>
</head>
<body class="app boot"></body>
</html>`

type buildChecker struct {
	name  string
	check func(js string) []string
}

func buildReloadCheckers() []buildChecker {
	return []buildChecker{
		{"meta read once", checkBuildMeta},
		{"both fetch sites send the build", checkBuildHeader},
		{"one response observer", checkBuildObserver},
		{"one reload", checkSingleReload},
		{"reload held back for unsaved input", checkReloadHeldBack},
		{"the stored value is the build, not a flag", checkStoredBuild},
		{"a timer's response never triggers", checkTimerProvenance},
		{"operator paths can trigger", checkOperatorPaths},
		{"the reload registers no timer", checkNoNewTimer},
		{"boot restores the route once", checkBootRouteRestore},
	}
}

func TestPageReloadsOnceOnBuildChange(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	indexHTML := readAsset(t, filepath.Join(staticDir, "index.html"))

	for _, c := range buildReloadCheckers() {
		c := c
		t.Run(c.name, func(t *testing.T) { reportViolations(t, c.check(appJS)) })
	}
	t.Run("the shell head and the editor", func(t *testing.T) {
		reportViolations(t, checkShellHead(indexHTML, editorSubtree(t)))
	})

	t.Run("fixture", func(t *testing.T) {
		for _, c := range buildReloadCheckers() {
			if v := c.check(buildReloadFixture); len(v) != 0 {
				t.Errorf("%s rejected the contract fixture — the checker and the contract disagree:\n  %s", c.name, strings.Join(v, "\n  "))
			}
			if len(c.check("")) == 0 {
				t.Errorf("%s passed an empty source", c.name)
			}
		}
		if v := checkShellHead(buildShellFixture, map[string]string{"formula-editor/screens/editor.html": "<html></html>"}); len(v) != 0 {
			t.Errorf("checkShellHead rejected the contract shell:\n  %s", strings.Join(v, "\n  "))
		}
	})

	t.Run("self-negative", func(t *testing.T) {
		js := buildReloadFixture
		for _, m := range []struct {
			name     string
			check    func(string) []string
			from, to string
			want     string
		}{
			{"meta queried in sendWrite", checkBuildMeta,
				"var h = { 'Content-Type': 'application/json' };",
				"var h = { 'Content-Type': 'application/json' }; var b = document.querySelector('meta[name=\"af-build\"]');",
				"read " + buildMetaSelector + " exactly once"},
			{"PAGE_BUILD reassigned from a response", checkBuildMeta,
				"    if (background) return;\n",
				"    if (background) { PAGE_BUILD = serverBuild; return; }\n",
				"assigned exactly once"},
			{"header only on sendWrite", checkBuildHeader,
				"      var h = {};\n      h['X-AF-Build'] = PAGE_BUILD;",
				"      var h = {};",
				"API.get must set header 'X-AF-Build'"},
			{"header read outside observeBuild", checkBuildObserver,
				"function parse(res) {",
				"function parse(res) { var b = res.headers.get('X-AF-Build');",
				"headers.get('X-AF-Build') exactly once"},
			{"a 401 response reloads", checkBuildObserver,
				"    if (res.status === 401) return;\n",
				"",
				"exclude a 401"},
			{"a background response reloads", checkBuildObserver,
				"    if (background) return;\n",
				"",
				"branch on its background flag"},
			{"API.get bypasses the observer", checkBuildObserver,
				".then(function (res) { observeBuild(res, background); return parse(res); });",
				".then(parse);",
				"API.get must pass its response to observeBuild"},
			{"a second location.reload(", checkSingleReload,
				"function tickStale() {",
				"function tickStale() { location.reload();",
				"exactly one location.reload("},
			{"a bare location.reload(", checkSingleReload,
				"window.location.reload();",
				"location.reload();",
				"exactly one window.location use"},
			{"unsaved-input guard after the reload", checkReloadHeldBack,
				"      if (pageHoldsUnsavedInput()) return;\n",
				"",
				"consult pageHoldsUnsavedInput() before"},
			{"beforeunload built in the shell's realm", checkReloadHeldBack,
				"new frame.contentWindow.Event('beforeunload', { cancelable: true });",
				"new Event('beforeunload', { cancelable: true });",
				"shell's realm"},
			{"probe not cancelable", checkReloadHeldBack,
				"{ cancelable: true }",
				"{}",
				"cancelable probe event"},
			{"an exception reads clean", checkReloadHeldBack,
				"    } catch (e) {\n      return true;\n    }",
				"    } catch (e) {\n      return false;\n    }",
				"treat any exception as dirty"},
			{"review notes not checked", checkReloadHeldBack,
				"'agent-mail-body', 'proto-notes'",
				"'agent-mail-body'",
				"the review notes"},
			{"review verdict not checked", checkReloadHeldBack,
				"      if (document.querySelector('input[name=\"proto-verdict\"]:checked')) return true;\n",
				"",
				"the checked review verdict"},
			{"wizard fields not checked", checkReloadHeldBack,
				"      if ((lineName && lineName.value.trim()) || (lineDesc && lineDesc.value.trim())) return true;\n",
				"",
				"the wizard description"},
			{"sling fields not checked", checkReloadHeldBack,
				"      var sling = document.querySelectorAll('[id^=\"sling-field-\"]');\n      for (var i = 0; i < sling.length; i++) { if (String(sling[i].value || '').trim()) return true; }\n",
				"",
				"Sling form"},
			{"stored value is a flag", checkStoredBuild,
				"window.sessionStorage.setItem(BUILD_RELOAD_KEY, serverBuild);",
				"window.sessionStorage.setItem(BUILD_RELOAD_KEY, '1');",
				"not '1'"},
			{"no stored-value compare", checkStoredBuild,
				"      if (serverBuild === window.sessionStorage.getItem(BUILD_RELOAD_KEY)) return;\n",
				"",
				"stored BUILD_RELOAD_KEY value"},
			{"reload on an empty server build", checkStoredBuild,
				"if (!serverBuild || serverBuild === PAGE_BUILD) return;",
				"if (serverBuild === PAGE_BUILD) return;",
				"refuse an empty server build"},
			{"reload when sessionStorage is unusable", checkStoredBuild,
				"} catch (e) { return; }\n    window.location.reload();",
				"} catch (e) { }\n    window.location.reload();",
				"sessionStorage is unusable"},
			{"route not stored", checkStoredBuild,
				"      window.sessionStorage.setItem(BUILD_ROUTE_KEY, AppViewModel.currentRoute);\n",
				"",
				"BUILD_ROUTE_KEY, AppViewModel.currentRoute"},
			{"the 5 s poll marks no background", checkTimerProvenance,
				"    setInterval(function () {\n      FloorViewModel.refresh(true);",
				"    setInterval(function () {\n      FloorViewModel.refresh();",
				"every .refresh( in boot's 5 s setInterval"},
			{"boot's first refresh is not background", checkTimerProvenance,
				"    FloorViewModel.refresh(true);\n    if (route)",
				"    FloorViewModel.refresh();\n    if (route)",
				"boot's first FloorViewModel.refresh"},
			{"tickStale calls reloadForBuild", checkTimerProvenance,
				"var s = byId('stale');",
				"reloadForBuild(PAGE_BUILD); var s = byId('stale');",
				"exactly one call site"},
			{"API.get passes a constant flag", checkTimerProvenance,
				"observeBuild(res, background); return parse(res);",
				"observeBuild(res, false); return parse(res);",
				"computed background flag"},
			{"Dispatch refresh drops the flag", checkTimerProvenance,
				"API.get('/api/dispatch', { background: background })",
				"API.get('/api/dispatch')",
				"DispatchViewModel.refresh must pass"},
			{"sendWrite marked background", checkOperatorPaths,
				"observeBuild(res, false); return parse(res);",
				"observeBuild(res, true); return parse(res);",
				"never background"},
			{"a click handler marks background", checkOperatorPaths,
				"function () { AppViewModel.refresh(); }",
				"function () { FloorViewModel.refresh(true); }",
				"wire is an operator path"},
			{"a setTimeout retry of the reload", checkNoNewTimer,
				"      if (pageHoldsUnsavedInput()) return;\n",
				"      if (pageHoldsUnsavedInput()) { setTimeout(function () { reloadForBuild(serverBuild); }, 1000); return; }\n",
				"reloadForBuild must register no timer"},
			{"route never removed", checkBootRouteRestore,
				"      window.sessionStorage.removeItem(BUILD_ROUTE_KEY);\n",
				"",
				"removeItem 0"},
			{"route read but never navigated", checkBootRouteRestore,
				"    if (route) { AppViewModel.navigate(route); }\n",
				"",
				"AppViewModel.navigate( to the stored route"},
		} {
			m := m
			t.Run(m.name, func(t *testing.T) {
				wantViolation(t, m.name, m.check(mutate(t, js, m.from, m.to)), m.want, m.name)
			})
		}

		editorOK := map[string]string{"formula-editor/screens/editor.html": "<html></html>"}
		for _, m := range []struct {
			name   string
			html   string
			editor map[string]string
			want   string
		}{
			{"placeholder in the body", mutate(t, mutate(t, buildShellFixture, buildMetaPlacehold+"\n", ""), "<body class=\"app boot\">", "<body class=\"app boot\">"+buildMetaPlacehold), editorOK, "inside <head>"},
			{"two placeholders", mutate(t, buildShellFixture, buildMetaPlacehold, buildMetaPlacehold+buildMetaPlacehold), editorOK, "exactly one"},
			{"placeholder pre-filled", mutate(t, buildShellFixture, `content=""`, `content="abc"`), editorOK, "placeholder, got 0"},
			{"af-build in the editor subtree", buildShellFixture, map[string]string{"formula-editor/screens/editor.html": `<meta name="af-build" content="">`}, "byte-identical"},
		} {
			m := m
			t.Run(m.name, func(t *testing.T) {
				wantViolation(t, "checkShellHead", checkShellHead(m.html, m.editor), m.want, m.name)
			})
		}
	})
}
