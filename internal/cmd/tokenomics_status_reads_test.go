package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// TestTokenomicsStatusReadsRealFigures pins the two readers #668 K10 wired under `af tokenomics
// status` — learned coverage and the intervention tail. Both replaced hardcoded zeroes, and the
// comment above them now claims the zeroes are MEASURED. Nothing else in the tree ever seeds a
// digest or an intervention record and then asks status about it, so without this the whole surface
// reverts to its placeholders with the suite green — and the claim that it is measured would be the
// falsehood the contract section exists to make impossible.
//
// The four properties below are the ones a reversion breaks, in the order they would break: the
// count is real, the empty case is honest about WHY, the tail is sorted ACROSS agents before it is
// truncated, and it keeps the newest firings rather than the oldest.
func TestTokenomicsStatusReadsRealFigures(t *testing.T) {
	const formula = "offpath"

	statusJSON := func(t *testing.T) tokenomicsStatusJSON {
		t.Helper()
		enableTokenomicsJSON(t)
		out, err := runTokenomicsArgs(t)
		if err != nil {
			t.Fatalf("tokenomics --json: %v", err)
		}
		var dto tokenomicsStatusJSON
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &dto); err != nil {
			t.Fatalf("unmarshal %q: %v", out, err)
		}
		return dto
	}

	// Written through the SHIPPED writer, so the fixture cannot describe a digest the factory would
	// never produce — the same rule TestBandReport's seeder follows.
	seedDigest := func(t *testing.T, root string, keys ...tokenomics.DigestKey) {
		t.Helper()
		d := tokenomics.NewDigest()
		for i, k := range keys {
			d.Put(k, tokenomics.Aggregate{Runs: 3 + i, MedianPeakCtxTokens: int64(90_000 + i)})
		}
		dir := config.TelemetryDir(root)
		if err := os.MkdirAll(telemetry.LearnedDigestDir(dir), 0o755); err != nil {
			t.Fatalf("mkdir digest dir: %v", err)
		}
		if err := tokenomics.SaveDigest(telemetry.LearnedDigestPath(dir, formula), d); err != nil {
			t.Fatalf("SaveDigest: %v", err)
		}
	}

	seedIntervention := func(t *testing.T, root, agent, ts, mechanism, action, step string) {
		t.Helper()
		err := telemetry.AppendEvent(config.TelemetryDir(root), telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventIntervention,
			TS: ts, Agent: agent, Formula: formula, InstanceID: "af-668-1",
			StepID: step, Mechanism: mechanism, Action: action,
		})
		if err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}

	t.Run("learned coverage counts the aggregates the digest actually holds", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		seedDigest(t, root,
			tokenomics.DigestKey{Formula: formula, StepID: "s-1", Model: "lmstudio"},
			tokenomics.DigestKey{Formula: formula, StepID: "s-2", Model: "lmstudio"},
			tokenomics.DigestKey{Formula: formula, StepID: "s-2", Model: "claude-opus-5"},
		)

		dto := statusJSON(t)
		if dto.LearnedCoverage.Aggregates != 3 {
			t.Errorf("aggregates = %d, want 3. A hardcoded zero here reports a factory that has "+
				"learned three keys as one that has learned nothing, which is the collapse the "+
				"unavailable_because field exists to prevent", dto.LearnedCoverage.Aggregates)
		}
		if dto.LearnedCoverage.UnavailableBecause != "" {
			t.Errorf("unavailable_because = %q on a factory WITH learned data; the reason is carried "+
				"exactly when the count is zero", dto.LearnedCoverage.UnavailableBecause)
		}
	})

	t.Run("a cold start reports zero WITH a reason, not a bare zero", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)

		dto := statusJSON(t)
		if dto.LearnedCoverage.Aggregates != 0 {
			t.Errorf("aggregates = %d on a factory with no digest, want 0", dto.LearnedCoverage.Aggregates)
		}
		if dto.LearnedCoverage.UnavailableBecause == "" {
			t.Error("a zero with no reason reads as measured-and-empty, which is indistinguishable " +
				"from a factory that was never asked")
		}
		if dto.RecentInterventions.UnavailableBecause == "" {
			t.Error("the intervention tail is empty and says nothing about why")
		}
		if len(dto.RecentInterventions.Events) != 0 {
			t.Errorf("events = %v on a factory where nothing has fired", dto.RecentInterventions.Events)
		}
	})

	t.Run("the tail is the factory's newest firings, not the last agent's", func(t *testing.T) {
		// The roster walk visits one agent's whole log before the next's, so a tail taken off that
		// order is "the last agent's last firings". manager's records are all NEWER than supervisor's
		// and are seeded FIRST, so an unsorted truncation keeps supervisor's — every line wrong.
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		for _, s := range []struct{ agent, ts, mechanism, action, step string }{
			{"manager", "2026-08-31T09:00:06Z", "thrift", telemetry.ActionAdvise, "s-6"},
			{"manager", "2026-08-31T09:00:07Z", "dispatch", telemetry.ActionAdvise, "s-7"},
			{"manager", "2026-08-31T09:00:08Z", "budget", telemetry.ActionHandoff, "s-8"},
			{"supervisor", "2026-08-31T09:00:01Z", "effort", telemetry.ActionAdvise, "s-1"},
			{"supervisor", "2026-08-31T09:00:02Z", "effort", telemetry.ActionReduceEffort, "s-2"},
			{"supervisor", "2026-08-31T09:00:03Z", "thrift", telemetry.ActionAdvise, "s-3"},
			{"supervisor", "2026-08-31T09:00:04Z", "budget", telemetry.ActionAdvise, "s-4"},
		} {
			seedIntervention(t, root, s.agent, s.ts, s.mechanism, s.action, s.step)
		}

		got := statusJSON(t).RecentInterventions.Events
		want := []string{
			"2026-08-31T09:00:03Z supervisor thrift: advise [step s-3]",
			"2026-08-31T09:00:04Z supervisor budget: advise [step s-4]",
			"2026-08-31T09:00:06Z manager thrift: advise [step s-6]",
			"2026-08-31T09:00:07Z manager dispatch: advise [step s-7]",
			"2026-08-31T09:00:08Z manager budget: handoff [step s-8]",
		}
		if len(got) != tokenomicsInterventionTailLines {
			t.Fatalf("len(events) = %d, want %d — seven records were seeded and the tail is capped",
				len(got), tokenomicsInterventionTailLines)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("events[%d] = %q, want %q. Oldest-first across the WHOLE roster: an unsorted "+
					"tail keeps whichever agent the walk visited last, and a head-truncation keeps the "+
					"firings the operator has already seen", i, got[i], want[i])
			}
		}
	})

	t.Run("a record that is not an intervention is not a firing", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		// Mechanism is stamped on this step_end deliberately. It lives on the shared StepEvent, so a
		// record can carry one without being a firing — and a tail that keyed only on the field being
		// non-empty would report a closed step as an intervention the day any writer starts setting it.
		if err := telemetry.AppendEvent(config.TelemetryDir(root), telemetry.StepEvent{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
			TS: "2026-08-31T09:00:09Z", Agent: "manager", Formula: formula,
			InstanceID: "af-668-1", StepID: "s-9", Status: telemetry.StatusClosed,
			Mechanism: string(tokenomics.MechanismBudget),
		}); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
		seedIntervention(t, root, "manager", "2026-08-31T09:00:10Z", "thrift", telemetry.ActionAdvise, "")

		got := statusJSON(t).RecentInterventions.Events
		if len(got) != 1 {
			t.Fatalf("events = %v, want exactly the one intervention; a closed step is not a firing "+
				"and counting it would inflate every quiet factory's tail", got)
		}
		// No step suffix: the step id is genuinely absent, and printing "[step ]" would spell a fact
		// the record does not carry.
		if want := "2026-08-31T09:00:10Z manager thrift: advise"; got[0] != want {
			t.Errorf("events[0] = %q, want %q", got[0], want)
		}
	})

	t.Run("the human surface renders the same two figures", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		seedDigest(t, root, tokenomics.DigestKey{Formula: formula, StepID: "s-1", Model: "lmstudio"})
		seedIntervention(t, root, "manager", "2026-08-31T09:00:11Z", "thrift", telemetry.ActionAdvise, "s-1")

		out, err := runTokenomicsArgs(t)
		if err != nil {
			t.Fatalf("tokenomics status: %v", err)
		}
		if !strings.Contains(out, "learned coverage: 1 aggregates") {
			t.Errorf("status does not render the real coverage figure; got:\n%s", out)
		}
		if !strings.Contains(out, "2026-08-31T09:00:11Z manager thrift: advise [step s-1]") {
			t.Errorf("status does not render the intervention tail; got:\n%s", out)
		}
	})
}

// The #843 phase-1 status tests below share the srs* helpers. Every one of them is untagged
// because the integration build compiles this file too.

const (
	srsFormula      = "srs-formula"
	srsStep         = "srs-verify"
	srsMainModel    = "claude-opus-srs"
	srsHaiku        = "claude-haiku-srs-1"
	srsOtherHaiku   = "claude-haiku-other-srs"
	srsGatewayHaiku = "gw-haiku-srs"
	srsGatewayURL   = "http://127.0.0.1:4000"
	srsCheckedAt    = "2026-12-01T00:00:00Z"
)

// srsOptIn opts srsStep in for each agent through models.json, keeping everything else the file
// declares and its mtime, which coverage freshness is judged against.
func srsOptIn(t *testing.T, root string, agents ...string) {
	t.Helper()
	path := config.ModelsConfigPath(root)
	info, statErr := os.Stat(path)
	cfg, err := config.LoadModelsConfig(root)
	if err != nil {
		t.Fatalf("load models.json: %v", err)
	}
	cfg.HaikuSubagentSteps = map[string][]string{}
	for _, a := range agents {
		cfg.HaikuSubagentSteps[a] = []string{srsStep}
	}
	if err := config.SaveModelsConfig(path, cfg); err != nil {
		t.Fatalf("SaveModelsConfig: %v", err)
	}
	if statErr == nil {
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatalf("chtimes models.json: %v", err)
		}
	}
}

// srsNeutralModelEnv stops the agent session running the suite from leaking its own class keys into
// a surface that must answer from models.json alone.
func srsNeutralModelEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		t.Setenv(k, "")
	}
}

func srsWriteRoster(t *testing.T, root string, names ...string) {
	t.Helper()
	agents := map[string]any{}
	for _, n := range names {
		agents[n] = map[string]string{"type": "autonomous", "description": "srs route fixture", "formula": srsFormula}
		if err := os.MkdirAll(config.AgentDir(root, n), 0o755); err != nil {
			t.Fatalf("mkdir agent dir: %v", err)
		}
	}
	writeTestJSON(t, config.AgentsConfigPath(root), map[string]any{"agents": agents})
}

func srsRouteFactory(t *testing.T, block string, agents ...string) string {
	t.Helper()
	root := setupTestFactoryForPrime(t)
	t.Chdir(root)
	srsWriteRoster(t, root, agents...)
	lightTheChain(t, root)
	asOperator(t)
	writeStartupTokenomics(t, root, block)
	srsNeutralModelEnv(t)
	return root
}

// srsWriteToggleLog writes fixed provenance lines: `af tokenomics on` would stamp wall-clock now,
// and every window assertion below depends on where the last on sits.
func srsWriteToggleLog(t *testing.T, root string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(config.ConfigDir(root), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(tokenomicsGateLogFile(root), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write toggle log: %v", err)
	}
}

type srsRouteRecord struct {
	agent, ts, action, tuid, from, to, withheld, resolved, step string
	poolOnly                                                    bool
	noRouteFields                                               bool
}

func srsSeedRoute(t *testing.T, root string, r srsRouteRecord) {
	t.Helper()
	ev := telemetry.StepEvent{
		V: telemetry.SchemaVersion, Event: telemetry.EventIntervention,
		TS: r.ts, Agent: r.agent, Formula: srsFormula, InstanceID: "af-843-srs", StepID: r.step,
		Mechanism: string(tokenomics.MechanismDispatch), Action: r.action, Objective: telemetry.ObjectiveEfficiency,
	}
	switch {
	case r.poolOnly:
		pool := int64(200_000)
		ev.PoolTokens = &pool
		ev.Objective = telemetry.ObjectiveCapacity
	case r.noRouteFields:
		ev.Objective = telemetry.ObjectiveCapacity
	default:
		ev.StepLabel = srsStep
		ev.ToolUseID = r.tuid
		ev.RouteFromModel = r.from
		ev.RouteToModel = r.to
		ev.RouteWithheld = r.withheld
		ev.ResolvedModel = r.resolved
	}
	if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
}

// srsStatusDoc decodes `af tokenomics status --json` generically: the production DTO carries none
// of the route keys yet, and the package-level statusJSON decodes a mirror. --json is restored
// before returning so a human call in the same sub-test is not rerouted.
func srsStatusDoc(t *testing.T) map[string]any {
	t.Helper()
	if err := tokenomicsCmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set --json: %v", err)
	}
	out, err := runTokenomicsArgs(t)
	if resetErr := tokenomicsCmd.Flags().Set("json", "false"); resetErr != nil {
		t.Fatalf("restore --json: %v", resetErr)
	}
	if err != nil {
		t.Fatalf("tokenomics --json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	return doc
}

func srsStatusHuman(t *testing.T) string {
	t.Helper()
	out, err := runTokenomicsArgs(t, "status")
	if err != nil {
		t.Fatalf("af tokenomics status: %v", err)
	}
	return out
}

func srsLookup(v any, path ...string) (any, bool) {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[k]; !ok {
			return nil, false
		}
	}
	return v, true
}

func srsString(v any, path ...string) string {
	got, _ := srsLookup(v, path...)
	s, _ := got.(string)
	return s
}

func srsList(t *testing.T, doc map[string]any, path ...string) []any {
	t.Helper()
	got, ok := srsLookup(doc, path...)
	if !ok {
		t.Errorf("the payload has no %s key", strings.Join(path, "."))
		return nil
	}
	list, ok := got.([]any)
	if !ok {
		t.Errorf("%s = %v, want a list (never null)", strings.Join(path, "."), got)
	}
	return list
}

// srsLine returns the first line containing sub and its index, or -1.
func srsLine(out, sub string) (string, int) {
	for i, l := range strings.Split(out, "\n") {
		if strings.Contains(l, sub) {
			return l, i
		}
	}
	return "", -1
}

func srsEventByToolUseID(events []any, id string) map[string]any {
	for _, e := range events {
		if m, ok := e.(map[string]any); ok && m["tool_use_id"] == id {
			return m
		}
	}
	return nil
}

// TestTokenomicsStatus_SubagentRouteLedger pins K8's ledger: one reading of the log, a window that
// starts at the last on-interval, timestamps compared as times, and a join of each routed launch
// with its confirmation.
func TestTokenomicsStatus_SubagentRouteLedger(t *testing.T) {
	const (
		lastOn      = "2026-12-22T07:00:12Z"
		lastOnActor = "agent:manager"
	)
	toggles := []string{
		"2026-12-22T06:00:00Z operator cli on",
		"2026-12-22T06:30:00Z operator cli off",
		lastOn + " " + lastOnActor + " cli on",
		"2026-12-22T07:20:00Z operator cli on",
	}
	route := func(agent, ts, tuid, step string) srsRouteRecord {
		return srsRouteRecord{agent: agent, ts: ts, action: telemetry.ActionRouteModel, tuid: tuid,
			from: srsMainModel, to: srsHaiku, step: step}
	}
	confirm := func(agent, ts, tuid, resolved string) srsRouteRecord {
		return srsRouteRecord{agent: agent, ts: ts, action: telemetry.ActionObserve, tuid: tuid, resolved: resolved}
	}
	seedAll := func(t *testing.T, root string) {
		t.Helper()
		for _, r := range []srsRouteRecord{
			route("manager", "2026-12-22T06:10:00.000Z", "toolu_srs_early", "s-0"),
			route("supervisor", "2026-12-22T07:00:11.999Z", "toolu_srs_justbefore", "s-0"),
			route("manager", "2026-12-22T07:00:12.345Z", "toolu_srs_confirmed", "s-1"),
			confirm("manager", "2026-12-22T07:00:20.000Z", "toolu_srs_confirmed", srsHaiku),
			route("supervisor", "2026-12-22T07:05:00Z", "toolu_srs_unconfirmed", "s-2"),
			route("manager", "2026-12-22T07:10:00.000Z", "toolu_srs_otherid", "s-3"),
			confirm("manager", "2026-12-22T07:10:30.000Z", "toolu_srs_otherid", srsOtherHaiku),
			route("supervisor", "2026-12-22T07:15:00.000Z", "toolu_srs_samemodel", "s-4"),
			confirm("supervisor", "2026-12-22T07:15:30.000Z", "toolu_srs_samemodel", srsMainModel),
			{agent: "manager", ts: "2026-12-22T07:20:00.500Z", action: telemetry.ActionObserve, tuid: "toolu_srs_withheld",
				from: srsMainModel, to: srsGatewayHaiku, withheld: routeWithheldCoverageUnserved, step: "s-5"},
			{agent: "manager", ts: "2026-12-22T07:25:00.000Z", action: telemetry.ActionObserve, noRouteFields: true, step: "s-6"},
			{agent: "supervisor", ts: "2026-12-22T07:30:00.000Z", action: telemetry.ActionRefuse, poolOnly: true, step: "s-7"},
			route("supervisor", "2026-12-22T07:40:00.000Z", "toolu_srs_tie_b", "s-8"),
			route("manager", "2026-12-22T07:40:00.000Z", "toolu_srs_tie_a", "s-9"),
		} {
			srsSeedRoute(t, root, r)
		}
	}

	t.Run("the window opens at the last on-interval and keeps a same-second record", func(t *testing.T) {
		root := srsRouteFactory(t, `{"enabled":"on"}`, "manager", "supervisor")
		srsOptIn(t, root, "manager", "supervisor")
		srsWriteToggleLog(t, root, toggles...)
		seedAll(t, root)

		human := srsStatusHuman(t)
		header, _ := srsLine(human, "launch decisions")
		if !strings.HasPrefix(header, "launch decisions since "+lastOn+" (last on, by "+lastOnActor+")") {
			t.Errorf("the ledger header does not open at the first on of the last on-interval (a repeated "+
				"on must not move it) or does not name its actor: %q\n%s", header, human)
		}
		if !strings.Contains(header, "6 routed, 1 withheld, 1 refused") {
			t.Errorf("the ledger header counts %q, want 6 routed, 1 withheld, 1 refused", header)
		}
		for _, outside := range []string{"toolu_srs_early", "toolu_srs_justbefore"} {
			if strings.Contains(human, outside) {
				t.Errorf("%s predates the last on and is in the ledger:\n%s", outside, human)
			}
		}
		if _, i := srsLine(human, "launch=toolu_srs_confirmed"); i < 0 {
			t.Errorf("a record stamped .345 s into the second of the on is missing; a lexical compare "+
				"of mixed precisions drops it:\n%s", human)
		}

		doc := srsStatusDoc(t)
		if got := srsString(doc, "launches", "since"); got != lastOn {
			t.Errorf("launches.since = %q, want %q", got, lastOn)
		}
		if got := srsString(doc, "launches", "since_actor"); got != lastOnActor {
			t.Errorf("launches.since_actor = %q, want %q", got, lastOnActor)
		}
		if got, ok := srsLookup(doc, "launches", "unavailable_because"); !ok || got != "" {
			t.Errorf("launches.unavailable_because = %v (present=%t), want an empty string", got, ok)
		}
		events := srsList(t, doc, "launches", "events")
		for _, outside := range []string{"toolu_srs_early", "toolu_srs_justbefore"} {
			if srsEventByToolUseID(events, outside) != nil {
				t.Errorf("launches.events carries %s, which predates the last on", outside)
			}
		}
	})

	t.Run("every ledger record is a JSON event and nothing else is", func(t *testing.T) {
		root := srsRouteFactory(t, `{"enabled":"on"}`, "manager", "supervisor")
		srsOptIn(t, root, "manager", "supervisor")
		srsWriteToggleLog(t, root, toggles...)
		seedAll(t, root)

		events := srsList(t, srsStatusDoc(t), "launches", "events")
		routed, withheld, refused := 0, 0, 0
		for _, e := range events {
			m, _ := e.(map[string]any)
			switch {
			case m["action"] == telemetry.ActionRouteModel:
				routed++
			case m["action"] == telemetry.ActionRefuse:
				refused++
				if m["sequential_only"] != true {
					t.Errorf("a refusal with pool_tokens and no summed occupancy is sequential-only: %v", m)
				}
			case m["action"] == telemetry.ActionObserve && srsString(m, "route_withheld") != "":
				withheld++
			case m["action"] == telemetry.ActionObserve && srsString(m, "tool_use_id") == "":
				t.Errorf("the gate's fail-open observe is not a launch decision and is in the ledger: %v", m)
			}
		}
		if routed != 6 || withheld != 1 || refused != 1 {
			t.Errorf("launches.events = %d routed, %d withheld, %d refused; want 6, 1, 1 (N records, N events): %v",
				routed, withheld, refused, events)
		}

		for tuid, resolved := range map[string]string{
			"toolu_srs_confirmed":   srsHaiku,
			"toolu_srs_otherid":     srsOtherHaiku,
			"toolu_srs_unconfirmed": "",
		} {
			e := srsEventByToolUseID(events, tuid)
			if e == nil {
				t.Errorf("no launches.events entry for %s", tuid)
				continue
			}
			if got := srsString(e, "resolved_model"); got != resolved {
				t.Errorf("%s resolved_model = %q, want %q (joined from its confirmation on tool_use_id)", tuid, got, resolved)
			}
			if got := srsString(e, "step_label"); got != srsStep {
				t.Errorf("%s step_label = %q, want the routed step %q", tuid, got, srsStep)
			}
		}

		withheldTally, ok := srsLookup(srsStatusDoc(t), "launches", "withheld")
		tally, isObj := withheldTally.(map[string]any)
		if !ok || !isObj {
			t.Fatalf("launches.withheld = %v, want an object with four always-present fields", withheldTally)
		}
		if len(tally) != 4 {
			t.Errorf("launches.withheld has %d fields, want exactly the four withheld reasons: %v", len(tally), tally)
		}
		for _, reason := range []string{routeWithheldForceEnv,
			routeWithheldCoverageUnserved, routeWithheldCoverageUnknown, routeWithheldNotExamined} {
			want := 0.0
			if reason == routeWithheldCoverageUnserved {
				want = 1
			}
			if got, present := tally[reason]; !present || got != want {
				t.Errorf("launches.withheld[%q] = %v (present=%t), want %v", reason, got, present, want)
			}
		}
	})

	t.Run("the human ledger renders each decision in time order", func(t *testing.T) {
		root := srsRouteFactory(t, `{"enabled":"on"}`, "manager", "supervisor")
		srsOptIn(t, root, "manager", "supervisor")
		srsWriteToggleLog(t, root, toggles...)
		seedAll(t, root)

		human := srsStatusHuman(t)
		lineFor := func(sub string) (string, int) {
			l, i := srsLine(human, sub)
			if i < 0 {
				t.Errorf("no ledger line carries %q:\n%s", sub, human)
			}
			return l, i
		}
		confirmed, iConfirmed := lineFor("launch=toolu_srs_confirmed")
		unconfirmed, iUnconfirmed := lineFor("launch=toolu_srs_unconfirmed")
		otherID, iOtherID := lineFor("launch=toolu_srs_otherid")
		sameModel, iSameModel := lineFor("launch=toolu_srs_samemodel")
		withheld, iWithheld := lineFor("launch=toolu_srs_withheld")
		_, iRefuse := lineFor("dispatch: refuse (sequential-only)")
		_, iTieA := lineFor("launch=toolu_srs_tie_a")
		_, iTieB := lineFor("launch=toolu_srs_tie_b")

		for _, c := range []struct{ line, agent, step string }{
			{confirmed, "manager", "s-1"}, {unconfirmed, "supervisor", "s-2"},
			{otherID, "manager", "s-3"}, {sameModel, "supervisor", "s-4"},
		} {
			if !strings.Contains(c.line, c.agent+" dispatch: route_model") || !strings.Contains(c.line, "step="+srsStep) ||
				!strings.Contains(c.line, "[step "+c.step+"]") {
				t.Errorf("ledger line %q does not name the agent, the act, the routed step and the step bead", c.line)
			}
		}
		if !strings.Contains(confirmed, "resolved="+srsHaiku) {
			t.Errorf("the confirmed launch does not show the id the host resolved: %q", confirmed)
		}
		lower := strings.ToLower(confirmed)
		if strings.Contains(lower, "replay") || strings.Contains(lower, "session") || strings.Contains(confirmed, "unconfirmed") {
			t.Errorf("a launch confirmed on its Haiku-class id carries a mark: %q", confirmed)
		}
		if !strings.Contains(unconfirmed, "unconfirmed") || strings.Contains(unconfirmed, "resolved=") {
			t.Errorf("a launch with no confirmation does not read unconfirmed: %q", unconfirmed)
		}
		if !strings.Contains(otherID, "resolved="+srsOtherHaiku) || strings.Contains(strings.ToLower(otherID), "replay") {
			t.Errorf("a launch resolved on another Haiku-class id must show that id with no replay mark: %q", otherID)
		}
		if !strings.Contains(sameModel, "resolved="+srsMainModel) || !strings.Contains(strings.ToLower(sameModel), "session") {
			t.Errorf("a resolved id equal to route_from_model is not marked as the session's own model: %q", sameModel)
		}
		if !strings.Contains(withheld, "dispatch: observe") || !strings.Contains(withheld, "withheld="+routeWithheldCoverageUnserved) {
			t.Errorf("the withheld launch does not show its reason: %q", withheld)
		}
		order := []int{iConfirmed, iUnconfirmed, iOtherID, iSameModel, iWithheld, iRefuse, iTieA, iTieB}
		for i := 1; i < len(order); i++ {
			if order[i-1] >= order[i] {
				t.Errorf("ledger lines are not ordered by parsed time, then agent: positions %v\n%s", order, human)
				break
			}
		}
		tally := ""
		for _, l := range strings.Split(human, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "withheld:") {
				tally = l
			}
		}
		if !strings.Contains(tally, routeWithheldCoverageUnserved+"=1") {
			t.Errorf("no withheld tally line names coverage-unserved=1:\n%s", human)
		}
		// TestTokenomicsStatusCarriesProvenance counts indented lines containing "cli"; only the
		// four provenance lines may.
		cli := 0
		for _, l := range strings.Split(human, "\n") {
			if strings.HasPrefix(l, "  ") && strings.Contains(l, tokenomicsSourceCLI) {
				cli++
			}
		}
		if cli != len(toggles) {
			t.Errorf("%d indented lines contain %q, want only the %d provenance lines:\n%s", cli, tokenomicsSourceCLI, len(toggles), human)
		}
	})

	t.Run("a log that names no on lists every retained record", func(t *testing.T) {
		root := srsRouteFactory(t, `{"enabled":"on"}`, "manager", "supervisor")
		srsOptIn(t, root, "manager", "supervisor")
		srsWriteToggleLog(t, root, "2026-12-22T06:30:00Z operator cli off", "not a toggle line")
		srsSeedRoute(t, root, route("manager", "2026-12-22T06:10:00.000Z", "toolu_srs_early", "s-0"))
		srsSeedRoute(t, root, route("manager", "2026-12-22T07:00:12.345Z", "toolu_srs_confirmed", "s-1"))

		human := srsStatusHuman(t)
		if header, _ := srsLine(human, "launch decisions"); !strings.HasPrefix(header,
			"launch decisions (all retained records; the toggle log names no on)") {
			t.Errorf("the header with no parsable on is %q:\n%s", header, human)
		}
		doc := srsStatusDoc(t)
		if got := srsString(doc, "launches", "since"); got != "" {
			t.Errorf("launches.since = %q with no on in the log, want empty", got)
		}
		events := srsList(t, doc, "launches", "events")
		for _, tuid := range []string{"toolu_srs_early", "toolu_srs_confirmed"} {
			if srsEventByToolUseID(events, tuid) == nil {
				t.Errorf("with no on to bound the window, %s is missing from launches.events", tuid)
			}
		}
	})

	t.Run("the switch line and policy report the route switch", func(t *testing.T) {
		srsOptIn(t, srsRouteFactory(t, `{"enabled":"on"}`, "manager", "supervisor"), "manager", "supervisor")

		if on, ok := srsLookup(srsStatusDoc(t), "policy", "subagent_route", "on"); !ok || on != true {
			t.Errorf("policy.subagent_route.on = %v (present=%t), want true: an absent key resolves the switch on", on, ok)
		}
		if line, _ := srsLine(srsStatusHuman(t), "sub-agent model routing:"); !strings.HasPrefix(line,
			"sub-agent model routing: on (tokenomics.subagent_route)") {
			t.Errorf("the switch line is %q", line)
		}
	})

	t.Run("the switch off is reported off", func(t *testing.T) {
		srsOptIn(t, srsRouteFactory(t, `{"enabled":"on","subagent_route":"off"}`, "manager", "supervisor"), "manager", "supervisor")

		if on, ok := srsLookup(srsStatusDoc(t), "policy", "subagent_route", "on"); !ok || on != false {
			t.Errorf("policy.subagent_route.on = %v (present=%t), want false", on, ok)
		}
		if line, _ := srsLine(srsStatusHuman(t), "sub-agent model routing:"); !strings.HasPrefix(line, "sub-agent model routing: off") {
			t.Errorf("the switch line is %q", line)
		}
	})
}

// TestTokenomicsStatus_SubagentRouteLedgerCap: the cap limits printed lines, never facts.
func TestTokenomicsStatus_SubagentRouteLedgerCap(t *testing.T) {
	root := srsRouteFactory(t, `{"enabled":"on"}`, "manager", "supervisor")
	srsOptIn(t, root, "manager")
	srsWriteToggleLog(t, root, "2026-12-22T07:00:00Z operator cli on")
	start := time.Date(2026, 12, 22, 7, 1, 0, 0, time.UTC)
	const n = 51
	for i := 0; i < n; i++ {
		srsSeedRoute(t, root, srsRouteRecord{
			agent: "manager", ts: start.Add(time.Duration(i) * time.Second).Format(telemetry.TimestampLayout),
			action: telemetry.ActionRouteModel, tuid: fmt.Sprintf("toolu_srs_cap_%02d", i),
			from: srsMainModel, to: srsHaiku, step: fmt.Sprintf("s-%02d", i),
		})
	}

	human := srsStatusHuman(t)
	lines := strings.Split(human, "\n")
	var printed []string
	last := -1
	for i, l := range lines {
		if strings.Contains(l, "launch=toolu_srs_cap_") {
			printed = append(printed, l)
			last = i
		}
	}
	if len(printed) != 50 {
		t.Errorf("the human ledger printed %d lines for %d records, want the newest 50:\n%s", len(printed), n, human)
	}
	if len(printed) > 0 {
		if !strings.Contains(printed[0], "launch=toolu_srs_cap_01") || !strings.Contains(printed[len(printed)-1], "launch=toolu_srs_cap_50") {
			t.Errorf("the printed ledger runs %q .. %q, want the newest 50 oldest-first (cap_01 .. cap_50)",
				printed[0], printed[len(printed)-1])
		}
	}
	if strings.Contains(human, "launch=toolu_srs_cap_00") {
		t.Errorf("the oldest record was printed although 51 exist:\n%s", human)
	}
	closing := ""
	if last >= 0 && last+1 < len(lines) {
		closing = lines[last+1]
	}
	if !strings.Contains(closing, "--json") || !regexp.MustCompile(`\b1\b`).MatchString(closing) {
		t.Errorf("the line after the ledger is %q, want a closing count of the 1 earlier record pointing at --json", closing)
	}
	if header, _ := srsLine(human, "launch decisions"); !strings.Contains(header, "51 routed") {
		t.Errorf("the header counts the printed rows, not the window: %q", header)
	}

	events := srsList(t, srsStatusDoc(t), "launches", "events")
	if len(events) != n {
		t.Errorf("launches.events has %d entries, want all %d: --json is complete", len(events), n)
	}
}

// TestTokenomicsStatus_SubagentRouteProfile pins the profile block: one class state per profile an
// opted-in agent is assigned, from models.json as it is now and never from the process environment.
func TestTokenomicsStatus_SubagentRouteProfile(t *testing.T) {
	gateway := func(haiku string) map[string]string {
		return map[string]string{
			"ANTHROPIC_MODEL": "gw-main-srs", "ANTHROPIC_BASE_URL": srsGatewayURL,
			"ANTHROPIC_AUTH_TOKEN": "lm-studio", "ANTHROPIC_DEFAULT_HAIKU_MODEL": haiku,
		}
	}
	profiles := []struct {
		agent, profile string
		env            map[string]string
		coverage       *modelCoverageVerdict
		stale          bool
		state          string
	}{
		{"rforce", "srs-force", map[string]string{"ANTHROPIC_MODEL": srsMainModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": srsHaiku, config.SubagentRouteForceEnvVars[0]: "1"},
			nil, false, "inert_force_env"},
		{"rforce1", "srs-force-1", map[string]string{"ANTHROPIC_MODEL": srsMainModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": srsHaiku, config.SubagentRouteForceEnvVars[1]: "1"},
			nil, false, "inert_force_env"},
		{"rforce2", "srs-force-2", map[string]string{"ANTHROPIC_MODEL": srsMainModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": srsHaiku, config.SubagentRouteForceEnvVars[2]: "1"},
			nil, false, "inert_force_env"},
		{"rforce3", "srs-force-3", map[string]string{"ANTHROPIC_MODEL": srsMainModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": srsHaiku, config.SubagentRouteForceEnvVars[3]: "1"},
			nil, false, "inert_force_env"},
		{"rsame", "srs-same", map[string]string{"ANTHROPIC_MODEL": srsMainModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": srsMainModel}, nil, false, "inert_same_model"},
		{"rotherhaiku", "srs-other-haiku", map[string]string{"ANTHROPIC_MODEL": srsMainModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": srsOtherHaiku}, nil, false, "live"},
		{"rdirect", "srs-direct", map[string]string{"ANTHROPIC_MODEL": srsMainModel}, nil, false, "live"},
		{"rgwserved", "srs-gw-served", gateway(srsGatewayHaiku),
			&modelCoverageVerdict{Class: "haiku", Model: srsGatewayHaiku, Served: true}, false, "live"},
		{"rgwunserved", "srs-gw-unserved", gateway(srsGatewayHaiku),
			&modelCoverageVerdict{Class: "haiku", Model: srsGatewayHaiku, Served: false}, false, "inert_unserved"},
		{"rgwstale", "srs-gw-stale", gateway(srsGatewayHaiku),
			&modelCoverageVerdict{Class: "haiku", Model: srsGatewayHaiku, Served: true}, true, "inert_coverage_unknown"},
		{"rgwabsent", "srs-gw-absent", gateway(srsGatewayHaiku), nil, false, "inert_coverage_unknown"},
		// R-1: a current, served record about another id says nothing about the id the session sends.
		{"rgwotherid", "srs-gw-otherid", gateway(srsGatewayHaiku),
			&modelCoverageVerdict{Class: "haiku", Model: "gw-haiku-srs-y", Served: true}, false, "inert_coverage_unknown"},
	}

	agents := []string{}
	for _, p := range profiles {
		agents = append(agents, p.agent)
	}
	root := srsRouteFactory(t, `{"enabled":"on"}`, append(agents, "rnotopted")...)
	// Ambient values a status that read the process environment would answer from instead.
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("ANTHROPIC_MODEL", srsMainModel)
	t.Setenv("ANTHROPIC_DEFAULT_HAIKU_MODEL", srsMainModel)

	cfg := &config.ModelsConfig{
		Default: "srs-direct",
		Models: map[string]map[string]string{
			"srs-unassigned": {"ANTHROPIC_MODEL": "claude-unassigned-srs"},
			"srs-not-opted":  {"ANTHROPIC_MODEL": "claude-not-opted-srs"},
		},
		Agents:             map[string]string{"rnotopted": "srs-not-opted"},
		HaikuSubagentSteps: map[string][]string{},
	}
	for _, p := range profiles {
		cfg.Models[p.profile] = p.env
		cfg.Agents[p.agent] = p.profile
		cfg.HaikuSubagentSteps[p.agent] = []string{srsStep}
	}
	if err := config.SaveModelsConfig(config.ModelsConfigPath(root), cfg); err != nil {
		t.Fatalf("SaveModelsConfig: %v", err)
	}
	now := time.Now()
	if err := os.Chtimes(config.ModelsConfigPath(root), now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatalf("chtimes models.json: %v", err)
	}
	for _, p := range profiles {
		if p.coverage == nil {
			continue
		}
		failing := 0
		if !p.coverage.Served {
			failing = 1
		}
		if err := writeModelCoverageRecord(root, modelCoverageRecord{Profile: p.profile, CheckedAt: srsCheckedAt,
			Failing: failing, Classes: []modelCoverageVerdict{*p.coverage}}); err != nil {
			t.Fatalf("writeModelCoverageRecord: %v", err)
		}
		if p.stale {
			old := now.Add(-2 * time.Hour)
			if err := os.Chtimes(modelCoveragePath(root, p.profile), old, old); err != nil {
				t.Fatalf("chtimes coverage record: %v", err)
			}
		}
	}

	t.Run("each assigned profile reports its class state", func(t *testing.T) {
		doc := srsStatusDoc(t)
		if got, ok := srsLookup(doc, "route_profiles_unavailable_because"); !ok || got != "" {
			t.Errorf("route_profiles_unavailable_because = %v (present=%t), want empty with opted-in agents assigned profiles", got, ok)
		}
		entries := map[string]map[string]any{}
		for _, e := range srsList(t, doc, "route_profiles") {
			if m, ok := e.(map[string]any); ok {
				entries[srsString(m, "profile")] = m
			}
		}
		for _, p := range profiles {
			e, ok := entries[p.profile]
			if !ok {
				t.Errorf("route_profiles has no entry for %s, which %s is assigned", p.profile, p.agent)
				continue
			}
			if got := srsString(e, "state"); got != p.state {
				t.Errorf("%s state = %q, want %q", p.profile, got, p.state)
			}
			if p.state != "live" && srsString(e, "remedy") == "" {
				t.Errorf("%s is %s with no remedy", p.profile, p.state)
			}
		}
		if _, listed := entries["srs-unassigned"]; listed {
			t.Error("route_profiles lists srs-unassigned, which no agent is assigned")
		}
		if _, listed := entries["srs-not-opted"]; listed {
			t.Error("route_profiles lists srs-not-opted, whose only agent opts no step in")
		}
		if e := entries["srs-gw-served"]; e != nil {
			if srsString(e, "class_model") != srsGatewayHaiku || srsString(e, "checked_at") != srsCheckedAt {
				t.Errorf("srs-gw-served class_model/checked_at = %q/%q, want %q/%q",
					srsString(e, "class_model"), srsString(e, "checked_at"), srsGatewayHaiku, srsCheckedAt)
			}
		}
		if e := entries["srs-other-haiku"]; e != nil && srsString(e, "class_model") != srsOtherHaiku {
			t.Errorf("srs-other-haiku class_model = %q, want %q", srsString(e, "class_model"), srsOtherHaiku)
		}

		human := srsStatusHuman(t)
		if _, i := srsLine(human, "sub-agent model routing by profile"); i < 0 {
			t.Errorf("the human status has no profile block:\n%s", human)
		}
		for _, p := range profiles {
			word := "inert"
			if p.state == "live" {
				word = "live"
			}
			if line, _ := srsLine(human, "  "+p.profile+": "); !strings.HasPrefix(line, "  "+p.profile+": "+word) {
				t.Errorf("the profile block line for %s is %q, want it to read %s", p.profile, line, word)
			}
		}
	})

	// Only the first force key is known to make the host drop a rewritten model; the route withholds on
	// the other three as a precaution, and a status line that blamed every key would be false.
	t.Run("a force-key profile's explanation is true for every key", func(t *testing.T) {
		human := srsStatusHuman(t)
		for _, profile := range []string{"srs-force", "srs-force-1", "srs-force-2", "srs-force-3"} {
			line, i := srsLine(human, "  "+profile+": ")
			if i < 0 {
				t.Errorf("no profile line for %s:\n%s", profile, human)
				continue
			}
			if strings.Contains(line, "force key, which makes the host drop a rewritten model") {
				t.Errorf("%s claims its force key makes the host drop a rewritten model: %q", profile, line)
			}
			if !strings.Contains(line, "precaution") || !strings.Contains(line, config.SubagentRouteForceEnvVars[0]) {
				t.Errorf("%s should say the route withholds as a precaution and name %s as the key that drops a rewrite: %q",
					profile, config.SubagentRouteForceEnvVars[0], line)
			}
			if strings.Contains(line, "remove the force key from this profile in models.json") {
				t.Errorf("%s orders the key removed rather than stating the trade-off: %q", profile, line)
			}
		}
	})

	t.Run("no opted-in step yields empty lists with a reason", func(t *testing.T) {
		srsOptIn(t, root)
		doc := srsStatusDoc(t)
		for _, key := range []string{"route_profiles", "route_eligible_steps"} {
			if list := srsList(t, doc, key); list == nil || len(list) != 0 {
				t.Errorf("%s = %v (nil=%t) with no opted-in step, want an empty list", key, list, list == nil)
			}
			if got := srsString(doc, key+"_unavailable_because"); got == "" {
				t.Errorf("%s is empty and %s_unavailable_because says nothing about why", key, key)
			}
		}
		line, _ := srsLine(srsStatusHuman(t), "sub-agent model routing:")
		if !strings.HasPrefix(line, "sub-agent model routing: on") || !strings.Contains(line, "no agent step is opted in") {
			t.Errorf("with no opted-in step the switch line must still state the switch and say nothing is opted in: %q", line)
		}
	})
}

// TestTokenomicsStatus_SubagentRouteHookBinary: the af that hooks run is where routing and the
// dispatch gate execute, so a status from another build is reported inert, whatever the switch says.
func TestTokenomicsStatus_SubagentRouteHookBinary(t *testing.T) {
	outcomes := []struct {
		name string
		seam func() (remoteonlyHookAf, error)
		fail bool
	}{
		{"the hook's af is this build", func() (remoteonlyHookAf, error) {
			return remoteonlyHookAf{path: "/srs/hook/bin/af", found: true, same: true}, nil
		}, false},
		{"no af on the hook's PATH", func() (remoteonlyHookAf, error) { return remoteonlyHookAf{}, nil }, true},
		{"the hook's af is another build", func() (remoteonlyHookAf, error) {
			return remoteonlyHookAf{path: "/srs/hook/bin/af", found: true, same: false}, nil
		}, true},
		{"the hook's af cannot be compared", func() (remoteonlyHookAf, error) {
			return remoteonlyHookAf{path: "/srs/hook/bin/af", found: true}, errors.New("srs: unreadable binary")
		}, true},
	}
	for _, sw := range []struct{ name, block string }{
		{"switch on", `{"enabled":"on"}`},
		{"switch off", `{"enabled":"on","subagent_route":"off"}`},
	} {
		t.Run(sw.name, func(t *testing.T) {
			reasons := map[string]string{}
			for _, o := range outcomes {
				t.Run(o.name, func(t *testing.T) {
					root := setupTokenomicsFactory(t)
					lightTheChain(t, root)
					asOperator(t)
					writeStartupTokenomics(t, root, sw.block)
					calls := roHookAfSetSeam(t, o.seam)

					doc := srsStatusDoc(t)
					var inert []string
					for _, r := range srsList(t, doc, "inert_because") {
						s, _ := r.(string)
						inert = append(inert, s)
					}
					if *calls == 0 {
						t.Error("status never asked which af the hooks run")
					}
					if !o.fail {
						if len(inert) != 0 || srsString(doc, "state") != tokenomicsStateOK {
							t.Errorf("a hook af that is this build degraded status: state=%q inert_because=%v",
								srsString(doc, "state"), inert)
						}
						return
					}
					if len(inert) != 1 {
						t.Fatalf("inert_because = %v, want exactly the one hook-binary reason", inert)
					}
					if srsString(doc, "state") != tokenomicsStateDegraded {
						t.Errorf("state = %q with a hook-binary reason, want %q", srsString(doc, "state"), tokenomicsStateDegraded)
					}
					if strings.Contains(inert[0], tokenomicsSourceCLI) {
						t.Errorf("the reason %q contains %q", inert[0], tokenomicsSourceCLI)
					}
					if human := srsStatusHuman(t); !strings.Contains(human, "self-test: "+inert[0]) {
						t.Errorf("the human self-test does not carry the reason %q:\n%s", inert[0], human)
					}
					reasons[o.name] = inert[0]
				})
			}
			seen := map[string]string{}
			for outcome, reason := range reasons {
				if prior, dup := seen[reason]; dup {
					t.Errorf("%q and %q are worded the same (%q); each outcome has its own reason", prior, outcome, reason)
				}
				seen[reason] = outcome
			}
		})
	}
}
