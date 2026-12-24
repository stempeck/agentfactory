package decision

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestEncodeSweep_InitialisesThreadsAtCursor(t *testing.T) {
	t.Run("nil thread ids encode as an empty array", func(t *testing.T) {
		desc, err := EncodeSweep(SweepRecord{MailThrough: "2026-12-14T10:00:00.000000Z", ThreadsThrough: "2026-12-14T09:59:00.000001Z"})
		if err != nil {
			t.Fatalf("EncodeSweep: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(desc), &raw); err != nil {
			t.Fatalf("sweep record is not one JSON object: %v (%q)", err, desc)
		}
		if got := string(raw["threads_at_cursor"]); got != "[]" {
			t.Errorf("threads_at_cursor = %q, want %q (record %s)", got, "[]", desc)
		}
		if got := string(raw["threads_through"]); got != `"2026-12-14T09:59:00.000001Z"` {
			t.Errorf("threads_through = %q, want %q (record %s)", got, `"2026-12-14T09:59:00.000001Z"`, desc)
		}

		params, err := SweepParams(SweepRecord{})
		if err != nil {
			t.Fatalf("SweepParams: %v", err)
		}
		var paramsRaw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(params.Description), &paramsRaw); err != nil {
			t.Fatalf("SweepParams description is not one JSON object: %v", err)
		}
		if got := string(paramsRaw["threads_at_cursor"]); got != "[]" {
			t.Errorf("SweepParams threads_at_cursor = %q, want %q (record %s)", got, "[]", params.Description)
		}
	})

	t.Run("the thread pair round-trips", func(t *testing.T) {
		in := SweepRecord{
			MailThrough:     "2026-12-14T10:00:00.000000Z",
			MailAtCursor:    []string{"mem-3"},
			ThreadsThrough:  "2026-12-14T09:59:00.000001Z",
			ThreadsAtCursor: []string{"mem-8", "mem-9"},
		}
		desc, err := EncodeSweep(in)
		if err != nil {
			t.Fatalf("EncodeSweep: %v", err)
		}
		out, err := DecodeSweep(desc)
		if err != nil {
			t.Fatalf("DecodeSweep: %v", err)
		}
		if out.ThreadsThrough != in.ThreadsThrough || !reflect.DeepEqual(out.ThreadsAtCursor, in.ThreadsAtCursor) {
			t.Errorf("decoded thread pair = %q/%v, want %q/%v (record %s)", out.ThreadsThrough, out.ThreadsAtCursor, in.ThreadsThrough, in.ThreadsAtCursor, desc)
		}
	})
}
