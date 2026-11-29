package cost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// publicRoot is the only factory root a corpus cwd may name. The cutter rewrites the cutting
// host's own root to it at a path boundary.
const publicRoot = "/home/dev/af/agentfactory"

var corpusTopLevelKeys = []string{
	"type", "timestamp", "sessionId", "agentId", "isSidechain", "isApiErrorMessage", "entrypoint",
	"version", "cwd", "subtype", "durationMs", "toolUseResult", "message",
}

var corpusMessageKeys = []string{"id", "model", "stop_reason", "usage", "content"}

// contentViolations is RL-31's allowlist applied to one record: every key must be on the list and
// every content value empty, except an interruption marker's literal text. It is an allowlist so a
// key the host adds later fails here instead of leaking.
func contentViolations(rec map[string]any) []string {
	var out []string
	typ, _ := rec["type"].(string)
	for k, v := range rec {
		if !slices.Contains(corpusTopLevelKeys, k) {
			out = append(out, fmt.Sprintf("top-level key %q is not on the cut allowlist", k))
			continue
		}
		switch k {
		case "durationMs":
			if typ != "system" || rec["subtype"] != "turn_duration" {
				out = append(out, "durationMs outside a system turn_duration record")
			}
		case "toolUseResult":
			if !isEmptyValue(v) {
				out = append(out, "toolUseResult carries a body")
			}
		case "cwd":
			cwd, _ := v.(string)
			if cwd != publicRoot && !strings.HasPrefix(cwd, publicRoot+"/") {
				out = append(out, fmt.Sprintf("cwd %q lies outside the public root", cwd))
			}
		case "message":
			if typ != "user" && typ != "assistant" {
				out = append(out, fmt.Sprintf("a %s record carries a message", typ))
				continue
			}
			msg, ok := v.(map[string]any)
			if !ok {
				out = append(out, "message is not an object")
				continue
			}
			for mk, mv := range msg {
				if !slices.Contains(corpusMessageKeys, mk) {
					out = append(out, fmt.Sprintf("message key %q is not on the cut allowlist", mk))
					continue
				}
				if mk == "content" {
					out = append(out, contentFieldViolations(typ, mv)...)
				}
			}
		}
	}
	return out
}

func contentFieldViolations(typ string, v any) []string {
	switch c := v.(type) {
	case string:
		if c != "" {
			return []string{"message content is non-empty text"}
		}
		return nil
	case []any:
		var out []string
		for _, item := range c {
			obj, ok := item.(map[string]any)
			if !ok {
				out = append(out, "a content item is not an object")
				continue
			}
			for ik, iv := range obj {
				switch {
				case ik == "type":
				case ik == "text" && typ == "user" && isMarker(iv):
				default:
					out = append(out, fmt.Sprintf("content item key %q carries content", ik))
				}
			}
		}
		return out
	case nil:
		return nil
	default:
		return []string{"message content has an unexpected shape"}
	}
}

func isMarker(v any) bool {
	text, ok := v.(string)
	return ok && slices.Contains(hostInterruptionMarkers, text)
}

func isEmptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}

func TestCorpusIsContentFree(t *testing.T) {
	if want := []string{markerPlain, markerToolUse}; !slices.Equal(hostInterruptionMarkers, want) {
		t.Errorf("hostInterruptionMarkers = %q, want %q (RL-31)", hostInterruptionMarkers, want)
	}

	t.Run("the checker rejects every leak it exists for", func(t *testing.T) {
		for name, rec := range map[string]map[string]any{
			"a gitBranch key":                 {"type": "user", "gitBranch": "main"},
			"a tool-use input":                {"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "input": map[string]any{"file_path": "x"}}}}},
			"a toolUseResult body":            {"type": "user", "toolUseResult": map[string]any{"stdout": "secret"}},
			"a non-marker user text":          {"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "please fix"}}}},
			"a prompt string":                 {"type": "user", "message": map[string]any{"content": "please fix"}},
			"a marker on an assistant record": {"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": markerPlain}}}},
			"a private-root cwd":              {"type": "user", "cwd": publicRoot + "-pro/x"},
			"a cwd outside every root":        {"type": "user", "cwd": "/srv/x"},
			"an api-request-blob message":     {"type": "api-request-blob", "message": map[string]any{"content": ""}},
			"a queue-operation content":       {"type": "queue-operation", "content": "queued prompt"},
			"a thinking block":                {"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": "hmm"}}}},
			"durationMs on a user record":     {"type": "user", "durationMs": 5},
			"a message role":                  {"type": "user", "message": map[string]any{"role": "user"}},
		} {
			if len(contentViolations(rec)) == 0 {
				t.Errorf("%s passed the content check", name)
			}
		}
		if v := contentViolations(map[string]any{"type": "user", "cwd": publicRoot + "/sub", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": markerToolUse}}}}); len(v) != 0 {
			t.Errorf("a marker record under the public root was rejected: %v", v)
		}
	})

	files := corpusFiles(t)
	if len(files) < 15 {
		t.Fatalf("the corpus holds %d transcripts, fewer than the classes it must carry", len(files))
	}
	seenMarker := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(corpusRoot, f))
		if err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<16), 1<<16)
		for n := 1; sc.Scan(); n++ {
			line := sc.Bytes()
			var rec map[string]any
			if err := json.Unmarshal(line, &rec); err != nil {
				if !bytes.HasSuffix(b, line) || bytes.HasSuffix(b, []byte("\n")) {
					t.Errorf("%s:%d does not parse and is not the cut tail: %v", f, n, err)
				}
				continue
			}
			for _, v := range contentViolations(rec) {
				t.Errorf("%s:%d: %s", f, n, v)
			}
			for _, m := range hostInterruptionMarkers {
				if bytes.Contains(line, []byte(m)) {
					seenMarker[m] = true
				}
			}
		}
		if err := sc.Err(); err != nil {
			t.Errorf("%s: %v (a line over 64 KiB has no place in a content-free corpus)", f, err)
		}
	}
	for _, m := range []string{markerPlain, markerToolUse} {
		if !seenMarker[m] {
			t.Errorf("no corpus record carries the marker %q", m)
		}
	}

	t.Run("every class is documented and nothing else sits in the corpus", func(t *testing.T) {
		readme, err := os.ReadFile(filepath.Join(corpusRoot, "README.md"))
		if err != nil {
			t.Fatalf("reading the corpus README: %v", err)
		}
		entries, err := os.ReadDir(corpusRoot)
		if err != nil {
			t.Fatal(err)
		}
		var classes []string
		for _, e := range entries {
			switch {
			case e.IsDir():
				classes = append(classes, e.Name())
				if !bytes.Contains(readme, []byte(e.Name()+"/")) {
					t.Errorf("class %s is not described in the README", e.Name())
				}
			case e.Name() != "README.md" && e.Name() != "cut_corpus.py":
				t.Errorf("unexpected file %s at the corpus root", e.Name())
			}
		}
		sort.Strings(classes)
		for _, want := range []string{"fork_tree", "straddle", "partial_tail", "interruption", "zero_length_host_turn", "host_versions"} {
			if !slices.Contains(classes, want) {
				t.Errorf("the corpus has no %s class (DD:881)", want)
			}
		}
		_ = filepath.WalkDir(corpusRoot, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && filepath.Dir(p) != corpusRoot && !strings.HasSuffix(p, ".jsonl") {
				t.Errorf("non-transcript file %s inside a class (a .meta.json carries a task description)", p)
			}
			return nil
		})
	})
}

// Facts of the cut corpus, recorded by hand from the files (corpus/README.md). A test that read
// them off the reducer would agree with any reducer.
const (
	forkSession         = "259e85c8-0ed4-4f29-8111-feb4695a0373"
	forkCountingFile    = "fork_tree/259e85c8-0ed4-4f29-8111-feb4695a0373/subagents/agent-a0ba4872b35573c1d.jsonl"
	forkDistinctIDs     = 14
	forkPerFileIDs      = 50
	forkDivergentID     = "msg_011CgzNEcXnecsKjbBxP4FQA"
	forkDivergentOutput = 2880
	forkDivergentAt     = "2026-11-13T05:22:27.665Z"

	syntheticMainCopySession   = "00000000-0000-4000-8000-00000000a001"
	syntheticCacheSplitSession = "00000000-0000-4000-8000-00000000a002"

	straddleSubagentSession      = "d550adc5-7dda-4aeb-8e4a-73a503369f2f"
	straddleStreamID             = "msg_011CgTRBsiF2EFEzMYpkXzMs"
	straddleStreamFirst          = "2026-10-27T21:02:35.246Z"
	straddleStreamOutput         = 1123
	straddleStreamThinking       = 248
	straddleStreamInflightOutput = 1

	straddleMainSession = "e1546f91-5639-4a40-af8a-eb05500d554a"
	straddleMainID      = "msg_011CgPrZBrPSVDYWL4jmJxth"
	straddleMainFirst   = "2026-10-25T23:52:50.460Z"
	straddleMainLast    = "2026-10-25T23:52:53.255Z"
	straddleTurnStart   = "2026-10-25T23:52:43.296Z"
	straddleTurnEnd     = "2026-10-25T23:52:58.344Z"

	partialTailFinalOnlySession = "af26fa3f-1ee7-408a-9949-e2a330e6ae27"
	partialTailAbsentID         = "msg_011CgzzXzigrw3z2Gn4miDFJ"

	interruptionSession  = "40c997d1-736c-4b5d-ba0b-56a1106ad755"
	failedRequestSession = "56081840-a231-4666-b8da-4581e561854b"
)

var forkReplayedIDs = []string{
	"msg_011CgzNCUDBLUREEiM4CxQoX", "msg_011CgzNCi3sfmnZHGh7UA2p5", "msg_011CgzNCxYkGKqi86Z4vrC9V",
	"msg_011CgzNDD8LjCzsXNgprou2a", "msg_011CgzNDcDfThKsMVHD4vUVt", "msg_011CgzNDnrrw8LHZyPKPKw88",
	"msg_011CgzNE55wRdxuoaZkP2cBk", "msg_011CgzNEKsgTiWziWVzZtoDD", "msg_011CgzNEcXnecsKjbBxP4FQA",
}

type hostTurn struct {
	file     string
	version  string
	ts       string
	duration int64
}

// The host's own turn records in the corpus, with the host version that wrote each.
var hostTurnRecords = []hostTurn{
	{"straddle/e1546f91-5639-4a40-af8a-eb05500d554a.jsonl", "2.1.280", "2026-10-25T23:47:17.504Z", 34247},
	{"straddle/e1546f91-5639-4a40-af8a-eb05500d554a.jsonl", "2.1.280", "2026-10-25T23:53:35.156Z", 51868},
	{"zero_length_host_turn/f7ac0c06-4054-4b6d-b8dc-31faf27508e1.jsonl", "2.1.280", "2026-10-27T14:41:24.471Z", 223304},
	{"zero_length_host_turn/f7ac0c06-4054-4b6d-b8dc-31faf27508e1.jsonl", "2.1.280", "2026-10-27T14:43:56.132Z", 35},
	{"zero_length_host_turn/2e6451b4-9caa-42e6-b1c6-2ec3d49ee215.jsonl", "2.1.322", "2026-11-14T02:35:50.639Z", 717608},
	{"zero_length_host_turn/2e6451b4-9caa-42e6-b1c6-2ec3d49ee215.jsonl", "2.1.322", "2026-11-14T02:45:16.182Z", 28},
	{"host_versions/e243c622-80ef-4e53-9fda-8cd717b5d42e.jsonl", "2.1.308", "2026-11-10T07:36:46.032Z", 11671},
	{"host_versions/e243c622-80ef-4e53-9fda-8cd717b5d42e.jsonl", "2.1.308", "2026-11-10T07:42:14.470Z", 10129},
	{"host_versions/768436ff-b64c-46c9-aab6-48fbc46b77b4.jsonl", "2.1.322", "2026-11-14T06:09:09.823Z", 14504},
	{"host_versions/768436ff-b64c-46c9-aab6-48fbc46b77b4.jsonl", "2.1.322", "2026-11-14T06:16:13.065Z", 17729},
	{"multi_span_host_turn/d9dffee8-d8ea-4faa-b777-6477777743e1.jsonl", "2.1.322", "2026-11-21T01:39:56.151Z", 4976},
	{"failed_request/56081840-a231-4666-b8da-4581e561854b.jsonl", "2.1.280", "2026-10-26T00:48:43.815Z", 856},
}

// TestTurnRuleAcrossHostVersions compares the turn rule's start with the host's own turn record
// wherever that record covers exactly one prompt-to-final-response span. Records
// that cover none (a zero-length host turn, or a turn whose prompt lies outside the cut) and
// records that cover several are the named classes the comparison leaves out; they are counted so
// the exclusion cannot quietly swallow everything.
func TestTurnRuleAcrossHostVersions(t *testing.T) {
	turnsByFile := map[string][]Turn{}
	for _, tr := range ScanTranscripts(corpusAll(t)).Turns {
		turnsByFile[tr.File] = append(turnsByFile[tr.File], tr)
	}
	covered := map[string]int{}
	zero, multi := 0, 0
	for _, h := range hostTurnRecords {
		end := mustTime(t, h.ts)
		start := end.Add(-time.Duration(h.duration) * time.Millisecond)
		var inside []Turn
		for _, tr := range turnsByFile[h.file] {
			if !tr.End.Before(start) && !tr.End.After(end) {
				inside = append(inside, tr)
			}
		}
		switch len(inside) {
		case 0:
			zero++
		case 1:
			covered[h.version]++
			if d := inside[0].Start.Sub(start); d > time.Second || d < -time.Second {
				t.Errorf("%s host turn ending %s: the rule starts %v, the host %v (%v apart, want within 1s)", h.file, h.ts, inside[0].Start, start, d)
			}
		default:
			multi++
		}
	}
	for _, v := range []string{"2.1.280", "2.1.308", "2.1.322"} {
		if covered[v] == 0 {
			t.Errorf("no host turn record of version %s covers one rule turn; the comparison is vacuous for it", v)
		}
	}
	if zero == 0 || multi == 0 {
		t.Errorf("excluded classes: %d covering none, %d covering several; the corpus must carry both", zero, multi)
	}

	for file, want := range map[string]struct {
		start string
		ms    int64
	}{
		"zero_length_host_turn/f7ac0c06-4054-4b6d-b8dc-31faf27508e1.jsonl": {"2026-10-27T14:43:26.412Z", 11544},
		"zero_length_host_turn/2e6451b4-9caa-42e6-b1c6-2ec3d49ee215.jsonl": {"2026-11-14T02:45:05.048Z", 6197},
	} {
		found := false
		for _, tr := range turnsByFile[file] {
			if tr.Start.Equal(mustTime(t, want.start)) {
				found = true
				if got := tr.End.Sub(tr.Start).Milliseconds(); got != want.ms {
					t.Errorf("%s: the rule's turn lasts %d ms, want prompt to final response %d", file, got, want.ms)
				}
			}
		}
		if !found {
			t.Errorf("%s: no rule turn opens at the prompt %s", file, want.start)
		}
	}

	t.Run("an api-request written before the prompt does not open the turn", func(t *testing.T) {
		file := "host_versions/768436ff-b64c-46c9-aab6-48fbc46b77b4.jsonl"
		ts := turnsByFile[file]
		if len(ts) == 0 || !ts[0].Start.Equal(mustTime(t, "2026-11-14T06:15:55.341Z")) {
			t.Errorf("%s turns %+v, want the first opening at the prompt 06:15:55.341", file, ts)
		}
	})
}
