package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

// Both stamps have the same length, so swapping one for the other rewrites a generation without
// changing its size. Against storeFixtureNow's cutoff (2025-07-31) the first is kept and the
// second has aged out.
const (
	gcRecentTS = "2026-08-01T00:00:00.000Z"
	gcAgedTS   = "2025-01-01T00:00:00.000Z"
)

// genCachePath is the decided sidecar location. Only the tests that spoil a sidecar need it; the
// behaviour tests observe the cache through deletions alone.
func genCachePath(dir, agent string) string {
	return filepath.Join(dir, "retention", agent+".gencache")
}

// genKey is what the cache keys a closed generation on besides its name.
type genKey struct {
	size  int64
	mtime time.Time
	ino   uint64
}

func genKeyOf(t *testing.T, path string) genKey {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no inode for %s on this platform", path)
	}
	return genKey{size: info.Size(), mtime: info.ModTime(), ino: uint64(st.Ino)}
}

func encodeRecords(t *testing.T, recs ...StepEvent) []byte {
	t.Helper()
	var b []byte
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("encoding fixture record: %v", err)
		}
		b = append(append(b, line...), '\n')
	}
	return b
}

// overwriteFromStart rewrites a file through its existing inode, never truncating it.
func overwriteFromStart(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	if _, err := f.WriteAt(data, 0); err != nil {
		f.Close()
		t.Fatalf("rewriting %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("closing %s: %v", path, err)
	}
}

// appendLate is a writer that opened the live file before rotation renamed it, appending after.
func appendLate(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		t.Fatalf("appending to %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("closing %s: %v", path, err)
	}
}

func setMtime(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("setting mtime of %s: %v", path, err)
	}
}

// rewriteKeepingKey swaps a generation's content for data of the same length and puts its mtime
// back, so that only a re-parse can tell the generation changed.
func rewriteKeepingKey(t *testing.T, path string, data []byte, key genKey) {
	t.Helper()
	if int64(len(data)) != key.size {
		t.Fatalf("fixture premise: the rewrite is %d bytes, the generation %d", len(data), key.size)
	}
	overwriteFromStart(t, path, data)
	setMtime(t, path, key.mtime)
	if got := genKeyOf(t, path); got.size != key.size || !got.mtime.Equal(key.mtime) || got.ino != key.ino {
		t.Fatalf("fixture premise: the rewrite moved the key from %+v to %+v", key, got)
	}
}

func rotate(t *testing.T, dir, what string, trigger StepEvent) {
	t.Helper()
	runWithDeadline(t, what, func() error { return AppendEvent(dir, trigger) })
}

func firstRotation(t *testing.T, dir string) {
	t.Helper()
	rotate(t, dir, "first rotation", stepAt("a", "first-rotation", "2026-08-30T10:00:00.000Z"))
	if absent(genFile(dir, "steps", "a", "000002")) {
		t.Fatalf("fixture premise: the first append did not close steps g000002")
	}
}

func secondRotation(t *testing.T, dir string) {
	t.Helper()
	rotate(t, dir, "second rotation", stepAt("a", "second-rotation", "2026-08-30T11:00:00.000Z"))
	if absent(genFile(dir, "steps", "a", "000003")) {
		t.Fatalf("fixture premise: the second append did not close steps g000003")
	}
}

func retentionOrZero(t *testing.T, dir, agent string) retentionRecord {
	t.Helper()
	if absent(filepath.Join(dir, "retention", agent+".json")) {
		return retentionRecord{}
	}
	return readRetention(t, dir, agent)
}

// requireAgedOut asserts the age rule deleted steps g000001, holding records records, as the
// only deletion of the second rotation.
func requireAgedOut(t *testing.T, dir string, records int) {
	t.Helper()
	if !absent(genFile(dir, "steps", "a", "000001")) {
		t.Errorf("steps g000001 survived the second rotation: it changed after the first one and now holds only " +
			"records before the cutoff, so it must be re-parsed and aged out")
	}
	for _, seq := range []string{"000002", "000003"} {
		if absent(genFile(dir, "steps", "a", seq)) {
			t.Errorf("steps g%s was deleted; it holds a record after the cutoff", seq)
		}
	}
	got := retentionOrZero(t, dir, "a")
	through := got.Steps.DeletedThroughTS
	got.Steps.DeletedThroughTS = ""
	want := retentionCounts{DeletedByAgeRecords: records, DeletedByAgeGenerations: 1, DeletedUnexportedRecords: records}
	if got.Steps != want || !sameInstant(t, through, gcAgedTS) {
		t.Errorf("steps retention = %+v through %q, want %+v through %s", got.Steps, through, want, gcAgedTS)
	}
	if got.Cost != (retentionCounts{}) {
		t.Errorf("cost retention = %+v, want zero: no cost generation exists", got.Cost)
	}
}

// TestRetentionGenCacheTrustsAnUnchangedGeneration pins T8: a rotation takes a closed generation's
// newest record from the cache when its name, size, mtime and inode are what an earlier rotation
// recorded, instead of re-parsing it. Between the rotations the generation is rewritten in place
// with a stamp that has aged out, keeping its key, so only a re-parse can see the change. It fails
// against a rotation that parses every closed generation every time, and against a cache written
// only by a rotation that deleted something.
func TestRetentionGenCacheTrustsAnUnchangedGeneration(t *testing.T) {
	dir := mkStore(t)
	target := genFile(dir, "steps", "a", "000001")
	known := stepAt("a", "known", gcRecentTS)
	writeRecords(t, target, known)

	shrinkCaps(t, 1)
	firstRotation(t, dir)
	aged := known
	aged.TS = gcAgedTS
	rewriteKeepingKey(t, target, encodeRecords(t, aged), genKeyOf(t, target))
	secondRotation(t, dir)

	if absent(target) {
		t.Errorf("steps g000001 was deleted by the second rotation: its key is unchanged since the first rotation, " +
			"so its newest record must come from the cache (kept), not from re-parsing it (aged out)")
	}
	if rec := retentionOrZero(t, dir, "a"); rec.Steps != (retentionCounts{}) || rec.Cost != (retentionCounts{}) {
		t.Errorf("retention = %+v, want no deletion: g000001 is a cache hit and nothing is near the guard", rec)
	}
}

// TestRetentionGenCacheSidecarBesideRetentionRecord pins where the cache lives, which the
// spoiled-sidecar tests below depend on: retention/<agent>.gencache, written by every rotation,
// including one that deletes nothing. The strict retention record keeps its shape and is still
// written only when something is deleted.
func TestRetentionGenCacheSidecarBesideRetentionRecord(t *testing.T) {
	dir := mkStore(t)
	writeRecords(t, genFile(dir, "steps", "a", "000001"), stepAt("a", "known", gcRecentTS))

	shrinkCaps(t, 1)
	firstRotation(t, dir)

	if absent(genCachePath(dir, "a")) {
		t.Errorf("no generation cache at retention/a.gencache after a rotation that deleted nothing")
	}
	if !absent(filepath.Join(dir, "retention", "a.json")) {
		t.Errorf("a rotation that deleted nothing wrote retention/a.json; the cache must not ride in the strict retention record")
	}
	fieldsOf := func(v any) []string {
		var out []string
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			out = append(out, rt.Field(i).Tag.Get("json"))
		}
		return out
	}
	if got, want := fieldsOf(RetentionRecord{}), []string{"v", "steps", "cost"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RetentionRecord fields = %v, want %v", got, want)
	}
	wantCounts := []string{"deleted_by_age_records", "deleted_by_age_generations", "deleted_by_guard_records",
		"deleted_by_guard_generations", "guard_hits", "deleted_unexported_records", "deleted_through_ts,omitempty"}
	if got := fieldsOf(RetentionCounts{}); !reflect.DeepEqual(got, wantCounts) {
		t.Errorf("RetentionCounts fields = %v, want %v", got, wantCounts)
	}
}

// TestRetentionGenCacheReparsesAChangedGeneration pins the other half of the key: a closed
// generation whose size, mtime or inode moved after a rotation recorded it is re-parsed, and its
// new newest record decides. Appends take no agent lock, so a closed generation can still grow;
// an older binary can rename a different file onto a name. Each case fails against a cache that
// leaves out the key part it changes.
func TestRetentionGenCacheReparsesAChangedGeneration(t *testing.T) {
	stampMtime := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	stampless := stepAt("a", "stampless", "")
	late := stepAt("a", "late", gcAgedTS)

	t.Run("a late append gives a stampless generation its first stamp, which has aged out", func(t *testing.T) {
		dir := mkStore(t)
		target := genFile(dir, "steps", "a", "000001")
		writeRecords(t, target, stampless)
		setMtime(t, target, stampMtime)

		shrinkCaps(t, 1)
		firstRotation(t, dir)
		before := genKeyOf(t, target)
		appendLate(t, target, encodeRecords(t, late))
		if after := genKeyOf(t, target); after.size == before.size || after.ino != before.ino {
			t.Fatalf("fixture premise: the late append moved the key from %+v to %+v", before, after)
		}
		secondRotation(t, dir)

		requireAgedOut(t, dir, 2)
	})

	t.Run("size changed; mtime and inode kept", func(t *testing.T) {
		dir := mkStore(t)
		target := genFile(dir, "steps", "a", "000001")
		writeRecords(t, target, stampless)
		setMtime(t, target, stampMtime)

		shrinkCaps(t, 1)
		firstRotation(t, dir)
		before := genKeyOf(t, target)
		appendLate(t, target, encodeRecords(t, late))
		setMtime(t, target, before.mtime)
		if after := genKeyOf(t, target); after.size == before.size || !after.mtime.Equal(before.mtime) || after.ino != before.ino {
			t.Fatalf("fixture premise: want only the size moved, got %+v -> %+v", before, after)
		}
		secondRotation(t, dir)

		requireAgedOut(t, dir, 2)
	})

	t.Run("mtime changed; size and inode kept", func(t *testing.T) {
		dir := mkStore(t)
		target := genFile(dir, "steps", "a", "000001")
		known := stepAt("a", "known", gcRecentTS)
		writeRecords(t, target, known)

		shrinkCaps(t, 1)
		firstRotation(t, dir)
		before := genKeyOf(t, target)
		aged := known
		aged.TS = gcAgedTS
		overwriteFromStart(t, target, encodeRecords(t, aged))
		setMtime(t, target, before.mtime.Add(time.Second))
		if after := genKeyOf(t, target); after.size != before.size || after.mtime.Equal(before.mtime) || after.ino != before.ino {
			t.Fatalf("fixture premise: want only the mtime moved, got %+v -> %+v", before, after)
		}
		secondRotation(t, dir)

		requireAgedOut(t, dir, 1)
	})

	t.Run("inode changed; size and mtime kept", func(t *testing.T) {
		dir := mkStore(t)
		target := genFile(dir, "steps", "a", "000001")
		known := stepAt("a", "known", gcRecentTS)
		writeRecords(t, target, known)

		shrinkCaps(t, 1)
		firstRotation(t, dir)
		before := genKeyOf(t, target)
		aged := known
		aged.TS = gcAgedTS
		replacement := filepath.Join(filepath.Dir(target), "replacement.tmp")
		writeRecords(t, replacement, aged)
		setMtime(t, replacement, before.mtime)
		if err := os.Rename(replacement, target); err != nil {
			t.Fatalf("renaming the replacement onto g000001: %v", err)
		}
		if after := genKeyOf(t, target); after.size != before.size || !after.mtime.Equal(before.mtime) || after.ino == before.ino {
			t.Fatalf("fixture premise: want only the inode moved, got %+v -> %+v", before, after)
		}
		secondRotation(t, dir)

		requireAgedOut(t, dir, 1)
	})
}

type sidecarCondition struct {
	name  string
	spoil func(t *testing.T, path string)
}

func writeSidecar(content string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
}

// unusableSidecars are the sidecars a reader must treat as an empty cache, never as an error.
var unusableSidecars = []sidecarCondition{
	{"absent", func(t *testing.T, path string) {
		t.Helper()
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removing %s: %v", path, err)
		}
	}},
	{"empty", writeSidecar("")},
	{"truncated JSON", writeSidecar(`{"v":1,"entries":[{"name":"a.jsonl.g0000`)},
	{"not an object", writeSidecar(`["a.jsonl.g000001"]`)},
	{"another version", func(t *testing.T, path string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		var doc map[string]json.RawMessage
		var v int64
		if err := json.Unmarshal(raw, &doc); err != nil || json.Unmarshal(doc["v"], &v) != nil {
			t.Fatalf("fixture premise: %s is not a JSON object with an integer v: %s", path, raw)
		}
		doc["v"], _ = json.Marshal(v + 1)
		bumped, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encoding the bumped sidecar: %v", err)
		}
		writeSidecar(string(bumped))(t, path)
	}},
}

// TestRetentionGenCacheUnusableSidecarIsAnEmptyCache pins that only a readable sidecar of the
// current version is trusted. The generation is rewritten keeping its key, as in
// TestRetentionGenCacheTrustsAnUnchangedGeneration, so a cache that honoured the spoiled sidecar
// would keep it; an empty cache re-parses and ages it out. A sidecar that fails the rotation fails
// the append.
func TestRetentionGenCacheUnusableSidecarIsAnEmptyCache(t *testing.T) {
	for _, c := range unusableSidecars {
		t.Run(c.name, func(t *testing.T) {
			dir := mkStore(t)
			target := genFile(dir, "steps", "a", "000001")
			known := stepAt("a", "known", gcRecentTS)
			writeRecords(t, target, known)

			shrinkCaps(t, 1)
			firstRotation(t, dir)
			aged := known
			aged.TS = gcAgedTS
			rewriteKeepingKey(t, target, encodeRecords(t, aged), genKeyOf(t, target))
			c.spoil(t, genCachePath(dir, "a"))
			secondRotation(t, dir)

			requireAgedOut(t, dir, 1)
		})
	}
}

// TestRetentionGenCacheDeletesWhatTheRuleDeletes pins that the cache changes which generations
// are parsed, never which are deleted or how deletions are counted. One rotation records every
// closed generation of both files; the clock then moves a year and the guard drops, so the next
// rotation ages out the legacy .1, steps g000001 and cost g000001 and guards out the two oldest
// survivors across both files. The outcome is the same whether that rotation finds the sidecar
// the first one wrote or an unusable one.
func TestRetentionGenCacheDeletesWhatTheRuleDeletes(t *testing.T) {
	conditions := append([]sidecarCondition{{"as the previous rotation wrote it", func(*testing.T, string) {}}}, unusableSidecars...)
	for _, c := range conditions {
		t.Run(c.name, func(t *testing.T) {
			dir := mkStore(t)
			step := func(seq string) string { return genFile(dir, "steps", "a", seq) }
			cost := func(seq string) string { return genFile(dir, "cost", "a", seq) }
			legacy := liveFile(dir, "steps", "a") + ".1"

			l1 := stepAt("a", "l1", "2026-05-01T00:00:00.000Z")
			a1 := stepAt("a", "a1", "2026-06-01T00:00:00.000Z")
			a2 := stepAt("a", "a2", "2026-07-01T00:00:00.000Z")
			b1 := stepAt("a", "b1", "2026-08-10T00:00:00.000Z")
			b2 := stepAt("a", "b2", "2026-08-11T00:00:00.000Z")
			writeRecords(t, legacy, l1)
			writeRecords(t, step("000001"), a1, a2)
			writeRecords(t, step("000002"), b1, b2)
			writeRecords(t, step("000003"), stepAt("a", "c1", "2026-08-20T00:00:00.000Z"))
			writeRecords(t, cost("000001"), costAt("a", EventCostCell, "k1", "2026-07-15T00:00:00.000Z"))
			writeRecords(t, cost("000002"), costAt("a", EventCostCell, "k2", "2026-08-12T00:00:00.000Z"))
			if err := markExported(dir, "a", []StepEvent{l1, a1, a2, b1}); err != nil {
				t.Fatalf("markExported: %v", err)
			}

			shrinkCaps(t, 1)
			rotate(t, dir, "first rotation", stepAt("a", "t1", "2026-08-30T10:00:00.000Z"))
			for _, p := range []string{legacy, step("000001"), step("000002"), step("000003"), step("000004"), cost("000001"), cost("000002")} {
				if absent(p) {
					t.Fatalf("fixture premise: %s is missing after the first rotation, which must delete nothing", p)
				}
			}

			c.spoil(t, genCachePath(dir, "a"))

			second := stepAt("a", "t2", "2027-08-30T10:00:00.000Z")
			setRetentionNow(t, time.Date(2027, 8, 31, 0, 0, 0, 0, time.UTC))
			// Under the guard once steps g000002 and cost g000002, the two oldest survivors of the
			// age rule, are gone.
			shrinkGuard(t, fileSize(t, step("000003"))+fileSize(t, step("000004"))+lineSize(t, second))
			rotate(t, dir, "second rotation", second)

			rel := func(p string) string { r, _ := filepath.Rel(dir, p); return r }
			for _, p := range []string{legacy, step("000001"), step("000002"), cost("000001"), cost("000002")} {
				if !absent(p) {
					t.Errorf("%s survived the second rotation", rel(p))
				}
			}
			for _, p := range []string{step("000003"), step("000004"), step("000005")} {
				if absent(p) {
					t.Errorf("%s was deleted by the second rotation", rel(p))
				}
			}

			got, stats := readAll(t, dir, "a")
			if g, want := stepIDs(got), []string{"c1", "t1", "t2"}; !reflect.DeepEqual(g, want) {
				t.Errorf("readable steps = %v, want %v", g, want)
			}
			if stats.Dropped != 2 || stats.DroppedUnexported != 1 {
				t.Errorf("stats = %+v, want Dropped 2 (b1, b2 guarded out) and DroppedUnexported 1 (b2)", stats)
			}
			costs, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
			if err != nil {
				t.Fatalf("ReadCostEvents: %v", err)
			}
			if len(costs) != 0 {
				t.Errorf("readable cost = %v, want none", stepIDs(costs))
			}

			rec := readRetention(t, dir, "a")
			wantSteps := retentionCounts{DeletedByAgeRecords: 3, DeletedByAgeGenerations: 2, DeletedByGuardRecords: 2,
				DeletedByGuardGenerations: 1, GuardHits: 1, DeletedUnexportedRecords: 1, DeletedThroughTS: rec.Steps.DeletedThroughTS}
			if rec.Steps != wantSteps || !sameInstant(t, rec.Steps.DeletedThroughTS, "2026-08-11T00:00:00.000Z") {
				t.Errorf("steps retention = %+v, want %+v through 2026-08-11T00:00:00.000Z", rec.Steps, wantSteps)
			}
			wantCost := retentionCounts{DeletedByAgeRecords: 1, DeletedByAgeGenerations: 1, DeletedByGuardRecords: 1,
				DeletedByGuardGenerations: 1, GuardHits: 1, DeletedThroughTS: rec.Cost.DeletedThroughTS}
			if rec.Cost != wantCost || !sameInstant(t, rec.Cost.DeletedThroughTS, "2026-08-12T00:00:00.000Z") {
				t.Errorf("cost retention = %+v, want %+v through 2026-08-12T00:00:00.000Z", rec.Cost, wantCost)
			}
		})
	}
}

// TestRetentionGenCacheVerifiesBeforeDeleting pins the one direction in which a cached value could
// do harm that cannot be undone: a cache entry that says aged-out for a generation that now holds a
// recent record. The generation is chosen for deletion, parsed for its count, found to disagree,
// and kept.
func TestRetentionGenCacheVerifiesBeforeDeleting(t *testing.T) {
	dir := mkStore(t)
	target := genFile(dir, "steps", "a", "000001")
	known := stepAt("a", "known", gcAgedTS)
	writeRecords(t, target, known)

	shrinkCaps(t, 1)
	setRetentionNow(t, time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC))
	firstRotation(t, dir)
	if absent(target) {
		t.Fatalf("fixture premise: g000001 is within 13 months of the first rotation's clock, yet it was deleted")
	}
	recent := known
	recent.TS = gcRecentTS
	rewriteKeepingKey(t, target, encodeRecords(t, recent), genKeyOf(t, target))
	setRetentionNow(t, storeFixtureNow)
	secondRotation(t, dir)

	if absent(target) {
		t.Errorf("steps g000001 was deleted on its cached newest record although the file now holds a recent one")
	}
	if rec := retentionOrZero(t, dir, "a"); rec.Steps != (retentionCounts{}) || rec.Cost != (retentionCounts{}) {
		t.Errorf("retention = %+v, want no deletion", rec)
	}
}

// TestRetentionGenCacheParsesTheStepSpanBeforeCountingUnexported pins that a rotation deleting a step
// generation parses every step generation, cache hits included: locateUnexported finds the export
// bookmark across the whole span, and a bookmark in a generation left unparsed would make every
// deleted record count as unexported. Here the deleted g000001 holds an exported record and the
// bookmark sits in the cached, retained g000002.
func TestRetentionGenCacheParsesTheStepSpanBeforeCountingUnexported(t *testing.T) {
	for _, c := range []struct {
		name   string
		second StepEvent
		before func(t *testing.T, dir string, second StepEvent)
		want   retentionCounts
	}{
		{"aged out", stepAt("a", "t2", "2027-07-14T10:00:00.000Z"), func(t *testing.T, _ string, _ StepEvent) {
			setRetentionNow(t, time.Date(2027, 7, 15, 0, 0, 0, 0, time.UTC))
		}, retentionCounts{DeletedByAgeRecords: 1, DeletedByAgeGenerations: 1}},
		{"guarded out", stepAt("a", "t2", "2026-08-30T11:00:00.000Z"), func(t *testing.T, dir string, second StepEvent) {
			var kept int64
			for _, seq := range []string{"000002", "000003", "000004"} {
				kept += fileSize(t, genFile(dir, "steps", "a", seq))
			}
			shrinkGuard(t, kept+lineSize(t, second))
		}, retentionCounts{DeletedByGuardRecords: 1, DeletedByGuardGenerations: 1, GuardHits: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := mkStore(t)
			a1 := stepAt("a", "a1", "2026-06-01T00:00:00.000Z")
			b1 := stepAt("a", "b1", "2026-08-10T00:00:00.000Z")
			b2 := stepAt("a", "b2", "2026-08-11T00:00:00.000Z")
			writeRecords(t, genFile(dir, "steps", "a", "000001"), a1)
			writeRecords(t, genFile(dir, "steps", "a", "000002"), b1, b2)
			writeRecords(t, genFile(dir, "steps", "a", "000003"), stepAt("a", "c1", "2026-08-20T00:00:00.000Z"))
			if err := markExported(dir, "a", []StepEvent{a1, b1, b2}); err != nil {
				t.Fatalf("markExported: %v", err)
			}

			shrinkCaps(t, 1)
			rotate(t, dir, "first rotation", stepAt("a", "t1", "2026-08-30T10:00:00.000Z"))
			for _, seq := range []string{"000001", "000004"} {
				if absent(genFile(dir, "steps", "a", seq)) {
					t.Fatalf("fixture premise: steps g%s is missing after the first rotation", seq)
				}
			}
			c.before(t, dir, c.second)
			rotate(t, dir, "second rotation", c.second)

			if !absent(genFile(dir, "steps", "a", "000001")) {
				t.Fatalf("fixture premise: steps g000001 survived the second rotation")
			}
			for _, seq := range []string{"000002", "000003"} {
				if absent(genFile(dir, "steps", "a", seq)) {
					t.Fatalf("fixture premise: steps g%s was deleted", seq)
				}
			}
			got := retentionOrZero(t, dir, "a").Steps
			got.DeletedThroughTS = ""
			if got != c.want {
				t.Errorf("steps retention = %+v, want %+v: a1 was exported, so nothing deleted is unexported", got, c.want)
			}
			if _, stats := readAll(t, dir, "a"); stats.DroppedUnexported != 0 {
				t.Errorf("DroppedUnexported = %d, want 0: a1 was exported", stats.DroppedUnexported)
			}
		})
	}
}
