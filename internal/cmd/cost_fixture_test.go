package cmd

// Shared fixture builders for the #780 Phase 2 cost tests. Untagged on purpose: the integration
// build's TestMain does not stub costConfigDirFn, so these builders must be
// usable from both builds and must themselves point the host root at a temp dir.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/worktree"
)

const (
	costfxFormula      = "costfx-formula"
	costfxModel        = "claude-opus-5-5"
	costfxGraderModel  = "claude-haiku-4-5-20251001"
	costfxHostVersion  = "2.1.322"
	costfxSettleBudget = time.Minute

	// costfxAbsent as a costfxUsage modifier value omits that key from the usage object.
	costfxAbsent = "-"

	// Mirrors of the two EVAL_INPUT assignments in the gate hooks, with the hooks' own variable
	// names. TestCostFixtureSmoke requires both to appear verbatim in both copies of each hook, so
	// a grader prompt built here is byte-for-byte what a hook would launch.
	costfxFidelityTemplate = "Current step:\n" +
		"Formula: $FORMULA_NAME\n" +
		"Step ID: $STEP_ID\n" +
		"Step title: $STEP_TITLE\n" +
		"Is gate step: $IS_GATE\n" +
		"\n" +
		"Step description (the contract the agent must follow this turn):\n" +
		"$STEP_DESCRIPTION\n" +
		"\n" +
		"---\n" +
		"\n" +
		"Assistant response: $MESSAGE\n" +
		"$INTERVENTION_SECTION\n" +
		"---\n" +
		"\n" +
		"$TOOL_CONTEXT"
	costfxQualityTemplate = "Assistant response: $MESSAGE\n" +
		"\n" +
		"---\n" +
		"\n" +
		"$TOOL_CONTEXT"
)

// costfxT0 is the fixture epoch. Every instant a test writes should derive from it, so file
// mtimes, record stamps and the settle's now all live on one clock far from the wall clock.
var costfxT0 = time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC)

// costfxStamp renders an instant the way af records and the host transcripts both write it.
func costfxStamp(ts time.Time) string { return ts.UTC().Format(telemetry.TimestampLayout) }

// ---------------------------------------------------------------------------------------------
// Factory, agents, host root
// ---------------------------------------------------------------------------------------------

type costfxFactory struct {
	t            *testing.T
	Root         string // EvalSymlinks'd, so slugs match what production derives from a real cwd
	ConfigDir    string // what CLAUDE_CONFIG_DIR points at for this test
	TelemetryDir string
	dirs         map[string]string // agent -> agent directory
	worktrees    map[string]string // agent -> worktree id ("" = factory root)
}

// newCostfxFactory builds a factory root with factory.json, agents.json listing agents, every
// agent directory at the factory root, the telemetry gate on and a temp host config dir.
func newCostfxFactory(t *testing.T, agents ...string) *costfxFactory {
	t.Helper()
	root := costfxRealTempDir(t)
	dotDir := filepath.Join(root, ".agentfactory")
	if err := os.MkdirAll(dotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.FactoryConfigPath(root),
		[]byte(`{"type":"factory","version":1,"name":"costfx"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	entries := map[string]map[string]string{}
	for _, a := range agents {
		if err := config.ValidateAgentName(a); err != nil {
			t.Fatalf("costfx: agent name %q: %v", a, err)
		}
		entries[a] = map[string]string{"type": "autonomous", "description": "costfx agent"}
	}
	raw, err := json.Marshal(map[string]any{"agents": entries})
	if err != nil {
		t.Fatal(err)
	}
	writeTestAgentsConfig(t, root, string(raw))

	f := &costfxFactory{
		t:            t,
		Root:         root,
		TelemetryDir: config.TelemetryDir(root),
		dirs:         map[string]string{},
		worktrees:    map[string]string{},
	}
	for _, a := range agents {
		f.setAgentDir(a, "", config.AgentDir(root, a))
	}
	f.ConfigDir = costfxGateOn(t, root)
	return f
}

// costfxGateOn turns the telemetry gate on AND points CLAUDE_CONFIG_DIR at a fresh temp dir,
// returning it. The two are one helper so no gate-on cost test can reach the real ~/.claude
// (RL-10). It uses t.Setenv, so callers cannot be parallel tests.
func costfxGateOn(t *testing.T, root string) string {
	t.Helper()
	if err := os.WriteFile(telemetryGateFile(root), []byte("on\n"), 0o644); err != nil {
		t.Fatalf("write gate file: %v", err)
	}
	cfg := costfxRealTempDir(t)
	if err := os.MkdirAll(filepath.Join(cfg, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(claudeConfigDirEnv, cfg)
	return cfg
}

func costfxRealTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	return dir
}

// gateAt sets the gate file's mtime: the instant "recording came on" for a step with no
// step_start (DD:306).
func (f *costfxFactory) gateAt(ts time.Time) {
	f.t.Helper()
	costfxSetMtime(f.t, telemetryGateFile(f.Root), ts)
}

// inWorktree moves agents' directories to WorktreesDir(root)/<wtID>/.agentfactory/agents/<agent>
// with no meta file, the state after worktree.Remove (RL-50). Call before f.run for those agents.
func (f *costfxFactory) inWorktree(wtID string, agents ...string) {
	f.t.Helper()
	for _, a := range agents {
		if _, ok := f.dirs[a]; !ok {
			f.t.Fatalf("costfx: inWorktree(%q): agent %q was not passed to newCostfxFactory", wtID, a)
		}
		f.setAgentDir(a, wtID, filepath.Join(f.worktreePath(wtID), ".agentfactory", "agents", a))
	}
}

func (f *costfxFactory) setAgentDir(agent, wtID, dir string) {
	f.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.dirs[agent] = dir
	f.worktrees[agent] = wtID
}

func (f *costfxFactory) worktreePath(wtID string) string {
	return filepath.Join(worktree.WorktreesDir(f.Root), wtID)
}

// agentDir is the agent's working directory: the cwd its pane sessions' records carry.
func (f *costfxFactory) agentDir(agent string) string {
	f.t.Helper()
	dir, ok := f.dirs[agent]
	if !ok {
		f.t.Fatalf("costfx: unknown agent %q", agent)
	}
	return dir
}

// worktreeOf is the worktree id the agent runs in, "" at the factory root.
func (f *costfxFactory) worktreeOf(agent string) string {
	f.agentDir(agent)
	return f.worktrees[agent]
}

// projectDir is <config>/projects/<slug(agentDir)>, where the host keeps the agent's transcripts.
func (f *costfxFactory) projectDir(agent string) string {
	return f.projectDirOf(f.agentDir(agent))
}

// projectDirOf is the host project directory for any working directory (nested sessions).
func (f *costfxFactory) projectDirOf(workDir string) string {
	return filepath.Join(f.ConfigDir, "projects", transcriptDirSlug.Replace(workDir))
}

// ---------------------------------------------------------------------------------------------
// af lifecycle records (steps/<agent>.jsonl, through telemetry.AppendEvent)
// ---------------------------------------------------------------------------------------------

// costfxRun is one formula instance of one agent. The exported fields are defaults copied onto
// every record it writes; change them before writing, or override per record with a costfxMod.
type costfxRun struct {
	f             *costfxFactory
	Agent         string
	Instance      string
	Formula       string
	WorktreeID    string
	Model         string
	TranscriptDir string // stamped on session_start and step_end; "" exercises the RL-50 derivation
	Endpoint      string // stamped on session_start and step_end; never on the improvement step_end
	Legacy        bool   // a pre-upgrade binary: no cost_rule on any record
}

// costfxMod adjusts one record before it is appended.
type costfxMod func(*telemetry.StepEvent)

func costfxNoCostRule() costfxMod { return func(ev *telemetry.StepEvent) { ev.CostRule = 0 } }
func costfxTranscriptDir(dir string) costfxMod {
	return func(ev *telemetry.StepEvent) { ev.TranscriptDir = dir }
}
func costfxEndpoint(e string) costfxMod  { return func(ev *telemetry.StepEvent) { ev.Endpoint = e } }
func costfxWorktree(id string) costfxMod { return func(ev *telemetry.StepEvent) { ev.WorktreeID = id } }
func costfxStatus(s string) costfxMod    { return func(ev *telemetry.StepEvent) { ev.Status = s } }
func costfxSessionID(s string) costfxMod { return func(ev *telemetry.StepEvent) { ev.SessionID = s } }
func costfxStepLabel(l string) costfxMod { return func(ev *telemetry.StepEvent) { ev.StepLabel = l } }

// run starts describing an instance; it writes nothing until a record method is called.
func (f *costfxFactory) run(agent, instance string) *costfxRun {
	f.t.Helper()
	return &costfxRun{
		f:             f,
		Agent:         agent,
		Instance:      instance,
		Formula:       costfxFormula,
		WorktreeID:    f.worktreeOf(agent),
		Model:         costfxModel,
		TranscriptDir: f.projectDir(agent),
		Endpoint:      telemetry.EndpointProvider,
	}
}

func (r *costfxRun) base(kind string, ts time.Time, verb string) telemetry.StepEvent {
	return telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: kind, TS: costfxStamp(ts),
		Agent: r.Agent, WorktreeID: r.WorktreeID, Formula: r.Formula, InstanceID: r.Instance,
		Model: r.Model, ModelSource: telemetry.ModelSourceModelsJSON, Verb: verb,
	}
}

func (r *costfxRun) costRule() int {
	if r.Legacy {
		return 0
	}
	return telemetry.CostRule
}

func (r *costfxRun) write(ev telemetry.StepEvent, mods []costfxMod) telemetry.StepEvent {
	r.f.t.Helper()
	for _, m := range mods {
		m(&ev)
	}
	if err := telemetry.AppendEvent(r.f.TelemetryDir, ev); err != nil {
		r.f.t.Fatalf("costfx: AppendEvent(%s): %v", ev.Event, err)
	}
	return ev
}

func (r *costfxRun) instanceStart(ts time.Time, mods ...costfxMod) telemetry.StepEvent {
	ev := r.base(telemetry.EventInstanceStart, ts, "sling")
	ev.CostRule = r.costRule()
	return r.write(ev, mods)
}

func (r *costfxRun) sessionStart(ts time.Time, session string, mods ...costfxMod) telemetry.StepEvent {
	ev := r.base(telemetry.EventSessionStart, ts, "prime")
	ev.SessionID, ev.TranscriptDir, ev.Endpoint = session, r.TranscriptDir, r.Endpoint
	return r.write(ev, mods)
}

func (r *costfxRun) stepStart(ts time.Time, stepID string, seq int, session string, mods ...costfxMod) telemetry.StepEvent {
	ev := r.base(telemetry.EventStepStart, ts, "prime")
	ev.StepID, ev.StepSeq, ev.StepTitle, ev.SessionID = stepID, seq, "Step "+stepID, session
	return r.write(ev, mods)
}

// stepEnd writes a closed step_end; StepLabel is "label-<stepID>".
func (r *costfxRun) stepEnd(ts time.Time, stepID string, seq int, session string, mods ...costfxMod) telemetry.StepEvent {
	ev := r.base(telemetry.EventStepEnd, ts, "done")
	ev.StepID, ev.StepSeq, ev.StepTitle, ev.StepLabel = stepID, seq, "Step "+stepID, "label-"+stepID
	ev.SessionID, ev.Status, ev.CostRule = session, telemetry.StatusClosed, r.costRule()
	ev.TranscriptDir, ev.Endpoint = r.TranscriptDir, r.Endpoint
	return r.write(ev, mods)
}

// gateWaiting is the gate step's only step_end (status gate-waiting), which closes its scope.
func (r *costfxRun) gateWaiting(ts time.Time, stepID string, seq int, session string, mods ...costfxMod) telemetry.StepEvent {
	return r.stepEnd(ts, stepID, seq, session, append([]costfxMod{costfxStatus(telemetry.StatusGateWaiting)}, mods...)...)
}

// step writes step_start at start and step_end at end; mods apply to the step_end only.
func (r *costfxRun) step(start, end time.Time, stepID string, seq int, session string, mods ...costfxMod) telemetry.StepEvent {
	r.stepStart(start, stepID, seq, session)
	return r.stepEnd(end, stepID, seq, session, mods...)
}

func (r *costfxRun) instanceEnd(ts time.Time, session string, mods ...costfxMod) telemetry.StepEvent {
	ev := r.base(telemetry.EventInstanceEnd, ts, "done")
	ev.SessionID, ev.CostRule = session, r.costRule()
	return r.write(ev, mods)
}

// improvementEnd is the step_end af improvement complete writes: StepID "", StepLabel and
// StepTitle improvementStepLabel, no endpoint, no transcript_dir.
func (r *costfxRun) improvementEnd(ts time.Time, session string, mods ...costfxMod) telemetry.StepEvent {
	ev := r.base(telemetry.EventStepEnd, ts, improvementStepLabel)
	ev.StepLabel, ev.StepTitle = improvementStepLabel, improvementStepLabel
	ev.SessionID, ev.Status, ev.CostRule = session, telemetry.StatusClosed, r.costRule()
	return r.write(ev, mods)
}

// steps reads the agent's lifecycle records back through the shipped reader.
func (f *costfxFactory) steps(agent string) []telemetry.StepEvent {
	f.t.Helper()
	recs, _, err := telemetry.ReadEvents(f.TelemetryDir, telemetry.Filter{Agent: agent})
	if err != nil {
		f.t.Fatalf("costfx: ReadEvents(%s): %v", agent, err)
	}
	return recs
}

// ---------------------------------------------------------------------------------------------
// Cost records (cost/<agent>.jsonl, through telemetry.AppendCostEvent)
// ---------------------------------------------------------------------------------------------

// costfxTokens is both the input of a seeded cell and the output of costfxFold.
type costfxTokens struct {
	In, Out, CacheRead, CacheCreation, CacheCreation1h, Think int64
	Requests, Transcripts, ActiveMS                           int64
}

func (x *costfxTokens) add(ev telemetry.StepEvent) {
	val := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	x.In += val(ev.InTokens)
	x.Out += val(ev.OutTokens)
	x.CacheRead += val(ev.CacheReadTokens)
	x.CacheCreation += val(ev.CacheCreationTokens)
	x.CacheCreation1h += val(ev.CacheCreation1hTokens)
	x.Think += val(ev.ThinkTokens)
	x.Requests += int64(ev.Requests)
	x.Transcripts += int64(ev.Transcripts)
	x.ActiveMS += int64(ev.ActiveMS)
}

// cell builds (does not write) one cost_cell of this run. CacheCreation1h is always set, 0 included.
func (r *costfxRun) cell(ts time.Time, scope, stepID, part, settleID string, tok costfxTokens) telemetry.StepEvent {
	ev := r.base(telemetry.EventCostCell, ts, "")
	ev.Scope, ev.StepID, ev.Part, ev.SettleID, ev.CostRule = scope, stepID, part, settleID, telemetry.CostRule
	ev.ReportedModel, ev.RateDay, ev.Endpoint = costfxModel, ts.UTC().Format("2006-01-02"), r.Endpoint
	ev.InTokens, ev.OutTokens, ev.CacheReadTokens = i64p(tok.In), i64p(tok.Out), i64p(tok.CacheRead)
	ev.CacheCreationTokens, ev.CacheCreation1hTokens = i64p(tok.CacheCreation), i64p(tok.CacheCreation1h)
	ev.Requests, ev.Transcripts, ev.ActiveMS = int(tok.Requests), int(tok.Transcripts), int(tok.ActiveMS)
	return ev
}

// settleRec builds (does not write) one cost_settle committing a scope of this run.
func (r *costfxRun) settleRec(ts time.Time, scope, stepID, settleID string, start, end time.Time, cells int, reason string) telemetry.StepEvent {
	ev := r.base(telemetry.EventCostSettle, ts, "")
	ev.Scope, ev.StepID, ev.SettleID, ev.CostRule = scope, stepID, settleID, telemetry.CostRule
	ev.ScopeStartTS, ev.ScopeEndTS, ev.Cells, ev.CostReason = costfxStamp(start), costfxStamp(end), cells, reason
	return ev
}

// boundary builds (does not write) one cost_boundary; verb is "bead close", "down" or "sling".
func (r *costfxRun) boundary(ts time.Time, verb, scope, stepID string) telemetry.StepEvent {
	ev := r.base(telemetry.EventCostBoundary, ts, verb)
	ev.Scope, ev.StepID = scope, stepID
	return ev
}

// seedCost pre-seeds cost records through telemetry.AppendCostEvent and FAILS THE TEST on any
// append error. It is the only builder that appends cost records, so a test that depends on seeded
// cost records fails visibly while AppendCostEvent is a stub, instead of running against an empty
// cost file.
func (f *costfxFactory) seedCost(evs ...telemetry.StepEvent) {
	f.t.Helper()
	for _, ev := range evs {
		if err := telemetry.AppendCostEvent(f.TelemetryDir, ev); err != nil {
			f.t.Fatalf("costfx: seeding %s for %s: AppendCostEvent: %v", ev.Event, ev.Agent, err)
		}
	}
}

// cost reads every cost record of the agent, in file order, through telemetry.ReadCostEvents.
func (f *costfxFactory) cost(agent string) []telemetry.StepEvent {
	f.t.Helper()
	recs, _, err := telemetry.ReadCostEvents(f.TelemetryDir, telemetry.Filter{Agent: agent})
	if err != nil {
		f.t.Fatalf("costfx: ReadCostEvents(%s): %v", agent, err)
	}
	return recs
}

// costfxScopeKey is a scope's identity in one agent's cost stream: (instance, scope, step)
// for a run scope, (scope, worktree, session) for an unattributed nested session.
type costfxScopeKey struct {
	Instance, Scope, StepID, WorktreeID, SessionID string
}

func costfxKeyOf(ev telemetry.StepEvent) costfxScopeKey {
	if ev.Scope == telemetry.ScopeUnattributed {
		return costfxScopeKey{Scope: ev.Scope, WorktreeID: ev.WorktreeID, SessionID: ev.SessionID}
	}
	return costfxScopeKey{Instance: ev.InstanceID, Scope: ev.Scope, StepID: ev.StepID}
}

// costfxScope is what the reference fold says one scope holds.
type costfxScope struct {
	Commit telemetry.StepEvent // the winning cost_settle
	Reason string              // its cost_reason
	Cells  int                 // the cell count the commit declares
	Found  int                 // cells actually present for the scope under the commit's settle_id
	Total  costfxTokens
	ByPart map[string]costfxTokens
}

// costfxFold is the test's own reading of DD K5 "How a commit works", deliberately independent of
// the implementation's: per scope key the LAST cost_settle in file order wins, and only that scope's
// cells carrying the winning settle_id count. Scopes with no cost_settle are absent.
func costfxFold(recs []telemetry.StepEvent) map[costfxScopeKey]costfxScope {
	commits := map[costfxScopeKey]telemetry.StepEvent{}
	for _, ev := range recs {
		if ev.Event == telemetry.EventCostSettle {
			commits[costfxKeyOf(ev)] = ev
		}
	}
	out := map[costfxScopeKey]costfxScope{}
	for key, commit := range commits {
		s := costfxScope{Commit: commit, Reason: commit.CostReason, Cells: commit.Cells, ByPart: map[string]costfxTokens{}}
		for _, ev := range recs {
			if ev.Event != telemetry.EventCostCell || ev.SettleID != commit.SettleID || costfxKeyOf(ev) != key {
				continue
			}
			s.Found++
			s.Total.add(ev)
			part := s.ByPart[ev.Part]
			part.add(ev)
			s.ByPart[ev.Part] = part
		}
		out[key] = s
	}
	return out
}

// runCostSettle is one gate-on settle pass for one agent with a budget no fixture can exhaust.
func runCostSettle(t *testing.T, root, agent string, now time.Time) costSettleResult {
	t.Helper()
	return settleAgentCost(context.Background(), root, agent, now, costfxSettleBudget)
}

func (f *costfxFactory) settle(agent string, now time.Time) costSettleResult {
	f.t.Helper()
	return runCostSettle(f.t, f.Root, agent, now)
}

// ---------------------------------------------------------------------------------------------
// Host transcripts (<config>/projects/<slug>/...)
// ---------------------------------------------------------------------------------------------

// costfxUsage is one request's usage. Speed/Tier/Geo default to standard/standard/global when
// empty; costfxAbsent omits the key. Think nil omits output_tokens_details.
type costfxUsage struct {
	In, Out, CacheRead, CW5m, CW1h int64
	Think                          *int64
	Speed, Tier, Geo               string
}

func costfxU(in, out, cacheRead, cw5m, cw1h int64) costfxUsage {
	return costfxUsage{In: in, Out: out, CacheRead: cacheRead, CW5m: cw5m, CW1h: cw1h}
}

func (u costfxUsage) wire() map[string]any {
	m := map[string]any{
		"input_tokens":                u.In,
		"output_tokens":               u.Out,
		"cache_read_input_tokens":     u.CacheRead,
		"cache_creation_input_tokens": u.CW5m + u.CW1h,
		"cache_creation": map[string]any{
			"ephemeral_5m_input_tokens": u.CW5m,
			"ephemeral_1h_input_tokens": u.CW1h,
		},
	}
	if u.Think != nil {
		m["output_tokens_details"] = map[string]any{"thinking_tokens": *u.Think}
	}
	for _, mod := range []struct{ key, val, def string }{
		{"speed", u.Speed, "standard"}, {"service_tier", u.Tier, "standard"}, {"inference_geo", u.Geo, "global"},
	} {
		switch mod.val {
		case costfxAbsent:
		case "":
			m[mod.key] = mod.def
		default:
			m[mod.key] = mod.val
		}
	}
	return m
}

// costfxPrompt is a user prompt record (message.content a string), the first record of a session.
func costfxPrompt(ts time.Time, text string) map[string]any {
	return map[string]any{"type": "user", "timestamp": costfxStamp(ts),
		"message": map[string]any{"role": "user", "content": text}}
}

// costfxUserFirst is a prompt whose entrypoint and cwd override the file's defaults, for the
// records whose binding test (K4: entrypoint + cwd) is the point.
func costfxUserFirst(ts time.Time, entrypoint, cwd, text string) map[string]any {
	rec := costfxPrompt(ts, text)
	rec["entrypoint"], rec["cwd"] = entrypoint, cwd
	return rec
}

// costfxAsst is one assistant record of request id; stop "" writes stop_reason null (incomplete).
func costfxAsst(id string, ts time.Time, model, stop string, u costfxUsage) map[string]any {
	msg := map[string]any{"id": id, "role": "assistant", "model": model, "usage": u.wire(),
		"content": []any{map[string]any{"type": "text", "text": ""}}}
	if stop == "" {
		msg["stop_reason"] = nil
	} else {
		msg["stop_reason"] = stop
	}
	return map[string]any{"type": "assistant", "timestamp": costfxStamp(ts), "uuid": "u-" + id, "message": msg}
}

// costfxToolResult is a non-Bash tool result: a user record that does not open a turn.
func costfxToolResult(ts time.Time, toolUseID string) map[string]any {
	return map[string]any{"type": "user", "timestamp": costfxStamp(ts), "toolUseResult": map[string]any{},
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": toolUseID, "content": ""}}}}
}

// costfxBash is a request (stop_reason tool_use) whose content is one Bash tool_use. Its record
// uuid is "u-"+id, which costfxBashResult names as sourceToolAssistantUUID.
func costfxBash(id string, ts time.Time, u costfxUsage, toolUseID, command string, background bool) map[string]any {
	rec := costfxAsst(id, ts, costfxModel, "tool_use", u)
	input := map[string]any{"command": command}
	if background {
		input["run_in_background"] = true
	}
	rec["message"].(map[string]any)["content"] = []any{
		map[string]any{"type": "tool_use", "id": toolUseID, "name": "Bash", "input": input}}
	return rec
}

// costfxBashResult is the Bash call's immediate result; a non-empty backgroundTaskID marks a
// background call (toolUseResult.backgroundTaskId). sourceID is the costfxBash request id.
func costfxBashResult(ts time.Time, sourceID, toolUseID, backgroundTaskID string) map[string]any {
	result := map[string]any{"stdout": "", "stderr": "", "interrupted": false, "isImage": false}
	if backgroundTaskID != "" {
		result["backgroundTaskId"] = backgroundTaskID
	}
	return map[string]any{"type": "user", "timestamp": costfxStamp(ts), "toolUseResult": result,
		"sourceToolAssistantUUID": "u-" + sourceID,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": toolUseID, "content": ""}}}}
}

func costfxTaskNotification(toolUseID, taskID string) string {
	return "<task-notification>\n<task-id>" + taskID + "</task-id>\n<tool-use-id>" + toolUseID +
		"</tool-use-id>\n<status>completed</status>\n</task-notification>"
}

// costfxBgDoneQueue is completion shape 1 (RL-62): the queue-operation enqueue record
// transcriptHasCompletion matches.
func costfxBgDoneQueue(ts time.Time, toolUseID, taskID string) map[string]any {
	return map[string]any{"type": "queue-operation", "operation": "enqueue", "timestamp": costfxStamp(ts),
		"content": costfxTaskNotification(toolUseID, taskID)}
}

// costfxBgDoneNotification is completion shape 2 (RL-62): a user record with turnOrigin
// task_notification naming the call in a tool-use-id tag.
func costfxBgDoneNotification(ts time.Time, toolUseID, taskID string) map[string]any {
	return map[string]any{"type": "user", "timestamp": costfxStamp(ts), "turnOrigin": "task_notification",
		"message": map[string]any{"role": "user", "content": costfxTaskNotification(toolUseID, taskID)}}
}

// costfxHostEnd is the host's end-of-session record: no timestamp, so only its position proves
// the writer stopped.
func costfxHostEnd() map[string]any { return map[string]any{"type": "cost-state"} }

// costfxFidelityPrompt is the exact input fidelity-gate.sh hands its grader.
func costfxFidelityPrompt(formula, stepID, title string, gate bool, message string) string {
	return strings.NewReplacer(
		"$FORMULA_NAME", formula, "$STEP_ID", stepID, "$STEP_TITLE", title,
		"$IS_GATE", fmt.Sprint(gate), "$STEP_DESCRIPTION", "costfx step description",
		"$MESSAGE", message, "$INTERVENTION_SECTION", "", "$TOOL_CONTEXT", "costfx tool context",
	).Replace(costfxFidelityTemplate)
}

// costfxQualityPrompt is the exact input quality-gate.sh hands its grader.
func costfxQualityPrompt(message string) string {
	return strings.NewReplacer("$MESSAGE", message, "$TOOL_CONTEXT", "costfx tool context").
		Replace(costfxQualityTemplate)
}

// costfxTxCtx is what the host stamps on every record of one file. Records that already carry a
// key keep their own value.
type costfxTxCtx struct {
	Session    string
	AgentID    string // set only for sub-agent files
	Entrypoint string // "cli" for panes and their sub-agents, "sdk-cli" for headless sessions
	CWD        string
}

// costfxTx is one transcript file the fixture wrote.
type costfxTx struct {
	f    *costfxFactory
	Path string
	Ctx  costfxTxCtx
}

// writeTx (re)creates path with recs and sets its mtime to writtenAt, which must be the fixture
// instant of the write: K5 prunes and re-opens by mtime, so a wall-clock mtime would make every
// file look newer than every commit.
func (f *costfxFactory) writeTx(path string, ctx costfxTxCtx, writtenAt time.Time, recs ...map[string]any) *costfxTx {
	f.t.Helper()
	x := &costfxTx{f: f, Path: path, Ctx: ctx}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		f.t.Fatal(err)
	}
	x.append(writtenAt, recs...)
	return x
}

// append adds records (a late flush, a resumed session) and moves the mtime to writtenAt.
func (x *costfxTx) append(writtenAt time.Time, recs ...map[string]any) {
	t := x.f.t
	t.Helper()
	if writtenAt.IsZero() {
		t.Fatalf("costfx: %s: writtenAt must be a fixture instant, not zero", x.Path)
	}
	fh, err := os.OpenFile(x.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		line, err := json.Marshal(x.stamped(rec))
		if err != nil {
			fh.Close()
			t.Fatalf("costfx: marshalling transcript record: %v", err)
		}
		if _, err := fh.Write(append(line, '\n')); err != nil {
			fh.Close()
			t.Fatal(err)
		}
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	costfxSetMtime(t, x.Path, writtenAt)
}

// appendRaw adds bytes verbatim (a partial tail, a malformed line) and moves the mtime.
func (x *costfxTx) appendRaw(writtenAt time.Time, raw string) {
	t := x.f.t
	t.Helper()
	fh, err := os.OpenFile(x.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(raw); err != nil {
		fh.Close()
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	costfxSetMtime(t, x.Path, writtenAt)
}

func (x *costfxTx) stamped(rec map[string]any) map[string]any {
	out := make(map[string]any, len(rec)+6)
	for k, v := range rec {
		out[k] = v
	}
	set := func(k string, v any) {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	set("sessionId", x.Ctx.Session)
	switch out["type"] {
	case "user", "assistant", "attachment", "system":
		set("entrypoint", x.Ctx.Entrypoint)
		set("cwd", x.Ctx.CWD)
		set("version", costfxHostVersion)
		set("isSidechain", x.Ctx.AgentID != "")
		if x.Ctx.AgentID != "" {
			set("agentId", x.Ctx.AgentID)
		}
	}
	return out
}

// pane writes an agent's pane session main file <projectDir>/<sid>.jsonl (entrypoint cli, cwd the
// agent directory).
func (f *costfxFactory) pane(agent, sid string, writtenAt time.Time, recs ...map[string]any) *costfxTx {
	f.t.Helper()
	return f.writeTx(filepath.Join(f.projectDir(agent), sid+".jsonl"),
		costfxTxCtx{Session: sid, Entrypoint: "cli", CWD: f.agentDir(agent)}, writtenAt, recs...)
}

// sub writes a sub-agent file <projectDir>/<sid>/subagents/agent-<agentID>.jsonl of pane sid.
func (f *costfxFactory) sub(agent, sid, agentID string, writtenAt time.Time, recs ...map[string]any) *costfxTx {
	f.t.Helper()
	return f.writeTx(costfxSubPath(f.projectDir(agent), sid, agentID),
		costfxTxCtx{Session: sid, AgentID: agentID, Entrypoint: "cli", CWD: f.agentDir(agent)}, writtenAt, recs...)
}

func costfxSubPath(projectDir, sid, agentID string) string {
	return filepath.Join(projectDir, sid, "subagents", "agent-"+agentID+".jsonl")
}

// grader writes a headless session in the agent's project directory (entrypoint sdk-cli, cwd the
// agent directory); its first record should be costfxPrompt(ts, costfxFidelityPrompt(...)) or
// costfxQualityPrompt(...).
func (f *costfxFactory) grader(agent, sid string, writtenAt time.Time, recs ...map[string]any) *costfxTx {
	f.t.Helper()
	return f.writeTx(filepath.Join(f.projectDir(agent), sid+".jsonl"),
		costfxTxCtx{Session: sid, Entrypoint: "sdk-cli", CWD: f.agentDir(agent)}, writtenAt, recs...)
}

// fidelityGrader is a whole ended fidelity grader for stepID: prompt at `at`, one end_turn request
// "msg-<sid>" one second later, the host end record. writtenAt = at+1s.
func (f *costfxFactory) fidelityGrader(agent, sid, formula, stepID string, at time.Time, u costfxUsage) *costfxTx {
	f.t.Helper()
	return f.grader(agent, sid, at.Add(time.Second),
		costfxPrompt(at, costfxFidelityPrompt(formula, stepID, "Step "+stepID, false, "costfx response")),
		costfxAsst("msg-"+sid, at.Add(time.Second), costfxGraderModel, "end_turn", u),
		costfxHostEnd())
}

// qualityGrader is fidelityGrader's quality-gate twin; its prompt names no step.
func (f *costfxFactory) qualityGrader(agent, sid string, at time.Time, u costfxUsage) *costfxTx {
	f.t.Helper()
	return f.grader(agent, sid, at.Add(time.Second),
		costfxPrompt(at, costfxQualityPrompt("costfx response")),
		costfxAsst("msg-"+sid, at.Add(time.Second), costfxGraderModel, "end_turn", u),
		costfxHostEnd())
}

// nested writes a headless session whose cwd is cwd (inside an agent dir or its worktree), in the
// project directory the host derives from that cwd.
func (f *costfxFactory) nested(cwd, sid string, writtenAt time.Time, recs ...map[string]any) *costfxTx {
	f.t.Helper()
	return f.writeTx(filepath.Join(f.projectDirOf(cwd), sid+".jsonl"),
		costfxTxCtx{Session: sid, Entrypoint: "sdk-cli", CWD: cwd}, writtenAt, recs...)
}

// costfxSetMtime sets a file's access and modification time to ts.
func costfxSetMtime(t *testing.T, path string, ts time.Time) {
	t.Helper()
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatalf("costfx: Chtimes(%s): %v", path, err)
	}
}

// costfxReadTx decodes every line of a transcript file; a line that is not one JSON object fails.
func costfxReadTx(t *testing.T, path string) []map[string]any {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatalf("costfx: open %s: %v", path, err)
	}
	defer fh.Close()
	var recs []map[string]any
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("costfx: %s: line %d is not a JSON object: %v", path, len(recs)+1, err)
		}
		recs = append(recs, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return recs
}

// ---------------------------------------------------------------------------------------------
// Smoke
// ---------------------------------------------------------------------------------------------

// TestCostFixtureSmoke proves the builders put files where K4/K5 look and that every record they
// write parses. It does not settle anything.
func TestCostFixtureSmoke(t *testing.T) {
	f := newCostfxFactory(t, "alpha")
	if got := os.Getenv(claudeConfigDirEnv); got == "" || got != f.ConfigDir {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q, want the fixture's %q", got, f.ConfigDir)
	}
	if !telemetryFactoryEnabled(f.Root) {
		t.Fatal("gate is not on")
	}

	t0 := costfxT0
	r := f.run("alpha", "inst-1")
	r.instanceStart(t0)
	r.sessionStart(t0.Add(time.Second), "sess-a")
	r.step(t0.Add(10*time.Second), t0.Add(5*time.Minute), "bd-1", 1, "sess-a")
	r.stepStart(t0.Add(6*time.Minute), "bd-2", 2, "sess-a")
	r.gateWaiting(t0.Add(9*time.Minute), "bd-2", 2, "sess-a")

	u := costfxU(10, 20, 300, 40, 5)
	pane := f.pane("alpha", "sess-a", t0.Add(10*time.Minute),
		costfxPrompt(t0.Add(11*time.Second), "go"),
		costfxAsst("msg-1", t0.Add(12*time.Second), costfxModel, "tool_use", u),
		costfxToolResult(t0.Add(13*time.Second), "toolu_read"),
		costfxBash("msg-2", t0.Add(14*time.Second), u, "toolu_bg", "claude -p nested", true),
		costfxBashResult(t0.Add(15*time.Second), "msg-2", "toolu_bg", "bgtask1"),
		costfxBgDoneQueue(t0.Add(2*time.Minute), "toolu_bg", "bgtask1"),
		costfxBgDoneNotification(t0.Add(2*time.Minute), "toolu_bg", "bgtask1"),
		costfxAsst("msg-3", t0.Add(3*time.Minute), costfxModel, "end_turn", u),
	)
	pane.append(t0.Add(11*time.Minute), costfxHostEnd())
	sub := f.sub("alpha", "sess-a", "a1", t0.Add(4*time.Minute),
		costfxPrompt(t0.Add(3*time.Minute), "sub task"),
		costfxAsst("msg-s1", t0.Add(4*time.Minute), costfxModel, "end_turn", u))
	grader := f.fidelityGrader("alpha", "grader-1", r.Formula, "bd-1", t0.Add(5*time.Minute+2*time.Second), u)
	nestedCWD := filepath.Join(f.agentDir("alpha"), "work")
	nested := f.nested(nestedCWD, "nest-1", t0.Add(2*time.Minute),
		costfxPrompt(t0.Add(time.Minute), "nested"),
		costfxAsst("msg-n1", t0.Add(2*time.Minute), costfxModel, "end_turn", u))

	// Lifecycle records: in steps/<agent>.jsonl, in order, millisecond stamps, cost_rule exactly on
	// the kinds that carry it.
	stepsFile := filepath.Join(f.Root, ".agentfactory", "telemetry", "steps", "alpha.jsonl")
	if _, err := os.Stat(stepsFile); err != nil {
		t.Fatalf("steps file: %v", err)
	}
	recs := f.steps("alpha")
	wantKinds := []string{telemetry.EventInstanceStart, telemetry.EventSessionStart, telemetry.EventStepStart,
		telemetry.EventStepEnd, telemetry.EventStepStart, telemetry.EventStepEnd}
	if len(recs) != len(wantKinds) {
		t.Fatalf("got %d lifecycle records, want %d", len(recs), len(wantKinds))
	}
	for i, ev := range recs {
		if ev.Event != wantKinds[i] {
			t.Errorf("record %d kind = %q, want %q", i, ev.Event, wantKinds[i])
		}
		if _, err := time.Parse(telemetry.TimestampLayout, ev.TS); err != nil {
			t.Errorf("record %d ts %q: %v", i, ev.TS, err)
		}
		wantRule := ev.Event == telemetry.EventInstanceStart || ev.Event == telemetry.EventStepEnd
		if (ev.CostRule == telemetry.CostRule) != wantRule {
			t.Errorf("record %d (%s) cost_rule = %d", i, ev.Event, ev.CostRule)
		}
	}
	if recs[5].Status != telemetry.StatusGateWaiting {
		t.Errorf("gate step_end status = %q", recs[5].Status)
	}
	if recs[1].TranscriptDir != f.projectDir("alpha") || recs[3].Endpoint != telemetry.EndpointProvider {
		t.Errorf("transcript_dir/endpoint not stamped: %+v / %+v", recs[1], recs[3])
	}

	// Transcripts: where the host keeps them, parseable, host context stamped, mtimes on the
	// fixture clock.
	proj := filepath.Join(f.ConfigDir, "projects", strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(f.agentDir("alpha")))
	for _, c := range []struct {
		x        *costfxTx
		path     string
		entry    string
		cwd      string
		mtime    time.Time
		sidechan bool
	}{
		{pane, filepath.Join(proj, "sess-a.jsonl"), "cli", f.agentDir("alpha"), t0.Add(11 * time.Minute), false},
		{sub, filepath.Join(proj, "sess-a", "subagents", "agent-a1.jsonl"), "cli", f.agentDir("alpha"), t0.Add(4 * time.Minute), true},
		{grader, filepath.Join(proj, "grader-1.jsonl"), "sdk-cli", f.agentDir("alpha"), t0.Add(5*time.Minute + 3*time.Second), false},
		{nested, filepath.Join(f.ConfigDir, "projects", transcriptDirSlug.Replace(nestedCWD), "nest-1.jsonl"), "sdk-cli", nestedCWD, t0.Add(2 * time.Minute), false},
	} {
		if c.x.Path != c.path {
			t.Errorf("path = %s, want %s", c.x.Path, c.path)
			continue
		}
		info, err := os.Lstat(c.path)
		if err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s: not a regular file: %v", c.path, err)
			continue
		}
		if !info.ModTime().Equal(c.mtime) {
			t.Errorf("%s: mtime %v, want %v", c.path, info.ModTime().UTC(), c.mtime)
		}
		lines := costfxReadTx(t, c.path)
		first := lines[0]
		if first["type"] != "user" || first["entrypoint"] != c.entry || first["cwd"] != c.cwd ||
			first["sessionId"] != c.x.Ctx.Session || first["isSidechain"] != c.sidechan {
			t.Errorf("%s: first record %v", c.path, first)
		}
		for i, rec := range lines {
			if rec["type"] != "assistant" {
				continue
			}
			msg := rec["message"].(map[string]any)
			usage, _ := msg["usage"].(map[string]any)
			if msg["id"] == nil || msg["model"] == nil || msg["stop_reason"] == nil || usage["cache_creation"] == nil {
				t.Errorf("%s line %d: assistant record missing id/model/stop_reason/cache_creation: %v", c.path, i+1, rec)
			}
			if _, err := time.Parse(time.RFC3339Nano, rec["timestamp"].(string)); err != nil {
				t.Errorf("%s line %d: timestamp: %v", c.path, i+1, err)
			}
		}
	}
	paneLines := costfxReadTx(t, pane.Path)
	if end := paneLines[len(paneLines)-1]; end["type"] != "cost-state" || end["timestamp"] != nil {
		t.Errorf("pane end record = %v", end)
	}
	graderPrompt := costfxReadTx(t, grader.Path)[0]["message"].(map[string]any)["content"].(string)
	if !strings.HasPrefix(graderPrompt, "Current step:\nFormula: "+costfxFormula+"\nStep ID: bd-1\n") {
		t.Errorf("fidelity grader prompt = %q", graderPrompt)
	}

	// The grader templates are the hooks' own text, in both shipped copies of each hook.
	repo := findRepoRoot(t)
	for _, c := range []struct{ hook, template string }{
		{"fidelity-gate.sh", costfxFidelityTemplate},
		{"quality-gate.sh", costfxQualityTemplate},
	} {
		for _, dir := range []string{filepath.Join(repo, "hooks"), filepath.Join(repo, "internal", "cmd", "install_hooks")} {
			raw, err := os.ReadFile(filepath.Join(dir, c.hook))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `EVAL_INPUT="`+c.template+`"`) {
				t.Errorf("%s/%s no longer builds EVAL_INPUT from the fixture's template", dir, c.hook)
			}
		}
	}
}
