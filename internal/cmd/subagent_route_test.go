//go:build !integration

package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

const (
	srdFormula     = "srd-formula"
	srdAgent       = "srdagent"
	srdStep        = "srd-verify"
	srdDesc        = "SRD verifier"
	srdMain        = "claude-main-m1"
	srdHaiku       = "claude-haiku-r1"
	srdOtherHaiku  = "gpt-5.6-luna"
	srdGwMain      = "gw-main-v1"
	srdGwHaiku     = "gw-haiku-x"
	srdGwOther     = "gw-haiku-y"
	srdGwURL       = "http://127.0.0.1:4000"
	srdProfile     = "srdgw"
	srdHaikuKey    = "ANTHROPIC_DEFAULT_HAIKU_MODEL"
	srdOptedInJSON = `"haiku_subagent_steps":{"` + srdAgent + `":["` + srdStep + `"]}`
)

type srdFixture struct {
	root, workDir, agent string
}

// srdNewFixture builds a factory whose agent has primed srdStep and whose models.json opts that step
// into the route, so every row below starts from a launch the route would change.
func srdNewFixture(t *testing.T, formula string) srdFixture {
	t.Helper()
	_, agentDir := createTestFormulaFactoryWithTOML(t, "offpath", srdAgent, twoStepTOML)
	workDir, err := filepath.EvalSymlinks(agentDir)
	if err != nil {
		t.Fatalf("resolve agent dir: %v", err)
	}
	root, err := resolveInvokerRoot(workDir)
	if err != nil {
		t.Fatalf("resolveInvokerRoot: %v", err)
	}
	if err := os.MkdirAll(config.StoreDir(root), 0o755); err != nil {
		t.Fatalf("mkdir store dir: %v", err)
	}
	installMemStore(t)
	srdWriteAgents(t, root, formula)
	srdWriteModels(t, root, `{"models":{},`+srdOptedInJSON+`}`)
	writeStepLabel(workDir, srdStep)
	return srdFixture{root: root, workDir: workDir, agent: srdAgent}
}

// srdOptIn adds the fixture's opt-in to whatever models.json declares now.
func srdOptIn(t *testing.T, root string) {
	t.Helper()
	cfg, err := config.LoadModelsConfig(root)
	if err != nil {
		t.Fatalf("load models.json: %v", err)
	}
	cfg.HaikuSubagentSteps = map[string][]string{srdAgent: {srdStep}}
	if err := config.SaveModelsConfig(config.ModelsConfigPath(root), cfg); err != nil {
		t.Fatalf("SaveModelsConfig: %v", err)
	}
}

func srdWriteModels(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(config.ModelsConfigPath(root), []byte(body), 0o644); err != nil {
		t.Fatalf("write models.json: %v", err)
	}
	if _, err := config.LoadModelsConfig(root); err != nil {
		t.Fatalf("the fixture's models.json does not load: %v", err)
	}
}

// srdWriteRawModels writes a hand-edited models.json without requiring that it load, as an operator's
// editor would.
func srdWriteRawModels(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(config.ModelsConfigPath(root), []byte(body), 0o644); err != nil {
		t.Fatalf("write models.json: %v", err)
	}
}

func srdWriteAgents(t *testing.T, root, formula string) {
	t.Helper()
	entry := map[string]string{"type": "autonomous", "description": "route test agent"}
	if formula != "" {
		entry["formula"] = formula
	}
	data, err := json.Marshal(map[string]any{"agents": map[string]any{srdAgent: entry}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.AgentsConfigPath(root), data, 0o644); err != nil {
		t.Fatalf("write agents.json: %v", err)
	}
	cfg, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		t.Fatalf("the fixture's agents.json does not load: %v", err)
	}
	if got := cfg.Agents[srdAgent].Formula; got != formula {
		t.Fatalf("fixture agents.json formula = %q, want %q", got, formula)
	}
}

// srdArmRoute turns the umbrella on and sets the subagent_route switch to mode.
func srdArmRoute(t *testing.T, root, mode string) {
	t.Helper()
	if err := os.WriteFile(tokenomicsGateFile(root), []byte("on\n"), 0o644); err != nil {
		t.Fatalf("write tokenomics gate: %v", err)
	}
	body := fmt.Sprintf(`{"tokenomics":{"enabled":"on","subagent_route":%q}}`, mode)
	if err := os.WriteFile(config.StartupConfigPath(root), []byte(body), 0o644); err != nil {
		t.Fatalf("write startup.json: %v", err)
	}
	if _, err := config.LoadStartupConfig(root); err != nil {
		t.Fatalf("the fixture's startup.json does not load: %v", err)
	}
}

// srdEnv is the hook process environment K5 reads. ANTHROPIC_* leak from the shell running the
// tests (NeutralizeAFEnv wipes only AF_*/CLAUDE_*), so every case pins all three; force holds the
// four force keys in config.SubagentRouteForceEnvVars order, and unset names the indices that are
// absent from the environment rather than exported empty.
type srdEnv struct {
	base, model, haiku string
	force              [4]string
	unset              []int
}

func srdDirectEnv() srdEnv  { return srdEnv{base: "", model: srdMain, haiku: srdHaiku} }
func srdGatewayEnv() srdEnv { return srdEnv{base: srdGwURL, model: srdGwMain, haiku: srdGwHaiku} }

func srdSetEnv(t *testing.T, e srdEnv) {
	t.Helper()
	t.Setenv(baseURLKey, e.base)
	t.Setenv(modelKey, e.model)
	t.Setenv(srdHaikuKey, e.haiku)
	if len(config.SubagentRouteForceEnvVars) != len(e.force) {
		t.Fatalf("config.SubagentRouteForceEnvVars has %d keys, the fixture models %d",
			len(config.SubagentRouteForceEnvVars), len(e.force))
	}
	for i, key := range config.SubagentRouteForceEnvVars {
		t.Setenv(key, e.force[i])
	}
	for _, i := range e.unset {
		if err := os.Unsetenv(config.SubagentRouteForceEnvVars[i]); err != nil {
			t.Fatal(err)
		}
	}
}

// srdWriteGatewayModels declares one loopback endpoint profile for the agent and backdates the file,
// so a coverage record written afterwards is current (record mtime after models.json).
func srdWriteGatewayModels(t *testing.T, root string) {
	t.Helper()
	body := fmt.Sprintf(`{"agents":{%q:%q},"models":{%q:{`+
		`"ANTHROPIC_BASE_URL":%q,"ANTHROPIC_AUTH_TOKEN":"tok",`+
		`"ANTHROPIC_MODEL":%q,%q:%q}},`+srdOptedInJSON+`}`,
		srdAgent, srdProfile, srdProfile, srdGwURL, srdGwMain, srdHaikuKey, srdGwHaiku)
	srdWriteModels(t, root, body)
	path := config.ModelsConfigPath(root)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

type srdCovRow struct {
	class, model string
	served       bool
}

// srdCoverageBody writes each row's model id itself. coverageRecordJSON stamps gw-main-v1 on every
// row, which would turn a served case into the R-1 other-id case.
func srdCoverageBody(profile string, rows ...srdCovRow) string {
	parts := make([]string, 0, len(rows))
	failing := 0
	for _, r := range rows {
		if r.model == "" {
			parts = append(parts, fmt.Sprintf(`{"class":%q,"served":%t}`, r.class, r.served))
		} else {
			parts = append(parts, fmt.Sprintf(`{"class":%q,"model":%q,"served":%t}`, r.class, r.model, r.served))
		}
		if !r.served {
			failing++
		}
	}
	return fmt.Sprintf(`{"v":%d,"profile":%q,"checked_at":"2026-12-01T00:00:00Z","served_hash":"deadbeef","failing":%d,"classes":[%s]}`,
		modelCoverageVersion, profile, failing, strings.Join(parts, ","))
}

func srdWriteCoverage(t *testing.T, root, profile, body string, mtime time.Time) {
	t.Helper()
	p := writeCoverageFixture(t, root, profile, body)
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func srdToolInput(t *testing.T, desc string, extra map[string]any) string {
	t.Helper()
	m := map[string]any{
		"description":   desc,
		"prompt":        "Read the design and verify every claim against the code.",
		"subagent_type": "general-purpose",
	}
	for k, v := range extra {
		if v == nil {
			delete(m, k)
			continue
		}
		m[k] = v
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func srdLaunchPayload(t *testing.T, toolName, cwd, id, toolInput string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"session_id":      "sess-srd",
		"hook_event_name": "PreToolUse",
		"tool_name":       toolName,
		"cwd":             cwd,
		"tool_use_id":     id,
		"tool_input":      json.RawMessage(toolInput),
	})
	if err != nil {
		t.Fatalf("marshal payload (tool_input %s): %v", toolInput, err)
	}
	return data
}

func srdDecide(t *testing.T, fx srdFixture, toolName, id, toolInput string) []byte {
	t.Helper()
	var out bytes.Buffer
	subagentRouteDecide(t.Context(), &out, toolName, fx.workDir, id,
		srdLaunchPayload(t, toolName, fx.workDir, id, toolInput), true, time.Now())
	return out.Bytes()
}

func srdIsRouteRecord(r telemetry.StepEvent) bool {
	return r.Action == telemetry.ActionRouteModel || r.RouteWithheld != "" ||
		r.RouteFromModel != "" || r.RouteToModel != "" || r.ResolvedModel != ""
}

// srdRouteRecords reads through dispatchInterventionRecords and also fails a route record written
// under any other mechanism, which that helper would silently drop.
func srdRouteRecords(t *testing.T, root, agent string) []telemetry.StepEvent {
	t.Helper()
	all, _, err := telemetry.ReadEvents(config.TelemetryDir(root), telemetry.Filter{Agent: agent})
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	for _, r := range all {
		if srdIsRouteRecord(r) && (r.Event != telemetry.EventIntervention || r.Mechanism != string(tokenomics.MechanismDispatch)) {
			t.Errorf("a route record was written as event=%q mechanism=%q (action=%q); every route record is a "+
				"dispatch intervention", r.Event, r.Mechanism, r.Action)
		}
	}
	var out []telemetry.StepEvent
	for _, r := range dispatchInterventionRecords(t, root, agent) {
		if srdIsRouteRecord(r) {
			out = append(out, r)
		}
	}
	return out
}

// srdAssertR8 is review correction R-8: every route record kind overwrites the capacity pre-stamp.
func srdAssertR8(t *testing.T, kind string, r telemetry.StepEvent) {
	t.Helper()
	if r.Mechanism != string(tokenomics.MechanismDispatch) {
		t.Errorf("%s record mechanism = %q, want %q", kind, r.Mechanism, tokenomics.MechanismDispatch)
	}
	if r.Objective != telemetry.ObjectiveEfficiency {
		t.Errorf("%s record objective = %q, want %q (R-8: a route record must not keep the capacity pre-stamp)",
			kind, r.Objective, telemetry.ObjectiveEfficiency)
	}
}

// srdAssertRewrite checks the one output shape a changed launch may print: exactly one object,
// hookSpecificOutput{hookEventName, updatedInput} and nothing else, updatedInput equal member for
// member to what was received plus model "haiku". Go reorders keys, so values are compared decoded.
func srdAssertRewrite(t *testing.T, out []byte, toolInput string) map[string]json.RawMessage {
	t.Helper()
	if len(out) == 0 {
		t.Errorf("a live route printed zero bytes; want one hookSpecificOutput.updatedInput object with model \"haiku\"")
		return nil
	}
	for _, banned := range []string{"permissionDecision", "additionalContext"} {
		if bytes.Contains(out, []byte(banned)) {
			t.Errorf("the rewrite carries %s; it must carry only updatedInput:\n%s", banned, out)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var top map[string]json.RawMessage
	if err := dec.Decode(&top); err != nil {
		t.Errorf("the output is not one JSON object: %v\n%s", err, out)
		return nil
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Errorf("the output carries more than one JSON value:\n%s", out)
	}
	if keys := srdKeys(top); !reflect.DeepEqual(keys, []string{"hookSpecificOutput"}) {
		t.Errorf("top-level keys = %v, want [hookSpecificOutput]", keys)
	}
	var hso map[string]json.RawMessage
	if err := json.Unmarshal(top["hookSpecificOutput"], &hso); err != nil {
		t.Errorf("hookSpecificOutput is not an object: %v\n%s", err, out)
		return nil
	}
	if keys := srdKeys(hso); !reflect.DeepEqual(keys, []string{"hookEventName", "updatedInput"}) {
		t.Errorf("hookSpecificOutput keys = %v, want [hookEventName updatedInput]", keys)
	}
	var event string
	if err := json.Unmarshal(hso["hookEventName"], &event); err != nil || event != "PreToolUse" {
		t.Errorf("hookEventName = %s, want \"PreToolUse\"", hso["hookEventName"])
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(hso["updatedInput"], &got); err != nil {
		t.Errorf("updatedInput is not an object: %v\n%s", err, out)
		return nil
	}
	var want map[string]json.RawMessage
	if err := json.Unmarshal([]byte(toolInput), &want); err != nil {
		t.Fatalf("fixture tool_input is not an object: %v", err)
	}
	want["model"] = json.RawMessage(`"haiku"`)
	if gk, wk := srdKeys(got), srdKeys(want); !reflect.DeepEqual(gk, wk) {
		t.Errorf("updatedInput members = %v, want %v (every member received plus model)", gk, wk)
	}
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			continue
		}
		var gv, wv any
		if err := json.Unmarshal(g, &gv); err != nil {
			t.Errorf("updatedInput member %q does not decode: %v", k, err)
			continue
		}
		if err := json.Unmarshal(w, &wv); err != nil {
			t.Fatalf("fixture member %q does not decode: %v", k, err)
		}
		if !reflect.DeepEqual(gv, wv) {
			t.Errorf("updatedInput member %q = %s, want %s", k, g, w)
		}
	}
	return got
}

func srdKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// srdWantRecord is what K6 / decision D17 assign each route record kind.
type srdWantRecord struct {
	action, withheld, step, toolUseID, from, to string
}

func srdAssertRecord(t *testing.T, r telemetry.StepEvent, w srdWantRecord) {
	t.Helper()
	kind := w.action
	if w.withheld != "" {
		kind = "withheld " + w.withheld
	}
	srdAssertR8(t, kind, r)
	if r.Event != telemetry.EventIntervention {
		t.Errorf("%s record event = %q, want %q", kind, r.Event, telemetry.EventIntervention)
	}
	checks := []struct{ field, got, want string }{
		{"action", r.Action, w.action},
		{"route_withheld", r.RouteWithheld, w.withheld},
		{"step_label", r.StepLabel, w.step},
		{"tool_use_id", r.ToolUseID, w.toolUseID},
		{"route_from_model", r.RouteFromModel, w.from},
		{"route_to_model", r.RouteToModel, w.to},
		{"resolved_model", r.ResolvedModel, ""},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s record %s = %q, want %q", kind, c.field, c.got, c.want)
		}
	}
}

type srdOutcome int

const (
	srdSilent srdOutcome = iota
	srdLive
	srdWithheld
)

type srdRow struct {
	name   string
	env    srdEnv
	setup  func(t *testing.T, fx srdFixture)
	tool   string
	input  map[string]any
	want   srdOutcome
	reason string
	to     string
}

func srdGatewayWith(rows ...srdCovRow) func(t *testing.T, fx srdFixture) {
	return func(t *testing.T, fx srdFixture) {
		srdWriteGatewayModels(t, fx.root)
		srdWriteCoverage(t, fx.root, srdProfile, srdCoverageBody(srdProfile, rows...), time.Now())
	}
}

// srdDecisionRows is one row per K5 state (DD:243-253), the model-member rows of api.md A2 and the
// fail-closed row. Each row that withholds or stays silent is built so that without the rule under
// test it would route: the env is otherwise live.
func srdDecisionRows() []srdRow {
	withForce := func(i int, v string, unsetOthers bool) srdEnv {
		e := srdDirectEnv()
		e.force[i] = v
		if unsetOthers {
			for j := range e.force {
				if j != i {
					e.unset = append(e.unset, j)
				}
			}
		}
		return e
	}
	sameModel := srdDirectEnv()
	sameModel.model = srdHaiku
	bothEmpty := srdEnv{base: "", model: "", haiku: ""}
	otherHaiku := srdDirectEnv()
	otherHaiku.haiku = srdOtherHaiku
	builtIn := srdDirectEnv()
	builtIn.haiku = ""
	gwEmptyKey := srdGatewayEnv()
	gwEmptyKey.haiku = ""
	servedX := srdCovRow{class: "haiku", model: srdGwHaiku, served: true}

	return []srdRow{
		{name: "K5 row 1: a force key exported non-empty", env: withForce(0, "1", false),
			want: srdWithheld, reason: routeWithheldForceEnv, to: srdHaiku},
		{name: "K5 row 1: a force key inherited, not exported by a launch line", env: withForce(3, "true", true),
			want: srdWithheld, reason: routeWithheldForceEnv, to: srdHaiku},
		{name: "K5 row 1: the coordinator force key still withholds", env: withForce(1, "1", false),
			want: srdWithheld, reason: routeWithheldForceEnv, to: srdHaiku},
		{name: "K5 row 1: the workflow sub-agent model key still withholds", env: withForce(2, "1", false),
			want: srdWithheld, reason: routeWithheldForceEnv, to: srdHaiku},
		{name: "K5 row 1 negative (DX-5): all four force keys exported empty do not withhold", env: srdDirectEnv(),
			want: srdLive, to: srdHaiku},
		{name: "K5 row 2: Haiku key non-empty and equal to the main model", env: sameModel, want: srdSilent},
		{name: "K5 row 2 negative (DX-8): an empty main model and an empty Haiku key are not the same model",
			env: bothEmpty, want: srdLive, to: ""},
		{name: "any Haiku-class id the profile names routes; no list of vetted models gates it", env: otherHaiku,
			want: srdLive, to: srdOtherHaiku},
		{name: "K5 row 4: direct, empty Haiku key routes to the host's built-in alias", env: builtIn,
			want: srdLive, to: ""},
		{name: "K5 row 5: direct, Haiku key set", env: srdDirectEnv(), want: srdLive, to: srdHaiku},
		{name: "K5 row 6: base URL set, Haiku key empty", env: gwEmptyKey, setup: srdGatewayWith(servedX),
			want: srdWithheld, reason: routeWithheldCoverageUnknown, to: ""},
		{name: "K5 row 7: served for the id the session sends", env: srdGatewayEnv(), setup: srdGatewayWith(servedX),
			want: srdLive, to: srdGwHaiku},
		{name: "K5 row 8: unserved", env: srdGatewayEnv(),
			setup: srdGatewayWith(srdCovRow{class: "haiku", model: srdGwHaiku, served: false}),
			want:  srdWithheld, reason: routeWithheldCoverageUnserved, to: srdGwHaiku},
		{name: "K5 row 9: coverage record absent", env: srdGatewayEnv(),
			setup: func(t *testing.T, fx srdFixture) { srdWriteGatewayModels(t, fx.root) },
			want:  srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "K5 row 9: coverage record older than models.json (stale)", env: srdGatewayEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				srdWriteGatewayModels(t, fx.root)
				srdWriteCoverage(t, fx.root, srdProfile, srdCoverageBody(srdProfile, servedX), time.Now().Add(-2*time.Hour))
			},
			want: srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "K5 row 9: coverage record unusable (wrong schema version)", env: srdGatewayEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				srdWriteGatewayModels(t, fx.root)
				body := strings.Replace(srdCoverageBody(srdProfile, servedX),
					fmt.Sprintf(`"v":%d`, modelCoverageVersion), `"v":999`, 1)
				srdWriteCoverage(t, fx.root, srdProfile, body, time.Now())
			},
			want: srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "K5 row 9: coverage record reached no verdicts (empty)", env: srdGatewayEnv(),
			setup: srdGatewayWith(),
			want:  srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "K5 row 9: usable record with no haiku row (no-row)", env: srdGatewayEnv(),
			setup: srdGatewayWith(srdCovRow{class: "sonnet", model: srdGwHaiku, served: true}),
			want:  srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "K5 row 9: unvalidated profile name from the override marker", env: srdGatewayEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				srdWriteGatewayModels(t, fx.root)
				srdWriteCoverage(t, fx.root, "ghost", srdCoverageBody("ghost", servedX), time.Now())
				if err := os.MkdirAll(filepath.Join(fx.workDir, ".runtime"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fx.workDir, ".runtime", "model_override"), []byte("ghost\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "R-1: record served for another Haiku id than the session sends (other-id)", env: srdGatewayEnv(),
			setup: srdGatewayWith(srdCovRow{class: "haiku", model: srdGwOther, served: true}),
			want:  srdWithheld, reason: routeWithheldCoverageUnknown, to: srdGwHaiku},
		{name: "model member absent: set to haiku and recorded", env: srdDirectEnv(),
			input: map[string]any{"model": nil}, want: srdLive, to: srdHaiku},
		{name: "model member already haiku: untouched, not recorded", env: srdDirectEnv(),
			input: map[string]any{"model": "haiku"}, want: srdSilent},
		{name: "model member another value: overwritten to haiku and recorded", env: srdDirectEnv(),
			input: map[string]any{"model": "opus"}, want: srdLive, to: srdHaiku},
		{name: "fail-closed: switch on but startup.json does not parse", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				if err := os.WriteFile(config.StartupConfigPath(fx.root), []byte(`{"tokenomics":{"subagent_route":"on",`), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: srdSilent},
		{name: "switch off", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) { srdArmRoute(t, fx.root, "off") },
			want:  srdSilent},
		{name: "tool Task is never examined", env: srdDirectEnv(), tool: "Task", want: srdSilent},
		{name: "a step models.json does not opt in", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) { writeStepLabel(fx.workDir, "srd-other-step") },
			want:  srdSilent},
		{name: "no step primed", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) { writeStepLabel(fx.workDir, "") },
			want:  srdSilent},
		{name: "the step opted in for another agent only", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				srdWriteModels(t, fx.root, `{"models":{},"haiku_subagent_steps":{"otheragent":["`+srdStep+`"]}}`)
			},
			want: srdSilent},
		{name: "models.json does not load", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				if err := os.WriteFile(config.ModelsConfigPath(fx.root), []byte(`{"models":`), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			want: srdSilent},
		{name: "a malformed opt-in for another agent does not stop this agent's route", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				srdWriteRawModels(t, fx.root, `{"models":{},"haiku_subagent_steps":{"`+srdAgent+`":["`+srdStep+`"],"otheragent":["x","x"]}}`)
			},
			want: srdLive, to: srdHaiku},
		{name: "this agent's own repeated opt-in still routes its step", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) {
				srdWriteRawModels(t, fx.root, `{"models":{},"haiku_subagent_steps":{"`+srdAgent+`":["`+srdStep+`","`+srdStep+`"]}}`)
			},
			want: srdLive, to: srdHaiku},
		{name: "an agent with no formula in agents.json still routes its primed step", env: srdDirectEnv(),
			setup: func(t *testing.T, fx srdFixture) { srdWriteAgents(t, fx.root, "") },
			want:  srdLive, to: srdHaiku},
		{name: "a typed sub-agent from an opted-in step routes", env: srdDirectEnv(),
			input: map[string]any{"subagent_type": "Explore"}, want: srdLive, to: srdHaiku},
		{name: "a launch with no subagent_type from an opted-in step routes", env: srdDirectEnv(),
			input: map[string]any{"subagent_type": nil}, want: srdLive, to: srdHaiku},
		{name: "the description plays no part", env: srdDirectEnv(),
			input: map[string]any{"description": "Score finding 1"}, want: srdLive, to: srdHaiku},
	}
}

// srdRunRow builds a fresh armed fixture, applies the row and returns the decision's output.
func srdRunRow(t *testing.T, i int, row srdRow) (fx srdFixture, out []byte, id, input string) {
	t.Helper()
	srdSetEnv(t, row.env)
	fx = srdNewFixture(t, srdFormula)
	srdArmRoute(t, fx.root, "on")
	if row.setup != nil {
		row.setup(t, fx)
	}
	tool := row.tool
	if tool == "" {
		tool = "Agent"
	}
	id = fmt.Sprintf("toolu_SRD_row%02d", i)
	input = srdToolInput(t, srdDesc, row.input)
	out = srdDecide(t, fx, tool, id, input)
	return fx, out, id, input
}

func srdCheckRow(t *testing.T, fx srdFixture, row srdRow, out []byte, id, input string) {
	t.Helper()
	recs := srdRouteRecords(t, fx.root, fx.agent)
	switch row.want {
	case srdSilent:
		if len(out) != 0 {
			t.Errorf("want zero bytes, got:\n%s", out)
		}
		if all := dispatchInterventionRecords(t, fx.root, fx.agent); len(all) != 0 {
			t.Errorf("want no record, got %d: %+v", len(all), all)
		}
	case srdWithheld:
		if len(out) != 0 {
			t.Errorf("a withheld launch must print zero bytes, got:\n%s", out)
		}
		if len(recs) != 1 {
			t.Fatalf("want exactly 1 dispatch/observe record withheld %q, got %d: %+v", row.reason, len(recs), recs)
		}
		srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionObserve, withheld: row.reason,
			step: srdStep, toolUseID: id, from: row.env.model, to: row.to})
	case srdLive:
		srdAssertRewrite(t, out, input)
		if len(recs) != 1 {
			t.Fatalf("want exactly 1 dispatch/route_model record, got %d: %+v", len(recs), recs)
		}
		srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionRouteModel,
			step: srdStep, toolUseID: id, from: row.env.model, to: row.to})
	}
}

func TestSubagentRouteDecide_DecisionTable(t *testing.T) {
	for i, row := range srdDecisionRows() {
		t.Run(row.name, func(t *testing.T) {
			fx, out, id, input := srdRunRow(t, i, row)
			srdCheckRow(t, fx, row, out, id, input)
		})
	}
}

func TestSubagentRouteDecide_ModeReadPerCall(t *testing.T) {
	srdSetEnv(t, srdDirectEnv())
	fx := srdNewFixture(t, srdFormula)
	input := srdToolInput(t, srdDesc, nil)

	srdArmRoute(t, fx.root, "off")
	if out := srdDecide(t, fx, "Agent", "toolu_SRD_mode1", input); len(out) != 0 {
		t.Errorf("call 1 (switch off) printed:\n%s", out)
	}
	if recs := dispatchInterventionRecords(t, fx.root, fx.agent); len(recs) != 0 {
		t.Errorf("call 1 (switch off) wrote %d records, want 0", len(recs))
	}

	srdArmRoute(t, fx.root, "on")
	out := srdDecide(t, fx, "Agent", "toolu_SRD_mode2", input)
	srdAssertRewrite(t, out, input)
	recs := srdRouteRecords(t, fx.root, fx.agent)
	if len(recs) != 1 {
		t.Fatalf("call 2 (switch flipped on) wrote %d route records, want 1; the mode must be read per call", len(recs))
	}
	srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionRouteModel, step: srdStep,
		toolUseID: "toolu_SRD_mode2", from: srdMain, to: srdHaiku})

	srdArmRoute(t, fx.root, "off")
	if out := srdDecide(t, fx, "Agent", "toolu_SRD_mode3", input); len(out) != 0 {
		t.Errorf("call 3 (switch flipped back off) printed:\n%s", out)
	}
	if err := os.WriteFile(tokenomicsGateFile(fx.root), []byte("off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.StartupConfigPath(fx.root),
		[]byte(`{"tokenomics":{"enabled":"on","subagent_route":"on"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := srdDecide(t, fx, "Agent", "toolu_SRD_mode4", input); len(out) != 0 {
		t.Errorf("call 4 (switch on, umbrella toggle off) printed:\n%s", out)
	}
	if recs := srdRouteRecords(t, fx.root, fx.agent); len(recs) != 1 {
		t.Errorf("after calls 3 and 4 there are %d route records, want still 1", len(recs))
	}
}

var srdAllowedMembers = map[string]bool{"model": true}

func srdIsMembersMapType(e ast.Expr) bool {
	m, ok := e.(*ast.MapType)
	if !ok {
		return false
	}
	if k, ok := m.Key.(*ast.Ident); !ok || k.Name != "string" {
		return false
	}
	sel, ok := m.Value.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "json" && sel.Sel.Name == "RawMessage"
}

func srdMentionsMembersMap(n ast.Node) bool {
	found := false
	ast.Inspect(n, func(x ast.Node) bool {
		if e, ok := x.(ast.Expr); ok && srdIsMembersMapType(e) {
			found = true
		}
		return !found
	})
	return found
}

// srdResultIsMembersMap lists, per result position, whether a package function returns the map.
func srdResultIsMembersMap(fd *ast.FuncDecl) []bool {
	var out []bool
	if fd == nil || fd.Type.Results == nil {
		return nil
	}
	for _, f := range fd.Type.Results.List {
		n := len(f.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			out = append(out, srdIsMembersMapType(f.Type))
		}
	}
	return out
}

func srdIsJSONCall(call *ast.CallExpr, name string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "json" && sel.Sel.Name == name
}

func srdUnquote(lit *ast.BasicLit) (string, bool) {
	if lit == nil || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// srdScope is subagentRouteDecide plus every package function it reaches through calls that handles
// a map[string]json.RawMessage: the member-decode helper(s). A callee that never touches the map
// (hookedFormulaName, the coverage reader) is outside the members rule by construction.
type srdScope struct {
	funcs    map[string]*ast.FuncDecl
	types    map[string]ast.Expr
	decide   *ast.FuncDecl
	file     *ast.File
	members  []*ast.FuncDecl
	fset     *token.FileSet
	findings []string
}

func srdNewScope(fset *token.FileSet, files []*ast.File) *srdScope {
	s := &srdScope{funcs: map[string]*ast.FuncDecl{}, types: map[string]ast.Expr{}, fset: fset}
	for _, f := range files {
		for _, d := range f.Decls {
			switch x := d.(type) {
			case *ast.FuncDecl:
				if x.Recv == nil {
					s.funcs[x.Name.Name] = x
					if x.Name.Name == "subagentRouteDecide" {
						s.decide, s.file = x, f
					}
				}
			case *ast.GenDecl:
				for _, sp := range x.Specs {
					if ts, ok := sp.(*ast.TypeSpec); ok {
						s.types[ts.Name.Name] = ts.Type
					}
				}
			}
		}
	}
	if s.decide == nil {
		return s
	}
	s.members = []*ast.FuncDecl{s.decide}
	seen := map[string]bool{s.decide.Name.Name: true}
	for i := 0; i < len(s.members); i++ {
		if s.members[i].Body == nil {
			continue
		}
		ast.Inspect(s.members[i].Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok || seen[id.Name] {
				return true
			}
			if fd := s.funcs[id.Name]; fd != nil && srdMentionsMembersMap(fd) {
				seen[id.Name] = true
				s.members = append(s.members, fd)
			}
			return true
		})
	}
	return s
}

func (s *srdScope) addf(pos token.Pos, key, format string, args ...any) {
	s.findings = append(s.findings, fmt.Sprintf("%s: %s: %s", key, s.fset.Position(pos), fmt.Sprintf(format, args...)))
}

type srdFuncFacts struct {
	maps      map[string]bool
	values    map[string]bool
	localType map[string]ast.Expr
	varType   map[string]ast.Expr
}

func (s *srdScope) facts(fd *ast.FuncDecl) srdFuncFacts {
	ff := srdFuncFacts{maps: map[string]bool{}, values: map[string]bool{}, localType: map[string]ast.Expr{}, varType: map[string]ast.Expr{}}
	fields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			for _, n := range f.Names {
				if srdIsMembersMapType(f.Type) {
					ff.maps[n.Name] = true
				}
				ff.varType[n.Name] = f.Type
			}
		}
	}
	fields(fd.Type.Params)
	fields(fd.Type.Results)
	produces := func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.CompositeLit:
			return srdIsMembersMapType(x.Type)
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "make" && len(x.Args) > 0 {
				return srdIsMembersMapType(x.Args[0])
			}
		}
		return false
	}
	isMemberIndex := func(e ast.Expr) bool {
		ix, ok := e.(*ast.IndexExpr)
		if !ok {
			return false
		}
		id, ok := ix.X.(*ast.Ident)
		return ok && ff.maps[id.Name]
	}
	// Two passes so a map declared after its first textual use in a closure is still known.
	for pass := 0; pass < 2; pass++ {
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.TypeSpec:
				ff.localType[x.Name.Name] = x.Type
			case *ast.ValueSpec:
				for i, name := range x.Names {
					if x.Type != nil {
						ff.varType[name.Name] = x.Type
						if srdIsMembersMapType(x.Type) {
							ff.maps[name.Name] = true
						}
					}
					if i < len(x.Values) {
						if produces(x.Values[i]) {
							ff.maps[name.Name] = true
						}
						if isMemberIndex(x.Values[i]) {
							ff.values[name.Name] = true
						}
					}
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for i, r := range x.Rhs {
						id, ok := x.Lhs[i].(*ast.Ident)
						if !ok {
							continue
						}
						if produces(r) {
							ff.maps[id.Name] = true
						}
						if isMemberIndex(r) {
							ff.values[id.Name] = true
						}
						if cl, ok := r.(*ast.CompositeLit); ok && cl.Type != nil {
							ff.varType[id.Name] = cl.Type
						}
					}
				} else if len(x.Rhs) == 1 {
					if isMemberIndex(x.Rhs[0]) {
						if id, ok := x.Lhs[0].(*ast.Ident); ok {
							ff.values[id.Name] = true
						}
					}
					if call, ok := x.Rhs[0].(*ast.CallExpr); ok {
						if fid, ok := call.Fun.(*ast.Ident); ok {
							for i, isMap := range srdResultIsMembersMap(s.funcs[fid.Name]) {
								if !isMap || i >= len(x.Lhs) {
									continue
								}
								if id, ok := x.Lhs[i].(*ast.Ident); ok {
									ff.maps[id.Name] = true
								}
							}
						}
					}
				}
			}
			return true
		})
	}
	return ff
}

func (s *srdScope) resolveType(e ast.Expr, ff srdFuncFacts) ast.Expr {
	for i := 0; i < 4; i++ {
		id, ok := e.(*ast.Ident)
		if !ok {
			return e
		}
		if t, ok := ff.localType[id.Name]; ok {
			e = t
			continue
		}
		if t, ok := s.types[id.Name]; ok {
			e = t
			continue
		}
		return e
	}
	return e
}

// srdIsEnvelope is a struct whose every field is the tool_input member held raw: the only shape that
// lifts tool_input out of the payload without decoding any other member.
func (s *srdScope) isEnvelope(e ast.Expr, ff srdFuncFacts) bool {
	st, ok := s.resolveType(e, ff).(*ast.StructType)
	if !ok || st.Fields == nil || len(st.Fields.List) == 0 {
		return false
	}
	for _, f := range st.Fields.List {
		tag, ok := srdUnquote(f.Tag)
		if !ok {
			return false
		}
		name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		if name != "tool_input" {
			return false
		}
		sel, ok := f.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "RawMessage" {
			return false
		}
	}
	return true
}

func (s *srdScope) target(dst ast.Expr, ff srdFuncFacts) string {
	u, ok := dst.(*ast.UnaryExpr)
	if !ok || u.Op != token.AND {
		return ""
	}
	switch x := u.X.(type) {
	case *ast.Ident:
		if ff.maps[x.Name] {
			return "members"
		}
		if t, ok := ff.varType[x.Name]; ok && s.isEnvelope(t, ff) {
			return "envelope"
		}
	case *ast.CompositeLit:
		if s.isEnvelope(x.Type, ff) {
			return "envelope"
		}
	}
	return ""
}

func (s *srdScope) memberSource(src ast.Expr, ff srdFuncFacts) bool {
	switch x := src.(type) {
	case *ast.IndexExpr:
		id, ok := x.X.(*ast.Ident)
		if !ok || !ff.maps[id.Name] {
			return false
		}
		key, ok := srdUnquote(srdAsLit(x.Index))
		return ok && srdAllowedMembers[key]
	case *ast.Ident:
		return ff.values[x.Name]
	}
	return false
}

func srdAsLit(e ast.Expr) *ast.BasicLit {
	lit, _ := e.(*ast.BasicLit)
	return lit
}

func (s *srdScope) promptScan(n ast.Node) {
	ast.Inspect(n, func(x ast.Node) bool {
		switch v := x.(type) {
		case *ast.Field:
			if tag, ok := srdUnquote(v.Tag); ok {
				name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
				if name == "prompt" {
					s.addf(v.Pos(), "prompt-literal", "a struct tag decodes the prompt member")
				}
			}
		case *ast.BasicLit:
			if str, ok := srdUnquote(v); ok && str == "prompt" {
				s.addf(v.Pos(), "prompt-literal", `a "prompt" literal`)
			}
		}
		return true
	})
}

// srdMembersFindings is the structural walk over the decision: the members map is indexed only by
// the "model" literal, never ranged over, no "prompt" literal appears, and json.Unmarshal (or a
// Decoder) targets only tool_input -> the map and then the model member.
func srdMembersFindings(fset *token.FileSet, files []*ast.File) []string {
	s := srdNewScope(fset, files)
	if s.decide == nil {
		return []string{"decide-missing: no func subagentRouteDecide in the package"}
	}
	decodesMembers := false
	sawMap := false
	for _, fd := range s.members {
		if fd.Body == nil {
			continue
		}
		ff := s.facts(fd)
		if len(ff.maps) > 0 {
			sawMap = true
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.IndexExpr:
				id, ok := x.X.(*ast.Ident)
				if !ok || !ff.maps[id.Name] {
					return true
				}
				key, ok := srdUnquote(srdAsLit(x.Index))
				if !ok || !srdAllowedMembers[key] {
					s.addf(x.Pos(), "members-index", "%s indexes the members map %q by something other than "+
						`"model"`, fd.Name.Name, id.Name)
				}
			case *ast.RangeStmt:
				if id, ok := x.X.(*ast.Ident); ok && ff.maps[id.Name] {
					s.addf(x.Pos(), "members-range", "%s ranges over the members map %q", fd.Name.Name, id.Name)
				}
			case *ast.CallExpr:
				var src, dst ast.Expr
				switch {
				case srdIsJSONCall(x, "Unmarshal") && len(x.Args) == 2:
					src, dst = x.Args[0], x.Args[1]
				case len(x.Args) == 1:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Decode" {
						dst = x.Args[0]
					} else {
						return true
					}
				default:
					return true
				}
				kind := s.target(dst, ff)
				if kind == "members" {
					decodesMembers = true
				}
				if kind == "" && (src == nil || !s.memberSource(src, ff)) {
					s.addf(x.Pos(), "unmarshal-target", "%s decodes into a target other than tool_input -> the "+
						"members map or the model member", fd.Name.Name)
				}
			}
			return true
		})
		s.promptScan(fd)
	}
	if s.file != nil {
		inScope := map[*ast.FuncDecl]bool{}
		for _, fd := range s.members {
			inScope[fd] = true
		}
		for _, d := range s.file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && inScope[fd] {
				continue
			}
			s.promptScan(d)
		}
	}
	if !sawMap {
		s.addf(s.decide.Pos(), "members-map", "neither subagentRouteDecide nor a helper it calls holds tool_input "+
			"as a map[string]json.RawMessage")
	}
	if !decodesMembers {
		s.addf(s.decide.Pos(), "members-decode", "tool_input is never decoded into the members map")
	}
	return s.findings
}

const srdSynthGood = `package cmd

import (
	"encoding/json"
	"io"
)

func subagentRouteDecide(out io.Writer, raw []byte) {
	var envelope struct {
		ToolInput json.RawMessage ` + "`json:\"tool_input\"`" + `
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(envelope.ToolInput, &members) != nil {
		return
	}
	var model string
	if v, ok := members["model"]; ok {
		_ = json.Unmarshal(v, &model)
	}
	_ = srdSynthOther(raw)
	//EXTRA
	members["model"] = json.RawMessage(` + "`\"haiku\"`" + `)
	_ = json.NewEncoder(out).Encode(members)
}

func srdSynthOther(b []byte) string {
	var rec struct{ A string }
	_ = json.Unmarshal(b, &rec)
	return rec.A
}
`

const srdSynthHelper = `package cmd

import (
	"encoding/json"
	"io"
)

type launchEnvelope struct {
	ToolInput json.RawMessage ` + "`json:\"tool_input\"`" + `
}

func subagentRouteDecide(out io.Writer, raw []byte) {
	members, model, ok := decodeLaunchMembers(raw)
	if !ok || model == "haiku" {
		return
	}
	members["model"] = json.RawMessage(` + "`\"haiku\"`" + `)
	_ = json.NewEncoder(out).Encode(members)
}

func decodeLaunchMembers(raw []byte) (map[string]json.RawMessage, string, bool) {
	var env launchEnvelope
	var model string
	if json.Unmarshal(raw, &env) != nil {
		return nil, model, false
	}
	members := map[string]json.RawMessage{}
	if json.Unmarshal(env.ToolInput, &members) != nil {
		return nil, model, false
	}
	//EXTRA
	_ = json.Unmarshal(members["model"], &model)
	return members, model, true
}
`

func TestSubagentRouteDecide_StructuralWalk(t *testing.T) {
	t.Run("analyser self-test", func(t *testing.T) {
		extra := func(src, code string) string { return strings.Replace(src, "//EXTRA", code, 1) }
		cases := []struct {
			name string
			src  string
			want []string
		}{
			{"the specified shape passes", srdSynthGood, nil},
			{"a member-decode helper shape passes", srdSynthHelper, nil},
			{"a range over the members map", extra(srdSynthGood, "for k := range members { _ = k }"), []string{"members-range"}},
			{"an index by a variable key", extra(srdSynthGood, `key := "model"; _ = members[key]`), []string{"members-index"}},
			{"a member other than model read", extra(srdSynthGood, `_ = members["description"]`), []string{"members-index"}},
			{"the prompt member read", extra(srdSynthGood, `_ = members["prompt"]`), []string{"members-index", "prompt-literal"}},
			{"tool_input decoded straight into a struct", extra(srdSynthGood, "_ = json.Unmarshal(envelope.ToolInput, &s)"),
				[]string{"unmarshal-target"}},
			{"an envelope that also lifts the prompt",
				strings.Replace(srdSynthGood, "ToolInput json.RawMessage `json:\"tool_input\"`",
					"ToolInput json.RawMessage `json:\"tool_input\"`\n\t\tPrompt string `json:\"prompt\"`", 1),
				[]string{"unmarshal-target", "prompt-literal"}},
			{"a decoder into a struct", extra(srdSynthGood, "_ = json.NewDecoder(nil).Decode(&s)"), []string{"unmarshal-target"}},
			{"the helper ranges over the map", extra(srdSynthHelper, "for range members {}"), []string{"members-range"}},
			{"no members map at all", "package cmd\n\nimport \"io\"\n\nfunc subagentRouteDecide(out io.Writer, raw []byte) {}\n",
				[]string{"members-map", "members-decode"}},
			{"no decision at all", "package cmd\n\nfunc other() {}\n", []string{"decide-missing"}},
		}
		for _, tc := range cases {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "synthetic.go", tc.src, 0)
			if err != nil {
				t.Fatalf("%s: parse synthetic source: %v\n%s", tc.name, err, tc.src)
			}
			got := srdMembersFindings(fset, []*ast.File{f})
			if tc.want == nil {
				if len(got) != 0 {
					t.Errorf("%s: analyser flagged a correct shape:\n  %s", tc.name, strings.Join(got, "\n  "))
				}
				continue
			}
			for _, key := range tc.want {
				found := false
				for _, g := range got {
					if strings.HasPrefix(g, key+":") {
						found = true
					}
				}
				if !found {
					t.Errorf("%s: analyser did not flag %s; findings:\n  %s", tc.name, key, strings.Join(got, "\n  "))
				}
			}
		}
	})

	t.Run("the package", func(t *testing.T) {
		dir := filepath.Join(findModuleRoot(t), "internal", "cmd")
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		var files []*ast.File
		for _, p := range paths {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", p, err)
			}
			files = append(files, f)
		}
		if len(files) == 0 {
			t.Fatalf("no non-test Go files under %s; the scan is broken", dir)
		}
		for _, finding := range srdMembersFindings(fset, files) {
			t.Error(finding)
		}
	})
}

func TestSubagentRouteDecide_MembersRoundTrip(t *testing.T) {
	srdSetEnv(t, srdDirectEnv())
	fx := srdNewFixture(t, srdFormula)
	srdArmRoute(t, fx.root, "on")

	t.Run("unknown, null and non-string members survive member for member", func(t *testing.T) {
		input := `{"description":"` + srdDesc + `","prompt":"line one\nline two <b>&amp;</b>   \"quoted\"",` +
			`"subagent_type":"general-purpose","run_in_background":true,"x_null":null,"x_num":-12.50e3,` +
			`"x_obj":{"nested":[1,"two",null,{"k":false}]},"x_arr":[],"x_str":"a\\b<c>&d"}`
		if !json.Valid([]byte(input)) {
			t.Fatalf("fixture tool_input is not valid JSON:\n%s", input)
		}
		out := srdDecide(t, fx, "Agent", "toolu_SRD_rt", input)
		got := srdAssertRewrite(t, out, input)
		if got != nil && !bytes.Equal(got["run_in_background"], []byte("true")) {
			t.Errorf("run_in_background = %s, want the received bytes true", got["run_in_background"])
		}
		recs := srdRouteRecords(t, fx.root, fx.agent)
		if len(recs) != 1 {
			t.Fatalf("want 1 route_model record, got %d", len(recs))
		}
		srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionRouteModel, step: srdStep,
			toolUseID: "toolu_SRD_rt", from: srdMain, to: srdHaiku})
	})

	// DX-8: json.Unmarshal("null", &s) succeeds silently, so a model member whose first byte is not
	// '"' must stop the decision rather than read as the empty string.
	for i, tc := range []struct{ name, input string }{
		{"model null", `{"description":"` + srdDesc + `","prompt":"p","subagent_type":"general-purpose","model":null}`},
		{"model an object", `{"description":"` + srdDesc + `","prompt":"p","model":{"id":"opus"}}`},
		{"model a number", `{"description":"` + srdDesc + `","prompt":"p","model":7}`},
		{"tool_input not an object", `["` + srdDesc + `"]`},
	} {
		t.Run("not a JSON string: "+tc.name, func(t *testing.T) {
			before := len(dispatchInterventionRecords(t, fx.root, fx.agent))
			out := srdDecide(t, fx, "Agent", fmt.Sprintf("toolu_SRD_ns%d", i), tc.input)
			if len(out) != 0 {
				t.Errorf("want zero bytes, got:\n%s", out)
			}
			if after := len(dispatchInterventionRecords(t, fx.root, fx.agent)); after != before {
				t.Errorf("want no record, got %d new", after-before)
			}
		})
	}
}

func TestSubagentRouteDecide_NoPermissionDecision(t *testing.T) {
	printed := 0
	for i, row := range srdDecisionRows() {
		t.Run(row.name, func(t *testing.T) {
			_, out, _, _ := srdRunRow(t, i, row)
			if len(out) > 0 {
				printed++
			}
			if bytes.Contains(out, []byte("permissionDecision")) {
				t.Errorf("output carries permissionDecision:\n%s", out)
			}
		})
	}
	if printed == 0 {
		t.Errorf("no decision-table row printed anything, so the absence of permissionDecision proves nothing; " +
			"the live rows must print a rewrite")
	}
}

func TestSubagentRouteDecide_ForcedPanic(t *testing.T) {
	cases := []struct {
		stage   routeStage
		records func(t *testing.T, recs []telemetry.StepEvent, id string)
	}{
		{routeStageBeforeOptIn, func(t *testing.T, recs []telemetry.StepEvent, _ string) {
			if len(recs) != 0 {
				t.Errorf("a panic before the opt-in is known must record nothing; got %d: %+v", len(recs), recs)
			}
		}},
		{routeStageAfterOptIn, func(t *testing.T, recs []telemetry.StepEvent, id string) {
			if len(recs) != 1 {
				t.Fatalf("a panic after the opt-in is known must write exactly one not-examined record; got %d: %+v", len(recs), recs)
			}
			srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionObserve,
				withheld: routeWithheldNotExamined, step: srdStep, toolUseID: id})
		}},
		{routeStageAfterRecord, func(t *testing.T, recs []telemetry.StepEvent, id string) {
			if len(recs) != 1 {
				t.Fatalf("a panic after the route_model record must record nothing more; got %d: %+v", len(recs), recs)
			}
			srdAssertRecord(t, recs[0], srdWantRecord{action: telemetry.ActionRouteModel, step: srdStep,
				toolUseID: id, from: srdMain, to: srdHaiku})
		}},
	}
	for _, tc := range cases {
		t.Run(string(tc.stage), func(t *testing.T) {
			srdSetEnv(t, srdDirectEnv())
			fx := srdNewFixture(t, srdFormula)
			srdArmRoute(t, fx.root, "on")

			reached := false
			orig := subagentRouteCheckpoint
			subagentRouteCheckpoint = func(s routeStage) {
				if s == tc.stage {
					reached = true
					panic("srd: forced panic at " + string(s))
				}
			}
			t.Cleanup(func() { subagentRouteCheckpoint = orig })

			id := "toolu_SRD_panic_" + strings.ReplaceAll(string(tc.stage), "-", "_")
			var out []byte
			escaped := func() (r any) {
				defer func() { r = recover() }()
				out = srdDecide(t, fx, "Agent", id, srdToolInput(t, srdDesc, nil))
				return nil
			}()
			if escaped != nil {
				t.Fatalf("the panic escaped subagentRouteDecide (%v); a hook panic exits 2, which the host reads as "+
					"a blocking error", escaped)
			}
			if !reached {
				t.Errorf("subagentRouteCheckpoint(%q) was never called on a live launch; the forced panic tested nothing", tc.stage)
			}
			if len(out) != 0 {
				t.Errorf("a recovered panic must print zero bytes, got:\n%s", out)
			}
			tc.records(t, srdRouteRecords(t, fx.root, fx.agent), id)
		})
	}
}

func TestSubagentRouteDecide_RecordFirst(t *testing.T) {
	srdSetEnv(t, srdDirectEnv())
	input := srdToolInput(t, srdDesc, nil)

	t.Run("control: the same launch with a writable record store is rewritten", func(t *testing.T) {
		fx := srdNewFixture(t, srdFormula)
		srdArmRoute(t, fx.root, "on")
		srdAssertRewrite(t, srdDecide(t, fx, "Agent", "toolu_SRD_rf_ok", input), input)
	})

	t.Run("an unrecordable route_model withholds the rewrite", func(t *testing.T) {
		fx := srdNewFixture(t, srdFormula)
		srdArmRoute(t, fx.root, "on")
		if err := os.MkdirAll(filepath.Dir(config.TelemetryDir(fx.root)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config.TelemetryDir(fx.root), []byte("x"), 0o644); err != nil {
			t.Fatalf("poison telemetry dir: %v", err)
		}
		if out := srdDecide(t, fx, "Agent", "toolu_SRD_rf_bad", input); len(out) != 0 {
			t.Errorf("a launch whose route_model record could not be written was still rewritten:\n%s", out)
		}
	})
}

func srdTempFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// srdPayloadOfSize is a launch payload exactly size bytes long.
func srdPayloadOfSize(t *testing.T, size int) []byte {
	t.Helper()
	prefix := `{"tool_name":"Agent","cwd":"/srd/cwd","tool_use_id":"toolu_SRD_bound","tool_input":{"description":"d","prompt":"`
	suffix := `"}}`
	pad := size - len(prefix) - len(suffix)
	if pad < 0 {
		t.Fatalf("size %d is below the fixed payload frame", size)
	}
	b := []byte(prefix + strings.Repeat("x", pad) + suffix)
	if !json.Valid(b) || len(b) != size {
		t.Fatalf("payload of size %d is malformed (len %d)", size, len(b))
	}
	return b
}

func TestSubagentRouteReadLaunchPayload_Bound(t *testing.T) {
	wantGate := dispatchAdmitPayload{ToolName: "Agent", Cwd: "/srd/cwd", ToolUseID: "toolu_SRD_bound"}
	type tc struct {
		name         string
		value        []byte
		trailing     string
		wantComplete bool
	}
	small := srdPayloadOfSize(t, 512)
	cases := []tc{
		{"well below, with trailing bytes after the value", small, "\n{\"next\":1}\n", true},
		{"one byte below the bound", srdPayloadOfSize(t, subagentLaunchPayloadLimit-1), "", true},
		{"at the bound", srdPayloadOfSize(t, subagentLaunchPayloadLimit), "", true},
		{"one byte over the bound", srdPayloadOfSize(t, subagentLaunchPayloadLimit+1), "", false},
		{"twice the bound", srdPayloadOfSize(t, 2*subagentLaunchPayloadLimit), "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := srdTempFile(t, append(append([]byte(nil), c.value...), c.trailing...))
			p, raw, complete, ok := readLaunchPayload(f)
			if !ok {
				t.Fatalf("readLaunchPayload ok = false on a valid %d-byte payload", len(c.value))
			}
			if p != wantGate {
				t.Errorf("gate payload = %+v, want %+v (the gate's p is decoded whole at any size)", p, wantGate)
			}
			if complete != c.wantComplete {
				t.Errorf("complete = %v, want %v for a %d-byte value against a %d-byte bound",
					complete, c.wantComplete, len(c.value), subagentLaunchPayloadLimit)
			}
			if c.wantComplete {
				if !bytes.Equal(raw, c.value) {
					t.Errorf("raw is %d bytes, want exactly the %d decoded bytes and none of the trailing ones",
						len(raw), len(c.value))
				}
			} else if raw != nil {
				t.Errorf("raw is %d bytes over the bound, want nil: a prefix is not an observation", len(raw))
			}
		})
	}

	refused := []struct {
		name string
		file func(t *testing.T) *os.File
	}{
		{"a character device (the ModeCharDevice guard)", func(t *testing.T) *os.File {
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			return f
		}},
		{"a Stat error", func(t *testing.T) *os.File {
			f := srdTempFile(t, small)
			_ = f.Close()
			return f
		}},
		{"a payload that does not decode", func(t *testing.T) *os.File { return srdTempFile(t, []byte("{not json")) }},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			p, raw, complete, ok := readLaunchPayload(c.file(t))
			if ok || complete || raw != nil || p != (dispatchAdmitPayload{}) {
				t.Errorf("readLaunchPayload = (%+v, %d bytes, complete=%v, ok=%v), want the zero value and ok=false",
					p, len(raw), complete, ok)
			}
		})
	}
}
