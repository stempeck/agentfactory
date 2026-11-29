package cmd

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// twoStepTOML is a formula with two steps and no dependency between them, so that closing the
// first leaves the second open and `af done` never reaches the completion path. That matters
// for the off-path test: the WORK_DONE mail seam is legitimately called on a FINAL af done, so
// a panic-on-call stub is only honest while a step remains.
const twoStepTOML = `
formula = "offpath"
type = "workflow"
version = 1
[[steps]]
id = "step1"
title = "Step 1"
description = "First"
[[steps]]
id = "step2"
title = "Step 2"
description = "Second"
`

// lifecycleFixture is one factory root wired for all three instrumented verbs: a git repo with
// factory.json, agents.json, a two-step formula, an issue store, and the agent's work dir.
type lifecycleFixture struct {
	root    string
	agent   string
	workDir string
	mem     *memstore.Store
}

// newLifecycleFixture chdirs into the agent's work dir and resolves the factory root exactly
// the way the verbs will, so that assertions and production code name the same paths even when
// the temporary directory sits behind a symlink.
func newLifecycleFixture(t *testing.T) lifecycleFixture {
	t.Helper()
	t.Setenv("AF_ACTOR", "manager")
	root, agentDir := createTestFormulaFactoryWithTOML(t, "offpath", "manager", twoStepTOML)
	if err := os.MkdirAll(config.StoreDir(root), 0o755); err != nil {
		t.Fatalf("mkdir store dir: %v", err)
	}

	t.Chdir(agentDir)
	workDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	resolvedRoot, err := resolveInvokerRoot(workDir)
	if err != nil {
		t.Fatalf("resolveInvokerRoot: %v", err)
	}

	return lifecycleFixture{root: resolvedRoot, agent: "manager", workDir: workDir, mem: installMemStore(t)}
}

// runLifecycleVerbs drives af sling, af prime and af done once each against the fixture, in the
// order a real run performs them. It returns everything written to stderr, because the
// warn-once discipline this phase adds is a stderr behaviour.
//
// The two cobra verbs are driven through their RunE entry points rather than through the inner
// functions the emission sites live in. That is deliberate: the per-invocation clock and the
// gate reading are established at those entry points, so an implementation that recorded but
// never wired them would pass a test that called the inner functions directly.
func runLifecycleVerbs(t *testing.T, fx lifecycleFixture) string {
	t.Helper()

	setSlingFlagsForTest(t, "offpath", fx.agent)

	return captureStderr(t, func() {
		var out bytes.Buffer
		newCmd := func() *cobra.Command {
			c := &cobra.Command{}
			c.SetContext(t.Context())
			c.SetOut(&out)
			c.SetErr(&out)
			return c
		}

		if err := runSling(newCmd(), nil); err != nil {
			t.Fatalf("af sling: %v", err)
		}
		if readHookedFormulaID(fx.workDir) == "" {
			t.Fatal("af sling did not persist .runtime/hooked_formula; the fixture is not driving a real run")
		}

		if err := runPrime(newCmd(), nil); err != nil {
			t.Fatalf("af prime: %v", err)
		}
		if _, err := os.Stat(filepath.Join(fx.workDir, ".runtime", "step_primed")); err != nil {
			t.Fatalf("af prime did not write .runtime/step_primed: %v", err)
		}

		if err := runDoneCore(t.Context(), fx.workDir, false, ""); err != nil {
			t.Fatalf("af done: %v", err)
		}
	})
}

// setSlingFlagsForTest sets the sling package globals for one test and restores them, the
// save/restore idiom sling_reset_gate_test.go uses.
func setSlingFlagsForTest(t *testing.T, formulaName, agent string) {
	t.Helper()
	origName, origAgent, origNoLaunch, origReset, origModel :=
		slingFormulaName, slingAgent, slingNoLaunch, slingReset, slingModel
	slingFormulaName, slingAgent, slingNoLaunch, slingReset, slingModel = formulaName, agent, true, false, ""
	t.Cleanup(func() {
		slingFormulaName, slingAgent, slingNoLaunch, slingReset, slingModel =
			origName, origAgent, origNoLaunch, origReset, origModel
	})
}

// installPanicSeams replaces every ADR-009 seam that reaches a subprocess, a mailbox or the
// network with a stub that fails the test if it is ever called.
//
// The four done.go mail seams each begin with an isTestBinary() early return, which replacing
// the whole var bypasses — so these stubs genuinely observe every call, which is why the caller
// must drive a NON-FINAL af done.
func installPanicSeams(t *testing.T) {
	t.Helper()
	origExport := telemetry.Export
	origLaunch := launchAgentSession
	origWorkDone := sendWorkDoneMail
	origEscalation := sendEscalationMail
	origImprovement := sendImprovementMail
	origNudge := deliverImprovementNudge

	telemetry.Export = func(config.TelemetryConfig, []byte) error {
		t.Errorf("telemetry.Export was called with the gate off")
		return nil
	}
	launchAgentSession = func(*cobra.Command, string, string, string, string, string, launchGates) error {
		t.Errorf("launchAgentSession was called")
		return nil
	}
	sendWorkDoneMail = func(string, string, string, int) error {
		t.Errorf("sendWorkDoneMail was called")
		return nil
	}
	sendEscalationMail = func(string, string, string, string) error {
		t.Errorf("sendEscalationMail was called")
		return nil
	}
	sendImprovementMail = func(string, string, string) error {
		t.Errorf("sendImprovementMail was called")
		return nil
	}
	deliverImprovementNudge = func(string, string) error {
		t.Errorf("deliverImprovementNudge was called")
		return nil
	}

	t.Cleanup(func() {
		telemetry.Export = origExport
		launchAgentSession = origLaunch
		sendWorkDoneMail = origWorkDone
		sendEscalationMail = origEscalation
		sendImprovementMail = origImprovement
		deliverImprovementNudge = origNudge
	})
}

// TestTelemetryOffPathBudget pins the stated off-path contract for the three instrumented verbs:
// when the gate is off, each performs at most root resolution plus one gate-file read, and
// nothing else — no telemetry write, no config read, no network, no subprocess.
//
// The clause "at most one gate-file read" is not counted at runtime: this repository has no
// syscall counter and building one would be new infrastructure for a single assertion. It is
// instead enforced statically, by parsing each verb's file and counting the calls to the gate
// reader — a check that fails on the drift it exists to catch (a second reader appearing) while
// costing nothing to run. Everything else below is a runtime observation.
//
// Deliberately scoped to sling/prime/done. The genuinely hot verb is `af step current --json`,
// fired by the fidelity hook on essentially every turn, and this phase does not instrument it —
// claiming a budget there would imply a cost that was never measured where it matters.
func TestTelemetryOffPathBudget(t *testing.T) {
	t.Run("gate off: the three verbs do no telemetry work", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		installNoopLaunchSession(t)
		installPanicSeams(t)

		if _, err := os.Stat(telemetryGateFile(fx.root)); !os.IsNotExist(err) {
			t.Fatalf("fixture must start with no gate file; stat err = %v", err)
		}

		// Poison both surfaces an emitting implementation would have to touch. The config is
		// unparseable, and a plain file occupies the directory path AppendEvent would create,
		// so any emission attempt both fails and warns.
		writeTelemetryJSON(t, fx.root, "{ not json")
		telemetryDir := config.TelemetryDir(fx.root)
		if err := os.WriteFile(telemetryDir, []byte("x"), 0o644); err != nil {
			t.Fatalf("poison telemetry dir path: %v", err)
		}

		stderr := runLifecycleVerbs(t, fx)

		if got, err := os.ReadFile(telemetryDir); err != nil || string(got) != "x" {
			t.Errorf("the telemetry directory path changed: contents = %q, err = %v; "+
				"a verb tried to record with the gate off", string(got), err)
		}
		// Any error is acceptable here: the poison above occupies the directory path with a
		// plain file, so a records directory could only exist if something removed it.
		if _, err := os.Stat(filepath.Join(telemetryDir, "steps")); err == nil {
			t.Error("a records directory was created with the gate off")
		}
		if _, err := os.Stat(telemetryGateFile(fx.root)); !os.IsNotExist(err) {
			t.Errorf("a verb created the gate file; stat err = %v", err)
		}
		if strings.Contains(strings.ToLower(stderr), "telemetry") {
			t.Errorf("stderr mentions telemetry with the gate off:\n%s", stderr)
		}

		// Factory-root placement is the real protection for the records, so nothing
		// telemetry-shaped may appear under .runtime/ where a reset would take it.
		strays, _ := filepath.Glob(filepath.Join(fx.workDir, ".runtime", "*telemetry*"))
		if len(strays) > 0 {
			t.Errorf("telemetry files written under .runtime/: %v", strays)
		}
	})

	t.Run("each instrumented verb reads the gate at most once", func(t *testing.T) {
		for _, file := range []string{"sling.go", "prime.go", "done.go"} {
			got := countCallsTo(t, filepath.Join(".", file), "telemetryFactoryEnabled")
			if got > 1 {
				t.Errorf("%s calls telemetryFactoryEnabled %d times, want at most 1: "+
					"the off-path budget is one gate-file read per verb, and a second reader is "+
					"also a second place for the exact-match rule to drift", file, got)
			}
		}
	})

	// Without this arm the whole test passes against an implementation that emits nothing at
	// all — which is exactly the state of the tree before this phase.
	t.Run("non-vacuity control: with the gate on, records do appear", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		installNoopLaunchSession(t)
		if err := os.WriteFile(telemetryGateFile(fx.root), []byte("on\n"), 0o644); err != nil {
			t.Fatalf("write gate file: %v", err)
		}

		runLifecycleVerbs(t, fx)

		records, _, err := telemetry.ReadEvents(config.TelemetryDir(fx.root),
			telemetry.Filter{Agent: fx.agent})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		kinds := map[string]int{}
		for _, r := range records {
			kinds[r.Event]++
			if r.Verb == "" {
				t.Errorf("record %+v carries no verb", r)
			}
			if _, perr := time.Parse(telemetry.TimestampLayout, r.TS); perr != nil {
				t.Errorf("record ts %q does not parse with the record layout: %v", r.TS, perr)
			}
		}
		for _, want := range []string{
			telemetry.EventInstanceStart, telemetry.EventStepStart, telemetry.EventStepEnd,
		} {
			if kinds[want] != 1 {
				t.Errorf("recorded %d %s events, want exactly 1 (all kinds: %v)", kinds[want], want, kinds)
			}
		}

		// af sling records BEFORE it persists .runtime/hooked_formula, so the instance id has
		// to come from the in-process value. Without this the site could pass nothing and every
		// other assertion would still hold.
		instance := readHookedFormulaID(fx.workDir)
		if instance == "" {
			t.Fatal("no hooked_formula after the run; the fixture is not driving a real sling")
		}
		for _, r := range records {
			if r.InstanceID != instance {
				t.Errorf("%s record carries instance_id %q, want the run's instance %q",
					r.Event, r.InstanceID, instance)
			}
		}
	})
}

// countCallsTo parses one Go source file and counts calls to the named function.
func countCallsTo(t *testing.T, path, name string) int {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	count := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == name {
			count++
		}
		return true
	})
	return count
}

// TestPrimeNoNetworkIO pins the rule that af prime records but never exports.
//
// af prime runs from Claude Code's SessionStart hook, on the path that must not block, and an
// export there would put a network round trip in front of every session start. Records are
// appended and the backlog is left for af done, which is the only verb that drains.
func TestPrimeNoNetworkIO(t *testing.T) {
	t.Run("prime records a step_start and exports nothing", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		if err := os.WriteFile(telemetryGateFile(fx.root), []byte("on\n"), 0o644); err != nil {
			t.Fatalf("write gate file: %v", err)
		}
		// A fully valid, reachable-looking endpoint, so an implementation that wanted to
		// export could.
		writeTelemetryJSON(t, fx.root, `{"endpoint":"http://127.0.0.1:5080","export_timeout_ms":500}`)

		orig := telemetry.Export
		telemetry.Export = func(config.TelemetryConfig, []byte) error {
			t.Errorf("af prime performed network I/O: telemetry.Export was called")
			return nil
		}
		t.Cleanup(func() { telemetry.Export = orig })

		epic, step := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)

		if err := runPrimeInFixture(t); err != nil {
			t.Fatalf("af prime: %v", err)
		}

		records, _, err := telemetry.ReadEvents(config.TelemetryDir(fx.root),
			telemetry.Filter{Agent: fx.agent})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		var starts int
		for _, r := range records {
			if r.Event == telemetry.EventStepStart {
				starts++
				if r.StepID != step.ID {
					t.Errorf("step_start step_id = %q, want %q", r.StepID, step.ID)
				}
				if r.Verb != "prime" {
					t.Errorf("step_start verb = %q, want %q", r.Verb, "prime")
				}
			}
		}
		if starts != 1 {
			t.Fatalf("recorded %d step_start events, want exactly 1 (records: %+v)", starts, records)
		}

		// The sharpest single assertion: prime recorded, and moved no cursor. A drain would
		// have written one.
		if _, err := os.Stat(filepath.Join(config.TelemetryDir(fx.root), ".cursor-"+fx.agent)); !os.IsNotExist(err) {
			t.Errorf("af prime advanced the export cursor; stat err = %v", err)
		}
		stats, err := telemetry.Stats(config.TelemetryDir(fx.root), fx.agent)
		if err != nil {
			t.Fatalf("Stats: %v", err)
		}
		if stats.Backlog < 1 {
			t.Errorf("backlog = %d, want the records left for af done to drain", stats.Backlog)
		}
	})

	t.Run("re-priming the same step records nothing further", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		if err := os.WriteFile(telemetryGateFile(fx.root), []byte("on\n"), 0o644); err != nil {
			t.Fatalf("write gate file: %v", err)
		}
		epic, _ := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)

		for i := 0; i < 3; i++ {
			if err := runPrimeInFixture(t); err != nil {
				t.Fatalf("af prime %d: %v", i, err)
			}
		}
		if got := countEvents(t, fx.root, fx.agent, telemetry.EventStepStart); got != 1 {
			t.Errorf("three primes of the same step recorded %d step_start events, want 1", got)
		}
	})

	t.Run("prime.go reaches no network package", func(t *testing.T) {
		// A package-wide check is impossible: config_models.go already imports net/http. The
		// scan is scoped to the files whose zero-network-I/O contract is being pinned — which is
		// every file af prime's own body reaches into, not just prime.go. #668 K7/K16 moved the
		// economics and admission blocks into their own files; a guard that still parsed prime.go
		// alone would keep passing while the contract moved out from under it.
		for _, name := range []string{"prime.go", "prime_economics.go", "tokenomics_admission.go"} {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parsing %s: %v", name, err)
			}
			for _, imp := range file.Imports {
				path, uerr := strconv.Unquote(imp.Path.Value)
				if uerr != nil {
					continue
				}
				if path == "net" || strings.HasPrefix(path, "net/") || path == "crypto/tls" {
					t.Errorf("%s imports %q; af prime must perform zero network I/O", name, path)
				}
			}
		}
	})
}

// runPrimeInFixture drives af prime through its RunE entry point, where the per-invocation
// clock and the single gate read are established.
func runPrimeInFixture(t *testing.T) error {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	return runPrime(cmd, nil)
}

// seedFormulaBeads creates a formula-instance epic with one open step in the fixture's store.
func seedFormulaBeads(t *testing.T, fx lifecycleFixture) (issuestore.Issue, issuestore.Issue) {
	t.Helper()
	ctx := t.Context()
	epic, err := fx.mem.Create(ctx, issuestore.CreateParams{
		Title: "Formula: offpath", Type: issuestore.TypeEpic,
		Labels: []string{"formula-instance"}, Assignee: fx.agent,
	})
	if err != nil {
		t.Fatalf("seed epic: %v", err)
	}
	step, err := fx.mem.Create(ctx, issuestore.CreateParams{
		Title: "Step 1", Parent: epic.ID, Type: issuestore.TypeTask,
		Labels: []string{"formula-step", stepIDLabelPrefix + "step-1"}, Assignee: fx.agent, Description: "First",
	})
	if err != nil {
		t.Fatalf("seed step: %v", err)
	}
	return epic, step
}

func countEvents(t *testing.T, root, agent, kind string) int {
	t.Helper()
	records, _, err := telemetry.ReadEvents(config.TelemetryDir(root), telemetry.Filter{Agent: agent})
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	n := 0
	for _, r := range records {
		if r.Event == kind {
			n++
		}
	}
	return n
}

// TestTelemetryRecordsSurviveResetBothPaths pins the placement decision that makes the records
// worth keeping: they live at the factory root, not under .runtime/, so the three things that
// wipe an agent's runtime state cannot take them.
//
// af sling --reset is two different code paths — resetAgentState for --agent alone, and the
// inline branch for --formula plus --agent — and formula completion is a third. A prior attempt
// at this feature stored its step-start anchor in .runtime/ and added its removal to the
// completion cleanup, destroying the record at the exact moment it became answerable.
func TestTelemetryRecordsSurviveResetBothPaths(t *testing.T) {
	seed := func(t *testing.T, root, agent string) []byte {
		t.Helper()
		ev := telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
			TS: "2026-07-22T18:31:10.500Z", Agent: agent, InstanceID: "i1", StepID: "s1",
			Verb: "done", VerbMS: 12, DurationMS: 1000, Status: telemetry.StatusClosed,
		}
		if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
			t.Fatalf("seed telemetry record: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(config.TelemetryDir(root), "steps", agent+".jsonl"))
		if err != nil {
			t.Fatalf("read seeded records: %v", err)
		}
		return raw
	}

	assertIntact := func(t *testing.T, root, agent string, want []byte) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(config.TelemetryDir(root), "steps", agent+".jsonl"))
		if err != nil {
			t.Fatalf("records file gone after the reset: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("records changed:\n got %s\nwant %s", got, want)
		}
		records, _, err := telemetry.ReadEvents(config.TelemetryDir(root), telemetry.Filter{Agent: agent})
		if err != nil {
			t.Fatalf("ReadEvents after reset: %v", err)
		}
		if len(records) != 1 || records[0].StepID != "s1" {
			t.Errorf("records after reset = %+v, want the one seeded s1 record", records)
		}
	}

	assertRuntimeWiped := func(t *testing.T, workDir string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(workDir, ".runtime", "hooked_formula")); !os.IsNotExist(err) {
			t.Errorf("the reset did not actually wipe .runtime/hooked_formula (stat err = %v); "+
				"the survival assertion above would pass vacuously", err)
		}
	}

	t.Run("path A: resetAgentState (--agent alone)", func(t *testing.T) {
		dir := t.TempDir()
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		installMemStore(t)
		workDir := config.AgentDir(root, "solver")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatalf("mkdir agent dir: %v", err)
		}
		writeRuntimeFile(t, workDir, "hooked_formula", "af-inst-01")
		want := seed(t, root, "solver")

		var buf bytes.Buffer
		if err := resetAgentState(t.Context(), &buf, root, "solver", "test-reset"); err != nil {
			t.Fatalf("resetAgentState: %v", err)
		}

		assertRuntimeWiped(t, workDir)
		assertIntact(t, root, "solver", want)
	})

	t.Run("path B: the inline --formula + --agent branch", func(t *testing.T) {
		root, agentDir := createTestFormulaFactoryWithTOML(t, "survive", "solver", strings.Replace(twoStepTOML, `"offpath"`, `"survive"`, 1))
		if err := os.MkdirAll(config.StoreDir(root), 0o755); err != nil {
			t.Fatalf("mkdir store dir: %v", err)
		}
		installMemStore(t)
		installNoopLaunchSession(t)
		writeRuntimeFile(t, agentDir, "hooked_formula", "af-inst-01")
		want := seed(t, root, "solver")

		origReset := slingReset
		slingReset = true
		t.Cleanup(func() { slingReset = origReset })
		setSlingFlagsForTest(t, "survive", "solver")
		slingReset = true

		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		// The reset block runs unconditionally before instantiation, so an error afterwards
		// still exercises the path under test.
		_ = runFormulaInstantiation(cmd, root, agentDir, nil)

		// This path cannot use assertRuntimeWiped: the same verb re-instantiates immediately
		// after the wipe and legitimately writes a fresh hooked_formula. What proves the reset
		// really ran is that the marker no longer names the instance that was seeded before it.
		if got := readHookedFormulaID(agentDir); got == "af-inst-01" {
			t.Error("the reset did not wipe .runtime/hooked_formula; the survival assertion below " +
				"would pass vacuously")
		}
		assertIntact(t, root, "solver", want)
	})

	t.Run("path C: formula-completion cleanup", func(t *testing.T) {
		root := t.TempDir()
		workDir := config.AgentDir(root, "solver")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatalf("mkdir agent dir: %v", err)
		}
		writeRuntimeFile(t, workDir, "hooked_formula", "af-inst-01")
		want := seed(t, root, "solver")

		cleanupRuntimeArtifacts(workDir)

		assertRuntimeWiped(t, workDir)
		assertIntact(t, root, "solver", want)
	})
}

// TestReportRendersOpenStep pins the local report surface — the answer to "which step is slow"
// that an operator can get in one command with no backend provisioned at all.
//
// The open row is the point. A step_start with no matching step_end yields NO window from
// DeriveWindows, deliberately: inventing an end would put a fabricated duration into a backend.
// The report is therefore the only surface that can show a stuck or in-flight step, and it has
// to pair the records itself rather than reuse the window join.
func TestReportRendersOpenStep(t *testing.T) {
	setup := func(t *testing.T) string {
		t.Helper()
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		if err := os.WriteFile(telemetryGateFile(root), []byte("on\n"), 0o644); err != nil {
			t.Fatalf("write gate file: %v", err)
		}
		resetReportFlags(t)
		return root
	}

	appendRecord := func(t *testing.T, root string, ev telemetry.StepEvent) {
		t.Helper()
		if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}

	t.Run("an open step renders with elapsed-so-far", func(t *testing.T) {
		root := setup(t)
		openedAt := time.Now().UTC().Add(-90 * time.Second).Format(telemetry.TimestampLayout)

		appendRecord(t, root, telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
			TS: "2026-07-22T18:31:04.112Z", Agent: "manager", Formula: "offpath",
			InstanceID: "i1", StepID: "s-closed", StepSeq: 1, StepTitle: "Phase 1",
			Model: "fable-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "prime", VerbMS: 12,
		})
		appendRecord(t, root, telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
			TS: "2026-07-22T18:31:10.500Z", Agent: "manager", Formula: "offpath",
			InstanceID: "i1", StepID: "s-closed", StepSeq: 1, StepTitle: "Phase 1",
			Model: "fable-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "done", VerbMS: 77,
			DurationMS: 6388, Status: telemetry.StatusClosed,
		})
		appendRecord(t, root, telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
			TS: openedAt, Agent: "manager", Formula: "offpath",
			InstanceID: "i1", StepID: "s-open", StepSeq: 2, StepTitle: "Phase 2",
			Model: "fable-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "prime", VerbMS: 9,
		})

		out := captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("af telemetry report: %v", err)
			}
		})

		openLine := lineContaining(t, out, "Phase 2")
		if !strings.Contains(openLine, "open") {
			t.Errorf("the open step's row does not say open:\n%s", openLine)
		}
		if !strings.Contains(openLine, "1m") && !strings.Contains(openLine, "90s") {
			t.Errorf("the open step's row carries no elapsed-so-far (seeded 90s ago):\n%s", openLine)
		}

		closedLine := lineContaining(t, out, "Phase 1")
		if strings.Contains(closedLine, "open") {
			t.Errorf("a closed step was rendered as open:\n%s", closedLine)
		}
		if !strings.Contains(closedLine, "6.388s") && !strings.Contains(closedLine, "6388") {
			t.Errorf("the closed step's row carries no recorded duration:\n%s", closedLine)
		}

		lower := strings.ToLower(out)
		for _, col := range []string{"agent", "step", "status", "duration", "started", "model", "verb_ms"} {
			if !strings.Contains(lower, col) {
				t.Errorf("report header is missing the %q column:\n%s", col, out)
			}
		}
		if !strings.Contains(lower, "backend") {
			t.Errorf("report no longer says where the backend's own figures come from:\n%s", out)
		}

		// Exact fields, never lowercase substrings: "in" and "out" occur inside any English line.
		costColumns := []string{"COST", "IN", "OUT", "CACHE_READ", "CACHE_WRITE", "USD"}
		header := strings.Fields(lineContaining(t, out, "AGENT"))
		for _, col := range costColumns {
			if !slices.Contains(header, col) {
				t.Errorf("report header is missing the %q cost column: %q", col, header)
			}
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		footer := lines[len(lines)-1]
		footerWords := strings.FieldsFunc(footer, func(r rune) bool {
			return !(r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
		})
		for _, col := range costColumns[1:] {
			if !slices.Contains(footerWords, col) {
				t.Errorf("the footer does not name the %q column it explains: %q", col, footer)
			}
		}
		if strings.Contains(footer, "Latency only") {
			t.Errorf("the footer still says the table is latency only, beside %d cost columns: %q",
				len(costColumns), footer)
		}
	})

	t.Run("output is deterministic and agents are enumerated in sorted order", func(t *testing.T) {
		root := setup(t)
		// Seeded for BOTH fixture agents, and for "supervisor" first, so that a renderer which
		// dropped the sort and ranged the agents map directly would produce a different order
		// on some run. With only one agent holding records the sort is unobservable.
		for _, agent := range []string{"supervisor", "manager"} {
			for _, id := range []string{"s1", "s2"} {
				appendRecord(t, root, telemetry.StepEvent{
					V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
					TS: "2026-07-22T18:31:04.112Z", Agent: agent, InstanceID: "i1", StepID: id,
					StepTitle: agent + "-" + id, Verb: "prime",
				})
				appendRecord(t, root, telemetry.StepEvent{
					V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
					TS: "2026-07-22T18:31:10.500Z", Agent: agent, InstanceID: "i1", StepID: id,
					StepTitle: agent + "-" + id, Verb: "done", DurationMS: 6388, Status: telemetry.StatusClosed,
				})
			}
		}
		render := func() string {
			return captureStdout(t, func() {
				if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
					t.Fatalf("af telemetry report: %v", err)
				}
			})
		}
		first, second := render(), render()
		if first != second {
			t.Errorf("report output is not deterministic:\n--- first ---\n%s\n--- second ---\n%s", first, second)
		}
		// Read the agent column off every rendered row rather than comparing substring
		// positions: with a map-ordered renderer the latter only fails on some runs.
		var seen []string
		for _, line := range strings.Split(first, "\n") {
			for _, agent := range []string{"manager", "supervisor"} {
				if strings.HasPrefix(line, agent) {
					if len(seen) == 0 || seen[len(seen)-1] != agent {
						seen = append(seen, agent)
					}
				}
			}
		}
		want := []string{"manager", "supervisor"}
		if len(seen) != len(want) || seen[0] != want[0] || seen[1] != want[1] {
			t.Errorf("agents rendered in order %v, want %v (sorted):\n%s", seen, want, first)
		}
	})

	t.Run("a log that cannot be read says so instead of reporting no records", func(t *testing.T) {
		root := setup(t)
		stepsDir := filepath.Join(config.TelemetryDir(root), "steps")
		if err := os.MkdirAll(stepsDir, 0o755); err != nil {
			t.Fatalf("mkdir steps: %v", err)
		}
		if err := os.WriteFile(filepath.Join(stepsDir, "manager.jsonl"), []byte("{ not json\n"), 0o644); err != nil {
			t.Fatalf("seed corrupt log: %v", err)
		}

		out := captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("af telemetry report: %v", err)
			}
		})
		// "No step records yet" is a false statement about a factory whose records exist and
		// cannot be parsed, which is precisely when an operator needs to be told.
		if !strings.Contains(out, "unreadable lines skipped") {
			t.Errorf("a log of only unparseable lines reported no loss:\n%s", out)
		}
	})

	t.Run("a factory with no records reports cleanly", func(t *testing.T) {
		setup(t)
		out := captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("af telemetry report with no records: %v", err)
			}
		})
		if strings.Contains(strings.ToLower(out), "warning") {
			t.Errorf("an empty report warned:\n%s", out)
		}
	})

	t.Run("report does not export unless asked", func(t *testing.T) {
		root := setup(t)
		writeTelemetryJSON(t, root, `{"endpoint":"http://127.0.0.1:5080","export_timeout_ms":500}`)
		appendRecord(t, root, telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
			TS: "2026-07-22T18:31:10.500Z", Agent: "manager", InstanceID: "i1", StepID: "s1",
			StepTitle: "Phase 1", Verb: "done", DurationMS: 6388, Status: telemetry.StatusClosed,
		})

		calls := 0
		orig := telemetry.Export
		telemetry.Export = func(config.TelemetryConfig, []byte) error { calls++; return nil }
		t.Cleanup(func() { telemetry.Export = orig })

		captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("report: %v", err)
			}
		})
		if calls != 0 {
			t.Errorf("a plain report exported %d times, want 0", calls)
		}

		if err := telemetryCmd.Flags().Set("export", "true"); err != nil {
			t.Fatalf("set --export: %v", err)
		}
		captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("report --export: %v", err)
			}
		})
		if calls != 1 {
			t.Errorf("report --export exported %d times, want exactly 1", calls)
		}
		if _, err := os.Stat(filepath.Join(config.TelemetryDir(root), ".cursor-manager")); err != nil {
			t.Errorf("report --export did not advance the export cursor: %v", err)
		}
	})

	t.Run("a traversing --agent is refused, not followed", func(t *testing.T) {
		setup(t)
		// The filter becomes a path segment under the records directory. The write side
		// validates for this reason; so must the read side.
		for _, bad := range []string{"../../../../etc/passwd", "a/b", ".."} {
			err := runTelemetry(telemetryCmd, []string{"report"})
			if err != nil {
				t.Fatalf("baseline report failed: %v", err)
			}
			if setErr := telemetryCmd.Flags().Set("agent", bad); setErr != nil {
				t.Fatalf("set --agent %q: %v", bad, setErr)
			}
			if err := runTelemetry(telemetryCmd, []string{"report"}); err == nil {
				t.Errorf("--agent %q was accepted; a report must not read a traversed path", bad)
			}
			if setErr := telemetryCmd.Flags().Set("agent", ""); setErr != nil {
				t.Fatalf("reset --agent: %v", setErr)
			}
		}
	})

	t.Run("an unknown verb still errors", func(t *testing.T) {
		root := setup(t)
		if err := os.Remove(telemetryGateFile(root)); err != nil {
			t.Fatalf("remove gate file: %v", err)
		}
		err := runTelemetry(telemetryCmd, []string{"weird"})
		if err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("unknown verb error = %v, want one mentioning usage", err)
		}
		if _, statErr := os.Stat(telemetryGateFile(root)); !os.IsNotExist(statErr) {
			t.Errorf("an unknown verb wrote the gate file; stat err = %v", statErr)
		}
	})
}

// resetReportFlags restores the report flags after a test. They are registered on the shared
// telemetryCmd, and every telemetry test calls runTelemetry directly rather than through cobra
// parsing, so a value set in one test would otherwise leak into the next.
func resetReportFlags(t *testing.T) {
	t.Helper()
	set := func(name, value string) {
		if err := telemetryCmd.Flags().Set(name, value); err != nil {
			t.Fatalf("reset --%s: %v", name, err)
		}
	}
	clear := func() {
		set("instance", "")
		set("agent", "")
		set("export", "false")
		set("json", "false")
		set("formula", "")
		set("surface", "")
		set("before", "")
		set("after", "")
		set("verify-input-digest", "")
		set("fidelity", "")
		// #780 Phase 3 (G3.1): the report's filters and --requests. Each is reset only when it is
		// registered, so this helper keeps working for its ~60 callers before the flags land;
		// TestResetReportFlags_CoversEveryRegisteredFlag is what fails on a flag missing here.
		setIfRegistered := func(name, value string) {
			if telemetryCmd.Flags().Lookup(name) != nil {
				set(name, value)
			}
		}
		setIfRegistered("model", "")
		setIfRegistered("step", "")
		setIfRegistered("since", "")
		setIfRegistered("until", "")
		setIfRegistered("requests", "false")
	}
	clear()
	t.Cleanup(clear)
}

func lineContaining(t *testing.T, out, needle string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("no line containing %q in:\n%s", needle, out)
	return ""
}

// TestCorrelationKeysDerivablePerVerb pins that every identity key a record and a launched
// session share can actually be derived in each of the three verb contexts — and that where a
// value is genuinely unavailable the answer is the empty string, never a fabricated one.
//
// The sling row is the sharp one. At the instance_start site the worktree has not been created
// and .runtime/hooked_formula has not been written yet, so the instance id must come from the
// in-process value; a derivation that read the marker would report the PREVIOUS run's instance.
func TestCorrelationKeysDerivablePerVerb(t *testing.T) {
	root := setupTestFactoryForPrime(t)
	workDir := filepath.Join(root, ".agentfactory", "agents", "manager")
	writeRuntimeFile(t, workDir, "worktree_id", "wt-abc123")
	writeRuntimeFile(t, workDir, "hooked_formula", "af-inst-01")
	writeRuntimeFile(t, workDir, "model_override", "fable-5")

	t.Run("prime and done contexts read every key from .runtime/", func(t *testing.T) {
		keys, _ := telemetryIdentity(root, workDir, "manager", "", "")
		if keys.Agent != "manager" {
			t.Errorf("Agent = %q, want %q", keys.Agent, "manager")
		}
		if keys.WorktreeID != "wt-abc123" {
			t.Errorf("WorktreeID = %q, want %q", keys.WorktreeID, "wt-abc123")
		}
		if keys.FormulaInstance != "af-inst-01" {
			t.Errorf("FormulaInstance = %q, want %q", keys.FormulaInstance, "af-inst-01")
		}
		if keys.ModelProfile != "fable-5" {
			t.Errorf("ModelProfile = %q, want %q", keys.ModelProfile, "fable-5")
		}
		// Several factories can share a host and a backend; without a factory id their data
		// mingles into one indistinguishable stream.
		if keys.FactoryID != "test-factory" {
			t.Errorf("FactoryID = %q, want the factory.json name %q", keys.FactoryID, "test-factory")
		}
	})

	t.Run("sling context prefers the in-process instance id over a stale marker", func(t *testing.T) {
		writeRuntimeFile(t, workDir, "hooked_formula", "STALE-DO-NOT-USE")
		keys, _ := telemetryIdentity(root, workDir, "manager", "af-inst-fresh", "")
		if keys.FormulaInstance != "af-inst-fresh" {
			t.Errorf("FormulaInstance = %q, want the fresh in-process id %q — af sling writes "+
				"hooked_formula AFTER the instance_start site, so the marker holds the previous run",
				keys.FormulaInstance, "af-inst-fresh")
		}
		writeRuntimeFile(t, workDir, "hooked_formula", "af-inst-01")
	})

	t.Run("an empty .runtime yields empty strings, never fabricated values", func(t *testing.T) {
		bare := setupTestFactoryForPrime(t)
		bareWork := filepath.Join(bare, ".agentfactory", "agents", "supervisor")
		keys, _ := telemetryIdentity(bare, bareWork, "supervisor", "", "")
		if keys.WorktreeID != "" || keys.FormulaInstance != "" || keys.ModelProfile != "" {
			t.Errorf("keys from an empty .runtime = %+v, want empty strings for the three markers", keys)
		}
		if keys.Agent != "supervisor" {
			t.Errorf("Agent = %q, want %q", keys.Agent, "supervisor")
		}
		for name, v := range map[string]string{
			"FactoryID": keys.FactoryID, "Agent": keys.Agent, "WorktreeID": keys.WorktreeID,
			"FormulaInstance": keys.FormulaInstance, "ModelProfile": keys.ModelProfile,
		} {
			if strings.ContainsAny(v, `/\`) || strings.Contains(v, "..") {
				t.Errorf("%s = %q carries a path separator; these values build file paths", name, v)
			}
		}
	})

	t.Run("a factory with no name falls back to the root's base name", func(t *testing.T) {
		bare := t.TempDir()
		if err := os.MkdirAll(filepath.Join(bare, ".agentfactory"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		keys, _ := telemetryIdentity(bare, bare, "manager", "", "")
		if keys.FactoryID != filepath.Base(bare) {
			t.Errorf("FactoryID = %q, want the root base name %q", keys.FactoryID, filepath.Base(bare))
		}
	})
}

// ltcTableHeader is the report table's header after #780 Phase 3: the 15 columns of today, in
// their order (RL-105, DD:563), then the cost columns.
var ltcTableHeader = []string{
	"AGENT", "STEP", "STATUS", "DURATION", "STARTED", "MODEL", "VERB_MS", "CTX_START", "CTX_END",
	"CTX_PCT", "DELTA", "BOUND", "OCCUPANCY", "CONSUMPTION", "NOTES",
	"COST", "IN", "OUT", "CACHE_READ", "CACHE_WRITE", "USD",
}

// ltcPricedCell builds a cost_cell under a rate key the compiled table prices for the cell's
// model (standard speed and tier); costfx's own cell leaves the tier empty, which no row covers.
func ltcPricedCell(r *costfxRun, ts time.Time, stepID, part, settleID, model string, tok costfxTokens) telemetry.StepEvent {
	ev := r.cell(ts, telemetry.ScopeStep, stepID, part, settleID, tok)
	ev.ReportedModel, ev.Speed, ev.ServiceTier = model, "standard", "standard"
	return ev
}

// ltcFigure is the test's own sum of a set of committed cells: tokens by the table's classes and
// the dollars priced cell by cell through the compiled table, rounded once.
type ltcFigure struct {
	In, Out, CacheRead, CacheWrite int64
	priced                         []cost.Priced
}

func (x *ltcFigure) add(ev telemetry.StepEvent) {
	v := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	x.In += v(ev.InTokens)
	x.Out += v(ev.OutTokens)
	x.CacheRead += v(ev.CacheReadTokens)
	x.CacheWrite += v(ev.CacheCreationTokens)
	key := cost.RateKey{Model: ev.ReportedModel, Speed: ev.Speed, ServiceTier: ev.ServiceTier,
		InferenceGeo: ev.InferenceGeo, CtxBand: ev.CtxBand, Credited: ev.Credited, RateDay: ev.RateDay, Endpoint: ev.Endpoint}
	use := cost.Usage{Input: v(ev.InTokens), Output: v(ev.OutTokens), CacheRead: v(ev.CacheReadTokens),
		CacheWrite5m: v(ev.CacheCreationTokens) - v(ev.CacheCreation1hTokens), CacheWrite1h: v(ev.CacheCreation1hTokens)}
	x.priced = append(x.priced, cost.Rates.Price(key, use))
}

// usd is what the table prints for the figure: six places for a priced
// total, "partial" when some model has no rate, "no rate" when none has.
func (x ltcFigure) usd() string {
	p := cost.Total(x.priced...)
	switch p.State {
	case telemetry.RateStatePriced:
		return cost.FormatUSD(p, 6)
	case telemetry.RateStatePartial:
		return "partial"
	default:
		return "no rate"
	}
}

// ltcFieldStarts returns the byte offset of each whitespace-separated token of a line. The
// header's tokens hold no spaces, so on tabwriter output they are the column starts of every row.
func ltcFieldStarts(line string) []int {
	var starts []int
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && (i == 0 || line[i-1] == ' ') {
			starts = append(starts, i)
		}
	}
	return starts
}

// ltcCell is the trimmed text of column col of a tabwriter row, given the header's column starts.
func ltcCell(row string, starts []int, col int) string {
	if col >= len(starts) || starts[col] >= len(row) {
		return ""
	}
	end := len(row)
	if col+1 < len(starts) && starts[col+1] < end {
		end = starts[col+1]
	}
	return strings.TrimSpace(row[starts[col]:end])
}

var (
	ltcTotalLine = regexp.MustCompile(`^total (agent|model|run) (\S+)(\s|$)`)
	ltcTotalUSD  = regexp.MustCompile(`\busd=(.*)$`)
)

// ltcTotalTokens reads one key=<integer> figure off a totals line; -1 when it is absent.
func ltcTotalTokens(line, key string) int64 {
	m := regexp.MustCompile(`(^|\s)` + regexp.QuoteMeta(key) + `=(\d+)(\s|$)`).FindStringSubmatch(line)
	if m == nil {
		return -1
	}
	n, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// TestReportTableCostColumnsAndTotals pins #780 Phase 3's human report (RL-105): the cost columns
// after the 15 of today, the totals block after the rows, and that the table's figures are the
// JSON's (one fold, C-14). Every figure is also checked against the test's own sum of the seeded
// commits, priced through the compiled table, so the table and the JSON cannot agree on a wrong
// number.
func TestReportTableCostColumnsAndTotals(t *testing.T) {
	f := newCostfxFactory(t, "alpha", "beta")
	t.Chdir(f.Root)
	resetReportFlags(t)
	const noRateModel = "no-rate-model"
	T := costfxT0

	// alpha a-1: two closed steps, each committed with cells of two models.
	a := f.run("alpha", "a-1")
	a.step(T, T.Add(10*time.Minute), "s1", 1, "sess-a")
	a.step(T.Add(20*time.Minute), T.Add(30*time.Minute), "s2", 2, "sess-a")
	// beta b-1: one closed step committed with a priced cell and a cell of a model with no rate.
	b := f.run("beta", "b-1")
	b.step(T.Add(5*time.Minute), T.Add(15*time.Minute), "s1", 1, "sess-b")

	cA1 := []telemetry.StepEvent{
		ltcPricedCell(a, T.Add(40*time.Minute), "s1", telemetry.PartOwn, "set-a1", costfxModel,
			costfxTokens{In: 1000, Out: 200, CacheRead: 5000, CacheCreation: 300, Requests: 3, Transcripts: 1, ActiveMS: 4000}),
		ltcPricedCell(a, T.Add(40*time.Minute), "s1", telemetry.PartSubagent, "set-a1", costfxGraderModel,
			costfxTokens{In: 400, Out: 50, CacheRead: 700, CacheCreation: 20, Requests: 2, Transcripts: 1, ActiveMS: 1500}),
	}
	cA2 := []telemetry.StepEvent{
		ltcPricedCell(a, T.Add(41*time.Minute), "s2", telemetry.PartOwn, "set-a2", costfxModel,
			costfxTokens{In: 111, Out: 22, CacheRead: 333, CacheCreation: 44, Requests: 1, Transcripts: 1, ActiveMS: 900}),
	}
	cB1 := []telemetry.StepEvent{
		ltcPricedCell(b, T.Add(42*time.Minute), "s1", telemetry.PartOwn, "set-b1", costfxModel,
			costfxTokens{In: 2000, Out: 300, CacheRead: 9000, CacheCreation: 500, Requests: 4, Transcripts: 1, ActiveMS: 6000}),
		ltcPricedCell(b, T.Add(42*time.Minute), "s1", telemetry.PartOwn, "set-b1", noRateModel,
			costfxTokens{In: 70, Out: 7, Requests: 1, Transcripts: 1, ActiveMS: 300}),
	}
	f.seedCost(append(cA1, a.settleRec(T.Add(40*time.Minute), telemetry.ScopeStep, "s1", "set-a1", T, T.Add(10*time.Minute), len(cA1), ""))...)
	f.seedCost(append(cA2, a.settleRec(T.Add(41*time.Minute), telemetry.ScopeStep, "s2", "set-a2", T.Add(20*time.Minute), T.Add(30*time.Minute), len(cA2), ""))...)
	f.seedCost(append(cB1, b.settleRec(T.Add(42*time.Minute), telemetry.ScopeStep, "s1", "set-b1", T.Add(5*time.Minute), T.Add(15*time.Minute), len(cB1), ""))...)

	// The reference: per row, per agent, per model, per run.
	sum := func(cells ...[]telemetry.StepEvent) ltcFigure {
		var x ltcFigure
		for _, cs := range cells {
			for _, c := range cs {
				x.add(c)
			}
		}
		return x
	}
	byModel := map[string]*ltcFigure{}
	for _, cs := range [][]telemetry.StepEvent{cA1, cA2, cB1} {
		for _, c := range cs {
			if byModel[c.ReportedModel] == nil {
				byModel[c.ReportedModel] = &ltcFigure{}
			}
			byModel[c.ReportedModel].add(c)
		}
	}
	wantTotals := map[string]ltcFigure{
		"agent alpha": sum(cA1, cA2), "agent beta": sum(cB1),
		"run a-1": sum(cA1, cA2), "run b-1": sum(cB1),
	}
	for m, x := range byModel {
		wantTotals["model "+m] = *x
	}
	// Guard the fixture itself: the dimensions must exercise every display state.
	if got := wantTotals["agent alpha"].usd(); !strings.HasPrefix(got, "$") {
		t.Fatalf("fixture: alpha's cells do not price (%q); the priced leg of this test would be vacuous", got)
	}
	if got := wantTotals["agent beta"].usd(); got != "partial" {
		t.Fatalf("fixture: beta's total prices as %q, want partial", got)
	}
	if got := wantTotals["model "+noRateModel].usd(); got != "no rate" {
		t.Fatalf("fixture: %s prices as %q, want no rate", noRateModel, got)
	}

	render := func() string {
		return captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("af telemetry report: %v", err)
			}
		})
	}
	out := render()
	// (f) The read trigger must not change a second render (B2-14).
	if second := render(); second != out {
		t.Errorf("the report is not byte-identical on a second render:\n--- first ---\n%s\n--- second ---\n%s", out, second)
	}
	// (e) The footer still names the backend's own figures (RL-173).
	if !strings.Contains(strings.ToLower(out), "backend") {
		t.Errorf("the footer no longer names the backend's own figures (RL-173):\n%s", out)
	}

	lines := strings.Split(out, "\n")
	headerAt := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "AGENT") {
			headerAt = i
			break
		}
	}
	if headerAt < 0 {
		t.Fatalf("no header line in:\n%s", out)
	}
	header := lines[headerAt]
	fields := strings.Fields(header)
	// (a) The 15 columns of today keep their names and order (protective), and the cost columns
	// follow NOTES.
	if len(fields) < 15 || strings.Join(fields[:15], " ") != strings.Join(ltcTableHeader[:15], " ") {
		t.Errorf("the header's first 15 columns changed:\n got %v\nwant %v", fields, ltcTableHeader[:15])
	}
	if strings.Join(fields, " ") != strings.Join(ltcTableHeader, " ") {
		t.Errorf("header columns = %v\nwant %v (X-1: COST IN OUT CACHE_READ CACHE_WRITE USD after NOTES)", fields, ltcTableHeader)
	}
	starts := ltcFieldStarts(header)
	col := map[string]int{}
	for i, name := range fields {
		col[name] = i
	}

	// The rows: one per closed step, read by agent-name prefix the way TestReportRendersOpenStep does.
	type rowWant struct {
		agent string
		fig   ltcFigure
	}
	rowWants := map[string]rowWant{
		"alpha Step s1": {"alpha", sum(cA1)}, "alpha Step s2": {"alpha", sum(cA2)}, "beta Step s1": {"beta", sum(cB1)},
	}
	lastRow := -1
	seenRows := map[string]bool{}
	for i := headerAt + 1; i < len(lines); i++ {
		l := lines[i]
		for key, w := range rowWants {
			if !strings.HasPrefix(l, w.agent) || !strings.Contains(l, strings.TrimPrefix(key, w.agent+" ")) {
				continue
			}
			seenRows[key] = true
			lastRow = i
			if _, ok := col["USD"]; !ok {
				continue // the header assertion already failed
			}
			check := func(name, want string) {
				if got := ltcCell(l, starts, col[name]); got != want {
					t.Errorf("row %q column %s = %q, want %q:\n%s", key, name, got, want, l)
				}
			}
			check("COST", "exact")
			check("IN", strconv.FormatInt(w.fig.In, 10))
			check("OUT", strconv.FormatInt(w.fig.Out, 10))
			check("CACHE_READ", strconv.FormatInt(w.fig.CacheRead, 10))
			check("CACHE_WRITE", strconv.FormatInt(w.fig.CacheWrite, 10))
			check("USD", w.fig.usd())
		}
	}
	for key := range rowWants {
		if !seenRows[key] {
			t.Errorf("no table row for %q in:\n%s", key, out)
		}
	}

	// (b) A line "Totals" after the rows, then lines that all start with "total " and name the
	// dimension and its value (RL-105).
	totalsAt := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == "Totals" {
			totalsAt = i
			break
		}
	}
	if totalsAt < 0 {
		t.Fatalf("no \"Totals\" line in the report (RL-105):\n%s", out)
	}
	if totalsAt <= lastRow {
		t.Errorf("the Totals line (line %d) does not follow the rows (last row at line %d):\n%s", totalsAt, lastRow, out)
	}
	gotTotals := map[string]string{}
	for i := totalsAt + 1; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
		l := lines[i]
		m := ltcTotalLine.FindStringSubmatch(l)
		if m == nil {
			t.Errorf("totals block line %q does not read `total agent|model|run <name> …` (X-4)", l)
			continue
		}
		gotTotals[m[1]+" "+m[2]] = l
	}

	// (c) Each total equals the JSON's breakdown entry of the same store, and the test's own sum.
	jsonOut := ltcReportJSON(t)
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(jsonOut)), &payload); err != nil {
		t.Fatalf("report --json: %v\n%s", err, jsonOut)
	}
	var breakdowns map[string][]map[string]json.RawMessage
	if raw, ok := payload["breakdowns"]; !ok {
		t.Errorf("report --json has no breakdowns, so no table total can be checked against it (C-14)")
	} else if err := json.Unmarshal(raw, &breakdowns); err != nil {
		t.Errorf("breakdowns does not decode as lists of entries: %v\n%s", err, raw)
	}

	for key, want := range wantTotals {
		line, ok := gotTotals[key]
		if !ok {
			t.Errorf("no totals line for %q (X-4); totals block:\n%v", key, gotTotals)
			continue
		}
		for _, c := range []struct {
			name string
			want int64
		}{{"in", want.In}, {"out", want.Out}, {"cache_read", want.CacheRead}, {"cache_write", want.CacheWrite}} {
			if got := ltcTotalTokens(line, c.name); got != c.want {
				t.Errorf("totals %q %s = %d, want %d (the sum of the committed cells):\n%s", key, c.name, got, c.want, line)
			}
		}
		usd := ""
		if m := ltcTotalUSD.FindStringSubmatch(line); m != nil {
			usd = strings.TrimSpace(m[1])
		}
		// (d) An unpriced model prints "no rate" or "partial", never a dollar figure.
		if usd != want.usd() {
			t.Errorf("totals %q usd = %q, want %q:\n%s", key, usd, want.usd(), line)
		}

		if breakdowns == nil {
			continue
		}
		dim, name, _ := strings.Cut(key, " ")
		entry := ltcBreakdownEntry(breakdowns["by_"+dim], name)
		if entry == nil {
			t.Errorf("breakdowns.by_%s has no entry naming %q, so the table's total has no JSON twin", dim, name)
			continue
		}
		for _, c := range []struct{ table, json string }{
			{"in", "in_tokens"}, {"out", "out_tokens"}, {"cache_read", "cache_read_tokens"}, {"cache_write", "cache_write_tokens"},
		} {
			var n int64
			if err := json.Unmarshal(entry[c.json], &n); err != nil {
				t.Errorf("breakdowns.by_%s[%s].%s = %s, not an integer", dim, name, c.json, ltcShow(entry[c.json]))
				continue
			}
			if got := ltcTotalTokens(line, c.table); got != n {
				t.Errorf("table total %q %s = %d but the JSON's by_%s entry says %d (one fold, C-14)", key, c.table, got, dim, n)
			}
		}
		var jsonUSD *string
		_ = json.Unmarshal(entry["usd"], &jsonUSD)
		if jsonUSD != nil && usd != "$"+*jsonUSD {
			t.Errorf("table total %q usd = %q but the JSON's by_%s entry says %q", key, usd, dim, *jsonUSD)
		}
		if jsonUSD == nil && strings.HasPrefix(usd, "$") {
			t.Errorf("table total %q prints %q where the JSON's by_%s entry has no dollar figure", key, usd, dim)
		}
	}
	for key, line := range gotTotals {
		if _, ok := wantTotals[key]; !ok {
			t.Errorf("unexpected totals line %q: no seeded cell belongs to it", line)
		}
	}
}

// ltcBreakdownEntry finds the breakdown entry one of whose string values is name: the agent of a
// by_agent entry, the model of a by_model entry, the instance of a by_run entry.
func ltcBreakdownEntry(entries []map[string]json.RawMessage, name string) map[string]json.RawMessage {
	for _, e := range entries {
		for _, v := range e {
			var s string
			if json.Unmarshal(v, &s) == nil && s == name {
				return e
			}
		}
	}
	return nil
}

// ltcReportJSON runs `af telemetry report --json` on the current factory and puts --json back.
func ltcReportJSON(t *testing.T) string {
	t.Helper()
	if err := telemetryCmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set --json: %v", err)
	}
	defer func() {
		if err := telemetryCmd.Flags().Set("json", "false"); err != nil {
			t.Fatalf("restore --json: %v", err)
		}
	}()
	out, err := runTelemetryJSON(t, "report")
	if err != nil {
		t.Fatalf("report --json: %v", err)
	}
	return out
}

// ltcStatus runs `af telemetry status`, human or --json, and puts --json back.
func ltcStatus(t *testing.T, asJSON bool) string {
	t.Helper()
	if asJSON {
		if err := telemetryCmd.Flags().Set("json", "true"); err != nil {
			t.Fatalf("set --json: %v", err)
		}
		defer func() {
			if err := telemetryCmd.Flags().Set("json", "false"); err != nil {
				t.Fatalf("restore --json: %v", err)
			}
		}()
	}
	return captureStdout(t, func() {
		if err := runTelemetry(telemetryCmd, []string{"status"}); err != nil {
			t.Fatalf("af telemetry status: %v", err)
		}
	})
}

// ltcWord matches a figure as a whole number, so "4" does not match inside "14" or "2026-04".
func ltcWord(n int) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^0-9.:-])` + strconv.Itoa(n) + `([^0-9.:-]|$)`)
}

// TestStatusPrintsPendingAndRetention pins RL-99 and RL-110 on the human status: with the gate on
// it prints the scopes not yet final and the age of the oldest, the scopes with no figure by
// reason, one line per agent with any deletion holding its retention figures, and one line naming
// the oldest retained record. They print after the step context line and before the config
// layer's early returns, so they show on a factory with no telemetry.json. `status --json`
// is unchanged (RL-99). The test reads figures and names only, so the wording can change freely.
func TestStatusPrintsPendingAndRetention(t *testing.T) {
	f := newCostfxFactory(t, "retainer", "bystander")
	t.Chdir(f.Root)
	resetReportFlags(t)
	if _, err := os.Stat(config.TelemetryConfigPath(f.Root)); !os.IsNotExist(err) {
		t.Fatalf("fixture: telemetry.json exists (stat err = %v); this test needs the config: none return", err)
	}
	baseline := ltcStatus(t, false)
	now := time.Now().UTC()

	// Retention, for real (Phase 2's recipe, cost_isolation_test.go): three 14-month-old records
	// in a closed generation, a live file padded past rotateAtBytes, then one append. The append
	// is the oldest record that survives (20 days old).
	dir := f.TelemetryDir
	live := filepath.Join(dir, "steps", "retainer.jsonl")
	oldGen := live + ".g000001"
	old := now.AddDate(0, -14, 0)
	for i := 0; i < 3; i++ {
		if err := telemetry.AppendEvent(dir, telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd, TS: costfxStamp(old.Add(time.Duration(i) * time.Minute)),
			Agent: "retainer", Formula: costfxFormula, InstanceID: "r-old", StepID: "old-" + strconv.Itoa(i),
			StepLabel: "label-old", Verb: "done", Status: telemetry.StatusClosed, DurationMS: 60_000,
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
	oldestKept := now.Add(-20 * 24 * time.Hour)
	if err := telemetry.AppendEvent(dir, telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: telemetry.EventSessionStart, TS: costfxStamp(oldestKept),
		Agent: "retainer", InstanceID: "r-pad", SessionID: "sess-pad", Verb: "prime",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldGen); !os.IsNotExist(err) {
		t.Fatalf("fixture: the 14-month-old generation survived (stat err = %v); the age rule never ran", err)
	}
	rec, err := telemetry.ReadRetention(dir, "retainer")
	if err != nil || rec.Steps.DeletedByAgeRecords != 3 {
		t.Fatalf("fixture: retention record = %+v (err %v), want 3 steps records deleted by age", rec, err)
	}

	// One run, recorded with the cost rule. Its steps are numbered with gaps, so no between-steps
	// scope lies between them, and its last step closes without the rule, so no after-last-step
	// scope is owed: the owed scopes are exactly the six cost-rule steps. Four have no commit
	// (pending; the oldest closed three hours ago) and two are committed with no cell and reason
	// transcript_expired (no figure).
	r := f.run("retainer", "r-1")
	r.step(now.Add(-3*time.Hour-2*time.Minute), now.Add(-3*time.Hour), "s1", 1, "sess-r")
	r.step(now.Add(-40*time.Minute), now.Add(-35*time.Minute), "s3", 3, "sess-r")
	r.step(now.Add(-30*time.Minute), now.Add(-25*time.Minute), "s5", 5, "sess-r")
	r.step(now.Add(-20*time.Minute), now.Add(-15*time.Minute), "s7", 7, "sess-r")
	r.step(now.Add(-12*time.Minute), now.Add(-11*time.Minute), "s9", 9, "sess-r")
	r.step(now.Add(-10*time.Minute), now.Add(-9*time.Minute), "s11", 11, "sess-r")
	r.step(now.Add(-8*time.Minute), now.Add(-7*time.Minute), "s13", 13, "sess-r", costfxNoCostRule())
	// bystander: one pre-upgrade close and no deletion.
	by := f.run("bystander", "b-1")
	by.Legacy = true
	by.step(now.Add(-time.Hour), now.Add(-59*time.Minute), "s1", 1, "sess-b")

	jsonBefore := ltcStatus(t, true)
	f.seedCost(
		r.settleRec(now.Add(-5*time.Minute), telemetry.ScopeStep, "s9", "set-s9",
			now.Add(-12*time.Minute), now.Add(-11*time.Minute), 0, telemetry.CostReasonTranscriptExpired),
		r.settleRec(now.Add(-5*time.Minute), telemetry.ScopeStep, "s11", "set-s11",
			now.Add(-10*time.Minute), now.Add(-9*time.Minute), 0, telemetry.CostReasonTranscriptExpired),
	)
	if jsonAfter := ltcStatus(t, true); jsonAfter != jsonBefore {
		t.Errorf("status --json changed with the cost records (RL-99: it is unchanged):\n--- before ---\n%s\n--- after ---\n%s", jsonBefore, jsonAfter)
	}

	out := ltcStatus(t, false)
	lines := strings.Split(out, "\n")
	configAt := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "config: none") {
			configAt = i
		}
	}
	if configAt < 0 {
		t.Fatalf("fixture: the status did not reach the config: none line:\n%s", out)
	}
	inBaseline := map[string]bool{}
	for _, l := range strings.Split(baseline, "\n") {
		inBaseline[l] = true
	}
	var added []string
	for i, l := range lines {
		if strings.TrimSpace(l) == "" || inBaseline[l] {
			continue
		}
		added = append(added, l)
		if i > configAt {
			t.Errorf("status line %q prints after the config layer; X-5 puts the cost lines before its early returns", l)
		}
	}
	find := func(what string, match func(string) bool) {
		t.Helper()
		for _, l := range added {
			if match(l) {
				return
			}
		}
		t.Errorf("status prints no line with %s; lines added by the records:\n%s\nfull output:\n%s",
			what, strings.Join(added, "\n"), out)
	}
	// Age of the oldest pending scope: about three hours, in any of the usual renderings.
	age := regexp.MustCompile(`3h|18\dm|1[01]\d{3}(\.\d+)?\s?s`)
	find("the 4 scopes not yet final and the oldest one's age (about 3h)", func(l string) bool {
		return ltcWord(4).MatchString(l) && age.MatchString(l)
	})
	find("the 2 scopes with no figure for reason transcript_expired", func(l string) bool {
		return strings.Contains(l, telemetry.CostReasonTranscriptExpired) && ltcWord(2).MatchString(l)
	})
	find("retainer's retention figures (3 step records deleted by age)", func(l string) bool {
		return strings.Contains(l, "retainer") && ltcWord(3).MatchString(l)
	})
	find("the oldest retained record ("+oldestKept.Format("2006-01-02")+")", func(l string) bool {
		return strings.Contains(l, oldestKept.Format("2006-01-02"))
	})
	for _, l := range added {
		if strings.Contains(l, "bystander") {
			t.Errorf("status prints a retention line for bystander, which had no deletion (RL-110: per agent with any deletion):\n%s", l)
		}
	}

	// Gate off: the human path is exactly the one line it is today.
	if err := os.Remove(telemetryGateFile(f.Root)); err != nil {
		t.Fatal(err)
	}
	if off := ltcStatus(t, false); off != "telemetry: off\n" {
		t.Errorf("gate-off status = %q, want exactly %q", off, "telemetry: off\n")
	}
}
