package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// The shared golden corpus is asserted by both lanes — but only one of the two assertions the
// contract needs actually existed.
//
// Six-Sigma Gap 4 asks for "one checked-in golden fixture per contract, asserted by BOTH lanes:
// the root test asserts the emitter produces the fixture; the web test parses the fixture." The
// web half shipped. The root half did not: internal/telemetry/dto_fixtures_test.go reads the
// corpus to check the files are manifested, well-formed and secret-free, and never runs an
// emitter; the root emitter tests pin against INLINE key-set literals, not against the goldens.
//
// So the two halves never composed into a contract. A developer renaming a DTO field updates the
// inline snapshot in the same edit — that is the test that goes red — and the goldens go stale
// silently: the root lane is green because the emitter matches its own inline snapshot, the web
// lane is green because the mirror matches the stale goldens, and the console parses a shape the
// CLI no longer emits.
//
// This file is the missing half. It lives in package cmd because it has to: internal/cmd imports
// internal/telemetry, so the assertion cannot live in that package without an import cycle, and
// the DTO producers are unexported here.
//
// It compares map[string]json.RawMessage, NEVER two decodes of the same struct. Decoding both
// sides into one struct is the trap that makes this kind of test vacuous: a renamed json tag
// leaves the field zero-valued on BOTH sides, so the comparison passes while asserting nothing —
// the exact mutation this test exists to kill.

const goldenDir = "telemetry-dto"

// moduleRoot is resolved ONCE, before any test chdirs.
//
// These tests emit through the real command, which resolves the factory from the working
// directory, so they t.Chdir into a temp factory root first. findModuleRoot walks UP from the
// working directory looking for go.mod and finds none there — so a golden path computed after the
// chdir fails with "could not find go.mod", which reads like a broken assertion rather than what
// it is.
var moduleRootOnce struct {
	path string
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	if moduleRootOnce.path == "" {
		moduleRootOnce.path = findModuleRoot(t)
	}
	return moduleRootOnce.path
}

func goldenPath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(moduleRoot(t), "internal", "telemetry", "testdata", goldenDir, name)
}

// readGolden returns the golden as a key/raw-value map — the shape a contract is actually made of.
func readGolden(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(goldenPath(t, name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("golden %s does not parse: %v", name, err)
	}
	return doc
}

// asKeyedJSON renders live emitter output the same way, so the two are comparable without either
// side passing through a Go type that could silently absorb a rename.
func asKeyedJSON(t *testing.T, emitted []byte) map[string]json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(emitted, &doc); err != nil {
		t.Fatalf("emitter output does not parse: %v\n%s", err, emitted)
	}
	return doc
}

// shapeOnly names, per golden, the dot-paths whose VALUE cannot be reproduced deterministically —
// a clock reading, an ephemeral port. Everything else is compared by value, at every depth.
//
// The distinction is not bookkeeping. The first draft of this file compared nested objects by KEY
// SET only, and the reviewer's own experiment walked straight through it: setting header_count to
// 99 in status-healthy-all-green.json left the root lane green, because the key was still there.
// A golden that pins names but not numbers cannot go stale in the way that actually happens.
//
// Each entry states why the value is unreproducible. A path listed here is still required to be
// present and of the same JSON type; only its value goes unchecked.
var shapeOnly = map[string]map[string]string{
	"usage-ok.json": {
		"endpoint":      "the test backend binds an ephemeral port, so host:port cannot be pinned",
		"window.end_us": "the window closes at 'now', which is a clock reading",
		"metrics.at_us": "the instant the metrics were evaluated at — also a clock reading",
	},
	"report-rows.json": {
		"rows[1].duration_ms": "an open step's duration is elapsed-so-far, so it grows between runs",
		"rows[1].started":     "the open step is seeded relative to now so it stays open",
		"rows[1].start_ts":    "the open step's start at millisecond precision, seeded relative to now (RL-102)",
	},
	// report-cost.json pins every other value, settled_at included: its commits are pre-seeded at
	// fixed instants, so the read trigger has nothing to commit and stamps nothing. The paths below
	// are the only clock readings in it: the settling step must close inside the grading allowance
	// of the real clock, and the open step's elapsed time grows.
	"report-cost.json": {
		"rows[6].duration_ms":                            "the open step's duration is elapsed-so-far, so it grows between runs",
		"rows[7].started":                                "the settling step closed seconds before the read, so its start is now-relative",
		"rows[7].start_ts":                               "the settling step's start, now-relative",
		"rows[7].end_ts":                                 "the settling step's close, now-relative",
		"coverage.oldest_pending_age_ms":                 "the read instant minus the settling step's close",
		"coverage.retention[3].steps.oldest_retained_ts": "delta's only records are the now-relative settling step",
	},
}

// rateDerivedGoldens names the goldens whose non-zero dollar strings come from the compiled rate
// table. RL-7: a rate drifts, so no assertion pins one. Such a path (a `usd` key, or a class under
// `usd_by_class`) is compared by shape: the emitter must give a non-zero decimal string. A zero
// figure ("0.000000") and a null usd are rate-independent and stay pinned by value.
// Dollar arithmetic is pinned by the fold tests as equalities between figures.
var rateDerivedGoldens = map[string]bool{"report-cost.json": true, "report-requests.json": true}

func rateDerivedPath(name, path string, want any) (string, bool) {
	if !rateDerivedGoldens[name] {
		return "", false
	}
	s, ok := want.(string)
	if !ok || s == "0.000000" {
		return "", false
	}
	if strings.HasSuffix(path, ".usd") || path == "usd" || strings.Contains(path, "usd_by_class.") {
		return "a dollar figure priced from the compiled rate table, which drifts (RL-7)", true
	}
	return "", false
}

// assertGoldenMatchesEmitter is the contract assertion: the golden and live emitter output must be
// the same document — key for key and value for value — except at the declared unreproducible paths.
func assertGoldenMatchesEmitter(t *testing.T, name string, golden, emitted map[string]json.RawMessage) {
	t.Helper()

	var want, got any
	mustDecode(t, golden, &want)
	mustDecode(t, emitted, &got)

	compareJSON(t, name, "", want, got)
}

func mustDecode(t *testing.T, doc map[string]json.RawMessage, into *any) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

// compareJSON walks both documents together, reporting the PATH of every disagreement so a failure
// says what drifted rather than dumping two payloads and leaving the reader to diff them.
func compareJSON(t *testing.T, name, path string, want, got any) {
	t.Helper()

	if reason, ok := shapeOnly[name][path]; ok {
		if got == nil {
			t.Errorf("%s: %s is compared by shape only (%s) but the emitter produced null — an "+
				"unreproducible value still has to be produced", name, path, reason)
			return
		}
		if fmt.Sprintf("%T", want) != fmt.Sprintf("%T", got) {
			t.Errorf("%s: %s changed JSON type: golden %T, emitter %T", name, path, want, got)
		}
		return
	}
	if reason, ok := rateDerivedPath(name, path, want); ok {
		s, isString := got.(string)
		if !isString || s == "" || s == "0.000000" {
			t.Errorf("%s: %s is a priced dollar figure compared by shape only (%s), so the emitter must "+
				"produce a non-zero six-place decimal string; got %#v", name, path, reason, got)
		}
		return
	}

	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			t.Errorf("%s: %s is an object in the golden and %T in the emitter output", name, pathOr(path), got)
			return
		}
		for k, wv := range w {
			gv, present := g[k]
			if !present {
				t.Errorf("%s: %s is in the golden but NOT emitted. A renamed or dropped field shows "+
					"up here; the web module's mirror parses these goldens, so a shape the CLI no "+
					"longer emits is a console reading a payload that no longer exists.",
					name, join(path, k))
				continue
			}
			compareJSON(t, name, join(path, k), wv, gv)
		}
		for k := range g {
			if _, present := w[k]; !present {
				t.Errorf("%s: %s is emitted but absent from the golden. Every key is part of the "+
					"shape both lanes agreed on; an unannounced addition is how a mirror falls behind.",
					name, join(path, k))
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok {
			t.Errorf("%s: %s is an array in the golden and %T in the emitter output", name, pathOr(path), got)
			return
		}
		if len(w) != len(g) {
			t.Errorf("%s: %s has %d entries in the golden and %d emitted. Row counts are part of the "+
				"contract: a golden pinning two rows against an emitter producing one has stopped "+
				"describing its producer.", name, pathOr(path), len(w), len(g))
			return
		}
		for i := range w {
			compareJSON(t, name, fmt.Sprintf("%s[%d]", path, i), w[i], g[i])
		}
	default:
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%s: %s = %v, want %v. The golden is the committed contract read by BOTH lanes; "+
				"if the emitter is right, the golden and its README entry move in the same change.",
				name, pathOr(path), got, want)
		}
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func pathOr(path string) string {
	if path == "" {
		return "(document root)"
	}
	return path
}

// TestTelemetryStatusGoldenReproducesTheEmitter closes the reviewer's second experiment: corrupt
// a State golden and the ROOT lane must go red. Before this test it did not — only the web lane
// noticed, and only for a parse-level corruption.
func TestTelemetryStatusGoldenReproducesTheEmitter(t *testing.T) {
	golden := readGolden(t, "status-healthy-all-green.json") // before the chdir below
	root := setupTestFactoryForFidelity(t)
	t.Chdir(root)
	enableTelemetryJSON(t)

	seedTelemetryGate(t, root)
	seedTelemetrySecret(t, root)
	writeTelemetryJSON(t, root, configuredEndpointJSON)
	// All three signals, because the golden documents a fully healthy factory and the comparison
	// below is by VALUE: a one-signal stub would disagree on the array length, which is itself part
	// of the contract.
	stubProbe(t, []telemetry.ProbeResult{
		{Label: "step timings", URL: "http://127.0.0.1:5080/api/default/v1/traces", Status: 200},
		{Label: "token usage", URL: "http://127.0.0.1:5080/api/default/v1/logs", Status: 200},
		{Label: "session metrics", URL: "http://127.0.0.1:5080/api/default/v1/metrics", Status: 200},
	})

	out, err := runTelemetryJSON(t, "status")
	if err != nil {
		t.Fatalf("status --json: %v", err)
	}

	assertGoldenMatchesEmitter(t, "status-healthy-all-green.json", golden, asKeyedJSON(t, []byte(out)))
}

// TestTelemetryUsageGoldenReproducesTheEmitter closes the reviewer's FIRST experiment — the one
// that survived: renaming a json tag in telemetry_usage.go left both lanes green, because no
// Usage golden existed anywhere in the repository for an emitter to be compared against.
func TestTelemetryUsageGoldenReproducesTheEmitter(t *testing.T) {
	resetReportFlags(t)

	// A POPULATED answer on both halves, so the golden pins the row shapes too — an all-empty
	// fixture would compare two empty arrays and pin nothing about what a row looks like, which is
	// exactly the vacuity this file exists to avoid.
	endpoint, _ := fakeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, telemetrySchemaPath) {
			_, _ = w.Write([]byte(okBackendSchema))
			return
		}
		if strings.Contains(r.URL.Path, "/prometheus/") {
			// Every metric answers, each with its own value: this golden pins a HEALTHY query, so no
			// metric may be silent — a silent one would populate metrics.detail and the golden would
			// then document a partially-blind factory under the name "ok".
			//
			// The identity labels are deliberately present in the ANSWER. They are what the live
			// backend returns, and the golden proves the allowlist drops them before the payload
			// reaches a browser.
			value := map[string]string{
				"claude_code_token_usage":       "48210",
				"claude_code_cost_usage":        "0.42",
				"claude_code_session_count":     "3",
				"claude_code_active_time_total": "1897",
			}
			name := "claude_code_token_usage"
			for m := range value {
				if strings.Contains(r.URL.RawQuery, m) {
					name = m
				}
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{` +
				`"__name__":"` + name + `","af_agent":"solver","af_formula_instance":"af-4e894132",` +
				`"type":"input","model":"claude-fable-5","af_worktree_id":"wt-4e8941","af_model_profile":"default",` +
				`"user_email":"someone@example.com","session_id":"s-1"},"value":[1,"` + value[name] + `"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"took":3,"total":1,"from":0,"size":1000,"hits":[{` +
			`"formula_run":"af-4e894132","agent":"solver","model":"claude-fable-5",` +
			`"step_bucket":"s-implement","step_order":3,"requests":12,` +
			`"input_tokens":48210,"output_tokens":6104,"total_tokens":54314}]}`))
	})
	fx := newUsageFixture(t, endpoint)
	dto := usageDTO(t, fx.root, "", "")

	emitted, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal usage DTO: %v", err)
	}

	assertGoldenMatchesEmitter(t, "usage-ok.json",
		readGolden(t, "usage-ok.json"), asKeyedJSON(t, emitted))
}

// TestTelemetryReportGoldenReproducesTheEmitter covers the third family. The reviewer's
// experiments named State and Usage; the corpus pins Report too, and a golden nobody asserts is a
// golden that can go stale.
//
// #780 Phase 3 (RL-102) makes every report golden emitter-pinned, each from its own seed: an empty
// store, today's two-row store, a store whose every line is corrupt, and the cost store whose
// committed cells cover every cost.state. Before that only report-rows.json was compared, so the
// other three were hand-matched to a mirror written by the same hand.
func TestTelemetryReportGoldenReproducesTheEmitter(t *testing.T) {
	cases := []struct {
		golden string
		seed   func(t *testing.T) string // builds the factory and returns its root
		check  func(t *testing.T, root string)
		flags  []string // name/value pairs set on the report after --json
	}{
		{golden: "report-empty.json", seed: func(t *testing.T) string {
			root := setupTestFactoryForPrime(t)
			t.Setenv(claudeConfigDirEnv, t.TempDir())
			return root
		}},
		{golden: "report-rows.json", seed: gldSeedReportRows},
		{golden: "report-corrupt.json", seed: func(t *testing.T) string {
			root := setupTestFactoryForPrime(t)
			t.Setenv(claudeConfigDirEnv, t.TempDir())
			gldSeedCorrupt(t, root, true)
			return root
		}},
		{golden: "report-cost.json", seed: gldSeedReportCost, check: gldAssertNothingCommitted},
		{golden: "report-requests.json", seed: gldSeedReportRequests, flags: []string{"instance", "r-1", "requests", "true"}},
	}
	for _, tc := range cases {
		t.Run(tc.golden, func(t *testing.T) {
			golden := readGolden(t, tc.golden) // before the chdir below
			root := tc.seed(t)
			t.Chdir(root)
			enableTelemetryJSON(t)
			for i := 0; i+1 < len(tc.flags); i += 2 {
				if err := telemetryCmd.Flags().Set(tc.flags[i], tc.flags[i+1]); err != nil {
					t.Fatalf("set --%s: %v", tc.flags[i], err)
				}
			}

			out, err := runTelemetryJSON(t, "report")
			if err != nil {
				t.Fatalf("report --json: %v", err)
			}
			if tc.check != nil {
				tc.check(t, root)
			}
			emitted := asKeyedJSON(t, []byte(out))
			assertGoldenMatchesEmitter(t, tc.golden, golden, emitted)
			// The emitter's own figures add up, whatever the rates are.
			var doc any
			mustDecode(t, emitted, &doc)
			gldAssertDollarsAddUp(t, tc.golden+" (emitted)", doc)
		})
	}
}

// gldReportGoldens are the report goldens the dollar check reads.
var gldReportGoldens = []string{"report-empty.json", "report-rows.json", "report-corrupt.json", "report-cost.json", "report-requests.json"}

// TestReportGoldenDollarsAddUp checks every report golden against itself,
// with no rate value: a figure's dollars and tokens equal the sum of the figures it is made of. A
// hand-edited dollar string that contradicts its own tokens fails here, although the emitter
// comparison checks a priced dollar string by shape only (RL-7).
func TestReportGoldenDollarsAddUp(t *testing.T) {
	for _, name := range gldReportGoldens {
		t.Run(name, func(t *testing.T) {
			var doc any
			mustDecode(t, readGolden(t, name), &doc)
			gldAssertDollarsAddUp(t, name, doc)
		})
	}
}

// gldFigureSums are the integer keys every figure, part and breakdown entry carries.
var gldFigureSums = []string{"in_tokens", "out_tokens", "cache_read_tokens", "cache_write_tokens", "requests"}

// gldUSDClasses are cost.total.usd_by_class's keys (RL-96).
var gldUSDClasses = []string{"in", "out", "cache_read", "cache_write_5m", "cache_write_1h"}

// gldAssertDollarsAddUp walks a report payload: every cost object's total is the sum of its parts
// and of its usd_by_class; a run's figure is the sum of its models and of its steps and lines; an
// agent's the sum of its models; totals the sum of by_model. Each usd is rounded once from an
// exact sum (half up, six places), so a sum of n rounded addends may differ from the rounded whole
// by at most (n+1)/2 millionths; a usd is null exactly when an addend's is.
func gldAssertDollarsAddUp(t *testing.T, name string, doc any) {
	t.Helper()
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			if parts, ok := x["parts"].([]any); ok {
				if total, ok := x["total"].(map[string]any); ok {
					gldAssertSum(t, name, path+".total", total, gldMaps(parts), "parts")
					gldAssertClasses(t, name, path+".total", total)
				}
			}
			for k, c := range x {
				walk(join(path, k), c)
			}
		case []any:
			for i, c := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), c)
			}
		}
	}
	walk("", doc)

	root, _ := doc.(map[string]any)
	bd, _ := root["breakdowns"].(map[string]any)
	for i, e := range gldMapsOf(bd["by_run"]) {
		p := fmt.Sprintf("breakdowns.by_run[%d]", i)
		gldAssertSum(t, name, p, e, gldMapsOf(e["models"]), "models")
		addends := gldMapsOf(e["lines"])
		if steps, ok := e["steps"].(map[string]any); ok {
			addends = append(addends, steps)
		}
		gldAssertSum(t, name, p, e, addends, "steps and lines")
	}
	for i, e := range gldMapsOf(bd["by_agent"]) {
		gldAssertSum(t, name, fmt.Sprintf("breakdowns.by_agent[%d]", i), e, gldMapsOf(e["models"]), "models")
	}
	if totals, ok := root["totals"].(map[string]any); ok {
		if total, ok := totals["total"].(map[string]any); ok && bd != nil {
			gldAssertSum(t, name, "totals.total", total, gldMapsOf(bd["by_model"]), "breakdowns.by_model")
		}
	}
}

func gldMaps(xs []any) []map[string]any {
	out := make([]map[string]any, 0, len(xs))
	for _, x := range xs {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func gldMapsOf(v any) []map[string]any {
	xs, _ := v.([]any)
	return gldMaps(xs)
}

// gldAssertSum checks one whole against its addends: each integer key exactly, usd within the
// rounding bound, and usd null exactly when an addend's usd is.
func gldAssertSum(t *testing.T, name, path string, whole map[string]any, addends []map[string]any, of string) {
	t.Helper()
	for _, k := range gldFigureSums {
		var sum float64
		for _, a := range addends {
			n, _ := a[k].(float64)
			sum += n
		}
		if w, _ := whole[k].(float64); w != sum {
			t.Errorf("%s: %s.%s = %v, but its %s sum to %v", name, path, k, w, of, sum)
		}
	}
	var usds []any
	for _, a := range addends {
		usds = append(usds, a["usd"])
	}
	gldAssertUSDSum(t, name, path+".usd", whole["usd"], usds, of)
}

// gldAssertClasses checks a cost total's usd_by_class against its usd.
func gldAssertClasses(t *testing.T, name, path string, total map[string]any) {
	t.Helper()
	byClass, ok := total["usd_by_class"].(map[string]any)
	if !ok {
		return
	}
	var usds []any
	for _, k := range gldUSDClasses {
		usds = append(usds, byClass[k])
	}
	gldAssertUSDSum(t, name, path+".usd", total["usd"], usds, "usd_by_class")
}

func gldAssertUSDSum(t *testing.T, name, path string, whole any, addends []any, of string) {
	t.Helper()
	if whole == nil {
		for _, a := range addends {
			if a == nil {
				return
			}
		}
		if len(addends) > 0 {
			t.Errorf("%s: %s is null, but every one of its %s has a dollar figure", name, path, of)
		}
		return
	}
	w, ok := gldMicros(whole)
	if !ok {
		t.Errorf("%s: %s = %#v is not a six-place decimal string", name, path, whole)
		return
	}
	var sum int64
	for i, a := range addends {
		m, ok := gldMicros(a)
		if !ok {
			t.Errorf("%s: %s = %s, but its %s[%d] usd is %#v: a priced whole has priced members", name, path, whole, of, i, a)
			return
		}
		sum += m
	}
	diff := w - sum
	if diff < 0 {
		diff = -diff
	}
	if 2*diff > int64(len(addends)+1) {
		t.Errorf("%s: %s = %s, but its %s sum to %s (more than rounding can explain)", name, path, whole, of, gldUSDString(sum))
	}
}

// gldMicros reads a six-place decimal dollar string as millionths.
func gldMicros(v any) (int64, bool) {
	s, ok := v.(string)
	if !ok {
		return 0, false
	}
	whole, frac, found := strings.Cut(s, ".")
	if !found || len(frac) != 6 || whole == "" {
		return 0, false
	}
	var n int64
	for _, c := range whole + frac {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	return n, true
}

func gldUSDString(m int64) string {
	return fmt.Sprintf("%d.%06d", m/1_000_000, m%1_000_000)
}

// gldSeedReportRows is the report-rows.json seed, unchanged from before #780 Phase 3.
func gldSeedReportRows(t *testing.T) string {
	t.Helper()
	root := setupTestFactoryForPrime(t)
	t.Setenv(claudeConfigDirEnv, t.TempDir())
	seedTelemetryGate(t, root)

	// Seeded to reproduce report-rows.json exactly: one closed step and one open one, same agent,
	// same instance, same titles, same durations. The open row's start is relative to now so it
	// stays open — the values that makes unreproducible are declared in shapeOnly.
	//
	// #622 C6 gave the golden two context stories to pin rather than one, and the pair is the point.
	// The closed step carries every figure and one session id at both ends, so the golden holds real
	// NUMBERS for the derivations — a delta of 53500 across the step, both verdicts decided against a
	// 120000 bound. The open step carries a start figure and nothing else, so the golden also holds
	// the shape of absence: explicit nulls and "unmeasurable", never zeros. A mirror that widened a
	// nullable column to a plain scalar reproduces the first row and fails the second.
	openedAt := time.Now().UTC().Add(-45 * time.Second).Format(telemetry.TimestampLayout)
	for _, ev := range []telemetry.StepEvent{
		{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
			TS: "2026-07-27T09:15:00.000Z", Agent: "manager", Formula: "offpath",
			InstanceID: "af-580-1", StepID: "s-2", StepSeq: 2, StepTitle: "Phase 2 — implement",
			Model: "claude-opus-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "prime", VerbMS: 12,
			SessionID: "sess-580-a", CtxUsedPct: f64p(21), CtxTokensUsed: i64p(42000),
			CtxTokensTotal: i64p(200000), CtxObservedAt: "2026-07-27T09:15:00.000Z",
			CumTokens: i64p(118000),
		},
		{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
			TS: "2026-07-27T09:15:06.388Z", Agent: "manager", Formula: "offpath",
			InstanceID: "af-580-1", StepID: "s-2", StepSeq: 2, StepTitle: "Phase 2 — implement",
			Model: "claude-opus-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "done", VerbMS: 12,
			DurationMS: 6388, Status: telemetry.StatusClosed,
			SessionID: "sess-580-a", CtxUsedPct: f64p(48), CtxTokensUsed: i64p(96000),
			CtxTokensTotal: i64p(200000), CtxObservedAt: "2026-07-27T09:15:06.388Z",
			CumTokens: i64p(171500), CtxTokensStart: i64p(42000), CumTokensDelta: i64p(53500),
			CtxBoundTokens: 120000,
			// #668 K10 gave the golden a third story: what the step GENERATED. Seeded only on the
			// closed record, because only a close carries these — which is what makes the open row
			// below the pin for the shape of absence on the generation columns too.
			OutTokens: i64p(12400), ThinkTokensEst: i64p(9300),
			PeakCtxTokens: i64p(98500), SubagentTokens: i64p(21000),
		},
		{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
			TS: openedAt, Agent: "manager", Formula: "offpath",
			InstanceID: "af-580-1", StepID: "s-3", StepSeq: 3, StepTitle: "Phase 3 — review",
			ModelSource: telemetry.ModelSourceModelsJSON, Verb: "prime", VerbMS: 8,
			SessionID: "sess-580-a", CtxUsedPct: f64p(44), CtxTokensUsed: i64p(88000),
			CtxTokensTotal: i64p(200000), CtxObservedAt: openedAt, CumTokens: i64p(171500),
		},
	} {
		if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}

	return root
}

// gldSeedCorrupt reproduces report-corrupt.json's stats: two unparseable lines and one blank, and
// with withCursor a cursor carrying dropped_total 7 and dropped_unexported_total 3 (B2-14). It is a
// copy of the seedCorrupt closure in TestTelemetryReportJSON_CorruptRecordsReportStats, which the
// golden needs at file level; the two are to be merged when that file is next edited.
func gldSeedCorrupt(t *testing.T, root string, withCursor bool) {
	t.Helper()
	const corrupt = "{ not json\n\n{\"v\":1,\"event\":\n"
	dir := config.TelemetryDir(root)
	if err := os.MkdirAll(filepath.Join(dir, "steps"), 0o755); err != nil {
		t.Fatalf("mkdir steps: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "steps", "manager.jsonl"), []byte(corrupt), 0o644); err != nil {
		t.Fatalf("write corrupt log: %v", err)
	}
	if withCursor {
		cursor := `{"last_exported_digest":"","exported_total":0,` +
			`"dropped_total":7,"dropped_unexported_total":3,` +
			`"updated_at":"2026-07-27T00:00:00.000Z"}`
		if err := os.WriteFile(filepath.Join(dir, ".cursor-manager"), []byte(cursor), 0o644); err != nil {
			t.Fatalf("write cursor: %v", err)
		}
	}
}

// gldCostRecordsSeeded is how many cost records gldSeedCostStore writes per agent. The read trigger
// runs gate on over this store; it must commit nothing, or report-cost.json would depend on when
// the test ran.
var gldCostRecordsSeeded = map[string]int{"alpha": 12, "bravo": 12, "charlie": 1, "delta": 0}

func gldSeedReportCost(t *testing.T) string {
	t.Helper()
	f, _ := gldSeedCostStore(t)
	for agent, n := range gldCostRecordsSeeded {
		if got := len(f.cost(agent)); got != n {
			t.Fatalf("seed wrote %d cost records for %s, want %d", got, agent, n)
		}
	}
	return f.Root
}

// gldAssertNothingCommitted is report-cost's determinism precondition: after the read, every
// agent's cost file holds exactly the seeded records.
func gldAssertNothingCommitted(t *testing.T, root string) {
	t.Helper()
	for agent, n := range gldCostRecordsSeeded {
		recs, _, err := telemetry.ReadCostEvents(config.TelemetryDir(root), telemetry.Filter{Agent: agent})
		if err != nil {
			t.Fatalf("ReadCostEvents(%s): %v", agent, err)
		}
		if len(recs) != n {
			t.Errorf("after the read %s has %d cost records, want the %d seeded: the read trigger "+
				"committed a scope, so report-cost.json's seed is no longer deterministic", agent, len(recs), n)
		}
	}
}

// TestTelemetryGoldenCoverageIsComplete keeps the two tests above from silently covering less
// than the corpus holds. A golden nobody asserts is a golden that can go stale — which is the
// whole defect class this file addresses, one level up.
func TestTelemetryGoldenCoverageIsComplete(t *testing.T) {
	dir := filepath.Join(moduleRoot(t), "internal", "telemetry", "testdata", goldenDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}

	// Families a test in this file compares against live emitter output. Each name here is asserted
	// by one of the tests above.
	asserted := map[string]bool{
		"status-healthy-all-green.json": true,
		"report-rows.json":              true,
		"usage-ok.json":                 true,
	}

	// Families are DISCOVERED from the corpus, never listed here.
	//
	// A hardcoded family list makes this test say something it does not check: add a golden for a
	// fourth DTO family and a fixed list simply never looks at it, so the corpus grows an
	// emitter-unpinned family while the test that exists to prevent exactly that reports success.
	// The corpus README states the rule this enforces, and a rule enforced by a fixed list is the
	// same false-assurance defect the mirror-header correction in this change is about.
	families := map[string][]string{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		family, _, _ := strings.Cut(e.Name(), "-")
		families[family] = append(families[family], e.Name())
	}
	if len(families) == 0 {
		t.Fatalf("no goldens in %s", dir)
	}

	for family, members := range families {
		covered := false
		for _, m := range members {
			if asserted[m] {
				covered = true
			}
		}
		if !covered {
			t.Errorf("the %q family has %d golden(s) — %v — and no test compares any of them against "+
				"live emitter output. The corpus pins a shape that nothing produces, which reads as "+
				"coverage and is not: a rename in that family leaves every lane green while the "+
				"console parses a payload the CLI stopped emitting. Add an emitter comparison to "+
				"telemetry_goldens_test.go in the same change that adds the golden.",
				family, len(members), members)
		}
	}
}

// gldDuration sets a step_end's recorded duration_ms (the legacy at-close figure).
func gldDuration(ms int) costfxMod { return func(ev *telemetry.StepEvent) { ev.DurationMS = ms } }

// gldCell is one committed cost_cell with a complete rate key: the costfx builder leaves speed,
// tier, geography and the thinking count unset, and a cell without a service tier has no rate.
func gldCell(r *costfxRun, at time.Time, scope, stepID, part, settleID, model, endpoint, session string, tok costfxTokens) telemetry.StepEvent {
	ev := r.cell(at, scope, stepID, part, settleID, tok)
	ev.ReportedModel, ev.Endpoint, ev.SessionID = model, endpoint, session
	ev.Speed, ev.ServiceTier, ev.InferenceGeo = "standard", "standard", "global"
	if model == costfxGraderModel {
		// Haiku 4.5 predates inference_geo; its rate row lists only not_available or absent.
		ev.InferenceGeo = ""
	}
	think := tok.Think
	ev.ThinkTokens = &think
	return ev
}

// gldUnmeasuredThinking drops a cell's thinking count: the transcript did not measure it.
func gldUnmeasuredThinking(ev telemetry.StepEvent) telemetry.StepEvent {
	ev.ThinkTokens = nil
	return ev
}

// gldCommit seeds one scope's cells and the cost_settle that commits them, in that order.
func gldCommit(f *costfxFactory, r *costfxRun, at time.Time, scope, stepID, settleID string, start, end time.Time, reason string, cells ...telemetry.StepEvent) {
	f.t.Helper()
	f.seedCost(cells...)
	f.seedCost(r.settleRec(at, scope, stepID, settleID, start, end, len(cells), reason))
}

// gldSeedCostStore writes the report-cost.json seed and returns the factory and the instant the
// now-relative run was stamped from.
func gldSeedCostStore(t *testing.T) (*costfxFactory, time.Time) {
	t.Helper()
	f := newCostfxFactory(t, "alpha", "bravo", "charlie", "delta")
	t0 := costfxT0
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	m := time.Minute

	// alpha a-1: exact step (own + grading, priced), exact zero run lines, an exact improvement
	// line whose only cell has no rate, and one superseded commit that must not count.
	ra := f.run("alpha", "a-1")
	ra.instanceStart(at(0))
	ra.step(at(1*m), at(11*m), "s1", 1, "sess-a1", gldDuration(600000))
	ra.instanceEnd(at(12*m), "sess-a1")
	ra.improvementEnd(at(15*m), "sess-a1")
	gldCommit(f, ra, at(18*m), telemetry.ScopeStep, "s1", "a1-s1-old", at(1*m), at(11*m), "",
		gldCell(ra, at(18*m), telemetry.ScopeStep, "s1", telemetry.PartOwn, "a1-s1-old", costfxModel, telemetry.EndpointProvider, "sess-a1",
			costfxTokens{In: 7, Out: 7, CacheRead: 7, Think: 7, Requests: 1, Transcripts: 1, ActiveMS: 7}))
	gldCommit(f, ra, at(20*m), telemetry.ScopeBeforeFirstStep, "", "a1-bfs", at(0), at(1*m), "")
	gldCommit(f, ra, at(20*m), telemetry.ScopeStep, "s1", "a1-s1", at(1*m), at(11*m), "",
		gldCell(ra, at(20*m), telemetry.ScopeStep, "s1", telemetry.PartOwn, "a1-s1", costfxModel, telemetry.EndpointProvider, "sess-a1",
			costfxTokens{In: 1000, Out: 100, CacheRead: 10000, CacheCreation: 1000, Think: 40, Requests: 2, Transcripts: 1, ActiveMS: 5000}),
		gldCell(ra, at(20*m), telemetry.ScopeStep, "s1", telemetry.PartGrading, "a1-s1", costfxGraderModel, telemetry.EndpointProvider, "sess-a1-grader",
			costfxTokens{In: 500, Out: 50, Requests: 1, Transcripts: 1, ActiveMS: 1000}),
		// A second grading cell, of another model: alpha's and a-1's grading spans two cells, so
		// their grader_runs is null and the golden pins the web mirror's pointer.
		gldCell(ra, at(20*m), telemetry.ScopeStep, "s1", telemetry.PartGrading, "a1-s1", costfxModel, telemetry.EndpointProvider, "sess-a1-grader",
			costfxTokens{In: 200, Out: 20, Requests: 1, Transcripts: 1, ActiveMS: 600}))
	gldCommit(f, ra, at(20*m), telemetry.ScopeAfterLastStep, "", "a1-als", at(11*m), at(15*m), "")
	gldCommit(f, ra, at(20*m), telemetry.ScopeImprovement, "", "a1-imp", at(12*m), at(15*m), "",
		gldCell(ra, at(20*m), telemetry.ScopeImprovement, "", telemetry.PartOwn, "a1-imp", gldNoRateModel, telemetry.EndpointProvider, "sess-a1",
			costfxTokens{In: 300, Out: 30, Requests: 1, Transcripts: 1, ActiveMS: 2000}))

	// A nested session two agents had equal evidence for, settled into alpha's stream with scope
	// unattributed: one unattributed[] entry, in the totals and in no agent's figures.
	ru := f.run("alpha", "")
	tie := gldCell(ru, at(20*m), telemetry.ScopeUnattributed, "", telemetry.PartNested, "wt-1-tie", costfxGraderModel, telemetry.EndpointProvider, "sess-tie",
		costfxTokens{In: 40, Out: 4, Requests: 1, Transcripts: 1, ActiveMS: 400})
	tieSettle := ru.settleRec(at(20*m), telemetry.ScopeUnattributed, "", "wt-1-tie", at(3*m), at(4*m), 1, "")
	for _, ev := range []*telemetry.StepEvent{&tie, &tieSettle} {
		ev.InstanceID, ev.WorktreeID, ev.SessionID, ev.Formula = "", "wt-1", "sess-tie", ""
	}
	f.seedCost(tie, tieSettle)

	// bravo: three chained runs, each ending where the next begins. b-1 partial, b-2 unverified
	// through a gateway, b-3 unmeasured with no cell.
	h := time.Hour
	rb1 := f.run("bravo", "b-1")
	rb1.instanceStart(at(h))
	rb1.step(at(h+1*m), at(h+11*m), "s2", 1, "sess-b1", gldDuration(600000))
	rb1.instanceEnd(at(h+12*m), "sess-b1")
	rb2 := f.run("bravo", "b-2")
	rb2.Endpoint = telemetry.EndpointGateway
	rb2.instanceStart(at(h + 12*m))
	rb2.sessionStart(at(h+12*m), "sess-b2")
	rb2.step(at(h+13*m), at(h+23*m), "s3", 1, "sess-b2", gldDuration(600000))
	rb2.instanceEnd(at(h+24*m), "sess-b2")
	rb3 := f.run("bravo", "b-3")
	rb3.instanceStart(at(h + 24*m))
	rb3.step(at(h+25*m), at(h+35*m), "s4", 1, "sess-b3", gldDuration(600000))
	rb3.instanceEnd(at(h+36*m), "sess-b3")
	c := at(h + 40*m)
	gldCommit(f, rb1, c, telemetry.ScopeBeforeFirstStep, "", "b1-bfs", at(h), at(h+1*m), "")
	gldCommit(f, rb1, c, telemetry.ScopeStep, "s2", "b1-s2", at(h+1*m), at(h+11*m), telemetry.CostReasonOpenedBeforeRecording,
		gldCell(rb1, c, telemetry.ScopeStep, "s2", telemetry.PartOwn, "b1-s2", costfxModel, telemetry.EndpointProvider, "sess-b1",
			costfxTokens{In: 2000, Out: 200, CacheCreation: 1000, CacheCreation1h: 1000, Think: 80, Requests: 1, Transcripts: 1, ActiveMS: 3000}),
		// A grader whose thinking the transcript did not measure: every figure it enters carries
		// think_tokens null, never 0, so the golden pins the web mirror's pointer.
		gldUnmeasuredThinking(gldCell(rb1, c, telemetry.ScopeStep, "s2", telemetry.PartGrading, "b1-s2", costfxGraderModel, telemetry.EndpointProvider, "sess-b1-grader",
			costfxTokens{In: 300, Out: 30, Requests: 1, Transcripts: 1, ActiveMS: 800})))
	gldCommit(f, rb1, c, telemetry.ScopeAfterLastStep, "", "b1-als", at(h+11*m), at(h+12*m), "")
	gldCommit(f, rb2, c, telemetry.ScopeBeforeFirstStep, "", "b2-bfs", at(h+12*m), at(h+13*m), "")
	gldCommit(f, rb2, c, telemetry.ScopeStep, "s3", "b2-s3", at(h+13*m), at(h+23*m), telemetry.CostReasonForcedHorizon,
		gldCell(rb2, c, telemetry.ScopeStep, "s3", telemetry.PartOwn, "b2-s3", costfxModel, telemetry.EndpointGateway, "sess-b2",
			costfxTokens{In: 400, Out: 40, CacheRead: 4000, Think: 10, Requests: 1, Transcripts: 1, ActiveMS: 1500}))
	gldCommit(f, rb2, c, telemetry.ScopeAfterLastStep, "", "b2-als", at(h+23*m), at(h+24*m), "")
	gldCommit(f, rb3, c, telemetry.ScopeBeforeFirstStep, "", "b3-bfs", at(h+24*m), at(h+25*m), "")
	gldCommit(f, rb3, c, telemetry.ScopeStep, "s4", "b3-s4", at(h+25*m), at(h+35*m), telemetry.CostReasonTranscriptExpired)
	gldCommit(f, rb3, c, telemetry.ScopeAfterLastStep, "", "b3-als", at(h+35*m), at(h+36*m), "")

	// charlie: c-1 written by a pre-upgrade binary (no cost_rule anywhere), then c-2, whose only
	// step is still open.
	rc1 := f.run("charlie", "c-1")
	rc1.Legacy = true
	rc1.instanceStart(at(2 * h))
	rc1.step(at(2*h+1*m), at(2*h+11*m), "s5", 1, "sess-c1", gldDuration(600000))
	rc1.instanceEnd(at(2*h+12*m), "sess-c1")
	rc2 := f.run("charlie", "c-2")
	rc2.instanceStart(at(2*h + 12*m))
	rc2.stepStart(at(2*h+13*m), "s6", 1, "sess-c2")
	gldCommit(f, rc2, at(2*h+20*m), telemetry.ScopeBeforeFirstStep, "", "c2-bfs", at(2*h+12*m), at(2*h+13*m), "")

	// delta d-1: closed moments ago, inside the grading allowance, so it is settling: nothing is
	// committed and its figure is the in-memory pass over one pane request.
	now := time.Now().UTC().Truncate(time.Millisecond)
	rd := f.run("delta", "d-1")
	rd.step(now.Add(-90*time.Second), now.Add(-30*time.Second), "s7", 1, "sess-d1", gldDuration(60000))
	think := int64(20)
	f.pane("delta", "sess-d1", now.Add(-65*time.Second),
		costfxPrompt(now.Add(-80*time.Second), "go"),
		costfxAsst("msg-d1", now.Add(-70*time.Second), costfxModel, "end_turn",
			costfxUsage{In: 600, Out: 60, CacheRead: 6000, Think: &think}),
		costfxHostEnd())
	return f, now
}

// gldSeedReportRequests is the report-requests.json seed: one finished run of alpha whose step's
// pane holds two requests and a sub-agent request, settled at a fixed instant so every scope is
// committed and the payload carries no clock reading; the gate is then off, so the read is pure.
// --requests lists the three requests, computed on read from the transcripts.
func gldSeedReportRequests(t *testing.T) string {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	s, m := time.Second, time.Minute
	r := f.run("alpha", "r-1")
	r.instanceStart(at(0))
	r.sessionStart(at(1*s), "sess-r1")
	r.step(at(10*s), at(10*m), "s1", 1, "sess-r1", gldDuration(590000))
	r.instanceEnd(at(11*m), "sess-r1")
	think := int64(30)
	f.pane("alpha", "sess-r1", at(5*m),
		costfxPrompt(at(11*s), "go"),
		costfxAsst("msg-1", at(1*m), costfxModel, "end_turn", costfxUsage{In: 1000, Out: 100, CacheRead: 5000, CW5m: 200, Think: &think}),
		costfxAsst("msg-2", at(3*m), costfxGraderModel, "end_turn", costfxU(300, 30, 0, 0, 100)),
		costfxHostEnd())
	f.sub("alpha", "sess-r1", "a1", at(2*m+s),
		costfxPrompt(at(90*s), "sub task"),
		costfxAsst("msg-sub", at(2*m), costfxModel, "end_turn", costfxU(400, 40, 0, 0, 0)))
	f.settle("alpha", at(10*m+costGradingAllowance+m))
	if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
		t.Fatalf("gate off: %v", err)
	}
	return f.Root
}

// gldNoRateModel is a reported model id the compiled rate table does not list.
const gldNoRateModel = "no-rate-model"
