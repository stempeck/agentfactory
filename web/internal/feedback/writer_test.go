package feedback

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const webUIForm = ".designs/web-ui/prototype-v1/feedback-form.md"

type gateEntry struct {
	ID, Kind, Status, Method, Target, File string
}

func listJSON(t *testing.T, entries ...gateEntry) []byte {
	t.Helper()
	open := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		open = append(open, map[string]any{
			"id": e.ID, "kind": e.Kind, "status": e.Status,
			"destination": map[string]string{"method": e.Method, "target": e.Target, "file": e.File, "section": ""},
		})
	}
	b, err := json.Marshal(map[string]any{"state": "ok", "v": 1, "open": open, "decided": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ruleOne(id, file string) gateEntry {
	return gateEntry{ID: id, Kind: "GATE", Status: "open", Method: "gate", Target: file, File: file}
}

func TestFeedback_OpenGateMatchesIdAndVersion(t *testing.T) {
	open := []struct {
		name  string
		entry gateEntry
	}{
		{"rule 1, open", ruleOne("mem-6", webUIForm)},
		{"rule 1, rephrasing", func() gateEntry { e := ruleOne("mem-6", webUIForm); e.Status = "rephrasing"; return e }()},
	}
	for _, c := range open {
		if id, ok := OpenGate(listJSON(t, c.entry), "web-ui", 1); !ok || id != "mem-6" {
			t.Errorf("%s: OpenGate = %q, %v; want mem-6, true", c.name, id, ok)
		}
	}

	closed := []struct {
		name    string
		raw     []byte
		protoID string
		version int
	}{
		{"another iteration", listJSON(t, ruleOne("mem-6", webUIForm)), "web-ui", 2},
		{"a prototype id that only shares a suffix", listJSON(t, ruleOne("mem-6", webUIForm)), "ui", 1},
		{"a prototype id that only shares a prefix", listJSON(t, ruleOne("mem-6", ".designs/xweb-ui/prototype-v1/feedback-form.md")), "web-ui", 1},
		{"rule 2: mailed to its raiser", listJSON(t, gateEntry{ID: "mem-6", Kind: "GATE", Status: "open", Method: "mail", Target: "alice", File: webUIForm}), "web-ui", 1},
		{"rule 5: method gate, nobody to receive it", listJSON(t, gateEntry{ID: "mem-6", Kind: "GATE", Status: "open", Method: "gate", Target: "", File: webUIForm}), "web-ui", 1},
		{"a mail decision on the same file", listJSON(t, gateEntry{ID: "mem-6", Kind: "MAIL", Status: "open", Method: "gate", Target: webUIForm, File: webUIForm}), "web-ui", 1},
		{"answered", listJSON(t, func() gateEntry { e := ruleOne("mem-6", webUIForm); e.Status = "answered"; return e }()), "web-ui", 1},
		{"withdrawn", listJSON(t, func() gateEntry { e := ruleOne("mem-6", webUIForm); e.Status = "withdrawn"; return e }()), "web-ui", 1},
		{"a feedback-form-v<N>.md path", listJSON(t, ruleOne("mem-6", ".designs/web-ui/feedback-form-v1.md")), "web-ui", 1},
		{"two gates for one prototype", listJSON(t, ruleOne("mem-6", webUIForm), ruleOne("mem-7", webUIForm)), "web-ui", 1},
		{"no gates", listJSON(t), "web-ui", 1},
		{"an error payload", []byte(`{"state":"error","v":1,"error":"store unavailable"}`), "web-ui", 1},
		{"not JSON", []byte(`not json`), "web-ui", 1},
		{"empty", nil, "web-ui", 1},
	}
	for _, c := range closed {
		if id, ok := OpenGate(c.raw, c.protoID, c.version); ok || id != "" {
			t.Errorf("%s: OpenGate = %q, %v; want closed", c.name, id, ok)
		}
	}

	wall, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "cmd", "testdata", "decision-list", "wall.json"))
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := OpenGate(wall, "822", 2); !ok || id != "mem-13" {
		t.Errorf("the list golden: OpenGate(822, 2) = %q, %v; want mem-13, true", id, ok)
	}
	if id, ok := OpenGate(wall, "822", 1); ok {
		t.Errorf("the list golden: OpenGate(822, 1) = %q, true; want closed", id)
	}
}

func TestFeedback_AnswerArgsFromVerdict(t *testing.T) {
	cases := []struct {
		in           Input
		choice, note string
	}{
		{Input{Decision: "APPROVED", Notes: "looks great"}, "approve", "looks great"},
		{Input{Decision: "APPROVED"}, "approve", ""},
		{Input{Decision: "", Notes: "tighten the spacing"}, "changes", "tighten the spacing"},
		{Input{Decision: "REJECTED", Notes: "x"}, "changes", "x"},
		{Input{Decision: "approved", Notes: "x"}, "changes", "x"},
	}
	for _, c := range cases {
		choice, note := AnswerArgs(c.in)
		if choice != c.choice || note != c.note {
			t.Errorf("AnswerArgs(%+v) = %q, %q; want %q, %q", c.in, choice, note, c.choice, c.note)
		}
	}
}
