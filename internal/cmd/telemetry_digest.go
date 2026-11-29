package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// learnedDigestResult is what one rebuild wrote, so an operator surface can report it without
// re-reading the files it just produced. failed is carried beside formulas because a rebuild that
// wrote nine of ten digests is a different answer from one that wrote nine, and an operator
// recovering a cache needs to be able to tell them apart.
type learnedDigestResult struct {
	formulas   int
	aggregates int
	failed     int
	malformed  int
	repaired   int
	unreadable int
}

// writeLearnedDigests rebuilds the learned-data cache in scope and writes one file per formula
// (#668 K6).
//
// Scope is the ONLY difference between the two callers: af done names the formula whose step it
// just closed, the operator's rebuild verb names none and gets every formula in the store.
// Everything else — the roster walk, the fold, the merge, the path, the atomic write, the lock — is
// shared, and has to be. A median cannot be maintained incrementally, so a hook that took a shortcut
// here would leave a file no rebuild could reproduce, and a cache that disagrees with the records
// behind it is worse than no cache. The merge is shared for a sharper reason still: a rebuild that
// skipped it would DELETE the history the records no longer hold, turning the operator's recovery
// verb into the one command that destroys what the cache exists to keep.
//
// Each formula's file is read, merged and written — B2's read-modify-write. Deriving alone would
// leave the digest's memory equal to the rotation horizon, which is the flaw that makes a pure
// derivation insufficient on its own; MergeDigests documents how the two sides reconcile.
//
// A stored file that cannot be read is treated as absent and counted, never raised. It is a cache:
// the write that follows repairs it, and refusing to proceed would let one corrupt file stop the
// factory from learning anything at all.
//
// The roster is always the WHOLE roster, never the --agent filter this command surface offers
// elsewhere. The same formula step is closed by different agents on different runs, and a digest
// built from one agent's log would silently drop every other agent's contribution to the row it
// overwrote.
//
// Formulas are written in sorted order so that a run interrupted by anything outside this loop has
// written a prefix an operator can reason about, rather than an arbitrary subset.
//
// A formula whose file cannot be written does NOT stop the ones after it. The artifact is a cache
// and owes no atomicity across formulas, so one unwritable name — say one long enough to hit
// ENAMETOOLONG, which safeDigestSegment does not screen for because it screens for traversal —
// must not cost every alphabetically later formula its digest. The failures are counted and joined
// so the caller can still report and still fail, and each one flags its formula stale so the next
// loader re-derives it rather than trusting the file that was not replaced (#780 K8, RL-92).
//
// #780 K8: derive-and-write of one formula runs under LOCK_EX on that formula's lock
// file, and the records are read UNDER the lock. Two agents closing steps of one formula target one
// file, and the lock is what turns their read-modify-writes into turns: the later writer's read
// starts after the earlier one's write, so it sees every record appended before it and loses no
// update. The whole-store rebuild first reads once, unlocked, only to learn which formulas exist
// (and the stats it prints, counted once), then re-reads each formula under its
// own lock, so a close that lands between that first read and the lock is not lost. That costs one
// full read of the retained records per formula; the rebuild is a repair verb, not a hot path. The
// lock file is created when absent, which for the rebuild verb is gate on or off.
func writeLearnedDigests(factoryRoot, formula, updatedAt string) (learnedDigestResult, error) {
	out, _, err := writeLearnedDigestsDerived(factoryRoot, formula, updatedAt, nil)
	return out, err
}

// writeLearnedDigestsDerived is writeLearnedDigests returning, for a formula-scoped call, the
// merged digest it derived — whether or not the save succeeded. It is nil only when there
// was nothing to derive from: an unreadable roster. closing, a formula-scoped close's own marker or
// nil, decides that close's hand-off before the formula's lock is released (handOff).
func writeLearnedDigestsDerived(factoryRoot, formula, updatedAt string, closing *digestCloseMarker) (learnedDigestResult, *tokenomics.Digest, error) {
	var out learnedDigestResult

	agents, err := telemetryReportAgents(factoryRoot, "")
	if err != nil {
		// A formula-scoped write that cannot read the roster derived nothing and saved nothing, so
		// the file on disk lacks the step this close stamped: flagged stale like any failed write
		// (RL-92), so the next loader re-derives instead of reading it as fresh.
		// The whole-store rebuild has no one formula to flag; it reports the error.
		if formula != "" && telemetry.SafeDigestSegment(formula) {
			out.failed++
			if !markDigestStale(factoryRoot, formula) {
				closing.keep()
			}
		}
		return out, nil, err
	}
	dir := config.TelemetryDir(factoryRoot)

	names := []string{formula}
	if formula == "" {
		// The discovery read: which formulas the records hold, plus every digest already on disk,
		// so a formula whose records have rotated away is still re-saved under
		// its lock and its stale flag cleared. Its stats are the ones printed; the locked re-reads
		// below describe the same files and are not counted again.
		discovered, stats := telemetry.RebuildLearnedDigests(dir, agents, "", updatedAt)
		out.malformed = stats.Malformed
		out.unreadable = stats.UnreadableAgents
		set := map[string]bool{}
		for name := range discovered {
			set[name] = true
		}
		for _, name := range learnedDigestFiles(dir) {
			set[name] = true
		}
		names = names[:0]
		for name := range set {
			names = append(names, name)
		}
		sort.Strings(names)
	}

	var errs []error
	var last *tokenomics.Digest
	for _, name := range names {
		merged, err := writeOneLearnedDigest(factoryRoot, dir, agents, name, updatedAt, formula != "", closing, &out)
		last = &merged
		if err != nil {
			errs = append(errs, err)
		}
	}
	return out, last, errors.Join(errs...)
}

// writeOneLearnedDigest derives, merges and saves one formula's digest under its lock. countStats
// is set for a formula-scoped call, which made no discovery read, so this read's stats are the
// ones reported.
func writeOneLearnedDigest(factoryRoot, dir string, agents []string, name, updatedAt string, countStats bool, closing *digestCloseMarker, out *learnedDigestResult) (tokenomics.Digest, error) {
	// Bounded, because af done is a writer and must never wait on another process without a limit;
	// a writer that cannot take the lock takes the failed-write path below.
	unlock, lockErr := lockDigestPolled(context.Background(), factoryRoot, name, time.Now().Add(digestLoaderWaitBound), true)
	saved := false
	if lockErr == nil {
		defer unlock()
		// Deferred after the unlock, so it runs first: the close decides its hand-off while no
		// other writer of the formula can finish a write (handOff).
		defer closing.decideUnderLock()
	}
	// Deferred after decideUnderLock, so on a panic it runs first: a write that panicked before its
	// save flags the formula stale BEFORE the close's entry is removed, so no loader can find neither
	// the entry nor the flag over a file that lacks the step. The
	// panic is re-raised.
	defer flagDigestStaleOnPanic(factoryRoot, name, &saved, closing)
	var dead []string
	var staleAt digestStaleSnap
	if lockErr == nil {
		// The dead writers' entries and the stale flag, both taken under the lock and BEFORE the read
		// below, so the read postdates every one of those deaths and flags and holds whatever record
		// each close managed to append; a flag written after this, by a path that does not hold the
		// lock, survives this writer's clear (clearDigestStale).
		_, dead = digestMarkerEntries(factoryRoot, name)
		staleAt = snapDigestStale(factoryRoot, name)
	}
	merged, unreadable, found, stats := digestWriterDerive(dir, agents, name, updatedAt)
	if countStats {
		out.malformed += stats.Malformed
		out.unreadable += stats.UnreadableAgents
		// A formula-scoped call over records that hold none of the formula's steps has nothing to
		// learn, and writes nothing — the behaviour of the unlocked writer this replaced.
		if !found {
			return merged, nil
		}
	}
	if lockErr != nil {
		// Not saved: an unlocked write is the lost update the lock exists to prevent. The derived
		// digest still goes back to the caller, so a close's own admission keeps its hand-off.
		out.failed++
		if !markDigestStale(factoryRoot, name) {
			closing.keep()
		}
		return merged, fmt.Errorf("locking the learned digest of formula %q: %w", name, lockErr)
	}
	path := telemetry.LearnedDigestPath(dir, name)
	if err := tokenomics.SaveDigest(path, merged); err != nil {
		out.failed++
		if !markDigestStale(factoryRoot, name) {
			closing.keep()
		}
		return merged, err
	}
	saved = true
	clearDigestStale(factoryRoot, name, staleAt)
	// A locked re-derive whose save succeeded clears a dead writer's entry exactly as it clears
	// .stale. Without this only a saving lifecycle loader does, and on a factory whose
	// admission never loads (no mechanism armed, RL-88) one dead entry would make every later band,
	// compare and status read re-derive the formula — and, bounded, answer no verdict on a
	// store too large to re-derive inside the bound.
	removeDeadDigestMarkers(factoryRoot, name, dead)
	out.formulas++
	out.aggregates += tokenomics.Coverage(merged)
	// Counted only once the replacement is on disk. A file that could not be read AND could not
	// be written was not replaced by anything, and reporting it as replaced would tell an
	// operator their history is gone on the one path where it is still there.
	if unreadable {
		out.repaired++
	}
	return merged, nil
}

// flagDigestStaleOnPanic is a digest writer's deferred guard: on a panic before the save (saved
// false) it flags the formula stale, then re-raises the panic; a flag that cannot be written keeps
// the close's entry instead (digestCloseMarker.keep). It must be deferred directly, so its recover
// sees the writer's panic.
func flagDigestStaleOnPanic(factoryRoot, formula string, saved *bool, closing *digestCloseMarker) {
	if r := recover(); r != nil {
		if !*saved && !markDigestStale(factoryRoot, formula) {
			closing.keep()
		}
		panic(r)
	}
}

// deriveLearnedDigest is the lock-free core every writer and every re-deriving loader shares: one
// formula's rows re-derived from the whole roster's records and merged over the stored file. A
// stored file that cannot be read is treated as absent and reported through unreadable.
// found says whether the records held any of the formula's steps.
func deriveLearnedDigest(dir string, agents []string, formula, updatedAt string) (merged tokenomics.Digest, unreadable, found bool, stats telemetry.RebuildStats) {
	derived, stats := telemetry.RebuildLearnedDigests(dir, agents, formula, updatedAt)
	fresh, found := derived[formula]
	stored, err := tokenomics.LoadDigest(telemetry.LearnedDigestPath(dir, formula))
	if err != nil {
		stored, unreadable = tokenomics.NewDigest(), true
	}
	return tokenomics.MergeDigests(stored, fresh), unreadable, found, stats
}

// digestWriterDerive is a writer's derive (deriveLearnedDigest). A var so a test can act between a
// writer's read of the records and its save.
var digestWriterDerive = deriveLearnedDigest

// learnedDigestFiles lists the formulas with a digest file on disk, recovered and CHECKED the way
// loadLearnedDigests describes: a name that does not round-trip through the writer's own path
// helper is not a digest this factory wrote. An unreadable directory lists none.
func learnedDigestFiles(dir string) []string {
	entries, err := os.ReadDir(telemetry.LearnedDigestDir(dir))
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		formula := name[:len(name)-len(filepath.Ext(name))]
		// "...json" round-trips as formula "..", a name no writer accepts and the loader refuses.
		if !telemetry.SafeDigestSegment(formula) || telemetry.LearnedDigestPath(dir, formula) != filepath.Join(telemetry.LearnedDigestDir(dir), name) {
			continue
		}
		names = append(names, formula)
	}
	return names
}

// updateLearnedDigest refreshes the closing formula's learned-data cache at step close, and returns
// the digest it derived so the close's own admission can read it in memory.
//
// It re-derives the closing formula's rows from the record store rather than folding this one
// record into the loaded digest, for the reason writeLearnedDigests states: the rebuild verb has to
// reproduce this file byte for byte, and only the same code over the same records can. What the
// loaded digest contributes is the history the records no longer hold.
//
// ev.TS stamps the aggregates rather than a fresh clock read, so the record and the cache it
// updated describe the same instant and this frame acquires no second time source.
//
// The failure is warned and dropped, like every other observability failure on a lifecycle verb
// (ADR-007). The digest is a CACHE: an af done that could not update it has still closed the step,
// and the next close — or af telemetry rebuild — reconstructs everything this one missed. A failed
// save still returns the merged digest, and flags the formula stale (digest-state/<formula>.stale),
// so the next decision re-derives rather than reading the file that was not replaced.
//
// closing is the close's own marker, or nil with no close in progress: its hand-off is decided
// under the formula's lock (digestCloseMarker.handOff).
//
// STATED RESIDUAL — close-path cost. Re-deriving means reading and unmarshalling the whole roster's
// records on every close, and the formula scope narrows the OUTPUT, not the read. Measured at 1.98s
// for a five-agent roster holding 50MB; ReadEvents spans every generation the store retains, up to
// 13 months per agent, so a large factory at steady state pays seconds per close for a cache every
// admission, launch, band and compare decision now reads (#780 K8), and a decision of this formula
// that starts meanwhile waits on the close's marker for it. The placement is the design's — heavy
// computation belongs at step close, off the session-start path, which is one of the reasons the
// standing digest was chosen over computing at read time (data.md, B2's trade-offs). What is
// residual is the absence of a bound. Filter.Limit is the only lever and it is not a free one: a
// bounded read yields fewer runs than the digest already holds, and MergeDigests would then keep the
// stored row and stop learning. Bounding this needs a merge rule that survives it, which is a policy
// decision this phase has no mandate to make.
func updateLearnedDigest(factoryRoot string, ev telemetry.StepEvent, closing *digestCloseMarker) *tokenomics.Digest {
	// An empty formula would mean "every formula" to writeLearnedDigests, turning one step's close
	// into a full-store rewrite. It cannot happen today — runDoneCore refuses a missing
	// hooked_formula — but the sentinel is shared with the operator verb, and a scope that
	// silently widens on an absent name is the wrong direction for the caller on the hot path.
	if ev.Formula == "" {
		return nil
	}
	// A named formula the cache cannot file under is a different fact from an unnamed one, and the
	// engine's silence about it is right for a bulk rebuild and wrong here: this close had exactly
	// one thing to learn and learned nothing. Said out loud, because a factory that never learns
	// while reporting that it does is the failure this cache is least able to detect on its own.
	if !telemetry.SafeDigestSegment(ev.Formula) {
		fmt.Fprintf(os.Stderr, "warning: formula %q cannot name a digest file; learned nothing from this step\n", ev.Formula)
		return nil
	}
	_, derived, err := writeLearnedDigestsDerived(factoryRoot, ev.Formula, ev.TS, closing)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not update the learned digest: %v\n", err)
	}
	return derived
}

// runTelemetryRebuild reconstructs the whole learned-data cache from the raw records.
//
// The cache is derivable, which makes this verb the operator's answer to every question about it:
// delete the directory and rebuild. Deliberately NOT gated on the telemetry switch, for the reason
// runTelemetryReport already argues — records on disk stay readable after recording is switched
// off, and refusing to aggregate them would make "disable mid-formula" a loss of data rather than
// a loss of further visibility.
//
// Note what "delete and rebuild" means precisely: rebuilding IN PLACE keeps whatever the surviving
// records can no longer prove, because this shares writeLearnedDigests' merge. Deleting first is
// what makes it a from-scratch rebuild. Both are useful and they are different, so the destructive
// one stays the operator's explicit act rather than a side effect of asking for a refresh.
func runTelemetryRebuild(factoryRoot string) error {
	result, err := writeLearnedDigests(factoryRoot, "", telemetryTimestamp())
	// Reported BEFORE the error is returned. A partial rebuild is the interesting case for the
	// operator who ran this to recover a cache: an error alone says something did not land, and
	// leaves them no way to tell which formulas did.
	fmt.Printf("rebuilt %d formula digests (%d aggregates)\n", result.formulas, result.aggregates)
	if result.failed > 0 {
		fmt.Printf("could not write %d formula digests\n", result.failed)
	}
	if result.malformed > 0 {
		fmt.Printf("skipped %d unparseable record lines\n", result.malformed)
	}
	if result.unreadable > 0 {
		fmt.Printf("skipped %d unreadable agent logs\n", result.unreadable)
	}
	// Reported because the repair is silent otherwise: the file was replaced, and the history it
	// held is gone with it. That is defined-safe for a cache and still the kind of thing an
	// operator watching a factory forget what it knew deserves to be told once.
	if result.repaired > 0 {
		fmt.Printf("replaced %d unreadable formula digests\n", result.repaired)
	}
	if err != nil {
		return fmt.Errorf("rebuilding the learned digest: %w", err)
	}
	return nil
}

// K8: the close marker, the writers' lock and the stale flag live in a sibling of
// digest/, <telemetryDir>/digest-state/, so a blocked digest/ path leaves them writable.
const (
	digestLoaderWaitBoundDefault = 5 * time.Second
	digestMarkerMaxAgeDefault    = 2 * time.Minute
	digestLoaderPollDefault      = 50 * time.Millisecond
)

// Read through vars (the rotateAtBytes pattern) so tests lower them.
var (
	digestLoaderWaitBound = digestLoaderWaitBoundDefault
	digestMarkerMaxAge    = digestMarkerMaxAgeDefault
	digestLoaderPoll      = digestLoaderPollDefault
)

// digestPidAliveFn reports whether a marker's writer is alive. Signal 0 delivers nothing; EPERM means
// the process exists. A var so no test ever signals a real process.
var digestPidAliveFn = func(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

const (
	digestMarkerExt = ".closing"
	digestStaleExt  = ".stale"
)

func digestStateDir(factoryRoot string) string {
	return filepath.Join(config.TelemetryDir(factoryRoot), "digest-state")
}

// digestMarkerPath is the close marker of a formula: a directory holding one entry per close in
// progress.
func digestMarkerPath(factoryRoot, formula string) string {
	return filepath.Join(digestStateDir(factoryRoot), formula+digestMarkerExt)
}

func digestLockPath(factoryRoot, formula string) string {
	return filepath.Join(digestStateDir(factoryRoot), formula+".lock")
}

func digestStalePath(factoryRoot, formula string) string {
	return filepath.Join(digestStateDir(factoryRoot), formula+digestStaleExt)
}

// digestMarker is one close-in-progress entry's body.
type digestMarker struct {
	PID   int   `json:"pid"`
	Since int64 `json:"since"`
}

func encodeDigestMarker(pid int, since time.Time) []byte {
	b, _ := json.Marshal(digestMarker{PID: pid, Since: since.UnixNano()})
	return b
}

// decodeDigestMarker parses an entry's body; ok is false for an unparseable body, which is dead.
func decodeDigestMarker(b []byte) (digestMarker, bool) {
	var m digestMarker
	if err := json.Unmarshal(b, &m); err != nil || m.PID <= 0 {
		return digestMarker{}, false
	}
	return m, true
}

// errDigestCloseInProgress is the no-data answer of a loader whose wait ran out: a close
// of the formula was still in progress, or a writer still held its lock, at the bound. Band and
// compare give its text as their existing error state; the admission and the
// launch legs take the no-data path.
//
// rederive marks the other no-data answer DD:358 names: a stale formula's re-derive that could not
// finish inside the caller's bound. Every caller takes the same path for both.
type errDigestCloseInProgress struct {
	formula  string
	rederive bool
}

func (e errDigestCloseInProgress) Error() string {
	if e.rederive {
		return fmt.Sprintf("the learned digest of formula %q could not be re-derived within the loader's bound; no verdict", e.formula)
	}
	return fmt.Sprintf("a close of formula %q is in progress; no verdict", e.formula)
}

// errDigestUnsafeFormula is the loader's refusal of a formula name SafeDigestSegment rejects.
// It does not echo the name: the name is exactly what cannot be trusted in a path or a message.
var errDigestUnsafeFormula = errors.New(`the formula cannot name a learned digest file (it is empty, "." or "..", or holds a path separator); no verdict`)

// errDigestUndecodable is a re-derive's answer over a stored digest that does not decode. The
// records it merged over nothing are not that file's history, so the decision is told the file is
// unreadable, exactly as a load that reads the file without re-deriving is.
var errDigestUndecodable = errors.New("the stored learned digest does not decode")

// digestCloseMarker is one close's own entry in digest-state/<formula>.closing/. It is
// nil when the close could not announce itself; every method is nil-safe.
type digestCloseMarker struct {
	factoryRoot string
	formula     string
	path        string
	// flat is set for an entry announced beside <formula>.closing/ rather than in it.
	flat bool
	once sync.Once
	// decided is set by decideUnderLock; others then says whether another close of the formula
	// was announced, live or dead, at that check.
	decided bool
	others  bool
}

// announceDigestClose creates this close's entry before its step_end is stamped. It waits on
// nothing: no lock, no loader, one exclusive create. The entry appears with its whole
// {pid, since} body at once — written aside and hard-linked into place, and a link never replaces
// an existing name — so a loader can never read a live close's entry half-written and take it for
// a dead one (an unparseable body is dead). The marker directory may vanish between MkdirAll
// and the link, when another close of the formula removes its own entry and the then-empty
// directory, so ENOENT is retried once.
//
// The formula is checked with SafeDigestSegment before any path is composed from it (RL-84,
// RL-86).
//
// When the entry cannot be made in <formula>.closing/ — the directory cannot be created, or the
// filesystem refuses the hard link — the close announces itself instead with a flat entry beside it,
// digest-state/<formula>.closing-<pid>-<nanos>, written aside and renamed into place: every loader
// counts it exactly like an entry in the directory, so the close stays visible to every decision and
// its hand-off still checks for others. Only when digest-state/
// takes no new file at all does the close warn and proceed unannounced; it then also tries to flag
// the formula stale, which needs the same new file and so rarely lands, and a decision that starts
// meanwhile is exposed to the pre-K8 race. A digest-state/ no writer can create files in is read as
// stale by every loader (digestStateUsable); a full disk or an exhausted inode or descriptor table
// is the stated residual.
func announceDigestClose(factoryRoot, formula string) *digestCloseMarker {
	if formula == "" || !telemetry.SafeDigestSegment(formula) {
		return nil
	}
	now := time.Now()
	pid := os.Getpid()
	name := strconv.Itoa(pid) + "-" + strconv.FormatInt(now.UnixNano(), 10)
	dir := digestMarkerPath(factoryRoot, formula)
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if err = os.MkdirAll(dir, 0o755); err != nil {
			break
		}
		err = linkDigestMarker(digestStateDir(factoryRoot), filepath.Join(dir, name), encodeDigestMarker(pid, now))
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	if err == nil {
		return &digestCloseMarker{factoryRoot: factoryRoot, formula: formula, path: filepath.Join(dir, name)}
	}
	flat := digestFlatMarkerPath(factoryRoot, formula, name)
	ferr := os.MkdirAll(digestStateDir(factoryRoot), 0o755)
	if ferr == nil {
		ferr = renameIntoPlace(digestStateDir(factoryRoot), ".closing-*.tmp", flat, encodeDigestMarker(pid, now))
	}
	if ferr == nil {
		return &digestCloseMarker{factoryRoot: factoryRoot, formula: formula, path: flat, flat: true}
	}
	fmt.Fprintf(os.Stderr, "warning: could not announce the close of formula %q to concurrent decisions: %v (and beside it: %v)\n", formula, err, ferr)
	markDigestStale(factoryRoot, formula)
	return nil
}

// digestFlatMarkerSep joins a formula to a flat entry's name: <formula>.closing-<pid>-<nanos>.
const digestFlatMarkerSep = digestMarkerExt + "-"

func digestFlatMarkerPath(factoryRoot, formula, name string) string {
	return filepath.Join(digestStateDir(factoryRoot), formula+digestFlatMarkerSep+name)
}

// digestFlatMarkerFormula recovers the formula a flat entry's file name announces: everything before
// the last ".closing-", when what follows is exactly <digits>-<digits>. No digest-state/ name of
// another kind has that shape (each ends in .lock, .stale, .stale-clearing or .closing, or is a
// dot-named scratch file), so no formula's flags or lock can be read as another's entry.
func digestFlatMarkerFormula(name string) (string, bool) {
	i := strings.LastIndex(name, digestFlatMarkerSep)
	if i <= 0 {
		return "", false
	}
	pid, nanos, ok := strings.Cut(name[i+len(digestFlatMarkerSep):], "-")
	if !ok || !digestAllDigits(pid) || !digestAllDigits(nanos) {
		return "", false
	}
	return name[:i], true
}

func digestAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// digestFlatMarkers lists the paths of a formula's flat entries; an unreadable digest-state/ has none.
func digestFlatMarkers(factoryRoot, formula string) []string {
	entries, err := os.ReadDir(digestStateDir(factoryRoot))
	if err != nil {
		return nil
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if f, ok := digestFlatMarkerFormula(e.Name()); ok && f == formula {
			paths = append(paths, filepath.Join(digestStateDir(factoryRoot), e.Name()))
		}
	}
	return paths
}

// linkDigestMarker writes body to a scratch file in stateDir and links it to path, which fails with
// EEXIST when path exists: an exclusive create that publishes a complete body.
func linkDigestMarker(stateDir, path string, body []byte) error {
	tmp, err := os.CreateTemp(stateDir, ".closing-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Link(tmp.Name(), path)
}

// remove deletes this close's own entry, never another's, then the directory if that left it
// empty (ENOTEMPTY and ENOENT are the other closes' business). Idempotent, so it can be both called
// right after the digest write and deferred at creation.
func (m *digestCloseMarker) remove() {
	if m == nil {
		return
	}
	m.once.Do(m.removeEntry)
}

func (m *digestCloseMarker) removeEntry() {
	if err := os.Remove(m.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "warning: could not remove the close marker of formula %q: %v\n", m.formula, err)
	}
	if !m.flat {
		_ = os.Remove(filepath.Dir(m.path))
	}
}

// abandon ends a close that never recorded its digest outcome — a panic between its announcement
// and the end of its digest write — by flagging the formula stale and only THEN removing its entry,
// so a loader always finds one of the two. Once the entry is gone it
// is a no-op: the writer removes it only after it has saved or flagged the formula itself.
func (m *digestCloseMarker) abandon() {
	if m == nil {
		return
	}
	m.once.Do(func() {
		if markDigestStale(m.factoryRoot, m.formula) {
			m.removeEntry()
		}
		// A flag that could not be written leaves the entry, the formula's one remaining signal.
	})
}

// keep ends a close whose digest outcome had to be flagged stale and whose flag could not be
// written: its entry is left in place, never removed by this close, so the formula stays announced —
// live while this process runs, then dead, which every loader re-derives over and a saving re-derive
// removes — instead of reading as fresh over a file that lacks the step (RL-92, KR-6).
// Its own hand-off then ignores it (othersAnnounced). Nil-safe.
func (m *digestCloseMarker) keep() {
	if m == nil {
		return
	}
	m.once.Do(func() {})
}

// abandonDigestClose is abandon for a close whose marker may be nil (its announcement failed):
// with no entry to remove, the formula is still flagged stale, since nothing says its write ran.
func abandonDigestClose(factoryRoot, formula string, m *digestCloseMarker) {
	if m != nil {
		m.abandon()
		return
	}
	if formula != "" && telemetry.SafeDigestSegment(formula) {
		markDigestStale(factoryRoot, formula)
	}
}

// handOff returns the digest the close derived for its own admission — or nil when another close
// of the formula was announced at the check, whose step the derived digest may lack, so the
// admission reads through loadDigestFresh and waits for it. A dead writer's entry counts too:
// it may have appended after this close's read, and the loader re-derives over it.
//
// The check is made under the formula's lock, by the writer (decideUnderLock), right after this
// close's own entry is removed: a close of the formula stamped before the check announced itself
// before its stamp and cannot remove its entry until it has written under the lock this close
// still holds, so it is seen; one that is not seen is stamped after the check, after this decision
// read its figures (KR-6). Checked after the lock is gone only when the
// writer never had it (a failed lock, an unreadable roster), as before. One directory read.
func (m *digestCloseMarker) handOff(derived *tokenomics.Digest) *tokenomics.Digest {
	if m == nil {
		return derived
	}
	if !m.decided {
		m.remove()
		m.others = m.othersAnnounced()
	}
	if m.others {
		return nil
	}
	return derived
}

// decideUnderLock removes this close's entry and records whether another close of the formula is
// announced, for handOff. Called by the writer while it holds the formula's lock; nil-safe.
func (m *digestCloseMarker) decideUnderLock() {
	if m == nil {
		return
	}
	m.remove()
	m.others = m.othersAnnounced()
	m.decided = true
}

func (m *digestCloseMarker) othersAnnounced() bool {
	if digestHandOffCheckHook != nil {
		digestHandOffCheckHook()
	}
	for _, path := range digestMarkerEntryPaths(m.factoryRoot, m.formula) {
		if path == m.path {
			continue // this close's own entry, left by keep
		}
		if _, err := os.Stat(path); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return true // live or dead, another close was announced
		}
	}
	return false
}

// digestHandOffCheckHook runs just before a close reads its formula's other marker entries to
// decide its hand-off, so a test can drive another close into that instant. nil outside tests.
var digestHandOffCheckHook func()

// digestMarkerEntries counts the live entries of a formula's close marker and names its dead ones
// (RL-85): dead when the body does not parse, the pid is gone, or it is older than
// digestMarkerMaxAge. An absent or unreadable directory holds none. The flat entries beside it
// (announceDigestClose) are entries too.
func digestMarkerEntries(factoryRoot, formula string) (live int, dead []string) {
	now := time.Now()
	for _, path := range digestMarkerEntryPaths(factoryRoot, formula) {
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since the listing: that close is over
		}
		m, ok := decodeDigestMarker(b)
		if err != nil || !ok || !digestPidAliveFn(m.PID) || now.Sub(time.Unix(0, m.Since)) >= digestMarkerMaxAge {
			dead = append(dead, path)
			continue
		}
		live++
	}
	return live, dead
}

// digestMarkerEntryPaths lists every close entry of a formula, in <formula>.closing/ and beside it.
func digestMarkerEntryPaths(factoryRoot, formula string) []string {
	var paths []string
	dir := digestMarkerPath(factoryRoot, formula)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	return append(paths, digestFlatMarkers(factoryRoot, formula)...)
}

// unreadableLearnedDigests counts the digest files other than except's that do not decode, without
// waiting on any close: compare judges with one formula's digest only and still degrades on
// a corrupt digest of any other (Gotchas B2-10).
func unreadableLearnedDigests(dir, except string) int {
	n := 0
	for _, formula := range learnedDigestFiles(dir) {
		if formula == except {
			continue
		}
		if _, err := tokenomics.LoadDigest(telemetry.LearnedDigestPath(dir, formula)); err != nil {
			n++
		}
	}
	return n
}

// digestStateFormulas names the formulas digest-state/ holds a close marker or a stale flag for, so
// a loader of every formula (band, status) reaches one whose digest file does not exist yet. A
// name that fails SafeDigestSegment was not written by this binary and is skipped; an absent or
// unreadable directory names none, and nothing is created.
func digestStateFormulas(factoryRoot string) []string {
	entries, err := os.ReadDir(digestStateDir(factoryRoot))
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		var formula string
		flat, isFlat := digestFlatMarkerFormula(name)
		switch {
		case e.IsDir() && strings.HasSuffix(name, digestMarkerExt):
			formula = strings.TrimSuffix(name, digestMarkerExt)
		case !e.IsDir() && strings.HasSuffix(name, digestStaleExt):
			formula = strings.TrimSuffix(name, digestStaleExt)
		case !e.IsDir() && strings.HasSuffix(name, digestClearingExt):
			formula = strings.TrimSuffix(name, digestClearingExt)
		case !e.IsDir() && isFlat:
			formula = flat
		default:
			continue
		}
		if telemetry.SafeDigestSegment(formula) {
			set[formula] = true
		}
	}
	names := make([]string, 0, len(set))
	for formula := range set {
		names = append(names, formula)
	}
	sort.Strings(names)
	return names
}

// markDigestStale flags a formula whose digest on disk may lack a closed step. It
// is written only on a gate-on path or by the rebuild verb, after SafeDigestSegment.
//
// The flag's presence is what loaders test. Its body names the writer, the instant and a per-process
// sequence, so every flag is a body no earlier flag had: flagging an already-stale formula again
// still changes the flag, so a decision that loaded the formula before such a failed close sees that
// something changed since (digestVersionOf), and a locked re-derive that read the records before this
// flag cannot mistake it for the one it captured (clearDigestStale). The body is written aside and
// renamed into place, so the flag is replaced whole and never seen half-written or truncated.
//
// It reports whether the flag was written. A close whose flag failed keeps its own entry instead
// (digestCloseMarker.keep), so the formula is still announced.
//
// Several callers write it without the formula's lock — a writer that could not take the lock or
// read the roster, an abandoned close — and that is safe because of clearDigestStale's
// compare-and-clear, not because of the lock: every such flag is written after its close's record
// was appended, and a clear only erases the body it captured before its own read of the records.
func markDigestStale(factoryRoot, formula string) bool {
	stateDir := digestStateDir(factoryRoot)
	err := os.MkdirAll(stateDir, 0o755)
	if err == nil {
		body := strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10) + "-" +
			strconv.FormatUint(digestStaleSeq.Add(1), 10) + "\n"
		err = digestStaleWrite(stateDir, ".stale-*.tmp", digestStalePath(factoryRoot, formula), []byte(body))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not flag the learned digest of formula %q stale: %v\n", formula, err)
		return false
	}
	return true
}

// digestStaleWrite writes the stale flag (renameIntoPlace). A var so a test can make the flag's write
// fail the way a full disk does, which access(2) — digestStateUsable — cannot foresee.
var digestStaleWrite = renameIntoPlace

// digestStaleSeq makes two flags written by one process in one clock tick different bodies.
var digestStaleSeq atomic.Uint64

// renameIntoPlace writes body to a scratch file in dir (pattern as for os.CreateTemp) and renames it
// to path, replacing whatever was there in one step.
func renameIntoPlace(dir, pattern, path string, body []byte) error {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// digestClearingExt names the one file a locked clear moves a formula's stale flag to while it
// compares it (clearDigestStale). Loaders read its presence as stale too, so the flag is never absent
// while a clear decides whether it may go. Only a clearer holding the formula's lock creates it; one
// found by the next lock holder was left by a clearer that died, and holds a flag that predates
// that holder's read.
const digestClearingExt = ".stale-clearing"

func digestClearingPath(factoryRoot, formula string) string {
	return filepath.Join(digestStateDir(factoryRoot), formula+digestClearingExt)
}

// digestStaleSnap is a formula's stale flag as a locked re-derive found it before reading the
// records: the flag's body, and whether a dead clearer's file was left.
type digestStaleSnap struct {
	stale    bool
	body     string
	clearing bool
}

// digestStaleUnreadable is the body recorded for a flag that exists and cannot be read: no read body
// equals it, so such a flag is never cleared on a guess.
const digestStaleUnreadable = "\x00unreadable"

// snapDigestStale reads the stale flag for a later clearDigestStale. The caller holds the formula's
// lock and has not yet read the records.
func snapDigestStale(factoryRoot, formula string) digestStaleSnap {
	var s digestStaleSnap
	body, err := os.ReadFile(digestStalePath(factoryRoot, formula))
	switch {
	case err == nil:
		s.stale, s.body = true, string(body)
	case !errors.Is(err, fs.ErrNotExist):
		s.stale, s.body = true, digestStaleUnreadable
	}
	if _, err := os.Lstat(digestClearingPath(factoryRoot, formula)); err == nil {
		s.clearing = true
	}
	return s
}

// clearDigestStale clears the flag after a locked re-derive whose save succeeded — but only
// the flag that re-derive captured before it read the records (snapDigestStale). A flag written
// since, by a close whose record that read may lack, is kept (RL-92, KR-6).
//
// The compare and the removal cannot be one step on a filesystem, so the flag is first moved, whole,
// to <formula>.stale-clearing — which loaders also read as stale, so at no instant does the formula
// read as fresh — and its body compared there. The captured body is removed; any other is moved back
// to <formula>.stale. Moving it back may replace a flag written meanwhile; the formula stays stale
// either way, and whoever clears next has captured the survivor before reading.
func clearDigestStale(factoryRoot, formula string, at digestStaleSnap) {
	stale, clearing := digestStalePath(factoryRoot, formula), digestClearingPath(factoryRoot, formula)
	warn := func(err error) {
		fmt.Fprintf(os.Stderr, "warning: could not clear the stale flag of formula %q: %v\n", formula, err)
	}
	if at.stale {
		err := os.Rename(stale, clearing)
		switch {
		case err == nil:
			body, rerr := os.ReadFile(clearing)
			if rerr == nil && string(body) == at.body {
				if err := os.Remove(clearing); err != nil && !errors.Is(err, fs.ErrNotExist) {
					warn(err)
				}
				return
			}
			if err := os.Rename(clearing, stale); err != nil {
				warn(err)
			}
			return
		case !errors.Is(err, fs.ErrNotExist):
			warn(err)
			return
		}
	}
	if at.clearing {
		// A dead clearer's file, there before this re-derive read the records.
		if err := os.Remove(clearing); err != nil && !errors.Is(err, fs.ErrNotExist) {
			warn(err)
		}
	}
}

// digestIsStale reports a formula flagged stale, including one whose flag a clear is comparing.
func digestIsStale(factoryRoot, formula string) bool {
	if _, err := os.Lstat(digestStalePath(factoryRoot, formula)); err == nil {
		return true
	}
	_, err := os.Lstat(digestClearingPath(factoryRoot, formula))
	return err == nil
}

// lockDigestPolled takes LOCK_EX for a writer or a loader, polling LOCK_NB every digestLoaderPoll
// until the deadline. create is set only for a writer or a gate-on lifecycle path; a read path locks an existing
// lock file only, and with none there is no writer to exclude and nothing to create, so it
// re-derives unlocked (a no-op unlock, err nil). A timeout is errDigestCloseInProgress.
func lockDigestPolled(ctx context.Context, factoryRoot, formula string, deadline time.Time, create bool) (unlock func(), err error) {
	flags := os.O_RDONLY
	if create {
		if err := os.MkdirAll(digestStateDir(factoryRoot), 0o755); err != nil {
			return nil, err
		}
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(digestLockPath(factoryRoot, formula), flags, 0o644)
	if err != nil {
		if !create && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
			return func() {}, nil
		}
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, err
		}
		if !digestLoaderSleep(ctx, deadline) {
			f.Close()
			return nil, errDigestCloseInProgress{formula: formula}
		}
	}
}

// digestLoaderSleep waits one poll interval, or less at the deadline; false once the deadline or
// ctx has passed.
func digestLoaderSleep(ctx context.Context, deadline time.Time) bool {
	left := time.Until(deadline)
	if left <= 0 || ctx.Err() != nil {
		return false
	}
	t := time.NewTimer(min(digestLoaderPoll, left))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// loadDigestFresh is the one loader every decision reads a formula's learned digest through (K8):
// the admission (af done, af prime, the launch legs), band, compare and af tokenomics status.
//
// It waits, polling every digestLoaderPoll, while a live close of the formula is announced in
// digest-state/<formula>.closing/, so a decision that starts after a close's stamp reads a digest
// that includes it (DD:357, KR-6). The wait is bounded by digestLoaderWaitBound, or by an earlier
// deadline already on ctx (band's one shared deadline); when it runs out the answer is
// errDigestCloseInProgress — the no-data path, never the stale figure.
//
// A formula flagged stale, or whose marker holds a dead writer's entry, is re-derived under the
// formula's lock before it is read. Where the result goes is ctx's: with verb telemetry
// enabled on it — a lifecycle verb with the gate on, the RL-87 carrier, so no second gate read — it
// is saved, the flag cleared and the dead entries removed; on any other ctx (band,
// compare, status, af up, respawn) it stays in memory and nothing is written.
//
// The re-derive shares the wait's deadline: one that cannot finish inside it is the same no-data
// answer, flagged rederive, and returning releases the lock without a save. A
// digest-state/ that cannot hold a stale flag (digestStateUsable) makes every load a re-derive
// kept in memory, because a close's failed write there could not have said so.
//
// seen, when given, receives the formula's version (digestVersionOf) taken after the wait and before
// the read, so a caller that takes a read instant later can tell whether a close changed the formula
// since this load (settleDigestReadAt). It is set on every return but the wait's own timeout.
func loadDigestFresh(ctx context.Context, factoryRoot, formula string, seen ...*digestVersion) (tokenomics.Digest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(digestLoaderWaitBound)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	record := func() {
		if len(seen) > 0 && seen[0] != nil {
			*seen[0] = digestVersionOf(factoryRoot, formula)
		}
	}
	// A name SafeDigestSegment rejects composes no path at all: "../x" would otherwise decode
	// a file outside the digest directory. Refused, on each caller's existing error path;
	// the admission screens the name before it calls.
	if !telemetry.SafeDigestSegment(formula) {
		record()
		return tokenomics.Digest{}, errDigestUnsafeFormula
	}
	path := telemetry.LearnedDigestPath(config.TelemetryDir(factoryRoot), formula)

	live, dead := digestMarkerEntries(factoryRoot, formula)
	for live > 0 {
		if !digestLoaderSleep(ctx, deadline) {
			return tokenomics.Digest{}, errDigestCloseInProgress{formula: formula}
		}
		live, dead = digestMarkerEntries(factoryRoot, formula)
	}
	record()
	// A digest-state/ that cannot hold a stale flag cannot tell this loader that a close's write
	// failed, so the formula is treated as stale, and nothing is
	// saved: neither the lock nor the flag could be kept.
	usable := digestStateUsable(factoryRoot)
	if usable && len(dead) == 0 && !digestIsStale(factoryRoot, formula) {
		return tokenomics.LoadDigest(path)
	}

	save := usable && verbTelemetryFrom(ctx).enabled
	unlock, err := lockDigestPolled(ctx, factoryRoot, formula, deadline, save)
	if err != nil {
		var inProgress errDigestCloseInProgress
		if errors.As(err, &inProgress) {
			return tokenomics.Digest{}, err
		}
		return tokenomics.Digest{}, fmt.Errorf("locking the learned digest of formula %q: %w", formula, err)
	}
	defer unlock()
	// Taken under the lock and before the re-derive reads the records, so a flag a close writes
	// after that read, without the lock, is not erased by this save's clear.
	staleAt := snapDigestStale(factoryRoot, formula)

	merged, err := rederiveWithin(ctx, factoryRoot, formula, deadline)
	undecodable := errors.Is(err, errDigestUndecodable)
	if err != nil && !undecodable {
		return tokenomics.Digest{}, err
	}
	if save {
		if err := tokenomics.SaveDigest(path, merged); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not update the learned digest: %v\n", err)
			markDigestStale(factoryRoot, formula)
		} else {
			clearDigestStale(factoryRoot, formula, staleAt)
			removeDeadDigestMarkers(factoryRoot, formula, dead)
		}
	}
	if undecodable {
		return tokenomics.Digest{}, errDigestUndecodable
	}
	return merged, nil
}

// digestVersion is what a close can change about one formula, taken in one pass: the entries of its
// close marker (live or dead, by name), the bytes of its digest file, and the body of its stale flag.
// Every close changes at least one before it stops being announced: a save replaces the file (and
// clears the flag), a failed write flags it (markDigestStale writes a fresh body each time), and a
// close that died leaves its entry. live is not part of the identity: a live entry is itself the
// answer "a close is in progress".
type digestVersion struct {
	markers string
	live    int
	hasFile bool
	file    [sha256.Size]byte
	stale   string
}

func (v digestVersion) same(o digestVersion) bool {
	return v.markers == o.markers && v.hasFile == o.hasFile && v.file == o.file && v.stale == o.stale
}

// digestVersionOf reads a formula's version. digest-state/ paths are composed only for a name
// SafeDigestSegment accepts; any other has no marker or flag to read. A file that exists and
// cannot be read is a fixed version of its own, so it is stable while it stays so.
func digestVersionOf(factoryRoot, formula string) digestVersion {
	var v digestVersion
	if !telemetry.SafeDigestSegment(formula) {
		// No path is composed from such a name, the digest file's included.
		return v
	}
	b, err := os.ReadFile(telemetry.LearnedDigestPath(config.TelemetryDir(factoryRoot), formula))
	switch {
	case err == nil:
		v.hasFile, v.file = true, sha256.Sum256(b)
	case !errors.Is(err, fs.ErrNotExist):
		v.hasFile, v.file = true, sha256.Sum256([]byte("unreadable: "+err.Error()))
	}
	if paths := digestMarkerEntryPaths(factoryRoot, formula); len(paths) > 0 {
		v.markers = strings.Join(paths, "\n")
		v.live, _ = digestMarkerEntries(factoryRoot, formula)
	}
	if body, err := os.ReadFile(digestStalePath(factoryRoot, formula)); err == nil {
		v.stale = "stale:" + string(body)
	} else if !errors.Is(err, fs.ErrNotExist) {
		v.stale = "unreadable: " + err.Error()
	}
	if body, err := os.ReadFile(digestClearingPath(factoryRoot, formula)); err == nil {
		v.stale += "\nclearing:" + string(body)
	}
	return v
}

// settleDigestReadAt takes a band or compare decision's read instant (K10, telemetryReadClock) as
// the digest loader's last act. The instant is taken FIRST, then every formula the decision reads
// (formulas(), with seen holding the version each was loaded at) is checked for a live close or a
// version that moved since its load; any such formula is loaded again through reload and the
// instant retaken. A close stamped before the instant announced itself before it, so the check
// after the instant sees it — live, or finished and changed — and the digests returned with the
// instant include every close stamped before it (AC-KR-6 (iv)). Band loads
// formulas one after another and compare reads the other digests before stamping, so neither may
// take the instant after the load and trust it.
//
// It runs inside the caller's one deadline (ctx): a reload waits through loadDigestFresh, and
// once ctx is done a formula still changing is the no-verdict error rather than an
// answer read past a close.
func settleDigestReadAt(ctx context.Context, factoryRoot string, seen map[string]digestVersion,
	formulas func() []string, reload func(formula string) (digestVersion, error)) (time.Time, error) {
	for {
		readAt := telemetryReadClock()
		var changed []string
		checked := map[string]bool{}
		for _, formula := range formulas() {
			if checked[formula] {
				continue
			}
			checked[formula] = true
			v, ok := seen[formula]
			now := digestVersionOf(factoryRoot, formula)
			if !ok || now.live > 0 || !now.same(v) {
				changed = append(changed, formula)
			}
		}
		if len(changed) == 0 {
			return readAt, nil
		}
		sort.Strings(changed)
		if ctx.Err() != nil {
			return time.Time{}, errDigestCloseInProgress{formula: changed[0]}
		}
		for _, formula := range changed {
			v, err := reload(formula)
			if err != nil {
				return time.Time{}, err
			}
			seen[formula] = v
		}
	}
}

// removeDeadDigestMarkers removes the dead entries a locked re-derive found, then the marker
// directory if that left it empty; a live close's entry keeps it.
func removeDeadDigestMarkers(factoryRoot, formula string, dead []string) {
	if len(dead) == 0 {
		return
	}
	for _, p := range dead {
		_ = os.Remove(p)
	}
	_ = os.Remove(digestMarkerPath(factoryRoot, formula))
}

// rederiveWithin runs a loader's re-derive inside the loader's bound: deadline,
// or ctx ending first. On overrun the answer is the no-data error and the caller returns, which
// releases the lock it holds and saves nothing; the abandoned re-derive only reads, and its result
// is dropped. A result ready at the deadline is still taken.
func rederiveWithin(ctx context.Context, factoryRoot, formula string, deadline time.Time) (tokenomics.Digest, error) {
	type rederived struct {
		d   tokenomics.Digest
		err error
	}
	ch := make(chan rederived, 1)
	// The seam is read here, before the goroutine starts: an abandoned re-derive outlives this call,
	// and it must not read the package var after the caller has returned.
	rederive := digestRederive
	go func() {
		d, err := rederive(factoryRoot, formula)
		ch <- rederived{d, err}
	}()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case r := <-ch:
		return r.d, r.err
	case <-t.C:
	case <-ctx.Done():
	}
	select {
	case r := <-ch:
		return r.d, r.err
	default:
		return tokenomics.Digest{}, errDigestCloseInProgress{formula: formula, rederive: true}
	}
}

// digestAccessWrite is access(2)'s W_OK|X_OK: the bits a process needs to create a file in a
// directory.
const digestAccessWrite = 0x2 | 0x1

// digestStateUsable reports whether digest-state/ can carry a close's stale flag: it is a directory
// this process can create files in, or it is absent and the directory it would be created in is (or
// that is absent too, so nothing was ever recorded). Anything else — a plain file in its place, or
// a directory no writer can create a lock or a flag in — means a failed close could not have said
// so, and a loader must not read the file as fresh.
func digestStateUsable(factoryRoot string) bool {
	dir := digestStateDir(factoryRoot)
	info, err := os.Stat(dir)
	if err == nil {
		return info.IsDir() && syscall.Access(dir, digestAccessWrite) == nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	parent := filepath.Dir(dir)
	pinfo, err := os.Stat(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && pinfo.IsDir() && syscall.Access(parent, digestAccessWrite) == nil
}

// digestRederive is a loader's re-derive of one formula: the whole roster's records merged over the
// stored file, with errDigestUndecodable beside the merge when that file does not decode. A var so
// a test can hold a re-derive past the loader's bound.
var digestRederive = func(factoryRoot, formula string) (tokenomics.Digest, error) {
	agents, err := telemetryReportAgents(factoryRoot, "")
	if err != nil {
		return tokenomics.Digest{}, err
	}
	merged, unreadable, _, _ := deriveLearnedDigest(config.TelemetryDir(factoryRoot), agents, formula, telemetryTimestamp())
	if unreadable {
		return merged, errDigestUndecodable
	}
	return merged, nil
}
