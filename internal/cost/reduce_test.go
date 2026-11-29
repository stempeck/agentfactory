package cost

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

const (
	markerPlain   = "[Request interrupted by user]"
	markerToolUse = "[Request interrupted by user for tool use]"
)

func TestReducerPerFieldMaxAcrossCopies(t *testing.T) {
	a := usageOf(0, 8, 0, 100, 0)
	b := usageOf(0, 2880, 0, 0, 90)
	b["output_tokens_details"] = map[string]any{"thinking_tokens": 40}
	s := ScanTranscripts([]Transcript{
		{Name: "s/subagents/agent-a.jsonl", Session: "s", Part: telemetry.PartSubagent,
			R: jsonl(t, prompt("2026-11-03T10:00:00.000Z"), assistant("msg_x", "2026-11-03T10:00:01.000Z", "claude-test", "", a))},
		{Name: "s/subagents/agent-b.jsonl", Session: "s", Part: telemetry.PartSubagent,
			R: jsonl(t, prompt("2026-11-03T10:00:00.500Z"), assistant("msg_x", "2026-11-03T10:00:04.000Z", "claude-test", "tool_use", b))},
	})
	r := requestByID(t, s, "msg_x")
	want := Usage{Output: 2880, CacheWrite5m: 100, CacheWrite1h: 90, Thinking: 40, ThinkingMeasured: true}
	if r.Usage != want {
		t.Errorf("usage %+v, want %+v (each field maximised over every copy on its own)", r.Usage, want)
	}
	if r.Usage.CacheCreation() != 190 {
		t.Errorf("cache creation %d, want 190 = 5m 100 + 1h 90 (RL-23)", r.Usage.CacheCreation())
	}

	noSplit := usageOf(0, 1, 0, 0, 0)
	delete(noSplit, "cache_creation")
	noSplit["cache_creation_input_tokens"] = 50
	s = ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_y", "2026-11-03T10:00:01.000Z", "claude-test", "end_turn", noSplit))))
	if got := requestByID(t, s, "msg_y").Usage; got.CacheWrite5m != 50 || got.CacheWrite1h != 0 {
		t.Errorf("a record with no cache_creation object split as 5m %d / 1h %d, want 50 / 0", got.CacheWrite5m, got.CacheWrite1h)
	}

	t.Run("corpus", func(t *testing.T) {
		s := ScanTranscripts(corpusTree(t, "synthetic_cache_split", syntheticCacheSplitSession))
		r := requestByID(t, s, "msg_synthetic_split")
		if r.Usage.CacheWrite5m != 100 || r.Usage.CacheWrite1h != 90 || r.Usage.CacheCreation() != 190 {
			t.Errorf("synthetic split copies reduced to 5m %d, 1h %d; want 100, 90", r.Usage.CacheWrite5m, r.Usage.CacheWrite1h)
		}
		if r := requestByID(t, s, "msg_synthetic_nosplit"); r.Usage.CacheWrite5m != 50 || r.Usage.CacheWrite1h != 0 {
			t.Errorf("a record without cache_creation reduced to 5m %d, 1h %d; want 50, 0", r.Usage.CacheWrite5m, r.Usage.CacheWrite1h)
		}
		fork := ScanTranscripts(corpusTree(t, "fork_tree", forkSession))
		if got := requestByID(t, fork, forkDivergentID).Usage.Output; got != forkDivergentOutput {
			t.Errorf("the divergent fork copy reduced to output %d, want the maximum %d", got, forkDivergentOutput)
		}
	})
}

func TestReducerShapeCheck(t *testing.T) {
	clean := assistant("msg_clean", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", usageOf(1, 2, 3, 4, 5))
	if s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, clean))); len(s.Faults) != 0 {
		t.Errorf("a clean record raised faults %v", faultKinds(s))
	}

	noID := assistant("", "2026-11-03T10:00:01.000Z", "claude-test", "end_turn", usageOf(9, 9, 0, 0, 0))
	delete(noID["message"].(map[string]any), "id")
	s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, clean, noID)))
	if !slices.Equal(faultKinds(s), []string{FaultNoMessageID}) {
		t.Errorf("a usage record without a message id raised %v, want [%s]", faultKinds(s), FaultNoMessageID)
	} else if want := mustTime(t, "2026-11-03T10:00:01.000Z"); !s.Faults[0].At.Equal(want) {
		t.Errorf("the fault is stamped %v, want the record's own instant %v", s.Faults[0].At, want)
	}
	if len(s.Requests) != 1 {
		t.Errorf("a record without a message id became a request (%d requests, want 1)", len(s.Requests))
	}

	iter := usageOf(10, 20, 30, 40, 0)
	iter["iterations"] = []any{map[string]any{"input_tokens": 10, "output_tokens": 19, "cache_read_input_tokens": 30, "cache_creation_input_tokens": 40}}
	s = ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_iter", "2026-11-03T10:00:02.000Z", "claude-test", "end_turn", iter))))
	if !slices.Equal(faultKinds(s), []string{FaultIterations}) {
		t.Errorf("iterations whose sums differ raised %v, want [%s]", faultKinds(s), FaultIterations)
	}
	if got := requestByID(t, s, "msg_iter").Usage.Output; got != 20 {
		t.Errorf("the figure was swallowed: output %d, want 20 (shown, labelled)", got)
	}

	for _, tc := range []struct{ field, value string }{
		{"speed", "Fast!"},
		{"inference_geo", strings.Repeat("g", 33)},
		{"service_tier", ""},
	} {
		u := usageOf(1, 1, 0, 0, 0)
		u[tc.field] = tc.value
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_mod", "2026-11-03T10:00:03.000Z", "claude-test", "end_turn", u))))
		r := requestByID(t, s, "msg_mod")
		stored := map[string]string{"speed": r.Speed, "inference_geo": r.InferenceGeo, "service_tier": r.ServiceTier}[tc.field]
		if stored != telemetry.ModelUnrecognised {
			t.Errorf("%s %q stored as %q, want %q", tc.field, tc.value, stored, telemetry.ModelUnrecognised)
		}
		if !slices.Equal(faultKinds(s), []string{FaultModifier}) {
			t.Errorf("%s %q raised %v, want [%s]", tc.field, tc.value, faultKinds(s), FaultModifier)
		}
	}

	t.Run("faults at one instant come out in one order", func(t *testing.T) {
		var recs []map[string]any
		for _, id := range []string{"msg_d", "msg_b", "msg_c", "msg_a"} {
			u := usageOf(1, 1, 0, 0, 0)
			u["speed"] = "Fast!"
			recs = append(recs, assistant(id, "2026-11-03T10:00:04.000Z", "claude-test", "end_turn", u))
		}
		want := []string{"msg_a", "msg_b", "msg_c", "msg_d"}
		for range 50 {
			s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, recs...)))
			var got []string
			for _, f := range s.Faults {
				got = append(got, f.ID)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("faults at one instant came out as %v, want %v on every scan", got, want)
			}
		}
	})

	t.Run("two records of a request disagree on a modifier", func(t *testing.T) {
		fast := usageOf(1, 1, 0, 0, 0)
		fast["speed"] = "fast"
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t,
			assistant("msg_mix", "2026-11-03T10:00:00.000Z", "claude-test", "", usageOf(1, 1, 0, 0, 0)),
			assistant("msg_mix", "2026-11-03T10:00:01.000Z", "claude-test", "end_turn", fast))))
		if r := requestByID(t, s, "msg_mix"); r.Speed != telemetry.ModelUnrecognised {
			t.Errorf("mixed speeds stored as %q, want %q", r.Speed, telemetry.ModelUnrecognised)
		}
		if !slices.Equal(faultKinds(s), []string{FaultMixedValue}) {
			t.Errorf("mixed speeds raised %v, want [%s]", faultKinds(s), FaultMixedValue)
		}
		s = ScanTranscripts(oneFile("f.jsonl", jsonl(t,
			assistant("msg_mix", "2026-11-03T10:00:00.000Z", "claude-test", "", usageOf(1, 1, 0, 0, 0)),
			assistant("msg_mix", "2026-11-03T10:00:01.000Z", "claude-other", "end_turn", usageOf(1, 1, 0, 0, 0)))))
		if r := requestByID(t, s, "msg_mix"); r.Model != telemetry.ModelUnrecognised {
			t.Errorf("mixed models stored as %q, want %q", r.Model, telemetry.ModelUnrecognised)
		}
	})

	t.Run("a null or absent modifier is not carried", func(t *testing.T) {
		u := usageOf(1, 1, 0, 0, 0)
		u["speed"] = nil
		delete(u, "service_tier")
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_abs", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", u))))
		if r := requestByID(t, s, "msg_abs"); r.Speed != "" || r.ServiceTier != "" || r.InferenceGeo != "global" {
			t.Errorf("stored speed %q tier %q geo %q, want absent, absent, global", r.Speed, r.ServiceTier, r.InferenceGeo)
		}
		if len(s.Faults) != 0 {
			t.Errorf("absent modifiers raised %v", faultKinds(s))
		}
	})

	t.Run("a 5-minute share that comes out negative", func(t *testing.T) {
		u := usageOf(1, 1, 0, 0, 0)
		u["cache_creation"] = map[string]any{"ephemeral_1h_input_tokens": 70}
		u["cache_creation_input_tokens"] = 50
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_neg", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", u))))
		if !slices.Equal(faultKinds(s), []string{FaultCacheSplit}) {
			t.Errorf("1h 70 of a total 50 raised %v, want [%s]", faultKinds(s), FaultCacheSplit)
		}
		if r := requestByID(t, s, "msg_neg"); r.Usage.CacheWrite5m != 0 || r.Usage.CacheWrite1h != 70 {
			t.Errorf("split 5m %d / 1h %d, want 0 / 70 (labelled, never negative)", r.Usage.CacheWrite5m, r.Usage.CacheWrite1h)
		}
	})

	t.Run("server-tool use is a shape this release does not price", func(t *testing.T) {
		u := usageOf(1, 1, 0, 0, 0)
		u["server_tool_use"] = map[string]any{"web_search_requests": 2, "web_fetch_requests": 0}
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_web", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", u))))
		if !slices.Equal(faultKinds(s), []string{FaultServerToolUse}) {
			t.Errorf("two web searches raised %v, want [%s]", faultKinds(s), FaultServerToolUse)
		}
		u["server_tool_use"] = map[string]any{"web_search_requests": 0, "web_fetch_requests": 0}
		s = ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_web", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", u))))
		if len(s.Faults) != 0 {
			t.Errorf("zero server-tool counts raised %v", faultKinds(s))
		}
	})

	t.Run("a record with a field of an unexpected type is a fault, never a silent drop", func(t *testing.T) {
		var b bytes.Buffer
		b.ReadFrom(jsonl(t, clean))
		b.WriteString(`{"type":"assistant","timestamp":"2026-11-03T10:00:05.000Z","message":{"id":"msg_odd","model":"claude-test","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1.5}}}` + "\n")
		b.WriteString("not json at all\nnull\n[1,2]\n")
		s := ScanTranscripts(oneFile("f.jsonl", &b))
		if !slices.Equal(faultKinds(s), []string{FaultUndecodable}) {
			t.Errorf("a fractional output_tokens raised %v, want [%s]", faultKinds(s), FaultUndecodable)
		} else if want := mustTime(t, "2026-11-03T10:00:05.000Z"); !s.Faults[0].At.Equal(want) || s.Faults[0].ID != "msg_odd" {
			t.Errorf("the fault is %+v, want msg_odd at the record's own instant %v (it has no decodable record)", s.Faults[0], want)
		}
		if len(s.Files) != 1 || s.Files[0].Unparsed != 3 {
			t.Errorf("file facts %+v, want the three lines that are not JSON objects counted as unparsed", s.Files)
		}

		noStamp := jsonl(t, map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_nostamp", "usage": map[string]any{"output_tokens": "5"}}})
		p, err := Place(ScanTranscripts(oneFile("f.jsonl", noStamp)), []Window{
			{Key: "w", Start: mustTime(t, "2026-11-03T00:00:00.000Z"), End: mustTime(t, "2026-11-04T00:00:00.000Z")}})
		if err != nil {
			t.Fatalf("Place: %v", err)
		}
		if len(p.UnplacedFaults) != 1 || p.UnplacedFaults[0].Kind != FaultUndecodable || len(p.Faults["w"]) != 0 {
			t.Errorf("a mistyped record with no timestamp: unplaced %v, in w %v; want it returned unplaced", p.UnplacedFaults, p.Faults["w"])
		}
	})

	t.Run("a record's fault labels the window that holds its request's figure", func(t *testing.T) {
		w := []Window{
			{Key: "w1", Start: mustTime(t, "2026-11-03T09:00:00.000Z"), End: mustTime(t, "2026-11-03T10:00:00.000Z")},
			{Key: "w2", Start: mustTime(t, "2026-11-03T10:00:00.000Z"), End: mustTime(t, "2026-11-03T11:00:00.000Z")},
		}
		early := assistant("msg_m", "2026-11-03T09:59:59.000Z", "claude-test", "", usageOf(1, 1, 0, 0, 0))
		badIter := usageOf(1, 900, 0, 0, 0)
		badIter["iterations"] = []any{map[string]any{"input_tokens": 1, "output_tokens": 899, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0}}
		for name, late := range map[string]string{
			"undecodable": `{"type":"assistant","timestamp":"2026-11-03T10:00:02.000Z","message":{"id":"msg_m","model":"claude-test","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":900.5}}}`,
			"iterations":  mustJSON(t, assistant("msg_m", "2026-11-03T10:00:02.000Z", "claude-test", "end_turn", badIter)),
		} {
			var b bytes.Buffer
			b.ReadFrom(jsonl(t, early))
			b.WriteString(late + "\n")
			p, err := Place(ScanTranscripts(oneFile("f.jsonl", &b)), w)
			if err != nil {
				t.Fatalf("Place: %v", err)
			}
			if len(p.Cells) != 1 || p.Cells[0].Key.Window != "w1" {
				t.Fatalf("%s: cells %+v, want msg_m whole in w1 (its earliest record)", name, p.Cells)
			}
			if len(p.Faults["w1"]) != 1 || len(p.Faults["w2"]) != 0 {
				t.Errorf("%s: faults by window %v; the late record's fault must label w1, which holds msg_m's figure", name, p.Faults)
			}
		}

		refusedEarly := `{"type":"assistant","timestamp":"2026-11-03T09:59:59.000Z","message":{"id":"msg_m","model":"claude-test","stop_reason":null,"usage":{"input_tokens":1,"output_tokens":"9"}}}` + "\n"
		late := assistant("msg_m", "2026-11-03T10:00:02.000Z", "claude-test", "end_turn", usageOf(1, 900, 0, 0, 0))
		for name, ts := range map[string][]Transcript{
			"in one file": oneFile("f.jsonl", strings.NewReader(refusedEarly+mustJSON(t, late)+"\n")),
			"across the files of a session": {
				{Name: "s/subagents/agent-a.jsonl", Session: "s", Part: telemetry.PartSubagent, R: strings.NewReader(refusedEarly)},
				{Name: "s/subagents/agent-b.jsonl", Session: "s", Part: telemetry.PartSubagent, R: jsonl(t, late)},
			},
		} {
			p, err := Place(ScanTranscripts(ts), w)
			if err != nil {
				t.Fatalf("Place: %v", err)
			}
			if len(p.Cells) != 1 || p.Cells[0].Key.Window != "w1" {
				t.Errorf("refused earliest record %s: cells %+v, want msg_m in w1, the window of its earliest record", name, p.Cells)
			}
			if len(p.Faults["w1"]) != 1 || len(p.Faults["w2"]) != 0 {
				t.Errorf("refused earliest record %s: faults by window %v, want the one fault in w1 beside the figure", name, p.Faults)
			}
		}
	})

	t.Run("a fault is placed in the window holding its instant", func(t *testing.T) {
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, clean, noID)))
		p, err := Place(s, []Window{
			{Key: "w1", Start: mustTime(t, "2026-11-03T09:00:00.000Z"), End: mustTime(t, "2026-11-03T10:00:01.000Z")},
			{Key: "w2", Start: mustTime(t, "2026-11-03T10:00:01.000Z"), End: mustTime(t, "2026-11-03T11:00:00.000Z")},
		})
		if err != nil {
			t.Fatalf("Place: %v", err)
		}
		if len(p.Faults["w1"]) != 0 || len(p.Faults["w2"]) != 1 {
			t.Errorf("faults by window %v, want the one fault in w2", p.Faults)
		}
	})
}

func TestReducerEmptyIterationsIsNoShapeFailure(t *testing.T) {
	for name, iterations := range map[string]any{
		"null":                   nil,
		"empty":                  []any{},
		"equal to the top level": []any{map[string]any{"input_tokens": 1, "output_tokens": 2, "cache_read_input_tokens": 3, "cache_creation_input_tokens": 9}},
	} {
		u := usageOf(1, 2, 3, 4, 5)
		u["iterations"] = iterations
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_i", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", u))))
		if len(s.Faults) != 0 {
			t.Errorf("iterations %s raised %v", name, faultKinds(s))
		}
	}
	u := usageOf(1, 2, 3, 4, 5)
	s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_i", "2026-11-03T10:00:00.000Z", "claude-test", "end_turn", u))))
	if len(s.Faults) != 0 {
		t.Errorf("an absent iterations key raised %v", faultKinds(s))
	}

	t.Run("corpus", func(t *testing.T) {
		var real []Transcript
		for _, tr := range corpusAll(t) {
			if !strings.HasPrefix(tr.Name, "synthetic_") {
				real = append(real, tr)
			}
		}
		s := ScanTranscripts(real)
		if len(s.Requests) == 0 {
			t.Fatal("the real corpus produced no requests")
		}
		for _, f := range s.Faults {
			t.Errorf("real host transcript %s raised a %s fault at %v", f.File, f.Kind, f.At)
		}
	})
}

func TestReducerRequestCompleteOnStopReason(t *testing.T) {
	inflight := assistant("msg_c", "2026-11-03T10:00:00.000Z", "claude-test", "", usageOf(1, 5, 0, 0, 0))
	final := assistant("msg_c", "2026-11-03T10:00:02.000Z", "claude-test", "end_turn", usageOf(1, 900, 0, 0, 0))
	final["padding"] = strings.Repeat("x", 4<<20+16)
	s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, inflight, final)))
	r := requestByID(t, s, "msg_c")
	if r.Complete {
		t.Error("a request whose only stop_reason record is an over-long line was marked complete")
	}
	if r.Usage.Output != 5 {
		t.Errorf("output %d, want 5: an over-long line contributes nothing", r.Usage.Output)
	}
	if len(s.Files) != 1 || s.Files[0].OverLong != 1 {
		t.Errorf("file facts %+v, want one over-long line counted", s.Files)
	}

	var b bytes.Buffer
	b.ReadFrom(jsonl(t, inflight))
	tail, _ := json.Marshal(assistant("msg_c", "2026-11-03T10:00:02.000Z", "claude-test", "end_turn", usageOf(1, 900, 0, 0, 0)))
	b.Write(tail)
	s = ScanTranscripts(oneFile("f.jsonl", &b))
	if r := requestByID(t, s, "msg_c"); r.Complete || r.Usage.Output != 5 {
		t.Errorf("an unterminated last line was consumed: complete %v output %d", r.Complete, r.Usage.Output)
	}
	if len(s.Files) != 1 || s.Files[0].TailBytes != int64(len(tail)) {
		t.Errorf("file facts %+v, want %d unconsumed tail bytes", s.Files, len(tail))
	}

	t.Run("corpus", func(t *testing.T) {
		whole := ScanTranscripts(corpusTree(t, "straddle", straddleSubagentSession))
		if r := requestByID(t, whole, straddleStreamID); !r.Complete || r.Usage.Output != straddleStreamOutput {
			t.Errorf("streamed request: complete %v output %d, want complete at %d", r.Complete, r.Usage.Output, straddleStreamOutput)
		}
		cut := ScanTranscripts(corpusTree(t, "partial_tail", straddleSubagentSession))
		if r := requestByID(t, cut, straddleStreamID); r.Complete || r.Usage.Output != straddleStreamInflightOutput {
			t.Errorf("cut streamed request: complete %v output %d, want incomplete at %d", r.Complete, r.Usage.Output, straddleStreamInflightOutput)
		}
		if tailFacts(cut).TailBytes == 0 {
			t.Error("the partial tail's last bytes were consumed")
		}
		final := ScanTranscripts(corpusTree(t, "partial_tail", partialTailFinalOnlySession))
		for _, r := range final.Requests {
			if r.ID == partialTailAbsentID {
				t.Errorf("a final-only host's cut message %s is present; it must be absent, not incomplete", r.ID)
			}
		}
		if tailFacts(final).TailBytes == 0 {
			t.Error("the final-only partial tail's last bytes were consumed")
		}
	})
}

func tailFacts(s Scan) FileFacts {
	for _, f := range s.Files {
		if f.TailBytes > 0 {
			return f
		}
	}
	return FileFacts{}
}

func TestReducerDropsFailedRequests(t *testing.T) {
	failed := assistant("msg_err", "2026-11-03T10:00:00.000Z", "claude-test", "stop_sequence", usageOf(5, 5, 0, 0, 0))
	failed["isApiErrorMessage"] = true
	synthetic := assistant("msg_syn", "2026-11-03T10:00:01.000Z", "<synthetic>", "stop_sequence", usageOf(0, 0, 0, 0, 0))
	ok := assistant("msg_ok", "2026-11-03T10:00:02.000Z", "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0))
	s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, failed, synthetic, ok)))
	if len(s.Requests) != 1 || s.Requests[0].ID != "msg_ok" {
		t.Errorf("requests %v, want only msg_ok", ids(s))
	}

	t.Run("corpus", func(t *testing.T) {
		s := ScanTranscripts(corpusTree(t, "failed_request", failedRequestSession))
		if len(s.Requests) != 0 {
			t.Errorf("the failed-request file produced %d requests (%v), want 0", len(s.Requests), ids(s))
		}
		all := ScanTranscripts(corpusAll(t))
		for _, r := range all.Requests {
			if r.Model == "<synthetic>" {
				t.Errorf("request %s in %s stored model <synthetic>", r.ID, r.File)
			}
			if r.ID == "msg_synthetic_apierror" || r.ID == "msg_synthetic_bare" {
				t.Errorf("failed record %s was counted as a request", r.ID)
			}
		}
	})
}

func mustJSON(t *testing.T, rec map[string]any) string {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ids(s Scan) []string {
	var out []string
	for _, r := range s.Requests {
		out = append(out, r.ID)
	}
	return out
}

type modelIDRule struct {
	Accepted          []string `json:"accepted"`
	Rejected          []string `json:"rejected"`
	ModifiersAccepted []string `json:"modifiers_accepted"`
	ModifiersRejected []string `json:"modifiers_rejected"`
}

func TestReducerModelIDRule(t *testing.T) {
	raw, err := os.ReadFile("testdata/model-id-rule.json")
	if err != nil {
		t.Fatalf("reading the shared id fixture: %v", err)
	}
	var rule modelIDRule
	if err := json.Unmarshal(raw, &rule); err != nil {
		t.Fatalf("decoding the shared id fixture: %v", err)
	}
	if len(rule.Accepted) == 0 || len(rule.Rejected) == 0 || len(rule.ModifiersAccepted) == 0 || len(rule.ModifiersRejected) == 0 {
		t.Fatalf("the fixture has an empty list: %+v", rule)
	}
	stored := func(id string) string {
		s := ScanTranscripts(oneFile("f.jsonl", jsonl(t, assistant("msg_m", "2026-11-03T10:00:00.000Z", id, "end_turn", usageOf(1, 1, 0, 0, 0)))))
		return requestByID(t, s, "msg_m").Model
	}
	for _, id := range rule.Accepted {
		if !ValidModelID(id) {
			t.Errorf("ValidModelID(%q) = false, want accepted", id)
		}
		if got := stored(id); got != id {
			t.Errorf("accepted id %q stored as %q", id, got)
		}
	}
	for _, id := range rule.Rejected {
		if ValidModelID(id) {
			t.Errorf("ValidModelID(%q) = true, want rejected", id)
		}
		if id == "<synthetic>" {
			continue
		}
		if got := stored(id); got != telemetry.ModelUnrecognised {
			t.Errorf("rejected id %q stored as %q, want %q", id, got, telemetry.ModelUnrecognised)
		}
	}
	for _, v := range rule.ModifiersAccepted {
		if !validModifier(v) {
			t.Errorf("validModifier(%q) = false, want accepted", v)
		}
	}
	for _, v := range rule.ModifiersRejected {
		if validModifier(v) {
			t.Errorf("validModifier(%q) = true, want rejected", v)
		}
	}

	t.Run("every id in a real corpus file is on the accepted list", func(t *testing.T) {
		var real []Transcript
		for _, tr := range corpusAll(t) {
			if !strings.HasPrefix(tr.Name, "synthetic_") {
				real = append(real, tr)
			}
		}
		s := ScanTranscripts(real)
		if len(s.Requests) == 0 {
			t.Fatal("the real corpus produced no requests")
		}
		for _, r := range s.Requests {
			if !slices.Contains(rule.Accepted, r.Model) {
				t.Errorf("corpus model %q (request %s) is not on the accepted list", r.Model, r.ID)
			}
		}
	})
}

// turnsOf scans one in-memory file and returns its turns.
func turnsOf(t *testing.T, tr Transcript) []Turn {
	t.Helper()
	return ScanTranscripts([]Transcript{tr}).Turns
}

func assertPartition(t *testing.T, turn Turn) {
	t.Helper()
	if len(turn.Segments) == 0 {
		return
	}
	if !turn.Segments[0].Start.Equal(turn.Start) {
		t.Errorf("turn %v: first segment starts at %v, not at the turn's opening", turn.Start, turn.Segments[0].Start)
	}
	for i := 1; i < len(turn.Segments); i++ {
		if !turn.Segments[i].Start.Equal(turn.Segments[i-1].End) {
			t.Errorf("turn %v: segment %d starts at %v, the previous ends at %v", turn.Start, i, turn.Segments[i].Start, turn.Segments[i-1].End)
		}
	}
	if last := turn.Segments[len(turn.Segments)-1]; !last.End.Equal(turn.End) {
		t.Errorf("turn %v: last segment ends at %v, the turn at %v", turn.Start, last.End, turn.End)
	}
	for _, sg := range turn.Segments {
		if sg.End.Before(sg.Start) {
			t.Errorf("negative segment %v → %v", sg.Start, sg.End)
		}
	}
}

func at(t *testing.T, base time.Time, d time.Duration) string {
	t.Helper()
	return base.Add(d).UTC().Format(telemetry.TimestampLayout)
}

func TestTurnSegmentsPartitionTurn(t *testing.T) {
	t0 := mustTime(t, "2026-11-03T10:00:00.000Z")
	sec := time.Second

	for _, text := range []string{markerPlain, markerToolUse} {
		t.Run("closed by "+text, func(t *testing.T) {
			turns := turnsOf(t, oneFile("f.jsonl", jsonl(t,
				prompt(at(t, t0, 0)),
				assistant("msg_a", at(t, t0, 2*sec), "claude-test", "tool_use", usageOf(1, 1, 0, 0, 0)),
				toolResult(at(t, t0, 3*sec)),
				assistant("msg_b", at(t, t0, 5*sec), "claude-test", "tool_use", usageOf(1, 1, 0, 0, 0)),
				marker(at(t, t0, 6*sec), text),
				prompt(at(t, t0, 66*sec)),
				assistant("msg_c", at(t, t0, 70*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
			))[0])
			if len(turns) != 2 {
				t.Fatalf("%d turns, want 2 (the marker closes the first)", len(turns))
			}
			if turns[0].Close != CloseMarker || !turns[0].End.Equal(t0.Add(5*sec)) {
				t.Errorf("first turn closed %q at %v, want marker at the last request's last record %v", turns[0].Close, turns[0].End, t0.Add(5*sec))
			}
			if !turns[1].Start.Equal(t0.Add(66 * sec)) {
				t.Errorf("second turn opens at %v, want the new prompt %v (the idle after the marker is in no segment)", turns[1].Start, t0.Add(66*sec))
			}
			if got := turns[1].Segments[0].MS(); got != 4000 {
				t.Errorf("msg_c's segment is %d ms, want 4000", got)
			}
			for _, tr := range turns {
				assertPartition(t, tr)
			}
		})
	}

	t.Run("a marker with no turn open opens nothing", func(t *testing.T) {
		turns := turnsOf(t, oneFile("f.jsonl", jsonl(t,
			prompt(at(t, t0, 0)),
			assistant("msg_a", at(t, t0, 2*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
			marker(at(t, t0, 3*sec), markerPlain),
			toolResult(at(t, t0, 30*sec)),
			assistant("msg_b", at(t, t0, 32*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
		))[0])
		if len(turns) != 1 {
			t.Errorf("%d turns, want 1: neither a marker nor a tool result opens a turn", len(turns))
		}
	})

	t.Run("a failed record closes the host's turn", func(t *testing.T) {
		failed := assistant("msg_err", at(t, t0, 2*sec), "<synthetic>", "stop_sequence", usageOf(0, 0, 0, 0, 0))
		failed["isApiErrorMessage"] = true
		turns := turnsOf(t, oneFile("f.jsonl", jsonl(t,
			prompt(at(t, t0, 0)), failed,
			prompt(at(t, t0, 60*sec)),
			assistant("msg_b", at(t, t0, 63*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
		))[0])
		if len(turns) != 2 || len(turns[0].Segments) != 0 {
			t.Fatalf("turns %+v, want 2 with the first holding no segment", turns)
		}
		if got := turns[1].Segments[0].MS(); got != 3000 {
			t.Errorf("msg_b's segment is %d ms, want 3000 (the idle after the error is in no segment)", got)
		}
	})

	t.Run("records are taken in timestamp order", func(t *testing.T) {
		turns := turnsOf(t, oneFile("f.jsonl", jsonl(t,
			prompt(at(t, t0, 0)),
			prompt(at(t, t0, 10*sec)),
			assistant("msg_a", at(t, t0, 5*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
			assistant("msg_b", at(t, t0, 15*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
		))[0])
		if len(turns) != 2 || !turns[1].Start.Equal(t0.Add(10*sec)) {
			t.Fatalf("turns %+v, want two, the second opened by the prompt stamped +10s", turns)
		}
		for _, tr := range turns {
			assertPartition(t, tr)
		}
	})

	t.Run("in a sub-agent file the first user record is the prompt", func(t *testing.T) {
		turns := turnsOf(t, Transcript{Name: "s/subagents/agent-x.jsonl", Session: "s", Part: telemetry.PartSubagent, R: jsonl(t,
			toolResult(at(t, t0, 0)),
			assistant("msg_a", at(t, t0, 4*sec), "claude-test", "end_turn", usageOf(1, 1, 0, 0, 0)),
		)})
		if len(turns) != 1 || !turns[0].Start.Equal(t0) {
			t.Errorf("turns %+v, want one opening at the sub-agent's first user record", turns)
		}
	})

	t.Run("corpus: segments end at each request's last record", func(t *testing.T) {
		s := ScanTranscripts(corpusTree(t, "straddle", straddleMainSession))
		var turn Turn
		for _, tr := range s.Turns {
			if tr.Start.Equal(mustTime(t, straddleTurnStart)) {
				turn = tr
			}
		}
		if turn.Segments == nil {
			t.Fatalf("no turn opens at %s in %v", straddleTurnStart, s.Turns)
		}
		assertPartition(t, turn)
		for _, sg := range turn.Segments {
			if sg.RequestID == straddleMainID && !sg.End.Equal(mustTime(t, straddleMainLast)) {
				t.Errorf("%s's segment ends at %v, want its last record %s", straddleMainID, sg.End, straddleMainLast)
			}
		}
		if !turn.End.Equal(mustTime(t, straddleTurnEnd)) {
			t.Errorf("turn ends %v, want %s", turn.End, straddleTurnEnd)
		}
		var ms int64
		for _, sg := range turn.Segments {
			ms += sg.MS()
		}
		if want := mustTime(t, straddleTurnEnd).Sub(mustTime(t, straddleTurnStart)).Milliseconds(); ms != want {
			t.Errorf("segments sum to %d ms, want %d", ms, want)
		}

		in := ScanTranscripts(corpusTree(t, "interruption", interruptionSession))
		sawMarker := false
		for _, tr := range in.Turns {
			assertPartition(t, tr)
			sawMarker = sawMarker || tr.Close == CloseMarker
		}
		if !sawMarker {
			t.Error("no turn of the interruption file closed at its marker")
		}
	})

	t.Run("corpus: a replayed request's time counts once", func(t *testing.T) {
		s := ScanTranscripts(corpusTree(t, "fork_tree", forkSession))
		counted := map[string]int{}
		for _, tr := range s.Turns {
			assertPartition(t, tr)
			for _, sg := range tr.Segments {
				if sg.Counts {
					counted[sg.RequestID]++
				}
			}
		}
		for _, id := range forkReplayedIDs {
			if counted[id] != 1 {
				t.Errorf("replayed request %s has %d counting segments, want 1", id, counted[id])
			}
			r := requestByID(t, s, id)
			var want int64
			for _, tr := range s.Turns {
				for _, sg := range tr.Segments {
					if sg.RequestID == id && sg.Counts {
						want += sg.MS()
					}
				}
			}
			if r.ActiveMS != want {
				t.Errorf("%s active %d ms, want its counting segment's %d", id, r.ActiveMS, want)
			}
		}
	})
}

func TestReducerForkReplayCountedOnce(t *testing.T) {
	tree := corpusTree(t, "fork_tree", forkSession)
	if len(tree) != 5 {
		t.Fatalf("the fork tree has %d files, want 5", len(tree))
	}
	s := ScanTranscripts(tree)
	if len(s.Requests) != forkDistinctIDs {
		t.Errorf("%d requests, want %d distinct ids (per-file dedup would give %d)", len(s.Requests), forkDistinctIDs, forkPerFileIDs)
	}
	for _, id := range forkReplayedIDs {
		r := requestByID(t, s, id)
		if len(r.Files) != 5 {
			t.Errorf("%s has copies in %d files, want 5", id, len(r.Files))
		}
		if r.File != forkCountingFile {
			t.Errorf("%s counts in %s; all five files tie on their first instant, so the smallest path counts: %s", id, r.File, forkCountingFile)
		}
	}
	if r := requestByID(t, s, forkDivergentID); !r.At.Equal(mustTime(t, forkDivergentAt)) {
		t.Errorf("%s's instant is %v, want its earliest record in any file %s", forkDivergentID, r.At, forkDivergentAt)
	}

	reversed := slices.Clone(corpusTree(t, "fork_tree", forkSession))
	slices.Reverse(reversed)
	again := ScanTranscripts(reversed)
	for _, id := range forkReplayedIDs {
		if requestByID(t, again, id).File != forkCountingFile {
			t.Errorf("%s's counting file depends on the order the readers were passed", id)
		}
	}

	t.Run("the main transcript's copy counts", func(t *testing.T) {
		s := ScanTranscripts(corpusTree(t, "synthetic_main_copy", syntheticMainCopySession))
		r := requestByID(t, s, "msg_synthetic_main")
		if want := "synthetic_main_copy/" + syntheticMainCopySession + ".jsonl"; r.File != want {
			t.Errorf("the request counts in %s, want the main file %s although the sub-agent file starts earlier", r.File, want)
		}
		if len(s.Requests) != 3 {
			t.Errorf("%d requests, want 3", len(s.Requests))
		}
	})
}

func TestReducerStraddlingRequestPlacedOnce(t *testing.T) {
	place := func(t *testing.T, s Scan, ws []Window) Placement {
		t.Helper()
		p, err := Place(s, ws)
		if err != nil {
			t.Fatalf("Place: %v", err)
		}
		return p
	}
	cellFor := func(p Placement, window, model string) (Cell, int) {
		var out Cell
		n := 0
		for _, c := range p.Cells {
			if c.Key.Window == window && c.Key.Model == model {
				out = c
				n++
			}
		}
		return out, n
	}

	sub := ScanTranscripts(corpusTree(t, "straddle", straddleSubagentSession))
	stream := requestByID(t, sub, straddleStreamID)
	if !stream.At.Equal(mustTime(t, straddleStreamFirst)) || stream.Usage.Output != straddleStreamOutput || stream.Usage.Thinking != straddleStreamThinking {
		t.Fatalf("streamed request at %v output %d thinking %d, want %s, %d, %d", stream.At, stream.Usage.Output, stream.Usage.Thinking, straddleStreamFirst, straddleStreamOutput, straddleStreamThinking)
	}
	only := Scan{Requests: []Request{stream}}
	p := place(t, only, []Window{
		{Key: "w1", Start: mustTime(t, "2026-10-27T21:02:10.000Z"), End: mustTime(t, "2026-10-27T21:02:40.000Z")},
		{Key: "w2", Start: mustTime(t, "2026-10-27T21:02:40.000Z"), End: mustTime(t, "2026-10-27T21:03:00.000Z")},
	})
	if c, n := cellFor(p, "w1", stream.Model); n != 1 || c.Usage.Output != straddleStreamOutput || c.Requests != 1 {
		t.Errorf("window 1 holds %d cells, output %d, %d requests; want the whole request (1123) once", n, c.Usage.Output, c.Requests)
	}
	if _, n := cellFor(p, "w2", stream.Model); n != 0 {
		t.Error("part of the straddling request was placed in the window holding its last record")
	}

	p = place(t, only, []Window{
		{Key: "w1", Start: mustTime(t, "2026-10-27T21:02:10.000Z"), End: mustTime(t, straddleStreamFirst)},
		{Key: "w2", Start: mustTime(t, straddleStreamFirst), End: mustTime(t, "2026-10-27T21:03:00.000Z")},
	})
	if _, n := cellFor(p, "w2", stream.Model); n != 1 {
		t.Error("a boundary equal to the request's instant did not put it in the later window (windows are [start, end))")
	}

	main := ScanTranscripts(corpusTree(t, "straddle", straddleMainSession))
	r := requestByID(t, main, straddleMainID)
	if !r.At.Equal(mustTime(t, straddleMainFirst)) {
		t.Errorf("%s's instant is %v, want its earliest record %s", straddleMainID, r.At, straddleMainFirst)
	}
	p = place(t, Scan{Requests: []Request{r}}, []Window{
		{Key: "w1", Start: mustTime(t, "2026-10-25T23:50:00.000Z"), End: mustTime(t, "2026-10-25T23:52:52.000Z")},
		{Key: "w2", Start: mustTime(t, "2026-10-25T23:52:52.000Z"), End: mustTime(t, "2026-10-25T23:55:00.000Z")},
	})
	if c, n := cellFor(p, "w1", r.Model); n != 1 || c.Requests != 1 || c.Usage.Output != r.Usage.Output {
		t.Errorf("the main-session straddle is in window 1 %d times with %d requests", n, c.Requests)
	}
	if _, n := cellFor(p, "w2", r.Model); n != 0 {
		t.Error("the main-session straddle was also counted in window 2")
	}

	t.Run("a request in no window is returned, never dropped", func(t *testing.T) {
		p := place(t, Scan{Requests: []Request{r}}, []Window{{Key: "w", Start: mustTime(t, "2026-10-26T00:00:00.000Z"), End: mustTime(t, "2026-10-27T00:00:00.000Z")}})
		if len(p.Unplaced) != 1 || len(p.Cells) != 0 {
			t.Errorf("unplaced %d, cells %d; want the request unplaced", len(p.Unplaced), len(p.Cells))
		}
	})

	t.Run("overlapping windows are refused", func(t *testing.T) {
		_, err := Place(Scan{}, []Window{
			{Key: "a", Start: mustTime(t, "2026-10-25T00:00:00.000Z"), End: mustTime(t, "2026-10-25T02:00:00.000Z")},
			{Key: "b", Start: mustTime(t, "2026-10-25T01:00:00.000Z"), End: mustTime(t, "2026-10-25T03:00:00.000Z")},
		})
		if err == nil {
			t.Error("overlapping windows were accepted; a request in both would be counted twice")
		}
	})

	t.Run("an incomplete request is reported with its window", func(t *testing.T) {
		cut := ScanTranscripts(corpusTree(t, "partial_tail", straddleSubagentSession))
		inflight := requestByID(t, cut, straddleStreamID)
		p := place(t, Scan{Requests: []Request{inflight}}, []Window{{Key: "w", Start: mustTime(t, "2026-10-27T21:00:00.000Z"), End: mustTime(t, "2026-10-27T22:00:00.000Z")}})
		if len(p.Incomplete["w"]) != 1 {
			t.Errorf("incomplete by window %v, want the cut request in w", p.Incomplete)
		}
	})
}
