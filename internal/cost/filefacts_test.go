package cost

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// These fixtures carry prompt and command text, so they live here in memory and never under
// testdata/corpus/, which TestCorpusIsContentFree keeps free of content.

func userRecord(ts, sid, entrypoint, cwd string, content any) map[string]any {
	return map[string]any{"type": "user", "timestamp": ts, "sessionId": sid, "entrypoint": entrypoint,
		"cwd": cwd, "message": map[string]any{"role": "user", "content": content}}
}

func bashUse(id, ts, toolUseID, command string, background bool) map[string]any {
	input := map[string]any{"command": command}
	if background {
		input["run_in_background"] = true
	}
	return map[string]any{"type": "assistant", "timestamp": ts, "version": "2.1.322", "message": map[string]any{
		"id": id, "model": "claude-fable-5", "stop_reason": "tool_use", "usage": usageOf(10, 5, 0, 0, 0),
		"content": []any{map[string]any{"type": "tool_use", "id": toolUseID, "name": "Bash", "input": input}},
	}}
}

func bashResult(ts, toolUseID, backgroundTaskID string) map[string]any {
	r := map[string]any{"type": "user", "timestamp": ts,
		"message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": toolUseID}}}}
	if backgroundTaskID != "" {
		r["toolUseResult"] = map[string]any{"backgroundTaskId": backgroundTaskID}
	} else {
		r["toolUseResult"] = map[string]any{}
	}
	return r
}

// notificationText carries both the background task id and the tool-use id, so the fixture does
// not decide which of the two a finish is joined on.
func notificationText(toolUseID, taskID string) string {
	return "<task-notification>\n<task-id>" + taskID + "</task-id>\n<tool-use-id>" + toolUseID +
		"</tool-use-id>\n<status>completed</status>\n</task-notification>"
}

func queueDone(ts, toolUseID, taskID string) map[string]any {
	return map[string]any{"type": "queue-operation", "operation": "enqueue", "timestamp": ts,
		"sessionId": "sid-1", "content": notificationText(toolUseID, taskID)}
}

func taskNotification(ts, toolUseID, taskID string) map[string]any {
	return map[string]any{"type": "user", "timestamp": ts, "turnOrigin": "task_notification",
		"message": map[string]any{"role": "user", "content": notificationText(toolUseID, taskID)}}
}

func hostEnd() map[string]any { return map[string]any{"type": "cost-state"} }

func fidelityInput(stepID, secret string) string {
	return "Current step:\nFormula: design-v7\nStep ID: " + stepID + "\nStep title: Phase 3\nIs gate step: false\n\n" +
		"Step description (the contract the agent must follow this turn):\n" + secret + "\n\n---\n\n" +
		"Assistant response: " + secret + "\n\n---\n\n"
}

func qualityInput(secret string) string {
	return "Assistant response: " + secret + "\n\n---\n\n"
}

func scanOne(t *testing.T, r io.Reader) (Scan, FileFacts) {
	t.Helper()
	s := ScanTranscripts([]Transcript{{Name: "f.jsonl", Session: "sid-1", Main: true, Part: telemetry.PartOwn, R: r}})
	if len(s.Files) != 1 {
		t.Fatalf("scan returned %d file facts, want 1", len(s.Files))
	}
	return s, s.Files[0]
}

func noText(t *testing.T, s Scan, secrets ...string) {
	t.Helper()
	dump := fmt.Sprintf("%+v", s)
	for _, secret := range secrets {
		if strings.Contains(dump, secret) {
			t.Errorf("the scan returned prompt or command text %q; it is matched in memory and never returned", secret)
		}
	}
}

func sameBash(a, b BashCall) bool {
	return a.ToolUseID == b.ToolUseID && a.Emitted.Equal(b.Emitted) && a.Result.Equal(b.Result) &&
		a.Finished.Equal(b.Finished) && a.Background == b.Background && a.NamesClaude == b.NamesClaude
}

// TestScanReturnsDiscoveryFacts pins RL-46's file facts: what one
// scan of a transcript must tell attribution and the completeness proofs, without returning the
// prompt or command text it matched.
func TestScanReturnsDiscoveryFacts(t *testing.T) {
	t.Run("the first user record names the session's entrypoint, cwd and id", func(t *testing.T) {
		_, f := scanOne(t, jsonl(t,
			map[string]any{"type": "system", "timestamp": "2026-08-01T10:00:00.000Z", "sessionId": "sid-other",
				"cwd": "/elsewhere", "entrypoint": "sdk-cli"},
			userRecord("2026-08-01T10:00:01.000Z", "sid-1", "cli", "/w/agents/engineer", "go"),
			assistant("m1", "2026-08-01T10:00:02.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
			userRecord("2026-08-01T10:00:03.000Z", "sid-2", "sdk-cli", "/w/other", "again"),
		))
		if f.Entrypoint != "cli" || f.Cwd != "/w/agents/engineer" || f.SessionID != "sid-1" {
			t.Errorf("entrypoint/cwd/sessionId = %q/%q/%q, want cli//w/agents/engineer/sid-1 (the FIRST user record's)",
				f.Entrypoint, f.Cwd, f.SessionID)
		}
	})

	t.Run("the header kind of the first prompt, and the fidelity header's Step ID", func(t *testing.T) {
		const secret = "SECRET-PROMPT-BODY"
		cases := []struct {
			name, first, second string
			kind, stepID        string
		}{
			{"fidelity grader", fidelityInput("phase-3", secret), "", HeaderFidelity, "phase-3"},
			{"quality grader", qualityInput(secret), "", HeaderQuality, ""},
			{"an agent's own prompt", "please continue " + secret, "", "", ""},
			{"quality header text not at the start", "note: " + qualityInput(secret), "", "", ""},
			{"a header on a later prompt only", "first " + secret, fidelityInput("phase-9", secret), "", ""},
		}
		for _, c := range cases {
			recs := []map[string]any{
				userRecord("2026-08-01T10:00:01.000Z", "sid-1", "sdk-cli", "/w/agents/engineer", c.first),
				assistant("m1", "2026-08-01T10:00:02.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
			}
			if c.second != "" {
				recs = append(recs, userRecord("2026-08-01T10:00:03.000Z", "sid-1", "sdk-cli", "/w/agents/engineer", c.second))
			}
			s, f := scanOne(t, jsonl(t, recs...))
			if f.Header != c.kind || f.HeaderStepID != c.stepID {
				t.Errorf("%s: header = %q, step id = %q; want %q, %q", c.name, f.Header, f.HeaderStepID, c.kind, c.stepID)
			}
			noText(t, s, secret)
		}
	})

	t.Run("each Bash call's emission, result and background finish, and whether it names claude", func(t *testing.T) {
		at := func(sec int) string { return fmt.Sprintf("2026-08-01T10:00:%02d.000Z", sec) }
		s, f := scanOne(t, jsonl(t,
			userRecord(at(0), "sid-1", "cli", "/w/agents/engineer", "go"),
			bashUse("m1", at(1), "tu1", "claude -p 'review this change'", false),
			bashResult(at(2), "tu1", ""),
			bashUse("m2", at(3), "tu2", "./run-suite.sh", true),
			bashResult(at(4), "tu2", "bg-2"),
			queueDone(at(6), "tu2", "bg-2"),
			bashUse("m3", at(7), "tu3", "sleep 5 && claude -p 'nested task'", true),
			bashResult(at(8), "tu3", "bg-3"),
			taskNotification(at(9), "tu3", "bg-3"),
			bashUse("m4", at(10), "tu4", "./forever-loop.sh", true),
			bashResult(at(11), "tu4", "bg-4"),
			bashUse("m5", at(12), "tu5", "./both-shapes.sh", true),
			bashResult(at(13), "tu5", "bg-5"),
			taskNotification(at(14), "tu5", "bg-5"),
			queueDone(at(15), "tu5", "bg-5"),
			queueDone(at(16), "tu-unrelated", "bg-x"),
			map[string]any{"type": "assistant", "timestamp": at(17), "message": map[string]any{
				"id": "m6", "model": "claude-fable-5", "stop_reason": "end_turn", "usage": usageOf(10, 5, 0, 0, 0),
				"content": []any{map[string]any{"type": "tool_use", "id": "tu6", "name": "Read",
					"input": map[string]any{"file_path": "claude"}}},
			}},
		))
		ts := func(sec int) time.Time { return mustTime(t, at(sec)) }
		want := []BashCall{
			{ToolUseID: "tu1", Emitted: ts(1), Result: ts(2), NamesClaude: true},
			{ToolUseID: "tu2", Emitted: ts(3), Result: ts(4), Finished: ts(6), Background: true},
			{ToolUseID: "tu3", Emitted: ts(7), Result: ts(8), Finished: ts(9), Background: true, NamesClaude: true},
			{ToolUseID: "tu4", Emitted: ts(10), Result: ts(11), Background: true},
			// RL-62: with both completion shapes, the earlier one is the finish.
			{ToolUseID: "tu5", Emitted: ts(12), Result: ts(13), Finished: ts(14), Background: true},
		}
		if len(f.Bash) != len(want) {
			t.Fatalf("Bash calls = %+v, want %d (the Read call is not one)", f.Bash, len(want))
		}
		for i := range want {
			if !sameBash(f.Bash[i], want[i]) {
				t.Errorf("Bash call %d = %+v, want %+v", i, f.Bash[i], want[i])
			}
		}
		noText(t, s, "review this change", "run-suite.sh", "nested task", "forever-loop.sh", "both-shapes.sh")
	})

	t.Run("the host's end record proves the end only when it is last and nothing partial follows", func(t *testing.T) {
		if HostEndRecordType != "cost-state" {
			t.Errorf("HostEndRecordType = %q, want %q", HostEndRecordType, "cost-state")
		}
		body := func() []map[string]any {
			return []map[string]any{
				prompt("2026-08-01T10:00:01.000Z"),
				assistant("m1", "2026-08-01T10:00:02.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
			}
		}
		withTail := func(r io.Reader, tail string) io.Reader {
			b, _ := io.ReadAll(r)
			return bytes.NewReader(append(b, tail...))
		}
		cases := []struct {
			name  string
			r     io.Reader
			ended bool
		}{
			{"end record last", jsonl(t, append(body(), hostEnd())...), true},
			{"records after the end record (a resumed session)", jsonl(t, append(append(body(), hostEnd()),
				prompt("2026-08-01T11:00:00.000Z"),
				assistant("m2", "2026-08-01T11:00:01.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)))...), false},
			{"a partial line after the end record", withTail(jsonl(t, append(body(), hostEnd())...), `{"type":"assist`), false},
			{"no end record", jsonl(t, body()...), false},
		}
		for _, c := range cases {
			_, f := scanOne(t, c.r)
			if f.Ended != c.ended {
				t.Errorf("%s: Ended = %v, want %v", c.name, f.Ended, c.ended)
			}
		}
	})

	t.Run("the last request in file order and its stop_reason", func(t *testing.T) {
		cases := []struct {
			name     string
			recs     []map[string]any
			stop     string
			trailing bool
		}{
			{"file order, not timestamp order", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m1", "2026-08-01T10:00:05.000Z", "claude-fable-5", "", usageOf(10, 5, 0, 0, 0)),
				assistant("m1", "2026-08-01T10:00:06.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
				assistant("m2", "2026-08-01T10:00:01.000Z", "claude-fable-5", "tool_use", usageOf(10, 5, 0, 0, 0)),
			}, "tool_use", false},
			{"the non-null stop_reason among the request's records", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m3", "2026-08-01T10:00:01.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
				assistant("m3", "2026-08-01T10:00:02.000Z", "claude-fable-5", "", usageOf(10, 5, 0, 0, 0)),
			}, "end_turn", false},
			{"a user record after the last request", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m4", "2026-08-01T10:00:01.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
				prompt("2026-08-01T10:00:02.000Z"),
			}, "end_turn", true},
			{"the host's end record is not a following record", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m5", "2026-08-01T10:00:01.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
				hostEnd(),
			}, "end_turn", false},
		}
		for _, c := range cases {
			_, f := scanOne(t, jsonl(t, c.recs...))
			if f.LastStopReason != c.stop || f.RecordsAfterLastRequest != c.trailing {
				t.Errorf("%s: LastStopReason = %q, RecordsAfterLastRequest = %v; want %q, %v",
					c.name, f.LastStopReason, f.RecordsAfterLastRequest, c.stop, c.trailing)
			}
		}
	})

	t.Run("records of one message that disagree on usage", func(t *testing.T) {
		cases := []struct {
			name      string
			recs      []map[string]any
			disagrees bool
		}{
			{"differing usage within one message", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m1", "2026-08-01T10:00:01.000Z", "claude-fable-5", "", usageOf(10, 5, 0, 0, 0)),
				assistant("m1", "2026-08-01T10:00:02.000Z", "claude-fable-5", "end_turn", usageOf(10, 9, 0, 0, 0)),
			}, true},
			{"identical usage within one message", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m1", "2026-08-01T10:00:01.000Z", "claude-fable-5", "", usageOf(10, 5, 0, 0, 0)),
				assistant("m1", "2026-08-01T10:00:02.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
			}, false},
			{"differing usage across messages", []map[string]any{
				prompt("2026-08-01T10:00:00.000Z"),
				assistant("m1", "2026-08-01T10:00:01.000Z", "claude-fable-5", "end_turn", usageOf(10, 5, 0, 0, 0)),
				assistant("m2", "2026-08-01T10:00:02.000Z", "claude-fable-5", "end_turn", usageOf(10, 9, 0, 0, 0)),
			}, false},
		}
		for _, c := range cases {
			_, f := scanOne(t, jsonl(t, c.recs...))
			if f.UsageDisagrees != c.disagrees {
				t.Errorf("%s: UsageDisagrees = %v, want %v", c.name, f.UsageDisagrees, c.disagrees)
			}
		}
	})
}
