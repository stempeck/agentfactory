package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// ltcGenCap is the most bytes the fill writes into one closed generation: the store's rotation
// threshold (recordRotateBytes in internal/telemetry/store.go), which a rotated file never exceeds
// by more than one record.
const ltcGenCap = 10 << 20

// ltcFillAgent is one agent of the synthetic store. The fill stops for the agent once its step
// records reach StepBytes (when set) or its step and cost records together reach TotalBytes (when
// set).
type ltcFillAgent struct {
	Name       string
	StepBytes  int64
	TotalBytes int64
}

// ltcFillSpec describes the whole synthetic store. Every record is stamped inside the last
// thirty days, so no age deletion fires.
type ltcFillSpec struct {
	Agents      []ltcFillAgent
	StepsPerRun int
	Formula     string
	Now         time.Time
}

// ltcFillStats is what the fill wrote: per file kind and agent, the bytes and records, and the
// record count of every closed generation by path (so a test can count what retention deletes).
type ltcFillStats struct {
	StepBytes, CostBytes     map[string]int64
	StepRecords, CostRecords map[string]int
	Steps                    map[string]int // closed steps per agent
	GenRecords               map[string]int // generation path -> records in it
}

func (s ltcFillStats) totalBytes() int64 {
	var n int64
	for _, b := range s.StepBytes {
		n += b
	}
	for _, b := range s.CostBytes {
		n += b
	}
	return n
}

// ltcGenWriter writes one record file as g<seq> generations of at most ltcGenCap bytes, ending in
// the live file. It writes through bufio, never AppendEvent, which would rotate and run retention
// on every call.
type ltcGenWriter struct {
	t       *testing.T
	live    string
	seq     int
	file    *os.File
	buf     *bufio.Writer
	size    int64
	records int
	total   int64
	count   int
	stats   map[string]int
}

func newLtcGenWriter(t *testing.T, live string, stats map[string]int) *ltcGenWriter {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
		t.Fatal(err)
	}
	return &ltcGenWriter{t: t, live: live, stats: stats}
}

// write queues one record. Generations are cut when the next line would pass the cap.
func (w *ltcGenWriter) write(ev telemetry.StepEvent) {
	line, err := json.Marshal(ev)
	if err != nil {
		w.t.Fatal(err)
	}
	line = append(line, '\n')
	if w.file != nil && w.size+int64(len(line)) > ltcGenCap {
		w.closeGen()
	}
	if w.file == nil {
		w.seq++
		f, err := os.Create(w.genPath(w.seq))
		if err != nil {
			w.t.Fatal(err)
		}
		w.file, w.buf, w.size, w.records = f, bufio.NewWriterSize(f, 1<<20), 0, 0
	}
	if _, err := w.buf.Write(line); err != nil {
		w.t.Fatal(err)
	}
	w.size += int64(len(line))
	w.records++
	w.total += int64(len(line))
	w.count++
}

func (w *ltcGenWriter) genPath(seq int) string { return fmt.Sprintf("%s.g%06d", w.live, seq) }

func (w *ltcGenWriter) closeGen() {
	if err := w.buf.Flush(); err != nil {
		w.t.Fatal(err)
	}
	if err := w.file.Close(); err != nil {
		w.t.Fatal(err)
	}
	w.stats[w.genPath(w.seq)] = w.records
	w.file = nil
}

// finish turns the last, partly filled generation into the live file.
func (w *ltcGenWriter) finish() {
	if w.file == nil {
		return
	}
	w.closeGen()
	last := w.genPath(w.seq)
	delete(w.stats, last)
	if err := os.Rename(last, w.live); err != nil {
		w.t.Fatal(err)
	}
}

// ltcBigStoreFill writes a deterministic synthetic store: per agent, runs of StepsPerRun closed
// steps, each run with its instance_start and instance_end, every step and every run-line scope
// committed (one cost_settle per scope; a step's commit holds own, subagent and grading cells),
// so a read folds commits and never falls into in-memory discovery. Cost records come to about
// 2.5 times the step records, the middle of the design's estimate (RL-104). No randomness: the
// figures are arithmetic progressions of the step index.
func ltcBigStoreFill(t *testing.T, dir string, spec ltcFillSpec) ltcFillStats {
	t.Helper()
	st := ltcFillStats{
		StepBytes: map[string]int64{}, CostBytes: map[string]int64{},
		StepRecords: map[string]int{}, CostRecords: map[string]int{},
		Steps: map[string]int{}, GenRecords: map[string]int{},
	}
	for ai, ag := range spec.Agents {
		steps := newLtcGenWriter(t, filepath.Join(dir, "steps", ag.Name+".jsonl"), st.GenRecords)
		costs := newLtcGenWriter(t, filepath.Join(dir, "cost", ag.Name+".jsonl"), st.GenRecords)
		clock := spec.Now.Add(-29 * 24 * time.Hour).Add(time.Duration(ai) * time.Minute)
		tick := func(d time.Duration) time.Time { clock = clock.Add(d); return clock }
		done := func() bool {
			if ag.StepBytes > 0 && steps.total >= ag.StepBytes {
				return true
			}
			return ag.TotalBytes > 0 && steps.total+costs.total >= ag.TotalBytes
		}
		n := 0
		for run := 0; !done(); run++ {
			inst := fmt.Sprintf("af-%s-%06d", ag.Name, run)
			sess := "sess-" + inst
			base := telemetry.StepEvent{V: telemetry.SchemaVersion, Agent: ag.Name, Formula: spec.Formula,
				InstanceID: inst, SessionID: sess, Model: costfxModel, ModelSource: telemetry.ModelSourceModelsJSON}
			rec := func(kind string, ts time.Time, verb string) telemetry.StepEvent {
				ev := base
				ev.Event, ev.TS, ev.Verb = kind, costfxStamp(ts), verb
				return ev
			}
			var costRecs []telemetry.StepEvent
			commit := func(scope, stepID string, start, end time.Time, cells []telemetry.StepEvent) {
				id := fmt.Sprintf("%s-%s-%s", inst, scope, stepID)
				for _, c := range cells {
					c.SettleID = id
					costRecs = append(costRecs, c)
				}
				ev := rec(telemetry.EventCostSettle, end.Add(time.Second), "")
				ev.Scope, ev.StepID, ev.SettleID, ev.CostRule = scope, stepID, id, telemetry.CostRule
				ev.ScopeStartTS, ev.ScopeEndTS, ev.Cells = costfxStamp(start), costfxStamp(end), len(cells)
				costRecs = append(costRecs, ev)
			}

			runStart := tick(time.Second)
			is := rec(telemetry.EventInstanceStart, runStart, "sling")
			is.CostRule = telemetry.CostRule
			steps.write(is)
			var prevEnd time.Time
			for k := 1; k <= spec.StepsPerRun; k++ {
				id := fmt.Sprintf("s%02d", k)
				start := tick(time.Second)
				if k == 1 {
					commit(telemetry.ScopeBeforeFirstStep, "", runStart, start, nil)
				} else {
					commit(telemetry.ScopeBetweenSteps, id, prevEnd, start, nil)
				}
				ss := rec(telemetry.EventStepStart, start, "prime")
				ss.StepID, ss.StepSeq, ss.StepTitle = id, k, "Step "+id
				steps.write(ss)
				end := tick(time.Second)
				se := rec(telemetry.EventStepEnd, end, "done")
				se.StepID, se.StepSeq, se.StepTitle, se.StepLabel = id, k, "Step "+id, "label-"+id
				se.Status, se.CostRule, se.DurationMS, se.VerbMS = telemetry.StatusClosed, telemetry.CostRule, 1000, 40+k
				steps.write(se)
				prevEnd = end
				n++
				var cells []telemetry.StepEvent
				for pi, part := range []string{telemetry.PartOwn, telemetry.PartSubagent, telemetry.PartGrading} {
					c := rec(telemetry.EventCostCell, end.Add(time.Second), "")
					c.Scope, c.StepID, c.Part, c.CostRule = telemetry.ScopeStep, id, part, telemetry.CostRule
					c.ReportedModel, c.Speed, c.ServiceTier = costfxModel, "standard", "standard"
					if part == telemetry.PartGrading {
						c.ReportedModel = costfxGraderModel
					}
					c.RateDay, c.Endpoint = end.Format("2006-01-02"), telemetry.EndpointProvider
					v := int64(n%997 + pi*13 + 1)
					c.InTokens, c.OutTokens, c.CacheReadTokens = i64p(v*10), i64p(v*3), i64p(v*100)
					c.CacheCreationTokens, c.CacheCreation1hTokens = i64p(v*7), i64p(0)
					c.Requests, c.Transcripts, c.ActiveMS = int(v%5)+1, 1, int(v*11)
					cells = append(cells, c)
				}
				commit(telemetry.ScopeStep, id, start, end, cells)
			}
			ie := rec(telemetry.EventInstanceEnd, prevEnd, "done")
			ie.CostRule = telemetry.CostRule
			steps.write(ie)
			commit(telemetry.ScopeAfterLastStep, "", prevEnd, prevEnd, nil)
			for _, c := range costRecs {
				costs.write(c)
			}
		}
		steps.finish()
		costs.finish()
		st.StepBytes[ag.Name], st.StepRecords[ag.Name] = steps.total, steps.count
		st.CostBytes[ag.Name], st.CostRecords[ag.Name] = costs.total, costs.count
		st.Steps[ag.Name] = n
	}
	return st
}

// ltcGenerations lists the closed generations of one record file.
func ltcGenerations(t *testing.T, live string) []string {
	t.Helper()
	gens, err := filepath.Glob(live + ".g*")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(gens)
	return gens
}

// ltcRetained is the retained-size store and the guard deletion its fill made.
type ltcRetained struct {
	f          *costfxFactory
	big        string
	guardSteps int
	guardCost  int
	rec        telemetry.RetentionRecord
}

// ltcRetainedStore fills a store ten times this factory's retained step records (14.3 MB on
// 2026-11-20) plus one agent at the 250 MiB retention guard, and makes the guard delete for real
// on the big agent. gateOn false removes the gate file, so no read trigger can append.
//
// The fill writes several hundred MB, so it runs only with TELEMETRY_BUDGET_FULL=1 (not an AF_
// name: package cmd's TestMain clears those, RL-147). CI's unit job and check 4 set it.
func ltcRetainedStore(t *testing.T, gateOn bool) ltcRetained {
	t.Helper()
	if os.Getenv("TELEMETRY_BUDGET_FULL") != "1" {
		t.Skip("TELEMETRY_BUDGET_FULL is not 1: the read-budget fill writes several hundred MB (RL-104)")
	}
	const big = "budget-big"
	small := []string{"budget-b", "budget-c", "budget-d", "budget-e"}
	f := newCostfxFactory(t, append([]string{big}, small...)...)
	t.Chdir(f.Root)
	// newCostfxFactory has already pointed CLAUDE_CONFIG_DIR at a temp dir.
	if !gateOn {
		if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
			t.Fatal(err)
		}
	}

	const retainedStepBytes = 14_300_000
	spec := ltcFillSpec{StepsPerRun: 20, Formula: costfxFormula, Now: time.Now().UTC()}
	// The big agent's two files together just pass the 250 MiB guard; nothing deletes until the
	// append below rotates its step file.
	spec.Agents = append(spec.Agents, ltcFillAgent{Name: big, TotalBytes: 250<<20 + 1})
	for _, a := range small {
		spec.Agents = append(spec.Agents, ltcFillAgent{Name: a, StepBytes: 10 * retainedStepBytes / int64(len(small)+1)})
	}
	fillStart := time.Now()
	st := ltcBigStoreFill(t, f.TelemetryDir, spec)
	var steps, stepRecs, costRecs int
	var stepBytes int64
	for _, a := range spec.Agents {
		steps += st.Steps[a.Name]
		stepRecs += st.StepRecords[a.Name]
		costRecs += st.CostRecords[a.Name]
		stepBytes += st.StepBytes[a.Name]
	}
	t.Logf("fill: %d agents, %d closed steps, %d step records (%.1f MB), %d cost records, %.1f MiB on disk, in %v; big agent %.1f MiB (steps %.1f + cost %.1f)",
		len(spec.Agents), steps, stepRecs, float64(stepBytes)/1e6, costRecs, float64(st.totalBytes())/(1<<20), time.Since(fillStart),
		float64(st.StepBytes[big]+st.CostBytes[big])/(1<<20), float64(st.StepBytes[big])/(1<<20), float64(st.CostBytes[big])/(1<<20))
	if stepBytes < 10*retainedStepBytes {
		t.Fatalf("fixture: %d bytes of step records, want at least ten times %d", stepBytes, retainedStepBytes)
	}

	// A real guard deletion. Pad the big agent's live step file past the rotation
	// threshold with blank lines (not malformed), then one append rotates it and runs retention,
	// which deletes the oldest generations while the two files exceed 250 MiB.
	stepLive := filepath.Join(f.TelemetryDir, "steps", big+".jsonl")
	costLive := filepath.Join(f.TelemetryDir, "cost", big+".jsonl")
	before := append(ltcGenerations(t, stepLive), ltcGenerations(t, costLive)...)
	info, err := os.Stat(stepLive)
	if err != nil {
		t.Fatal(err)
	}
	pad, err := os.OpenFile(stepLive, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pad.Write(bytes.Repeat([]byte("\n"), int(ltcGenCap-info.Size()+1))); err != nil {
		t.Fatal(err)
	}
	if err := pad.Close(); err != nil {
		t.Fatal(err)
	}
	if err := telemetry.AppendEvent(f.TelemetryDir, telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: telemetry.EventSessionStart, TS: costfxStamp(spec.Now),
		Agent: big, InstanceID: "af-pad", SessionID: "sess-pad", Verb: "prime",
	}); err != nil {
		t.Fatal(err)
	}
	after := map[string]bool{}
	for _, g := range append(ltcGenerations(t, stepLive), ltcGenerations(t, costLive)...) {
		after[g] = true
	}
	var guardSteps, guardCost int
	for _, g := range before {
		if after[g] {
			continue
		}
		if strings.Contains(g, string(filepath.Separator)+"steps"+string(filepath.Separator)) {
			guardSteps += st.GenRecords[g]
		} else {
			guardCost += st.GenRecords[g]
		}
	}
	rec, err := telemetry.ReadRetention(f.TelemetryDir, big)
	if err != nil {
		t.Fatal(err)
	}
	if guardSteps+guardCost == 0 || rec.Steps.DeletedByGuardRecords != guardSteps || rec.Cost.DeletedByGuardRecords != guardCost {
		t.Fatalf("fixture: the guard deleted %d step and %d cost records by the files, retention says %+v; the guard leg never ran as built",
			guardSteps, guardCost, rec)
	}
	t.Logf("guard leg: deleted %d step records and %d cost records (steps guard_hits %d, cost guard_hits %d)",
		guardSteps, guardCost, rec.Steps.GuardHits, rec.Cost.GuardHits)

	return ltcRetained{f: f, big: big, guardSteps: guardSteps, guardCost: guardCost, rec: rec}
}

// ltcHeapCeiling is the most heap a report over the retained-size store may reach. The store is
// about six times reportReadBudget, and a read that held it all peaked at 5.4 GiB of RSS, past the
// 4 GiB a CI runner container has; a read inside the budget stays far below this.
const ltcHeapCeiling = 1536 << 20

// ltcHeapPeak runs fn and returns the largest heap sampled while it ran.
func ltcHeapPeak(fn func()) uint64 {
	runtime.GC()
	var peak atomic.Uint64
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapAlloc > peak.Load() {
				peak.Store(ms.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	fn()
	close(stop)
	<-sampled
	return peak.Load()
}

// ltcAssertPlanHeld checks that the files a report over the whole roster reads fit
// reportReadBudget, and that the store is over it, so the budget is what bounds the read.
func ltcAssertPlanHeld(t *testing.T, f *costfxFactory) {
	t.Helper()
	agents, _, err := costReportAgents(f.Root, "")
	if err != nil {
		t.Fatal(err)
	}
	plan := reportReadPlan(f.TelemetryDir, agents, "")
	var held, total int64
	for _, agent := range agents {
		for _, info := range costHistoryFiles(f.TelemetryDir, agent) {
			total += info.Size()
			if !info.ModTime().Before(plan[agent].cutoff) {
				held += info.Size()
			}
		}
	}
	t.Logf("read plan: %.1f MiB of %.1f MiB on disk (reportReadBudget %d MiB)", float64(held)/(1<<20), float64(total)/(1<<20), reportReadBudget>>20)
	if total <= reportReadBudget || held > reportReadBudget {
		t.Fatalf("read plan holds %d bytes of a %d-byte store; want a store over reportReadBudget %d and a plan inside it", held, total, reportReadBudget)
	}
}

// TestReportReadBudgetAtRetainedSize pins RL-104 with the gate off. The retained-size store is
// several times reportReadBudget, so a full `report --json` reads only the newest files that fit:
// it finishes under reportSelfBound, with its heap under ltcHeapCeiling whatever the store's size,
// and says the rest went unread (degraded, coverage.read_finished false). With the time bound
// lowered below the measured read it returns within the lowered bound plus 200 ms.
// coverage.retention reports the guard deletion with the counts it made (RL-110).
func TestReportReadBudgetAtRetainedSize(t *testing.T) {
	rs := ltcRetainedStore(t, false)
	f, big, guardSteps, guardCost, rec := rs.f, rs.big, rs.guardSteps, rs.guardCost, rs.rec
	ltcAssertPlanHeld(t, f)

	// (1) The full read.
	enableTelemetryJSON(t)
	var (
		out     string
		err     error
		elapsed time.Duration
	)
	peak := ltcHeapPeak(func() {
		t0 := time.Now()
		out, err = runTelemetryJSON(t, "report")
		elapsed = time.Since(t0)
	})
	t.Logf("full report --json: %v (reportSelfBound %v), heap peak %.0f MiB, %d bytes of output", elapsed, reportSelfBound, float64(peak)/(1<<20), len(out))
	if err != nil {
		t.Fatalf("report --json: %v", err)
	}
	if elapsed >= reportSelfBound {
		t.Errorf("a full report took %v, not under reportSelfBound %v (RL-104)", elapsed, reportSelfBound)
	}
	if peak > ltcHeapCeiling {
		t.Errorf("a full report's heap reached %d MiB, over %d MiB: the read is not bounded by reportReadBudget", peak>>20, ltcHeapCeiling>>20)
	}
	payload := ltcBudgetDecode(t, out)
	cov := ltcBudgetCoverage(t, payload)
	if string(cov["read_finished"]) != "false" {
		t.Errorf("coverage.read_finished = %s over a store larger than reportReadBudget, want false", ltcShow(cov["read_finished"]))
	}
	var state string
	_ = json.Unmarshal(payload["state"], &state)
	if state != telemetryStateDegraded {
		t.Errorf("state = %q over a store larger than reportReadBudget, want %q", state, telemetryStateDegraded)
	}
	// RL-110: the report shows the deletion the guard made.
	ltcBudgetAssertGuard(t, cov, big, guardSteps, guardCost, rec)

	// (2) The lowered bound: degraded, read_finished false, within the bound plus 200 ms.
	orig := reportSelfBound
	t.Cleanup(func() { reportSelfBound = orig })
	reportSelfBound = elapsed / 4
	t1 := time.Now()
	out2, err := runTelemetryJSON(t, "report")
	elapsed2 := time.Since(t1)
	t.Logf("report --json with reportSelfBound lowered to %v: %v", reportSelfBound, elapsed2)
	if err != nil {
		t.Fatalf("report --json under the lowered bound: %v", err)
	}
	payload2 := ltcBudgetDecode(t, out2)
	_ = json.Unmarshal(payload2["state"], &state)
	if state != "degraded" {
		t.Errorf("state = %q under a bound below the measured read, want degraded (RL-104)", state)
	}
	cov2 := ltcBudgetCoverage(t, payload2)
	if string(cov2["read_finished"]) != "false" {
		t.Errorf("coverage.read_finished = %s under a bound below the measured read, want false (RL-104)", ltcShow(cov2["read_finished"]))
	}
	// A read that did not finish never presents exact totals, zeros included.
	var totals2 struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(payload2["totals"], &totals2); err != nil {
		t.Errorf("totals under the lowered bound does not decode: %v", err)
	} else if totals2.State == telemetry.CostStateExact {
		t.Errorf("totals.state = exact under a bound below the measured read, want a not-final state")
	}
	if limit := reportSelfBound + 200*time.Millisecond; elapsed2 > limit {
		t.Errorf("the bounded read took %v, more than the lowered bound plus 200 ms (%v) (RL-104)", elapsed2, limit)
	}
	reportSelfBound = orig

	// (3) RL-70's close-path cost at the same size: logged, not asserted.
	t2 := time.Now()
	res, err := writeLearnedDigests(f.Root, costfxFormula, telemetryTimestamp())
	t.Logf("writeLearnedDigests over the same store: %v (err %v, %+v)", time.Since(t2), err, res)
}

// TestReportReadBudgetGateOnAtRetainedSize pins RL-104 under the normal operating condition, the
// gate on, so the read trigger (RL-82) is inside every measurement. Over the retained-size store,
// several times reportReadBudget, each of three successive full `report --json` reads finishes
// under reportSelfBound with its heap under ltcHeapCeiling and coverage.read_finished false, since
// the budget left the oldest files unread; a read that says it finished after the bound is the 502
// the console's 5 s timeout turns it into. Every agent of the store is over costReadFirstPassCap, so
// those reads leave the agents' first passes to af done and the tick. With the cap raised, so the
// trigger does read whole histories, it must still give way to the bound: under a bound lowered
// below its own slice the payload is degraded with read_finished false within the lowered bound
// plus 200 ms. Last, the read bound a whole first pass writes makes the next pass cheap (RL-70).
func TestReportReadBudgetGateOnAtRetainedSize(t *testing.T) {
	rs := ltcRetainedStore(t, true)
	f := rs.f
	ltcAssertPlanHeld(t, f)
	agents := []string{rs.big, "budget-b", "budget-c", "budget-d", "budget-e"}
	enableTelemetryJSON(t)
	origBound, origCap := reportSelfBound, costReadFirstPassCap
	t.Cleanup(func() { reportSelfBound, costReadFirstPassCap = origBound, origCap })
	baseline := runtime.NumGoroutine()

	// read runs one gate-on report --json and checks RL-104's contract: inside the bound plus
	// 200 ms, and never read_finished true past the bound.
	read := func(label string) (time.Duration, string, string, uint64) {
		t.Helper()
		ltcAwaitAbandonedReads(t, baseline)
		var (
			out     string
			err     error
			elapsed time.Duration
		)
		peak := ltcHeapPeak(func() {
			t0 := time.Now()
			out, err = runTelemetryJSON(t, "report")
			elapsed = time.Since(t0)
		})
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		payload := ltcBudgetDecode(t, out)
		var state string
		_ = json.Unmarshal(payload["state"], &state)
		finished := ltcShow(ltcBudgetCoverage(t, payload)["read_finished"])
		t.Logf("%s: %v (reportSelfBound %v), state %s, read_finished %s, heap peak %.0f MiB, %d bytes of output",
			label, elapsed, reportSelfBound, state, finished, float64(peak)/(1<<20), len(out))
		if finished == "true" && elapsed >= reportSelfBound {
			t.Errorf("%s: read_finished true after %v, past reportSelfBound %v: a cut that presents as finished (RL-104)", label, elapsed, reportSelfBound)
		}
		if limit := reportSelfBound + 200*time.Millisecond; elapsed > limit {
			t.Errorf("%s: took %v, more than reportSelfBound plus 200 ms (%v) (RL-104)", label, elapsed, limit)
		}
		return elapsed, state, finished, peak
	}
	noBound := func(when string) {
		t.Helper()
		for _, agent := range agents {
			if _, present, _ := telemetry.ReadCostState(f.TelemetryDir, agent); present {
				t.Fatalf("%s, %s has a read bound, so what follows is not a first read", when, agent)
			}
		}
	}
	for _, agent := range agents {
		if n := costHistoryBytes(f.TelemetryDir, agent); n <= costReadFirstPassCapDefault {
			t.Fatalf("fixture: %s holds %d bytes of records, not over costReadFirstPassCapDefault %d", agent, n, costReadFirstPassCapDefault)
		}
	}

	// The trigger reading whole histories, under a bound shorter than the big agent's takes to
	// read: --agent's pass must be abandoned mid-read rather than awaited, and --instance's search
	// for the agents holding the instance must stop at the deadline too.
	costReadFirstPassCap = 1 << 40
	for _, leg := range []struct{ flag, value string }{
		{"agent", rs.big},
		{"instance", "af-" + rs.big + "-000001"},
	} {
		reportSelfBound = 100 * time.Millisecond
		if err := telemetryCmd.Flags().Set(leg.flag, leg.value); err != nil {
			t.Fatal(err)
		}
		read(fmt.Sprintf("gate-on report --json --%s %s, first pass uncapped", leg.flag, leg.value))
		if err := telemetryCmd.Flags().Set(leg.flag, ""); err != nil {
			t.Fatal(err)
		}
		noBound("after a cut trigger under --" + leg.flag)
	}
	reportSelfBound, costReadFirstPassCap = origBound, origCap

	for pass := 1; pass <= 3; pass++ {
		_, state, finished, peak := read(fmt.Sprintf("gate-on report --json pass %d", pass))
		if finished != "false" || state != telemetryStateDegraded {
			t.Errorf("pass %d: coverage.read_finished = %s (state %s), want false and %s: the store is over reportReadBudget", pass, finished, state, telemetryStateDegraded)
		}
		if peak > ltcHeapCeiling {
			t.Errorf("pass %d: the report's heap reached %d MiB, over %d MiB: the read is not bounded by reportReadBudget", pass, peak>>20, ltcHeapCeiling>>20)
		}
	}
	noBound("after three reads of agents over costReadFirstPassCap")

	// The trigger reading whole histories under a bound below its own slice.
	costReadFirstPassCap = 1 << 40
	reportSelfBound = costReadSettleSlice / 3
	read("gate-on report --json, first pass uncapped, reportSelfBound below the trigger's slice")
	reportSelfBound = origBound

	// RL-70: a whole first pass writes the read bound, and the next pass reads from it.
	ltcAwaitAbandonedReads(t, baseline)
	states, err := filepath.Glob(filepath.Join(f.TelemetryDir, "cost", "*.state"))
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range states {
		if err := os.Remove(st); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range agents {
		var took [2]time.Duration
		for i := range took {
			t0 := time.Now()
			if _, err := settleAgentScopesForRead(f.Root, agent, time.Now().UTC(), time.Now().Add(time.Minute)); err != nil {
				t.Fatalf("%s pass %d: %v", agent, i+1, err)
			}
			took[i] = time.Since(t0)
			if _, present, _ := telemetry.ReadCostState(f.TelemetryDir, agent); !present {
				t.Errorf("%s: a whole read-trigger pass with no bound to start from left none (RL-70)", agent)
			}
		}
		t.Logf("%s read-trigger pass: first %v, then %v from the bound it wrote", agent, took[0], took[1])
		if took[1] > took[0]/2 {
			t.Errorf("%s: the pass from the read bound took %v, not under half the whole first pass's %v (RL-70)", agent, took[1], took[0])
		}
	}
}

// ltcAwaitAbandonedReads waits for the reads a cut report abandoned to end. A real report exits
// after its payload and takes them with it; in a test they would run on into the next measured
// read, charging it their CPU and holding their memory beside its own.
func ltcAwaitAbandonedReads(t *testing.T, baseline int) {
	t.Helper()
	for end := time.Now().Add(time.Minute); runtime.NumGoroutine() > baseline; {
		if time.Now().After(end) {
			t.Fatalf("%d goroutines still running a minute after the cut reads, %d before them", runtime.NumGoroutine(), baseline)
		}
		time.Sleep(50 * time.Millisecond)
	}
	runtime.GC()
}

func ltcBudgetDecode(t *testing.T, out string) map[string]json.RawMessage {
	t.Helper()
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &payload); err != nil {
		t.Fatalf("report --json is not a JSON object: %v (first 300 bytes: %.300s)", err, out)
	}
	return payload
}

func ltcBudgetCoverage(t *testing.T, payload map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	raw, ok := payload["coverage"]
	if !ok {
		t.Errorf("report --json has no coverage key (RL-104 reads read_finished from it)")
		return nil
	}
	var cov map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cov); err != nil {
		t.Errorf("coverage is not an object: %v", err)
	}
	return cov
}

// ltcBudgetAssertGuard checks the big agent's coverage.retention entry against the deletion the
// guard made and against the retention record.
func ltcBudgetAssertGuard(t *testing.T, cov map[string]json.RawMessage, agent string, guardSteps, guardCost int, rec telemetry.RetentionRecord) {
	t.Helper()
	raw, ok := cov["retention"]
	if !ok {
		t.Errorf("coverage has no retention key, so the guard deletion of %d step and %d cost records is unreported (RL-110)", guardSteps, guardCost)
		return
	}
	var entries []struct {
		Agent string `json:"agent"`
		Steps struct {
			Age   *int `json:"deleted_by_age_records"`
			Guard *int `json:"deleted_by_guard_records"`
			Hits  *int `json:"guard_hits"`
		} `json:"steps"`
		Cost struct {
			Age   *int `json:"deleted_by_age_records"`
			Guard *int `json:"deleted_by_guard_records"`
			Hits  *int `json:"guard_hits"`
		} `json:"cost"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Errorf("coverage.retention is not a list of entries: %v (%s)", err, raw)
		return
	}
	eq := func(label string, got *int, want int) {
		if got == nil || *got != want {
			v := "<absent>"
			if got != nil {
				v = fmt.Sprint(*got)
			}
			t.Errorf("coverage.retention[%s].%s = %s, want %d", agent, label, v, want)
		}
	}
	for _, e := range entries {
		if e.Agent != agent {
			continue
		}
		eq("steps.deleted_by_guard_records", e.Steps.Guard, guardSteps)
		eq("cost.deleted_by_guard_records", e.Cost.Guard, guardCost)
		eq("steps.guard_hits", e.Steps.Hits, rec.Steps.GuardHits)
		eq("cost.guard_hits", e.Cost.Hits, rec.Cost.GuardHits)
		eq("steps.deleted_by_age_records", e.Steps.Age, 0)
		eq("cost.deleted_by_age_records", e.Cost.Age, 0)
		return
	}
	t.Errorf("coverage.retention has no entry for %s, whose guard deletion removed %d step and %d cost records (RL-110)", agent, guardSteps, guardCost)
}

// TestReportReadBudgetReadsNewestFiles pins reportReadBudget: a read holds the newest record files
// that fit the budget, leaves the older ones unread and says so (read_finished false, degraded,
// and the table's note), while --agent budgets that agent's own files, so a narrowed read of the
// agent the roster's budget left out reads it whole.
func TestReportReadBudgetReadsNewestFiles(t *testing.T) {
	const older, newer = "budget-old", "budget-new"
	f := newCostfxFactory(t, older, newer)
	t.Chdir(f.Root)
	if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
		t.Fatal(err)
	}
	st := ltcBigStoreFill(t, f.TelemetryDir, ltcFillSpec{StepsPerRun: 5, Formula: costfxFormula, Now: time.Now().UTC(),
		Agents: []ltcFillAgent{{Name: older, StepBytes: 50_000}, {Name: newer, StepBytes: 100_000}}})
	for agent, age := range map[string]time.Duration{older: 48 * time.Hour, newer: time.Hour} {
		mtime := time.Now().Add(-age)
		for _, sub := range []string{"steps", "cost"} {
			if err := os.Chtimes(filepath.Join(f.TelemetryDir, sub, agent+".jsonl"), mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
	}
	enableTelemetryJSON(t)
	orig := reportReadBudget
	t.Cleanup(func() { reportReadBudget = orig })

	report := func(label string) (finished, state string, rows map[string]int) {
		t.Helper()
		out, err := runTelemetryJSON(t, "report")
		if err != nil {
			t.Fatalf("%s: report --json: %v", label, err)
		}
		payload := ltcBudgetDecode(t, out)
		_ = json.Unmarshal(payload["state"], &state)
		var list []struct {
			Agent string `json:"agent"`
		}
		if err := json.Unmarshal(payload["rows"], &list); err != nil {
			t.Fatalf("%s: rows: %v", label, err)
		}
		rows = map[string]int{}
		for _, r := range list {
			rows[r.Agent]++
		}
		return ltcShow(ltcBudgetCoverage(t, payload)["read_finished"]), state, rows
	}

	finished, _, whole := report("under the budget")
	if finished != "true" || whole[older] == 0 || whole[newer] == 0 {
		t.Fatalf("under the default budget: read_finished %s, rows %v; want true with rows of both agents", finished, whole)
	}

	reportReadBudget = st.StepBytes[newer] + st.CostBytes[newer]
	finished, state, rows := report("budget holding the newer agent alone")
	if finished != "false" || state != telemetryStateDegraded {
		t.Errorf("over the budget: read_finished %s, state %q; want false and %q", finished, state, telemetryStateDegraded)
	}
	if rows[older] != 0 || rows[newer] != whole[newer] {
		t.Errorf("over the budget: rows %v; want none of %s (older than every file that fits) and all %d of %s", rows, older, whole[newer], newer)
	}
	table, err := formatTelemetryReport(f.Root, telemetryReportFilter{}, time.Now().UTC(), time.Now().Add(reportSelfBound))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(table, "more than one read holds") {
		t.Errorf("the table does not say the budget left records unread:\n%s", table)
	}

	if err := telemetryCmd.Flags().Set("agent", older); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetryCmd.Flags().Set("agent", "") })
	finished, _, rows = report("--agent " + older)
	if finished != "true" || rows[older] != whole[older] {
		t.Errorf("--agent %s under the same budget: read_finished %s, rows %v; want true and all %d of its rows, read from its own budget",
			older, finished, rows, whole[older])
	}
}
