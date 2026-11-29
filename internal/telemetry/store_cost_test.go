package telemetry

import (
	"os"
	"path/filepath"
	"testing"
)

func costKinds() []string {
	return []string{EventCostCell, EventCostSettle, EventCostBoundary}
}

func lifecycleKinds() []string {
	return []string{EventInstanceStart, EventStepStart, EventStepEnd, EventInstanceEnd,
		EventSessionStart, EventStartupEnd, EventIntervention}
}

// TestAppendEventRefusesKindOnWrongPath pins RL-18: a cost record can only ever reach the cost
// file and a lifecycle record only the step file, so no reader of steps/ can meet a cost kind.
// It fails against a one-directional refusal, a refusal that writes first, and a refusal that
// covers only some of the seven lifecycle kinds.
func TestAppendEventRefusesKindOnWrongPath(t *testing.T) {
	t.Run("the step path refuses every cost kind and writes nothing", func(t *testing.T) {
		for _, kind := range costKinds() {
			dir := mkStore(t)
			if err := AppendEvent(dir, costAt("a", kind, "settle-1", "2026-07-22T18:00:01.000Z")); err == nil {
				t.Errorf("AppendEvent accepted a %s record onto the step path", kind)
			}
			if !absent(liveFile(dir, "steps", "a")) {
				t.Errorf("AppendEvent(%s) created steps/a.jsonl while refusing", kind)
			}
		}
	})

	t.Run("the cost path refuses every lifecycle kind and writes nothing", func(t *testing.T) {
		for _, kind := range lifecycleKinds() {
			dir := mkStore(t)
			e := ev("a", "i1", "s1", 1)
			e.Event = kind
			if err := AppendCostEvent(dir, e); err == nil {
				t.Errorf("AppendCostEvent accepted a %s record onto the cost path", kind)
			}
			if !absent(liveFile(dir, "cost", "a")) {
				t.Errorf("AppendCostEvent(%s) created cost/a.jsonl while refusing", kind)
			}
		}
	})

	t.Run("each kind lands in its own file", func(t *testing.T) {
		for _, kind := range costKinds() {
			dir := mkStore(t)
			if err := AppendCostEvent(dir, costAt("a", kind, "settle-1", "2026-07-22T18:00:01.000Z")); err != nil {
				t.Errorf("AppendCostEvent(%s): %v", kind, err)
				continue
			}
			got, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
			if err != nil {
				t.Fatalf("ReadCostEvents: %v", err)
			}
			if len(got) != 1 || got[0].Event != kind || got[0].SettleID != "settle-1" {
				t.Errorf("ReadCostEvents after one %s append = %+v, want that record", kind, got)
			}
			if !absent(liveFile(dir, "steps", "a")) {
				t.Errorf("a %s record created steps/a.jsonl", kind)
			}
		}
		for _, kind := range lifecycleKinds() {
			dir := mkStore(t)
			e := ev("a", "i1", "s1", 1)
			e.Event = kind
			if err := AppendEvent(dir, e); err != nil {
				t.Errorf("AppendEvent(%s): %v", kind, err)
				continue
			}
			if got, _ := readAll(t, dir, "a"); len(got) != 1 || got[0].Event != kind {
				t.Errorf("ReadEvents after one %s append = %+v, want that record", kind, got)
			}
			if !absent(liveFile(dir, "cost", "a")) {
				t.Errorf("a %s record created cost/a.jsonl", kind)
			}
		}
	})

	t.Run("a hostile agent name cannot escape through the cost path", func(t *testing.T) {
		dir := mkStore(t)
		for _, bad := range []string{"../escape", "..", "a/b", "", ".", "sub/../../out"} {
			if err := AppendCostEvent(dir, costAt(bad, EventCostCell, "settle-1", "2026-07-22T18:00:01.000Z")); err == nil {
				t.Errorf("AppendCostEvent accepted agent name %q; the record path is built from this field", bad)
			}
		}
		for _, outside := range []string{
			filepath.Join(filepath.Dir(dir), "escape.jsonl"),
			filepath.Join(dir, "escape.jsonl"),
		} {
			if _, err := os.Stat(outside); err == nil {
				t.Errorf("a file was created outside the cost dir at %s", outside)
			}
		}
	})
}
