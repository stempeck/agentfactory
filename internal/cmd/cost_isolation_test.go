package cmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/statusline"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

var isoCostKinds = map[string]bool{
	telemetry.EventCostCell: true, telemetry.EventCostSettle: true, telemetry.EventCostBoundary: true,
}

// isoCostDirAllowlist is the list of internal/telemetry functions that may name the cost
// directory. Only the names that exist at RED time are listed; the retention functions and the
// cost/<agent>.state read and write functions are named by role, so GREEN adds their real
// names here. Every step-file reader (ReadEvents, countUnexported, Stats, the cursor functions) stays off it.
var isoCostDirAllowlist = map[string]bool{
	"costPath":        true,
	"AppendCostEvent": true,
	"ReadCostEvents":  true,
	"maybeRotate":     true,
	"RecordAgents":    true,
	"retentionCutoff": true,
	"applyRetention":  true,
	"costStatePath":   true,
	"ReadCostState":   true,
	"WriteCostState":  true,
}

func isoKindsIn(t *testing.T, path string) []string {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer fh.Close()
	var kinds []string
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Errorf("%s: unparseable line %q: %v", path, line, err)
			continue
		}
		kinds = append(kinds, rec.Event)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

func isoCostRef(n ast.Node) string {
	switch x := n.(type) {
	case *ast.Ident:
		if x.Name == "costPath" || x.Name == "costSubdir" {
			return x.Name
		}
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return ""
		}
		if v, err := strconv.Unquote(x.Value); err == nil && (v == "cost" || strings.HasPrefix(v, "cost/") || strings.Contains(v, "/cost")) {
			return x.Value
		}
	}
	return ""
}

// TestStepFileReadersIgnoreCostFile pins RL-69/RL-18: cost records live only in cost/, lifecycle
// records only in steps/, and no telemetry function outside the allowlist can reach the cost directory.
func TestStepFileReadersIgnoreCostFile(t *testing.T) {
	t.Run("a settled run with a bead-close boundary keeps the two files disjoint", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		t0 := costfxT0
		r := f.run("alpha", "i-iso")
		r.instanceStart(t0)
		r.sessionStart(t0.Add(time.Second), "sess-iso")
		r.stepStart(t0.Add(10*time.Second), "bd-1", 1, "sess-iso")
		f.seedCost(r.boundary(t0.Add(5*time.Minute), "bead close", telemetry.ScopeStep, "bd-1"))
		r.step(t0.Add(6*time.Minute), t0.Add(9*time.Minute), "bd-2", 2, "sess-iso")
		r.instanceEnd(t0.Add(9*time.Minute+time.Second), "sess-iso")
		u := costfxU(10, 20, 300, 40, 5)
		f.pane("alpha", "sess-iso", t0.Add(10*time.Minute),
			costfxPrompt(t0.Add(11*time.Second), "go"),
			costfxAsst("msg-iso-1", t0.Add(time.Minute), costfxModel, "end_turn", u),
			costfxAsst("msg-iso-2", t0.Add(7*time.Minute), costfxModel, "end_turn", u),
			costfxHostEnd())
		f.settle("alpha", t0.Add(2*time.Hour))

		stepFiles, _ := filepath.Glob(filepath.Join(f.TelemetryDir, "steps", "*"))
		for _, p := range stepFiles {
			for _, k := range isoKindsIn(t, p) {
				if isoCostKinds[k] {
					t.Errorf("%s holds a %s record; cost records go to cost/ only", p, k)
				}
			}
		}
		costFiles, _ := filepath.Glob(filepath.Join(f.TelemetryDir, "cost", "*.jsonl*"))
		costRecords := 0
		for _, p := range costFiles {
			for _, k := range isoKindsIn(t, p) {
				costRecords++
				if !isoCostKinds[k] {
					t.Errorf("%s holds a %s record; lifecycle records go to steps/ only", p, k)
				}
			}
		}
		if costRecords == 0 {
			t.Error("no cost record was written, so the disjointness above was never exercised")
		}
	})

	t.Run("only the allowlisted telemetry functions name the cost directory", func(t *testing.T) {
		files, err := filepath.Glob(filepath.Join("..", "telemetry", "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		allowedRefs := map[string]int{}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			for _, decl := range parsed.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					ast.Inspect(d.Body, func(n ast.Node) bool {
						if ref := isoCostRef(n); ref != "" {
							if isoCostDirAllowlist[d.Name.Name] {
								allowedRefs[d.Name.Name]++
							} else {
								t.Errorf("%s: %s references %s; only %v may reach cost/", path, d.Name.Name, ref, isoCostDirAllowlist)
							}
						}
						return true
					})
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for i, v := range vs.Values {
							declaresSubdir := i < len(vs.Names) && vs.Names[i].Name == "costSubdir"
							ast.Inspect(v, func(n ast.Node) bool {
								if ref := isoCostRef(n); ref != "" && !declaresSubdir {
									t.Errorf("%s: a package-level value references %s outside any allowlisted function", path, ref)
								}
								return true
							})
						}
					}
				}
			}
		}
		for _, fn := range []string{"AppendCostEvent", "ReadCostEvents"} {
			if allowedRefs[fn] == 0 {
				t.Errorf("%s never names the cost path, so the scan above found nothing it was meant to allow", fn)
			}
		}
	})
}

// isoSeedArms is seedCompareArms' run loop without its root setup, so the arms can be written after
// the test has arranged an age deletion.
func isoSeedArms(t *testing.T, dir string, before, after []int64) {
	t.Helper()
	for i, metric := range before {
		seedCompareRun(t, dir, compareRun{id: fmt.Sprintf("af-b%d", i), metric: metric, digest: "digest-f", state: telemetry.TokenomicsStateOff})
	}
	for i, metric := range after {
		seedCompareRun(t, dir, compareRun{id: fmt.Sprintf("af-a%d", i), metric: metric, digest: "digest-f", state: telemetry.TokenomicsStateOn})
	}
}

func isoBandJSON(t *testing.T) string {
	t.Helper()
	enableTelemetryJSON(t)
	out, err := runTelemetryJSON(t, "band")
	if err != nil {
		t.Fatalf("band --json: %v", err)
	}
	return strings.TrimSpace(out)
}

var isoArmsBefore = []int64{1000, 1010, 990, 1005, 995}
var isoArmsAfter = []int64{800, 810, 790, 805, 795}

// TestRetentionAgeDeletionIsNotLoss: an age deletion is retention, counted apart from loss, so band
// and compare do not report degraded for it (RL-70). internal/cmd cannot lower rotateAtBytes or move
// retentionNow, so the deletion is reached for real: a 14-month-old closed generation, a live file
// padded past rotateAtBytes with blank lines (which are not malformed), and one append.
func TestRetentionAgeDeletionIsNotLoss(t *testing.T) {
	root := setupTestFactoryForPrime(t)
	t.Chdir(root)
	seedTelemetryGate(t, root)
	dir := config.TelemetryDir(root)
	agent := compareTestAgent
	live := filepath.Join(dir, "steps", agent+".jsonl")
	oldGen := live + ".g000001"

	old := time.Now().UTC().AddDate(0, -14, 0)
	for i := 0; i < 3; i++ {
		if err := telemetry.AppendEvent(dir, telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd, TS: costfxStamp(old.Add(time.Duration(i) * time.Minute)),
			Agent: agent, Formula: compareTestFormula, InstanceID: "af-old", StepID: fmt.Sprintf("bd-old-%d", i),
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
	if err := telemetry.AppendEvent(dir, telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: telemetry.EventSessionStart, TS: telemetryTimestamp(),
		Agent: agent, InstanceID: "af-pad", SessionID: "sess-pad", Verb: "prime",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(oldGen); !os.IsNotExist(err) {
		t.Errorf("the 14-month-old generation %s survived the rotation (stat err = %v); the age rule never ran", oldGen, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "retention", agent+".json")); err != nil {
		t.Errorf("no retention record after an age deletion: %v", err)
	}

	isoSeedArms(t, dir, isoArmsBefore, isoArmsAfter)
	var band bandReportJSON
	if err := json.Unmarshal([]byte(isoBandJSON(t)), &band); err != nil {
		t.Fatal(err)
	}
	if band.State == "degraded" {
		t.Errorf("band state = degraded after an age deletion; retention is not loss")
	}
	if cmp := runCompareJSON(t); cmp.State == "degraded" {
		t.Errorf("compare state = degraded after an age deletion; retention is not loss")
	}
	stats, err := telemetry.Stats(dir, agent)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Dropped != 0 || stats.DroppedUnexported != 0 {
		t.Errorf("Dropped = %d, DroppedUnexported = %d after an age deletion, want 0 and 0", stats.Dropped, stats.DroppedUnexported)
	}
}

func isoWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func isoStatePath(f *costfxFactory, agent string) string {
	return filepath.Join(f.TelemetryDir, "cost", agent+".state")
}

// isoReadFrom reads cost/<agent>.state ({"v":1,"read_from":"<TimestampLayout>"}).
func isoReadFrom(t *testing.T, f *costfxFactory, agent string) (time.Time, bool) {
	t.Helper()
	raw, err := os.ReadFile(isoStatePath(f, agent))
	if err != nil {
		t.Errorf("no settle state after a pass: %v", err)
		return time.Time{}, false
	}
	var st struct {
		V        int    `json:"v"`
		ReadFrom string `json:"read_from"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Errorf("settle state %q: %v", raw, err)
		return time.Time{}, false
	}
	ts, err := time.Parse(telemetry.TimestampLayout, st.ReadFrom)
	if err != nil {
		t.Errorf("read_from %q: %v", st.ReadFrom, err)
		return time.Time{}, false
	}
	return ts, true
}

// TestDeletedCommitNeverReopensScope: a scope closed at or before the cost file's deleted_through_ts
// is history_expired, never re-committed transcript_expired over the commit the deletion took (RL-70).
func TestDeletedCommitNeverReopensScope(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	t0 := costfxT0
	expired := f.run("alpha", "i-old")
	expired.instanceStart(t0)
	expired.sessionStart(t0.Add(time.Second), "sess-old")
	expired.step(t0.Add(10*time.Second), t0.Add(10*time.Minute), "bd-old", 1, "sess-old")
	expired.instanceEnd(t0.Add(10*time.Minute+time.Second), "sess-old")

	control := f.run("alpha", "i-new")
	control.instanceStart(t0.Add(30 * time.Minute))
	control.sessionStart(t0.Add(30*time.Minute+time.Second), "sess-new")
	control.step(t0.Add(30*time.Minute+10*time.Second), t0.Add(40*time.Minute), "bd-new", 1, "sess-new")
	control.instanceEnd(t0.Add(40*time.Minute+time.Second), "sess-new")

	// The recorded directory exists and holds neither session, so a settle that ignored the
	// deletion boundary would commit the old scopes transcript_expired rather than leave them.
	if err := os.MkdirAll(f.projectDir("alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Through the old run's end (the next instance_start), so every scope of it, after_last_step
	// included, closed at or before the deletion; the control step closes after it.
	isoWriteJSON(t, filepath.Join(f.TelemetryDir, "retention", "alpha.json"), map[string]any{
		"v":     1,
		"steps": map[string]any{},
		"cost": map[string]any{
			"deleted_by_age_records": 4, "deleted_by_age_generations": 1,
			"deleted_through_ts": costfxStamp(t0.Add(30 * time.Minute)),
		},
	})

	f.settle("alpha", t0.Add(3*time.Hour))

	recs := f.cost("alpha")
	for _, ev := range wrOfKind(recs, telemetry.EventCostSettle) {
		if ev.InstanceID == "i-old" {
			t.Errorf("a scope of the run whose commits were age-deleted was committed again: %+v", ev)
		}
	}
	got, ok := costfxFold(recs)[costfxScopeKey{Instance: "i-new", Scope: telemetry.ScopeStep, StepID: "bd-new"}]
	if !ok || got.Reason != telemetry.CostReasonTranscriptExpired {
		t.Errorf("control: the step closed after deleted_through_ts was not committed %s (found=%v reason=%q)",
			telemetry.CostReasonTranscriptExpired, ok, got.Reason)
	}
	if readFrom, ok := isoReadFrom(t, f, "alpha"); ok && !readFrom.After(t0.Add(10*time.Minute)) {
		t.Errorf("read_from = %s still covers the history-expired scope; it would be re-read on every pass", costfxStamp(readFrom))
	}
}

// TestSettleReadsFromStateBound: each pass ends by writing cost/<agent>.state's read_from, and the
// next pass skips closed generations older than it (RL-70).
func TestSettleReadsFromStateBound(t *testing.T) {
	t.Run("with no state the pass writes read_from at the open run's start", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		t0 := costfxT0

		// A pre-upgrade run with no instance_start, in a worktree since removed and with no recorded
		// transcript_dir: its step is pending only as transcript_not_found and must not widen read_from.
		gone := f.run("alpha", "i-gone")
		gone.WorktreeID, gone.TranscriptDir = "wt-gone", ""
		gone.step(t0.Add(time.Hour), t0.Add(time.Hour+5*time.Minute), "bd-gone", 1, "sess-gone")

		// A run whose only owed scope (before_first_step; the rest are legacy) is committed and past the
		// force horizon.
		done := f.run("alpha", "i-done")
		done.Legacy = true
		withRule := func(ev *telemetry.StepEvent) { ev.CostRule = telemetry.CostRule }
		done.instanceStart(t0.Add(2*time.Hour), withRule)
		done.sessionStart(t0.Add(2*time.Hour+time.Second), "sess-done")
		done.step(t0.Add(2*time.Hour+time.Minute), t0.Add(2*time.Hour+5*time.Minute), "bd-done", 1, "sess-done")
		done.instanceEnd(t0.Add(2*time.Hour+6*time.Minute), "sess-done")
		f.seedCost(done.settleRec(t0.Add(3*time.Hour), telemetry.ScopeBeforeFirstStep, "", "settle-done",
			t0.Add(2*time.Hour), t0.Add(2*time.Hour+time.Minute), 0, ""))

		tsB := t0.Add(10 * time.Hour)
		live := f.run("alpha", "i-live")
		live.instanceStart(tsB)
		live.sessionStart(tsB.Add(time.Second), "sess-live")
		live.stepStart(tsB.Add(10*time.Second), "bd-live", 1, "sess-live")
		f.pane("alpha", "sess-live", tsB.Add(2*time.Minute),
			costfxPrompt(tsB.Add(11*time.Second), "go"),
			costfxAsst("msg-live-1", tsB.Add(time.Minute), costfxModel, "tool_use", costfxU(10, 20, 300, 40, 5)))

		f.settle("alpha", tsB.Add(time.Hour))
		if readFrom, ok := isoReadFrom(t, f, "alpha"); ok && !readFrom.Equal(tsB) {
			t.Errorf("read_from = %s, want the in-progress run's instance_start %s", costfxStamp(readFrom), costfxStamp(tsB))
		}
	})

	t.Run("a state bound skips generations closed before it", func(t *testing.T) {
		f := newCostfxFactory(t, "alpha")
		t0 := costfxT0
		oldStep := trigFinishedRun(f, "alpha", "i-old", "sess-old", t0)
		liveFile := filepath.Join(f.TelemetryDir, "steps", "alpha.jsonl")
		gen := liveFile + ".g000001"
		if err := os.Rename(liveFile, gen); err != nil {
			t.Fatal(err)
		}
		costfxSetMtime(t, gen, t0.Add(time.Hour))

		tsB := t0.Add(10 * time.Hour)
		live := f.run("alpha", "i-live")
		live.instanceStart(tsB)
		live.sessionStart(tsB.Add(time.Second), "sess-live")
		live.stepStart(tsB.Add(10*time.Second), "bd-live", 1, "sess-live")
		isoWriteJSON(t, isoStatePath(f, "alpha"), map[string]any{"v": 1, "read_from": costfxStamp(tsB)})

		f.settle("alpha", tsB.Add(time.Hour))
		if trigCommitted(f.cost("alpha"), oldStep) {
			t.Errorf("the old run in a generation closed before read_from was read and committed")
		}

		if err := os.Remove(isoStatePath(f, "alpha")); err != nil {
			t.Fatal(err)
		}
		f.settle("alpha", tsB.Add(time.Hour+time.Minute))
		if !trigCommitted(f.cost("alpha"), oldStep) {
			t.Errorf("control: with no state the old run %+v was not committed, so the bound above proves nothing", oldStep)
		}
	})
}

// TestDecisionOutputUnchangedByCostRecords: band, compare and admission read no cost record, so
// cost records naming the very runs and sessions they judge move none of their bytes (RL-18, DD:918).
func TestDecisionOutputUnchangedByCostRecords(t *testing.T) {
	root := seedCompareArms(t, isoArmsBefore, isoArmsAfter)
	// RL-109: band and compare stamp read_at from telemetryReadClock; fixed so the byte comparison sees
	// only what the cost records could change.
	dfrFixReadClock(t, time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))
	cfg := costfxGateOn(t, root)
	armTokenomics(t, root, 10, 1)
	agent := compareTestAgent
	workDir := config.AgentDir(root, agent)
	seedAppetite(t, root, compareTestFormula, "step-1", "fable-5", 150000, 3)
	f := wrFactoryAt(t, root, cfg, map[string]string{agent: workDir})

	capture := func() (string, string, string, [32]byte) {
		t.Helper()
		band := isoBandJSON(t)
		cmp, err := json.Marshal(runCompareJSON(t))
		if err != nil {
			t.Fatal(err)
		}
		startupCfg, err := config.LoadStartupConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		adm := stepAdmission(context.Background(), root, workDir, agent, compareTestFormula, "step-1", statusline.ChannelReading{},
			startupCfg.Tokenomics, startupCfg.Recovery.ContextThresholdPct, nil)
		steps, err := os.ReadFile(wrStepsPath(root, agent))
		if err != nil {
			t.Fatal(err)
		}
		return band, string(cmp), fmt.Sprintf("%#v", adm), sha256.Sum256(steps)
	}
	band0, cmp0, adm0, steps0 := capture()
	if band1, cmp1, adm1, _ := capture(); band1 != band0 || cmp1 != cmp0 || adm1 != adm0 {
		t.Fatal("two captures with nothing changed differ; the comparison below would be noise")
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	var seeds []telemetry.StepEvent
	for _, inst := range []string{"af-b0", "af-a0"} {
		r := f.run(agent, inst)
		r.Formula = compareTestFormula
		cell := r.cell(now, telemetry.ScopeStep, "bd-0", telemetry.PartOwn, "settle-"+inst, costfxTokens{In: 5_000_000, Out: 900_000, Requests: 7})
		cell.SessionID = "sess-x"
		settle := r.settleRec(now, telemetry.ScopeStep, "bd-0", "settle-"+inst, now.Add(-time.Hour), now.Add(-30*time.Minute), 1, "")
		settle.SessionID = "sess-x"
		boundary := r.boundary(now, "bead close", telemetry.ScopeStep, "bd-1")
		boundary.SessionID = "sess-x"
		seeds = append(seeds, cell, settle, boundary)
	}
	f.seedCost(seeds...)
	f.settle(agent, now)
	if len(f.cost(agent)) == 0 {
		t.Fatal("no cost record is on disk, so the comparison below proves nothing")
	}

	band2, cmp2, adm2, steps2 := capture()
	if band2 != band0 {
		t.Errorf("band output moved:\n before %s\n after  %s", band0, band2)
	}
	if cmp2 != cmp0 {
		t.Errorf("compare output moved:\n before %s\n after  %s", cmp0, cmp2)
	}
	if adm2 != adm0 {
		t.Errorf("admission moved:\n before %s\n after  %s", adm0, adm2)
	}
	if steps2 != steps0 {
		t.Error("steps/ bytes changed; the settle wrote into the lifecycle log")
	}
}
