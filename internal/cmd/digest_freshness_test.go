package cmd

// Check 5 of #780 Phase 3 (K8, K10): every decision reads a learned digest that includes every step
// closed before it. The close announces itself in digest-state/<formula>.closing/ before its stamp,
// writers of one formula take turns under digest-state/<formula>.lock, a dead or failed writer leaves
// the formula stale, and band and compare say which basis they read and when.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/statusline"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// The re-exec children's environment. Every name starts with AF_TEST_, the one prefix
// NeutralizeAFEnv keeps, so it survives the child's TestMain.
const (
	dfrDecideRootEnv  = "AF_TEST_DIGEST_DECIDE_ROOT"
	dfrDecideWorkEnv  = "AF_TEST_DIGEST_DECIDE_WORKDIR"
	dfrDecideKindEnv  = "AF_TEST_DIGEST_DECIDE_KIND"
	dfrDecideKeyEnv   = "AF_TEST_DIGEST_DECIDE_KEY"
	dfrDecideIDsEnv   = "AF_TEST_DIGEST_DECIDE_IDS"
	dfrDecideOutEnv   = "AF_TEST_DIGEST_DECIDE_OUT"
	dfrDecideBoundEnv = "AF_TEST_DIGEST_DECIDE_BOUND_MS"
	dfrDecideTSEnv    = "AF_TEST_DIGEST_DECIDE_TS"
	dfrCrashRootEnv   = "AF_TEST_DIGEST_CRASH_ROOT"
	dfrCrashWorkEnv   = "AF_TEST_DIGEST_CRASH_WORKDIR"

	dfrCrashExitCode   = 7
	dfrNoPauseExitCode = 3
	dfrModel           = "fable-5"
)

// dfrInProgress is the no-verdict error band and compare give when the wait runs out.
func dfrInProgress(formula string) string {
	return fmt.Sprintf("a close of formula %q is in progress; no verdict", formula)
}

// dfrPausingStore parks the one List on the close path that carries CreatedAfter: gateFlagsInWindow,
// which runs after the step_end stamp and before the record is appended (done.go). It is one-shot:
// arm() arms the next such List only.
type dfrPausingStore struct {
	issuestore.Store
	mu         sync.Mutex
	armed      bool
	onPause    func()
	paused     chan struct{}
	release    chan struct{}
	relOnce    sync.Once
	pausedOnce sync.Once
}

func (s *dfrPausingStore) arm() {
	s.mu.Lock()
	s.armed = true
	s.mu.Unlock()
}

func (s *dfrPausingStore) List(ctx context.Context, f issuestore.Filter) ([]issuestore.Issue, error) {
	if f.CreatedAfter != "" {
		s.mu.Lock()
		armed := s.armed
		s.armed = false
		s.mu.Unlock()
		if armed {
			if s.onPause != nil {
				s.onPause()
			}
			s.pausedOnce.Do(func() { close(s.paused) })
			select {
			case <-s.release:
			case <-ctx.Done():
			}
		}
	}
	return s.Store.List(ctx, f)
}

func (s *dfrPausingStore) unpause() { s.relOnce.Do(func() { close(s.release) }) }

func (s *dfrPausingStore) waitPaused(d time.Duration) bool {
	select {
	case <-s.paused:
		return true
	case <-time.After(d):
		return false
	}
}

// dfrInstallPausingStore wraps the memstore behind both issue-store seams, exactly as installMemStore
// does, and always releases the pause at cleanup so no parked close outlives its test.
func dfrInstallPausingStore(t *testing.T, mem *memstore.Store) *dfrPausingStore {
	t.Helper()
	ps := &dfrPausingStore{Store: mem, paused: make(chan struct{}), release: make(chan struct{})}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(string, string) (issuestore.Store, error) { return ps, nil }
	newIssueStoreAt = func(string, string) (issuestore.Store, error) { return ps, nil }
	t.Cleanup(func() {
		ps.unpause()
		newIssueStore, newIssueStoreAt = orig, origAt
	})
	return ps
}

// dfrNewFactory is a lifecycle fixture with a temp CLAUDE_CONFIG_DIR (RL-10) and, optionally, the gate on.
func dfrNewFactory(t *testing.T, gate bool) lifecycleFixture {
	t.Helper()
	resetReportFlags(t)
	fx := newLifecycleFixture(t)
	t.Setenv(claudeConfigDirEnv, t.TempDir())
	if gate {
		gateOn(t, fx.root)
	}
	return fx
}

// dfrSeedStepStart writes the opening record of a step, without which gateFlagsInWindow has no window
// and never reaches the store.
func dfrSeedStepStart(t *testing.T, fx lifecycleFixture, formula, instanceID, stepID string) {
	t.Helper()
	ev := telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
		TS:    time.Now().UTC().Add(-time.Minute).Format(telemetry.TimestampLayout),
		Agent: fx.agent, Formula: formula, InstanceID: instanceID, StepID: stepID,
		StepTitle: "Step 1", SessionID: "sess-dfr", Verb: "prime",
	}
	if err := telemetry.AppendEvent(config.TelemetryDir(fx.root), ev); err != nil {
		t.Fatalf("seeding the step_start: %v", err)
	}
}

// dfrWriteMarker writes one close-in-progress entry through the production encoder.
func dfrWriteMarker(t *testing.T, root, formula string, pid int, since time.Time) string {
	t.Helper()
	dir := digestMarkerPath(root, formula)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir marker dir: %v", err)
	}
	path := filepath.Join(dir, strconv.Itoa(pid)+"-"+strconv.FormatInt(since.UnixNano(), 10))
	if err := os.WriteFile(path, encodeDigestMarker(pid, since), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	return path
}

type dfrMarkerEntry struct {
	name   string
	marker digestMarker
	ok     bool
}

// dfrMarkerEntries lists the close-in-progress entries of a formula; an absent directory is none.
func dfrMarkerEntries(t *testing.T, root, formula string) []dfrMarkerEntry {
	t.Helper()
	dir := digestMarkerPath(root, formula)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read marker dir %s: %v", dir, err)
	}
	var out []dfrMarkerEntry
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read marker entry: %v", err)
		}
		m, ok := decodeDigestMarker(b)
		out = append(out, dfrMarkerEntry{name: e.Name(), marker: m, ok: ok})
	}
	return out
}

func dfrLowerWaitBound(t *testing.T, d time.Duration) {
	t.Helper()
	orig := digestLoaderWaitBound
	digestLoaderWaitBound = d
	t.Cleanup(func() { digestLoaderWaitBound = orig })
}

// dfrFixReadClock fixes the read instant band, compare and report stamp (RL-109).
func dfrFixReadClock(t *testing.T, at time.Time) {
	t.Helper()
	orig := telemetryReadClock
	telemetryReadClock = func() time.Time { return at }
	t.Cleanup(func() { telemetryReadClock = orig })
}

// dfrHoldLock takes LOCK_EX on a digest lock file through the test's own open file description.
func dfrHoldLock(t *testing.T, path string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir lock dir: %v", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("flock: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

type dfrFileState struct {
	exists bool
	sum    [32]byte
	mtime  time.Time
}

func dfrStat(t *testing.T, path string) dfrFileState {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return dfrFileState{}
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return dfrFileState{exists: true, sum: sha256.Sum256(b), mtime: info.ModTime()}
}

func dfrDigest(t *testing.T, root, formula string) tokenomics.Digest {
	t.Helper()
	d, err := tokenomics.LoadDigest(telemetry.LearnedDigestPath(config.TelemetryDir(root), formula))
	if err != nil {
		t.Fatalf("LoadDigest(%s): %v", formula, err)
	}
	return d
}

func dfrRebuild(t *testing.T) {
	t.Helper()
	var err error
	captureStdout(t, func() { err = runTelemetry(telemetryCmd, []string{"rebuild"}) })
	if err != nil {
		t.Fatalf("af telemetry rebuild: %v", err)
	}
}

func dfrKey(formula, step string) tokenomics.DigestKey {
	return tokenomics.DigestKey{Formula: formula, StepID: step, Model: dfrModel}
}

func dfrWaitFile(path string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// dfrChild is one re-exec of this test binary (the dispatch_reclaim_crossprocess_test.go idiom).
type dfrChild struct {
	cmd    *exec.Cmd
	out    *bytes.Buffer
	waited bool
	err    error
}

func dfrStartChild(t *testing.T, test string, env ...string) *dfrChild {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$", "-test.timeout=120s")
	cmd.Env = append(os.Environ(), env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", test, err)
	}
	c := &dfrChild{cmd: cmd, out: &out}
	// Never signalled: a child that hangs ends at its own -test.timeout.
	t.Cleanup(func() { c.wait() })
	return c
}

func (c *dfrChild) wait() error {
	if !c.waited {
		c.err = c.cmd.Wait()
		c.waited = true
	}
	return c.err
}

func (c *dfrChild) exitCode() int {
	_ = c.wait()
	return c.cmd.ProcessState.ExitCode()
}

// dfrDecision is what one decision read, in-process or in the child.
type dfrDecision struct {
	Kind      string   `json:"kind"`
	Figure    int      `json:"figure"`
	Found     bool     `json:"found"`
	State     string   `json:"state"`
	Error     string   `json:"error"`
	ReadAt    string   `json:"read_at"`
	HasReadAt bool     `json:"has_read_at"`
	Keys      []string `json:"keys"`
	ElapsedMS int64    `json:"elapsed_ms"`
}

func dfrKeysOf(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dfrDecodeMap(t *testing.T, out string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &m); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	return m
}

func dfrString(m map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(m[key], &s)
	return s
}

func dfrBandOut(t *testing.T) string {
	t.Helper()
	enableTelemetryJSON(t)
	out, err := runTelemetryJSON(t, "band")
	if err != nil {
		t.Fatalf("band --json: %v", err)
	}
	return out
}

func dfrCompareOut(t *testing.T, formula, before, after string) string {
	t.Helper()
	enableTelemetryJSON(t)
	setCompareFlags(t, "formula", formula, "surface", compareSurfaceB, "before", before, "after", after)
	out, err := runTelemetryJSON(t, "compare")
	if err != nil {
		t.Fatalf("compare --json: %v", err)
	}
	return out
}

// dfrMeasure makes one decision the way its verb makes it and reduces it to the figure the close
// moves: admission's aggregate runs, band's runs for the key's rows, compare's trusted keys.
func dfrMeasure(t *testing.T, kind, root string, key tokenomics.DigestKey, ids [2]string) dfrDecision {
	t.Helper()
	d := dfrDecision{Kind: kind}
	switch kind {
	case "admission":
		l := learnedFor(context.Background(), root, key.Formula, key.StepID, key.Model)
		d.Figure, d.Found = l.aggregate.Runs, l.found
		return d
	case "band", "compare":
	default:
		t.Fatalf("unknown decision kind %q", kind)
	}
	var out string
	if kind == "band" {
		out = dfrBandOut(t)
	} else {
		out = dfrCompareOut(t, key.Formula, ids[0], ids[1])
	}
	m := dfrDecodeMap(t, out)
	d.Keys = dfrKeysOf(m)
	d.State, d.Error = dfrString(m, "state"), dfrString(m, "error")
	_, d.HasReadAt = m["read_at"]
	d.ReadAt = dfrString(m, "read_at")
	if kind == "band" {
		var rows []struct {
			Formula string `json:"formula"`
			Model   string `json:"model"`
			Runs    int    `json:"runs"`
		}
		_ = json.Unmarshal(m["rows"], &rows)
		for _, r := range rows {
			if r.Formula == key.Formula && r.Model == key.Model {
				d.Found = true
				if r.Runs > d.Figure {
					d.Figure = r.Runs
				}
			}
		}
		return d
	}
	for _, field := range []string{"runs", "excluded"} {
		var rows []struct {
			TrustedKeys int `json:"trusted_keys"`
		}
		_ = json.Unmarshal(m[field], &rows)
		for _, r := range rows {
			d.Found = true
			if r.TrustedKeys > d.Figure {
				d.Figure = r.TrustedKeys
			}
		}
	}
	return d
}

// TestDigestFreshnessHelperDecide is the child half of TestDecisionSeesEveryClosedStep and of the
// cross-process round of TestDigestWritersTakeTurns. It writes decide.started before deciding and
// its result to decide.json, then exits.
func TestDigestFreshnessHelperDecide(t *testing.T) {
	root := os.Getenv(dfrDecideRootEnv)
	if root == "" {
		t.Skip("helper")
	}
	outDir := os.Getenv(dfrDecideOutEnv)
	kind := os.Getenv(dfrDecideKindEnv)
	var key tokenomics.DigestKey
	if err := json.Unmarshal([]byte(os.Getenv(dfrDecideKeyEnv)), &key); err != nil {
		t.Fatalf("decode key: %v", err)
	}
	var ids [2]string
	if before, after, ok := strings.Cut(os.Getenv(dfrDecideIDsEnv), ","); ok {
		ids = [2]string{before, after}
	}
	if ms := os.Getenv(dfrDecideBoundEnv); ms != "" {
		n, err := strconv.Atoi(ms)
		if err != nil {
			t.Fatalf("bound: %v", err)
		}
		digestLoaderWaitBound = time.Duration(n) * time.Millisecond
	}
	if wd := os.Getenv(dfrDecideWorkEnv); wd != "" {
		if err := os.Chdir(wd); err != nil {
			t.Fatalf("chdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "decide.started"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write started: %v", err)
	}
	start := time.Now()
	var d dfrDecision
	if kind == "write" {
		updateLearnedDigest(root, telemetry.StepEvent{Formula: key.Formula, TS: os.Getenv(dfrDecideTSEnv)}, nil)
		d.Kind = kind
	} else {
		d = dfrMeasure(t, kind, root, key, ids)
	}
	d.ElapsedMS = time.Since(start).Milliseconds()
	b, _ := json.Marshal(d)
	if err := os.WriteFile(filepath.Join(outDir, "decide.json"), b, 0o644); err != nil {
		t.Fatalf("write result: %v", err)
	}
	os.Exit(0)
}

// TestDigestFreshnessHelperCrashClose is the writer killed mid-close with no signal sent: a real
// af done whose gate-flag read (after the stamp, inside the marker's life) exits the process.
func TestDigestFreshnessHelperCrashClose(t *testing.T) {
	root := os.Getenv(dfrCrashRootEnv)
	if root == "" {
		t.Skip("helper")
	}
	workDir := os.Getenv(dfrCrashWorkEnv)
	t.Setenv("AF_ACTOR", "manager")
	t.Setenv("AF_WORKTREE", root)
	t.Setenv("AF_WORKTREE_ID", "wt-test00")
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	fx := lifecycleFixture{root: root, agent: "manager", workDir: workDir, mem: installMemStore(t)}
	ps := dfrInstallPausingStore(t, fx.mem)
	ps.onPause = func() { os.Exit(dfrCrashExitCode) }
	epic, step := seedFormulaBeads(t, fx)
	writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
	writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
	dfrSeedStepStart(t, fx, os.Getenv(dfrDecideKeyEnv), epic.ID, step.ID)
	ps.arm()
	_ = runDoneCore(context.Background(), workDir, false, "")
	os.Exit(dfrNoPauseExitCode)
}

func dfrReadDecision(t *testing.T, c *dfrChild, outDir string) dfrDecision {
	t.Helper()
	if err := c.wait(); err != nil {
		t.Fatalf("decision child failed: %v\n%s", err, c.out.String())
	}
	b, err := os.ReadFile(filepath.Join(outDir, "decide.json"))
	if err != nil {
		t.Fatalf("decision child wrote no result: %v\n%s", err, c.out.String())
	}
	var d dfrDecision
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("decode child result %q: %v", b, err)
	}
	return d
}

// TestDecisionSeesEveryClosedStep: a decision started in another process after a close's stamp reads
// a digest containing that close (DD:940, AC-KR-6 (i)-(iv)); when the wait runs out it takes the
// no-data path (admission) or the no-verdict error (band, compare) (DD:358).
func TestDecisionSeesEveryClosedStep(t *testing.T) {
	t.Run("paths", func(t *testing.T) {
		root := t.TempDir()
		state := filepath.Join(config.TelemetryDir(root), "digest-state")
		if got := digestStateDir(root); got != state {
			t.Errorf("digestStateDir = %q, want %q (RL-86)", got, state)
		}
		for got, want := range map[string]string{
			digestLockPath(root, "f"):   filepath.Join(state, "f.lock"),
			digestMarkerPath(root, "f"): filepath.Join(state, "f.closing"),
			digestStalePath(root, "f"):  filepath.Join(state, "f.stale"),
		} {
			if got != want {
				t.Errorf("digest-state path = %q, want %q (RL-86)", got, want)
			}
		}
		since := time.Unix(0, 1_700_000_000_123_456_789)
		m, ok := decodeDigestMarker(encodeDigestMarker(4242, since))
		if !ok || m.PID != 4242 || m.Since != since.UnixNano() {
			t.Errorf("marker codec round trip = %+v ok=%v, want pid 4242 since %d", m, ok, since.UnixNano())
		}
		if _, ok := decodeDigestMarker([]byte("4242-1 2026-01-01T00:00:00Z")); ok {
			t.Error("an unparseable marker body decoded; it must count as dead")
		}
	})

	t.Run("source: nothing between the gate and the stamp waits", func(t *testing.T) {
		body := functionBody(t, trigSource(t, "done.go"), "func runDoneCore(")
		stamp := strings.Index(body, "telemetryRecordFor(")
		gate := strings.LastIndex(body[:max(stamp, 0)], "vt.enabled {")
		if stamp < 0 || gate < 0 {
			t.Fatalf("runDoneCore no longer stamps inside a vt.enabled block; re-anchor this pin (gate=%d stamp=%d)", gate, stamp)
		}
		between := body[gate:stamp]
		for _, waits := range []string{"loadDigestFresh(", "Flock("} {
			if strings.Contains(between, waits) {
				t.Errorf("runDoneCore calls %s before its stamp; creating the marker must wait on nothing (DD:353)", waits)
			}
		}
	})

	t.Run("a second closer neither waits on nor removes the first's entry", dfrSecondCloser)
	t.Run("a closer that overlaps another close does not use its hand-off", dfrOverlapHandOff)

	for _, kind := range []string{"admission", "band", "compare"} {
		t.Run(kind, func(t *testing.T) {
			t.Run("a decision started after the stamp sees the close", func(t *testing.T) {
				dfrDecisionRace(t, kind, false)
			})
			t.Run("when the wait runs out there is no verdict", func(t *testing.T) {
				dfrDecisionRace(t, kind, true)
			})
		})
	}
}

func dfrDecisionRace(t *testing.T, kind string, timeout bool) {
	t.Helper()
	fx := dfrNewFactory(t, true)
	// learned_min_runs 2: the first close leaves its key untrusted, the parked one makes it trusted,
	// so compare's trusted_keys is a figure the close moves.
	armTokenomics(t, fx.root, 10, 2)
	first := closeOneStep(t, fx)
	key := keyOf(first)
	if key.Formula == "" || key.StepID == "" {
		t.Fatalf("the warm-up close carries no digest key: %+v", key)
	}

	ps := dfrInstallPausingStore(t, fx.mem)
	epic, step := seedFormulaBeads(t, fx)
	writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
	writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
	dfrSeedStepStart(t, fx, key.Formula, epic.ID, step.ID)
	ids := [2]string{first.InstanceID, epic.ID}

	m0 := dfrMeasure(t, kind, fx.root, key, ids)
	ends0 := countEvents(t, fx.root, fx.agent, telemetry.EventStepEnd)

	ps.arm()
	doneErr := make(chan error, 1)
	go func() { doneErr <- runDoneCore(context.Background(), fx.workDir, false, "") }()
	if !ps.waitPaused(30 * time.Second) {
		t.Fatal("af done never reached its gate-flag read; the pause point is not on the close path")
	}

	// At the pause the close is stamped and not on disk, and it has announced itself (RL-84).
	if n := countEvents(t, fx.root, fx.agent, telemetry.EventStepEnd); n != ends0 {
		t.Errorf("at the pause %d step_end records are on disk, want %d: the pause is not between the stamp and the append", n, ends0)
	}
	entries := dfrMarkerEntries(t, fx.root, key.Formula)
	if len(entries) != 1 {
		t.Errorf("at the pause digest-state/%s.closing/ holds %d entries, want 1: the close did not announce itself before its stamp (RL-84)", key.Formula, len(entries))
	} else if e := entries[0]; !e.ok || e.marker.PID != os.Getpid() || !strings.HasPrefix(e.name, strconv.Itoa(os.Getpid())+"-") {
		t.Errorf("the close marker entry %q decodes to %+v ok=%v, want pid %d named <pid>-<nanos>", e.name, e.marker, e.ok, os.Getpid())
	}

	outDir := t.TempDir()
	keyJSON, _ := json.Marshal(key)
	env := []string{
		dfrDecideRootEnv + "=" + fx.root, dfrDecideWorkEnv + "=" + fx.workDir, dfrDecideKindEnv + "=" + kind,
		dfrDecideKeyEnv + "=" + string(keyJSON), dfrDecideIDsEnv + "=" + ids[0] + "," + ids[1], dfrDecideOutEnv + "=" + outDir,
	}
	if timeout {
		env = append(env, dfrDecideBoundEnv+"=300")
	}
	child := dfrStartChild(t, "TestDigestFreshnessHelperDecide", env...)
	if !dfrWaitFile(filepath.Join(outDir, "decide.started"), 60*time.Second) {
		ps.unpause()
		t.Fatalf("the decision child never started:\n%s", child.out.String())
	}

	var got dfrDecision
	if timeout {
		// Held past the child's bound: the child must give up, not read the stale figure.
		got = dfrReadDecision(t, child, outDir)
		ps.unpause()
	} else {
		time.Sleep(300 * time.Millisecond) // the child is inside the loader's wait
		ps.unpause()
		got = dfrReadDecision(t, child, outDir)
	}
	select {
	case err := <-doneErr:
		if err != nil {
			t.Fatalf("af done: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("af done did not return after the pause was released")
	}

	if left := dfrMarkerEntries(t, fx.root, key.Formula); len(left) != 0 {
		t.Errorf("after af done returned digest-state/%s.closing/ still holds %v (RL-84: removed on every path)", key.Formula, left)
	}
	m1 := dfrMeasure(t, kind, fx.root, key, ids)
	if m1.Figure == m0.Figure {
		t.Fatalf("the close did not move the %s figure (%d before and after); the fixture proves nothing", kind, m0.Figure)
	}

	if timeout {
		switch kind {
		case "admission":
			if got.Found || got.Figure != 0 {
				t.Errorf("admission whose wait ran out read found=%v runs=%d, want the no-data path (learnedStep{} zero, G3.3)", got.Found, got.Figure)
			}
		default:
			if got.State != telemetryStateError || got.Error != dfrInProgress(key.Formula) ||
				strings.Join(got.Keys, ",") != "error,state,v" {
				t.Errorf("%s whose wait ran out gave state=%q error=%q keys=%v, want the 3-key envelope with error %q (DD:358)",
					kind, got.State, got.Error, got.Keys, dfrInProgress(key.Formula))
			}
		}
		if got.ElapsedMS < 250 {
			t.Errorf("%s returned after %d ms with a live close marker; it must wait up to digestLoaderWaitBound (300 ms here)", kind, got.ElapsedMS)
		}
		return
	}

	if got.Figure != m1.Figure {
		t.Errorf("%s started after the stamp read figure %d (found=%v); the close makes it %d and it was %d before: the decision missed a closed step (KR-6)",
			kind, got.Figure, got.Found, m1.Figure, m0.Figure)
	}
	if kind == "admission" {
		return
	}
	var closeTS string
	records, _, err := telemetry.ReadEvents(config.TelemetryDir(fx.root), telemetry.Filter{Agent: fx.agent, InstanceID: epic.ID})
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	for _, r := range records {
		if r.Event == telemetry.EventStepEnd {
			closeTS = r.TS
		}
	}
	if closeTS == "" {
		t.Fatal("the parked close wrote no step_end")
	}
	readAt, rerr := time.Parse(telemetry.TimestampLayout, got.ReadAt)
	closed, cerr := time.Parse(telemetry.TimestampLayout, closeTS)
	if !got.HasReadAt || rerr != nil || cerr != nil || readAt.Before(closed) {
		t.Errorf("%s read_at = %q (present=%v), close ts = %q: the payload must state a read instant at or after the close it includes (AC-KR-6 (iv))",
			kind, got.ReadAt, got.HasReadAt, closeTS)
	}
}

// dfrSeedTwoStepBeads seeds an epic with two open steps, so closing the first takes the more-steps
// branch and its admission asks about the second (labelled step-2).
func dfrSeedTwoStepBeads(t *testing.T, fx lifecycleFixture) (issuestore.Issue, issuestore.Issue) {
	t.Helper()
	epic, step := seedFormulaBeads(t, fx)
	if _, err := fx.mem.Create(t.Context(), issuestore.CreateParams{
		Title: "Step 2", Parent: epic.ID, Type: issuestore.TypeTask,
		Labels: []string{"formula-step", stepIDLabelPrefix + "step-2"}, Assignee: fx.agent, Description: "Second",
	}); err != nil {
		t.Fatalf("seed step 2: %v", err)
	}
	return epic, step
}

// dfrSecondCloser: two closes of one formula overlap (DD:353). The second creates its own entry
// beside the first's, waits on nothing before its stamp, and removes only its own entry.
func dfrSecondCloser(t *testing.T) {
	fx := dfrNewFactory(t, true)
	formula := closeOneStep(t, fx).Formula
	dfrLowerWaitBound(t, 3*time.Second)
	other := dfrWriteMarker(t, fx.root, formula, os.Getpid(), time.Now())

	ps := dfrInstallPausingStore(t, fx.mem)
	epic, step := seedFormulaBeads(t, fx)
	writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
	writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
	dfrSeedStepStart(t, fx, formula, epic.ID, step.ID)
	ps.arm()
	start := time.Now()
	doneErr := make(chan error, 1)
	go func() { doneErr <- runDoneCore(context.Background(), fx.workDir, false, "") }()
	if !ps.waitPaused(30 * time.Second) {
		t.Fatal("af done never reached its gate-flag read")
	}
	if el := time.Since(start); el >= time.Second {
		t.Errorf("the second closer reached its stamp after %v with another close live (bound %v); creating the marker waits on nothing (DD:353)", el, digestLoaderWaitBound)
	}
	if entries := dfrMarkerEntries(t, fx.root, formula); len(entries) != 2 {
		t.Errorf("during the second close digest-state/%s.closing/ holds %d entries, want 2 (the first's and its own)", formula, len(entries))
	}
	ps.unpause()
	select {
	case err := <-doneErr:
		if err != nil {
			t.Fatalf("af done: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("af done did not return")
	}

	if _, err := os.Stat(other); err != nil {
		t.Errorf("the second closer removed the first close's entry (each close deletes only its own): %v", err)
	}
	if entries := dfrMarkerEntries(t, fx.root, formula); len(entries) != 1 || entries[0].name != filepath.Base(other) {
		t.Errorf("after the second close the marker directory holds %+v, want only the first close's entry %s", entries, filepath.Base(other))
	}
	records, _, err := telemetry.ReadEvents(config.TelemetryDir(fx.root), telemetry.Filter{Agent: fx.agent, InstanceID: epic.ID})
	if err != nil {
		t.Fatal(err)
	}
	var end *telemetry.StepEvent
	for i := range records {
		if records[i].Event == telemetry.EventStepEnd {
			end = &records[i]
		}
	}
	if end == nil {
		t.Fatal("the second close wrote no step_end")
	}
	if want := telemetryStepSpan(fx.root, fx.agent, epic.ID, step.ID, end.TS).durationMS; end.DurationMS != want || want <= 0 {
		t.Errorf("step_end duration_ms = %d, telemetryStepSpan gives %d: the stamp moved (DD:353)", end.DurationMS, want)
	}
}

// dfrOverlapHandOff: a more-steps close with another live close of its formula does not use
// its own hand-off; its admission reads through loadDigestFresh, which waits for that close. The
// control without the other entry uses the hand-off and does not wait.
func dfrOverlapHandOff(t *testing.T) {
	fx := dfrNewFactory(t, true)
	armTokenomics(t, fx.root, 10, 1)
	formula := closeOneStep(t, fx).Formula
	const bound = 1500 * time.Millisecond
	dfrLowerWaitBound(t, bound)
	closeFirst := func() time.Duration {
		t.Helper()
		epic, step := dfrSeedTwoStepBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
		start := time.Now()
		if err := runDoneCore(t.Context(), fx.workDir, false, ""); err != nil {
			t.Fatalf("af done: %v", err)
		}
		return time.Since(start)
	}

	if el := closeFirst(); el >= bound*4/5 {
		t.Errorf("control: a more-steps close with no other close live took %v (bound %v); its admission should use the hand-off (RL-92)", el, bound)
	}
	other := dfrWriteMarker(t, fx.root, formula, os.Getpid(), time.Now())
	el := closeFirst()
	_ = os.Remove(other)
	if el < bound*4/5 {
		t.Errorf("a more-steps close with another close of %s live took %v (bound %v): its admission used the hand-off instead of waiting in loadDigestFresh", formula, el, bound)
	}
}

// dfrSelectorCalls counts calls pkg.name(...) in one Go file.
func dfrSelectorCalls(t *testing.T, path, pkg, name string) int {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	n := 0
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
				n++
			}
		}
		return true
	})
	return n
}

// dfrTelemetryListing is every path under the telemetry dir with its size, for write-nothing checks.
func dfrTelemetryListing(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	dir := config.TelemetryDir(root)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		size := int64(0)
		if !d.IsDir() {
			size = info.Size()
		}
		lines = append(lines, fmt.Sprintf("%s %d", strings.TrimPrefix(p, dir), size))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return strings.Join(lines, "\n")
}

// dfrStaleCompareFixture is a compare fixture whose digest is rebuilt, then one step_end for the
// formula is appended that the digest does not hold, and the formula is flagged stale.
func dfrStaleCompareFixture(t *testing.T) (string, tokenomics.DigestKey) {
	t.Helper()
	resetReportFlags(t)
	root := seedCompareArms(t, isoArmsBefore, isoArmsAfter)
	t.Setenv(claudeConfigDirEnv, t.TempDir())
	armTokenomics(t, root, 10, 1)
	dfrRebuild(t)
	key := dfrKey(compareTestFormula, "step-9")
	seedClosedRun(t, config.TelemetryDir(root), compareTestAgent, compareTestFormula, "step-9", 59)
	if _, ok := dfrDigest(t, root, compareTestFormula).Lookup(key); ok {
		t.Fatal("the digest already holds the unrecorded step; the fixture proves nothing")
	}
	return root, key
}

func dfrFlagStale(t *testing.T, root, formula string) {
	t.Helper()
	if err := os.MkdirAll(digestStateDir(root), 0o755); err != nil {
		t.Fatalf("mkdir digest-state: %v", err)
	}
	if err := os.WriteFile(digestStalePath(root, formula), nil, 0o644); err != nil {
		t.Fatalf("flag stale: %v", err)
	}
}

// TestFreshDigestLoaderUsedByBandAndCompare: one loader is the only way a decision loads a digest;
// band, compare and af tokenomics status read through it; compare loads before it reads records;
// a read path re-derives in memory and writes nothing (DD K8, RL-87, RL-89, RL-90).
func TestFreshDigestLoaderUsedByBandAndCompare(t *testing.T) {
	t.Run("only the loader calls tokenomics.LoadDigest", func(t *testing.T) {
		files, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal(err)
		}
		var offenders []string
		inDigest := 0
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			n := dfrSelectorCalls(t, f, "tokenomics", "LoadDigest")
			if f == "telemetry_digest.go" {
				inDigest = n
				continue
			}
			if n > 0 {
				offenders = append(offenders, fmt.Sprintf("%s (%d)", f, n))
			}
		}
		if len(offenders) > 0 {
			t.Errorf("tokenomics.LoadDigest is called outside telemetry_digest.go: %v; every decision must read through loadDigestFresh (DD K8 'one loader')", offenders)
		}
		if inDigest == 0 {
			t.Error("telemetry_digest.go no longer calls tokenomics.LoadDigest; re-anchor this pin")
		}
		for _, file := range []string{"tokenomics_admission.go", "telemetry_band.go"} {
			src := trigSource(t, file)
			decl := map[string]string{"tokenomics_admission.go": "func learnedFor(", "telemetry_band.go": "func loadLearnedDigests("}[file]
			if !strings.Contains(functionBody(t, src, decl), "loadDigestFresh(") {
				t.Errorf("%s does not read through loadDigestFresh( (DD K8)", strings.TrimSuffix(strings.TrimPrefix(decl, "func "), "("))
			}
		}
		cov := functionBody(t, trigSource(t, "tokenomics.go"), "func readTokenomicsCoverage(")
		if !strings.Contains(cov, "loadDigestFresh(") && !strings.Contains(cov, "loadLearnedDigests(") {
			t.Error("readTokenomicsCoverage reads digests through neither loadDigestFresh( nor loadLearnedDigests( (G3.5)")
		}
	})

	t.Run("compare and band load before they read records", func(t *testing.T) {
		// The formula is stale, so its load re-derives; the re-derive, once it has read the
		// records itself, appends a line no record decodes from. A verb that reads its records
		// after the load meets that line and counts it malformed; one that read them first does not.
		for _, verb := range []string{"band", "compare"} {
			t.Run(verb, func(t *testing.T) {
				root, _ := dfrStaleCompareFixture(t)
				dfrFlagStale(t, root, compareTestFormula)
				log := filepath.Join(config.TelemetryDir(root), "steps", compareTestAgent+".jsonl")
				orig := digestRederive
				t.Cleanup(func() { digestRederive = orig })
				loads := 0
				digestRederive = func(root, formula string) (tokenomics.Digest, error) {
					d, err := orig(root, formula)
					if formula == compareTestFormula {
						if loads++; loads == 1 {
							f, ferr := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o644)
							if ferr != nil {
								return d, ferr
							}
							_, _ = f.WriteString("{not json\n")
							_ = f.Close()
						}
					}
					return d, err
				}
				out := ""
				if verb == "band" {
					out = dfrBandOut(t)
				} else {
					out = dfrCompareOut(t, compareTestFormula, compareIDs("b", 5), compareIDs("a", 5))
				}
				if loads == 0 {
					t.Fatalf("%s never re-derived the stale formula; the probe proves nothing", verb)
				}
				var stats struct {
					Malformed int `json:"malformed"`
				}
				if err := json.Unmarshal(dfrDecodeMap(t, out)["stats"], &stats); err != nil {
					t.Fatalf("%s stats: %v", verb, err)
				}
				if stats.Malformed != 1 {
					t.Errorf("%s counted %d malformed lines, want the 1 appended during its digest load: it read its records before the load returned (RL-90, DD:356)", verb, stats.Malformed)
				}
			})
		}
	})

	t.Run("a stale formula is re-derived in memory by band, compare and status", func(t *testing.T) {
		root, key := dfrStaleCompareFixture(t)
		stored := dfrDigest(t, root, compareTestFormula)
		dfrFlagStale(t, root, compareTestFormula)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(root), compareTestFormula)
		before := dfrStat(t, path)

		band := dfrDecodeMap(t, dfrBandOut(t))
		var aggregates int
		_ = json.Unmarshal(band["aggregates"], &aggregates)
		if want := tokenomics.Coverage(stored) + 1; aggregates != want {
			t.Errorf("band aggregates = %d, want %d: a stale formula must be re-derived before band reads it (RL-87)", aggregates, want)
		}
		var rows []struct {
			Step string `json:"step"`
			Runs int    `json:"runs"`
		}
		_ = json.Unmarshal(band["rows"], &rows)
		stepRuns := -1
		for _, r := range rows {
			if r.Step == key.StepID {
				stepRuns = r.Runs
			}
		}
		if stepRuns != 1 {
			t.Errorf("band's row for %s rests on %d runs, want 1 (the record the stale digest lacks)", key.StepID, stepRuns)
		}

		cmp := dfrMeasure(t, "compare", root, key, [2]string{compareIDs("b", 5), compareIDs("a", 5)})
		if want := tokenomics.CoverageJoinEligible(stored, 1) + 1; cmp.Figure != want {
			t.Errorf("compare trusted_keys = %d, want %d: compare must read the re-derived digest (RL-87)", cmp.Figure, want)
		}
		if n, _ := readTokenomicsCoverage(root); n != tokenomics.CoverageJoinEligible(stored, 1)+1 {
			t.Errorf("af tokenomics status coverage = %d, want %d (G3.5: status reads through the loader)", n, tokenomics.CoverageJoinEligible(stored, 1)+1)
		}
		if after := dfrStat(t, path); after != before {
			t.Error("a read path saved the digest; band, compare and status re-derive in memory (RL-87)")
		}
		if _, err := os.Stat(digestStalePath(root, compareTestFormula)); err != nil {
			t.Errorf("a read path cleared the stale flag (only a saving re-derive clears it): %v", err)
		}
	})

	t.Run("compare waits only for its formula, band for every live one", func(t *testing.T) {
		resetReportFlags(t)
		root := seedCompareArms(t, isoArmsBefore, isoArmsAfter)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		dfrLowerWaitBound(t, 3*time.Second)
		entry := dfrWriteMarker(t, root, "other-formula", os.Getpid(), time.Now())

		start := time.Now()
		cmp := dfrDecodeMap(t, dfrCompareOut(t, compareTestFormula, compareIDs("b", 5), compareIDs("a", 5)))
		if el := time.Since(start); el >= time.Second {
			t.Errorf("compare took %v with a live marker on another formula; it waits for its own formula only (RL-89)", el)
		}
		if s := dfrString(cmp, "state"); s == telemetryStateError {
			t.Errorf("compare returned the error state for another formula's close: %s", dfrString(cmp, "error"))
		}

		const hold = 500 * time.Millisecond
		removed := make(chan struct{})
		go func() {
			time.Sleep(hold)
			_ = os.Remove(entry)
			_ = os.Remove(filepath.Dir(entry))
			close(removed)
		}()
		start = time.Now()
		band := dfrDecodeMap(t, dfrBandOut(t))
		el := time.Since(start)
		<-removed
		if el < hold-50*time.Millisecond {
			t.Errorf("band returned after %v while another formula's close was live for %v; band waits for every formula with a live marker (RL-89)", el, hold)
		}
		if s := dfrString(band, "state"); s == telemetryStateError {
			t.Errorf("band gave up although the marker went away inside the bound: %s", dfrString(band, "error"))
		}
	})

	t.Run("gate off, band and compare write nothing", func(t *testing.T) {
		resetReportFlags(t)
		root := seedCompareArms(t, isoArmsBefore, isoArmsAfter)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		if err := os.Remove(telemetryGateFile(root)); err != nil {
			t.Fatalf("gate off: %v", err)
		}
		run := func() {
			dfrBandOut(t)
			dfrCompareOut(t, compareTestFormula, compareIDs("b", 5), compareIDs("a", 5))
		}
		before := dfrTelemetryListing(t, root)
		run()
		if after := dfrTelemetryListing(t, root); after != before {
			t.Errorf("gate off, band and compare wrote under telemetry/ (RL-86):\nbefore\n%s\nafter\n%s", before, after)
		}
		if _, err := os.Stat(digestStateDir(root)); !os.IsNotExist(err) {
			t.Errorf("gate off, digest-state/ was created (RL-86, B2-17); stat err = %v", err)
		}

		// A formula flagged stale while the gate was on: the read path re-derives without a lock
		// file rather than creating one.
		dfrFlagStale(t, root, compareTestFormula)
		before = dfrTelemetryListing(t, root)
		run()
		if after := dfrTelemetryListing(t, root); after != before {
			t.Errorf("gate off, a stale re-derive wrote under telemetry/:\nbefore\n%s\nafter\n%s", before, after)
		}
	})
}

// dfrUnrecordedFixture: a factory whose digest for formula fresh-f is on disk, plus one step_end of
// fresh-f (step P2) the digest does not hold.
func dfrUnrecordedFixture(t *testing.T) (lifecycleFixture, string, tokenomics.DigestKey) {
	t.Helper()
	fx := dfrNewFactory(t, true)
	const formula = "fresh-f"
	dir := config.TelemetryDir(fx.root)
	seedClosedRun(t, dir, fx.agent, formula, "P1", 1)
	dfrRebuild(t)
	seedClosedRun(t, dir, fx.agent, formula, "P2", 2)
	key := dfrKey(formula, "P2")
	if _, ok := dfrDigest(t, fx.root, formula).Lookup(key); ok {
		t.Fatal("the digest already holds P2; the fixture proves nothing")
	}
	return fx, formula, key
}

// TestStaleMarkerOfDeadProcessRederives: a marker whose writer is dead (pid gone, or older than
// digestMarkerMaxAge) is not waited on; the loader re-derives under the lock. A read path keeps the
// result in memory; a lifecycle loader saves it, removes the dead entry and clears .stale
// (RL-85, RL-87). A live marker is waited on.
func TestStaleMarkerOfDeadProcessRederives(t *testing.T) {
	dead := func(t *testing.T, pid int, since time.Time) {
		fx, formula, key := dfrUnrecordedFixture(t)
		dfrLowerWaitBound(t, 2*time.Second)
		entry := dfrWriteMarker(t, fx.root, formula, pid, since)
		dfrFlagStale(t, fx.root, formula)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
		before := dfrStat(t, path)

		start := time.Now()
		d, err := loadDigestFresh(context.Background(), fx.root, formula)
		if el := time.Since(start); el >= digestLoaderWaitBound {
			t.Errorf("the loader waited %v on a dead marker (bound %v); a dead writer is not waited on (RL-85)", el, digestLoaderWaitBound)
		}
		if err != nil {
			t.Errorf("loadDigestFresh: %v", err)
		}
		if _, ok := d.Lookup(key); !ok {
			t.Errorf("the read-path loader returned a digest without %+v; a dead marker means re-derive before reading (RL-85)", key)
		}
		if after := dfrStat(t, path); after != before {
			t.Error("a read-path loader saved the digest (RL-87: in memory only)")
		}
		if _, err := os.Stat(entry); err != nil {
			t.Errorf("a read-path loader removed the dead entry (only an enabled loader does): %v", err)
		}

		ctx := withVerbTelemetry(context.Background(), verbTelemetry{verb: "done", agent: fx.agent, start: time.Now(), enabled: true})
		if _, err := loadDigestFresh(ctx, fx.root, formula); err != nil {
			t.Errorf("lifecycle loadDigestFresh: %v", err)
		}
		if _, ok := dfrDigest(t, fx.root, formula).Lookup(key); !ok {
			t.Errorf("a lifecycle loader did not save the re-derived digest (RL-87, K-15)")
		}
		if _, err := os.Stat(digestStalePath(fx.root, formula)); !os.IsNotExist(err) {
			t.Errorf("a lifecycle loader whose save succeeded left .stale; stat err = %v", err)
		}
		if _, err := os.Stat(entry); !os.IsNotExist(err) {
			t.Errorf("a lifecycle loader left the dead marker entry; stat err = %v", err)
		}
	}

	t.Run("a marker whose pid is gone", func(t *testing.T) {
		dead(t, 99999999, time.Now())
	})

	t.Run("a marker older than digestMarkerMaxAge", func(t *testing.T) {
		dead(t, os.Getpid(), time.Now().Add(-digestMarkerMaxAge-time.Second))
	})

	t.Run("a writer killed mid-close", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		first := closeOneStep(t, fx)
		formula := first.Formula
		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P9", 50)
		key := dfrKey(formula, "P9")
		if _, ok := dfrDigest(t, fx.root, formula).Lookup(key); ok {
			t.Fatal("the digest already holds P9; the fixture proves nothing")
		}

		child := dfrStartChild(t, "TestDigestFreshnessHelperCrashClose",
			dfrCrashRootEnv+"="+fx.root, dfrCrashWorkEnv+"="+fx.workDir, dfrDecideKeyEnv+"="+formula)
		switch code := child.exitCode(); code {
		case dfrCrashExitCode:
		case dfrNoPauseExitCode:
			t.Fatalf("the crashing close never reached its gate-flag read:\n%s", child.out.String())
		default:
			t.Fatalf("the crashing close exited %d:\n%s", code, child.out.String())
		}
		pid := child.cmd.Process.Pid

		entries := dfrMarkerEntries(t, fx.root, formula)
		if len(entries) != 1 || !entries[0].ok || entries[0].marker.PID != pid {
			t.Errorf("after the writer died mid-close digest-state/%s.closing/ holds %+v, want one entry for pid %d: the real code must announce the close with its own pid (RL-84)",
				formula, entries, pid)
		}

		dfrLowerWaitBound(t, 2*time.Second)
		start := time.Now()
		d, err := loadDigestFresh(context.Background(), fx.root, formula)
		if el := time.Since(start); el >= digestLoaderWaitBound {
			t.Errorf("the loader waited %v on the dead writer's marker (bound %v)", el, digestLoaderWaitBound)
		}
		if err != nil {
			t.Errorf("loadDigestFresh: %v", err)
		}
		if _, ok := d.Lookup(key); !ok {
			t.Errorf("after a writer died mid-close the loader returned a digest without %+v (RL-85: re-derive under the lock)", key)
		}
	})

	t.Run("control: a live marker is waited on", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		const bound = 400 * time.Millisecond
		dfrLowerWaitBound(t, bound)
		dfrWriteMarker(t, fx.root, formula, os.Getpid(), time.Now())

		start := time.Now()
		d, _ := loadDigestFresh(context.Background(), fx.root, formula)
		if el := time.Since(start); el < bound*3/4 {
			t.Errorf("the loader returned after %v with a live close marker; it must wait up to digestLoaderWaitBound (%v) (DD K8)", el, bound)
		}
		if _, ok := d.Lookup(key); ok {
			t.Error("the loader read past a live close it never waited out")
		}
	})
}

// dfrCallArgs returns the argument text of the call whose name ends at open (the index of its '(').
func dfrCallArgs(src string, open int) string {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return src[open+1 : i]
			}
		}
	}
	return src[open+1:]
}

func dfrLastArg(args string) string {
	return strings.TrimSpace(args[strings.LastIndex(args, ",")+1:])
}

// TestDigestHandOffToOwnAdmission: the digest the close derived is handed to its own admission in
// memory, and survives a failed save, which also flags the formula stale (RL-84, RL-92).
func TestDigestHandOffToOwnAdmission(t *testing.T) {
	t.Run("stepAdmission reads a pre-loaded digest, not the disk", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		armTokenomics(t, root, 10, 1)
		agent := compareTestAgent
		workDir := config.AgentDir(root, agent)
		model, _ := resolveRecordModel(root, workDir, agent, "")
		key := tokenomics.DigestKey{Formula: compareTestFormula, StepID: "step-1", Model: model}

		preloaded := tokenomics.NewDigest()
		preloaded.Put(key, tokenomics.Aggregate{
			Runs: 3, MedianPeakCtxTokens: 150000, MedianMarginalCtxTokens: 150000, UpdatedAt: "2026-08-30T00:00:00.000Z",
		})
		want := preloaded.AppetiteFor(key)
		if !want.Known {
			t.Fatalf("the pre-loaded aggregate yields no appetite: %+v", want)
		}
		if _, err := os.Stat(telemetry.LearnedDigestPath(config.TelemetryDir(root), compareTestFormula)); !os.IsNotExist(err) {
			t.Fatalf("a digest file is on disk, so a disk read could pass this test; stat err = %v", err)
		}
		cfg, err := config.LoadStartupConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		ask := func(d *tokenomics.Digest) admission {
			return stepAdmission(context.Background(), root, workDir, agent, compareTestFormula, "step-1",
				statusline.ChannelReading{}, cfg.Tokenomics, cfg.Recovery.ContextThresholdPct, d)
		}
		if got := ask(nil).appetite; got != (tokenomics.Appetite{}) {
			t.Errorf("with no pre-load and no file the appetite is %+v, want unknown", got)
		}
		if got := ask(&preloaded).appetite; got != want {
			t.Errorf("stepAdmission with a pre-loaded digest has appetite %+v, want the pre-loaded %+v: the hand-off must be read in memory (RL-92)", got, want)
		}
	})

	t.Run("a close whose save fails still hands off and flags the formula stale", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		dir := config.TelemetryDir(fx.root)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(telemetry.LearnedDigestDir(dir), []byte("x"), 0o644); err != nil {
			t.Fatalf("poison digest dir: %v", err)
		}
		epic, step := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
		var doneErr error
		stderr := captureStderr(t, func() { doneErr = runDoneCore(t.Context(), fx.workDir, false, "") })
		if doneErr != nil {
			t.Fatalf("af done failed because the digest could not be saved: %v", doneErr)
		}
		if !strings.Contains(stderr, "could not update the learned digest") {
			t.Errorf("a failed save produced no warning:\n%s", stderr)
		}
		formula := ""
		records, _, err := telemetry.ReadEvents(dir, telemetry.Filter{Agent: fx.agent})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range records {
			if r.Event == telemetry.EventStepEnd {
				formula = r.Formula
			}
		}
		if formula == "" {
			t.Fatal("the close recorded no step_end")
		}
		if _, err := os.Stat(digestStalePath(fx.root, formula)); err != nil {
			t.Errorf("a failed digest save left no digest-state/%s.stale (RL-92): %v", formula, err)
		}
	})

	t.Run("source: only the more-steps admission takes the hand-off", func(t *testing.T) {
		src := trigSource(t, "done.go")
		body := functionBody(t, src, "func runDoneCore(")
		m := regexp.MustCompile(`(\w+)\s*:?=\s*updateLearnedDigest\(`).FindStringSubmatch(body)
		first := strings.Index(body, "stepAdmission(")
		if first < 0 {
			t.Fatal("runDoneCore no longer calls stepAdmission(; re-anchor this pin")
		}
		args := dfrCallArgs(body, first+len("stepAdmission"))
		if m == nil {
			t.Error("runDoneCore discards the digest updateLearnedDigest( derived; it must be handed to the admission (RL-84, RL-92)")
		} else if !regexp.MustCompile(`\b` + regexp.QuoteMeta(m[1]) + `\b`).MatchString(args) {
			t.Errorf("the first stepAdmission( call does not pass %s, the digest updateLearnedDigest( returned: (%s)", m[1], args)
		}
		if settle := strings.Index(body, "settleAgentCost("); settle >= 0 && settle < first {
			t.Error("settleAgentCost( now precedes the first stepAdmission( (TestDoneSettlesAfterStamp)")
		}
		for _, site := range []struct{ file, decl string }{
			{"done.go", "func sendWorkDoneAndCleanup("},
			{"prime_economics.go", "func outputEconomicsContext("},
		} {
			b := functionBody(t, trigSource(t, site.file), site.decl)
			at := strings.Index(b, "stepAdmission(")
			if at < 0 {
				t.Errorf("%s no longer calls stepAdmission(; re-anchor this pin", site.decl)
				continue
			}
			if last := dfrLastArg(dfrCallArgs(b, at+len("stepAdmission"))); last != "nil" {
				t.Errorf("%s passes %q as the pre-loaded digest; only done.go's more-steps admission passes one (RL-92)", site.decl, last)
			}
		}
	})
}

// TestDigestWritersTakeTurns: derive-and-write of one formula's digest runs under LOCK_EX on its
// lock file, across goroutines and processes; the rebuild verb takes each formula's lock and creates
// it when absent, gate on or off (RL-85, RL-91).
func TestDigestWritersTakeTurns(t *testing.T) {
	t.Run("a writer waits for the lock", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		dir := config.TelemetryDir(fx.root)
		path := telemetry.LearnedDigestPath(dir, formula)
		stored := dfrDigest(t, fx.root, formula)
		before := dfrStat(t, path)
		const ts = "2026-08-30T09:30:00.000Z"
		agents, err := telemetryReportAgents(fx.root, "")
		if err != nil {
			t.Fatal(err)
		}
		derived, _ := telemetry.RebuildLearnedDigests(dir, agents, formula, ts)
		wantPath := filepath.Join(t.TempDir(), "want.json")
		if err := tokenomics.SaveDigest(wantPath, tokenomics.MergeDigests(stored, derived[formula])); err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(wantPath)
		if err != nil {
			t.Fatal(err)
		}

		release := dfrHoldLock(t, digestLockPath(fx.root, formula))
		done := make(chan struct{})
		go func() {
			updateLearnedDigest(fx.root, telemetry.StepEvent{Formula: formula, TS: ts}, nil)
			close(done)
		}()
		t.Cleanup(func() {
			release()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
			}
		})
		time.Sleep(300 * time.Millisecond)
		if held := dfrStat(t, path); held != before {
			t.Error("the digest was written while another writer held the formula's lock (RL-85)")
		}
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the writer did not finish within 5 s of the lock's release")
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := dfrDigest(t, fx.root, formula).Lookup(key); !ok {
			t.Errorf("the locked writer's digest lacks %+v", key)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("the locked writer saved bytes that differ from SaveDigest(MergeDigests(stored, RebuildLearnedDigests(...))) (G3.12):\n got %s\nwant %s", got, want)
		}
	})

	t.Run("concurrent writers lose no update", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		const formula, writers = "stress-f", 8
		dir := config.TelemetryDir(fx.root)
		for i := range writers {
			addAgentToRoster(t, fx.root, fmt.Sprintf("w%d", i))
		}
		var wg sync.WaitGroup
		barrier := make(chan struct{})
		errs := make([]error, writers)
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-barrier
				peak := int64(40_000)
				ev := telemetry.StepEvent{
					V: telemetry.SchemaVersion, TS: fmt.Sprintf("2026-08-30T10:%02d:00.000Z", i),
					Agent: fmt.Sprintf("w%d", i), InstanceID: fmt.Sprintf("inst-%d", i), SessionID: fmt.Sprintf("sess-%d", i),
					Model: dfrModel, Verb: "done", Event: telemetry.EventStepEnd, Status: telemetry.StatusClosed,
					Formula: formula, StepID: fmt.Sprintf("S%d", i), StepLabel: fmt.Sprintf("S%d", i),
					DurationMS: 1_000, PeakCtxTokens: &peak,
				}
				if errs[i] = telemetry.AppendEvent(dir, ev); errs[i] == nil {
					updateLearnedDigest(fx.root, ev, nil)
				}
			}()
		}
		close(barrier)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("writer %d append: %v", i, err)
			}
		}
		if n := tokenomics.Coverage(dfrDigest(t, fx.root, formula)); n != writers {
			t.Errorf("after %d concurrent closes the digest holds %d aggregates: an update was lost (RL-85)", writers, n)
		}
	})

	t.Run("a writer in another process waits for the lock", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
		before := dfrStat(t, path)
		release := dfrHoldLock(t, digestLockPath(fx.root, formula))
		outDir := t.TempDir()
		keyJSON, _ := json.Marshal(key)
		child := dfrStartChild(t, "TestDigestFreshnessHelperDecide",
			dfrDecideRootEnv+"="+fx.root, dfrDecideKindEnv+"=write", dfrDecideKeyEnv+"="+string(keyJSON),
			dfrDecideOutEnv+"="+outDir, dfrDecideTSEnv+"=2026-08-30T09:30:00.000Z")
		if !dfrWaitFile(filepath.Join(outDir, "decide.started"), 60*time.Second) {
			release()
			t.Fatalf("the writer child never started:\n%s", child.out.String())
		}
		time.Sleep(300 * time.Millisecond)
		if held := dfrStat(t, path); held != before {
			t.Error("a writer in another process wrote the digest while this process held the formula's lock (RL-85)")
		}
		release()
		if err := child.wait(); err != nil {
			t.Fatalf("writer child: %v\n%s", err, child.out.String())
		}
		if _, ok := dfrDigest(t, fx.root, formula).Lookup(key); !ok {
			t.Errorf("the child writer's digest lacks %+v", key)
		}
	})

	t.Run("the rebuild verb takes each formula's lock", func(t *testing.T) {
		fx := dfrNewFactory(t, true)
		dir := config.TelemetryDir(fx.root)
		const g, f = "aaa-g", "zzz-f"
		seedClosedRun(t, dir, fx.agent, g, "P1", 1)
		seedClosedRun(t, dir, fx.agent, f, "P1", 2)
		dfrRebuild(t)
		seedClosedRun(t, dir, fx.agent, g, "P2", 3)
		seedClosedRun(t, dir, fx.agent, f, "P2", 4)
		fPath := telemetry.LearnedDigestPath(dir, f)
		fBefore := dfrStat(t, fPath)

		release := dfrHoldLock(t, digestLockPath(fx.root, f))
		var rebuildErr error
		done := make(chan struct{})
		go func() {
			rebuildErr = runTelemetry(telemetryCmd, []string{"rebuild"})
			close(done)
		}()
		t.Cleanup(func() {
			release()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
			}
		})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := dfrDigest(t, fx.root, g).Lookup(dfrKey(g, "P2")); ok {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, ok := dfrDigest(t, fx.root, g).Lookup(dfrKey(g, "P2")); !ok {
			t.Errorf("formula %s was not rebuilt while only %s's lock was held; other formulas are unaffected (RL-91)", g, f)
		}
		time.Sleep(300 * time.Millisecond) // the rebuild has reached the held formula
		if held := dfrStat(t, fPath); held != fBefore {
			t.Errorf("the rebuild wrote %s while its lock was held (RL-91)", f)
		}
		release()
		select {
		case <-done:
			if rebuildErr != nil {
				t.Fatalf("rebuild: %v", rebuildErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the rebuild did not finish within 5 s of the lock's release")
		}
		if _, ok := dfrDigest(t, fx.root, f).Lookup(dfrKey(f, "P2")); !ok {
			t.Errorf("formula %s was not rebuilt after its lock was released", f)
		}
	})

	t.Run("the rebuild verb creates the lock file, gate off too", func(t *testing.T) {
		fx := dfrNewFactory(t, false)
		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, "lock-f", "P1", 1)
		dfrRebuild(t)
		if _, err := os.Stat(digestLockPath(fx.root, "lock-f")); err != nil {
			t.Errorf("af telemetry rebuild did not create digest-state/lock-f.lock with the gate off (RL-91, B2-17): %v", err)
		}
	})
}

var (
	dfrBandKeysToday    = []string{"aggregates", "escalations", "escalations_zero_because", "formulas", "min_runs", "rows", "state", "stats", "v"}
	dfrCompareKeysToday = []string{"arm_size", "audit", "checks", "excluded", "formula", "learned_min_runs", "runs", "state", "stats", "surface", "v", "verdict"}
)

func dfrWithBasis(keys []string) string {
	all := append(append([]string{}, keys...), "basis", "read_at")
	sort.Strings(all)
	return strings.Join(all, ",")
}

func dfrStripReadAt(t *testing.T, out string) string {
	t.Helper()
	m := dfrDecodeMap(t, out)
	delete(m, "read_at")
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestBandCompareCarryBasisAndReadAt: band and compare payloads always carry basis (the named
// constant) and read_at (the read clock, TimestampLayout); the error envelope stays three keys
// (K10, RL-83, RL-109).
func TestBandCompareCarryBasisAndReadAt(t *testing.T) {
	at := time.Date(2026, 11, 22, 10, 11, 12, 345_000_000, time.UTC)
	wantReadAt := at.Format(telemetry.TimestampLayout)
	fixture := func(t *testing.T) string {
		resetReportFlags(t)
		root := seedCompareArms(t, isoArmsBefore, isoArmsAfter)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		return root
	}
	both := func(t *testing.T) (string, string) {
		return dfrBandOut(t), dfrCompareOut(t, compareTestFormula, compareIDs("b", 5), compareIDs("a", 5))
	}
	carry := func(t *testing.T, name, out string, today []string, wantState string) {
		t.Helper()
		m := dfrDecodeMap(t, out)
		if s := dfrString(m, "state"); s != wantState {
			t.Fatalf("%s state = %q, want %q; the fixture is not reaching that state", name, s, wantState)
		}
		if got := strings.Join(dfrKeysOf(m), ","); got != dfrWithBasis(today) {
			t.Errorf("%s keys = %s, want today's keys plus basis and read_at: %s (RL-83)", name, got, dfrWithBasis(today))
		}
		if b := dfrString(m, "basis"); b != telemetryDecisionBasis {
			t.Errorf("%s basis = %q, want telemetryDecisionBasis (K10, Z-10)", name, b)
		}
		if r := dfrString(m, "read_at"); r != wantReadAt {
			t.Errorf("%s read_at = %q, want %q (RL-109: the read clock in TimestampLayout)", name, r, wantReadAt)
		}
	}

	t.Run("ok", func(t *testing.T) {
		fixture(t)
		dfrFixReadClock(t, at)
		band, cmp := both(t)
		carry(t, "band", band, dfrBandKeysToday, telemetryStateOK)
		carry(t, "compare", cmp, dfrCompareKeysToday, telemetryStateOK)
	})

	t.Run("degraded", func(t *testing.T) {
		root := fixture(t)
		appendMalformedTelemetryLine(t, root, compareTestAgent)
		dfrFixReadClock(t, at)
		band, cmp := both(t)
		carry(t, "band", band, dfrBandKeysToday, telemetryStateDegraded)
		carry(t, "compare", cmp, dfrCompareKeysToday, telemetryStateDegraded)
	})

	t.Run("no verdict while a close is in progress", func(t *testing.T) {
		root := fixture(t)
		dfrFixReadClock(t, at)
		dfrLowerWaitBound(t, 300*time.Millisecond)
		dfrWriteMarker(t, root, compareTestFormula, os.Getpid(), time.Now())
		band, cmp := both(t)
		for name, out := range map[string]string{"band": band, "compare": cmp} {
			m := dfrDecodeMap(t, out)
			if got := strings.Join(dfrKeysOf(m), ","); got != "error,state,v" ||
				dfrString(m, "state") != telemetryStateError || dfrString(m, "error") != dfrInProgress(compareTestFormula) {
				t.Errorf("%s with a live close of its formula past the bound = %s, want exactly {v, state: error, error: %q} (DD:358)",
					name, strings.TrimSpace(out), dfrInProgress(compareTestFormula))
			}
		}
	})

	t.Run("a refusal is the 3-key envelope", func(t *testing.T) {
		fixture(t)
		dfrFixReadClock(t, at)
		enableTelemetryJSON(t)
		out, err := runTelemetryJSON(t, "compare")
		if err != nil {
			t.Fatalf("compare --json: %v", err)
		}
		if got := strings.Join(dfrKeysOf(dfrDecodeMap(t, out)), ","); got != "error,state,v" {
			t.Errorf("compare refusal keys = %s, want error,state,v (RL-83)", got)
		}
	})

	t.Run("basis names no secret", func(t *testing.T) {
		lower := strings.ToLower(telemetryDecisionBasis)
		for _, needle := range []string{"authorization", "basic ", "bearer ", "telemetry.auth", "header_name"} {
			if strings.Contains(lower, needle) {
				t.Errorf("telemetryDecisionBasis contains %q (B2-14)", needle)
			}
		}
	})

	t.Run("only read_at depends on the clock", func(t *testing.T) {
		fixture(t)
		band1, cmp1 := both(t)
		time.Sleep(5 * time.Millisecond)
		band2, cmp2 := both(t)
		for name, outs := range map[string][2]string{"band": {band1, band2}, "compare": {cmp1, cmp2}} {
			for _, out := range outs {
				if _, ok := dfrDecodeMap(t, out)["read_at"]; !ok {
					t.Errorf("%s payload has no read_at (RL-83)", name)
				}
			}
			if a, b := dfrStripReadAt(t, outs[0]), dfrStripReadAt(t, outs[1]); a != b {
				t.Errorf("two %s reads differ outside read_at:\n%s\n%s", name, a, b)
			}
		}
	})
}
