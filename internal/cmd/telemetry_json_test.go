package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// The JSON surface exists because the human one reports a LAYERED truth: printTelemetryStatus
// stops at the first bad layer, so "off but installed" and "off but never installed" print the
// same three words, and the backend is only ever contacted in the fully-healthy case. An
// operator staring at an empty dashboard cannot tell "no data yet" from "no data can ever
// arrive". These tests pin the opposite property — every axis answered every time — which is
// why several of them assert states the human formatter is contractually forbidden to produce.

// enableTelemetryJSON turns on --json for one test and guarantees it is off again afterwards.
//
// resetReportFlags is called FIRST, not last: its immediate block restores every flag to its
// default, which would undo the --json we are about to set. Its t.Cleanup is what actually
// clears the flag at test end. The second, explicit cleanup here is deliberate redundancy —
// telemetryCmd is a package-level singleton, this file sorts before every other telemetry test
// file, and a leaked --json would silently reroute their assertions through the JSON path.
func enableTelemetryJSON(t *testing.T) {
	t.Helper()
	resetReportFlags(t)
	if err := telemetryCmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set --json: %v", err)
	}
	t.Cleanup(func() {
		if err := telemetryCmd.Flags().Set("json", "false"); err != nil {
			t.Fatalf("restore --json: %v", err)
		}
	})
}

type jsonSignal struct {
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Status  int    `json:"status"`
	Summary string `json:"summary"`
}

type jsonStateDTO struct {
	V         int    `json:"v"`
	State     string `json:"state"`
	Installed struct {
		Present     bool   `json:"present"`
		Valid       bool   `json:"valid"`
		Endpoint    string `json:"endpoint"`
		HeaderCount int    `json:"header_count"`
	} `json:"installed"`
	Recording struct {
		Enabled bool `json:"enabled"`
	} `json:"recording"`
	Backend struct {
		Probed  bool         `json:"probed"`
		Signals []jsonSignal `json:"signals"`
	} `json:"backend"`
	UnprobedCause string `json:"unprobed_cause"`
}

type jsonReportDTO struct {
	V     int    `json:"v"`
	State string `json:"state"`
	Rows  []struct {
		Agent      string      `json:"agent"`
		Step       string      `json:"step"`
		Status     string      `json:"status"`
		DurationMS json.Number `json:"duration_ms"`
		Started    string      `json:"started"`
		Model      string      `json:"model"`
		VerbMS     json.Number `json:"verb_ms"`
		InstanceID string      `json:"instance_id"`
	} `json:"rows"`
	Stats struct {
		Malformed         int `json:"malformed"`
		Dropped           int `json:"dropped"`
		DroppedUnexported int `json:"dropped_unexported"`
	} `json:"stats"`
}

// runTelemetryJSON drives the real dispatcher rather than calling a producer directly, so the
// flag wiring is exercised too, and returns the command's error instead of failing on it —
// every caller here is asserting that it is nil.
func runTelemetryJSON(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = runTelemetry(telemetryCmd, args) })
	return out, err
}

func decodeState(t *testing.T, out string) jsonStateDTO {
	t.Helper()
	var dto jsonStateDTO
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &dto); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	return dto
}

func decodeReport(t *testing.T, out string) jsonReportDTO {
	t.Helper()
	var dto jsonReportDTO
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &dto); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	return dto
}

// seedTelemetrySecret writes the credential file a file: header reference resolves to.
func seedTelemetrySecret(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, ".agentfactory", "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir secrets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "telemetry.auth"), []byte("Basic dGVzdA=="), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
}

func seedTelemetryGate(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(telemetryGateFile(root), []byte("on\n"), 0o644); err != nil {
		t.Fatalf("write gate file: %v", err)
	}
}

const configuredEndpointJSON = `{
  "endpoint": "http://127.0.0.1:5080/api/default",
  "otlp_http_path_traces": "/v1/traces",
  "headers": {"Authorization": "file:.agentfactory/secrets/telemetry.auth"},
  "protocol": "http/json",
  "export_timeout_ms": 500
}`

// stubProbe installs a probe seam that records whether it ran. Every test that configures an
// endpoint must call it, or the test opens a real socket.
func stubProbe(t *testing.T, results []telemetry.ProbeResult) *int {
	t.Helper()
	calls := 0
	orig := telemetry.Probe
	telemetry.Probe = func(cfg config.TelemetryConfig) []telemetry.ProbeResult {
		calls++
		// A probe handed an unresolved reference reports an authentication failure for what is
		// really a configuration problem — and ProbeResult.Summary would then carry the header
		// NAME into the payload, which is the one thing this surface may never emit.
		if got := cfg.Headers["Authorization"]; strings.HasPrefix(got, "file:") {
			t.Errorf("the JSON path handed the probe an unresolved secret reference: %q", got)
		}
		return results
	}
	t.Cleanup(func() { telemetry.Probe = orig })
	return &calls
}

func assertNoSecretMaterial(t *testing.T, out string) {
	t.Helper()
	for _, banned := range []string{"Authorization", "Basic dGVzdA==", "telemetry.auth"} {
		if strings.Contains(out, banned) {
			t.Errorf("output contains %q; this surface reports how many credentials are "+
				"configured, never which ones or what they hold:\n%s", banned, out)
		}
	}
}

func TestTelemetryStatusJSON_AllAxesUnconditional(t *testing.T) {
	healthy := []telemetry.ProbeResult{
		{Label: "step timings", URL: "http://127.0.0.1:5080/api/default/v1/traces", Status: 200},
		{Label: "token usage", URL: "http://127.0.0.1:5080/api/default/v1/logs", Status: 404},
		{Label: "session metrics", URL: "http://127.0.0.1:5080/api/default/v1/metrics", Status: 200},
	}

	cases := []struct {
		name        string
		gateOn      bool
		configJSON  string // empty means no telemetry.json at all
		secret      bool
		probe       []telemetry.ProbeResult
		wantProbed  bool
		wantSignals int
		wantPresent bool
		wantValid   bool
		wantCause   string
	}{
		{name: "gate off, no config"},
		{name: "gate on, no config", gateOn: true},
		{
			name:       "gate off, valid config with endpoint — the probe still runs",
			configJSON: configuredEndpointJSON, secret: true, probe: healthy,
			wantProbed: true, wantSignals: 3, wantPresent: true, wantValid: true,
		},
		{
			name: "gate on, valid config with endpoint", gateOn: true,
			configJSON: configuredEndpointJSON, secret: true, probe: healthy,
			wantProbed: true, wantSignals: 3, wantPresent: true, wantValid: true,
		},
		{
			name: "gate on, config present with no endpoint", gateOn: true,
			configJSON: `{}`, wantPresent: true, wantValid: true,
		},
		{
			name: "gate on, config invalid scheme", gateOn: true,
			configJSON: `{"endpoint":"ftp://nope"}`, wantPresent: true,
		},
		{
			name: "gate on, config malformed json", gateOn: true,
			configJSON: `{ not json`, wantPresent: true,
		},
		{
			name:       "gate off, config invalid scheme",
			configJSON: `{"endpoint":"ftp://nope"}`, wantPresent: true,
		},
		{
			name: "gate on, endpoint configured but the credential is unreadable", gateOn: true,
			configJSON: configuredEndpointJSON, secret: false,
			wantPresent: true, wantValid: true,
			wantCause: "a configured credential could not be read from its secret file",
		},
		{
			name: "gate on, probe returns zero signals", gateOn: true,
			configJSON: configuredEndpointJSON, secret: true,
			probe:      []telemetry.ProbeResult{},
			wantProbed: true, wantSignals: 0, wantPresent: true, wantValid: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := setupTestFactoryForFidelity(t)
			t.Chdir(root)
			enableTelemetryJSON(t)

			if tc.gateOn {
				seedTelemetryGate(t, root)
			}
			if tc.configJSON != "" {
				writeTelemetryJSON(t, root, tc.configJSON)
			}
			if tc.secret {
				seedTelemetrySecret(t, root)
			}
			var calls *int
			if tc.configJSON == configuredEndpointJSON {
				calls = stubProbe(t, tc.probe)
			}

			out, err := runTelemetryJSON(t, "status")
			if err != nil {
				t.Fatalf("status --json must exit 0 in every state, got: %v", err)
			}

			// No axis may be absent, whatever the state.
			var keys map[string]json.RawMessage
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &keys); err != nil {
				t.Fatalf("unmarshal %q: %v", out, err)
			}
			for _, k := range []string{"v", "state", "installed", "recording", "backend", "unprobed_cause"} {
				if _, ok := keys[k]; !ok {
					t.Errorf("missing key %q — every axis is answered in every state, or the "+
						"surface hides exactly what it exists to reveal; got %q", k, out)
				}
			}

			dto := decodeState(t, out)
			if dto.V != 1 {
				t.Errorf("v = %d, want 1", dto.V)
			}
			if dto.Recording.Enabled != tc.gateOn {
				t.Errorf("recording.enabled = %v, want %v", dto.Recording.Enabled, tc.gateOn)
			}
			if dto.Installed.Present != tc.wantPresent {
				t.Errorf("installed.present = %v, want %v", dto.Installed.Present, tc.wantPresent)
			}
			if dto.Installed.Valid != tc.wantValid {
				t.Errorf("installed.valid = %v, want %v", dto.Installed.Valid, tc.wantValid)
			}
			if dto.Backend.Probed != tc.wantProbed {
				t.Errorf("backend.probed = %v, want %v", dto.Backend.Probed, tc.wantProbed)
			}
			if len(dto.Backend.Signals) != tc.wantSignals {
				t.Errorf("len(backend.signals) = %d, want %d", len(dto.Backend.Signals), tc.wantSignals)
			}
			if dto.UnprobedCause != tc.wantCause {
				t.Errorf("unprobed_cause = %q, want %q", dto.UnprobedCause, tc.wantCause)
			}
			if tc.wantProbed && (calls == nil || *calls == 0) {
				t.Error("the probe seam was never called, so backend.probed is asserting a value " +
					"nothing computed")
			}
			// A nil slice marshals to null, which a consumer cannot iterate.
			if raw := string(keys["backend"]); strings.Contains(raw, `"signals":null`) {
				t.Errorf("backend.signals serialised as null rather than []: %s", raw)
			}
			assertNoSecretMaterial(t, out)
		})
	}
}

// TestTelemetryStatusJSON_ProbesRunWhenGateOff is the whole correction in one assertion. The
// human formatter returns after printing "telemetry: off" without reading the config, let alone
// contacting anything; a JSON path that inherited that short-circuit could never answer the
// backend axis in precisely the dark states this surface exists to name.
func TestTelemetryStatusJSON_ProbesRunWhenGateOff(t *testing.T) {
	root := setupTestFactoryForFidelity(t)
	t.Chdir(root)
	enableTelemetryJSON(t)

	// Deliberately NO gate file. That single absence is the test.
	seedTelemetrySecret(t, root)
	writeTelemetryJSON(t, root, configuredEndpointJSON)

	results := []telemetry.ProbeResult{
		{Label: "step timings", URL: "http://127.0.0.1:5080/api/default/v1/traces", Status: 200},
		{Label: "token usage", URL: "http://127.0.0.1:5080/api/default/v1/logs", Status: 404},
	}
	calls := stubProbe(t, results)

	out, err := runTelemetryJSON(t, "status")
	if err != nil {
		t.Fatalf("status --json: %v", err)
	}

	if *calls == 0 {
		t.Fatal("status --json never called telemetry.Probe with the gate off: the JSON path is " +
			"reusing the human formatter's gate-off short-circuit, which is exactly the " +
			"state-hiding this surface exists to eliminate")
	}

	dto := decodeState(t, out)
	if dto.Recording.Enabled {
		t.Error("recording.enabled = true, want false — no gate file was written")
	}
	if !dto.Backend.Probed {
		t.Error("backend.probed = false; the backend axis must be answered regardless of the gate")
	}
	if len(dto.Backend.Signals) != len(results) {
		t.Fatalf("len(signals) = %d, want %d", len(dto.Backend.Signals), len(results))
	}

	// Built by calling Summary() rather than by re-typing its output, so a wording change in the
	// probe cannot make the console and the terminal describe the same backend differently.
	for i, want := range results {
		if got := dto.Backend.Signals[i].Summary; got != want.Summary() {
			t.Errorf("signals[%d].summary = %q, want %q", i, got, want.Summary())
		}
		if got := dto.Backend.Signals[i].OK; got != want.OK() {
			t.Errorf("signals[%d].ok = %v, want %v", i, got, want.OK())
		}
	}
	assertNoSecretMaterial(t, out)
}

// TestTelemetryJSON_ExitZeroInEveryState covers state combinations, not verbs: on/off/unknown
// keep their existing human behaviour and exit codes, because only status and report are relayed
// to a consumer that branches on .state.
func TestTelemetryJSON_ExitZeroInEveryState(t *testing.T) {
	t.Run("config invalid, where the human path exits non-zero", func(t *testing.T) {
		root := setupTestFactoryForFidelity(t)
		t.Chdir(root)
		enableTelemetryJSON(t)
		seedTelemetryGate(t, root)
		writeTelemetryJSON(t, root, `{"endpoint":"ftp://elsewhere/x","headers":{"Authorization":"file:a b;c"}}`)

		out, err := runTelemetryJSON(t, "status")
		if err != nil {
			t.Fatalf("want exit 0 with degradation in the payload, got error: %v", err)
		}
		dto := decodeState(t, out)
		if dto.Installed.Valid {
			t.Error("installed.valid = true for an unloadable config")
		}
		if !dto.Installed.Present {
			t.Error("installed.present = false, but the file exists — absent and invalid are " +
				"different states and must stay distinguishable")
		}
		// The loader's error names the offending header key, so it may not be echoed anywhere.
		assertNoSecretMaterial(t, out)
	})

	t.Run("no factory root at all", func(t *testing.T) {
		fx := buildNestedFactoryFixture(t)
		t.Chdir(fx.markerless)
		enableTelemetryJSON(t)

		out, err := runTelemetryJSON(t, "status")
		if err != nil {
			t.Fatalf("infra failure must still exit 0: %v", err)
		}
		var env struct {
			V     int    `json:"v"`
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
			t.Fatalf("unmarshal %q: %v", out, err)
		}
		if env.State != "error" {
			t.Errorf("state = %q, want %q", env.State, "error")
		}
		if !strings.Contains(env.Error, "agentfactory workspace") {
			t.Errorf("error = %q, want it to name the missing workspace; without this the case "+
				"passes even if the fixture stops reproducing the failure", env.Error)
		}
		if env.V != 1 {
			t.Errorf("v = %d, want 1 — a consumer version-checks before it branches", env.V)
		}
	})

	t.Run("report with no records", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		enableTelemetryJSON(t)

		out, err := runTelemetryJSON(t, "report")
		if err != nil {
			t.Fatalf("report --json: %v", err)
		}
		dto := decodeReport(t, out)
		if dto.State != "ok" {
			t.Errorf("state = %q, want %q — having no data yet is not a degraded state", dto.State, "ok")
		}
		if len(dto.Rows) != 0 {
			t.Errorf("len(rows) = %d, want 0", len(dto.Rows))
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &keys); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if string(keys["rows"]) == "null" {
			t.Error("rows serialised as null rather than []; a consumer iterates it without a guard")
		}
	})

	t.Run("report with an invalid agent filter", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		enableTelemetryJSON(t)
		if err := telemetryCmd.Flags().Set("agent", "../../../../etc/passwd"); err != nil {
			t.Fatalf("set --agent: %v", err)
		}

		out, err := runTelemetryJSON(t, "report")
		if err != nil {
			t.Fatalf("a rejected filter is reported in the payload, not as an exit code: %v", err)
		}
		var env struct {
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &env); err != nil {
			t.Fatalf("unmarshal %q: %v", out, err)
		}
		if env.State != "error" {
			t.Errorf("state = %q, want %q; the traversing name must still be refused", env.State, "error")
		}
	})
}

func TestTelemetryStatusJSON_SchemaSnapshot(t *testing.T) {
	root := setupTestFactoryForFidelity(t)
	t.Chdir(root)
	enableTelemetryJSON(t)

	// The fully-populated state is the only one in which every nested object is non-degenerate.
	seedTelemetryGate(t, root)
	seedTelemetrySecret(t, root)
	writeTelemetryJSON(t, root, configuredEndpointJSON)
	stubProbe(t, []telemetry.ProbeResult{
		{Label: "step timings", URL: "http://127.0.0.1:5080/api/default/v1/traces", Status: 200},
	})

	out, err := runTelemetryJSON(t, "status")
	if err != nil {
		t.Fatalf("status --json: %v", err)
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimRight(out, "\n")), &keys); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	assertKeySet(t, keys, map[string]bool{
		"v": true, "state": true, "installed": true,
		"recording": true, "backend": true, "unprobed_cause": true,
		"step_context": true,
	}, out)

	// The privacy contract lives in the nested objects: a top-level-only snapshot would not
	// notice a header_names key appearing inside installed.
	assertNestedKeySet(t, keys["installed"], map[string]bool{
		"present": true, "valid": true, "endpoint": true, "header_count": true,
	}, "installed")
	assertNestedKeySet(t, keys["recording"], map[string]bool{"enabled": true}, "recording")
	assertNestedKeySet(t, keys["backend"], map[string]bool{"probed": true, "signals": true}, "backend")
	// step_context is the JSON twin of the two knobs `af telemetry status` prints in prose; it is
	// reported unconditionally, so a missing key here means the twin drifted from the text.
	assertNestedKeySet(t, keys["step_context"], map[string]bool{
		"bound_tokens": true, "handoff_pct": true,
	}, "step_context")

	var signals []map[string]json.RawMessage
	if err := json.Unmarshal(keys["backend"], &struct {
		Signals *[]map[string]json.RawMessage `json:"signals"`
	}{Signals: &signals}); err != nil {
		t.Fatalf("unmarshal signals: %v", err)
	}
	if len(signals) != 1 {
		t.Fatalf("len(signals) = %d, want 1", len(signals))
	}
	assertNestedKeySetMap(t, signals[0], map[string]bool{
		"label": true, "ok": true, "status": true, "summary": true,
	}, "signals[0]")

	dto := decodeState(t, out)
	if dto.Installed.HeaderCount != 1 {
		t.Errorf("installed.header_count = %d, want 1", dto.Installed.HeaderCount)
	}
	if dto.Installed.Endpoint != "http://127.0.0.1:5080/api/default" {
		t.Errorf("installed.endpoint = %q", dto.Installed.Endpoint)
	}
	assertNoSecretMaterial(t, out)
}

func TestTelemetryReportJSON_SchemaSnapshot(t *testing.T) {
	root := setupTestFactoryForPrime(t)
	t.Chdir(root)
	enableTelemetryJSON(t)
	seedTelemetryGate(t, root)

	openedAt := time.Now().UTC().Add(-90 * time.Second).Format(telemetry.TimestampLayout)
	for _, ev := range []telemetry.StepEvent{
		{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
			TS: "2026-07-22T18:31:04.112Z", Agent: "manager", Formula: "offpath",
			InstanceID: "i1", StepID: "s-closed", StepSeq: 1, StepTitle: "Phase 1",
			Model: "fable-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "prime", VerbMS: 12,
		},
		{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
			TS: "2026-07-22T18:31:10.500Z", Agent: "manager", Formula: "offpath",
			InstanceID: "i1", StepID: "s-closed", StepSeq: 1, StepTitle: "Phase 1",
			Model: "fable-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "done", VerbMS: 77,
			DurationMS: 6388, Status: telemetry.StatusClosed,
		},
		{
			V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
			TS: openedAt, Agent: "manager", Formula: "offpath",
			InstanceID: "i1", StepID: "s-open", StepSeq: 2, StepTitle: "Phase 2",
			Model: "fable-5", ModelSource: telemetry.ModelSourceModelsJSON, Verb: "prime", VerbMS: 9,
		},
	} {
		if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}

	out, err := runTelemetryJSON(t, "report")
	if err != nil {
		t.Fatalf("report --json: %v", err)
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimRight(out, "\n")), &keys); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	assertKeySet(t, keys, map[string]bool{
		"v": true, "state": true, "rows": true, "stats": true,

		// #780 Phase 3 (RL-101): DD:533-542's new top-level keys plus RL-106's requests, always
		// present, so a reader never has to tell "absent" from "nothing matched".
		"definitions": true, "filters": true, "run_lines": true, "breakdowns": true,
		"unattributed": true, "totals": true, "rates": true, "coverage": true, "requests": true,
	}, out)
	assertNestedKeySet(t, keys["stats"], map[string]bool{
		"malformed": true, "dropped": true, "dropped_unexported": true,
	}, "stats")

	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(keys["rows"], &rows); err != nil {
		t.Fatalf("unmarshal rows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2", len(rows))
	}
	for i, row := range rows {
		assertNestedKeySetMap(t, row, map[string]bool{
			"agent": true, "step": true, "status": true, "duration_ms": true,
			"started": true, "model": true, "verb_ms": true, "instance_id": true,

			// #622 C6/C10. Listed even though this fixture measures nothing, because that is the
			// snapshot's whole claim: no key is optional, so an unmeasured step emits every one of
			// these as an explicit null rather than dropping it. An emitter that reverted to
			// omitempty would leave this fixture's rows eight keys wide and fail right here.
			"ctx_tokens_start": true, "ctx_tokens_end": true, "ctx_tokens_total": true,
			"ctx_used_pct": true, "cum_tokens_delta": true, "ctx_bound_tokens": true,
			"over_occupancy": true, "over_consumption": true, "consumption_state": true,
			"compacted_mid_step": true, "ctx_observed_stale": true, "bound_exceeds_window": true,
			"interrupted_trigger": true, "interrupted_observed_pct": true,

			// #668 K10, listed under the same claim: what the step generated is reported on every
			// row, and an unmeasured one spells all five as null rather than dropping them.
			"out_tokens": true, "think_tokens_est": true, "thinking_share": true,
			"peak_ctx_tokens": true, "subagent_tokens": true,

			// #679 F7, same claim: the two authoring-waste signals K10 ranks steps by are on every
			// row, null on a step that recorded none rather than dropped.
			"repeat_reads": true, "sessions": true,

			// #780 Phase 3 (RL-101, DD:544-557): every row gains these, always present and null
			// when absent. `model` stays; `profile` is the same value under an honest name.
			"kind": true, "step_id": true, "step_label": true, "step_title": true, "formula": true,
			"start_ts": true, "end_ts": true, "profile": true, "models": true, "cost": true,
		}, "rows["+string(rune('0'+i))+"]")
	}
	ltcAssertReportPhase3Shape(t, keys, rows)

	// json.Number refuses a JSON string, which is the exact failure an implementation that
	// marshalled the human row type would produce: every one of its fields is a display string.
	dto := decodeReport(t, out)
	var closed, open int
	for _, r := range dto.Rows {
		switch r.Status {
		case "closed":
			closed++
			if r.DurationMS.String() != "6388" {
				t.Errorf("closed row duration_ms = %s, want 6388", r.DurationMS)
			}
			if r.InstanceID != "i1" {
				t.Errorf("closed row instance_id = %q, want %q", r.InstanceID, "i1")
			}
		case "open":
			open++
			n, convErr := r.DurationMS.Int64()
			if convErr != nil {
				t.Errorf("open row duration_ms is not an integer: %v", convErr)
			}
			if n <= 0 {
				t.Errorf("open row duration_ms = %d, want elapsed-so-far > 0", n)
			}
		}
	}
	if closed != 1 || open != 1 {
		t.Errorf("got %d closed and %d open rows, want 1 of each", closed, open)
	}
}

// ltcCostObjectKeys is the key set of every cost object: a row's cost, a run line's, an
// unattributed line's and totals (DD:546).
var ltcCostObjectKeys = map[string]bool{
	"state": true, "reason": true, "settled_at": true, "total": true, "parts": true,
}

// ltcAssertReportPhase3Shape pins the #780 Phase 3 additions on the schema snapshot's fixture:
// one closed and one open row, written with no cost_rule and no instance_start, so nothing in it
// is owed a figure.
func ltcAssertReportPhase3Shape(t *testing.T, keys map[string]json.RawMessage, rows []map[string]json.RawMessage) {
	t.Helper()

	// Every row's cost: both rows read before_upgrade (an open row of a run whose
	// instance_start has no cost_rule is not owed, RL-102), with a null total and parts []
	// always, never null.
	for i, row := range rows {
		label := "rows[" + string(rune('0'+i)) + "]"
		var kind string
		if err := json.Unmarshal(row["kind"], &kind); err != nil || kind != "step" {
			t.Errorf("%s.kind = %s, want \"step\" (DD:544: run_line is only the improvement record's row)", label, ltcShow(row["kind"]))
		}
		raw, ok := row["cost"]
		if !ok {
			continue // the row key set above already failed on the missing key
		}
		ltcAssertNoFigureCost(t, raw, "before_upgrade", label+".cost")
	}

	// definitions: a fixed-key object whose every value is its named Go constant (RL-107).
	if raw, ok := keys["definitions"]; ok {
		var defs map[string]json.RawMessage
		if err := json.Unmarshal(raw, &defs); err != nil {
			t.Errorf("definitions is not an object: %v (%s)", err, raw)
		} else {
			want := map[string]string{
				"cost":         telemetryDefinitionCost,
				"at_close":     telemetryDefinitionAtClose,
				"step_label":   telemetryDefinitionStepLabel,
				"step_options": telemetryDefinitionStepOptions,
				"requests":     telemetryDefinitionRequests,
			}
			wantKeys := map[string]bool{}
			for k := range want {
				wantKeys[k] = true
			}
			assertNestedKeySetMap(t, defs, wantKeys, "definitions")
			for k, sentence := range want {
				var got string
				if err := json.Unmarshal(defs[k], &got); err != nil || got != sentence {
					t.Errorf("definitions.%s = %s, want the constant %q", k, defs[k], sentence)
				}
			}
		}
	}

	// filters: the applied values (unset strings "", unset since/until null) and options
	// (RL-97: agents, models, runs, run_lines string lists; steps objects), every list an array.
	if raw, ok := keys["filters"]; ok {
		var filters map[string]json.RawMessage
		if err := json.Unmarshal(raw, &filters); err != nil {
			t.Errorf("filters is not an object: %v (%s)", err, raw)
		} else {
			for _, k := range []string{"agent", "instance", "model", "step"} {
				if string(filters[k]) != `""` {
					t.Errorf("filters.%s = %s, want \"\" on an unfiltered read (F-n)", k, ltcShow(filters[k]))
				}
			}
			for _, k := range []string{"since", "until"} {
				if string(filters[k]) != "null" {
					t.Errorf("filters.%s = %s, want null on an unfiltered read (F-n)", k, ltcShow(filters[k]))
				}
			}
			if opts, ok := filters["options"]; !ok {
				t.Errorf("filters has no options key: %s", raw)
			} else {
				var options map[string]json.RawMessage
				if err := json.Unmarshal(opts, &options); err != nil {
					t.Errorf("filters.options is not an object: %v (%s)", err, opts)
				} else {
					assertNestedKeySetMap(t, options, map[string]bool{
						"agents": true, "models": true, "runs": true, "steps": true, "run_lines": true,
					}, "filters.options")
					for k, v := range options {
						ltcAssertArray(t, v, "filters.options."+k)
					}
				}
			}
		}
	}

	// breakdowns: the four lists, each an array, never null.
	if raw, ok := keys["breakdowns"]; ok {
		var b map[string]json.RawMessage
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Errorf("breakdowns is not an object: %v (%s)", err, raw)
		} else {
			assertNestedKeySetMap(t, b, map[string]bool{
				"by_step": true, "by_run": true, "by_agent": true, "by_model": true,
			}, "breakdowns")
			for k, v := range b {
				ltcAssertArray(t, v, "breakdowns."+k)
			}
		}
	}
	if raw, ok := keys["run_lines"]; ok {
		ltcAssertArray(t, raw, "run_lines")
	}
	if raw, ok := keys["unattributed"]; ok {
		ltcAssertArray(t, raw, "unattributed")
	}

	// totals: the same cost object as a row. Rows matched but none contributes a figure,
	// so it reads before_upgrade with a null total, never "$0 exact".
	if raw, ok := keys["totals"]; ok {
		ltcAssertNoFigureCost(t, raw, "before_upgrade", "totals")
	}

	// rates: as_of and the reported models present that have no rate (DD:537).
	if raw, ok := keys["rates"]; ok {
		var rates map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rates); err != nil {
			t.Errorf("rates is not an object: %v (%s)", err, raw)
		} else {
			assertNestedKeySetMap(t, rates, map[string]bool{"as_of": true, "no_rate_models": true}, "rates")
			if v, ok := rates["no_rate_models"]; ok {
				ltcAssertArray(t, v, "rates.no_rate_models")
			}
		}
	}

	// coverage: its key list, every key always present; read_finished true on a complete read
	// (RL-104); retention a list (RL-110).
	if raw, ok := keys["coverage"]; ok {
		ltcAssertCoverageShape(t, raw)
	}

	// requests: [] without --requests, not null and not absent (RL-106).
	if raw, ok := keys["requests"]; ok && strings.TrimSpace(string(raw)) != "[]" {
		t.Errorf("requests = %s, want [] without --requests (RL-106)", raw)
	}
}

// ltcAssertNoFigureCost checks a cost object that carries no figure: the given state, a null
// total, and parts [].
func ltcAssertNoFigureCost(t *testing.T, raw json.RawMessage, wantState, label string) {
	t.Helper()
	var cost map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cost); err != nil {
		t.Errorf("%s is not an object: %v (%s)", label, err, raw)
		return
	}
	assertNestedKeySetMap(t, cost, ltcCostObjectKeys, label)
	var state string
	if err := json.Unmarshal(cost["state"], &state); err != nil || state != wantState {
		t.Errorf("%s.state = %s, want %q", label, ltcShow(cost["state"]), wantState)
	}
	if string(cost["total"]) != "null" {
		t.Errorf("%s.total = %s, want null: nothing in this fixture is owed a figure", label, ltcShow(cost["total"]))
	}
	if strings.TrimSpace(string(cost["parts"])) != "[]" {
		t.Errorf("%s.parts = %s, want [] (Z-2: parts is [] always, total is the nullable leaf)", label, ltcShow(cost["parts"]))
	}
}

// ltcAssertCoverageShape pins coverage's key list and the retention entry
// shape (RL-110).
func ltcAssertCoverageShape(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var cov map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cov); err != nil {
		t.Errorf("coverage is not an object: %v (%s)", err, raw)
		return
	}
	assertNestedKeySetMap(t, cov, map[string]bool{
		"scopes_by_state": true, "pending_scopes": true, "oldest_pending_age_ms": true,
		"no_figure_by_reason": true, "oldest_retained_ts": true, "before_upgrade_steps": true,
		"unclosed_steps_in_continued_runs": true, "recording_off_intervals": true,
		"headless_unattributed_sessions": true, "one_sided_sessions": true, "unrecognised_ids": true,
		"cells_without_endpoint": true, "not_computed_scopes": true, "over_cap_scopes": true,
		"superseded_commits": true, "roster_read": true, "read_finished": true, "retention": true,
	}, "coverage")
	if string(cov["read_finished"]) != "true" {
		t.Errorf("coverage.read_finished = %s, want true on a read that finished (RL-104)", ltcShow(cov["read_finished"]))
	}
	if string(cov["roster_read"]) != "true" {
		t.Errorf("coverage.roster_read = %s, want true: agents.json is readable (RL-94)", ltcShow(cov["roster_read"]))
	}
	if v, ok := cov["scopes_by_state"]; ok {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(v, &m); err != nil {
			t.Errorf("coverage.scopes_by_state is not an object: %v (%s)", err, v)
		} else {
			// The seven cost states of RL-13.
			assertNestedKeySetMap(t, m, map[string]bool{
				"exact": true, "settling": true, "open": true, "before_upgrade": true,
				"partial": true, "unverified": true, "unmeasured": true,
			}, "coverage.scopes_by_state")
		}
	}
	if v, ok := cov["no_figure_by_reason"]; ok {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(v, &m); err != nil {
			t.Errorf("coverage.no_figure_by_reason is not an object: %v (%s)", err, v)
		} else {
			// The seven reason codes of RL-13 (five stored, two read only).
			assertNestedKeySetMap(t, m, map[string]bool{
				telemetry.CostReasonTranscriptExpired: true, telemetry.CostReasonNoOpening: true,
				telemetry.CostReasonOpenedBeforeRecording: true, telemetry.CostReasonUnverifiedShape: true,
				telemetry.CostReasonForcedHorizon: true, telemetry.CostReasonTranscriptNotFound: true,
				telemetry.CostReasonHistoryExpired: true,
			}, "coverage.no_figure_by_reason")
		}
	}
	if v, ok := cov["retention"]; ok {
		ltcAssertArray(t, v, "coverage.retention")
		var entries []map[string]json.RawMessage
		if err := json.Unmarshal(v, &entries); err == nil {
			for i, e := range entries {
				ltcAssertRetentionEntryShape(t, e, "coverage.retention["+strconv.Itoa(i)+"]")
			}
		}
	}
}

// ltcAssertRetentionEntryShape pins one coverage.retention entry: agent, steps (with the
// unexported count) and cost (without it), and history_expired_scopes (RL-110).
func ltcAssertRetentionEntryShape(t *testing.T, e map[string]json.RawMessage, label string) {
	t.Helper()
	assertNestedKeySetMap(t, e, map[string]bool{
		"agent": true, "steps": true, "cost": true, "history_expired_scopes": true,
	}, label)
	common := map[string]bool{
		"deleted_by_age_records": true, "deleted_by_guard_records": true, "guard_hits": true,
		"oldest_retained_ts": true,
	}
	steps := map[string]bool{"deleted_unexported_records": true}
	for k := range common {
		steps[k] = true
	}
	if v, ok := e["steps"]; ok {
		assertNestedKeySet(t, v, steps, label+".steps")
	}
	if v, ok := e["cost"]; ok {
		assertNestedKeySet(t, v, common, label+".cost")
	}
}

// ltcAssertArray fails unless raw is a JSON array (an empty one included); null is not an array.
func ltcAssertArray(t *testing.T, raw json.RawMessage, label string) {
	t.Helper()
	var arr []json.RawMessage
	s := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(s, "[") || json.Unmarshal(raw, &arr) != nil {
		t.Errorf("%s = %s, want a JSON array (never null)", label, ltcShow(raw))
	}
}

// ltcShow renders an absent raw value as <absent>, so a message tells it apart from null.
func ltcShow(raw json.RawMessage) string {
	if raw == nil {
		return "<absent>"
	}
	return string(raw)
}

func TestTelemetryReportJSON_CorruptRecordsReportStats(t *testing.T) {
	// Two unparseable lines and one blank; a blank line is deliberately not counted as loss.
	const corrupt = "{ not json\n\n{\"v\":1,\"event\":\n"

	seedCorrupt := func(t *testing.T, root string, withCursor bool) {
		t.Helper()
		dir := config.TelemetryDir(root)
		if err := os.MkdirAll(filepath.Join(dir, "steps"), 0o755); err != nil {
			t.Fatalf("mkdir steps: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "steps", "manager.jsonl"), []byte(corrupt), 0o644); err != nil {
			t.Fatalf("write corrupt log: %v", err)
		}
		if withCursor {
			cursor := `{"last_exported_digest":"","exported_total":0,` +
				`"dropped_total":7,"dropped_unexported_total":3,` +
				`"updated_at":"2026-07-27T00:00:00.000Z"}`
			if err := os.WriteFile(filepath.Join(dir, ".cursor-manager"), []byte(cursor), 0o644); err != nil {
				t.Fatalf("write cursor: %v", err)
			}
		}
	}

	t.Run("every line corrupt is not an empty success", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		enableTelemetryJSON(t)
		seedCorrupt(t, root, false)

		out, err := runTelemetryJSON(t, "report")
		if err != nil {
			t.Fatalf("report --json: %v", err)
		}
		dto := decodeReport(t, out)
		if dto.Stats.Malformed != 2 {
			t.Errorf("stats.malformed = %d, want 2", dto.Stats.Malformed)
		}
		if len(dto.Rows) != 0 {
			t.Errorf("len(rows) = %d, want 0", len(dto.Rows))
		}
		if dto.State == "ok" {
			t.Error(`state = "ok" for a log whose every line is unreadable; "no records yet" is ` +
				"exactly the wrong thing to tell an operator whose records exist but cannot be read")
		}
		if strings.Contains(out, "No step records yet") {
			t.Error("the JSON payload carries the human formatter's prose")
		}
	})

	t.Run("drops and malformed lines are counted separately", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		enableTelemetryJSON(t)
		seedCorrupt(t, root, true)

		out, err := runTelemetryJSON(t, "report")
		if err != nil {
			t.Fatalf("report --json: %v", err)
		}
		dto := decodeReport(t, out)
		if dto.Stats.Malformed != 2 {
			t.Errorf("stats.malformed = %d, want 2", dto.Stats.Malformed)
		}
		if dto.Stats.Dropped != 7 {
			t.Errorf("stats.dropped = %d, want 7 — a malformed line is not a drop", dto.Stats.Dropped)
		}
		if dto.Stats.DroppedUnexported != 3 {
			t.Errorf("stats.dropped_unexported = %d, want 3", dto.Stats.DroppedUnexported)
		}
	})

	t.Run("loss is reported alongside data, not only instead of it", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		enableTelemetryJSON(t)
		seedCorrupt(t, root, false)

		// Appended after the corrupt bytes, so one good row and the loss coexist.
		for _, ev := range []telemetry.StepEvent{
			{
				V: telemetry.SchemaVersion, Event: telemetry.EventStepStart,
				TS: "2026-07-22T18:31:04.112Z", Agent: "manager", InstanceID: "i1",
				StepID: "s1", StepTitle: "Phase 1", Verb: "prime", VerbMS: 3,
			},
			{
				V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd,
				TS: "2026-07-22T18:31:10.500Z", Agent: "manager", InstanceID: "i1",
				StepID: "s1", StepTitle: "Phase 1", Verb: "done", VerbMS: 4,
				DurationMS: 6388, Status: telemetry.StatusClosed,
			},
		} {
			if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
				t.Fatalf("AppendEvent: %v", err)
			}
		}

		out, err := runTelemetryJSON(t, "report")
		if err != nil {
			t.Fatalf("report --json: %v", err)
		}
		dto := decodeReport(t, out)
		if len(dto.Rows) != 1 {
			t.Errorf("len(rows) = %d, want 1", len(dto.Rows))
		}
		if dto.Stats.Malformed != 2 {
			t.Errorf("stats.malformed = %d, want 2 alongside the readable row", dto.Stats.Malformed)
		}
	})
}

// TestResetReportFlags_CoversEveryRegisteredFlag stops the reset helper from silently falling
// behind the flag set. telemetryCmd is a package-level singleton and this file sorts ahead of
// every other telemetry test file, so an uncleared flag reroutes their assertions.
func TestResetReportFlags_CoversEveryRegisteredFlag(t *testing.T) {
	dirty := map[string]string{
		"instance": "i", "agent": "a", "export": "true", "json": "true",
		"formula": "f", "surface": "b", "before": "x", "after": "y",
		"verify-input-digest": "d", "fidelity": "x=1/0",

		// #780 Phase 3 (G3.1, B2-18): the report's four filters and --requests.
		"model": "m", "step": "f/s", "since": "2026-01-01T00:00:00Z", "until": "2026-02-01T00:00:00Z",
		"requests": "true",
	}
	// A dirty flag that this test fails on before resetReportFlags runs would otherwise leak into
	// every later test of the package (a leaked --json reroutes them all), so every registered flag
	// is put back to its default at the end whatever happens above it.
	t.Cleanup(ltcRestoreFlagDefaults)
	for name, value := range dirty {
		if err := telemetryCmd.Flags().Set(name, value); err != nil {
			t.Fatalf("dirty --%s: %v", name, err)
		}
	}

	resetReportFlags(t)

	telemetryCmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Value.String() != f.DefValue {
			t.Errorf("resetReportFlags leaves --%s = %q, want its default %q; every flag "+
				"registered on the shared command must be restored or it leaks into the next test",
				f.Name, f.Value.String(), f.DefValue)
		}
	})

	// The loop above only checks the flags this map dirtied: a flag registered later and missed
	// from the map is never set, so it is trivially at its default and the loop passes. Counting
	// closes that (spec L6083-6085): every registered flag must have an entry here.
	registered := 0
	telemetryCmd.Flags().VisitAll(func(*pflag.Flag) { registered++ })
	if len(dirty) != registered {
		t.Errorf("the dirty map names %d flags but telemetryCmd registers %d; every registered flag "+
			"must be dirtied here, or a flag resetReportFlags misses passes this test unnoticed",
			len(dirty), registered)
	}
}

// ltcRestoreFlagDefaults puts every flag registered on the shared telemetryCmd back to its
// default. It is a safety net for a test that fails before resetReportFlags runs.
func ltcRestoreFlagDefaults() {
	telemetryCmd.Flags().VisitAll(func(f *pflag.Flag) {
		_ = f.Value.Set(f.DefValue)
		f.Changed = false
	})
}

// TestTelemetryHumanPathUnchangedByDefaultFlag is the direct pin for the promise that the
// existing surface is untouched: registering a flag must not change what happens without it.
func TestTelemetryHumanPathUnchangedByDefaultFlag(t *testing.T) {
	root := setupTestFactoryForFidelity(t)
	t.Chdir(root)
	resetReportFlags(t)

	out := captureStdout(t, func() {
		if err := runTelemetry(telemetryCmd, []string{"status"}); err != nil {
			t.Fatalf("human status: %v", err)
		}
	})
	if !strings.Contains(out, "telemetry: off") {
		t.Errorf("stdout = %q, want the human line %q", out, "telemetry: off")
	}
	if strings.Contains(out, `"v":1`) {
		t.Errorf("the human path emitted JSON; --json must default to false:\n%s", out)
	}
}

func assertKeySet(t *testing.T, keys map[string]json.RawMessage, want map[string]bool, out string) {
	t.Helper()
	if len(keys) != len(want) {
		t.Errorf("key count = %d (%v), want %d (%v)", len(keys), keysOf(keys), len(want), keysOf(wantSet(want)))
	}
	for k := range want {
		if _, ok := keys[k]; !ok {
			t.Errorf("missing key %q in output %q", k, out)
		}
	}
	for k := range keys {
		if !want[k] {
			t.Errorf("unexpected key %q in output %q", k, out)
		}
	}
}

func assertNestedKeySet(t *testing.T, raw json.RawMessage, want map[string]bool, label string) {
	t.Helper()
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal %s: %v", label, err)
	}
	assertNestedKeySetMap(t, got, want, label)
}

func assertNestedKeySetMap(t *testing.T, got map[string]json.RawMessage, want map[string]bool, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s key count = %d (%v), want %d (%v)", label, len(got), keysOf(got), len(want), keysOf(wantSet(want)))
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("%s missing key %q", label, k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("%s has unexpected key %q", label, k)
		}
	}
}

// TestReadSurfaceCarriesRepeatReadsAndSessions pins that both JSON read surfaces expose the repeat_reads
// and sessions figures a step records, so a consumer reading the JSON can see them: telemetryReportRowJSON
// (the report row) and bandRowJSON (the band row). Marshalling a zero row of each and checking for the
// keys proves the surface carries them.
func TestReadSurfaceCarriesRepeatReadsAndSessions(t *testing.T) {
	assertHasKeys := func(t *testing.T, label string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", label, err)
		}
		out := string(b)
		for _, key := range []string{`"repeat_reads"`, `"sessions"`} {
			if !strings.Contains(out, key) {
				t.Errorf("%s JSON is missing key %s; a consumer cannot read that figure:\n%s", label, key, out)
			}
		}
	}

	assertHasKeys(t, "telemetryReportRowJSON", telemetryReportRowJSON{})
	assertHasKeys(t, "bandRowJSON", bandRowJSON{})
}
