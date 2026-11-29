package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// storeFixtureNow is the retention clock every rotating test starts on: after every fixture stamp
// in this package (ev() is 2026-07-22, at() is 2026-08-30) and within 13 months of all of them, so
// no fixture ages out when the real clock passes 2027-08.
var storeFixtureNow = time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)

// shrinkCaps lowers the rotation threshold for the duration of one test. It is an unexported var
// for exactly this reason: the rotation contract is only observable by crossing it, and crossing
// the real ten-megabyte threshold would mean writing ten megabytes into the test temp dir on every
// run. Rotation now runs the age rule, so the retention clock is pinned with it.
func shrinkCaps(t *testing.T, rotateAt int64) func() {
	t.Helper()
	origRotate, origNow := rotateAtBytes, retentionNow
	rotateAtBytes = rotateAt
	retentionNow = func() time.Time { return storeFixtureNow }
	restore := func() { rotateAtBytes, retentionNow = origRotate, origNow }
	t.Cleanup(restore)
	return restore
}

func setRetentionNow(t *testing.T, now time.Time) {
	t.Helper()
	orig := retentionNow
	retentionNow = func() time.Time { return now }
	t.Cleanup(func() { retentionNow = orig })
}

func shrinkGuard(t *testing.T, bytes int64) {
	t.Helper()
	orig := retentionGuardBytes
	retentionGuardBytes = bytes
	t.Cleanup(func() { retentionGuardBytes = orig })
}

// markExported simulates a successful drain of the given records without going near the
// network, so rotation's cursor-driven behaviour can be exercised on its own.
func markExported(telemetryDir, agent string, exported []StepEvent) error {
	return advanceCursor(telemetryDir, agent, exported)
}

func liveFile(dir, sub, agent string) string {
	return filepath.Join(dir, sub, agent+".jsonl")
}

func genFile(dir, sub, agent, seq string) string {
	return liveFile(dir, sub, agent) + ".g" + seq
}

// generations lists the closed generation names of one record file, ascending.
func generations(t *testing.T, dir, sub, agent string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, sub))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("listing %s: %v", sub, err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), agent+".jsonl.g") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// writeRecords writes record lines straight to a path, the way a closed generation or another
// process's file is found on disk, without going through the code under test.
func writeRecords(t *testing.T, path string, recs ...StepEvent) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(path), err)
	}
	var b []byte
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("encoding fixture record: %v", err)
		}
		b = append(append(b, line...), '\n')
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return b
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("sizing %s: %v", path, err)
	}
	return info.Size()
}

func absent(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func lineSize(t *testing.T, r StepEvent) int64 {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("encoding fixture record: %v", err)
	}
	return int64(len(b)) + 1
}

// stepAt is a closed step record with its own stamp; StepID names it in assertions.
func stepAt(agent, step, ts string) StepEvent {
	e := ev(agent, "i1", step, 1)
	e.TS = ts
	return e
}

func costAt(agent, kind, settleID, ts string) StepEvent {
	return StepEvent{
		V: SchemaVersion, Event: kind, TS: ts,
		Agent: agent, WorktreeID: "wt-03478d", InstanceID: "i1",
		StepID: settleID, SessionID: "sess-1",
		CostRule: 1, Scope: "step", SettleID: settleID,
	}
}

func stepIDs(evs []StepEvent) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.StepID)
	}
	return out
}

// retentionCounts and retentionRecord are this suite's own reading of the on-disk retention
// record, so a rename in the implementation cannot pass by renaming both sides.
type retentionCounts struct {
	DeletedByAgeRecords       int    `json:"deleted_by_age_records"`
	DeletedByAgeGenerations   int    `json:"deleted_by_age_generations"`
	DeletedByGuardRecords     int    `json:"deleted_by_guard_records"`
	DeletedByGuardGenerations int    `json:"deleted_by_guard_generations"`
	GuardHits                 int    `json:"guard_hits"`
	DeletedUnexportedRecords  int    `json:"deleted_unexported_records"`
	DeletedThroughTS          string `json:"deleted_through_ts"`
}

type retentionRecord struct {
	V     int             `json:"v"`
	Steps retentionCounts `json:"steps"`
	Cost  retentionCounts `json:"cost"`
}

func readRetention(t *testing.T, dir, agent string) retentionRecord {
	t.Helper()
	path := filepath.Join(dir, "retention", agent+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no retention record at %s: %v", path, err)
	}
	var rec retentionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("retention record does not parse: %v\n%s", err, raw)
	}
	return rec
}

func sameInstant(t *testing.T, got, want string) bool {
	t.Helper()
	g, err := time.Parse(time.RFC3339Nano, got)
	if err != nil {
		return false
	}
	w, err := time.Parse(time.RFC3339Nano, want)
	if err != nil {
		t.Fatalf("bad fixture stamp %q", want)
	}
	return g.Equal(w)
}

func mustParse(t *testing.T, ts string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		t.Fatalf("bad fixture stamp %q: %v", ts, err)
	}
	return at
}
