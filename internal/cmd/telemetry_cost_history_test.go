//go:build !integration

package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// Check 4 of #780 Phase 3: history reads. The pre-upgrade store and its "before" files are the
// committed fixture of RL-108 (internal/telemetry/testdata/pre-upgrade-store/README.md says how
// they were produced by the deff10ee binary). The read trigger is RL-82; the retention block is RL-110.

const hstPreUpgradeFormula = "pre-upgrade"

// hstPreUpgradeDir is the committed fixture directory. It is resolved through moduleRoot, so call it
// before any t.Chdir.
func hstPreUpgradeDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(moduleRoot(t), "internal", "telemetry", "testdata", "pre-upgrade-store")
}

// hstReadFixture reads one file of the fixture directory.
func hstReadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(hstPreUpgradeDir(t), name))
	if err != nil {
		t.Fatalf("read pre-upgrade fixture %s: %v", name, err)
	}
	return raw
}

// hstPreUpgradeFactory copies the fixture's step files into a fresh factory whose agents.json lists
// the fixture's two agents, points CLAUDE_CONFIG_DIR at an empty temp dir (RL-10), and chdirs into
// it. The gate stays off, as it was when the deff10ee binary produced the "before" files.
func hstPreUpgradeFactory(t *testing.T) string {
	t.Helper()
	src := filepath.Join(hstPreUpgradeDir(t), "steps")
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read pre-upgrade fixture steps: %v", err)
	}
	root := costfxRealTempDir(t)
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.FactoryConfigPath(root),
		[]byte(`{"type":"factory","version":1,"name":"preupgrade"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestAgentsConfig(t, root, `{"agents":{"alpha":{"type":"autonomous","description":"pre-upgrade fixture agent"},`+
		`"beta":{"type":"autonomous","description":"pre-upgrade fixture agent"}}}`)
	dst := filepath.Join(config.TelemetryDir(root), "steps")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	copied := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".jsonl" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		copied++
	}
	if copied != 2 {
		t.Fatalf("pre-upgrade fixture has %d step files, want 2 (alpha, beta)", copied)
	}
	t.Setenv(claudeConfigDirEnv, t.TempDir())
	t.Chdir(root)
	return root
}

// hstJSONKind names a JSON value's type, for the compare-by-type-only paths.
func hstJSONKind(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return "missing"
	}
	switch b[0] {
	case 'n':
		return "null"
	case 't', 'f':
		return "bool"
	case '"':
		return "string"
	case '[':
		return "array"
	case '{':
		return "object"
	default:
		return "number"
	}
}

func hstCompact(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "<invalid JSON: " + err.Error() + ">"
	}
	return buf.String()
}

// hstCompareJSONSubset checks that every key the golden holds, at every depth, is present in the
// emitted document with equal compacted bytes. Extra emitted keys are allowed at every depth (the
// new keys of Phase 3). Arrays must have equal length and are compared element by element, so row
// count and order are pinned. A path in typeOnly (for example "rows[7].duration_ms") is compared by
// JSON type only, for clock-derived values (RL-108). It returns one line per mismatch.
func hstCompareJSONSubset(path string, golden, emitted json.RawMessage, typeOnly map[string]bool) []string {
	gk, ek := hstJSONKind(golden), hstJSONKind(emitted)
	if typeOnly[path] {
		if gk != ek {
			return []string{fmt.Sprintf("%s: type %s, golden type %s", path, ek, gk)}
		}
		return nil
	}
	switch gk {
	case "object":
		if ek != "object" {
			return []string{fmt.Sprintf("%s: emitted %s, golden is an object", path, ek)}
		}
		var g, e map[string]json.RawMessage
		if err := json.Unmarshal(golden, &g); err != nil {
			return []string{fmt.Sprintf("%s: golden: %v", path, err)}
		}
		if err := json.Unmarshal(emitted, &e); err != nil {
			return []string{fmt.Sprintf("%s: emitted: %v", path, err)}
		}
		keys := make([]string, 0, len(g))
		for k := range g {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			child := k
			if path != "" {
				child = path + "." + k
			}
			ev, ok := e[k]
			if !ok {
				out = append(out, fmt.Sprintf("%s: golden key is not emitted", child))
				continue
			}
			out = append(out, hstCompareJSONSubset(child, g[k], ev, typeOnly)...)
		}
		return out
	case "array":
		if ek != "array" {
			return []string{fmt.Sprintf("%s: emitted %s, golden is an array", path, ek)}
		}
		var g, e []json.RawMessage
		if err := json.Unmarshal(golden, &g); err != nil {
			return []string{fmt.Sprintf("%s: golden: %v", path, err)}
		}
		if err := json.Unmarshal(emitted, &e); err != nil {
			return []string{fmt.Sprintf("%s: emitted: %v", path, err)}
		}
		if len(g) != len(e) {
			return []string{fmt.Sprintf("%s: %d elements emitted, golden has %d", path, len(e), len(g))}
		}
		var out []string
		for i := range g {
			out = append(out, hstCompareJSONSubset(fmt.Sprintf("%s[%d]", path, i), g[i], e[i], typeOnly)...)
		}
		return out
	default:
		if a, b := hstCompact(golden), hstCompact(emitted); a != b {
			return []string{fmt.Sprintf("%s: emitted %s, golden %s", path, b, a)}
		}
		return nil
	}
}

func hstReportMismatches(t *testing.T, what string, diffs []string) {
	t.Helper()
	for i, d := range diffs {
		if i == 40 {
			t.Errorf("%s: ... and %d more mismatches", what, len(diffs)-i)
			return
		}
		t.Errorf("%s: %s", what, d)
	}
}

// hstObject decodes a JSON object, failing the test if it is not one.
func hstObject(t *testing.T, what string, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		t.Fatalf("%s is not a JSON object (%v): %.400s", what, err, raw)
	}
	return m
}

func hstList(t *testing.T, what string, raw json.RawMessage) []json.RawMessage {
	t.Helper()
	var l []json.RawMessage
	if err := json.Unmarshal(raw, &l); err != nil || l == nil {
		t.Fatalf("%s is not a JSON array (%v): %.400s", what, err, raw)
	}
	return l
}

func hstString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

func hstKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// hstRunJSON runs one telemetry subcommand with --json and the given extra flags, and decodes the
// top level. It fails the test on a non-nil error or an "error" state.
func hstRunJSON(t *testing.T, verb string, flags ...string) (string, map[string]json.RawMessage) {
	t.Helper()
	enableTelemetryJSON(t)
	for i := 0; i+1 < len(flags); i += 2 {
		if err := telemetryCmd.Flags().Set(flags[i], flags[i+1]); err != nil {
			t.Fatalf("set --%s: %v", flags[i], err)
		}
	}
	out, err := runTelemetryJSON(t, verb)
	if err != nil {
		t.Fatalf("%s --json returned %v, want nil (the JSON surface exits 0)", verb, err)
	}
	top := hstObject(t, verb+" --json", json.RawMessage(strings.TrimSpace(out)))
	if st := hstString(top["state"]); st == "error" {
		t.Fatalf("%s --json state = error: %s", verb, out)
	}
	return strings.TrimSpace(out), top
}

// TestReportOverPreUpgradeStore: over a copy of a pre-upgrade store, every key the deff10ee binary
// emitted keeps its bytes, and every row reads before_upgrade with no figure (DD:939, RL-108).
func TestReportOverPreUpgradeStore(t *testing.T) {
	golden := hstReadFixture(t, "report-before.json")
	hstPreUpgradeFactory(t)
	out, top := hstRunJSON(t, "report")

	goldenTop := hstObject(t, "report-before.json", golden)
	goldenRows := hstList(t, "report-before.json rows", goldenTop["rows"])
	typeOnly := map[string]bool{}
	for i, r := range goldenRows {
		if hstString(hstObject(t, "golden row", r)["status"]) == "open" {
			// An open row's duration is elapsed-so-far: clock-derived (RL-108).
			typeOnly[fmt.Sprintf("rows[%d].duration_ms", i)] = true
		}
	}
	if len(typeOnly) == 0 {
		t.Fatal("the pre-upgrade golden holds no open row; the fixture lost its open step")
	}

	t.Run("the subset comparator is not vacuous", func(t *testing.T) {
		g := json.RawMessage(`{"a":1,"rows":[{"k":"x","d":5},{"k":"y"}]}`)
		for _, c := range []struct {
			emitted string
			want    int
		}{
			{`{"a":1,"rows":[{"k":"x","d":5,"new":0},{"k":"y"}],"extra":true}`, 0},
			{`{"a":2,"rows":[{"k":"x","d":5},{"k":"y"}]}`, 1},
			{`{"rows":[{"k":"x","d":5},{"k":"y"}]}`, 1},
			{`{"a":1,"rows":[{"k":"y"},{"k":"x","d":5}]}`, 3},
			{`{"a":1,"rows":[{"k":"x","d":5}]}`, 1},
			{`{"a":1,"rows":[{"k":"x","d":9},{"k":"y"}]}`, 1},
		} {
			if got := hstCompareJSONSubset("", g, json.RawMessage(c.emitted), nil); len(got) != c.want {
				t.Errorf("subset(%s) = %d mismatches %v, want %d", c.emitted, len(got), got, c.want)
			}
		}
		if got := hstCompareJSONSubset("", g, json.RawMessage(`{"a":1,"rows":[{"k":"x","d":9},{"k":"y"}]}`),
			map[string]bool{"rows[0].d": true}); len(got) != 0 {
			t.Errorf("a type-only path compared bytes: %v", got)
		}
		if got := hstCompareJSONSubset("", g, json.RawMessage(`{"a":1,"rows":[{"k":"x","d":"9"},{"k":"y"}]}`),
			map[string]bool{"rows[0].d": true}); len(got) != 1 {
			t.Errorf("a type-only path accepted a changed type: %v", got)
		}
	})

	t.Run("every pre-existing key keeps its bytes", func(t *testing.T) {
		hstReportMismatches(t, "report over the pre-upgrade store",
			hstCompareJSONSubset("", golden, json.RawMessage(out), typeOnly))
	})

	t.Run("every row reads before_upgrade with no figure", func(t *testing.T) {
		rows := hstList(t, "rows", top["rows"])
		if len(rows) != len(goldenRows) {
			t.Fatalf("%d rows, the deff10ee binary emitted %d", len(rows), len(goldenRows))
		}
		for i, raw := range rows {
			row := hstObject(t, "row", raw)
			costRaw, ok := row["cost"]
			if !ok {
				t.Errorf("rows[%d] (%s) has no cost key", i, hstString(row["step"]))
				continue
			}
			cost := hstObject(t, fmt.Sprintf("rows[%d].cost", i), costRaw)
			if st := hstString(cost["state"]); st != "before_upgrade" {
				t.Errorf("rows[%d].cost.state = %q, want before_upgrade (no cost_rule anywhere in the store)", i, st)
			}
			if k := hstJSONKind(cost["total"]); k != "null" {
				t.Errorf("rows[%d].cost.total is %s, want null: a pre-upgrade step has no figure", i, k)
			}
			if p := hstCompact(cost["parts"]); p != "[]" {
				t.Errorf("rows[%d].cost.parts = %s, want [] (Z-2)", i, p)
			}
		}
	})

	t.Run("coverage counts the steps recorded before the upgrade", func(t *testing.T) {
		covRaw, ok := top["coverage"]
		if !ok {
			t.Fatalf("report has no coverage key; top-level keys %v", hstKeys(top))
		}
		cov := hstObject(t, "coverage", covRaw)
		var n int
		if err := json.Unmarshal(cov["before_upgrade_steps"], &n); err != nil {
			t.Fatalf("coverage.before_upgrade_steps = %s: %v", cov["before_upgrade_steps"], err)
		}
		// Step rows only: the improvement row is a run
		// line's, so it is not a step recorded before the upgrade.
		want := 0
		for _, r := range goldenRows {
			if hstString(hstObject(t, "golden row", r)["step"]) != improvementStepLabel {
				want++
			}
		}
		if n != want {
			t.Errorf("coverage.before_upgrade_steps = %d, want %d (every step row of the store)", n, want)
		}
	})
}

// hstFixReadClock fixes telemetryReadClock (RL-109) for the test.
func hstFixReadClock(t *testing.T, at time.Time) {
	t.Helper()
	prev := telemetryReadClock
	telemetryReadClock = func() time.Time { return at }
	t.Cleanup(func() { telemetryReadClock = prev })
}

// TestDecisionsOverPreUpgradeStore: band and compare over the pre-upgrade store keep every byte the
// deff10ee binary emitted and add only basis and read_at (K10, RL-108); the
// admission's digest over pre-upgrade history is the one the records build (AC-KR-10 (ii), DD:65).
func TestDecisionsOverPreUpgradeStore(t *testing.T) {
	var golden struct {
		Band    json.RawMessage `json:"band"`
		Compare json.RawMessage `json:"compare"`
	}
	if err := json.Unmarshal(hstReadFixture(t, "decisions-before.json"), &golden); err != nil {
		t.Fatalf("decisions-before.json: %v", err)
	}
	if golden.Band == nil || golden.Compare == nil {
		t.Fatal("decisions-before.json lacks band or compare")
	}
	steps := filepath.Join(hstPreUpgradeDir(t), "steps")
	root := hstPreUpgradeFactory(t)
	readAt := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	hstFixReadClock(t, readAt)

	// The before files were produced after a rebuild; so is this read.
	resetReportFlags(t)
	if _, err := runTelemetryJSON(t, "rebuild"); err != nil {
		t.Fatalf("telemetry rebuild: %v", err)
	}

	// The compare nomination is the one the before file records (RL-108 provenance).
	gc := hstObject(t, "golden compare", golden.Compare)
	var before, after []string
	for _, r := range hstList(t, "golden compare runs", gc["runs"]) {
		row := hstObject(t, "golden compare run", r)
		switch hstString(row["arm"]) {
		case "before":
			before = append(before, hstString(row["instance_id"]))
		case "after":
			after = append(after, hstString(row["instance_id"]))
		}
	}
	if len(before) == 0 || len(after) == 0 {
		t.Fatalf("golden compare names no runs per arm: before %v after %v", before, after)
	}

	cases := []struct {
		verb   string
		golden json.RawMessage
		flags  []string
	}{
		{"band", golden.Band, nil},
		{"compare", golden.Compare, []string{
			"formula", hstString(gc["formula"]), "surface", hstString(gc["surface"]),
			"before", strings.Join(before, ","), "after", strings.Join(after, ","),
		}},
	}
	for _, c := range cases {
		t.Run(c.verb, func(t *testing.T) {
			out, top := hstRunJSON(t, c.verb, c.flags...)
			hstReportMismatches(t, c.verb+" over the pre-upgrade store",
				hstCompareJSONSubset("", c.golden, json.RawMessage(out), nil))

			g := hstObject(t, "golden "+c.verb, c.golden)
			var extra []string
			for k := range top {
				if _, ok := g[k]; !ok {
					extra = append(extra, k)
				}
			}
			sort.Strings(extra)
			if got := strings.Join(extra, ","); got != "basis,read_at" {
				t.Errorf("%s top-level keys beyond deff10ee's = [%s], want exactly [basis,read_at] (K10)", c.verb, got)
			}
			if b := hstString(top["basis"]); b != telemetryDecisionBasis {
				t.Errorf("%s basis = %q, want telemetryDecisionBasis %q", c.verb, b, telemetryDecisionBasis)
			}
			if ra, want := hstString(top["read_at"]), readAt.Format(telemetry.TimestampLayout); ra != want {
				t.Errorf("%s read_at = %q, want %q (telemetryReadClock, RL-109)", c.verb, ra, want)
			}
		})
	}

	t.Run("admission reads the digest pre-upgrade history builds", func(t *testing.T) {
		const label, model = "draft", "claude-opus-4-7"
		want := 0
		for _, name := range []string{"alpha.jsonl", "beta.jsonl"} {
			raw, err := os.ReadFile(filepath.Join(steps, name))
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range bytes.Split(raw, []byte("\n")) {
				var ev telemetry.StepEvent
				if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &ev) != nil {
					continue
				}
				if ev.Event == telemetry.EventStepEnd && ev.Formula == hstPreUpgradeFormula && ev.StepLabel == label && ev.Model == model {
					want++
				}
			}
		}
		if want == 0 {
			t.Fatalf("the fixture has no step_end for (%s, %s, %s)", hstPreUpgradeFormula, label, model)
		}
		got := learnedFor(context.Background(), root, hstPreUpgradeFormula, label, model)
		if !got.found {
			t.Fatalf("learnedFor(%s, %s, %s) found nothing after a rebuild over pre-upgrade history", hstPreUpgradeFormula, label, model)
		}
		if got.aggregate.Runs != want {
			t.Errorf("learnedFor aggregate.Runs = %d, want %d (the step_ends of that key in the fixture)", got.aggregate.Runs, want)
		}
	})
}

// hstTreeSnapshot maps every regular file under dir (relative path) to its size and sha256. An
// absent dir is an empty map.
func hstTreeSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == dir {
				return filepath.SkipDir
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[rel] = fmt.Sprintf("%d:%x", len(raw), sha256.Sum256(raw))
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	return out
}

func hstSameSnapshot(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// hstSettlesOf counts the cost_settle records committing key in the agent's cost file.
func hstSettlesOf(f *costfxFactory, agent string, key costfxScopeKey) int {
	n := 0
	for _, ev := range f.cost(agent) {
		if ev.Event == telemetry.EventCostSettle && costfxKeyOf(ev) == key {
			n++
		}
	}
	return n
}

// hstRowCost finds the report row of instance inst (one step) and returns its cost object.
func hstRowCost(t *testing.T, top map[string]json.RawMessage, inst string) map[string]json.RawMessage {
	t.Helper()
	for _, raw := range hstList(t, "rows", top["rows"]) {
		row := hstObject(t, "row", raw)
		if hstString(row["instance_id"]) != inst || hstString(row["status"]) == "open" {
			continue
		}
		costRaw, ok := row["cost"]
		if !ok {
			t.Errorf("the row of %s has no cost key; row keys %v", inst, hstKeys(row))
			return nil
		}
		return hstObject(t, "row cost", costRaw)
	}
	t.Errorf("no closed row for instance %s in the report", inst)
	return nil
}

// hstReadTriggerFactory is one settle-ready run (trigFinishedRun: its pane ended, its allowance and
// horizon passed at the real clock the read trigger settles with), chdir'd into.
func hstReadTriggerFactory(t *testing.T) (*costfxFactory, costfxScopeKey) {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	key := trigFinishedRun(f, "alpha", "i0", "sess-i0", trigWallBase())
	t.Chdir(f.Root)
	return f, key
}

var hstReadVerbs = []struct {
	verb  string
	flags []string
}{
	{"report", nil},
	{"band", nil},
	{"compare", []string{"formula", costfxFormula, "surface", "a", "before", "i0", "after", "i-none"}},
}

// TestReadTriggerSettlesOnlyGateOn: report, band and compare settle the final scopes inside their
// filter before building their payloads, gate on only; gate off nothing is appended and the report
// computes the figure in memory (RL-82, DD:338).
func TestReadTriggerSettlesOnlyGateOn(t *testing.T) {
	t.Run("precondition: Phase 2's settle at the real clock commits the scope exact", func(t *testing.T) {
		f, key := hstReadTriggerFactory(t)
		f.settle("alpha", time.Now().UTC())
		s := discCommit(t, f.cost("alpha"), key)
		discExact(t, "the step", s)
		if s.Total.In != 20 || s.Total.Out != 40 || s.Total.Requests != 2 {
			t.Errorf("committed total = in %d out %d requests %d, want 20, 40, 2", s.Total.In, s.Total.Out, s.Total.Requests)
		}
	})

	t.Run("gate off: report computes the figure in memory and appends nothing", func(t *testing.T) {
		f, _ := hstReadTriggerFactory(t)
		if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
			t.Fatal(err)
		}
		before := hstTreeSnapshot(t, f.TelemetryDir)
		_, top := hstRunJSON(t, "report")
		if after := hstTreeSnapshot(t, f.TelemetryDir); !hstSameSnapshot(before, after) {
			t.Errorf("a gate-off report changed the telemetry dir (cost file or cost state): before %v after %v", before, after)
		}
		cost := hstRowCost(t, top, "i0")
		if cost == nil {
			return
		}
		// DD:550 "exact (a final settle is on record)": none is on record with the gate off, so the
		// in-memory figure reads settling (DD:319).
		if st := hstString(cost["state"]); st != "settling" {
			t.Errorf("gate-off row cost.state = %q, want settling (computed in memory, nothing on record)", st)
		}
		total := cost["total"]
		if hstJSONKind(total) != "object" {
			t.Fatalf("gate-off row cost.total is %s, want the in-memory figure", hstJSONKind(total))
		}
		var tok struct {
			In       int64 `json:"in_tokens"`
			Out      int64 `json:"out_tokens"`
			Requests int64 `json:"requests"`
		}
		if err := json.Unmarshal(total, &tok); err != nil {
			t.Fatal(err)
		}
		// trigFinishedRun: two requests of costfxU(10, 20, ...) inside the step.
		if tok.In != 20 || tok.Out != 40 || tok.Requests != 2 {
			t.Errorf("gate-off in-memory total = in %d out %d requests %d, want 20, 40, 2", tok.In, tok.Out, tok.Requests)
		}
	})

	t.Run("gate on: report commits the final scope once, then reads exact, then appends nothing", func(t *testing.T) {
		f, key := hstReadTriggerFactory(t)
		if n := hstSettlesOf(f, "alpha", key); n != 0 {
			t.Fatalf("precondition: %d cost_settle for %+v before any read", n, key)
		}
		hstRunJSON(t, "report")
		if n := hstSettlesOf(f, "alpha", key); n != 1 {
			t.Errorf("after one gate-on report: %d cost_settle for %+v, want 1 (the read trigger)", n, key)
		}
		snap := hstTreeSnapshot(t, filepath.Join(f.TelemetryDir, "cost"))
		_, top := hstRunJSON(t, "report")
		if again := hstTreeSnapshot(t, filepath.Join(f.TelemetryDir, "cost")); !hstSameSnapshot(snap, again) {
			t.Errorf("a second gate-on report changed the cost dir; only final scopes are committed, once: before %v after %v", snap, again)
		}
		if cost := hstRowCost(t, top, "i0"); cost != nil {
			if st := hstString(cost["state"]); st != "exact" {
				t.Errorf("row cost.state after the read trigger committed = %q, want exact", st)
			}
		}
	})

	for _, v := range hstReadVerbs[1:] {
		t.Run(v.verb+" gate on appends nothing", func(t *testing.T) {
			f, _ := hstReadTriggerFactory(t)
			before := hstTreeSnapshot(t, f.TelemetryDir)
			hstRunJSON(t, v.verb, v.flags...)
			if after := hstTreeSnapshot(t, f.TelemetryDir); !hstSameSnapshot(before, after) {
				t.Errorf("a gate-on %s changed the telemetry dir; it reads no cost record, so it settles none: before %v after %v", v.verb, before, after)
			}
		})
		t.Run(v.verb+" gate off appends nothing", func(t *testing.T) {
			f, _ := hstReadTriggerFactory(t)
			if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
				t.Fatal(err)
			}
			before := hstTreeSnapshot(t, f.TelemetryDir)
			hstRunJSON(t, v.verb, v.flags...)
			if after := hstTreeSnapshot(t, f.TelemetryDir); !hstSameSnapshot(before, after) {
				t.Errorf("a gate-off %s changed the telemetry dir (nothing gate-off): before %v after %v", v.verb, before, after)
			}
		})
	}

	t.Run("source: the trigger is not in the builder, and each read function reads the gate at most once", func(t *testing.T) {
		jsonSrc := trigSource(t, "telemetry_json.go")
		if body := functionBody(t, jsonSrc, "func telemetryReportDTO("); strings.Contains(body, "settleAgentCost(") {
			t.Errorf("telemetryReportDTO calls settleAgentCost; RL-82 keeps the committing trigger out of the builder")
		}
		for _, fn := range []struct{ file, decl string }{
			{"telemetry.go", "func runTelemetryReport("},
			{"telemetry_json.go", "func emitTelemetryReportJSON("},
			{"telemetry_band.go", "func runTelemetryBand("},
			{"telemetry_band.go", "func emitTelemetryBandJSON("},
			{"telemetry_compare.go", "func runTelemetryCompare("},
			{"telemetry_compare.go", "func emitTelemetryCompareJSON("},
		} {
			body := functionBody(t, trigSource(t, fn.file), fn.decl)
			if n := strings.Count(body, "telemetryFactoryEnabled("); n > 1 {
				t.Errorf("%s in %s reads the gate %d times, want at most 1 (RL-8)", fn.decl, fn.file, n)
			}
		}
	})
}

// TestReportCoverageCarriesRetention: coverage.retention reports, per agent, what retention deleted
// and the oldest record kept (RL-110). The age leg is a real deletion (the
// Phase 2 recipe); the guard leg is a seeded retention record, because package cmd cannot reach the
// guard without 250 MiB of writes.
func TestReportCoverageCarriesRetention(t *testing.T) {
	t.Run("one entry per agent, figures equal ReadRetention, oldest retained record named", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha", "beta")
		// Gate off, so no read trigger appends a cost record the assertions do not expect.
		if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
			t.Fatal(err)
		}
		t.Chdir(f.Root)
		dir := f.TelemetryDir

		// Age leg (alpha): 3 records 14 months old in g000001, the live file padded past 10 MiB with
		// blank lines, then appends; the first append rotates and deletes the old generation.
		live := filepath.Join(dir, "steps", "alpha.jsonl")
		oldGen := live + ".g000001"
		old := time.Now().UTC().AddDate(0, -14, 0)
		for i := 0; i < 3; i++ {
			if err := telemetry.AppendEvent(dir, telemetry.StepEvent{
				V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd, TS: costfxStamp(old.Add(time.Duration(i) * time.Minute)),
				Agent: "alpha", Formula: costfxFormula, InstanceID: "af-old", StepID: fmt.Sprintf("bd-old-%d", i),
				StepLabel: "step-0", Verb: "done", Status: telemetry.StatusClosed, DurationMS: 60_000,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Rename(live, oldGen); err != nil {
			t.Fatal(err)
		}
		costfxSetMtime(t, oldGen, old.Add(time.Hour))
		if err := os.WriteFile(live, bytes.Repeat([]byte("\n"), 10<<20+1), 0o644); err != nil {
			t.Fatal(err)
		}
		alphaOldest := costfxT0
		for i, ts := range []time.Time{alphaOldest, alphaOldest.Add(time.Minute)} {
			if err := telemetry.AppendEvent(dir, telemetry.StepEvent{
				V: telemetry.SchemaVersion, Event: telemetry.EventSessionStart, TS: costfxStamp(ts),
				Agent: "alpha", InstanceID: "af-pad", SessionID: fmt.Sprintf("sess-pad-%d", i), Verb: "prime",
			}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Stat(oldGen); !os.IsNotExist(err) {
			t.Fatalf("precondition: the 14-month-old generation survived (stat err = %v); the age rule never ran", err)
		}

		// Guard leg (beta): the counts are a seeded retention record; beta keeps one step
		// and one cost record at known instants.
		rb := f.run("beta", "b-1")
		betaStart, betaEnd := costfxT0.Add(time.Hour), costfxT0.Add(time.Hour+5*time.Minute)
		rb.step(betaStart, betaEnd, "st-b", 1, "sess-b")
		betaCostTS := betaEnd.Add(time.Minute)
		f.seedCost(rb.settleRec(betaCostTS, telemetry.ScopeStep, "st-b", "settle-b", betaStart, betaEnd, 0, ""))
		guard := telemetry.RetentionRecord{
			V:     1,
			Steps: telemetry.RetentionCounts{DeletedByGuardRecords: 7, DeletedByGuardGenerations: 1, GuardHits: 2, DeletedUnexportedRecords: 4},
			Cost:  telemetry.RetentionCounts{DeletedByGuardRecords: 5, DeletedByGuardGenerations: 1, GuardHits: 1},
		}
		raw, err := json.Marshal(guard)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "retention"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "retention", "beta.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}

		want := map[string]telemetry.RetentionRecord{}
		for _, a := range []string{"alpha", "beta"} {
			rec, err := telemetry.ReadRetention(dir, a)
			if err != nil {
				t.Fatalf("ReadRetention(%s): %v", a, err)
			}
			want[a] = rec
		}
		if want["alpha"].Steps.DeletedByAgeRecords != 3 {
			t.Fatalf("precondition: ReadRetention(alpha).Steps.DeletedByAgeRecords = %d, want 3", want["alpha"].Steps.DeletedByAgeRecords)
		}

		_, top := hstRunJSON(t, "report")
		covRaw, ok := top["coverage"]
		if !ok {
			t.Fatalf("report has no coverage key; top-level keys %v", hstKeys(top))
		}
		cov := hstObject(t, "coverage", covRaw)
		retRaw, ok := cov["retention"]
		if !ok {
			t.Fatalf("coverage has no retention key; coverage keys %v", hstKeys(cov))
		}
		entries := hstList(t, "coverage.retention", retRaw)
		if len(entries) != 2 {
			t.Fatalf("coverage.retention has %d entries, want 2 (one per agent): %s", len(entries), retRaw)
		}
		oldest := map[string]map[string]*time.Time{
			"alpha": {"steps": &alphaOldest, "cost": nil},
			"beta":  {"steps": &betaStart, "cost": &betaCostTS},
		}
		for i, wantAgent := range []string{"alpha", "beta"} {
			e := hstObject(t, "retention entry", entries[i])
			if got := strings.Join(hstKeys(e), ","); got != "agent,cost,history_expired_scopes,steps" {
				t.Errorf("retention[%d] keys = [%s], want [agent,cost,history_expired_scopes,steps]", i, got)
			}
			if a := hstString(e["agent"]); a != wantAgent {
				t.Errorf("retention[%d].agent = %q, want %q (sorted)", i, a, wantAgent)
				continue
			}
			if h := hstCompact(e["history_expired_scopes"]); h != "0" {
				t.Errorf("retention[%d].history_expired_scopes = %s, want 0", i, h)
			}
			for _, file := range []struct {
				name   string
				counts telemetry.RetentionCounts
				keys   string
			}{
				{"steps", want[wantAgent].Steps, "deleted_by_age_records,deleted_by_guard_records,deleted_unexported_records,guard_hits,oldest_retained_ts"},
				{"cost", want[wantAgent].Cost, "deleted_by_age_records,deleted_by_guard_records,guard_hits,oldest_retained_ts"},
			} {
				what := fmt.Sprintf("retention[%s].%s", wantAgent, file.name)
				sub, ok := e[file.name]
				if !ok {
					t.Errorf("%s is absent", what)
					continue
				}
				m := hstObject(t, what, sub)
				if got := strings.Join(hstKeys(m), ","); got != file.keys {
					t.Errorf("%s keys = [%s], want [%s] (Z-8)", what, got, file.keys)
				}
				figures := map[string]int{
					"deleted_by_age_records":   file.counts.DeletedByAgeRecords,
					"deleted_by_guard_records": file.counts.DeletedByGuardRecords,
					"guard_hits":               file.counts.GuardHits,
				}
				if file.name == "steps" {
					figures["deleted_unexported_records"] = file.counts.DeletedUnexportedRecords
				}
				for k, w := range figures {
					if got := hstCompact(m[k]); got != fmt.Sprint(w) {
						t.Errorf("%s.%s = %s, want %d (telemetry.ReadRetention)", what, k, got, w)
					}
				}
				wantTS := oldest[wantAgent][file.name]
				gotTS := m["oldest_retained_ts"]
				if wantTS == nil {
					if hstJSONKind(gotTS) != "null" {
						t.Errorf("%s.oldest_retained_ts = %s, want null (the file holds no record)", what, gotTS)
					}
					continue
				}
				ts, err := time.Parse(time.RFC3339Nano, hstString(gotTS))
				if err != nil || !ts.Equal(*wantTS) {
					t.Errorf("%s.oldest_retained_ts = %s, want %s (the oldest record still on disk)", what, gotTS, wantTS.Format(telemetry.TimestampLayout))
				}
			}
		}
	})

	t.Run("no agent, no record: retention is []", func(t *testing.T) {
		f := newCostfxFactory(t)
		if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
			t.Fatal(err)
		}
		t.Chdir(f.Root)
		_, top := hstRunJSON(t, "report")
		covRaw, ok := top["coverage"]
		if !ok {
			t.Fatalf("report has no coverage key; top-level keys %v", hstKeys(top))
		}
		if got := hstCompact(hstObject(t, "coverage", covRaw)["retention"]); got != "[]" {
			t.Errorf("coverage.retention = %s, want [] (always present)", got)
		}
	})
}
