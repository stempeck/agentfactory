package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// Records captured from logs written by a binary that predates #668. They are byte literals
// rather than marshalled structs on purpose: a fixture built by marshalling the CURRENT struct
// re-derives its expectation from the thing under test and would agree with any change at all.
//
// Key order is Go struct declaration order, which is what encoding/json emits.
const (
	// A fully measured step_end: every optional key present, which is what proves a new field
	// cannot displace or reorder an existing one.
	preTokenomicsMeasuredRecord = `{"v":1,"event":"step_end","ts":"2026-07-22T18:31:04.112Z",` +
		`"agent":"design-v7","worktree_id":"wt-03478d","formula":"design-v7",` +
		`"instance_id":"af-329-instance","step_id":"phase2-analysis","step_seq":7,` +
		`"step_title":"Phase 2: analysis","session_id":"5f2c1d90-0000-4000-8000-000000000001",` +
		`"model":"fable-5","model_source":"models_json","verb":"done","verb_ms":42,` +
		`"ctx_used_pct":37.5,"ctx_tokens_used":75000,"ctx_tokens_total":200000,` +
		`"ctx_observed_at":"2026-07-22T18:31:02Z","cum_tokens":412000,` +
		`"duration_ms":6388,"status":"closed","ctx_tokens_start":21000,` +
		`"cum_tokens_delta":54000,"ctx_bound_tokens":200000}`

	// A record from before anything measured occupancy — the shape most of a retained backlog
	// is actually in, and the one a field missing omitempty grows a key on.
	preTokenomicsUnmeasuredRecord = `{"v":1,"event":"step_start","ts":"2026-07-19T09:02:11.004Z",` +
		`"agent":"manager","worktree_id":"","formula":"bootstrap","instance_id":"af-1-instance",` +
		`"step_id":"kickoff","step_seq":1,"step_title":"Kickoff","session_id":"",` +
		`"model":"","model_source":"unknown","verb":"prime","verb_ms":7}`

	// An instance_start, the kind the formula digest rides on.
	preTokenomicsInstanceStartRecord = `{"v":1,"event":"instance_start","ts":"2026-07-19T09:02:10.500Z",` +
		`"agent":"manager","worktree_id":"","formula":"bootstrap","instance_id":"af-1-instance",` +
		`"step_id":"","step_seq":0,"step_title":"","session_id":"","model":"fable-5",` +
		`"model_source":"models_json","verb":"sling","verb_ms":31}`

	// A step_end as written after #678 landed: the generation scalars, host version and effort
	// level that the at-close pass stamps. Captured against the struct as it stood before the
	// cost fields, so a cost field missing omitempty grows a key here too.
	post678StepEndRecord = `{"v":1,"event":"step_end","ts":"2026-11-18T10:14:52.631Z",` +
		`"agent":"fable-implement","worktree_id":"wt-5a17c0","formula":"fable-implement",` +
		`"instance_id":"af-771-instance","step_id":"phase-6-green","step_seq":17,` +
		`"step_title":"Phase 6: Minimal implementation (GREEN) with retry",` +
		`"session_id":"5f2c1d90-0000-4000-8000-000000000002","model":"claude-opus-5-5",` +
		`"model_source":"models_json","verb":"done","verb_ms":38,` +
		`"ctx_used_pct":41.2,"ctx_tokens_used":82400,"ctx_tokens_total":200000,` +
		`"ctx_observed_at":"2026-11-18T10:14:50Z","cum_tokens":1904000,` +
		`"duration_ms":412881,"status":"closed","ctx_tokens_start":30100,` +
		`"cum_tokens_delta":311000,"ctx_bound_tokens":200000,` +
		`"out_tokens":18422,"think_tokens":6105,"in_tokens":91,` +
		`"cache_read_tokens":2810442,"cache_creation_tokens":64110,` +
		`"subagent_launches":2,"workflow_launches":0,"repeat_reads":3,"gate_flags":0,` +
		`"host_version":"2.1.322","effort_level":"high"}`

	// An instance_start as written after #678: the provenance stamps and the sling digest.
	post678InstanceStartRecord = `{"v":1,"event":"instance_start","ts":"2026-11-18T09:58:03.207Z",` +
		`"agent":"fable-implement","worktree_id":"wt-5a17c0","formula":"fable-implement",` +
		`"instance_id":"af-771-instance","step_id":"","step_seq":0,"step_title":"",` +
		`"session_id":"","model":"claude-opus-5-5","model_source":"models_json",` +
		`"verb":"sling","verb_ms":44,"formula_digest":"9c1e0b7a4f2d6e38",` +
		`"af_version":"0.31.0","af_commit":"e5ba4bf3","tokenomics_state":"on",` +
		`"checkout_commit":"e5ba4bf3","sling_digest":"3b8f1a0c92d4e7a5"}`
)

// TestExistingRecordsByteStable is the guard on the digest-bookmark invariant StepEvent's doc states.
//
// recordDigest (store.go) is the export cursor's bookmark, and it is computed from the
// RE-MARSHALLED struct while the value it is compared against was persisted by whichever binary
// wrote it last. So a record written before a field existed has to re-marshal to the same bytes
// after the upgrade. A field added without `omitempty` breaks that silently: it serialises as an
// explicit null or a 0 on every old record, every digest moves, the persisted bookmark matches
// nothing, and store.go's "a bookmark it cannot find can only be older than everything present"
// arm re-exports the entire retained backlog once.
//
// go build and go vet stay silent for that mistake. This test is what does not.
func TestExistingRecordsByteStable(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"a fully measured step_end", preTokenomicsMeasuredRecord},
		{"a step_start that measured nothing", preTokenomicsUnmeasuredRecord},
		{"an instance_start", preTokenomicsInstanceStartRecord},
		{"a step_end written after #678", post678StepEndRecord},
		{"an instance_start written after #678", post678InstanceStartRecord},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ev StepEvent
			if err := json.Unmarshal([]byte(tc.raw), &ev); err != nil {
				t.Fatalf("decoding a record this binary must still be able to read: %v", err)
			}
			got, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("re-marshalling: %v", err)
			}
			if string(got) != tc.raw {
				t.Errorf("a record written before this schema addition did not re-marshal to identical "+
					"bytes, so its recordDigest moves and the whole retained backlog re-exports once.\n"+
					"Every new field must be tagged omitempty.\nwant: %s\ngot:  %s", tc.raw, got)
			}

			// The bookmark itself, stated as the invariant rather than as a magic constant: the
			// digest this binary computes from the decoded record must equal the digest of the
			// bytes that are actually on disk.
			sum := sha256.Sum256([]byte(tc.raw))
			if want := hex.EncodeToString(sum[:16]); recordDigest(ev) != want {
				t.Errorf("recordDigest(decoded) = %s, but the on-disk bytes digest to %s; "+
					"an export cursor holding the second value would fail to find its own bookmark",
					recordDigest(ev), want)
			}
		})
	}
}

// preTokenomicsKeys is the record's key set as it stood before #668, spelled out as the historical
// fact it is. It must NOT be derived from allowlist: allowlist grows with the schema, and a
// pre-#668 record is precisely the thing that does not have the new keys.
//
// It overlaps event_test.go's alwaysPresentKeys by fifteen entries and is deliberately not merged
// with it. That list is "keys every record carries whatever its kind"; this one is "the key set as
// of one moment in history". They agree today by coincidence of schema, not by definition, and a
// merge would make the next additive change quietly rewrite history.
var preTokenomicsKeys = []string{
	"v", "event", "ts", "agent", "worktree_id", "formula", "instance_id",
	"step_id", "step_seq", "step_title", "session_id", "model", "model_source",
	"verb", "verb_ms",
	"ctx_used_pct", "ctx_tokens_used", "ctx_tokens_total", "ctx_observed_at", "cum_tokens",
	"duration_ms", "status", "ctx_tokens_start", "cum_tokens_delta", "ctx_bound_tokens",
}

// TestExistingRecordsByteStableIsNotVacuous proves the fixtures above would actually catch the
// mistake they exist for. A byte-stability fixture only proves stability for the keys it contains,
// so one that silently stopped covering the optional fields would keep passing forever.
func TestExistingRecordsByteStableIsNotVacuous(t *testing.T) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(preTokenomicsMeasuredRecord), &keys); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	for _, k := range preTokenomicsKeys {
		if _, present := keys[k]; !present {
			t.Errorf("the measured fixture omits %q, so it cannot prove that key stays byte-stable", k)
		}
	}
	if len(keys) != len(preTokenomicsKeys) {
		t.Errorf("the measured fixture carries %d keys, want the %d that existed before #668",
			len(keys), len(preTokenomicsKeys))
	}
	assertPost678KeysPinned(t)
}

// The post-#678 key sets, spelled out by hand for the same reason as preTokenomicsKeys: the
// literals above prove stability only for the keys they carry, and these lists are what notices a
// literal that quietly stopped carrying out_tokens, think_tokens, host_version, effort_level or
// sling_digest.
var (
	post678StepEndKeys = []string{
		"v", "event", "ts", "agent", "worktree_id", "formula", "instance_id",
		"step_id", "step_seq", "step_title", "session_id", "model", "model_source",
		"verb", "verb_ms",
		"ctx_used_pct", "ctx_tokens_used", "ctx_tokens_total", "ctx_observed_at", "cum_tokens",
		"duration_ms", "status", "ctx_tokens_start", "cum_tokens_delta", "ctx_bound_tokens",
		"out_tokens", "think_tokens", "in_tokens", "cache_read_tokens", "cache_creation_tokens",
		"subagent_launches", "workflow_launches", "repeat_reads", "gate_flags",
		"host_version", "effort_level",
	}
	post678InstanceStartKeys = []string{
		"v", "event", "ts", "agent", "worktree_id", "formula", "instance_id",
		"step_id", "step_seq", "step_title", "session_id", "model", "model_source",
		"verb", "verb_ms",
		"formula_digest", "af_version", "af_commit", "tokenomics_state", "checkout_commit",
		"sling_digest",
	}
)

func assertPost678KeysPinned(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		keys []string
	}{
		{"post-#678 step_end", post678StepEndRecord, post678StepEndKeys},
		{"post-#678 instance_start", post678InstanceStartRecord, post678InstanceStartKeys},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.raw), &keys); err != nil {
				t.Fatalf("decoding: %v", err)
			}
			for _, k := range tc.keys {
				if _, present := keys[k]; !present {
					t.Errorf("the fixture omits %q, so it cannot prove that key stays byte-stable", k)
				}
			}
			if len(keys) != len(tc.keys) {
				t.Errorf("the fixture carries %d keys, want the %d listed by hand", len(keys), len(tc.keys))
			}
		})
	}
}
