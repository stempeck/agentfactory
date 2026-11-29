package telemetryview

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// thinkTokensLeaves walks a decoded generic JSON value and returns every `think_tokens` leaf as
// "<path>=<value>" so two documents can be compared leaf by leaf. A leaf that is missing from one
// side shows up as a path present in only one list.
func thinkTokensLeaves(v interface{}, path string, out *[]string) {
	switch x := v.(type) {
	case map[string]interface{}:
		for k, c := range x {
			p := path + "." + k
			if k == "think_tokens" {
				*out = append(*out, p+"="+renderLeaf(c))
				continue
			}
			thinkTokensLeaves(c, p, out)
		}
	case []interface{}:
		for i, c := range x {
			thinkTokensLeaves(c, path+"["+itoa(i)+"]", out)
		}
	}
}

func renderLeaf(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

// The cost figure is carried at ten places in the report payload. In the root each is a *int64
// because "no request reported a thinking figure" is a different statement from "thinking
// consumed 0 tokens"; a plain int64 in the mirror decodes the first into the second and
// re-encodes it as 0.
const thinkTokensPayload = `{
 "v": 1, "state": "ok",
 "rows": [{"agent": "a", "cost": {"state": "exact", "reason": null, "settled_at": null,
   "total": {"in_tokens": 1, "out_tokens": 2, "think_tokens": null, "cache_read_tokens": 0, "cache_write_tokens": 0, "requests": 1, "usd": null, "rate_state": "x", "after_as_of": false, "via_gateway": false,
             "usd_by_class": {"in": null, "out": null, "cache_read": null, "cache_write_5m": null, "cache_write_1h": null}},
   "parts": [{"part": "own", "reported_model": "m", "think_tokens": null}, {"part": "subagent", "reported_model": "m", "think_tokens": 0}, {"part": "grading", "reported_model": "m", "think_tokens": 7}]}}],
 "run_lines": [{"agent": "a", "instance_id": "i", "scope": "s", "cost": {"state": "exact", "total": {"think_tokens": null}, "parts": []}}],
 "unattributed": [{"worktree": "w", "cost": {"state": "exact", "total": {"think_tokens": null}, "parts": []}}],
 "totals": {"state": "exact", "total": {"think_tokens": null}, "parts": []},
 "breakdowns": {
  "by_agent": [{"agent": "a", "think_tokens": null, "models": [{"reported_model": "m", "think_tokens": null}]}],
  "by_model": [{"reported_model": "m", "think_tokens": null}],
  "by_run": [{"instance_id": "i", "agent": "a", "think_tokens": null,
              "models": [{"reported_model": "m", "think_tokens": null}],
              "steps": {"think_tokens": null},
              "lines": [{"scope": "s", "think_tokens": null}],
              "grading": {"think_tokens": null}}],
  "by_step": [{"formula": "f", "step_label": "l", "think_tokens": null}]},
 "requests": [{"message_id": "m", "think_tokens": null}]
}`

func TestTelemetryView_ThinkTokensNullSurvivesReportRoundTrip(t *testing.T) {
	var dto ReportDTO
	if err := json.Unmarshal([]byte(thinkTokensPayload), &dto); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}

	var in, got interface{}
	if err := json.Unmarshal([]byte(thinkTokensPayload), &in); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	var want, have []string
	thinkTokensLeaves(in, "$", &want)
	thinkTokensLeaves(got, "$", &have)
	sort.Strings(want)
	sort.Strings(have)

	// The literal exercises every site, so a mirror that grows an eleventh think_tokens field or
	// loses one changes this count rather than passing quietly.
	if len(want) != 17 {
		t.Fatalf("payload carries %d think_tokens leaves, want 17 (fixture drifted): %v", len(want), want)
	}
	if !reflect.DeepEqual(want, have) {
		t.Errorf("think_tokens did not survive decode+re-encode\n sent: %s\n back: %s",
			strings.Join(want, "\n       "), strings.Join(have, "\n       "))
	}
}
