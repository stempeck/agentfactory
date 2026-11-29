//go:build !integration

package cmd

// #780 Phase 3, checks 1-3: the report contract (--requests and the instant refusals), the one fold
// over committed cells (parts, breakdowns, durations, active time, unpriced totals) and the five
// filters. The fold tests seed committed cells directly (costfxRun.cell / settleRec through
// costfxFactory.seedCost), so a fold bug cannot hide behind a settle bug, and they compare the
// payload against references built here from what was seeded: costfxFold for scope sums, and
// cstRefFilter, written from the match rules of DD:519-529, for the
// filters. No assertion carries a dollar amount (RL-7): figures are compared with each other,
// with rate_state, with usd's null-ness, or with the production pricer's own rendering.

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// JSON key names the spec leaves open. They live in one
// place so a ruling that names them differently changes one line, never an assertion.
const (
	cstKeyRun          = "instance_id"    // the run key of by_run[] and run_lines[] (rows already use it)
	cstKeyLineScope    = "scope"          // the run-line name of a run_lines[] entry (RL-13's scope values)
	cstKeyAgent        = "agent"          // the key of by_agent[] (RL-96 also puts it on by_run[])
	cstKeyModel        = "reported_model" // the key of by_model[] and models[] (as parts[] and requests[])
	cstKeyStepFormula  = "formula"        // by_step[] key, first half
	cstKeyStepLabel    = "step_label"     // by_step[] key, second half (as rows)
	cstKeyNoRateModels = "no_rate_models"
)

const (
	cstModelO = costfxModel       // priced
	cstModelH = costfxGraderModel // priced (alias of claude-haiku-4-5)
	cstModelX = "no-rate-model"   // no row in the compiled table: no_rate/unknown_model
	cstFxOne  = "fx-one"
	cstFxTwo  = "fx-two"

	cstPromptMarker = "cst-prompt-marker-7f3a9c"
)

func cstAt(d time.Duration) time.Time { return costfxT0.Add(d) }

// ---------------------------------------------------------------------------------------------
// Driving the verb
// ---------------------------------------------------------------------------------------------

// cstSetReportFlags restores every report flag, then sets name/value pairs. A flag the command does
// not register fails the test by name (today: every Phase 3 filter), never a panic. Each flag set
// here is put back to its default at test end, independent of resetReportFlags' list.
func cstSetReportFlags(t *testing.T, pairs ...string) {
	t.Helper()
	if len(pairs)%2 != 0 {
		t.Fatalf("cstSetReportFlags: odd pair list %q", pairs)
	}
	resetReportFlags(t)
	for i := 0; i < len(pairs); i += 2 {
		name, value := pairs[i], pairs[i+1]
		fl := telemetryCmd.Flags().Lookup(name)
		if fl == nil {
			t.Fatalf("af telemetry has no --%s flag (no such flag): the report flag --%s is not registered", name, name)
		}
		def := fl.DefValue
		if err := telemetryCmd.Flags().Set(name, value); err != nil {
			t.Fatalf("set --%s: %v", name, err)
		}
		t.Cleanup(func() { _ = telemetryCmd.Flags().Set(name, def) })
	}
}

// cstReportRaw runs `af telemetry report` with the flags and returns stdout and the command error.
func cstReportRaw(t *testing.T, pairs ...string) (string, error) {
	t.Helper()
	cstSetReportFlags(t, pairs...)
	return runTelemetryJSON(t, "report")
}

// cstReportJSON runs `report --json` with the flags and returns the decoded payload; a non-nil
// error or the error envelope fails the test.
func cstReportJSON(t *testing.T, pairs ...string) map[string]any {
	t.Helper()
	_, p := cstReportOut(t, pairs...)
	return p
}

func cstReportOut(t *testing.T, pairs ...string) (string, map[string]any) {
	t.Helper()
	out, err := cstReportRaw(t, append([]string{"json", "true"}, pairs...)...)
	if err != nil {
		t.Fatalf("report --json %q returned an error (want exit 0): %v", pairs, err)
	}
	p := cstDecode(t, out)
	if s, _ := p["state"].(string); s == telemetryStateError {
		t.Fatalf("report --json %q returned the error envelope: %s", pairs, strings.TrimSpace(out))
	}
	return out, p
}

func cstDecode(t *testing.T, out string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(out)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode report payload %q: %v", out, err)
	}
	return m
}

// ---------------------------------------------------------------------------------------------
// Payload navigation (map[string]any; the new DTO types are the implementation's)
// ---------------------------------------------------------------------------------------------

func cstKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func cstField(t *testing.T, m map[string]any, key, what string) any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("%s has no %q key (keys %v)", what, key, cstKeys(m))
	}
	return v
}

func cstMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T (%v), want an object", what, v, v)
	}
	return m
}

// cstMapOrNil is an object or JSON null (nil).
func cstMapOrNil(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	if v == nil {
		return nil
	}
	return cstMap(t, v, what)
}

func cstArr(t *testing.T, v any, what string) []any {
	t.Helper()
	if v == nil {
		t.Fatalf("%s is null, want an array (slices are never null)", what)
	}
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("%s is %T (%v), want an array", what, v, v)
	}
	return a
}

func cstInt(t *testing.T, v any, what string) int64 {
	t.Helper()
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("%s is %T (%v), want a number", what, v, v)
	}
	i, err := n.Int64()
	if err != nil {
		t.Fatalf("%s = %v, want an integer: %v", what, n, err)
	}
	return i
}

func cstStr(t *testing.T, v any, what string) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("%s is %T (%v), want a string", what, v, v)
	}
	return s
}

func cstExactKeys(t *testing.T, m map[string]any, what string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := cstKeys(m); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s keys = %v, want exactly %v", what, got, want)
	}
}

func cstHasKeys(t *testing.T, m map[string]any, what string, want ...string) {
	t.Helper()
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Errorf("%s has no %q key (keys %v)", what, k, cstKeys(m))
		}
	}
}

func cstObjects(t *testing.T, v any, what string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for i, e := range cstArr(t, v, what) {
		out = append(out, cstMap(t, e, fmt.Sprintf("%s[%d]", what, i)))
	}
	return out
}

func cstStrings(t *testing.T, v any, what string) []string {
	t.Helper()
	var out []string
	for i, e := range cstArr(t, v, what) {
		out = append(out, cstStr(t, e, fmt.Sprintf("%s[%d]", what, i)))
	}
	return out
}

// cstFig is the token figure every cost object and breakdown entry carries.
type cstFig struct{ In, Out, CacheRead, CacheWrite, Requests int64 }

func (a cstFig) plus(b cstFig) cstFig {
	return cstFig{a.In + b.In, a.Out + b.Out, a.CacheRead + b.CacheRead, a.CacheWrite + b.CacheWrite, a.Requests + b.Requests}
}

func cstFigOf(x costfxTokens) cstFig {
	return cstFig{x.In, x.Out, x.CacheRead, x.CacheCreation, x.Requests}
}

func cstFigJSON(t *testing.T, m map[string]any, what string) cstFig {
	t.Helper()
	get := func(k string) int64 { return cstInt(t, cstField(t, m, k, what), what+"."+k) }
	return cstFig{get("in_tokens"), get("out_tokens"), get("cache_read_tokens"), get("cache_write_tokens"), get("requests")}
}

func cstRows(t *testing.T, p map[string]any) []map[string]any {
	t.Helper()
	return cstObjects(t, cstField(t, p, "rows", "report"), "rows")
}

// cstRowKey identifies a row as instance|step_id|kind (step_id null reads as "").
func cstRowKey(t *testing.T, row map[string]any) string {
	t.Helper()
	inst := cstStr(t, cstField(t, row, "instance_id", "row"), "row.instance_id")
	what := "row " + inst
	stepID := ""
	if v := cstField(t, row, "step_id", what); v != nil {
		stepID = cstStr(t, v, what+".step_id")
	}
	kind := cstStr(t, cstField(t, row, "kind", what), what+".kind")
	return inst + "|" + stepID + "|" + kind
}

func cstRowMap(t *testing.T, p map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, row := range cstRows(t, p) {
		out[cstRowKey(t, row)] = row
	}
	return out
}

func cstRow(t *testing.T, p map[string]any, inst, stepID, kind string) map[string]any {
	t.Helper()
	key := inst + "|" + stepID + "|" + kind
	row, ok := cstRowMap(t, p)[key]
	if !ok {
		t.Fatalf("no row %s in the report", key)
	}
	return row
}

func cstCostOf(t *testing.T, obj map[string]any, what string) map[string]any {
	t.Helper()
	return cstMap(t, cstField(t, obj, "cost", what), what+".cost")
}

func cstTotalOf(t *testing.T, costObj map[string]any, what string) map[string]any {
	t.Helper()
	return cstMapOrNil(t, cstField(t, costObj, "total", what), what+".total")
}

// cstEntries indexes a breakdowns family by its key field(s).
func cstEntries(t *testing.T, p map[string]any, family string, keys ...string) map[string]map[string]any {
	t.Helper()
	bd := cstMap(t, cstField(t, p, "breakdowns", "report"), "breakdowns")
	out := map[string]map[string]any{}
	for i, e := range cstObjects(t, cstField(t, bd, family, "breakdowns"), "breakdowns."+family) {
		var parts []string
		for _, k := range keys {
			parts = append(parts, cstStr(t, cstField(t, e, k, fmt.Sprintf("breakdowns.%s[%d]", family, i)), family+"."+k))
		}
		out[strings.Join(parts, "/")] = e
	}
	return out
}

func cstRunLines(t *testing.T, p map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for i, e := range cstObjects(t, cstField(t, p, "run_lines", "report"), "run_lines") {
		what := fmt.Sprintf("run_lines[%d]", i)
		inst := cstStr(t, cstField(t, e, cstKeyRun, what), what+"."+cstKeyRun)
		scope := cstStr(t, cstField(t, e, cstKeyLineScope, what), what+"."+cstKeyLineScope)
		out[inst+"|"+scope] = e
	}
	return out
}

func cstNumOrNull(t *testing.T, m map[string]any, key, what string) (int64, bool) {
	t.Helper()
	v := cstField(t, m, key, what)
	if v == nil {
		return 0, false
	}
	return cstInt(t, v, what+"."+key), true
}

// cstWalk visits every object in a decoded payload.
func cstWalk(v any, path string, visit func(path string, m map[string]any)) {
	switch x := v.(type) {
	case map[string]any:
		visit(path, x)
		for _, k := range cstKeys(x) {
			cstWalk(x[k], path+"."+k, visit)
		}
	case []any:
		for i, e := range x {
			cstWalk(e, fmt.Sprintf("%s[%d]", path, i), visit)
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The seeded world: lifecycle records + committed cells, and the reference built from the same specs
// ---------------------------------------------------------------------------------------------

type cstCell struct {
	Part, Model, Endpoint, Session string
	Tok                            costfxTokens
	NoThink                        bool // the cell carries no ThinkTokens (ThinkingMeasured false)
}

type cstStep struct {
	ID           string
	Seq          int
	Start, End   time.Time
	Reprime      time.Time // a second, later step_start (zero = none)
	DurationMS   int       // the at-close DurationMS on the step_end
	Open         bool      // no step_end and no boundary
	WentOn       bool      // no step_end, and the next step's start (End) closes the committed scope
	BoundaryEnd  bool      // closed by a cost_boundary at End instead of a step_end (status ended)
	LateBoundary bool      // a cost_boundary after the step_end (the step_end wins)
	Reason       string    // the commit's cost_reason
	Cells        []cstCell
	Gap          []cstCell // the between_steps gap that ends at this step's start
}

type cstRun struct {
	Agent, Instance, Formula, Session string
	Legacy                            bool
	// NoEndBoundary leaves out the run-ending boundary at ImpEnd, which would end an unclosed step
	// (status ended). Only an agent's last run may set it: without the boundary a later instance
	// start of the agent ends the run before ImpEnd under a transcript view.
	NoEndBoundary          bool
	Start, InstEnd, ImpEnd time.Time
	Steps                  []cstStep
	BFS, ALS, Imp          []cstCell
}

type cstUnattr struct {
	Agent, Worktree, Session string
	Start, End               time.Time
	Cells                    []cstCell
}

type cstWorld struct {
	f      *costfxFactory
	runs   []cstRun
	unattr []cstUnattr
	n      int64
}

// cell makes one cell with token counts no other cell of the world shares.
func (w *cstWorld) cell(part, model string) cstCell {
	w.n++
	n := w.n
	c := cstCell{Part: part, Model: model, Tok: costfxTokens{
		In: int64(1)<<(n%40) + n, Out: 10 + n, CacheRead: 100 + 3*n, CacheCreation: 20 + 2*n, CacheCreation1h: n,
		Think: 1 + n, Requests: 1 + n%3, Transcripts: 1, ActiveMS: 1000 + 7*n,
	}}
	switch part {
	case telemetry.PartNested:
		c.Session = fmt.Sprintf("nest-%d", n)
	case telemetry.PartGrading:
		c.Session = fmt.Sprintf("grader-%d", n)
	}
	return c
}

func (w *cstWorld) dress(ev *telemetry.StepEvent, c cstCell, runSession string) {
	ev.ReportedModel, ev.ServiceTier = c.Model, "standard"
	if c.Endpoint != "" {
		ev.Endpoint = c.Endpoint
	}
	ev.SessionID = c.Session
	if ev.SessionID == "" {
		ev.SessionID = runSession
	}
	if !c.NoThink {
		ev.ThinkTokens = i64p(c.Tok.Think)
	}
}

func (w *cstWorld) seed(t *testing.T) {
	t.Helper()
	for i := range w.runs {
		w.seedRun(&w.runs[i])
	}
	for _, u := range w.unattr {
		r := w.f.run(u.Agent, "")
		id := "set-unattr-" + u.Worktree + "-" + u.Session
		var evs []telemetry.StepEvent
		for _, c := range u.Cells {
			ev := r.cell(u.Start, telemetry.ScopeUnattributed, "", c.Part, id, c.Tok)
			w.dress(&ev, c, u.Session)
			ev.InstanceID, ev.WorktreeID, ev.SessionID, ev.Formula = "", u.Worktree, u.Session, ""
			evs = append(evs, ev)
		}
		s := r.settleRec(u.End.Add(time.Hour), telemetry.ScopeUnattributed, "", id, u.Start, u.End, len(u.Cells), "")
		s.InstanceID, s.WorktreeID, s.SessionID, s.Formula = "", u.Worktree, u.Session, ""
		w.f.seedCost(append(evs, s)...)
	}
}

func (w *cstWorld) seedRun(rs *cstRun) {
	f := w.f
	r := f.run(rs.Agent, rs.Instance)
	r.Formula, r.Legacy = rs.Formula, rs.Legacy
	r.instanceStart(rs.Start)
	r.sessionStart(rs.Start.Add(time.Second), rs.Session)
	for _, st := range rs.Steps {
		r.stepStart(st.Start, st.ID, st.Seq, rs.Session)
		if !st.Reprime.IsZero() {
			r.stepStart(st.Reprime, st.ID, st.Seq, rs.Session)
		}
		if st.Open || st.BoundaryEnd || st.WentOn {
			continue
		}
		dur := st.DurationMS
		r.stepEnd(st.End, st.ID, st.Seq, rs.Session, func(ev *telemetry.StepEvent) { ev.DurationMS = dur })
	}
	if !rs.InstEnd.IsZero() {
		r.instanceEnd(rs.InstEnd, rs.Session)
	}
	if !rs.ImpEnd.IsZero() {
		r.improvementEnd(rs.ImpEnd, rs.Session)
	}
	if rs.Legacy {
		return
	}

	var evs []telemetry.StepEvent
	commit := func(scope, stepID, label string, seq int, start, end time.Time, cells []cstCell, reason string) {
		id := fmt.Sprintf("set-%s-%s-%s", rs.Instance, scope, stepID)
		for _, c := range cells {
			ev := r.cell(start, scope, stepID, c.Part, id, c.Tok)
			w.dress(&ev, c, rs.Session)
			ev.StepLabel, ev.StepSeq = label, seq
			evs = append(evs, ev)
		}
		s := r.settleRec(end.Add(time.Hour), scope, stepID, id, start, end, len(cells), reason)
		s.StepLabel, s.StepSeq = label, seq
		evs = append(evs, s)
	}
	if len(rs.Steps) > 0 && len(rs.BFS) > 0 {
		commit(telemetry.ScopeBeforeFirstStep, "", "", 0, rs.Start, rs.Steps[0].Start, rs.BFS, "")
	}
	for i, st := range rs.Steps {
		if i > 0 && len(st.Gap) > 0 {
			commit(telemetry.ScopeBetweenSteps, st.ID, "", 0, rs.Steps[i-1].End, st.Start, st.Gap, "")
		}
		if st.Open {
			continue
		}
		label := "label-" + st.ID
		if st.WentOn {
			label = ""
		}
		if st.BoundaryEnd {
			label = ""
			evs = append(evs, r.boundary(st.End, "bead close", telemetry.ScopeStep, st.ID))
		}
		commit(telemetry.ScopeStep, st.ID, label, st.Seq, st.Start, st.End, st.Cells, st.Reason)
		if st.LateBoundary {
			evs = append(evs, r.boundary(st.End.Add(30*time.Second), "bead close", telemetry.ScopeStep, st.ID))
		}
	}
	if !rs.ImpEnd.IsZero() {
		// A run-ending boundary at the improvement close pins the run's end to that instant whatever
		// the transcripts show, so every window below is the one any run-end view derives.
		if !rs.NoEndBoundary {
			evs = append(evs, r.boundary(rs.ImpEnd, "down", "", ""))
		}
		last := rs.Steps[len(rs.Steps)-1]
		if len(rs.ALS) > 0 {
			commit(telemetry.ScopeAfterLastStep, "", "", 0, last.End, rs.ImpEnd, rs.ALS, "")
		}
		if len(rs.Imp) > 0 {
			commit(telemetry.ScopeImprovement, "", "", 0, rs.InstEnd, rs.ImpEnd, rs.Imp, "")
		}
	}
	f.seedCost(evs...)
}

// cstCheckWindows is a fixture guard: every seeded commit's window is the window Phase 2's scope
// derivation gives (with no transcript view and with an all-not-found view), and every owed closed
// scope is committed, so nothing in the world reads "settling" because the fixture drew it wrong.
func cstCheckWindows(t *testing.T, w *cstWorld) {
	t.Helper()
	agents := map[string]bool{}
	for _, r := range w.runs {
		agents[r.Agent] = true
	}
	notFound := costSessionView(func(string) (time.Time, bool, bool) { return time.Time{}, false, false })
	for agent := range agents {
		steps, recs := w.f.steps(agent), w.f.cost(agent)
		commits := costCommitIndex(recs)
		for vi, view := range []costSessionView{nil, notFound} {
			runs, _ := costBuildRuns(steps, recs)
			derived := map[costScopeKey]*costScope{}
			for _, r := range runs {
				costComputeRunEnd(r, runs, time.Now(), view)
				costDeriveScopes(r, time.Time{}, false)
				for _, sc := range r.scopes {
					derived[sc.key()] = sc
				}
			}
			for key, cm := range commits {
				if key.scope == telemetry.ScopeUnattributed {
					continue
				}
				sc := derived[key]
				if sc == nil {
					t.Errorf("fixture (%s, view %d): commit %+v matches no derived scope", agent, vi, key)
					continue
				}
				start, end := "", ""
				if sc.hasStart {
					start = costStamp(sc.start)
				}
				if sc.endKnown {
					end = costStamp(sc.end)
				}
				if cm.rec.ScopeStartTS != start || cm.rec.ScopeEndTS != end {
					t.Errorf("fixture (%s, view %d): %+v committed [%s, %s], derived [%s, %s]",
						agent, vi, key, cm.rec.ScopeStartTS, cm.rec.ScopeEndTS, start, end)
				}
			}
			for key, sc := range derived {
				if sc.owed && sc.endKnown && commits[key] == nil {
					t.Errorf("fixture (%s, view %d): owed closed scope %+v has no commit", agent, vi, key)
				}
			}
		}
	}
}

// cstFinish turns the gate off (the read is then pure: nothing is committed, RL-82), enters the
// factory, and leaves the roster holding only roster (RL-94's removed agent is any agent not in it).
func (w *cstWorld) cstFinish(t *testing.T, roster ...string) {
	t.Helper()
	entries := map[string]map[string]string{}
	for _, a := range roster {
		entries[a] = map[string]string{"type": "autonomous", "description": "costfx agent"}
	}
	raw, err := json.Marshal(map[string]any{"agents": entries})
	if err != nil {
		t.Fatal(err)
	}
	writeTestAgentsConfig(t, w.f.Root, string(raw))
	if err := os.Remove(telemetryGateFile(w.f.Root)); err != nil {
		t.Fatalf("gate off: %v", err)
	}
	t.Chdir(w.f.Root)
}

// cstFoldFixture is the shared seed: three agents (gamma leaves the roster),
// two formulas sharing label-s1, every part, two priced models, an unpriced model and a gateway
// cell, every run line, a re-primed step, a cost_boundary-ended step (whose session a recovery
// entry also names), an open step, a pre-upgrade run, the stored cost reasons and an unattributed line.
func cstFoldFixture(t *testing.T) *cstWorld {
	t.Helper()
	f := newCostfxFactory(t, "alpha", "beta", "gamma")
	w := &cstWorld{f: f}
	O, H, X := cstModelO, cstModelH, cstModelX
	own, sub, nest, grade := telemetry.PartOwn, telemetry.PartSubagent, telemetry.PartNested, telemetry.PartGrading
	c := w.cell
	gateway := func(cl cstCell) cstCell { cl.Endpoint = telemetry.EndpointGateway; return cl }
	noThink := func(cl cstCell) cstCell { cl.NoThink = true; return cl }
	m := time.Minute

	w.runs = []cstRun{
		{Agent: "beta", Instance: "L-1", Formula: cstFxOne, Session: "sl1", Legacy: true, Start: cstAt(-30 * m),
			Steps: []cstStep{{ID: "s1", Seq: 1, Start: cstAt(-29 * m), End: cstAt(-25 * m), DurationMS: 4000}}},
		{Agent: "alpha", Instance: "a-1", Formula: cstFxOne, Session: "sa1", Start: cstAt(0),
			Steps: []cstStep{
				{ID: "s1", Seq: 1, Start: cstAt(1 * m), End: cstAt(5 * m), DurationMS: 1111, LateBoundary: true,
					Cells: []cstCell{c(own, O), c(sub, O), c(nest, H), c(grade, H)}},
				{ID: "s2", Seq: 2, Start: cstAt(6 * m), Reprime: cstAt(7 * m), End: cstAt(10 * m), DurationMS: 4321,
					Cells: []cstCell{c(own, O), c(own, X)}, Gap: []cstCell{c(own, O)}},
			},
			BFS: []cstCell{c(own, O)}, InstEnd: cstAt(11 * m), ImpEnd: cstAt(12 * m),
			ALS: []cstCell{c(own, O)}, Imp: []cstCell{c(own, O)}},
		{Agent: "alpha", Instance: "a-2", Formula: cstFxTwo, Session: "sa2", Start: cstAt(20 * m),
			Steps: []cstStep{
				{ID: "s1", Seq: 1, Start: cstAt(21 * m), End: cstAt(25 * m), DurationMS: 2222,
					Cells: []cstCell{c(own, O), gateway(c(sub, O))}},
				{ID: "s3", Seq: 2, Start: cstAt(26 * m), End: cstAt(30 * m), DurationMS: 3333,
					Reason: telemetry.CostReasonUnverifiedShape, Cells: []cstCell{c(own, X)}, Gap: []cstCell{c(own, O)}},
				{ID: "s4", Seq: 3, Start: cstAt(31 * m), End: cstAt(35 * m), DurationMS: 4444,
					Reason: telemetry.CostReasonOpenedBeforeRecording, Cells: []cstCell{c(own, O), c(nest, H)},
					Gap: []cstCell{c(own, H)}},
			},
			BFS: []cstCell{c(own, O)}, InstEnd: cstAt(36 * m), ImpEnd: cstAt(37 * m),
			ALS: []cstCell{c(own, O)}, Imp: []cstCell{c(own, O), c(own, H)}},
		{Agent: "beta", Instance: "b-1", Formula: cstFxOne, Session: "sb1", Start: cstAt(40 * m),
			Steps: []cstStep{
				{ID: "s1", Seq: 1, Start: cstAt(41 * m), End: cstAt(46 * m), DurationMS: 5555,
					Cells: []cstCell{c(own, O), noThink(c(grade, H))}},
				{ID: "v1.2", Seq: 2, Start: cstAt(47 * m), End: cstAt(50 * m), DurationMS: 6666,
					Reason: telemetry.CostReasonForcedHorizon, Cells: []cstCell{c(own, O)}, Gap: []cstCell{c(own, O)}},
				{ID: "bnd", Seq: 3, Start: cstAt(51 * m), End: cstAt(53 * m), BoundaryEnd: true,
					Cells: []cstCell{c(own, O)}, Gap: []cstCell{c(own, O)}},
			},
			BFS: []cstCell{c(own, O)}, InstEnd: cstAt(55 * m), ImpEnd: cstAt(56 * m),
			ALS: []cstCell{c(own, O)}, Imp: []cstCell{c(own, O)}},
		{Agent: "gamma", Instance: "g-1", Formula: cstFxTwo, Session: "sg1", Start: cstAt(60 * m),
			Steps: []cstStep{
				{ID: "s1", Seq: 1, Start: cstAt(61 * m), End: cstAt(65 * m), DurationMS: 7777,
					Reason: telemetry.CostReasonTranscriptExpired, Cells: []cstCell{c(own, O), c(own, H)}},
			},
			BFS: []cstCell{c(own, O)}, InstEnd: cstAt(66 * m), ImpEnd: cstAt(67 * m),
			ALS: []cstCell{c(own, O)}, Imp: []cstCell{c(own, O)}},
		{Agent: "beta", Instance: "b-2", Formula: cstFxOne, Session: "sb2", Start: cstAt(70 * m),
			Steps: []cstStep{{ID: "s1", Seq: 1, Start: cstAt(71 * m), Open: true}},
			BFS:   []cstCell{c(own, O)}},
	}
	w.unattr = []cstUnattr{{Agent: "alpha", Worktree: "wt-x", Session: "n-tie", Start: cstAt(22 * m), End: cstAt(23 * m),
		Cells: []cstCell{c(nest, H)}}}
	w.seed(t)

	// The ended step's session was also recycled while it was open: ended must win.
	if err := appendRecoveryLog(f.Root, recoveryLogEntry{
		V: recoveryLogVersion, At: recoveryStamp(cstAt(52 * m)), Agent: "beta", Trigger: triggerContextExhaustion,
		ObservedPct: 90, ThresholdPct: 85, SessionID: "sb1", InstanceID: "b-1", ResumedStep: "bnd",
		Attempt: 1, Outcome: outcomeRespawned,
	}); err != nil {
		t.Fatalf("appendRecoveryLog: %v", err)
	}
	cstCheckWindows(t, w)
	w.cstFinish(t, "alpha", "beta")
	return w
}

// ---------------------------------------------------------------------------------------------
// The reference: rows, run lines and figures of the seeded world under a filter
// ---------------------------------------------------------------------------------------------

type cstRefRow struct {
	Agent, Instance, StepID, Kind, Formula, Label string
	End                                           time.Time
	HasEnd, Figure, Legacy, Open, Ended           bool
	Start                                         time.Time
	DurationMS                                    int
	Cells                                         []cstCell
}

type cstRefGap struct {
	End   time.Time
	Cells []cstCell
}

type cstRefLine struct {
	Agent, Instance, Scope string
	Gaps                   []cstRefGap
	// Legacy marks a pre-upgrade run's derived line: listed with no figure, matched
	// on End alone, never by a model (no cells).
	Legacy bool
	End    time.Time
}

func (w *cstWorld) refRows() []cstRefRow {
	var out []cstRefRow
	for _, rs := range w.runs {
		for _, st := range rs.Steps {
			row := cstRefRow{Agent: rs.Agent, Instance: rs.Instance, StepID: st.ID, Kind: "step", Formula: rs.Formula,
				End: st.End, HasEnd: !st.Open, Figure: !rs.Legacy && !st.Open, Legacy: rs.Legacy, Open: st.Open,
				Ended: st.BoundaryEnd, Start: st.Start, DurationMS: st.DurationMS}
			if !st.Open && !st.BoundaryEnd && !st.WentOn {
				row.Label = "label-" + st.ID
			}
			if row.Figure {
				row.Cells = st.Cells
			}
			out = append(out, row)
		}
		if !rs.ImpEnd.IsZero() {
			row := cstRefRow{Agent: rs.Agent, Instance: rs.Instance, Kind: "run_line", Formula: rs.Formula,
				Label: improvementStepLabel, End: rs.ImpEnd, HasEnd: true, Figure: !rs.Legacy, Legacy: rs.Legacy}
			if row.Figure {
				row.Cells = rs.Imp
			}
			out = append(out, row)
		}
	}
	return out
}

func (w *cstWorld) refLines() []cstRefLine {
	var out []cstRefLine
	for _, rs := range w.runs {
		if rs.Legacy {
			out = append(out, w.legacyLines(rs)...)
			continue
		}
		add := func(scope string, gaps []cstRefGap) {
			if len(gaps) > 0 {
				out = append(out, cstRefLine{Agent: rs.Agent, Instance: rs.Instance, Scope: scope, Gaps: gaps})
			}
		}
		if len(rs.Steps) > 0 && len(rs.BFS) > 0 {
			add(telemetry.ScopeBeforeFirstStep, []cstRefGap{{End: rs.Steps[0].Start, Cells: rs.BFS}})
		}
		var gaps []cstRefGap
		for i, st := range rs.Steps {
			if i > 0 && len(st.Gap) > 0 {
				gaps = append(gaps, cstRefGap{End: st.Start, Cells: st.Gap})
			}
		}
		add(telemetry.ScopeBetweenSteps, gaps)
		if !rs.ImpEnd.IsZero() {
			if len(rs.ALS) > 0 {
				add(telemetry.ScopeAfterLastStep, []cstRefGap{{End: rs.ImpEnd, Cells: rs.ALS}})
			}
			if len(rs.Imp) > 0 {
				add(telemetry.ScopeImprovement, []cstRefGap{{End: rs.ImpEnd, Cells: rs.Imp}})
			}
		}
	}
	return out
}

// legacyLines lists the run-line scopes a pre-upgrade run derives (costDeriveScopes, owed false):
// before_first_step ends at the first step's start, between_steps at each later step's start, and
// after_last_step at the run's end (its instance_end, else the agent's next instance start).
func (w *cstWorld) legacyLines(rs cstRun) []cstRefLine {
	if len(rs.Steps) == 0 {
		return nil
	}
	line := func(scope string, end time.Time) cstRefLine {
		return cstRefLine{Agent: rs.Agent, Instance: rs.Instance, Scope: scope, Legacy: true, End: end}
	}
	out := []cstRefLine{line(telemetry.ScopeBeforeFirstStep, rs.Steps[0].Start)}
	if len(rs.Steps) > 1 {
		out = append(out, line(telemetry.ScopeBetweenSteps, rs.Steps[len(rs.Steps)-1].Start))
	}
	end := rs.InstEnd
	if end.IsZero() {
		for _, o := range w.runs {
			if o.Agent == rs.Agent && o.Start.After(rs.Start) && (end.IsZero() || o.Start.Before(end)) {
				end = o.Start
			}
		}
	}
	if !end.IsZero() {
		out = append(out, line(telemetry.ScopeAfterLastStep, end))
	}
	return out
}

func (w *cstWorld) agentOf(inst string) string {
	for _, rs := range w.runs {
		if rs.Instance == inst {
			return rs.Agent
		}
	}
	return ""
}

type cstFilter struct {
	Agent, Instance, Model, Step string
	Since, Until                 time.Time
}

func (f cstFilter) args() []string {
	var out []string
	for _, kv := range [][2]string{{"agent", f.Agent}, {"instance", f.Instance}, {"model", f.Model}, {"step", f.Step}} {
		if kv[1] != "" {
			out = append(out, kv[0], kv[1])
		}
	}
	if !f.Since.IsZero() {
		out = append(out, "since", costfxStamp(f.Since))
	}
	if !f.Until.IsZero() {
		out = append(out, "until", costfxStamp(f.Until))
	}
	return out
}

func (f cstFilter) String() string { return fmt.Sprintf("%q", f.args()) }

// timeOK is DD:528: matched when it closed inside [since, until); an unclosed one matches no range.
func (f cstFilter) timeOK(end time.Time, closed bool) bool {
	if f.Since.IsZero() && f.Until.IsZero() {
		return true
	}
	if !closed {
		return false
	}
	if !f.Since.IsZero() && end.Before(f.Since) {
		return false
	}
	return f.Until.IsZero() || end.Before(f.Until)
}

var cstStepPart = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// cstStepRule is RL-115 restated from the spec: one of the four run-line names, or two parts of the
// instance rule (64 characters at most) joined by exactly one slash.
func cstStepRule(v string) bool {
	switch v {
	case telemetry.ScopeBeforeFirstStep, telemetry.ScopeBetweenSteps, telemetry.ScopeAfterLastStep, telemetry.ScopeImprovement:
		return true
	}
	parts := strings.Split(v, "/")
	if len(parts) != 2 {
		return false
	}
	for _, p := range parts {
		if len(p) > 64 || !cstStepPart.MatchString(p) {
			return false
		}
	}
	return true
}

func cstModelCells(cells []cstCell, model string) []cstCell {
	if model == "" {
		return cells
	}
	var out []cstCell
	for _, c := range cells {
		if c.Model == model {
			out = append(out, c)
		}
	}
	return out
}

func cstCellsFig(cells []cstCell) cstFig {
	var x cstFig
	for _, c := range cells {
		x = x.plus(cstFigOf(c.Tok))
	}
	return x
}

type cstResult struct {
	Rows                     map[string]*cstFig // instance|step_id|kind -> figure (nil: no figure)
	Lines                    map[string]*cstFig // instance|scope -> figure
	Unattr                   int
	UnattrFig                cstFig
	ByAgent, ByModel, ByRun  map[string]cstFig
	AgentActive, ModelActive map[string]int64
	Totals                   *cstFig
}

func newCstResult() cstResult {
	return cstResult{Rows: map[string]*cstFig{}, Lines: map[string]*cstFig{}, ByAgent: map[string]cstFig{},
		ByModel: map[string]cstFig{}, ByRun: map[string]cstFig{}, AgentActive: map[string]int64{}, ModelActive: map[string]int64{}}
}

// cstRefFilter applies the match rules to the seeded description, never to the fold's output:
//   - agent, instance: the run's (unchanged rules); unattributed only with neither;
//   - model: a row or line matches when any of its cells reported the model, and its figures then
//     count only that model's cells; a row with no cells matches no model;
//   - step: exact <formula>/<label stamped at close> for kind step (an unstamped label matches
//     nothing), a run-line name for run lines and the kind run_line row, an invalid
//     value matches nothing and is not refused; unattributed never matches a step;
//   - time: the close instant in [since, until), open rows never, between_steps gap
//     by gap with one entry per run present iff a gap matched;
//   - sums: kind step rows + run_lines (+ unattributed for by_model and totals), never the
//     run_line row; before_upgrade and open rows contribute nothing.
func cstRefFilter(w *cstWorld, f cstFilter) cstResult {
	res := newCstResult()
	stepValid := f.Step == "" || cstStepRule(f.Step)
	var totals cstFig
	matched, contributed := false, false
	contribute := func(agent, inst string, cells []cstCell) {
		contributed = true
		for _, c := range cells {
			fig := cstFigOf(c.Tok)
			res.ByModel[c.Model] = res.ByModel[c.Model].plus(fig)
			res.ModelActive[c.Model] += c.Tok.ActiveMS
			if agent != "" {
				res.ByAgent[agent] = res.ByAgent[agent].plus(fig)
				res.AgentActive[agent] += c.Tok.ActiveMS
				res.ByRun[inst] = res.ByRun[inst].plus(fig)
			}
			totals = totals.plus(fig)
		}
	}
	for _, row := range w.refRows() {
		if (f.Agent != "" && row.Agent != f.Agent) || (f.Instance != "" && row.Instance != f.Instance) {
			continue
		}
		cells := row.Cells
		if f.Model != "" {
			if cells = cstModelCells(cells, f.Model); len(cells) == 0 {
				continue
			}
		}
		if f.Step != "" {
			if !stepValid {
				continue
			}
			if row.Kind == "step" && (row.Label == "" || row.Formula+"/"+row.Label != f.Step) {
				continue
			}
			if row.Kind == "run_line" && f.Step != improvementStepLabel {
				continue
			}
		}
		if !f.timeOK(row.End, row.HasEnd) {
			continue
		}
		key := row.Instance + "|" + row.StepID + "|" + row.Kind
		matched = true
		if !row.Figure {
			res.Rows[key] = nil
			continue
		}
		fig := cstCellsFig(cells)
		res.Rows[key] = &fig
		if row.Kind == "step" {
			contribute(row.Agent, row.Instance, cells)
		}
	}
	for _, line := range w.refLines() {
		if (f.Agent != "" && line.Agent != f.Agent) || (f.Instance != "" && line.Instance != f.Instance) {
			continue
		}
		if f.Step != "" && (!stepValid || f.Step != line.Scope) {
			continue
		}
		if line.Legacy {
			if f.Model == "" && f.timeOK(line.End, true) {
				matched = true
				res.Lines[line.Instance+"|"+line.Scope] = nil
			}
			continue
		}
		var cells []cstCell
		matched := false
		for _, g := range line.Gaps {
			if !f.timeOK(g.End, true) {
				continue
			}
			gc := cstModelCells(g.Cells, f.Model)
			if len(gc) == 0 {
				continue
			}
			matched = true
			cells = append(cells, gc...)
		}
		if !matched {
			continue
		}
		fig := cstCellsFig(cells)
		res.Lines[line.Instance+"|"+line.Scope] = &fig
		contribute(line.Agent, line.Instance, cells)
	}
	if f.Agent == "" && f.Instance == "" && f.Step == "" {
		for _, u := range w.unattr {
			if !f.timeOK(u.End, true) {
				continue
			}
			cells := cstModelCells(u.Cells, f.Model)
			if len(cells) == 0 {
				continue
			}
			res.Unattr++
			res.UnattrFig = res.UnattrFig.plus(cstCellsFig(cells))
			contribute("", "", cells)
		}
	}
	// Nothing matched is exact zeros; matched rows of which none contributes is no figure.
	if matched && !contributed {
		return res
	}
	res.Totals = &totals
	return res
}

// cstObserve reads the same structure out of a payload.
func cstObserve(t *testing.T, p map[string]any) cstResult {
	t.Helper()
	res := newCstResult()
	figOf := func(obj map[string]any, what string) *cstFig {
		total := cstTotalOf(t, cstCostOf(t, obj, what), what+".cost")
		if total == nil {
			return nil
		}
		fig := cstFigJSON(t, total, what+".cost.total")
		return &fig
	}
	for key, row := range cstRowMap(t, p) {
		res.Rows[key] = figOf(row, "row "+key)
	}
	for key, line := range cstRunLines(t, p) {
		res.Lines[key] = figOf(line, "run_lines "+key)
	}
	for i, u := range cstObjects(t, cstField(t, p, "unattributed", "report"), "unattributed") {
		res.Unattr++
		if fig := figOf(u, fmt.Sprintf("unattributed[%d]", i)); fig != nil {
			res.UnattrFig = res.UnattrFig.plus(*fig)
		}
	}
	for k, e := range cstEntries(t, p, "by_agent", cstKeyAgent) {
		res.ByAgent[k] = cstFigJSON(t, e, "by_agent "+k)
		res.AgentActive[k] = cstInt(t, cstField(t, e, "active_ms", "by_agent "+k), "by_agent "+k+".active_ms")
	}
	for k, e := range cstEntries(t, p, "by_model", cstKeyModel) {
		res.ByModel[k] = cstFigJSON(t, e, "by_model "+k)
		res.ModelActive[k] = cstInt(t, cstField(t, e, "active_ms", "by_model "+k), "by_model "+k+".active_ms")
	}
	for k, e := range cstEntries(t, p, "by_run", cstKeyRun) {
		res.ByRun[k] = cstFigJSON(t, e, "by_run "+k)
	}
	totals := cstMap(t, cstField(t, p, "totals", "report"), "totals")
	if tot := cstTotalOf(t, totals, "totals"); tot != nil {
		fig := cstFigJSON(t, tot, "totals.total")
		res.Totals = &fig
	}
	return res
}

// cstDiff lists every difference; breakdown entries compare with an absent entry reading as zero.
func cstDiff(want, got cstResult) []string {
	var out []string
	fig := func(p *cstFig) string {
		if p == nil {
			return "no figure"
		}
		return fmt.Sprintf("%+v", *p)
	}
	same := func(a, b *cstFig) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	cmpSet := func(what string, w, g map[string]*cstFig) {
		for k, wv := range w {
			gv, ok := g[k]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("%s: missing %s", what, k))
			case !same(wv, gv):
				out = append(out, fmt.Sprintf("%s %s: %s, want %s", what, k, fig(gv), fig(wv)))
			}
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				out = append(out, fmt.Sprintf("%s: extra %s", what, k))
			}
		}
	}
	cmpSet("rows", want.Rows, got.Rows)
	cmpSet("run_lines", want.Lines, got.Lines)
	if want.Unattr != got.Unattr || want.UnattrFig != got.UnattrFig {
		out = append(out, fmt.Sprintf("unattributed: %d entries %+v, want %d %+v", got.Unattr, got.UnattrFig, want.Unattr, want.UnattrFig))
	}
	cmpBreak := func(what string, w, g map[string]cstFig) {
		keys := map[string]bool{}
		for k := range w {
			keys[k] = true
		}
		for k := range g {
			keys[k] = true
		}
		for k := range keys {
			if w[k] != g[k] {
				out = append(out, fmt.Sprintf("breakdowns.%s %s: %+v, want %+v", what, k, g[k], w[k]))
			}
		}
	}
	cmpBreak("by_agent", want.ByAgent, got.ByAgent)
	cmpBreak("by_model", want.ByModel, got.ByModel)
	cmpBreak("by_run", want.ByRun, got.ByRun)
	cmpActive := func(what string, w, g map[string]int64) {
		keys := map[string]bool{}
		for k := range w {
			keys[k] = true
		}
		for k := range g {
			keys[k] = true
		}
		for k := range keys {
			if w[k] != g[k] {
				out = append(out, fmt.Sprintf("breakdowns.%s %s active_ms: %d, want %d", what, k, g[k], w[k]))
			}
		}
	}
	cmpActive("by_agent", want.AgentActive, got.AgentActive)
	cmpActive("by_model", want.ModelActive, got.ModelActive)
	if !same(want.Totals, got.Totals) {
		out = append(out, fmt.Sprintf("totals: %s, want %s", fig(got.Totals), fig(want.Totals)))
	}
	sort.Strings(out)
	return out
}

// cstPriced is the production pricer over a set of cells, each priced under the key the seed wrote.
func cstPriced(cells []cstCell) cost.Priced {
	var ps []cost.Priced
	for _, c := range cells {
		ep := c.Endpoint
		if ep == "" {
			ep = telemetry.EndpointProvider
		}
		k := cost.RateKey{Model: c.Model, ServiceTier: "standard", RateDay: costfxT0.Format("2006-01-02"), Endpoint: ep}
		u := cost.Usage{Input: c.Tok.In, Output: c.Tok.Out, CacheRead: c.Tok.CacheRead,
			CacheWrite5m: c.Tok.CacheCreation - c.Tok.CacheCreation1h, CacheWrite1h: c.Tok.CacheCreation1h}
		ps = append(ps, cost.Rates.Price(k, u))
	}
	return cost.Total(ps...)
}

// cstUSD is the six-place decimal the fold must emit for a priced figure (B2-11: FormatUSD's
// rounding without its prefix).
func cstUSD(p cost.Priced) string { return strings.TrimPrefix(cost.FormatUSD(p, 6), "$") }

// cstCheckUSD: a priced figure carries exactly the pricer's six-place sum; any other carries null.
func cstCheckUSD(t *testing.T, obj map[string]any, cells []cstCell, what string) {
	t.Helper()
	want := cstPriced(cells)
	state := cstStr(t, cstField(t, obj, "rate_state", what), what+".rate_state")
	if state != want.State {
		t.Errorf("%s rate_state = %q, want %q", what, state, want.State)
	}
	usd := cstField(t, obj, "usd", what)
	if want.State != telemetry.RateStatePriced {
		if usd != nil {
			t.Errorf("%s usd = %v, want null (rate_state %s: never a partial sum)", what, usd, want.State)
		}
		return
	}
	if got, ok := usd.(string); !ok || got != cstUSD(want) {
		t.Errorf("%s usd = %v, want the pricer's own six-place rendering of the same cells", what, usd)
	}
}

// ---------------------------------------------------------------------------------------------
// The E2E world for --requests (transcripts + settle)
// ---------------------------------------------------------------------------------------------

type cstReqWorld struct {
	f              *costfxFactory
	uA1, uA2, uSub costfxUsage
}

// cstRequestsWorld: alpha's inst-1 (costfx-formula) with two pane requests and one sub-agent
// request in its one step; beta's inst-2 (another formula) with one pane request. Both settled.
func cstRequestsWorld(t *testing.T) *cstReqWorld {
	t.Helper()
	f := newCostfxFactory(t, "alpha", "beta")
	e := setlAt(10 * time.Minute)
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
	w := &cstReqWorld{f: f, uA1: discU(1), uA2: discU(2), uSub: discU(3)}
	f.pane("alpha", "s1", setlAt(5*time.Minute),
		costfxPrompt(setlAt(11*time.Second), "go "+cstPromptMarker),
		discAsst("m-1", setlAt(time.Minute), "end_turn", w.uA1),
		discAsst("m-2", setlAt(3*time.Minute), "end_turn", w.uA2),
		costfxHostEnd())
	f.sub("alpha", "s1", "a1", setlAt(2*time.Minute+time.Second),
		costfxPrompt(setlAt(90*time.Second), "sub task"),
		discAsst("m-sub", setlAt(2*time.Minute), "end_turn", w.uSub))

	rb := f.run("beta", "inst-2")
	rb.Formula = "costfx-other"
	rb.instanceStart(costfxT0)
	rb.sessionStart(costfxT0.Add(time.Second), "t1")
	rb.step(setlAt(10*time.Second), e, "st-1", 1, "t1")
	f.pane("beta", "t1", setlAt(5*time.Minute),
		costfxPrompt(setlAt(11*time.Second), "beta go"),
		discAsst("m-beta-1", setlAt(time.Minute), "end_turn", discU(4)),
		costfxHostEnd())

	now := e.Add(costGradingAllowance + time.Minute)
	f.settle("alpha", now)
	f.settle("beta", now)
	s := discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1"))
	discExact(t, "fixture: alpha's step", s)
	discWant(t, "fixture: alpha's own part", s.ByPart[telemetry.PartOwn], discTok(w.uA1, w.uA2))
	discWant(t, "fixture: alpha's subagent part", s.ByPart[telemetry.PartSubagent], discTok(w.uSub))
	t.Chdir(f.Root)
	return w
}

func cstRequestRows(t *testing.T, p map[string]any) []map[string]any {
	t.Helper()
	return cstObjects(t, cstField(t, p, "requests", "report"), "requests")
}

func cstAssertEnvelope(t *testing.T, out string, err error, what string, hidden ...string) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: --json returned an error (want exit 0 and the error state): %v", what, err)
	}
	m := cstDecode(t, out)
	cstExactKeys(t, m, what+" payload", "v", "state", "error")
	if s, _ := m["state"].(string); s != telemetryStateError {
		t.Errorf("%s: state = %v, want %q", what, m["state"], telemetryStateError)
	}
	msg, _ := m["error"].(string)
	for _, h := range hidden {
		// The decoded message too: json.Marshal escapes < and >, so the raw bytes can hide an echo.
		if strings.Contains(out, h) || strings.Contains(msg, h) {
			t.Errorf("%s: the error payload echoes the rejected value %q: %s", what, h, strings.TrimSpace(out))
		}
	}
}

// ---------------------------------------------------------------------------------------------
// Check 1: the contract
// ---------------------------------------------------------------------------------------------

// TestRequestsNeedsOneInstance: --requests without exactly one --instance is a refusal (RL-83):
// the 3-key envelope with exit 0 for --json, a non-zero exit for the table, no echo.
func TestRequestsNeedsOneInstance(t *testing.T) {
	cstRequestsWorld(t)

	t.Run("json without --instance is the error envelope", func(t *testing.T) {
		out, err := cstReportRaw(t, "json", "true", "requests", "true")
		cstAssertEnvelope(t, out, err, "--requests with no --instance")
	})
	t.Run("table without --instance exits non-zero", func(t *testing.T) {
		if _, err := cstReportRaw(t, "requests", "true"); err == nil {
			t.Errorf("table --requests with no --instance returned nil, want a non-zero exit (RL-83)")
		}
	})
	t.Run("more than one instance is refused without echo", func(t *testing.T) {
		out, err := cstReportRaw(t, "json", "true", "requests", "true", "instance", "cstinstx,cstinsty")
		cstAssertEnvelope(t, out, err, "--requests with two instances", "cstinstx", "cstinsty")
		_, terr := cstReportRaw(t, "requests", "true", "instance", "cstinstx,cstinsty")
		if terr == nil {
			t.Errorf("table --requests with two instances returned nil, want a non-zero exit")
		} else if strings.Contains(terr.Error(), "cstinstx") {
			t.Errorf("table refusal echoes the rejected value: %v", terr)
		}
	})
	wantIDs := "m-1,m-2,m-sub"
	ids := func(p map[string]any) string {
		var got []string
		for i, r := range cstRequestRows(t, p) {
			got = append(got, cstStr(t, cstField(t, r, "message_id", fmt.Sprintf("requests[%d]", i)), "message_id"))
		}
		sort.Strings(got)
		return strings.Join(got, ",")
	}
	t.Run("one instance lists exactly that instance's requests", func(t *testing.T) {
		p := cstReportJSON(t, "instance", "inst-1", "requests", "true")
		if got := ids(p); got != wantIDs {
			t.Errorf("requests of inst-1 = %s, want exactly %s (none of inst-2's)", got, wantIDs)
		}
	})
	t.Run("an agent narrowing beside the instance is accepted", func(t *testing.T) {
		p := cstReportJSON(t, "instance", "inst-1", "agent", "alpha", "requests", "true")
		if got := ids(p); got != wantIDs {
			t.Errorf("requests of inst-1 under --agent alpha = %s, want %s", got, wantIDs)
		}
	})
}

// TestReportRefusesBadInstants: an unparsable --since/--until, or --since after --until, is the
// existing envelope and echoes nothing; equal instants are the empty window [t, t) (RL-83);
// RFC 3339 with fractional seconds is accepted (G3.13).
func TestReportRefusesBadInstants(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), setlAt(10*time.Minute))
	t.Chdir(f.Root)

	const hostile = "2026-13-99T<script>"
	t2, t1 := "2026-08-10T09:30:00.123Z", "2026-08-10T09:20:00.456Z"
	for _, c := range []struct {
		name   string
		pairs  []string
		hidden []string
	}{
		{"unparsable since", []string{"since", hostile}, []string{hostile, "<script>"}},
		{"unparsable until", []string{"until", hostile}, []string{hostile, "<script>"}},
		{"since after until", []string{"since", t2, "until", t1}, []string{t2, t1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err := cstReportRaw(t, append([]string{"json", "true"}, c.pairs...)...)
			cstAssertEnvelope(t, out, err, c.name, c.hidden...)
			_, terr := cstReportRaw(t, c.pairs...)
			if terr == nil {
				t.Fatalf("table %s returned nil, want a non-zero exit", c.name)
			}
			for _, h := range c.hidden {
				if strings.Contains(terr.Error(), h) {
					t.Errorf("table refusal echoes %q: %v", h, terr)
				}
			}
		})
	}
	t.Run("equal instants are the empty window", func(t *testing.T) {
		at := costfxStamp(setlAt(10 * time.Minute))
		p := cstReportJSON(t, "since", at, "until", at)
		if n := len(cstRows(t, p)); n != 0 {
			t.Errorf("[t, t) has %d rows, want 0", n)
		}
		if n := len(cstArr(t, cstField(t, p, "run_lines", "report"), "run_lines")); n != 0 {
			t.Errorf("[t, t) has %d run_lines, want 0", n)
		}
		totals := cstMap(t, cstField(t, p, "totals", "report"), "totals")
		if s := cstField(t, totals, "state", "totals"); s != "exact" {
			t.Errorf("totals over nothing: state %v, want exact (Z-4)", s)
		}
		if tot := cstTotalOf(t, totals, "totals"); tot == nil || cstFigJSON(t, tot, "totals.total") != (cstFig{}) {
			t.Errorf("totals over nothing: total %v, want exact zeros (Z-4)", tot)
		}
		opts := cstMap(t, cstField(t, cstMap(t, cstField(t, p, "filters", "report"), "filters"), "options", "filters"), "options")
		if agents := cstStrings(t, cstField(t, opts, "agents", "options"), "options.agents"); len(agents) == 0 {
			t.Errorf("options under an empty window are empty, want them still populated (F-i, Z-12)")
		}
	})
	t.Run("fractional seconds are accepted", func(t *testing.T) {
		cstReportJSON(t, "since", "2026-08-10T09:00:00.123Z", "until", "2026-08-10T10:00:00Z")
	})
}

// TestRequestsRowShape: requests is [] without the flag; with it, each row carries exactly RL-106's
// 25 keys, a base-name transcript, the sub-agent id only on sub-agent requests, and sums to the
// step's cost; no prompt text reaches the payload (DD:698).
func TestRequestsRowShape(t *testing.T) {
	w := cstRequestsWorld(t)

	t.Run("without the flag requests is an empty array", func(t *testing.T) {
		p := cstReportJSON(t)
		if n := len(cstRequestRows(t, p)); n != 0 {
			t.Errorf("requests without --requests has %d rows, want []", n)
		}
	})
	out, p := cstReportOut(t, "instance", "inst-1", "requests", "true")
	reqs := cstRequestRows(t, p)
	if len(reqs) != 3 {
		t.Fatalf("requests of inst-1 = %d rows, want 3", len(reqs))
	}
	var sum cstFig
	for i, r := range reqs {
		what := fmt.Sprintf("requests[%d]", i)
		cstExactKeys(t, r, what, "message_id", "transcript", "session_id", "subagent_id", "scope", "step", "part",
			"reported_model", "ts", "in_tokens", "out_tokens", "think_tokens", "cache_read_tokens", "cache_write_tokens",
			"cache_write_1h_tokens", "active_ms", "usd", "rate_state",
			"speed", "service_tier", "inference_geo", "ctx_band", "credited", "endpoint", "rate_day")
		tr := cstStr(t, r["transcript"], what+".transcript")
		if tr == "" || strings.Contains(tr, "/") || strings.Contains(tr, string(filepath.Separator)) {
			t.Errorf("%s.transcript = %q, want a base name", what, tr)
		}
		id := cstStr(t, r["message_id"], what+".message_id")
		wantSub, wantPart := "", telemetry.PartOwn
		if id == "m-sub" {
			wantSub, wantPart = "agent-a1", telemetry.PartSubagent
		}
		if got := cstStr(t, r["subagent_id"], what+".subagent_id"); got != wantSub {
			t.Errorf("%s (%s) subagent_id = %q, want %q", what, id, got, wantSub)
		}
		if got := cstStr(t, r["part"], what+".part"); got != wantPart {
			t.Errorf("%s (%s) part = %q, want %q", what, id, got, wantPart)
		}
		if got := cstStr(t, r["scope"], what+".scope"); got != telemetry.ScopeStep {
			t.Errorf("%s scope = %q, want step", what, got)
		}
		if got := cstStr(t, r["step"], what+".step"); got != costfxFormula+"/label-st-1" {
			t.Errorf("%s step = %q, want %s/label-st-1", what, got, costfxFormula)
		}
		if state := cstStr(t, r["rate_state"], what+".rate_state"); (state == telemetry.RateStatePriced) != (r["usd"] != nil) {
			t.Errorf("%s rate_state %q with usd %v: usd must be non-null exactly when priced", what, state, r["usd"])
		}
		sum = sum.plus(cstFig{
			In: cstInt(t, r["in_tokens"], what), Out: cstInt(t, r["out_tokens"], what),
			CacheRead: cstInt(t, r["cache_read_tokens"], what), CacheWrite: cstInt(t, r["cache_write_tokens"], what), Requests: 1,
		})
	}
	total := cstTotalOf(t, cstCostOf(t, cstRow(t, p, "inst-1", "st-1", "step"), "row inst-1/st-1"), "row inst-1/st-1.cost")
	if total == nil {
		t.Fatalf("row inst-1/st-1 has no cost figure")
	}
	if got := cstFigJSON(t, total, "row inst-1/st-1.cost.total"); got != sum {
		t.Errorf("sum over requests = %+v, the row's cost.total = %+v: one reducer, one figure (RL-106)", sum, got)
	}
	if want := cstFigOf(discTok(w.uA1, w.uA2, w.uSub)); sum != want {
		t.Errorf("sum over requests = %+v, want the hand recount %+v", sum, want)
	}
	cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
	cstInt(t, cstField(t, cov, "superseded_commits", "coverage"), "coverage.superseded_commits")
	for _, leak := range []string{cstPromptMarker, w.f.ConfigDir, w.f.Root} {
		if strings.Contains(out, leak) {
			t.Errorf("the payload carries %q (prompt text or a host path)", leak)
		}
	}
}

// ---------------------------------------------------------------------------------------------
// Check 2: the fold
// ---------------------------------------------------------------------------------------------

// cstStateFor is the map from a stored cost_reason to cost.state.
func cstStateFor(reason string) string {
	switch reason {
	case "":
		return "exact"
	case telemetry.CostReasonOpenedBeforeRecording:
		return "partial"
	case telemetry.CostReasonForcedHorizon, telemetry.CostReasonUnverifiedShape:
		return "unverified"
	default:
		return "unmeasured"
	}
}

func (w *cstWorld) stepSpec(inst, stepID string) (cstRun, cstStep) {
	for _, rs := range w.runs {
		if rs.Instance != inst {
			continue
		}
		for _, st := range rs.Steps {
			if st.ID == stepID {
				return rs, st
			}
		}
	}
	panic("cst: no step " + inst + "/" + stepID)
}

// TestReportCostPartsSumToTotal: every step row's cost has the five keys and the mapped state; its
// parts sum to its total, equal the reference fold's parts exactly, and its dollars are the pricer's
// single rounding of the same cells.
func TestReportCostPartsSumToTotal(t *testing.T) {
	w := cstFoldFixture(t)
	p := cstReportJSON(t)
	folds := map[string]map[costfxScopeKey]costfxScope{}
	for _, a := range []string{"alpha", "beta", "gamma"} {
		folds[a] = costfxFold(w.f.cost(a))
	}
	validPart := map[string]bool{telemetry.PartOwn: true, telemetry.PartSubagent: true, telemetry.PartNested: true, telemetry.PartGrading: true}

	for _, ref := range w.refRows() {
		if ref.Kind != "step" {
			continue
		}
		what := "row " + ref.Instance + "/" + ref.StepID
		row := cstRow(t, p, ref.Instance, ref.StepID, "step")
		c := cstCostOf(t, row, what)
		cstExactKeys(t, c, what+".cost", "state", "reason", "settled_at", "total", "parts")
		parts := cstObjects(t, c["parts"], what+".cost.parts")
		total := cstMapOrNil(t, c["total"], what+".cost.total")
		state, _ := c["state"].(string)
		_, spec := w.stepSpec(ref.Instance, ref.StepID)

		if !ref.Figure {
			want := "before_upgrade"
			if ref.Open {
				want = "open"
			}
			if state != want || total != nil || len(parts) != 0 || c["settled_at"] != nil {
				t.Errorf("%s: cost %v, want state %s, total null, parts [], settled_at null (S-2, S-3, Z-2)", what, c, want)
			}
			continue
		}
		if want := cstStateFor(spec.Reason); state != want {
			t.Errorf("%s: cost.state = %q, want %q (S-4, reason %q)", what, state, want, spec.Reason)
		}
		if spec.Reason == "" && c["reason"] != nil {
			t.Errorf("%s: an exact cost carries reason %v, want null", what, c["reason"])
		}
		if spec.Reason != "" && c["reason"] != spec.Reason {
			t.Errorf("%s: cost.reason = %v, want the stored %q (S-5)", what, c["reason"], spec.Reason)
		}
		if _, ok := c["settled_at"].(string); !ok {
			t.Errorf("%s: settled_at = %v, want the winning commit's instant (S-13)", what, c["settled_at"])
		}
		if total == nil {
			t.Errorf("%s: total is null, want the committed figure", what)
			continue
		}

		var sum cstFig
		byPart := map[string]costfxTokens{}
		models := map[string]bool{}
		thinkAll, thinkSum := true, int64(0)
		for i, part := range parts {
			pw := fmt.Sprintf("%s.cost.parts[%d]", what, i)
			name := cstStr(t, cstField(t, part, "part", pw), pw+".part")
			if !validPart[name] {
				t.Errorf("%s.part = %q, not one of RL-13's four", pw, name)
			}
			model := cstStr(t, cstField(t, part, "reported_model", pw), pw+".reported_model")
			models[name+"/"+model] = true
			fig := cstFigJSON(t, part, pw)
			sum = sum.plus(fig)
			x := byPart[name]
			x.In, x.Out, x.CacheRead, x.CacheCreation, x.Requests = x.In+fig.In, x.Out+fig.Out, x.CacheRead+fig.CacheRead, x.CacheCreation+fig.CacheWrite, x.Requests+fig.Requests
			x.CacheCreation1h += cstInt(t, cstField(t, part, "cache_write_1h_tokens", pw), pw+".cache_write_1h_tokens")
			x.Transcripts += cstInt(t, cstField(t, part, "transcripts", pw), pw+".transcripts")
			x.ActiveMS += cstInt(t, cstField(t, part, "active_ms", pw), pw+".active_ms")
			byPart[name] = x
			if th, ok := cstNumOrNull(t, part, "think_tokens", pw); ok {
				thinkSum += th
			} else {
				thinkAll = false
			}
			var partCells []cstCell
			for _, cl := range ref.Cells {
				if cl.Part == name && cl.Model == model {
					partCells = append(partCells, cl)
				}
			}
			cstCheckUSD(t, part, partCells, pw)
		}
		if got := cstFigJSON(t, total, what+".cost.total"); got != sum {
			t.Errorf("%s: total %+v, sum of parts %+v", what, got, sum)
		}
		wantModels := map[string]bool{}
		for _, cl := range ref.Cells {
			wantModels[cl.Part+"/"+cl.Model] = true
		}
		if fmt.Sprint(models) != fmt.Sprint(wantModels) {
			t.Errorf("%s: parts are %v, want one per (part, reported_model) %v", what, models, wantModels)
		}
		key := costfxScopeKey{Instance: ref.Instance, Scope: telemetry.ScopeStep, StepID: ref.StepID}
		refScope, ok := folds[ref.Agent][key]
		if !ok {
			t.Fatalf("fixture: no reference commit for %+v", key)
		}
		for name, want := range refScope.ByPart {
			got := byPart[name]
			want.Think = 0
			if got != want {
				t.Errorf("%s part %s: %+v, the reference fold has %+v (0-token difference)", what, name, got, want)
			}
		}
		if len(byPart) != len(refScope.ByPart) {
			t.Errorf("%s: %d parts, the reference fold has %d", what, len(byPart), len(refScope.ByPart))
		}
		th, measured := cstNumOrNull(t, total, "think_tokens", what+".cost.total")
		wantMeasured := true
		for _, cl := range ref.Cells {
			wantMeasured = wantMeasured && !cl.NoThink
		}
		switch {
		case measured != wantMeasured:
			t.Errorf("%s: think_tokens measured=%v, want %v (P-5: null unless every cell measured it)", what, measured, wantMeasured)
		case measured && thinkAll && th != thinkSum:
			t.Errorf("%s: think_tokens %d, sum of parts %d", what, th, thinkSum)
		}
		cstCheckUSD(t, total, ref.Cells, what+".cost.total")
	}

	t.Run("the run_line row carries its run_lines entry's cost (S-18)", func(t *testing.T) {
		lines := cstRunLines(t, p)
		for _, ref := range w.refRows() {
			if ref.Kind != "run_line" {
				continue
			}
			row := cstRow(t, p, ref.Instance, "", "run_line")
			line, ok := lines[ref.Instance+"|"+telemetry.ScopeImprovement]
			if !ok {
				t.Errorf("no run_lines improvement entry for %s", ref.Instance)
				continue
			}
			a, _ := json.Marshal(row["cost"])
			b, _ := json.Marshal(line["cost"])
			if string(a) != string(b) {
				t.Errorf("%s: the run_line row's cost %s differs from its run_lines entry's %s", ref.Instance, a, b)
			}
		}
	})
}

// TestBreakdownsFold: by_run, by_agent, by_model and totals are folds of the same cells; the shapes
// RL-96 adds are present; before_upgrade stays out; a removed agent stays in; an unreadable roster
// still folds the files on disk (RL-94).
func TestBreakdownsFold(t *testing.T) {
	w := cstFoldFixture(t)
	p := cstReportJSON(t)
	ref := cstRefFilter(w, cstFilter{})
	got := cstObserve(t, p)

	t.Run("figures equal the reference", func(t *testing.T) {
		for _, d := range cstDiff(ref, got) {
			t.Error(d)
		}
	})
	t.Run("by_run is its rows plus its run lines", func(t *testing.T) {
		sums := map[string]cstFig{}
		for key, fig := range got.Rows {
			if fig != nil && strings.HasSuffix(key, "|step") {
				inst := strings.SplitN(key, "|", 2)[0]
				sums[inst] = sums[inst].plus(*fig)
			}
		}
		for key, fig := range got.Lines {
			if fig != nil {
				inst := strings.SplitN(key, "|", 2)[0]
				sums[inst] = sums[inst].plus(*fig)
			}
		}
		for inst, s := range sums {
			if got.ByRun[inst] != s {
				t.Errorf("by_run %s = %+v, its kind-step rows + run_lines = %+v", inst, got.ByRun[inst], s)
			}
		}
	})
	runs := cstEntries(t, p, "by_run", cstKeyRun)
	agents := cstEntries(t, p, "by_agent", cstKeyAgent)
	t.Run("by_agent is the sum of its runs", func(t *testing.T) {
		sums := map[string]cstFig{}
		for inst, e := range runs {
			a := cstStr(t, cstField(t, e, "agent", "by_run "+inst), "by_run.agent")
			if want := w.agentOf(inst); a != want {
				t.Errorf("by_run %s agent = %q, want %q", inst, a, want)
			}
			sums[a] = sums[a].plus(cstFigJSON(t, e, "by_run "+inst))
		}
		for a, s := range sums {
			if got.ByAgent[a] != s {
				t.Errorf("by_agent %s = %+v, its runs sum to %+v", a, got.ByAgent[a], s)
			}
		}
	})
	t.Run("totals equal by_model and by_agent plus unattributed", func(t *testing.T) {
		var models, agentsSum cstFig
		for _, f := range got.ByModel {
			models = models.plus(f)
		}
		for _, f := range got.ByAgent {
			agentsSum = agentsSum.plus(f)
		}
		if got.Totals == nil {
			t.Fatalf("totals.total is null")
		}
		if models != *got.Totals {
			t.Errorf("sum of by_model %+v != totals %+v", models, *got.Totals)
		}
		if s := agentsSum.plus(got.UnattrFig); s != *got.Totals {
			t.Errorf("sum of by_agent + unattributed %+v != totals %+v (unattributed is in totals, in no agent, DD:396)", s, *got.Totals)
		}
		if got.Unattr != 1 {
			t.Errorf("unattributed has %d entries, want 1", got.Unattr)
		}
	})
	t.Run("session counts, active time and models per agent and run (RL-96, B-4)", func(t *testing.T) {
		type counts struct {
			pane, nested map[string]bool
			graders      int64
			active       int64
			grading      cstFig
		}
		perAgent, perRun := map[string]*counts{}, map[string]*counts{}
		get := func(m map[string]*counts, k string) *counts {
			if m[k] == nil {
				m[k] = &counts{pane: map[string]bool{}, nested: map[string]bool{}}
			}
			return m[k]
		}
		addCells := func(agent, inst, session string, cells []cstCell) {
			for _, c := range cells {
				for _, x := range []*counts{get(perAgent, agent), get(perRun, inst)} {
					s := c.Session
					if s == "" {
						s = session
					}
					switch c.Part {
					case telemetry.PartOwn:
						x.pane[s] = true
					case telemetry.PartNested:
						x.nested[s] = true
					case telemetry.PartGrading:
						x.graders += c.Tok.Transcripts
						x.grading = x.grading.plus(cstFigOf(c.Tok))
					}
					x.active += c.Tok.ActiveMS
				}
			}
		}
		for _, rs := range w.runs {
			if rs.Legacy {
				continue
			}
			for _, st := range rs.Steps {
				if !st.Open {
					addCells(rs.Agent, rs.Instance, rs.Session, st.Cells)
				}
				addCells(rs.Agent, rs.Instance, rs.Session, st.Gap)
			}
			addCells(rs.Agent, rs.Instance, rs.Session, rs.BFS)
			addCells(rs.Agent, rs.Instance, rs.Session, rs.ALS)
			addCells(rs.Agent, rs.Instance, rs.Session, rs.Imp)
		}
		check := func(family, key string, e map[string]any, want *counts) {
			what := family + " " + key
			cstHasKeys(t, e, what, "pane_sessions", "nested_sessions", "grader_runs", "active_ms", "models", "rate_state", "via_gateway", "usd")
			for k, v := range map[string]int64{"pane_sessions": int64(len(want.pane)), "nested_sessions": int64(len(want.nested)),
				"grader_runs": want.graders, "active_ms": want.active} {
				if g, ok := e[k]; ok && cstInt(t, g, what+"."+k) != v {
					t.Errorf("%s.%s = %v, want %d", what, k, g, v)
				}
			}
			if ms, ok := e["models"]; ok {
				for i, me := range cstObjects(t, ms, what+".models") {
					cstHasKeys(t, me, fmt.Sprintf("%s.models[%d]", what, i), cstKeyModel, "in_tokens", "out_tokens",
						"cache_read_tokens", "cache_write_tokens", "requests", "usd", "rate_state", "via_gateway")
				}
			}
		}
		for a, e := range agents {
			check("by_agent", a, e, get(perAgent, a))
		}
		for inst, e := range runs {
			want := get(perRun, inst)
			check("by_run", inst, e, want)
			if g, ok := e["grading"]; !ok {
				t.Errorf("by_run %s has no grading line (B-3)", inst)
			} else if gf := cstFigJSON(t, cstMap(t, g, "by_run.grading"), "by_run "+inst+".grading"); gf != want.grading {
				t.Errorf("by_run %s grading = %+v, want its grading cells %+v (B-3)", inst, gf, want.grading)
			}
		}
	})
	t.Run("every rate_state carries via_gateway; the gateway cell sets it (RL-96, P-6)", func(t *testing.T) {
		cstWalk(p, "report", func(path string, m map[string]any) {
			if _, ok := m["rate_state"]; ok {
				if _, ok := m["via_gateway"].(bool); !ok {
					t.Errorf("%s carries rate_state but no via_gateway bool", path)
				}
			}
		})
		vg := func(m map[string]any, what string) bool {
			v, ok := m["via_gateway"].(bool)
			if !ok {
				t.Fatalf("%s has no via_gateway", what)
			}
			return v
		}
		gwRow := cstCostOf(t, cstRow(t, p, "a-2", "s1", "step"), "row a-2/s1")
		if tot := cstTotalOf(t, gwRow, "row a-2/s1.cost"); tot == nil || !vg(tot, "row a-2/s1 total") {
			t.Errorf("the gateway step's total does not say via_gateway")
		}
		for i, part := range cstObjects(t, gwRow["parts"], "row a-2/s1 parts") {
			wantVG := part["part"] == telemetry.PartSubagent
			if vg(part, fmt.Sprintf("row a-2/s1 parts[%d]", i)) != wantVG {
				t.Errorf("row a-2/s1 part %v via_gateway != %v", part["part"], wantVG)
			}
		}
		if tot := cstTotalOf(t, cstCostOf(t, cstRow(t, p, "a-1", "s1", "step"), "row a-1/s1"), "row a-1/s1.cost"); tot == nil || vg(tot, "row a-1/s1 total") {
			t.Errorf("a provider-only step's total says via_gateway")
		}
		if !vg(agents["alpha"], "by_agent alpha") || vg(agents["beta"], "by_agent beta") {
			t.Errorf("by_agent via_gateway: alpha %v (want true), beta %v (want false)", agents["alpha"]["via_gateway"], agents["beta"]["via_gateway"])
		}
		if !vg(runs["a-2"], "by_run a-2") {
			t.Errorf("by_run a-2 does not say via_gateway")
		}
		models := cstEntries(t, p, "by_model", cstKeyModel)
		if !vg(models[cstModelO], "by_model opus") || vg(models[cstModelH], "by_model haiku") {
			t.Errorf("by_model via_gateway: %s %v (want true), %s %v (want false)", cstModelO, models[cstModelO]["via_gateway"], cstModelH, models[cstModelH]["via_gateway"])
		}
		found := false
		for _, me := range cstObjects(t, agents["alpha"]["models"], "by_agent alpha.models") {
			if me[cstKeyModel] == cstModelO {
				found = true
				if !vg(me, "by_agent alpha.models opus") {
					t.Errorf("by_agent alpha models[%s] does not say via_gateway", cstModelO)
				}
			}
		}
		if !found {
			t.Errorf("by_agent alpha has no models[] entry for %s", cstModelO)
		}
	})
	t.Run("usd_by_class has exactly the five classes (RL-96)", func(t *testing.T) {
		cstWalk(p, "report", func(path string, m map[string]any) {
			if _, ok := m["after_as_of"]; !ok {
				return // only cost.total objects carry after_as_of
			}
			ubc, ok := m["usd_by_class"]
			if !ok {
				t.Errorf("%s has no usd_by_class", path)
				return
			}
			cstExactKeys(t, cstMap(t, ubc, path+".usd_by_class"), path+".usd_by_class", "in", "out", "cache_read", "cache_write_5m", "cache_write_1h")
		})
	})
	t.Run("before_upgrade stays out of the breakdowns and is counted (B-1)", func(t *testing.T) {
		if _, ok := runs["L-1"]; ok {
			t.Errorf("the pre-upgrade run L-1 has a by_run entry")
		}
		cov := cstMap(t, cstField(t, p, "coverage", "report"), "coverage")
		if n := cstInt(t, cstField(t, cov, "before_upgrade_steps", "coverage"), "coverage.before_upgrade_steps"); n != 1 {
			t.Errorf("coverage.before_upgrade_steps = %d, want 1", n)
		}
		if v := cstField(t, cov, "roster_read", "coverage"); v != true {
			t.Errorf("coverage.roster_read = %v with a readable roster, want true", v)
		}
	})
	t.Run("a removed agent stays in rows, breakdowns and totals (RL-94)", func(t *testing.T) {
		if _, ok := got.Rows["g-1|s1|step"]; !ok {
			t.Errorf("gamma's row g-1/s1 is missing")
		}
		if got.ByAgent["gamma"] != ref.ByAgent["gamma"] || ref.ByAgent["gamma"] == (cstFig{}) {
			t.Errorf("by_agent gamma = %+v, want %+v", got.ByAgent["gamma"], ref.ByAgent["gamma"])
		}
	})
	t.Run("totals state is the weakest contributor (Z-3)", func(t *testing.T) {
		for _, c := range []struct{ agent, want string }{{"", "unmeasured"}, {"alpha", "partial"}, {"beta", "unverified"}} {
			q := p
			if c.agent != "" {
				q = cstReportJSON(t, "agent", c.agent)
			}
			totals := cstMap(t, cstField(t, q, "totals", "report"), "totals")
			if s := totals["state"]; s != c.want {
				t.Errorf("--agent %q totals.state = %v, want %s", c.agent, s, c.want)
			}
			if totals["reason"] != nil {
				t.Errorf("--agent %q totals.reason = %v, want null", c.agent, totals["reason"])
			}
		}
	})
	t.Run("an unreadable roster still folds the files on disk (RL-94)", func(t *testing.T) {
		if err := os.WriteFile(config.AgentsConfigPath(w.f.Root), []byte("{bad"), 0o644); err != nil {
			t.Fatal(err)
		}
		q := cstReportJSON(t)
		seen := map[string]bool{}
		for _, row := range cstRows(t, q) {
			a, _ := row["agent"].(string)
			seen[a] = true
		}
		for _, a := range []string{"alpha", "beta", "gamma"} {
			if !seen[a] {
				t.Errorf("with agents.json unreadable, %s's rows are missing", a)
			}
		}
		cov := cstMap(t, cstField(t, q, "coverage", "report"), "coverage")
		if v := cstField(t, cov, "roster_read", "coverage"); v != false {
			t.Errorf("coverage.roster_read = %v with agents.json unreadable, want false", v)
		}
	})
}

// TestStepDurationFromStamps: rows keep the record's duration_ms (DD:939) and gain start_ts and
// end_ts from the stamps; by_step sums the stamp durations of closed steps (OD-2); an ended
// row's duration is frozen at its boundary.
func TestStepDurationFromStamps(t *testing.T) {
	w := cstFoldFixture(t)
	p := cstReportJSON(t)

	t.Run("the legacy duration_ms keeps the record's DurationMS", func(t *testing.T) {
		for _, row := range cstRows(t, p) {
			inst, _ := row["instance_id"].(string)
			step, _ := row["step"].(string)
			if inst == "a-1" && step == "Step s2" {
				if d := cstInt(t, row["duration_ms"], "a-1/s2 duration_ms"); d != 4321 {
					t.Errorf("a-1/s2 duration_ms = %d, want the record's 4321", d)
				}
				return
			}
		}
		t.Fatalf("no row for a-1 Step s2")
	})
	t.Run("start_ts and end_ts are the stamps", func(t *testing.T) {
		for _, ref := range w.refRows() {
			if ref.Kind != "step" {
				continue
			}
			what := "row " + ref.Instance + "/" + ref.StepID
			row := cstRow(t, p, ref.Instance, ref.StepID, "step")
			if got := cstField(t, row, "start_ts", what); got != costfxStamp(ref.Start) {
				t.Errorf("%s start_ts = %v, want the earliest step_start %s", what, got, costfxStamp(ref.Start))
			}
			end := cstField(t, row, "end_ts", what)
			switch {
			case ref.Open:
				if end != nil {
					t.Errorf("%s (open) end_ts = %v, want null", what, end)
				}
			case !ref.Ended && end != costfxStamp(ref.End):
				t.Errorf("%s end_ts = %v, want the step_end %s", what, end, costfxStamp(ref.End))
			}
			if ref.Ended {
				if d := cstInt(t, row["duration_ms"], what+".duration_ms"); d != ref.End.Sub(ref.Start).Milliseconds() {
					t.Errorf("%s (ended) duration_ms = %d, want boundary - earliest start = %d", what, d, ref.End.Sub(ref.Start).Milliseconds())
				}
			}
		}
	})
	t.Run("by_step sums the stamp durations of closed steps", func(t *testing.T) {
		type agg struct{ ms, n int64 }
		want := map[string]agg{}
		for _, ref := range w.refRows() {
			if ref.Kind != "step" || ref.Legacy || ref.Open || ref.Ended {
				continue
			}
			k := ref.Formula + "/" + ref.Label
			a := want[k]
			a.ms += ref.End.Sub(ref.Start).Milliseconds()
			a.n++
			want[k] = a
		}
		got := cstEntries(t, p, "by_step", cstKeyStepFormula, cstKeyStepLabel)
		for k, a := range want {
			e, ok := got[k]
			if !ok {
				t.Errorf("by_step has no entry %s", k)
				continue
			}
			if ms := cstInt(t, cstField(t, e, "duration_ms", "by_step "+k), "duration_ms"); ms != a.ms {
				t.Errorf("by_step %s duration_ms = %d, want %d (step_end - earliest step_start)", k, ms, a.ms)
			}
			if n := cstInt(t, cstField(t, e, "count", "by_step "+k), "count"); n != a.n {
				t.Errorf("by_step %s count = %d, want %d", k, n, a.n)
			}
		}
		for k := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("by_step has an extra entry %s (ended and before_upgrade steps stay out)", k)
			}
		}
	})
}

// TestActiveTimeByAgentAndModel: by_agent and by_model active_ms are the sums of the committed cells'
// active_ms, the agent's own cells only and the model's cells only (AC-KR-4 (ii)-(iii)).
func TestActiveTimeByAgentAndModel(t *testing.T) {
	sums := func(t *testing.T, f *costfxFactory, agents ...string) (map[string]int64, map[string]int64) {
		byAgent, byModel := map[string]int64{}, map[string]int64{}
		for _, a := range agents {
			recs := f.cost(a)
			for key := range costfxFold(recs) {
				for _, ev := range discWinningCells(recs, key) {
					if key.Scope != telemetry.ScopeUnattributed {
						byAgent[a] += int64(ev.ActiveMS)
					}
					byModel[ev.ReportedModel] += int64(ev.ActiveMS)
				}
			}
		}
		return byAgent, byModel
	}
	check := func(t *testing.T, p map[string]any, wantAgent, wantModel map[string]int64) {
		agents := cstEntries(t, p, "by_agent", cstKeyAgent)
		for a, want := range wantAgent {
			e, ok := agents[a]
			if !ok {
				t.Errorf("by_agent has no %s", a)
				continue
			}
			if got := cstInt(t, cstField(t, e, "active_ms", "by_agent "+a), "active_ms"); got != want {
				t.Errorf("by_agent %s active_ms = %d, want %d", a, got, want)
			}
		}
		models := cstEntries(t, p, "by_model", cstKeyModel)
		for m, want := range wantModel {
			e, ok := models[m]
			if !ok {
				t.Errorf("by_model has no %s", m)
				continue
			}
			if got := cstInt(t, cstField(t, e, "active_ms", "by_model "+m), "active_ms"); got != want {
				t.Errorf("by_model %s active_ms = %d, want %d", m, got, want)
			}
		}
	}
	t.Run("seeded cells", func(t *testing.T) {
		w := cstFoldFixture(t)
		p := cstReportJSON(t)
		a, m := sums(t, w.f, "alpha", "beta", "gamma")
		check(t, p, a, m)
	})
	t.Run("prompt, tool, final reaches by_agent unchanged", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		e := setlAt(10 * time.Minute)
		setlOneStep(f, "alpha", "inst-1", "s1", setlAt(10*time.Second), e)
		f.pane("alpha", "s1", setlAt(3*time.Minute),
			costfxPrompt(setlAt(11*time.Second), "go"),
			discAsst("m-1", setlAt(time.Minute), "tool_use", discU(1)),
			costfxToolResult(setlAt(time.Minute+5*time.Second), "tu-1"),
			discAsst("m-2", setlAt(2*time.Minute), "end_turn", discU(2)),
			costfxHostEnd())
		f.settle("alpha", e.Add(costGradingAllowance+time.Minute))
		if s := discCommit(t, f.cost("alpha"), discStep("inst-1", "st-1")); s.Total.ActiveMS <= 0 {
			t.Fatalf("fixture: the settled step carries active_ms %d, want > 0", s.Total.ActiveMS)
		}
		t.Chdir(f.Root)
		p := cstReportJSON(t)
		a, m := sums(t, f, "alpha")
		check(t, p, a, m)
	})
}

// TestTotalsWithUnpricedModelShowNoSum: a figure containing an unpriced or gateway cell is partial
// (or no_rate when nothing in it is priced) with usd and every usd_by_class leaf null; a priced
// figure carries the pricer's sum; rates lists the unpriced reported models.
func TestTotalsWithUnpricedModelShowNoSum(t *testing.T) {
	w := cstFoldFixture(t)
	p := cstReportJSON(t)
	total := func(q map[string]any, inst, step string) map[string]any {
		tot := cstTotalOf(t, cstCostOf(t, cstRow(t, q, inst, step, "step"), "row "+inst+"/"+step), "row "+inst+"/"+step+".cost")
		if tot == nil {
			t.Fatalf("row %s/%s has no cost figure", inst, step)
		}
		return tot
	}
	ubc := func(tot map[string]any, what string, wantNull bool) {
		for k, v := range cstMap(t, cstField(t, tot, "usd_by_class", what), what+".usd_by_class") {
			if (v == nil) != wantNull {
				t.Errorf("%s.usd_by_class.%s = %v, want null=%v (P-2)", what, k, v, wantNull)
			}
		}
	}
	for _, c := range []struct {
		inst, step, state string
	}{
		{"a-1", "s1", telemetry.RateStatePriced},
		{"a-1", "s2", telemetry.RateStatePartial},
		{"a-2", "s1", telemetry.RateStatePartial},
		{"a-2", "s3", telemetry.RateStateNoRate},
	} {
		_, spec := w.stepSpec(c.inst, c.step)
		what := "row " + c.inst + "/" + c.step
		tot := total(p, c.inst, c.step)
		cstCheckUSD(t, tot, spec.Cells, what+".cost.total")
		if s := tot["rate_state"]; s != c.state {
			t.Errorf("%s rate_state = %v, want %s", what, s, c.state)
		}
		ubc(tot, what, c.state != telemetry.RateStatePriced)
	}
	totals := cstTotalOf(t, cstMap(t, cstField(t, p, "totals", "report"), "totals"), "totals")
	if totals == nil || totals["rate_state"] != telemetry.RateStatePartial || totals["usd"] != nil {
		t.Errorf("unfiltered totals = %v, want rate_state partial and usd null", totals)
	}
	rates := cstMap(t, cstField(t, p, "rates", "report"), "rates")
	cstStr(t, cstField(t, rates, "as_of", "rates"), "rates.as_of")
	if got := cstStrings(t, cstField(t, rates, cstKeyNoRateModels, "rates"), "rates."+cstKeyNoRateModels); strings.Join(got, ",") != cstModelX {
		t.Errorf("rates.%s = %v, want exactly [%s] (a gateway cell's model has a rate, P-8)", cstKeyNoRateModels, got, cstModelX)
	}

	t.Run("under --model only that model's cells count", func(t *testing.T) {
		q := cstReportJSON(t, "model", cstModelO)
		_, s2 := w.stepSpec("a-1", "s2")
		tot := total(q, "a-1", "s2")
		cstCheckUSD(t, tot, cstModelCells(s2.Cells, cstModelO), "--model opus row a-1/s2")
		if tot["rate_state"] != telemetry.RateStatePriced {
			t.Errorf("--model %s: a-1/s2 rate_state = %v, want priced (AC-KR-7 (ix))", cstModelO, tot["rate_state"])
		}
		if tot := total(q, "a-2", "s1"); tot["rate_state"] != telemetry.RateStatePartial || tot["usd"] != nil {
			t.Errorf("--model %s: a-2/s1 (one cell via gateway) = %v, want partial with usd null", cstModelO, tot)
		}
		qh := cstReportJSON(t, "model", cstModelH)
		var hCells []cstCell
		for _, rs := range w.runs {
			if rs.Legacy {
				continue
			}
			for _, st := range rs.Steps {
				if !st.Open {
					hCells = append(hCells, cstModelCells(st.Cells, cstModelH)...)
				}
				hCells = append(hCells, cstModelCells(st.Gap, cstModelH)...)
			}
			for _, cs := range [][]cstCell{rs.BFS, rs.ALS, rs.Imp} {
				hCells = append(hCells, cstModelCells(cs, cstModelH)...)
			}
		}
		for _, u := range w.unattr {
			hCells = append(hCells, cstModelCells(u.Cells, cstModelH)...)
		}
		th := cstTotalOf(t, cstMap(t, cstField(t, qh, "totals", "report"), "totals"), "totals")
		if th == nil {
			t.Fatalf("--model %s: totals.total is null", cstModelH)
		}
		cstCheckUSD(t, th, hCells, "--model haiku totals.total")
	})
}

// ---------------------------------------------------------------------------------------------
// Check 3: the filters
// ---------------------------------------------------------------------------------------------

func cstRowSet(t *testing.T, p map[string]any) string {
	t.Helper()
	var keys []string
	for k := range cstRowMap(t, p) {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, " ")
}

func cstRefRowSet(r cstResult) string {
	var keys []string
	for k := range r.Rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, " ")
}

// TestStepListExactMatch: --step matches <formula>/<label stamped at close> exactly (DD:525, RL-95),
// a run-line name selects run lines and the run_line row, an invalid value matches nothing
// and is not refused; ended is derived, never stored, and wins over INTERRUPTED.
func TestStepListExactMatch(t *testing.T) {
	w := cstFoldFixture(t)

	t.Run("a step_end beside a later boundary stays closed (S-14)", func(t *testing.T) {
		p := cstReportJSON(t)
		for _, row := range cstRows(t, p) {
			if row["instance_id"] == "a-1" && row["step"] == "Step s1" {
				if row["status"] != telemetry.StatusClosed {
					t.Errorf("a-1/s1 status = %v, want %s", row["status"], telemetry.StatusClosed)
				}
				return
			}
		}
		t.Fatalf("no row for a-1 Step s1")
	})
	t.Run("no record stores ended", func(t *testing.T) {
		for _, path := range []string{filepath.Join(w.f.TelemetryDir, "steps", "beta.jsonl"), filepath.Join(w.f.TelemetryDir, "cost", "beta.jsonl")} {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if strings.Contains(string(raw), `"ended"`) {
				t.Errorf("%s stores the derived status ended", path)
			}
		}
	})
	t.Run("a boundary-ended step reads ended, over INTERRUPTED (S-14, S-15)", func(t *testing.T) {
		p := cstReportJSON(t)
		for _, row := range cstRows(t, p) {
			if row["instance_id"] == "b-1" && row["step"] == "Step bnd" {
				if row["status"] != "ended" {
					t.Errorf("b-1/bnd status = %v, want ended", row["status"])
				}
				return
			}
		}
		t.Fatalf("no row for b-1 Step bnd")
	})
	for _, c := range []struct {
		name, step, want string
		lines            int
	}{
		{"formula/label names both", cstFxOne + "/label-s1", "L-1|s1|step a-1|s1|step b-1|s1|step", 0},
		{"a bare label matches nothing", "label-s1", "", 0},
		{"a value the step rule refuses matches nothing", cstFxOne + "/label-v1.2", "", 0},
		{"a run-line name selects run lines only", improvementStepLabel, "a-1||run_line a-2||run_line b-1||run_line g-1||run_line", 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := cstReportJSON(t, "step", c.step)
			if got := cstRowSet(t, p); got != c.want {
				t.Errorf("--step %s rows = [%s], want exactly [%s]", c.step, got, c.want)
			}
			if ref := cstRefRowSet(cstRefFilter(w, cstFilter{Step: c.step})); ref != c.want {
				t.Fatalf("test bug: the reference disagrees with the table: [%s]", ref)
			}
			lines := cstRunLines(t, p)
			if len(lines) != c.lines {
				t.Errorf("--step %s has %d run_lines, want %d", c.step, len(lines), c.lines)
			}
			for k := range lines {
				if !strings.HasSuffix(k, "|"+c.step) {
					t.Errorf("--step %s selected run line %s", c.step, k)
				}
			}
			if n := len(cstArr(t, cstField(t, p, "unattributed", "report"), "unattributed")); n != 0 {
				t.Errorf("--step %s keeps %d unattributed entries, want 0 (F-m)", c.step, n)
			}
		})
	}
}

// TestTimeRangeMatchesOnClose: a step or run line matches when it closed inside [since, until); a
// between-steps line is matched gap by gap; an open step matches no range (DD:527-528).
func TestTimeRangeMatchesOnClose(t *testing.T) {
	w := cstFoldFixture(t)
	m := time.Minute
	for _, c := range []struct {
		name         string
		since, until time.Time
		must, mustNo []string
	}{
		{"opened before since, closed inside", cstAt(8 * m), cstAt(12 * m), []string{"a-1|s2|step"}, []string{"a-1|s1|step", "a-1||run_line"}},
		{"closed at since matches, at until does not", cstAt(5 * m), cstAt(10 * m), []string{"a-1|s1|step"}, []string{"a-1|s2|step"}},
		{"open steps match no range", cstAt(-time.Hour), cstAt(10 * time.Hour), []string{"b-1|bnd|step", "L-1|s1|step"}, []string{"b-2|s1|step"}},
		{"gap by gap", cstAt(25*m + 30*time.Second), cstAt(30*m + 30*time.Second), []string{"a-2|s3|step"}, []string{"a-2|s4|step"}},
		{"unattributed by its end", cstAt(22*m + 30*time.Second), cstAt(23*m + 30*time.Second), nil, []string{"a-2|s1|step"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := cstFilter{Since: c.since, Until: c.until}
			p := cstReportJSON(t, f.args()...)
			want := cstRefFilter(w, f)
			rows := cstRowMap(t, p)
			for _, k := range c.must {
				if _, ok := want.Rows[k]; !ok {
					t.Fatalf("test bug: the reference does not match %s", k)
				}
				if _, ok := rows[k]; !ok {
					t.Errorf("%s: row %s is missing", f, k)
				}
			}
			for _, k := range c.mustNo {
				if _, ok := rows[k]; ok {
					t.Errorf("%s: row %s matched", f, k)
				}
			}
			for _, d := range cstDiff(want, cstObserve(t, p)) {
				t.Errorf("%s: %s", f, d)
			}
		})
	}
	t.Run("the between-steps line sums only the gaps inside", func(t *testing.T) {
		f := cstFilter{Since: cstAt(25*m + 30*time.Second), Until: cstAt(30*m + 30*time.Second)}
		p := cstReportJSON(t, f.args()...)
		line, ok := cstRunLines(t, p)["a-2|"+telemetry.ScopeBetweenSteps]
		if !ok {
			t.Fatalf("%s: no between_steps entry for a-2", f)
		}
		_, s3 := w.stepSpec("a-2", "s3")
		tot := cstTotalOf(t, cstCostOf(t, line, "a-2 between_steps"), "a-2 between_steps.cost")
		if tot == nil || cstFigJSON(t, tot, "a-2 between_steps total") != cstCellsFig(s3.Gap) {
			t.Errorf("%s: a-2 between_steps = %v, want only the gap ending at 26m (%+v)", f, tot, cstCellsFig(s3.Gap))
		}
	})
}

// TestStepOptionsPassTheStepRule: options.steps offers only values the step rule accepts; a step
// whose label fails it is still a row with its figures (RL-97); the rule itself is RL-115's.
func TestStepOptionsPassTheStepRule(t *testing.T) {
	long := strings.Repeat("a", 64)
	t.Run("validTelemetryStepFilter", func(t *testing.T) {
		for _, c := range []struct {
			v    string
			want bool
		}{
			{"fx-one/label-s1", true},
			{"a/b", true},
			{"A_1/b-2", true},
			{long + "/" + long, true},
			{"before_first_step", true},
			{"between_steps", true},
			{"after_last_step", true},
			{"improvement", true},
			{"", false},
			{"label-s1", false},
			{"a/b/c", false},
			{"/x", false},
			{"x/", false},
			{".", false},
			{"a b/c", false},
			{"1a/b", false},
			{"fx-one/label-v1.2", false},
			{long + "a/b", false},
			{"a/b\n", false},
			{"../x", false},
			{"unattributed", false},
			{"step", false},
		} {
			name := c.v
			if name == "" {
				name = "empty"
			}
			if len(name) > 40 {
				name = name[:40]
			}
			t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
				if got := validTelemetryStepFilter(c.v); got != c.want {
					t.Errorf("validTelemetryStepFilter(%q) = %v, want %v", c.v, got, c.want)
				}
				if cstStepRule(c.v) != c.want {
					t.Fatalf("test bug: the in-test restatement of RL-115 disagrees on %q", c.v)
				}
			})
		}
	})
	t.Run("options", func(t *testing.T) {
		cstFoldFixture(t)
		p := cstReportJSON(t)
		row := cstRow(t, p, "b-1", "v1.2", "step")
		if cstTotalOf(t, cstCostOf(t, row, "row b-1/v1.2"), "row b-1/v1.2.cost") == nil {
			t.Errorf("the step whose label fails the rule has no figure, want a row with its figures")
		}
		filters := cstMap(t, cstField(t, p, "filters", "report"), "filters")
		opts := cstMap(t, cstField(t, filters, "options", "filters"), "filters.options")
		for i, s := range cstObjects(t, cstField(t, opts, "steps", "options"), "options.steps") {
			what := fmt.Sprintf("options.steps[%d]", i)
			cstExactKeys(t, s, what, "value", "formula", "label", "title")
			v := cstStr(t, s["value"], what+".value")
			if !validTelemetryStepFilter(v) || !cstStepRule(v) {
				t.Errorf("%s value %q fails the step rule", what, v)
			}
			if f, l := cstStr(t, s["formula"], what+".formula"), cstStr(t, s["label"], what+".label"); v != f+"/"+l {
				t.Errorf("%s value %q, want formula/label %s/%s", what, v, f, l)
			}
			if title := cstStr(t, s["title"], what+".title"); title == "" {
				t.Errorf("%s has an empty title", what)
			}
			if strings.Contains(v, "label-v1.2") {
				t.Errorf("%s offers the step the rule refuses: %q", what, v)
			}
		}
		for _, k := range []string{"agents", "models", "runs", "run_lines"} {
			cstStrings(t, cstField(t, opts, k, "options"), "options."+k)
		}
		q := cstReportJSON(t, "agent", "beta")
		qo := cstMap(t, cstField(t, cstMap(t, cstField(t, q, "filters", "report"), "filters"), "options", "filters"), "options")
		if got := strings.Join(cstStrings(t, qo["agents"], "options.agents"), ","); got != "alpha,beta,gamma" {
			t.Errorf("options.agents under --agent beta = %s, want the factory-wide alpha,beta,gamma (Z-12)", got)
		}
	})
}

// cstGenWorld is the property test's world, varied by rng: three agents, one or two runs each, two
// formulas sharing labels, two to four steps per run with one to three cells over three models,
// every run line committed, gaps between steps and one unattributed line.
func cstGenWorld(t *testing.T, rng *rand.Rand) *cstWorld {
	t.Helper()
	f := newCostfxFactory(t, "alpha", "beta", "gamma")
	w := &cstWorld{f: f}
	models := []string{cstModelO, cstModelH, cstModelX}
	parts := []string{telemetry.PartOwn, telemetry.PartSubagent, telemetry.PartNested, telemetry.PartGrading}
	formulas := []string{cstFxOne, cstFxTwo}
	pool := []string{"s1", "s2", "s3", "s4", "s5"}
	cells := func(n int, part string) []cstCell {
		var out []cstCell
		for i := 0; i < n; i++ {
			p := part
			if p == "" {
				p = parts[rng.Intn(len(parts))]
			}
			out = append(out, w.cell(p, models[rng.Intn(len(models))]))
		}
		return out
	}
	cursor := costfxT0
	inst := 0
	for _, agent := range []string{"alpha", "beta", "gamma"} {
		for k := 1 + rng.Intn(2); k > 0; k-- {
			inst++
			id := fmt.Sprintf("r-%d", inst)
			rs := cstRun{Agent: agent, Instance: id, Formula: formulas[rng.Intn(2)], Session: "ses-" + id, Start: cursor,
				BFS: cells(1, telemetry.PartOwn)}
			at := cursor.Add(time.Minute)
			pick := rng.Perm(len(pool))[:2+rng.Intn(3)]
			sort.Ints(pick)
			var ids []string
			for _, i := range pick {
				ids = append(ids, pool[i])
			}
			for i, s := range ids {
				st := cstStep{ID: s, Seq: i + 1, Cells: cells(1+rng.Intn(3), "")}
				if i > 0 {
					at = at.Add(time.Duration(1+rng.Intn(2)) * time.Minute)
					st.Gap = cells(1, telemetry.PartOwn)
				}
				st.Start = at
				at = at.Add(time.Duration(2+rng.Intn(4)) * time.Minute)
				st.End = at
				rs.Steps = append(rs.Steps, st)
			}
			rs.InstEnd = at.Add(time.Minute)
			rs.ImpEnd = rs.InstEnd.Add(time.Minute)
			rs.ALS, rs.Imp = cells(1, telemetry.PartOwn), cells(1+rng.Intn(2), telemetry.PartOwn)
			w.runs = append(w.runs, rs)
			cursor = rs.ImpEnd.Add(3 * time.Minute)
		}
	}
	// A step with no step_end whose run went on: its scope settles with the next step's start as
	// its end, so it carries a committed figure and a time range matches it at that end.
	inst++
	id := fmt.Sprintf("r-%d", inst)
	s2At := cursor.Add(3 * time.Minute)
	rs := cstRun{Agent: "beta", Instance: id, Formula: cstFxOne, Session: "ses-" + id, Start: cursor,
		NoEndBoundary: true, BFS: cells(1, telemetry.PartOwn),
		Steps: []cstStep{
			{ID: "s1", Seq: 1, Start: cursor.Add(time.Minute), End: s2At, WentOn: true, Cells: cells(2, "")},
			{ID: "s2", Seq: 2, Start: s2At, End: s2At.Add(3 * time.Minute), Cells: cells(1, ""), Gap: cells(1, telemetry.PartOwn)},
		},
		InstEnd: s2At.Add(4 * time.Minute), ImpEnd: s2At.Add(5 * time.Minute),
		ALS: cells(1, telemetry.PartOwn), Imp: cells(1, telemetry.PartOwn)}
	w.runs = append(w.runs, rs)
	w.unattr = []cstUnattr{{Agent: "alpha", Worktree: "wt-u", Session: "ses-u", Start: costfxT0.Add(5 * time.Minute),
		End: costfxT0.Add(6 * time.Minute), Cells: cells(2, telemetry.PartNested)}}
	w.seed(t)
	cstCheckWindows(t, w)
	w.cstFinish(t, "alpha", "beta", "gamma")
	return w
}

// TestReportFilterProperty: for every combination drawn from each filter's options (plus no value
// and a value present in no record), the fold equals cstRefFilter over the seeded description, on
// rows, run lines, unattributed, every breakdown's figures and active time, and totals (AC-KR-7 (i)).
func TestReportFilterProperty(t *testing.T) {
	const seed = 780
	rng := rand.New(rand.NewSource(seed))
	w := cstGenWorld(t, rng)
	p := cstReportJSON(t)

	filters := cstMap(t, cstField(t, p, "filters", "report"), "filters")
	opts := cstMap(t, cstField(t, filters, "options", "filters"), "filters.options")
	for _, k := range []string{"agent", "instance", "model", "step"} {
		if v := cstField(t, filters, k, "filters"); v != "" {
			t.Errorf("unfiltered filters.%s = %v, want \"\" (F-n)", k, v)
		}
	}
	for _, k := range []string{"since", "until"} {
		if v := cstField(t, filters, k, "filters"); v != nil {
			t.Errorf("unfiltered filters.%s = %v, want null (F-n)", k, v)
		}
	}
	agentOpts := cstStrings(t, cstField(t, opts, "agents", "options"), "options.agents")
	runOpts := cstStrings(t, cstField(t, opts, "runs", "options"), "options.runs")
	modelOpts := cstStrings(t, cstField(t, opts, "models", "options"), "options.models")
	lineOpts := cstStrings(t, cstField(t, opts, "run_lines", "options"), "options.run_lines")
	var stepOpts []string
	for i, s := range cstObjects(t, cstField(t, opts, "steps", "options"), "options.steps") {
		stepOpts = append(stepOpts, cstStr(t, cstField(t, s, "value", fmt.Sprintf("options.steps[%d]", i)), "value"))
	}

	// The options are the values present in the records.
	wantSet := func(name string, got []string, want map[string]bool) {
		var ws []string
		for k := range want {
			ws = append(ws, k)
		}
		sort.Strings(ws)
		g := append([]string(nil), got...)
		sort.Strings(g)
		if strings.Join(g, ",") != strings.Join(ws, ",") {
			t.Errorf("options.%s = %v, want %v", name, g, ws)
		}
	}
	agentsW, runsW, modelsW, stepsW := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	linesW := map[string]bool{}
	for _, rs := range w.runs {
		agentsW[rs.Agent], runsW[rs.Instance] = true, true
		for _, st := range rs.Steps {
			if !st.WentOn {
				stepsW[rs.Formula+"/label-"+st.ID] = true
			}
			for _, cs := range [][]cstCell{st.Cells, st.Gap} {
				for _, c := range cs {
					modelsW[c.Model] = true
				}
			}
		}
		for _, cs := range [][]cstCell{rs.BFS, rs.ALS, rs.Imp} {
			for _, c := range cs {
				modelsW[c.Model] = true
			}
		}
	}
	for _, u := range w.unattr {
		for _, c := range u.Cells {
			modelsW[c.Model] = true
		}
	}
	for _, l := range w.refLines() {
		linesW[l.Scope] = true
	}
	wantSet("agents", agentOpts, agentsW)
	wantSet("runs", runOpts, runsW)
	wantSet("models", modelOpts, modelsW)
	wantSet("steps", stepOpts, stepsW)
	wantSet("run_lines", lineOpts, linesW)

	agentDom := append([]string{"", "nosuchagent"}, agentOpts...)
	runDom := append([]string{"", "nosuchrun"}, runOpts...)
	modelDom := append([]string{"", "no-such-model"}, modelOpts...)
	stepDom := append(append([]string{"", "nosuch/step"}, stepOpts...), lineOpts...)
	var instants []time.Time
	for _, row := range w.refRows() {
		instants = append(instants, row.End)
	}
	for _, l := range w.refLines() {
		if l.Legacy {
			instants = append(instants, l.End)
		}
		for _, g := range l.Gaps {
			instants = append(instants, g.End)
		}
	}
	for _, u := range w.unattr {
		instants = append(instants, u.End)
	}
	timeDom := []time.Time{{}}
	for _, at := range instants {
		timeDom = append(timeDom, at, at.Add(-time.Millisecond), at.Add(time.Millisecond))
	}
	type window struct{ since, until time.Time }
	// A --since before every record is the all-time range: anything with an end matches it.
	windows := []window{{}, {since: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}}
	for len(windows) < 9 {
		a, b := timeDom[rng.Intn(len(timeDom))], timeDom[rng.Intn(len(timeDom))]
		if !a.IsZero() && !b.IsZero() && a.After(b) {
			a, b = b, a
		}
		windows = append(windows, window{a, b})
	}

	// Every pair of filters over its whole domain, every agent x model x step triple, the windows
	// alone, then random draws over all six.
	var combos []cstFilter
	for _, s := range stepDom {
		for _, m := range modelDom {
			for _, a := range agentDom {
				combos = append(combos, cstFilter{Agent: a, Model: m, Step: s})
			}
		}
		for _, r := range runDom {
			combos = append(combos, cstFilter{Instance: r, Step: s})
		}
	}
	for _, r := range runDom {
		for _, m := range modelDom {
			combos = append(combos, cstFilter{Instance: r, Model: m})
		}
		for _, a := range agentDom {
			combos = append(combos, cstFilter{Agent: a, Instance: r})
		}
	}
	for _, win := range windows {
		combos = append(combos, cstFilter{Since: win.since, Until: win.until})
	}
	for i := 0; i < 200; i++ {
		win := windows[rng.Intn(len(windows))]
		combos = append(combos, cstFilter{
			Agent: agentDom[rng.Intn(len(agentDom))], Instance: runDom[rng.Intn(len(runDom))],
			Model: modelDom[rng.Intn(len(modelDom))], Step: stepDom[rng.Intn(len(stepDom))],
			Since: win.since, Until: win.until,
		})
	}

	failures := 0
	for _, f := range combos {
		want := cstRefFilter(w, f)
		got := cstObserve(t, cstReportJSON(t, f.args()...))
		if d := cstDiff(want, got); len(d) > 0 {
			failures++
			t.Errorf("seed %d, filter %s: %d differences:\n  %s", seed, f, len(d), strings.Join(d, "\n  "))
			if failures >= 5 {
				t.Fatalf("stopping after %d failing combinations of %d", failures, len(combos))
			}
		}
	}
	t.Logf("seed %d: %d filter combinations compared", seed, len(combos))
}
