package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// wrFactoryAt adopts a root some other fixture built (a lifecycle or improvement factory) so the
// cost builders write records and transcripts for it. configDir must already be CLAUDE_CONFIG_DIR.
func wrFactoryAt(t *testing.T, root, configDir string, dirs map[string]string) *costfxFactory {
	t.Helper()
	f := &costfxFactory{
		t: t, Root: root, ConfigDir: configDir, TelemetryDir: config.TelemetryDir(root),
		dirs: map[string]string{}, worktrees: map[string]string{},
	}
	for agent, dir := range dirs {
		f.setAgentDir(agent, "", dir)
	}
	return f
}

func wrCostRecords(t *testing.T, root, agent string) []telemetry.StepEvent {
	t.Helper()
	recs, _, err := telemetry.ReadCostEvents(config.TelemetryDir(root), telemetry.Filter{Agent: agent})
	if err != nil {
		t.Fatalf("ReadCostEvents(%s): %v", agent, err)
	}
	return recs
}

func wrOfKind(recs []telemetry.StepEvent, kind string) []telemetry.StepEvent {
	var out []telemetry.StepEvent
	for _, r := range recs {
		if r.Event == kind {
			out = append(out, r)
		}
	}
	return out
}

func wrStepsPath(root, agent string) string {
	return filepath.Join(config.TelemetryDir(root), "steps", agent+".jsonl")
}

func wrNoCostDir(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(config.TelemetryDir(root), "cost")); !os.IsNotExist(err) {
		t.Errorf("a cost directory exists with the gate off (stat err = %v); a gate-off verb must do nothing new", err)
	}
}

// wrPrimeHook drives af prime --hook with a full payload on stdin, from inside an agent pane.
func wrPrimeHook(t *testing.T, payload map[string]string) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_PANE", "%0")
	origHook := primeHookMode
	primeHookMode = true
	defer func() { primeHookMode = origHook }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatalf("write hook payload: %v", err)
	}
	w.Close()
	origIn := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = origIn; r.Close() }()
	if err := runPrimeInFixture(t); err != nil {
		t.Fatalf("af prime --hook: %v", err)
	}
}

func wrTouch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wrStripCostFields rewrites the agent's step log as a pre-upgrade binary would have written it.
// Re-marshalling is byte-faithful for every other field because AppendEvent marshals the same struct.
func wrStripCostFields(t *testing.T, root, agent string) []byte {
	t.Helper()
	path := wrStepsPath(root, agent)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read steps: %v", err)
	}
	var out bytes.Buffer
	for _, line := range bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n")) {
		var ev telemetry.StepEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("steps line %q: %v", line, err)
		}
		ev.CostRule, ev.TranscriptDir, ev.Endpoint = 0, "", ""
		enc, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(append(enc, '\n'))
	}
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestUpgradeBinaryOnly_FirstCloseStampsCostRule: a session that started under the old binary is
// covered from its first close, with no migration of the lines the old binary wrote.
func TestUpgradeBinaryOnly_FirstCloseStampsCostRule(t *testing.T) {
	const sid = "sess-upgrade"

	// closeAfterUpgrade runs sling and prime, rewrites what they wrote as the old binary would have,
	// persists the marker placeMarker returns, then runs the first af done of the new binary.
	closeAfterUpgrade := func(t *testing.T, baseURL string, placeMarker func(cfg, slug string) string) (lifecycleFixture, string, []byte, telemetry.StepEvent) {
		t.Helper()
		fx := newLifecycleFixture(t)
		cfg := costfxGateOn(t, fx.root)
		installNoopLaunchSession(t)
		var before []byte
		var marker string
		runLifecycleVerbsWithSession(t, fx, sid, func() {
			before = wrStripCostFields(t, fx.root, fx.agent)
			marker = placeMarker(cfg, transcriptDirSlug.Replace(fx.workDir))
			writeRuntimeFile(t, fx.workDir, "transcript_path", sid+"\t"+marker)
			t.Setenv("ANTHROPIC_BASE_URL", baseURL)
		})
		after, err := os.ReadFile(wrStepsPath(fx.root, fx.agent))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(after, before) {
			t.Errorf("the lines the old binary wrote were rewritten; the upgrade must append only\n before: %s\n after:  %s", before, after)
		}
		return fx, cfg, before, lastStepEnd(t, fx.root, fx.agent)
	}
	ownTranscript := func(cfg, slug string) string {
		return filepath.Join(cfg, "projects", slug, sid+".jsonl")
	}

	for _, c := range []struct {
		name, baseURL, endpoint string
	}{
		{"provider session", "", telemetry.EndpointProvider},
		{"gateway session", "http://127.0.0.1:4000", telemetry.EndpointGateway},
	} {
		t.Run("first close stamps rule, transcript dir and endpoint: "+c.name, func(t *testing.T) {
			_, _, _, end := closeAfterUpgrade(t, c.baseURL, func(cfg, slug string) string {
				p := ownTranscript(cfg, slug)
				wrTouch(t, p)
				return p
			})
			if end.CostRule != telemetry.CostRule {
				t.Errorf("step_end cost_rule = %d, want %d: the first close after the upgrade owes its step a settle", end.CostRule, telemetry.CostRule)
			}
			if end.Endpoint != c.endpoint {
				t.Errorf("step_end endpoint = %q, want %q (af done's own ANTHROPIC_BASE_URL = %q)", end.Endpoint, c.endpoint, c.baseURL)
			}
		})
	}

	t.Run("transcript dir comes from the persisted marker when no session_start carries one", func(t *testing.T) {
		var want string
		_, _, _, end := closeAfterUpgrade(t, "", func(cfg, slug string) string {
			p := ownTranscript(cfg, slug)
			wrTouch(t, p)
			want = filepath.Dir(p)
			return p
		})
		if end.TranscriptDir != want {
			t.Errorf("step_end transcript_dir = %q, want %q", end.TranscriptDir, want)
		}
	})

	for _, c := range []struct {
		name  string
		place func(t *testing.T, cfg, slug string) string
	}{
		{"a marker naming a file outside <cfg>/projects", func(t *testing.T, cfg, slug string) string {
			p := filepath.Join(cfg, "elsewhere", slug, sid+".jsonl")
			wrTouch(t, p)
			return p
		}},
		{"a marker naming a symlink", func(t *testing.T, cfg, slug string) string {
			target := filepath.Join(cfg, "elsewhere", "real.jsonl")
			wrTouch(t, target)
			p := ownTranscript(cfg, slug)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			return p
		}},
	} {
		t.Run("no transcript dir from "+c.name, func(t *testing.T) {
			_, _, _, end := closeAfterUpgrade(t, "", func(cfg, slug string) string { return c.place(t, cfg, slug) })
			if end.TranscriptDir != "" {
				t.Errorf("step_end transcript_dir = %q, want empty: RL-55 stamps only a directory directly under <cfg>/projects/ holding a regular file", end.TranscriptDir)
			}
			// The positive arm: the close was stamped, so an empty transcript_dir is a refusal, not silence.
			if end.CostRule != telemetry.CostRule || end.Endpoint != telemetry.EndpointProvider {
				t.Errorf("step_end cost_rule = %d endpoint = %q, want %d and %q", end.CostRule, end.Endpoint, telemetry.CostRule, telemetry.EndpointProvider)
			}
		})
	}

	t.Run("the final close stamps instance_end", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		cfg := costfxGateOn(t, fx.root)
		t.Setenv("ANTHROPIC_BASE_URL", "")
		epic, step := seedFormulaBeads(t, fx)
		writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
		writeRuntimeFile(t, fx.workDir, "step_primed", step.ID)
		writeRuntimeFile(t, fx.workDir, "session_id", sid)
		p := ownTranscript(cfg, transcriptDirSlug.Replace(fx.workDir))
		wrTouch(t, p)
		writeRuntimeFile(t, fx.workDir, "transcript_path", sid+"\t"+p)

		if err := runDoneCore(t.Context(), fx.workDir, false, ""); err != nil {
			t.Fatalf("af done: %v", err)
		}
		if end := findRecord(t, fx, telemetry.EventInstanceEnd); end.CostRule != telemetry.CostRule {
			t.Errorf("instance_end cost_rule = %d, want %d", end.CostRule, telemetry.CostRule)
		}
		if end := lastStepEnd(t, fx.root, fx.agent); end.CostRule != telemetry.CostRule {
			t.Errorf("final step_end cost_rule = %d, want %d", end.CostRule, telemetry.CostRule)
		}
	})

	t.Run("a new-binary sling stamps instance_start", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		costfxGateOn(t, fx.root)
		installNoopLaunchSession(t)
		if err := slingOnce(t, fx); err != nil {
			t.Fatalf("af sling: %v", err)
		}
		if start := findRecord(t, fx, telemetry.EventInstanceStart); start.CostRule != telemetry.CostRule {
			t.Errorf("instance_start cost_rule = %d, want %d", start.CostRule, telemetry.CostRule)
		}
	})
}

// TestSessionStartCarriesTranscriptDir: af prime stamps the host's project directory and the
// endpoint class on session_start, and only a directory directly under <cfg>/projects/ (RL-55).
func TestSessionStartCarriesTranscriptDir(t *testing.T) {
	const sid = "sess-start"
	for _, row := range []struct {
		name     string
		path     func(cfg, slug string) string
		baseURL  string
		wantDir  bool
		endpoint string
	}{
		{"own transcript, provider", func(cfg, slug string) string {
			return filepath.Join(cfg, "projects", slug, sid+".jsonl")
		}, "", true, telemetry.EndpointProvider},
		{"own transcript, gateway", func(cfg, slug string) string {
			return filepath.Join(cfg, "projects", slug, sid+".jsonl")
		}, "http://127.0.0.1:4000", true, telemetry.EndpointGateway},
		{"outside <cfg>/projects", func(cfg, slug string) string {
			return filepath.Join(cfg, "elsewhere", slug, sid+".jsonl")
		}, "", false, telemetry.EndpointProvider},
		{"two levels under projects", func(cfg, slug string) string {
			return filepath.Join(cfg, "projects", slug, "nested", sid+".jsonl")
		}, "", false, telemetry.EndpointProvider},
		{"a file named for another session", func(cfg, slug string) string {
			return filepath.Join(cfg, "projects", slug, "sess-other.jsonl")
		}, "", false, telemetry.EndpointProvider},
		{"no transcript_path in the payload", func(string, string) string { return "" }, "", false, telemetry.EndpointProvider},
	} {
		t.Run(row.name, func(t *testing.T) {
			fx := newLifecycleFixture(t)
			cfg := costfxGateOn(t, fx.root)
			t.Setenv("ANTHROPIC_BASE_URL", row.baseURL)
			payload := map[string]string{"session_id": sid}
			p := row.path(cfg, transcriptDirSlug.Replace(fx.workDir))
			if p != "" {
				wrTouch(t, p)
				payload["transcript_path"] = p
			}
			wrPrimeHook(t, payload)

			rec := findRecord(t, fx, telemetry.EventSessionStart)
			want := ""
			if row.wantDir {
				want = filepath.Dir(p)
			}
			if rec.TranscriptDir != want {
				t.Errorf("session_start transcript_dir = %q, want %q", rec.TranscriptDir, want)
			}
			if rec.Endpoint != row.endpoint {
				t.Errorf("session_start endpoint = %q, want %q", rec.Endpoint, row.endpoint)
			}
		})
	}

	t.Run("gate off writes no session_start", func(t *testing.T) {
		fx := newLifecycleFixture(t)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		wrPrimeHook(t, map[string]string{"session_id": sid})
		if n := countEvents(t, fx.root, fx.agent, telemetry.EventSessionStart); n != 0 {
			t.Errorf("gate off recorded %d session_start records", n)
		}
	})
}

const wrResetAgent = "solver"

// wrResetFixture is an agent with a run in progress: a hooked instance, a primed open step and its
// step_start record, which is what every reset path must capture before it destroys them.
type wrResetFixture struct {
	root, agentDir string
	store          *memstore.Store
	epic, step     issuestore.Issue
	stepsBefore    []byte
}

func newWrResetFixture(t *testing.T, gate bool) wrResetFixture {
	t.Helper()
	root, agentDir := createTestFormulaFactoryWithTOML(t, "bnd", wrResetAgent, strings.Replace(twoStepTOML, `"offpath"`, `"bnd"`, 1))
	if err := os.MkdirAll(config.StoreDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if gate {
		costfxGateOn(t, root)
	} else {
		t.Setenv(claudeConfigDirEnv, t.TempDir())
	}
	_, store := setupHermeticSessions(t)
	installNoopLaunchSession(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("AF_ACTOR", wrResetAgent)

	ctx := t.Context()
	epic, err := store.Create(ctx, issuestore.CreateParams{
		Title: "Formula: bnd", Type: issuestore.TypeEpic, Labels: []string{"formula-instance"}, Assignee: wrResetAgent,
	})
	if err != nil {
		t.Fatal(err)
	}
	step, err := store.Create(ctx, issuestore.CreateParams{
		Title: "Step 1", Parent: epic.ID, Type: issuestore.TypeTask,
		Labels: []string{"formula-step", stepIDLabelPrefix + "step1"}, Assignee: wrResetAgent, Description: "First",
	})
	if err != nil {
		t.Fatal(err)
	}
	writeRuntimeFile(t, agentDir, "hooked_formula", epic.ID)
	writeRuntimeFile(t, agentDir, "step_primed", step.ID+":00000000")
	if err := telemetry.AppendEvent(config.TelemetryDir(root), telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: telemetry.EventStepStart, TS: telemetryTimestamp(),
		Agent: wrResetAgent, InstanceID: epic.ID, StepID: step.ID, StepSeq: 1, Verb: "prime",
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(wrStepsPath(root, wrResetAgent))
	if err != nil {
		t.Fatal(err)
	}
	return wrResetFixture{root: root, agentDir: agentDir, store: store, epic: epic, step: step, stepsBefore: before}
}

func wrSlingCtx(t *testing.T, gate bool) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	ctx := t.Context()
	if gate {
		ctx = withVerbTelemetry(ctx, verbTelemetry{verb: "sling", start: time.Now(), enabled: true})
	}
	cmd.SetContext(ctx)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	return cmd
}

func wrBeadClose(t *testing.T, fx wrResetFixture, id string) {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.Flags().String("reason", "", "")
	cmd.SetContext(t.Context())
	inDir(t, fx.agentDir, func() {
		captureStderr(t, func() {
			if err := runBeadClose(cmd, []string{id}); err != nil {
				t.Fatalf("af bead close %s: %v", id, err)
			}
		})
	})
}

// TestCostBoundaryOnEveryResetPath: each RL-52 path that ends a step or run without af done appends
// one cost_boundary to cost/, never a step_end to steps/, and only with the gate on.
func TestCostBoundaryOnEveryResetPath(t *testing.T) {
	paths := []struct {
		name, verb string
		// reinstantiates: the inline formula reset slings a fresh instance after the reset, so its
		// step log grows by that run's records; every other path leaves it byte-identical.
		reinstantiates bool
		run            func(t *testing.T, fx wrResetFixture, gate bool)
	}{
		{"af bead close on an open step", "bead close", false, func(t *testing.T, fx wrResetFixture, gate bool) {
			wrBeadClose(t, fx, fx.step.ID)
		}},
		{"af down --reset", "down", false, func(t *testing.T, fx wrResetFixture, gate bool) {
			downReset = true
			t.Cleanup(func() { downAll, downReset = false, false })
			cmd, _, _ := capturedDownCmd()
			inDir(t, fx.root, func() {
				captureStderr(t, func() {
					if err := runDown(cmd, []string{wrResetAgent}); err != nil {
						t.Fatalf("af down --reset: %v", err)
					}
				})
			})
		}},
		{"af sling --agent --reset", "sling", false, func(t *testing.T, fx wrResetFixture, gate bool) {
			cmd := wrSlingCtx(t, gate)
			captureStderr(t, func() {
				if err := resetAgentState(cmd.Context(), cmd.OutOrStdout(), fx.root, wrResetAgent, config.CloseReasonResetSling); err != nil {
					t.Fatalf("resetAgentState: %v", err)
				}
			})
		}},
		{"af sling --formula --reset", "sling", true, func(t *testing.T, fx wrResetFixture, gate bool) {
			setSlingFlagsForTest(t, "bnd", wrResetAgent)
			slingReset = true
			cmd := wrSlingCtx(t, gate)
			captureStderr(t, func() { _ = runFormulaInstantiation(cmd, fx.root, fx.agentDir, nil) })
		}},
	}

	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			fx := newWrResetFixture(t, true)
			p.run(t, fx, true)

			boundaries := wrOfKind(wrCostRecords(t, fx.root, wrResetAgent), telemetry.EventCostBoundary)
			if len(boundaries) != 1 {
				t.Fatalf("got %d cost_boundary records in cost/%s.jsonl, want exactly 1", len(boundaries), wrResetAgent)
			}
			b := boundaries[0]
			if b.InstanceID != fx.epic.ID || b.StepID != fx.step.ID {
				t.Errorf("boundary instance/step = %q/%q, want %q/%q: both must be captured before the beads are closed and .runtime is removed",
					b.InstanceID, b.StepID, fx.epic.ID, fx.step.ID)
			}
			if b.Verb != p.verb || b.Scope != telemetry.ScopeStep || b.Agent != wrResetAgent {
				t.Errorf("boundary verb/scope/agent = %q/%q/%q, want %q/%q/%q", b.Verb, b.Scope, b.Agent, p.verb, telemetry.ScopeStep, wrResetAgent)
			}
			if _, err := time.Parse(telemetry.TimestampLayout, b.TS); err != nil {
				t.Errorf("boundary ts %q: %v", b.TS, err)
			}

			after, err := os.ReadFile(wrStepsPath(fx.root, wrResetAgent))
			if err != nil {
				t.Fatal(err)
			}
			if !p.reinstantiates && !bytes.Equal(after, fx.stepsBefore) {
				t.Errorf("steps/%s.jsonl changed; a reset writes its boundary to cost/ only:\n%s", wrResetAgent, after)
			}
			if !bytes.HasPrefix(after, fx.stepsBefore) {
				t.Errorf("steps/%s.jsonl lost its earlier lines", wrResetAgent)
			}
			recs, _, err := telemetry.ReadEvents(config.TelemetryDir(fx.root), telemetry.Filter{Agent: wrResetAgent, InstanceID: fx.epic.ID})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(wrOfKind(recs, telemetry.EventStepEnd)); n != 0 {
				t.Errorf("the reset wrote %d step_end records for the seeded run; an empty step_end moves a baseline", n)
			}
		})
	}

	for _, p := range paths {
		t.Run("gate off: "+p.name+" writes nothing", func(t *testing.T) {
			fx := newWrResetFixture(t, false)
			p.run(t, fx, false)
			wrNoCostDir(t, fx.root)
		})
	}

	t.Run("af bead close writes a boundary only for an open step of a run", func(t *testing.T) {
		fx := newWrResetFixture(t, true)
		orphan, err := fx.store.Create(t.Context(), issuestore.CreateParams{
			Title: "loose task", Type: issuestore.TypeTask, Labels: []string{"formula-step"}, Assignee: wrResetAgent,
		})
		if err != nil {
			t.Fatal(err)
		}
		wrBeadClose(t, fx, orphan.ID)
		if n := len(wrOfKind(wrCostRecords(t, fx.root, wrResetAgent), telemetry.EventCostBoundary)); n != 0 {
			t.Errorf("closing a bead with no run parent wrote %d boundaries", n)
		}
		wrBeadClose(t, fx, fx.step.ID)
		wrBeadClose(t, fx, fx.epic.ID)
		boundaries := wrOfKind(wrCostRecords(t, fx.root, wrResetAgent), telemetry.EventCostBoundary)
		if len(boundaries) != 1 || boundaries[0].StepID != fx.step.ID {
			t.Errorf("after closing the step and then its instance epic: boundaries = %+v, want exactly the step's", boundaries)
		}
	})

	t.Run("each path reads the gate once, and the shared reset reads it from its caller", func(t *testing.T) {
		for _, c := range []struct {
			file string
			want int
		}{{"reset.go", 0}, {"down.go", 1}, {"bead.go", 1}} {
			if got := countCallsTo(t, c.file, "telemetryFactoryEnabled"); got != c.want {
				t.Errorf("%s calls telemetryFactoryEnabled %d times, want %d (RL-8)", c.file, got, c.want)
			}
		}
	})
}
