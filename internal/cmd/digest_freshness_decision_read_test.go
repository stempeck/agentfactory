package cmd

// #780 Phase 3 (K8, K10): a band or compare payload's read_at
// follows every close its digests could have missed, so a close stamped before read_at is in the
// digests (AC-KR-6 (iv)) even when it lands after its formula was loaded; a digest writer that
// panics flags its formula stale before its close marker is removed; and every no-data answer of
// the admission's loader is said on stderr, so a decision taken blind is not a cold start.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// decisionReadAppendClose appends one closed step_end of formula/step, stamped now, and returns its ts.
func decisionReadAppendClose(t *testing.T, root, agent, formula, step string) string {
	t.Helper()
	peak := int64(40_000)
	ts := time.Now().UTC().Format(telemetry.TimestampLayout)
	ev := telemetry.StepEvent{
		V: telemetry.SchemaVersion, TS: ts, Agent: agent,
		InstanceID: "inst-" + formula + "-" + step, SessionID: "sess-" + formula + "-" + step,
		Model: dfrModel, Verb: "done", Event: telemetry.EventStepEnd, Status: telemetry.StatusClosed,
		Formula: formula, StepID: step, StepLabel: step, DurationMS: 1_000, PeakCtxTokens: &peak,
	}
	if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
		t.Fatalf("appending the %s %s close: %v", formula, step, err)
	}
	return ts
}

// decisionReadClose is one whole close of formula/step the way af done makes it, minus the session: the
// stamped step_end is appended, then the formula's digest is written under its lock.
func decisionReadClose(t *testing.T, root, agent, formula, step string) string {
	t.Helper()
	ts := decisionReadAppendClose(t, root, agent, formula, step)
	if d := updateLearnedDigest(root, telemetry.StepEvent{Formula: formula, TS: ts}, nil); d == nil {
		t.Fatalf("the close of %s %s derived nothing", formula, step)
	}
	if _, ok := dfrDigest(t, root, formula).Lookup(dfrKey(formula, step)); !ok {
		t.Fatalf("the close of %s %s did not save its step; the fixture proves nothing", formula, step)
	}
	return ts
}

// decisionReadBandRuns is the runs band judged the (formula, step) row against: the closed step's baseline
// count in the digest band read. -1 when band printed no such row.
func decisionReadBandRuns(out bandReportJSON, formula, step string) int {
	for _, r := range out.Rows {
		if r.Formula == formula && r.Step == step {
			return r.Runs
		}
	}
	return -1
}

// decisionReadAtNotBefore fails unless the payload's read_at parses and is at or after closeTS.
func decisionReadAtNotBefore(t *testing.T, readAt, closeTS string) {
	t.Helper()
	r, rerr := time.Parse(telemetry.TimestampLayout, readAt)
	c, cerr := time.Parse(telemetry.TimestampLayout, closeTS)
	if rerr != nil || cerr != nil || r.Before(c) {
		t.Fatalf("read_at %q, close ts %q: the fixture needs a close stamped before the read instant", readAt, closeTS)
	}
}

// decisionReadCloseInsideReadClock makes the first read-clock call run close() first: a close stamped,
// written and finished after every digest was loaded and before the read instant is taken.
func decisionReadCloseInsideReadClock(t *testing.T, close func()) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	orig := telemetryReadClock
	telemetryReadClock = func() time.Time {
		if calls.Add(1) == 1 {
			close()
		}
		return time.Now()
	}
	t.Cleanup(func() { telemetryReadClock = orig })
	return &calls
}

// TestDecisionReadAtFollowsEveryLoadedFormulasClose: AC-KR-6 (iv) measures a decision by each
// step's close time against its read instant. A close of a formula band (or compare) has already
// loaded, stamped and written before the read instant, must be in the digest the payload judged
// with.
func TestDecisionReadAtFollowsEveryLoadedFormulasClose(t *testing.T) {
	t.Run("band: a close of an early formula while band waits on a later one", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		dir := config.TelemetryDir(fx.root)
		const fa, fb = "ord-a", "ord-b" // sorted: band loads ord-a first
		seedClosedRun(t, dir, fx.agent, fa, "P1", 1)
		seedClosedRun(t, dir, fx.agent, fb, "P1", 2)
		dfrRebuild(t)

		// A live close of ord-b holds band at ord-b after it has loaded ord-a. The pid is a fake one
		// the liveness seam reports alive; its first check is the signal that band is waiting there.
		const fakePid = 1<<22 + 4321
		entry := dfrWriteMarker(t, fx.root, fb, fakePid, time.Now())
		waiting := make(chan struct{})
		var once sync.Once
		origAlive := digestPidAliveFn
		digestPidAliveFn = func(pid int) bool {
			if pid == fakePid {
				once.Do(func() { close(waiting) })
				return true
			}
			return origAlive(pid)
		}
		t.Cleanup(func() { digestPidAliveFn = origAlive })

		type result struct {
			out bandReportJSON
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := bandReportDTO(fx.root, "", "")
			done <- result{out, err}
		}()
		select {
		case <-waiting:
		case <-time.After(30 * time.Second):
			t.Fatal("band never waited on ord-b's live close; the fixture proves nothing")
		}
		closeTS := decisionReadClose(t, fx.root, fx.agent, fa, "P9")
		if err := os.Remove(entry); err != nil {
			t.Fatalf("ending ord-b's close: %v", err)
		}
		_ = os.Remove(filepath.Dir(entry))

		var got result
		select {
		case got = <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("band did not return after ord-b's close ended")
		}
		if got.err != nil {
			t.Fatalf("band: %v", got.err)
		}
		decisionReadAtNotBefore(t, got.out.ReadAt, closeTS)
		if runs := decisionReadBandRuns(got.out, fa, "P9"); runs != 1 {
			t.Errorf("band judged ord-a P9 on %d runs (want 1): its close was stamped at %s, before read_at %s, while band waited on ord-b, and band's digest of ord-a lacks it (AC-KR-6 (iv))",
				runs, closeTS, got.out.ReadAt)
		}
	})

	t.Run("band: a close between the load and the read instant", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		const fa = "ord-a"
		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, fa, "P1", 1)
		dfrRebuild(t)
		var closeTS string
		calls := decisionReadCloseInsideReadClock(t, func() { closeTS = decisionReadClose(t, fx.root, fx.agent, fa, "P9") })

		out, err := bandReportDTO(fx.root, "", "")
		if err != nil {
			t.Fatalf("band: %v", err)
		}
		if calls.Load() == 0 {
			t.Fatal("band never took its read instant; the fixture proves nothing")
		}
		decisionReadAtNotBefore(t, out.ReadAt, closeTS)
		if runs := decisionReadBandRuns(out, fa, "P9"); runs != 1 {
			t.Errorf("band judged ord-a P9 on %d runs (want 1): its close (ts %s) finished before read_at %s and band's digest lacks it (AC-KR-6 (iv))",
				runs, closeTS, out.ReadAt)
		}
	})

	t.Run("compare: a close between the load and the read instant", func(t *testing.T) {
		resetReportFlags(t)
		root := seedCompareArms(t, isoArmsBefore, isoArmsAfter)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		armTokenomics(t, root, 10, 1)
		dfrRebuild(t)
		stored := dfrDigest(t, root, compareTestFormula)
		key := dfrKey(compareTestFormula, "step-9")
		if _, ok := stored.Lookup(key); ok {
			t.Fatal("the digest already holds step-9; the fixture proves nothing")
		}
		var closeTS string
		calls := decisionReadCloseInsideReadClock(t, func() {
			closeTS = decisionReadClose(t, root, compareTestAgent, compareTestFormula, "step-9")
		})

		out := dfrCompareOut(t, compareTestFormula, compareIDs("b", 5), compareIDs("a", 5))
		if calls.Load() == 0 {
			t.Fatal("compare never took its read instant; the fixture proves nothing")
		}
		m := dfrDecodeMap(t, out)
		if s := dfrString(m, "state"); s == telemetryStateError {
			t.Fatalf("compare: %s", dfrString(m, "error"))
		}
		decisionReadAtNotBefore(t, dfrString(m, "read_at"), closeTS)
		var rows []struct {
			TrustedKeys int `json:"trusted_keys"`
		}
		_ = json.Unmarshal(m["runs"], &rows)
		figure := -1
		for _, r := range rows {
			figure = max(figure, r.TrustedKeys)
		}
		// The control: a compare whose clock runs no close reads the closed step.
		got := dfrMeasure(t, "compare", root, key, [2]string{compareIDs("b", 5), compareIDs("a", 5)})
		want := tokenomics.CoverageJoinEligible(stored, 1) + 1
		if got.Figure != want {
			t.Fatalf("control: a compare after the close reads trusted_keys %d, want %d; the fixture proves nothing", got.Figure, want)
		}
		if figure != want {
			t.Errorf("compare read trusted_keys %d (want %d): a close of its formula (ts %s) finished before read_at %s and its digest lacks it (AC-KR-6 (iv))",
				figure, want, closeTS, dfrString(m, "read_at"))
		}
	})
}

// decisionReadPanicOnce makes the first liveness check of this process's own marker entry panic with
// sentinel. The writer makes that check under the formula's lock, after the close's step_end is on
// disk and before it derives (writeOneLearnedDigest's dead-entry listing): a panic in the digest
// writer.
func decisionReadPanicOnce(t *testing.T, sentinel any) *atomic.Bool {
	t.Helper()
	var fired atomic.Bool
	orig := digestPidAliveFn
	digestPidAliveFn = func(pid int) bool {
		if pid == os.Getpid() && fired.CompareAndSwap(false, true) {
			panic(sentinel)
		}
		return orig(pid)
	}
	t.Cleanup(func() { digestPidAliveFn = orig })
	return &fired
}

func decisionReadRecover(fn func()) (r any) {
	defer func() { r = recover() }()
	fn()
	return nil
}

// TestDigestWriterPanicLeavesFormulaStale: a close whose digest write ended in a panic did not save,
// so its formula is flagged stale before its close marker is removed, and the panic still reaches
// the caller (RL-92).
func TestDigestWriterPanicLeavesFormulaStale(t *testing.T) {
	type sentinelT struct{ s string }

	t.Run("a panic under the writer's lock", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		sentinel := &sentinelT{"writer"}
		m := announceDigestClose(fx.root, formula)
		if m == nil {
			t.Fatal("the close could not announce itself")
		}
		staleAtRemoval := false
		checked := false
		origHook := digestHandOffCheckHook
		digestHandOffCheckHook = func() {
			// decideUnderLock has just removed this close's entry: a loader may now read the file.
			checked = true
			staleAtRemoval = digestIsStale(fx.root, formula)
		}
		t.Cleanup(func() { digestHandOffCheckHook = origHook })
		fired := decisionReadPanicOnce(t, sentinel)

		r := decisionReadRecover(func() { updateLearnedDigest(fx.root, dfrCloseEvent(formula), m) })
		if !fired.Load() {
			t.Fatal("the writer never made its locked liveness check; the fixture proves nothing")
		}
		if r != sentinel {
			t.Fatalf("recovered %v, want the writer's own panic re-raised", r)
		}
		if !digestIsStale(fx.root, formula) {
			t.Error("a digest writer that panicked before its save left no stale flag (RL-92)")
		}
		if checked && !staleAtRemoval {
			t.Error("the close marker was removed before the formula was flagged stale")
		}
		if left := dfrMarkerEntries(t, fx.root, formula); len(left) != 0 {
			t.Errorf("the close marker outlived the panic: %v", left)
		}
		d, err := loadDigestFresh(context.Background(), fx.root, formula)
		if err != nil {
			t.Fatalf("loadDigestFresh: %v", err)
		}
		if _, ok := d.Lookup(key); !ok {
			t.Errorf("after the writer panicked a loader read a digest lacking %+v, a step closed before it (KR-6)", key)
		}
	})

	t.Run("af done whose digest writer panics", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		epic, step := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
		sentinel := &sentinelT{"done"}
		fired := decisionReadPanicOnce(t, sentinel)

		r := decisionReadRecover(func() { _ = runDoneCore(context.Background(), fx.workDir, false, "") })
		if !fired.Load() {
			t.Fatal("af done never reached its digest writer; the fixture proves nothing")
		}
		if r != sentinel {
			t.Fatalf("recovered %v, want the writer's panic re-raised through af done", r)
		}
		records, _, err := telemetry.ReadEvents(config.TelemetryDir(fx.root), telemetry.Filter{Agent: fx.agent})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		var closed telemetry.StepEvent
		for _, rec := range records {
			if rec.Event == telemetry.EventStepEnd {
				closed = rec
			}
		}
		if closed.Formula == "" {
			t.Fatal("the panic came before the step_end append; this subtest is about a panic after it")
		}
		if !digestIsStale(fx.root, closed.Formula) {
			t.Error("af done whose digest writer panicked left no stale flag (RL-92)")
		}
		if left := dfrMarkerEntries(t, fx.root, closed.Formula); len(left) != 0 {
			t.Errorf("the close marker outlived the panic: %v", left)
		}
		d, err := loadDigestFresh(context.Background(), fx.root, closed.Formula)
		if err != nil {
			t.Fatalf("loadDigestFresh: %v", err)
		}
		if _, ok := d.Lookup(keyOf(closed)); !ok {
			t.Errorf("after af done's writer panicked a loader read a digest lacking %+v (KR-6)", keyOf(closed))
		}
	})

	t.Run("af done panicking between its stamp and its digest write", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		formula := closeOneStep(t, fx).Formula
		if formula == "" || digestIsStale(fx.root, formula) {
			t.Fatalf("the warm-up close left formula %q (stale %v); the fixture proves nothing", formula, digestIsStale(fx.root, formula))
		}
		ps := dfrInstallPausingStore(t, fx.mem)
		epic, step := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
		dfrSeedStepStart(t, fx, formula, epic.ID, step.ID)
		sentinel := &sentinelT{"stamp"}
		announced := false
		ps.onPause = func() {
			// Between the stamp and the append (gateFlagsInWindow): the close is announced.
			announced = len(dfrMarkerEntries(t, fx.root, formula)) == 1
			panic(sentinel)
		}
		ps.arm()

		r := decisionReadRecover(func() { _ = runDoneCore(context.Background(), fx.workDir, false, "") })
		if r != sentinel {
			t.Fatalf("recovered %v, want the panic re-raised through af done", r)
		}
		if !announced {
			t.Fatal("the close was not announced at the panic; the fixture proves nothing")
		}
		if !digestIsStale(fx.root, formula) {
			t.Error("af done that panicked after announcing its close and before saving left no stale flag")
		}
		if left := dfrMarkerEntries(t, fx.root, formula); len(left) != 0 {
			t.Errorf("the close marker outlived the panic: %v", left)
		}
	})
}

// TestAdmissionNoDataAnswersWarn: every error the admission's loader answers is the no-data path,
// and each is said on stderr, the rule the wait's warning already keeps; a cold start (no
// digest at all) is not an error and says nothing.
func TestAdmissionNoDataAnswersWarn(t *testing.T) {
	const noData = "this decision uses no learned data"
	ask := func(t *testing.T, ctx context.Context, root, formula string) (learnedStep, string) {
		t.Helper()
		var l learnedStep
		stderr := captureStderr(t, func() { l = learnedFor(ctx, root, formula, "P2", dfrModel) })
		return l, stderr
	}
	wantWarned := func(t *testing.T, l learnedStep, stderr, formula, why string) {
		t.Helper()
		if l.found {
			t.Fatalf("%s: the admission found learned data; the fixture proves nothing", why)
		}
		if !strings.Contains(stderr, noData) || !strings.Contains(stderr, `"`+formula+`"`) {
			t.Errorf("%s: the admission took the no-data path silently (K-11); stderr = %q", why, stderr)
		}
	}

	t.Run("a digest that does not decode", func(t *testing.T) {
		fx, formula, _ := dfrUnrecordedFixture(t)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
		if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt digest: %v", err)
		}
		l, stderr := ask(t, context.Background(), fx.root, formula)
		wantWarned(t, l, stderr, formula, "corrupt digest")
	})

	t.Run("a stale formula whose lock cannot be opened", func(t *testing.T) {
		fx, formula, _ := dfrUnrecordedFixture(t)
		dfrFlagStale(t, fx.root, formula)
		lock := digestLockPath(fx.root, formula)
		if err := os.Remove(lock); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove lock: %v", err)
		}
		if err := os.Symlink(filepath.Join(fx.root, "no-such-dir", "lock"), lock); err != nil {
			t.Fatalf("dangling lock: %v", err)
		}
		l, stderr := ask(t, dfrLifecycleCtx(fx.agent), fx.root, formula)
		wantWarned(t, l, stderr, formula, "lock open error")
	})

	t.Run("a stale formula whose roster cannot be read", func(t *testing.T) {
		fx, formula, _ := dfrUnrecordedFixture(t)
		dfrFlagStale(t, fx.root, formula)
		if err := os.WriteFile(config.AgentsConfigPath(fx.root), []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt roster: %v", err)
		}
		l, stderr := ask(t, context.Background(), fx.root, formula)
		wantWarned(t, l, stderr, formula, "roster read error")
	})

	t.Run("control: a cold start is not an error and says nothing", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		l, stderr := ask(t, context.Background(), fx.root, "never-closed")
		if l.found || stderr != "" {
			t.Errorf("a formula with no digest yet: found=%v stderr=%q; want the silent cold start", l.found, stderr)
		}
	})
}
