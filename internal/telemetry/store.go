package telemetry

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/fsutil"
)

const (
	stepsSubdir         = "steps"
	costSubdir          = "cost"
	retentionSubdir     = "retention"
	legacyRotatedSuffix = ".1"
	generationInfix     = ".g"
	cursorPrefix        = ".cursor-"
	lockFileExt         = ".lock"
	recordFileExt       = ".jsonl"
	costStateFileExt    = ".state"
	retentionFileExt    = ".json"
	genCacheFileExt     = ".gencache"
	maxRecordBytes      = 1 << 20

	costStateVersion       = 1
	retentionRecordVersion = 1
	generationCacheVersion = 1
)

// The operator's retention numbers. The age is a count of calendar months rather than a
// duration because "13 months ago" is a calendar question: any fixed number of days drifts off it.
// None of them is configurable, because an operator has no way to reason about a better value.
const (
	recordRotateBytes         = 10 << 20
	recordRetentionMonths     = 13
	recordRetentionGuardBytes = 250 << 20
)

// The code reads these vars, never the constants, so a test can cross a threshold without writing
// hundreds of megabytes and can age records without waiting thirteen months.
var (
	rotateAtBytes       int64 = recordRotateBytes
	retentionGuardBytes int64 = recordRetentionGuardBytes
	retentionNow              = time.Now

	// afterLiveOpenHook lets a test rotate a file inside the one window where a lock-free reader
	// could miss or repeat records: after it opened the live file, before it listed generations.
	afterLiveOpenHook func()
)

// ErrNoRecords reports that there is nothing a trace export can carry: either no records at
// all, or none that describes a step ending. It is not a failure — a factory whose steps are
// all already exported, and one whose current step is still running, both land here.
var ErrNoRecords = errors.New("telemetry: no exportable step records")

// Filter narrows a read. The zero value reads everything for the named agent, which is what a
// local report wants; the exporter adds Unexported and Limit to get a bounded drain.
//
// Since is a skip hint, not a record filter: a closed generation last modified before it is not
// read, because every record is stamped before it is appended and so such a file holds nothing at
// or after Since. Every record of a file that IS read is returned. An Unexported read ignores it,
// because finding the export bookmark needs the whole span.
//
// Cutoff is the same skip applied to the live file too, so no file last modified before it is read
// at all. A reader that must bound the bytes it holds sets it: Since alone always reads the live
// file, whatever its size.
type Filter struct {
	Agent      string
	InstanceID string
	Unexported bool
	Limit      int
	Since      time.Time
	Cutoff     time.Time
}

// ReadStats carries the two counts that must never be silently zero. Malformed is per-read:
// lines that could not be parsed and were skipped. Dropped is cumulative and durable: step
// records younger than the retention age that left the readable set anyway — deleted by the
// per-agent size guard, or written off because no export could carry them. Both exist so that a
// hole in the data is reportable rather than invisible. Records deleted for their age are
// retention, not loss, and are counted in the retention record instead.
type ReadStats struct {
	Malformed int
	Dropped   int

	// DroppedUnexported is the subset of Dropped that no backend ever received: the part that
	// represents real loss rather than a local copy of something already delivered.
	DroppedUnexported int
}

// StoreStats is what a status surface reads: the counts plus how far behind the exporter is.
type StoreStats struct {
	ReadStats
	Backlog int
}

// cursorState is the export bookmark plus the loss counters, written as one atomic value.
//
// The bookmark is the DIGEST of the last exported record, never a byte offset or a record
// index. Rotation renames the live file out from under any positional bookmark and silently
// re-bases it to the start, which would offer already-exported records again or — far worse,
// depending on which direction the code rounds — skip records that were never sent. A digest
// is invariant under rotation because it is a property of the record, not of where it sits.
type cursorState struct {
	LastExportedDigest string `json:"last_exported_digest"`
	ExportedTotal      int64  `json:"exported_total"`
	DroppedTotal       int64  `json:"dropped_total"`
	DroppedUnexported  int64  `json:"dropped_unexported_total"`
	UpdatedAt          string `json:"updated_at"`
}

// CostState is cost/<agent>.state: how far back the next settle pass has to read.
type CostState struct {
	V        int    `json:"v"`
	ReadFrom string `json:"read_from"`
}

// RetentionCounts is one record file's section of retention/<agent>.json. Every
// figure is cumulative over the agent's lifetime.
type RetentionCounts struct {
	DeletedByAgeRecords       int    `json:"deleted_by_age_records"`
	DeletedByAgeGenerations   int    `json:"deleted_by_age_generations"`
	DeletedByGuardRecords     int    `json:"deleted_by_guard_records"`
	DeletedByGuardGenerations int    `json:"deleted_by_guard_generations"`
	GuardHits                 int    `json:"guard_hits"`
	DeletedUnexportedRecords  int    `json:"deleted_unexported_records"`
	DeletedThroughTS          string `json:"deleted_through_ts,omitempty"`
}

type RetentionRecord struct {
	V     int             `json:"v"`
	Steps RetentionCounts `json:"steps"`
	Cost  RetentionCounts `json:"cost"`
}

func stepsPath(telemetryDir, agent string) string {
	return filepath.Join(telemetryDir, stepsSubdir, agent+recordFileExt)
}

func costPath(telemetryDir, agent string) string {
	return filepath.Join(telemetryDir, costSubdir, agent+recordFileExt)
}

func costStatePath(telemetryDir, agent string) string {
	return filepath.Join(telemetryDir, costSubdir, agent+costStateFileExt)
}

func cursorPath(telemetryDir, agent string) string {
	return filepath.Join(telemetryDir, cursorPrefix+agent)
}

func retentionPath(telemetryDir, agent string) string {
	return filepath.Join(telemetryDir, retentionSubdir, agent+retentionFileExt)
}

func generationCachePath(telemetryDir, agent string) string {
	return filepath.Join(telemetryDir, retentionSubdir, agent+genCacheFileExt)
}

// recordDigest identifies a record by its canonical serialized form rather than by its raw
// line, so reformatting whitespace in a log cannot desynchronise a cursor.
func recordDigest(ev StepEvent) string {
	raw, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func isCostKind(kind string) bool {
	switch kind {
	case EventCostCell, EventCostSettle, EventCostBoundary:
		return true
	}
	return false
}

// AppendEvent writes one record to the agent's step log at the factory root and rotates if the
// log has outgrown its cap. A cost record is refused here, before anything is written, so that
// no reader of steps/ can ever meet one.
//
// The file handling copies the repository's existing append idiom, with one deliberate
// divergence: the existing sites swallow every error because nothing ever reads those files.
// This log IS read back — by the exporter, by a local report — so a write that failed and
// said nothing would be indistinguishable from a step that never ran. The error is returned.
// Callers on a hook path are free to ignore it, and that decision belongs to them.
func AppendEvent(telemetryDir string, ev StepEvent) error {
	if isCostKind(ev.Event) {
		return fmt.Errorf("telemetry: refusing a %s record on the step log; cost records go through AppendCostEvent", ev.Event)
	}
	return appendRecord(telemetryDir, ev, stepsPath)
}

// AppendCostEvent writes one cost record to the agent's cost file, refusing every other kind so
// the cost file can never carry a lifecycle record a step reader would have needed.
func AppendCostEvent(telemetryDir string, ev StepEvent) error {
	if !isCostKind(ev.Event) {
		return fmt.Errorf("telemetry: refusing a %q record on the cost file; only cost records go there", ev.Event)
	}
	return appendRecord(telemetryDir, ev, costPath)
}

func appendRecord(telemetryDir string, ev StepEvent, pathOf func(telemetryDir, agent string) string) error {
	// The record path is built from a field of the record. Without this check an agent name
	// carrying path separators would place the log anywhere the process can write, including
	// outside the factory root entirely.
	if err := config.ValidateAgentName(ev.Agent); err != nil {
		return fmt.Errorf("telemetry: refusing to write a record for an invalid agent name: %w", err)
	}
	path := pathOf(telemetryDir, ev.Agent)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("telemetry: creating records dir: %w", err)
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("telemetry: encoding record: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("telemetry: opening records file: %w", err)
	}
	if _, err := fmt.Fprintf(f, "%s\n", line); err != nil {
		f.Close()
		return fmt.Errorf("telemetry: appending record: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("telemetry: closing records file: %w", err)
	}
	return maybeRotate(telemetryDir, ev.Agent)
}

// lockAgent takes the agent's store lock: rotation, retention, the exporter's cursor update and
// the settle's state write all serialise on it. It is a sibling file rather than the live log
// because rotation renames the live log, and a lock on a renamed inode excludes nobody.
//
// It is taken only at entry points, never while already held. flock belongs to the open file
// description, so a second lockAgent in the same process opens a fresh descriptor and blocks on
// the first forever.
func lockAgent(telemetryDir, agent string) (unlock func(), err error) {
	if err := config.ValidateAgentName(agent); err != nil {
		return nil, fmt.Errorf("telemetry: refusing to lock an invalid agent name: %w", err)
	}
	if err := os.MkdirAll(telemetryDir, 0o755); err != nil {
		return nil, fmt.Errorf("telemetry: creating telemetry dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(telemetryDir, agent+lockFileExt), os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("telemetry: opening store lock: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("telemetry: taking store lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// maybeRotate closes whichever of the agent's two record files has outgrown rotateAtBytes, then
// applies retention. Closing is a rename to a fresh g<seq> name and deletes nothing, so it needs
// no export cursor: the cursor is a record digest and survives any rename.
//
// The size check runs before the lock so the ordinary append takes none, and runs again under it
// because another process may have rotated in between.
func maybeRotate(telemetryDir, agent string) error {
	files := []string{stepsPath(telemetryDir, agent), costPath(telemetryDir, agent)}
	over := false
	for _, live := range files {
		size, err := liveSize(live)
		if err != nil {
			return err
		}
		over = over || size > rotateAtBytes
	}
	if !over {
		return nil
	}

	unlock, err := lockAgent(telemetryDir, agent)
	if err != nil {
		return err
	}
	defer unlock()
	rotated := false
	for _, live := range files {
		closed, err := closeIfOver(live)
		if err != nil {
			return err
		}
		rotated = rotated || closed
	}
	if !rotated {
		return nil
	}
	return applyRetention(telemetryDir, agent, files[0], files[1])
}

func liveSize(live string) (int64, error) {
	info, err := os.Stat(live)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("telemetry: sizing records file: %w", err)
	}
	return info.Size(), nil
}

// closeIfOver renames the live file to one above the highest generation present. Counting the
// generations instead would reuse the name of one still on disk once an older one is deleted.
func closeIfOver(live string) (bool, error) {
	size, err := liveSize(live)
	if err != nil || size <= rotateAtBytes {
		return false, err
	}
	gens, err := listGenerations(live)
	if err != nil {
		return false, err
	}
	var highest uint64
	for _, g := range gens {
		if !g.legacy && g.seq > highest {
			highest = g.seq
		}
	}
	next := fmt.Sprintf("%s%s%06d", live, generationInfix, highest+1)
	if err := os.Rename(live, next); err != nil {
		return false, fmt.Errorf("telemetry: rotating records file: %w", err)
	}
	return true, nil
}

// recordGeneration is one closed file of a record log. A legacy one is the .1 an older binary
// rotated onto; it is the oldest by construction, since that binary kept only one.
type recordGeneration struct {
	path   string
	seq    uint64
	legacy bool
}

// listGenerations returns a record log's closed generations in read order: the legacy .1 first,
// then g<seq> in numeric order, which past six digits is not the lexical one.
func listGenerations(live string) ([]recordGeneration, error) {
	dir, base := filepath.Split(live)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("telemetry: listing record generations: %w", err)
	}
	var legacy, numbered []recordGeneration
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), base)
		if !ok || e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if suffix == legacyRotatedSuffix {
			legacy = append(legacy, recordGeneration{path: path, legacy: true})
		} else if seq, ok := generationSeq(suffix); ok {
			numbered = append(numbered, recordGeneration{path: path, seq: seq})
		}
	}
	sort.Slice(numbered, func(i, j int) bool { return numbered[i].seq < numbered[j].seq })
	return append(legacy, numbered...), nil
}

func generationSeq(suffix string) (uint64, bool) {
	digits, ok := strings.CutPrefix(suffix, generationInfix)
	if !ok {
		return 0, false
	}
	seq, err := strconv.ParseUint(digits, 10, 64)
	return seq, err == nil
}

// closedGeneration is what retention needs to know about one closed generation.
type closedGeneration struct {
	recordGeneration
	step    bool
	records []StepEvent
	parsed  bool
	size    int64
	modTime time.Time
	ino     uint64
	// newest is the largest ts in the file, not its last line's: records from concurrent
	// writers are not appended in stamp order.
	newest     time.Time
	hasTS      bool
	offset     int
	unexported int
	deletion   retentionCause
}

type retentionCause int

const (
	retained retentionCause = iota
	byAge
	byGuard
)

// agedAt is the instant the age rule compares. A generation with no readable stamp falls back to
// its modification time, which is never earlier than any record in it, so it is never deleted early.
func (g *closedGeneration) agedAt() time.Time {
	if g.hasTS {
		return g.newest
	}
	return g.modTime
}

// olderThan ranks generations for the guard. One with no readable stamp ranks oldest: it holds
// nothing any reader can use.
func (g *closedGeneration) olderThan(o *closedGeneration) bool {
	if g.hasTS != o.hasTS {
		return !g.hasTS
	}
	return g.newest.Before(o.newest)
}

func closedGenerations(live string, step bool, cached map[string]cachedGeneration) ([]*closedGeneration, error) {
	gens, err := listGenerations(live)
	if err != nil {
		return nil, err
	}
	var out []*closedGeneration
	for _, g := range gens {
		info, err := os.Stat(g.path)
		if err != nil {
			// A process still running the older binary may delete its .1 at any time.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("telemetry: sizing record generation: %w", err)
		}
		cg := &closedGeneration{recordGeneration: g, step: step, size: info.Size(), modTime: info.ModTime()}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			cg.ino = uint64(st.Ino)
		}
		if !cg.recall(cached[filepath.Base(g.path)]) {
			if err := cg.parse(); err != nil {
				return nil, err
			}
		}
		out = append(out, cg)
	}
	return out, nil
}

func (g *closedGeneration) parse() error {
	records, _, err := parseRecordFile(g.path)
	if err != nil {
		return err
	}
	g.records, g.parsed = records, true
	g.newest, g.hasTS = time.Time{}, false
	for _, r := range records {
		at, err := time.Parse(time.RFC3339Nano, r.TS)
		if err == nil && (!g.hasTS || at.After(g.newest)) {
			g.newest, g.hasTS = at, true
		}
	}
	return nil
}

// retentionCutoff is now moved back the given number of calendar months to the same day and
// clock time in UTC, clamped to the last day of a shorter month. time.AddDate is not used: it
// normalises 2026-11-31 to 2026-12-01 and would delete records younger than the retention age.
func retentionCutoff(now time.Time, months int) time.Time {
	now = now.UTC()
	total := now.Year()*12 + int(now.Month()) - 1 - months
	year, month := total/12, time.Month(total%12+1)
	day := now.Day()
	if last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day(); day > last {
		day = last
	}
	return time.Date(year, month, day, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
}

// applyRetention deletes the agent's closed generations that have aged out, then, while both
// files together exceed the guard, the oldest remaining one of either file. The live files are
// never deleted. It runs under the agent lock, after a rotation only, and leaves the generation
// cache describing every generation that survived it.
func applyRetention(telemetryDir, agent, stepLive, costLive string) error {
	cachedSteps, cachedCost := readGenerationCache(telemetryDir, agent)
	steps, err := closedGenerations(stepLive, true, cachedSteps)
	if err != nil {
		return err
	}
	cost, err := closedGenerations(costLive, false, cachedCost)
	if err != nil {
		return err
	}
	all := append(append([]*closedGeneration{}, steps...), cost...)

	cutoff := retentionCutoff(retentionNow(), recordRetentionMonths)
	var liveBytes int64
	for _, live := range []string{stepLive, costLive} {
		size, err := liveSize(live)
		if err != nil {
			return err
		}
		liveBytes += size
	}
	// The deletions need the records of every generation they remove, so a generation chosen from
	// its cache entry is parsed before it goes, and when the parse disagrees with the entry the
	// choice is made again on what the file holds. A kept generation's entry is trusted on its name,
	// size, mtime and inode alone, and its newest stamp still orders the guard's choice.
	for {
		chooseDeletions(all, cutoff, liveBytes)
		stale, err := parseChosen(all)
		if err != nil {
			return err
		}
		if !stale {
			break
		}
	}

	if err := removeChosen(telemetryDir, agent, stepLive, steps, all); err != nil {
		return err
	}
	writeGenerationCache(telemetryDir, agent, steps, cost)
	return nil
}

func chooseDeletions(all []*closedGeneration, cutoff time.Time, liveBytes int64) {
	total := liveBytes
	var remaining []*closedGeneration
	for _, g := range all {
		g.deletion = retained
		if g.agedAt().Before(cutoff) {
			g.deletion = byAge
			continue
		}
		remaining = append(remaining, g)
		total += g.size
	}
	sort.SliceStable(remaining, func(i, j int) bool { return remaining[i].olderThan(remaining[j]) })
	for ; len(remaining) > 0 && total > retentionGuardBytes; remaining = remaining[1:] {
		remaining[0].deletion = byGuard
		total -= remaining[0].size
	}
}

// parseChosen parses each generation taken from the cache that is to be deleted and, once a step
// generation is, every step generation, because locateUnexported reads the whole span. It reports
// whether any of them disagreed with its cache entry.
func parseChosen(all []*closedGeneration) (stale bool, err error) {
	stepDeleted := false
	for _, g := range all {
		stepDeleted = stepDeleted || g.step && g.deletion != retained
	}
	for _, g := range all {
		needed := g.deletion != retained || g.step && stepDeleted
		if g.parsed || !needed {
			continue
		}
		hasTS, newest := g.hasTS, g.newest
		if err := g.parse(); err != nil {
			return false, err
		}
		stale = stale || g.hasTS != hasTS || !g.newest.Equal(newest)
	}
	return stale, nil
}

// removeChosen counts every deletion in the retention record, and a guard deletion of step records
// also in the cursor's loss counters, because it removes records younger than the retention age.
// The counts are persisted BEFORE the files go: a crash in between over-counts, which is visible,
// where the reverse order would leave a hole nothing reports.
func removeChosen(telemetryDir, agent, stepLive string, steps, all []*closedGeneration) error {
	var deleted []*closedGeneration
	stepDeleted := false
	for _, g := range all {
		if g.deletion != retained {
			deleted = append(deleted, g)
			stepDeleted = stepDeleted || g.step
		}
	}
	if len(deleted) == 0 {
		return nil
	}

	rec, err := ReadRetention(telemetryDir, agent)
	if err != nil {
		return err
	}
	var state cursorState
	if stepDeleted {
		if state, err = readCursor(telemetryDir, agent); err != nil {
			return err
		}
		if err := locateUnexported(steps, stepLive, state); err != nil {
			return err
		}
	}

	var lost, lostUnexported int64
	guardHit := map[*RetentionCounts]bool{}
	for _, g := range deleted {
		counts := &rec.Cost
		if g.step {
			counts = &rec.Steps
			counts.DeletedUnexportedRecords += g.unexported
		}
		if g.deletion == byAge {
			counts.DeletedByAgeRecords += len(g.records)
			counts.DeletedByAgeGenerations++
		} else {
			counts.DeletedByGuardRecords += len(g.records)
			counts.DeletedByGuardGenerations++
			guardHit[counts] = true
			if g.step {
				lost += int64(len(g.records))
				lostUnexported += int64(g.unexported)
			}
		}
		if g.hasTS {
			counts.DeletedThroughTS = laterStamp(counts.DeletedThroughTS, g.newest)
		}
	}
	for counts := range guardHit {
		counts.GuardHits++
	}
	rec.V = retentionRecordVersion

	if lost > 0 {
		state.DroppedTotal += lost
		state.DroppedUnexported += lostUnexported
		if err := writeCursor(telemetryDir, agent, state); err != nil {
			return err
		}
	}
	if err := writeRetention(telemetryDir, agent, rec); err != nil {
		return err
	}
	for _, g := range deleted {
		if err := os.Remove(g.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("telemetry: deleting record generation: %w", err)
		}
	}
	return nil
}

// locateUnexported sets, for every closed step generation, how many of its records the export
// cursor has not passed. The bookmark is found across the whole span in read order, because a
// generation being deleted need not be the one holding it: absent from that generation, the
// bookmark may sit in a newer file (every record here was delivered) or nowhere (none was).
// countUnexported answers only the whole-span question; ReadEvents and Stats depend on that.
func locateUnexported(steps []*closedGeneration, stepLive string, state cursorState) error {
	bookmark := -1
	offset := 0
	for _, g := range steps {
		g.offset = offset
		if bookmark < 0 && state.LastExportedDigest != "" {
			for i, r := range g.records {
				if recordDigest(r) == state.LastExportedDigest {
					bookmark = offset + i
					break
				}
			}
		}
		offset += len(g.records)
	}
	if bookmark < 0 && state.LastExportedDigest != "" {
		live, _, err := parseRecordFile(stepLive)
		if err != nil {
			return err
		}
		for i, r := range live {
			if recordDigest(r) == state.LastExportedDigest {
				bookmark = offset + i
				break
			}
		}
	}
	for _, g := range steps {
		passed := min(max(bookmark+1-g.offset, 0), len(g.records))
		g.unexported = len(g.records) - passed
	}
	return nil
}

func laterStamp(current string, at time.Time) string {
	if prev, err := time.Parse(time.RFC3339Nano, current); err == nil && !at.After(prev) {
		return current
	}
	return at.UTC().Format(TimestampLayout)
}

// ReadRetention returns the agent's cumulative retention counts. No record yet is the zero value.
func ReadRetention(telemetryDir, agent string) (RetentionRecord, error) {
	var rec RetentionRecord
	if err := config.ValidateAgentName(agent); err != nil {
		return rec, fmt.Errorf("telemetry: reading retention for an invalid agent name: %w", err)
	}
	raw, err := os.ReadFile(retentionPath(telemetryDir, agent))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rec, nil
		}
		return rec, fmt.Errorf("telemetry: reading retention record: %w", err)
	}
	// Unlike the cursor, an unparseable record is an error: treating it as absent would restart
	// the cumulative counts at zero and silently erase every deletion it recorded.
	if err := json.Unmarshal(raw, &rec); err != nil {
		return RetentionRecord{}, fmt.Errorf("telemetry: retention record for %s does not parse: %w", agent, err)
	}
	return rec, nil
}

func writeRetention(telemetryDir, agent string, rec RetentionRecord) error {
	path := retentionPath(telemetryDir, agent)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("telemetry: creating retention dir: %w", err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("telemetry: encoding retention record: %w", err)
	}
	if err := fsutil.WriteFileAtomic(path, append(raw, '\n'), 0o644); err != nil {
		return fmt.Errorf("telemetry: writing retention record: %w", err)
	}
	return nil
}

func countUnexported(records []StepEvent, state cursorState) int {
	if state.LastExportedDigest == "" {
		return len(records)
	}
	for i, r := range records {
		if recordDigest(r) == state.LastExportedDigest {
			return len(records) - (i + 1)
		}
	}
	// The bookmarked record is not in this span. Either it was already deleted — in which
	// case everything before it went with it and everything here is newer — or the file was
	// edited. Both point the same way: treat these as unexported. Re-sending a record is
	// harmless because span identities are deterministic; skipping one is not recoverable.
	return len(records)
}

// ReadEvents returns the agent's step records oldest-first, spanning every retained generation
// and the live log.
//
// A line that will not parse is skipped and counted, never fatal: one corrupt line at the tail
// of a log — the shape a crash mid-write leaves behind — must not make every earlier record
// unreadable. The counts come back with the records so a caller can surface them.
func ReadEvents(telemetryDir string, filter Filter) ([]StepEvent, ReadStats, error) {
	var stats ReadStats
	if filter.Agent == "" {
		return nil, stats, errors.New("telemetry: reading records requires an agent name")
	}
	since, cutoff := filter.Since, filter.Cutoff
	if filter.Unexported {
		since, cutoff = time.Time{}, time.Time{}
	}
	records, malformed, err := readRecordSpan(stepsPath(telemetryDir, filter.Agent), since, cutoff)
	if err != nil {
		return nil, stats, err
	}
	stats.Malformed = malformed

	state, err := readCursor(telemetryDir, filter.Agent)
	if err != nil {
		return nil, stats, err
	}
	stats.Dropped = int(state.DroppedTotal)
	stats.DroppedUnexported = int(state.DroppedUnexported)

	if filter.Unexported {
		records = records[len(records)-countUnexported(records, state):]
	}
	return narrow(records, filter), stats, nil
}

// ReadCostEvents returns the agent's cost records oldest-first, spanning every retained
// generation and the live cost file. Cost records are never exported, so they have no
// unexported set to ask for.
func ReadCostEvents(telemetryDir string, filter Filter) ([]StepEvent, ReadStats, error) {
	var stats ReadStats
	if filter.Agent == "" {
		return nil, stats, errors.New("telemetry: reading cost records requires an agent name")
	}
	if filter.Unexported {
		return nil, stats, errors.New("telemetry: cost records are never exported; an unexported read of them is meaningless")
	}
	records, malformed, err := readRecordSpan(costPath(telemetryDir, filter.Agent), filter.Since, filter.Cutoff)
	if err != nil {
		return nil, stats, err
	}
	stats.Malformed = malformed
	return narrow(records, filter), stats, nil
}

func narrow(records []StepEvent, filter Filter) []StepEvent {
	if filter.InstanceID != "" {
		matched := records[:0:0]
		for _, r := range records {
			if r.InstanceID == filter.InstanceID {
				matched = append(matched, r)
			}
		}
		records = matched
	}
	if filter.Limit > 0 && len(records) > filter.Limit {
		records = records[:filter.Limit]
	}
	return records
}

// readRecordSpan reads a record log without taking the lock, so a reader never waits on a
// rotation. The live file is opened first and its descriptor kept; only then are generations
// listed, skipping one that is the open live file renamed in between. A rotation during the read
// therefore neither hides a record (list-then-open would) nor repeats one, and records appended
// after the rename land in a new live file, after the read began.
func readRecordSpan(live string, since, cutoff time.Time) ([]StepEvent, int, error) {
	f, err := os.Open(live)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, 0, fmt.Errorf("telemetry: opening %s: %w", filepath.Base(live), err)
	}
	var liveInfo os.FileInfo
	if f != nil {
		defer f.Close()
		if liveInfo, err = f.Stat(); err != nil {
			return nil, 0, fmt.Errorf("telemetry: sizing %s: %w", filepath.Base(live), err)
		}
	}
	if afterLiveOpenHook != nil {
		afterLiveOpenHook()
	}

	gens, err := listGenerations(live)
	if err != nil {
		return nil, 0, err
	}
	// The files to decode, oldest first. A sizing failure ends the list where the one-by-one read
	// stopped, and is returned only if no file before it failed to decode, so the error a reader
	// sees is the one it saw when each file was read in turn.
	var (
		parts   []*recordSpanPart
		sizeErr error
	)
	for _, g := range gens {
		info, err := os.Stat(g.path)
		if err != nil {
			// Retention may delete a generation between the listing and here.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			sizeErr = fmt.Errorf("telemetry: sizing %s: %w", filepath.Base(g.path), err)
			break
		}
		if liveInfo != nil && os.SameFile(info, liveInfo) {
			continue
		}
		if !since.IsZero() && info.ModTime().Before(since) || info.ModTime().Before(cutoff) {
			continue
		}
		parts = append(parts, &recordSpanPart{path: g.path})
	}
	if sizeErr == nil && f != nil && !liveInfo.ModTime().Before(cutoff) {
		parts = append(parts, &recordSpanPart{live: f, name: filepath.Base(live)})
	}
	decodeRecordSpanParts(parts)

	var total, malformed int
	for _, p := range parts {
		if p.err != nil {
			return nil, 0, p.err
		}
		total += len(p.records)
		malformed += p.malformed
	}
	if sizeErr != nil {
		return nil, 0, sizeErr
	}
	if total == 0 {
		return nil, malformed, nil
	}
	records := make([]StepEvent, 0, total)
	for _, p := range parts {
		records = append(records, p.records...)
		p.records = nil
	}
	return records, malformed, nil
}

// recordDecodeSlots bounds the record files decoded at once across every read in the process. A
// report reads every agent's two logs at the same time, and each file's bytes are held in memory
// while it decodes, so the bound is both the CPU the decode can use and the bytes it can hold.
var recordDecodeSlots = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))

// recordSpanPart is one file of a span: a closed generation by path, or the open live file.
type recordSpanPart struct {
	path string
	live *os.File
	name string

	records   []StepEvent
	malformed int
	err       error
}

// decodeRecordSpanParts decodes a span's files concurrently, each into its own part. The JSON
// decode is most of a large read's time, and one file's records depend on no other file's, so
// the files of one log no longer decode one after another; the caller joins them in order.
func decodeRecordSpanParts(parts []*recordSpanPart) {
	decode := func(p *recordSpanPart) {
		recordDecodeSlots <- struct{}{}
		defer func() { <-recordDecodeSlots }()
		if p.live != nil {
			p.records, p.malformed, p.err = parseRecordsFrom(p.live, p.name)
		} else {
			p.records, p.malformed, p.err = parseRecordFile(p.path)
		}
	}
	if len(parts) == 1 {
		decode(parts[0])
		return
	}
	var wg sync.WaitGroup
	for _, p := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			decode(p)
		}()
	}
	wg.Wait()
}

// RecordAgents lists the agents whose step or cost records exist on disk in any form a record
// file takes — live, closed generation or legacy .1 — sorted and deduplicated. Closed generations
// count because between a rotation and the next append an agent has no live file at all.
func RecordAgents(telemetryDir string) ([]string, error) {
	seen := map[string]bool{}
	for _, sub := range []string{stepsSubdir, costSubdir} {
		entries, err := os.ReadDir(filepath.Join(telemetryDir, sub))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("telemetry: listing record files: %w", err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if agent, ok := recordFileAgent(e.Name()); ok {
				seen[agent] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for agent := range seen {
		out = append(out, agent)
	}
	sort.Strings(out)
	return out, nil
}

// recordFileAgent reads the agent name out of a record file's base name. A valid agent name
// holds no '.', so the name is everything before the first one.
func recordFileAgent(base string) (string, bool) {
	agent, rest, ok := strings.Cut(base, ".")
	if !ok || config.ValidateAgentName(agent) != nil {
		return "", false
	}
	suffix, ok := strings.CutPrefix("."+rest, recordFileExt)
	if !ok {
		return "", false
	}
	if suffix == "" || suffix == legacyRotatedSuffix {
		return agent, true
	}
	_, ok = generationSeq(suffix)
	return agent, ok
}

// parseRecordFile reads one JSONL file, returning the records it could parse and the count of
// lines it could not. An absent file is an empty result, not an error: an agent that has never
// recorded anything is the normal state, not a fault.
func parseRecordFile(path string) ([]StepEvent, int, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("telemetry: opening %s: %w", filepath.Base(path), err)
	}
	defer f.Close()
	return parseRecordsFrom(f, filepath.Base(path))
}

// parseRecordsFrom reads an open record file to its end and parses it. The file is read whole
// first so the records slice can be sized once: a closed generation is at most the rotation
// threshold plus one record, and growing a slice of records one append at a time copied and
// zeroed each large read's records several times over.
func parseRecordsFrom(f *os.File, name string) ([]StepEvent, int, error) {
	var size int
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
		size = int(info.Size())
	}
	buf := bytes.NewBuffer(make([]byte, 0, size+bytes.MinRead))
	if _, err := buf.ReadFrom(f); err != nil {
		return nil, 0, fmt.Errorf("telemetry: reading %s: %w", name, err)
	}
	return parseRecords(bytes.NewReader(buf.Bytes()), name, recordLinesHint(buf.Bytes()))
}

// recordLinesHint is an upper bound on the records data holds: its lines that carry anything but
// ASCII white space. It only sizes the records slice; which lines are records stays
// readRecordLine's rule and parseRecords'.
func recordLinesHint(data []byte) int {
	n := 0
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line, data = data[:i], data[i+1:]
		} else {
			data = nil
		}
		for _, c := range line {
			if c != ' ' && c != '\t' && c != '\r' && c != '\v' && c != '\f' {
				n++
				break
			}
		}
	}
	return n
}

// parseRecords parses JSONL records from src. capHint sizes the records slice; each record is
// decoded in place in it.
func parseRecords(src io.Reader, name string, capHint int) ([]StepEvent, int, error) {
	var (
		records   []StepEvent
		malformed int
	)
	if capHint > 0 {
		records = make([]StepEvent, 0, capHint)
	}
	r := bufio.NewReaderSize(src, 64*1024)
	for {
		line, tooLong, err := readRecordLine(r)
		if len(line) > 0 || tooLong {
			switch {
			case tooLong:
				// Counted, not swallowed. The obvious line reader in this language gives up
				// silently on an over-long line, and a reader that stops early looks exactly
				// like data that was never written.
				malformed++
			case len(bytes.TrimSpace(line)) == 0:
				// A blank line is not corruption.
			default:
				records = append(records, StepEvent{})
				if json.Unmarshal(line, &records[len(records)-1]) != nil {
					records[len(records)-1] = StepEvent{}
					records = records[:len(records)-1]
					malformed++
					continue
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(records) == 0 {
					records = nil
				}
				return records, malformed, nil
			}
			return nil, 0, fmt.Errorf("telemetry: reading %s: %w", name, err)
		}
	}
}

// ReadBoundedLine returns one newline-terminated line from r, reporting rather than hiding a line
// that exceeds maxBytes. The remainder of an over-long line is consumed so the read resumes cleanly
// at the next line instead of treating that line's tail as a fresh one. That resume is why this
// loops over ReadSlice/ErrBufferFull and does NOT reach for a bufio.Scanner: a Scanner stops at the
// first over-long line and would discard every line after it.
//
// It is the one bounded-line reader the record store (readRecordLine) and the recovery funnel
// (cmd.readFunnelLine) both delegate to. Each caller keeps its own independent ceiling constant and
// passes it as maxBytes, so the two ceilings can diverge without coupling.
func ReadBoundedLine(r *bufio.Reader, maxBytes int) (line []byte, tooLong bool, err error) {
	for {
		chunk, rerr := r.ReadSlice('\n')
		if len(line)+len(chunk) <= maxBytes {
			line = append(line, chunk...)
		} else {
			tooLong = true
		}
		if rerr == bufio.ErrBufferFull {
			continue
		}
		if tooLong {
			line = nil
		}
		return line, tooLong, rerr
	}
}

// readRecordLine reads one line under the record store's own ceiling. See ReadBoundedLine.
func readRecordLine(r *bufio.Reader) (line []byte, tooLong bool, err error) {
	return ReadBoundedLine(r, maxRecordBytes)
}

// Stats reports what a status surface needs: the durable loss counters and how many records
// are waiting to be exported.
func Stats(telemetryDir, agent string) (StoreStats, error) {
	var out StoreStats
	all, stats, err := ReadEvents(telemetryDir, Filter{Agent: agent})
	if err != nil {
		return out, err
	}
	state, err := readCursor(telemetryDir, agent)
	if err != nil {
		return out, err
	}
	out.ReadStats = stats
	out.Backlog = countUnexported(all, state)
	return out, nil
}

func readCursor(telemetryDir, agent string) (cursorState, error) {
	var state cursorState
	raw, err := os.ReadFile(cursorPath(telemetryDir, agent))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return state, fmt.Errorf("telemetry: reading export cursor: %w", err)
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		// A cursor that will not parse is treated as absent. That re-sends records rather
		// than skipping them, which deterministic span identities make harmless.
		return cursorState{}, nil
	}
	return state, nil
}

// writeCursor replaces the whole cursor value at once. The record log must never be rewritten,
// but the cursor is a single small value whose readers must never observe a half-written state.
// The caller holds the agent lock: every read-modify-write of the cursor is under it.
func writeCursor(telemetryDir, agent string, state cursorState) error {
	if err := os.MkdirAll(telemetryDir, 0o755); err != nil {
		return fmt.Errorf("telemetry: creating telemetry dir: %w", err)
	}
	state.UpdatedAt = time.Now().UTC().Format(TimestampLayout)
	raw, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("telemetry: encoding export cursor: %w", err)
	}
	if err := fsutil.WriteFileAtomic(cursorPath(telemetryDir, agent), append(raw, '\n'), 0o644); err != nil {
		return fmt.Errorf("telemetry: writing export cursor: %w", err)
	}
	return nil
}

// countUnexportable records closed steps that no export could ever carry — the batch they
// travelled in reached the backend, but they were not in it. They belong in the same loss
// count as step records the size guard deleted, because from a reader's side the two are the
// same thing: data that exists locally and will never appear downstream.
func countUnexportable(telemetryDir, agent string, n int) error {
	if n <= 0 {
		return nil
	}
	unlock, err := lockAgent(telemetryDir, agent)
	if err != nil {
		return err
	}
	defer unlock()
	return countUnexportableLocked(telemetryDir, agent, n)
}

func countUnexportableLocked(telemetryDir, agent string, n int) error {
	if n <= 0 {
		return nil
	}
	state, err := readCursor(telemetryDir, agent)
	if err != nil {
		return err
	}
	state.DroppedTotal += int64(n)
	state.DroppedUnexported += int64(n)
	return writeCursor(telemetryDir, agent, state)
}

// writeOffUnexportable counts the loss and then steps the cursor over the whole batch, which
// is only ever called when nothing in that batch could be rendered. Without it a single
// unrenderable record is a permanent blockage: the drain is ordered, so every later record
// queues behind it until the size ceiling begins discarding them.
func writeOffUnexportable(telemetryDir, agent string, batch []StepEvent, unrenderable int) error {
	unlock, err := lockAgent(telemetryDir, agent)
	if err != nil {
		return err
	}
	defer unlock()
	if err := countUnexportableLocked(telemetryDir, agent, unrenderable); err != nil {
		return err
	}
	return advanceCursorLocked(telemetryDir, agent, batch)
}

// advanceCursor bookmarks the last record of a successfully delivered batch. It is called only
// after the backend has confirmed receipt; every other outcome leaves the bookmark untouched,
// which is what makes a failed export a retry rather than a loss.
func advanceCursor(telemetryDir, agent string, exported []StepEvent) error {
	if len(exported) == 0 {
		return nil
	}
	unlock, err := lockAgent(telemetryDir, agent)
	if err != nil {
		return err
	}
	defer unlock()
	return advanceCursorLocked(telemetryDir, agent, exported)
}

func advanceCursorLocked(telemetryDir, agent string, exported []StepEvent) error {
	if len(exported) == 0 {
		return nil
	}
	state, err := readCursor(telemetryDir, agent)
	if err != nil {
		return err
	}
	state.LastExportedDigest = recordDigest(exported[len(exported)-1])
	state.ExportedTotal += int64(len(exported))
	return writeCursor(telemetryDir, agent, state)
}

// ReadCostState returns cost/<agent>.state and whether one exists. A state that will not parse
// is returned as an error, so the caller can say so and fall back to a full read.
func ReadCostState(telemetryDir, agent string) (CostState, bool, error) {
	var st CostState
	if err := config.ValidateAgentName(agent); err != nil {
		return st, false, fmt.Errorf("telemetry: reading cost state for an invalid agent name: %w", err)
	}
	raw, err := os.ReadFile(costStatePath(telemetryDir, agent))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, false, nil
		}
		return st, false, fmt.Errorf("telemetry: reading cost state: %w", err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return CostState{}, false, fmt.Errorf("telemetry: cost state for %s does not parse: %w", agent, err)
	}
	return st, true, nil
}

// WriteCostState replaces cost/<agent>.state atomically under the agent lock.
func WriteCostState(telemetryDir, agent string, st CostState) error {
	unlock, err := lockAgent(telemetryDir, agent)
	if err != nil {
		return err
	}
	defer unlock()
	path := costStatePath(telemetryDir, agent)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("telemetry: creating cost dir: %w", err)
	}
	if st.V == 0 {
		st.V = costStateVersion
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("telemetry: encoding cost state: %w", err)
	}
	if err := fsutil.WriteFileAtomic(path, append(raw, '\n'), 0o644); err != nil {
		return fmt.Errorf("telemetry: writing cost state: %w", err)
	}
	return nil
}
