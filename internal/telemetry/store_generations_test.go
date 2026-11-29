package telemetry

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
)

// TestOldBinaryRotationNeverTouchesGenerations pins RL-70's naming: closed generations are
// g<seq>, one above the highest present, never renamed; a .1 left by today's binary is read as
// the oldest generation and ages out like any other; new code never writes .1. It fails against
// shifting names, against next-seq = count+1 (which overwrites a generation after a deletion),
// and against new code still renaming onto .1.
func TestOldBinaryRotationNeverTouchesGenerations(t *testing.T) {
	dir := mkStore(t)
	g := func(seq string) string { return genFile(dir, "steps", "a", seq) }
	live := liveFile(dir, "steps", "a")
	legacy := live + ".1"

	writeRecords(t, g("000001"), stepAt("a", "r-g1", "2026-01-10T00:00:00.000Z"))
	writeRecords(t, g("000002"), stepAt("a", "r-g2", "2026-03-10T00:00:00.000Z"))
	writeRecords(t, live, stepAt("a", "r-live", "2026-05-10T00:00:00.000Z"))
	g1, g2 := fileBytes(t, g("000001")), fileBytes(t, g("000002"))

	// Today's binary, still running in a watchdog, rotates the way it always has.
	if err := os.Rename(live, legacy); err != nil {
		t.Fatalf("simulating the old binary's rotation: %v", err)
	}
	legacyBytes := fileBytes(t, legacy)

	shrinkCaps(t, 1)
	setRetentionNow(t, time.Date(2026, 7, 22, 20, 0, 0, 0, time.UTC))
	if err := AppendEvent(dir, stepAt("a", "r-new1", "2026-07-22T19:00:00.000Z")); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if absent(g("000003")) {
		t.Fatalf("the first new rotation did not close g000003 (one above the highest present); generations = %v",
			generations(t, dir, "steps", "a"))
	}
	if string(fileBytes(t, g("000001"))) != string(g1) || string(fileBytes(t, g("000002"))) != string(g2) {
		t.Errorf("an existing generation's bytes changed; no generation is ever renamed or rewritten")
	}
	if b, err := os.ReadFile(legacy); err != nil || string(b) != string(legacyBytes) {
		t.Errorf("the legacy .1 changed or vanished (err %v); new code never writes or renames .1", err)
	}
	got, _ := readAll(t, dir, "a")
	if ids, want := stepIDs(got), []string{"r-live", "r-g1", "r-g2", "r-new1"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("readable = %v, want %v (.1 first, then g<seq> ascending, each once)", ids, want)
	}

	// g000001 ages out at this rotation, so the next close must not reuse a name still present.
	setRetentionNow(t, time.Date(2027, 2, 20, 0, 0, 0, 0, time.UTC))
	if err := AppendEvent(dir, stepAt("a", "r-new2", "2027-02-19T23:00:00.000Z")); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if !absent(g("000001")) {
		t.Errorf("g000001 (newest record 2026-01-10) survived a cutoff of 2026-01-20")
	}
	if absent(g("000004")) {
		t.Fatalf("the rotation did not close g000004; generations = %v", generations(t, dir, "steps", "a"))
	}
	g4 := fileBytes(t, g("000004"))
	if err := AppendEvent(dir, stepAt("a", "r-new3", "2027-02-19T23:30:00.000Z")); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if absent(g("000005")) {
		t.Errorf("after g000001 was deleted the next close is not g000005; generations = %v", generations(t, dir, "steps", "a"))
	}
	if b, err := os.ReadFile(g("000004")); err != nil || string(b) != string(g4) {
		t.Errorf("g000004 changed or vanished (err %v): a name was reused by counting generations instead of "+
			"taking one above the highest present", err)
	}

	// The legacy generation ages out by its newest record and is counted like any other.
	setRetentionNow(t, time.Date(2027, 6, 20, 0, 0, 0, 0, time.UTC))
	if err := AppendEvent(dir, stepAt("a", "r-new4", "2027-06-19T23:00:00.000Z")); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if !absent(legacy) {
		t.Errorf("the legacy .1 (newest record 2026-05-10) survived a cutoff of 2026-05-20")
	}
	if !absent(g("000002")) {
		t.Errorf("g000002 (newest record 2026-03-10) survived a cutoff of 2026-05-20")
	}
	got, stats := readAll(t, dir, "a")
	if ids, want := stepIDs(got), []string{"r-new1", "r-new2", "r-new3", "r-new4"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("readable = %v, want %v", ids, want)
	}
	if stats.Dropped != 0 {
		t.Errorf("Dropped = %d: age deletion is not loss", stats.Dropped)
	}
	rec := readRetention(t, dir, "a")
	if rec.Steps.DeletedByAgeGenerations != 3 || rec.Steps.DeletedByAgeRecords != 3 {
		t.Errorf("steps age deletions = %+v, want 3 generations / 3 records (g000001, .1, g000002)", rec.Steps)
	}
	if !sameInstant(t, rec.Steps.DeletedThroughTS, "2026-05-10T00:00:00.000Z") {
		t.Errorf("deleted_through_ts = %q, want 2026-05-10T00:00:00.000Z", rec.Steps.DeletedThroughTS)
	}
}

func withInstance(e StepEvent, instance string) StepEvent {
	e.InstanceID = instance
	return e
}

// TestReadEventsSpansEveryGeneration pins RL-70's read: every retained generation, .1 first, then
// g<seq> in numeric order, then the live file, with InstanceID, Limit and Unexported applied over
// the whole span. It fails against today's two-file read and against a lexical sort of names.
func TestReadEventsSpansEveryGeneration(t *testing.T) {
	dir := mkStore(t)
	instance := func(i int) string {
		if i%2 == 1 {
			return "i2"
		}
		return "i1"
	}
	stamp := func(i int) string { return fmt.Sprintf("2026-07-22T10:%02d:00.000Z", i) }

	var wantSteps, wantCost, wantI2 []string
	writeRecords(t, liveFile(dir, "steps", "a")+".1", withInstance(stepAt("a", "r00", stamp(0)), instance(0)))
	wantSteps = append(wantSteps, "r00")
	for i := 1; i <= 10; i++ {
		seq := fmt.Sprintf("%06d", i)
		r := withInstance(stepAt("a", fmt.Sprintf("r%02d", i), stamp(i)), instance(i))
		writeRecords(t, genFile(dir, "steps", "a", seq), r)
		c := withInstance(costAt("a", EventCostCell, fmt.Sprintf("c%02d", i), stamp(i)), instance(i))
		writeRecords(t, genFile(dir, "cost", "a", seq), c)
		wantSteps = append(wantSteps, r.StepID)
		wantCost = append(wantCost, c.StepID)
		if instance(i) == "i2" {
			wantI2 = append(wantI2, r.StepID)
		}
	}
	writeRecords(t, liveFile(dir, "steps", "a"), withInstance(stepAt("a", "r11", stamp(11)), instance(11)))
	writeRecords(t, liveFile(dir, "cost", "a"), withInstance(costAt("a", EventCostCell, "c11", stamp(11)), instance(11)))
	wantSteps = append(wantSteps, "r11")
	wantCost = append(wantCost, "c11")
	wantI2 = append(wantI2, "r11")

	t.Run("steps: every generation, oldest first", func(t *testing.T) {
		got, _ := readAll(t, dir, "a")
		if ids := stepIDs(got); !reflect.DeepEqual(ids, wantSteps) {
			t.Errorf("ReadEvents = %v, want %v", ids, wantSteps)
		}
		byInstance, _, err := ReadEvents(dir, Filter{Agent: "a", InstanceID: "i2"})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if ids := stepIDs(byInstance); !reflect.DeepEqual(ids, wantI2) {
			t.Errorf("InstanceID filter = %v, want %v", ids, wantI2)
		}
		limited, _, err := ReadEvents(dir, Filter{Agent: "a", Limit: 5})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if ids := stepIDs(limited); !reflect.DeepEqual(ids, wantSteps[:5]) {
			t.Errorf("Limit 5 = %v, want %v", ids, wantSteps[:5])
		}
	})

	t.Run("steps: the export bookmark is found in a middle generation", func(t *testing.T) {
		all, _ := readAll(t, dir, "a")
		if len(all) != len(wantSteps) {
			t.Fatalf("ReadEvents returned %d records, want %d", len(all), len(wantSteps))
		}
		if err := markExported(dir, "a", all[:6]); err != nil {
			t.Fatalf("markExported: %v", err)
		}
		pending, _, err := ReadEvents(dir, Filter{Agent: "a", Unexported: true})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if ids := stepIDs(pending); !reflect.DeepEqual(ids, wantSteps[6:]) {
			t.Errorf("Unexported after a bookmark at r05 = %v, want %v", ids, wantSteps[6:])
		}
	})

	t.Run("cost: every generation, oldest first", func(t *testing.T) {
		got, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		if ids := stepIDs(got); !reflect.DeepEqual(ids, wantCost) {
			t.Errorf("ReadCostEvents = %v, want %v", ids, wantCost)
		}
		limited, _, err := ReadCostEvents(dir, Filter{Agent: "a", Limit: 3, InstanceID: "i1"})
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		if ids, want := stepIDs(limited), []string{"c02", "c04", "c06"}; !reflect.DeepEqual(ids, want) {
			t.Errorf("ReadCostEvents InstanceID i1, Limit 3 = %v, want %v", ids, want)
		}
	})

	t.Run("an agent with generations and no live file still reads them", func(t *testing.T) {
		writeRecords(t, genFile(dir, "steps", "b", "000001"), stepAt("b", "b1", stamp(1)))
		writeRecords(t, genFile(dir, "steps", "b", "000002"), stepAt("b", "b2", stamp(2)))
		writeRecords(t, genFile(dir, "cost", "b", "000001"), costAt("b", EventCostCell, "bc1", stamp(1)))
		got, _ := readAll(t, dir, "b")
		if ids, want := stepIDs(got), []string{"b1", "b2"}; !reflect.DeepEqual(ids, want) {
			t.Errorf("ReadEvents(b) = %v, want %v", ids, want)
		}
		costs, _, err := ReadCostEvents(dir, Filter{Agent: "b"})
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		if ids, want := stepIDs(costs), []string{"bc1"}; !reflect.DeepEqual(ids, want) {
			t.Errorf("ReadCostEvents(b) = %v, want %v", ids, want)
		}
	})

	t.Run("sequence numbers order numerically past six digits", func(t *testing.T) {
		writeRecords(t, genFile(dir, "steps", "c", "999999"), stepAt("c", "c-999999", stamp(1)))
		writeRecords(t, genFile(dir, "steps", "c", "1000000"), stepAt("c", "c-1000000", stamp(2)))
		got, _ := readAll(t, dir, "c")
		if ids, want := stepIDs(got), []string{"c-999999", "c-1000000"}; !reflect.DeepEqual(ids, want) {
			t.Errorf("ReadEvents(c) = %v, want %v", ids, want)
		}
	})
}

// TestReadDuringRotationSeesEachRecordOnce injects another process's rotation between the
// reader's open of the live file and its listing of generations (afterLiveOpenHook).
// List-then-open misses the renamed records; open-then-list without the inode skip
// returns them twice.
func TestReadDuringRotationSeesEachRecordOnce(t *testing.T) {
	type reader func(dir string) ([]StepEvent, error)
	cases := []struct {
		name string
		sub  string
		rec  func(id string) StepEvent
		read reader
	}{
		{"steps", "steps", func(id string) StepEvent { return stepAt("a", id, "2026-07-22T18:00:00.000Z") },
			func(dir string) ([]StepEvent, error) {
				evs, _, err := ReadEvents(dir, Filter{Agent: "a"})
				return evs, err
			}},
		{"cost", "cost", func(id string) StepEvent {
			return costAt("a", EventCostCell, id, "2026-07-22T18:00:00.000Z")
		}, func(dir string) ([]StepEvent, error) {
			evs, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
			return evs, err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := mkStore(t)
			live := liveFile(dir, c.sub, "a")
			writeRecords(t, genFile(dir, c.sub, "a", "000001"), c.rec("r1"))
			writeRecords(t, live, c.rec("r2"), c.rec("r3"))

			calls := 0
			orig := afterLiveOpenHook
			afterLiveOpenHook = func() {
				calls++
				if calls > 1 {
					return
				}
				if err := os.Rename(live, genFile(dir, c.sub, "a", "000002")); err != nil {
					t.Errorf("injected rotation: %v", err)
				}
				writeRecords(t, live, c.rec("r4"))
			}
			t.Cleanup(func() { afterLiveOpenHook = orig })

			got, err := c.read(dir)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if calls == 0 {
				t.Errorf("afterLiveOpenHook was never called: the reader does not open the live file before listing generations")
			}
			var ids []string
			for _, id := range stepIDs(got) {
				if id != "r4" {
					ids = append(ids, id)
				}
			}
			if want := []string{"r1", "r2", "r3"}; !reflect.DeepEqual(ids, want) {
				t.Errorf("records present at read start = %v, want each of %v exactly once, in order", ids, want)
			}
		})
	}
}

// TestReadSinceSkipsOlderGenerations pins Filter.Since as a skip hint over closed generations by
// modification time: a skipped file holds no record at or after Since, a read file is
// returned whole, the live file is always read, and a zero Since or an Unexported read reads
// everything. It fails against a record-level ts filter and against skipping the live file.
// Filter.Cutoff is the same skip with the live file included, so a bounded reader never reads a
// file older than its cutoff.
func TestReadSinceSkipsOlderGenerations(t *testing.T) {
	now := time.Date(2026, 7, 22, 20, 0, 0, 0, time.UTC)
	since := now.Add(-2 * time.Hour)
	stamp := func(d time.Duration) string { return now.Add(-d).Format(TimestampLayout) }
	touch := func(t *testing.T, path string, mtime time.Time) {
		t.Helper()
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatalf("setting mtime of %s: %v", path, err)
		}
	}

	dir := mkStore(t)
	steps := []struct {
		path  string
		mtime time.Duration
		recs  []StepEvent
	}{
		{liveFile(dir, "steps", "a") + ".1", 5 * time.Hour, []StepEvent{stepAt("a", "r0", stamp(5*time.Hour+10*time.Minute))}},
		{genFile(dir, "steps", "a", "000001"), 3 * time.Hour, []StepEvent{stepAt("a", "r1", stamp(3*time.Hour+10*time.Minute))}},
		{genFile(dir, "steps", "a", "000002"), 2 * time.Hour, []StepEvent{stepAt("a", "r2", stamp(2*time.Hour+5*time.Minute))}},
		{genFile(dir, "steps", "a", "000003"), time.Hour, []StepEvent{
			stepAt("a", "r3", stamp(2*time.Hour+time.Minute)), stepAt("a", "r4", stamp(90*time.Minute))}},
		{liveFile(dir, "steps", "a"), 6 * time.Hour, []StepEvent{stepAt("a", "r5", stamp(30*time.Minute))}},
	}
	for _, f := range steps {
		writeRecords(t, f.path, f.recs...)
		touch(t, f.path, now.Add(-f.mtime))
	}
	costs := []struct {
		path  string
		mtime time.Duration
		recs  []StepEvent
	}{
		{genFile(dir, "cost", "a", "000001"), 3 * time.Hour, []StepEvent{costAt("a", EventCostCell, "c1", stamp(3*time.Hour+10*time.Minute))}},
		{genFile(dir, "cost", "a", "000002"), time.Hour, []StepEvent{
			costAt("a", EventCostCell, "c2", stamp(2*time.Hour+time.Minute)), costAt("a", EventCostCell, "c3", stamp(90*time.Minute))}},
		{liveFile(dir, "cost", "a"), 6 * time.Hour, []StepEvent{costAt("a", EventCostCell, "c4", stamp(30*time.Minute))}},
	}
	for _, f := range costs {
		writeRecords(t, f.path, f.recs...)
		touch(t, f.path, now.Add(-f.mtime))
	}

	read := func(t *testing.T, f Filter) []string {
		t.Helper()
		evs, _, err := ReadEvents(dir, f)
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		return stepIDs(evs)
	}
	readCost := func(t *testing.T, f Filter) []string {
		t.Helper()
		evs, _, err := ReadCostEvents(dir, f)
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		return stepIDs(evs)
	}

	if got, want := read(t, Filter{Agent: "a", Since: since}), []string{"r2", "r3", "r4", "r5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadEvents Since T-2h = %v, want %v (skip .1 and g000001; read g000002 at Since and g000003 whole; always the live file)", got, want)
	}
	if got, want := read(t, Filter{Agent: "a"}), []string{"r0", "r1", "r2", "r3", "r4", "r5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadEvents zero Since = %v, want %v", got, want)
	}
	if got, want := read(t, Filter{Agent: "a", Since: since, Unexported: true}), []string{"r0", "r1", "r2", "r3", "r4", "r5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadEvents Unexported with Since = %v, want %v: the pending set needs the whole span", got, want)
	}
	if got, want := readCost(t, Filter{Agent: "a", Since: since}), []string{"c2", "c3", "c4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadCostEvents Since T-2h = %v, want %v", got, want)
	}
	if got, want := readCost(t, Filter{Agent: "a"}), []string{"c1", "c2", "c3", "c4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadCostEvents zero Since = %v, want %v", got, want)
	}
	if got, want := read(t, Filter{Agent: "a", Cutoff: since}), []string{"r2", "r3", "r4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadEvents Cutoff T-2h = %v, want %v (the live file, last written at T-6h, is skipped too)", got, want)
	}
	if got, want := readCost(t, Filter{Agent: "a", Cutoff: since}), []string{"c2", "c3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadCostEvents Cutoff T-2h = %v, want %v (the live file, last written at T-6h, is skipped too)", got, want)
	}
	if got, want := read(t, Filter{Agent: "a", Cutoff: since, Unexported: true}), []string{"r0", "r1", "r2", "r3", "r4", "r5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReadEvents Unexported with Cutoff = %v, want %v: the pending set needs the whole span", got, want)
	}
}

func holdAgentLock(t *testing.T, dir, agent string) (release func()) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating telemetry dir: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, agent+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatalf("opening the per-agent lock: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("taking the per-agent lock: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// blockedWhileLocked runs fn while the test holds the agent's lock, requires it still to be
// blocked (and to have done nothing observable) after a short wait, then releases the lock and
// requires it to finish.
func blockedWhileLocked(t *testing.T, dir, agent string, fn func() error, didNothing func() bool) {
	t.Helper()
	release := holdAgentLock(t, dir, agent)
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		t.Errorf("completed (err %v) while another holder had %s.lock: it took no lock", err, agent)
		return
	case <-time.After(100 * time.Millisecond):
	}
	if !didNothing() {
		t.Errorf("it changed the store while another holder had %s.lock", agent)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("after the lock was released: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("still blocked 10s after the lock was released")
	}
}

// TestRotationRotatesBothFilesUnderOneLock pins RL-61: one flock on <telemetryDir>/<agent>.lock
// serialises rotation of both files and the exporter's cursor write, and one maybeRotate closes
// whichever of the agent's files is over the threshold. It fails against unlocked renames,
// a lock on the live file, a cursor write outside the lock and per-file rotation.
func TestRotationRotatesBothFilesUnderOneLock(t *testing.T) {
	t.Run("concurrent appends to both files lose and repeat nothing", func(t *testing.T) {
		dir := mkStore(t)
		shrinkCaps(t, 2000)
		const writers, each = 4, 50
		var wg sync.WaitGroup
		errs := make(chan error, 2*writers*each)
		for w := 0; w < writers; w++ {
			wg.Add(2)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < each; i++ {
					if err := AppendEvent(dir, stepAt("a", fmt.Sprintf("s%d-%d", w, i), "2026-07-22T18:00:00.000Z")); err != nil {
						errs <- fmt.Errorf("AppendEvent: %w", err)
					}
				}
			}(w)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < each; i++ {
					if err := AppendCostEvent(dir, costAt("a", EventCostCell, fmt.Sprintf("c%d-%d", w, i), "2026-07-22T18:00:00.000Z")); err != nil {
						errs <- fmt.Errorf("AppendCostEvent: %w", err)
					}
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		n := 0
		for err := range errs {
			if n++; n <= 3 {
				t.Errorf("append error: %v", err)
			}
		}
		if n > 3 {
			t.Errorf("... and %d more append errors", n-3)
		}

		unique := func(ids []string) int {
			seen := map[string]bool{}
			for _, id := range ids {
				seen[id] = true
			}
			return len(seen)
		}
		steps, stats := readAll(t, dir, "a")
		if len(steps) != writers*each || unique(stepIDs(steps)) != writers*each {
			t.Errorf("steps readable = %d (%d unique), want %d each once", len(steps), unique(stepIDs(steps)), writers*each)
		}
		if stats.Dropped != 0 {
			t.Errorf("Dropped = %d, want 0", stats.Dropped)
		}
		costs, _, err := ReadCostEvents(dir, Filter{Agent: "a"})
		if err != nil {
			t.Fatalf("ReadCostEvents: %v", err)
		}
		if len(costs) != writers*each || unique(stepIDs(costs)) != writers*each {
			t.Errorf("cost readable = %d (%d unique), want %d each once", len(costs), unique(stepIDs(costs)), writers*each)
		}
		if len(generations(t, dir, "steps", "a")) == 0 || len(generations(t, dir, "cost", "a")) == 0 {
			t.Errorf("both files must have rotated for this subtest to prove anything")
		}
	})

	t.Run("a rotating append waits for the per-agent lock", func(t *testing.T) {
		dir := mkStore(t)
		shrinkCaps(t, 1)
		blockedWhileLocked(t, dir, "a",
			func() error { return AppendEvent(dir, stepAt("a", "s1", "2026-07-22T18:00:00.000Z")) },
			func() bool {
				return len(generations(t, dir, "steps", "a")) == 0 && absent(liveFile(dir, "steps", "a")+".1")
			})
		if len(generations(t, dir, "steps", "a")) != 1 {
			t.Errorf("generations after the lock was released = %v, want one", generations(t, dir, "steps", "a"))
		}
	})

	t.Run("the exporter's cursor write waits for the per-agent lock", func(t *testing.T) {
		dir := mkStore(t)
		for i := 1; i <= 3; i++ {
			if err := AppendEvent(dir, ev("a", "i1", fmt.Sprintf("s%d", i), i)); err != nil {
				t.Fatalf("AppendEvent: %v", err)
			}
		}
		all, _ := readAll(t, dir, "a")
		blockedWhileLocked(t, dir, "a",
			func() error { return markExported(dir, "a", all) },
			func() bool { return absent(cursorPath(dir, "a")) })
		if absent(cursorPath(dir, "a")) {
			t.Errorf("no cursor after the lock was released")
		}
	})

	t.Run("one step append closes the cost file when it is over the threshold", func(t *testing.T) {
		dir := mkStore(t)
		const rotateAt = 4096
		var prefill []StepEvent
		var size int64
		for i := 0; size <= rotateAt; i++ {
			c := costAt("a", EventCostCell, fmt.Sprintf("c%d", i), "2026-07-22T18:00:00.000Z")
			prefill = append(prefill, c)
			size += lineSize(t, c)
		}
		writeRecords(t, liveFile(dir, "cost", "a"), prefill...)
		before := fileBytes(t, liveFile(dir, "cost", "a"))

		shrinkCaps(t, rotateAt)
		if err := AppendEvent(dir, stepAt("a", "s1", "2026-07-22T18:00:01.000Z")); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
		g1 := genFile(dir, "cost", "a", "000001")
		if b, err := os.ReadFile(g1); err != nil || string(b) != string(before) {
			t.Errorf("cost g000001 missing or not the closed live file (err %v): a step append did not rotate the "+
				"agent's other file", err)
		}
		if gens := generations(t, dir, "steps", "a"); len(gens) != 0 {
			t.Errorf("step generations = %v; the step live file is under the threshold and must not close", gens)
		}
	})
}

// TestRecordAgentsEnumeratesFiles pins RL-67's roster: agent names whose step or cost files exist
// on disk in any form a record file takes (live, g<seq>, legacy .1), each a valid agent name,
// deduplicated and sorted; never agents.json and never the store's other files.
func TestRecordAgentsEnumeratesFiles(t *testing.T) {
	root := t.TempDir()
	dir := config.TelemetryDir(root)
	files := []string{
		"steps/alpha.jsonl",
		"steps/beta.jsonl.g000001",
		"steps/gamma.jsonl.1",
		"cost/delta.jsonl",
		"cost/alpha.jsonl",
		"cost/theta.jsonl.g000002",
		"cost/epsilon.state",
		"steps/9lives.jsonl",
		"steps/x y.jsonl",
		"steps/kappa.json",
		".cursor-zeta",
		"alpha.lock",
		"iota.lock",
		"retention/eta.json",
		"digest/design-v7.json",
	}
	for _, f := range files {
		writeRecords(t, filepath.Join(dir, f), stepAt("a", "x", "2026-07-22T18:00:00.000Z"))
	}
	if err := os.WriteFile(config.AgentsConfigPath(root), []byte(`{"agents":{"omega":{}}}`), 0o644); err != nil {
		t.Fatalf("writing agents.json: %v", err)
	}

	got, err := RecordAgents(dir)
	if err != nil {
		t.Fatalf("RecordAgents: %v", err)
	}
	if want := []string{"alpha", "beta", "delta", "gamma", "theta"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RecordAgents = %v, want %v", got, want)
	}

	t.Run("a missing directory is an empty roster", func(t *testing.T) {
		got, err := RecordAgents(filepath.Join(t.TempDir(), "never-created"))
		if err != nil || len(got) != 0 {
			t.Errorf("RecordAgents(missing) = %v, %v; want empty, no error", got, err)
		}
	})
}
