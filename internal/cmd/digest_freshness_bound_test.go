package cmd

// #780 Phase 3 (K8): a loader's re-derive is bounded by the
// caller's bound and an overrun takes the no-data path (DD:358, RL-87); a close whose digest write
// cannot run leaves the formula stale (RL-92), and when the stale flag itself cannot be written the
// next reader still does not read the unreplaced file as fresh; a writer's locked save clears a dead
// writer's marker entry the way it clears .stale.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// dfrRederiveOverrun is the no-data answer of a loader whose re-derive did not finish inside its
// bound (DD:358).
func dfrRederiveOverrun(formula string) string {
	return fmt.Sprintf("the learned digest of formula %q could not be re-derived within the loader's bound; no verdict", formula)
}

// dfrRederiveHold parks every loader re-derive until release. Nothing here reads a clock: whether
// the loader returned is decided while the re-derive is still parked, so the test cannot pass or
// fail on scheduling. The hang guard only stops an unbounded loader from hanging the test.
type dfrRederiveHold struct {
	started  chan struct{}
	rel      chan struct{}
	stOnce   sync.Once
	relOnce  sync.Once
	inFlight sync.WaitGroup
}

func dfrHoldRederive(t *testing.T) *dfrRederiveHold {
	t.Helper()
	h := &dfrRederiveHold{started: make(chan struct{}), rel: make(chan struct{})}
	orig := digestRederive
	digestRederive = func(root, formula string) (tokenomics.Digest, error) {
		h.inFlight.Add(1)
		defer h.inFlight.Done()
		h.stOnce.Do(func() { close(h.started) })
		<-h.rel
		return orig(root, formula)
	}
	t.Cleanup(func() {
		h.release()
		h.inFlight.Wait()
		digestRederive = orig
	})
	return h
}

func (h *dfrRederiveHold) release() { h.relOnce.Do(func() { close(h.rel) }) }

// run calls fn with the re-derive parked. whileHeld runs once fn has returned and before the
// re-derive is released; afterwards runs once the parked re-derive has finished. It reports
// whether fn returned while the re-derive was still parked.
func (h *dfrRederiveHold) run(t *testing.T, fn, whileHeld, afterwards func()) bool {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	returned := false
	select {
	case <-done:
		returned = true
	case <-time.After(digestLoaderWaitBound + 10*time.Second):
	}
	select {
	case <-h.started:
	default:
		t.Fatal("the loader never reached its re-derive; the fixture proves nothing")
	}
	if returned && whileHeld != nil {
		whileHeld()
	}
	h.release()
	<-done
	h.inFlight.Wait()
	if afterwards != nil {
		afterwards()
	}
	return returned
}

// dfrLockIsFree reports whether LOCK_EX can be taken on path right now through the test's own
// open file description.
func dfrLockIsFree(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("open lock %s: %v", path, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return true
}

func dfrCloseEvent(formula string) telemetry.StepEvent {
	return telemetry.StepEvent{Formula: formula, TS: time.Now().UTC().Format(telemetry.TimestampLayout)}
}

func dfrLifecycleCtx(agent string) context.Context {
	return withVerbTelemetry(context.Background(), verbTelemetry{verb: "done", agent: agent, start: time.Now(), enabled: true})
}

// TestDigestRederiveBoundedByTheLoader: a stale formula's re-derive that cannot finish inside the
// loader's bound takes the no-data path, releases the lock it re-derived under and saves nothing
// (DD:358, RL-87).
func TestDigestRederiveBoundedByTheLoader(t *testing.T) {
	setup := func(t *testing.T) (lifecycleFixture, string, tokenomics.DigestKey) {
		fx, formula, key := dfrUnrecordedFixture(t)
		dfrLowerWaitBound(t, 300*time.Millisecond)
		dfrFlagStale(t, fx.root, formula)
		if _, err := os.Stat(digestLockPath(fx.root, formula)); err != nil {
			t.Fatalf("the fixture has no lock file, so the re-derive would not run under the lock: %v", err)
		}
		return fx, formula, key
	}
	loader := func(t *testing.T, ctx context.Context, lifecycle bool) {
		fx, formula, _ := setup(t)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
		before := dfrStat(t, path)
		h := dfrHoldRederive(t)
		var err error
		returned := h.run(t,
			func() { _, err = loadDigestFresh(ctx, fx.root, formula) },
			func() {
				if !dfrLockIsFree(t, digestLockPath(fx.root, formula)) {
					t.Error("the loader returned from an abandoned re-derive still holding the formula's lock")
				}
			},
			func() {
				if after := dfrStat(t, path); after != before {
					t.Error("an abandoned re-derive saved the digest")
				}
				if lifecycle && !digestIsStale(fx.root, formula) {
					t.Error("an abandoned re-derive cleared .stale; only a locked re-derive whose save succeeded does")
				}
			})
		if !returned {
			t.Fatalf("the loader did not return while its re-derive was parked past the bound (%v): the re-derive is unbounded (DD:358)", digestLoaderWaitBound)
		}
		var inProgress errDigestCloseInProgress
		if !errors.As(err, &inProgress) {
			t.Fatalf("loadDigestFresh after an overrun re-derive = %v, want the no-data error (DD:358)", err)
		}
		if err.Error() != dfrRederiveOverrun(formula) {
			t.Errorf("overrun error = %q, want %q", err.Error(), dfrRederiveOverrun(formula))
		}
	}

	t.Run("a lifecycle loader", func(t *testing.T) {
		loader(t, dfrLifecycleCtx("dfr-agent"), true)
	})

	t.Run("a read-path loader", func(t *testing.T) {
		loader(t, context.Background(), false)
	})

	t.Run("an earlier deadline on ctx bounds it", func(t *testing.T) {
		dfrLowerWaitBound(t, time.Hour)
		fx, formula, _ := dfrUnrecordedFixture(t)
		dfrFlagStale(t, fx.root, formula)
		h := dfrHoldRederive(t)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		var err error
		guard := make(chan struct{})
		go func() {
			defer close(guard)
			_, err = loadDigestFresh(ctx, fx.root, formula)
		}()
		select {
		case <-guard:
		case <-time.After(10 * time.Second):
			h.release()
			<-guard
			t.Fatal("the loader outlived its caller's deadline while re-deriving (DD:358)")
		}
		// The abandoned re-derive must have entered the hold before the cleanup's Wait: its first
		// inFlight.Add has to happen before that Wait, or the cleanup can restore what it reads
		// while it still runs.
		select {
		case <-h.started:
		case <-time.After(10 * time.Second):
			h.release()
			t.Fatal("the loader never reached its re-derive; the fixture proves nothing")
		}
		h.release()
		var inProgress errDigestCloseInProgress
		if !errors.As(err, &inProgress) {
			t.Errorf("loadDigestFresh past ctx's deadline = %v, want the no-data error", err)
		}
	})

	t.Run("band gives the no-verdict error", func(t *testing.T) {
		fx, formula, _ := setup(t)
		h := dfrHoldRederive(t)
		var err error
		if !h.run(t, func() { _, err = bandReportDTO(fx.root, "", "") }, nil, nil) {
			t.Fatal("band did not return while a re-derive was parked past the bound (DD:358)")
		}
		if err == nil || err.Error() != dfrRederiveOverrun(formula) {
			t.Errorf("band with an overrun re-derive: err = %v, want %q (DD:358)", err, dfrRederiveOverrun(formula))
		}
	})

	t.Run("the admission uses no learned data and says why", func(t *testing.T) {
		fx, formula, key := setup(t)
		h := dfrHoldRederive(t)
		var got learnedStep
		stderr := captureStderr(t, func() {
			if !h.run(t, func() { got = learnedFor(dfrLifecycleCtx(fx.agent), fx.root, formula, key.StepID, key.Model) }, nil, nil) {
				t.Error("the admission did not return while a re-derive was parked past the bound (DD:358)")
			}
		})
		if got.found {
			t.Error("the admission used learned data from a re-derive that overran (DD:358: the no-data path)")
		}
		if !strings.Contains(stderr, dfrRederiveOverrun(formula)) {
			t.Errorf("the admission's warning = %q, want it to say %q (K-11: a decision taken blind is said so)", stderr, dfrRederiveOverrun(formula))
		}
	})

	t.Run("control: a re-derive inside the bound answers", func(t *testing.T) {
		// The default bound, not setup's lowered one: this subtest's re-derive really runs, and a
		// 300ms bound would make it a race against the machine's load.
		fx, formula, key := dfrUnrecordedFixture(t)
		dfrFlagStale(t, fx.root, formula)
		d, err := loadDigestFresh(context.Background(), fx.root, formula)
		if err != nil {
			t.Fatalf("loadDigestFresh: %v", err)
		}
		if _, ok := d.Lookup(key); !ok {
			t.Errorf("a stale formula's re-derive inside the bound lacks %+v", key)
		}
	})
}

// TestCloseWithUnreadableRosterLeavesFormulaStale: a close whose digest write cannot even read the
// roster leaves its formula stale, so the next decision re-derives rather than reading the file
// that lacks the closed step as fresh (RL-92).
func TestCloseWithUnreadableRosterLeavesFormulaStale(t *testing.T) {
	fx, formula, key := dfrUnrecordedFixture(t)
	roster := config.AgentsConfigPath(fx.root)
	good, err := os.ReadFile(roster)
	if err != nil {
		t.Fatalf("read roster: %v", err)
	}
	if err := os.WriteFile(roster, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("corrupt roster: %v", err)
	}
	var derived *tokenomics.Digest
	stderr := captureStderr(t, func() { derived = updateLearnedDigest(fx.root, dfrCloseEvent(formula), nil) })
	if derived != nil {
		t.Errorf("a close with an unreadable roster handed off a digest; it derived nothing")
	}
	if !strings.Contains(stderr, "could not update the learned digest") {
		t.Errorf("the close did not warn: %q", stderr)
	}
	if !digestIsStale(fx.root, formula) {
		t.Fatal("a close whose digest write failed on the roster read left no stale flag (RL-92)")
	}
	if d, err := loadDigestFresh(context.Background(), fx.root, formula); err == nil {
		_, has := d.Lookup(key)
		t.Errorf("with the roster still unreadable the loader answered (holds the closed step: %v); it must not read the unreplaced file as fresh", has)
	}

	if err := os.WriteFile(roster, good, 0o644); err != nil {
		t.Fatalf("restore roster: %v", err)
	}
	d, err := loadDigestFresh(dfrLifecycleCtx(fx.agent), fx.root, formula)
	if err != nil {
		t.Fatalf("loadDigestFresh after the roster is readable again: %v", err)
	}
	if _, ok := d.Lookup(key); !ok {
		t.Errorf("the re-derive after the roster recovered lacks %+v", key)
	}
	if digestIsStale(fx.root, formula) {
		t.Error("a lifecycle re-derive whose save succeeded left .stale")
	}
}

// TestUnusableDigestStateIsSurfacedAndReadersRederive: with digest-state/ unusable a close can
// neither lock nor flag its formula stale. It says so, naming the formula, and writes nothing
// unlocked; every loader then treats the formula as stale and re-derives in memory, saving nothing
// (RL-86, RL-92).
func TestUnusableDigestStateIsSurfacedAndReadersRederive(t *testing.T) {
	check := func(t *testing.T, fx lifecycleFixture, formula string, key tokenomics.DigestKey) {
		t.Helper()
		path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
		before := dfrStat(t, path)
		stderr := captureStderr(t, func() { updateLearnedDigest(fx.root, dfrCloseEvent(formula), nil) })
		if !strings.Contains(stderr, fmt.Sprintf("formula %q", formula)) {
			t.Errorf("the close's warning does not name the formula: %q", stderr)
		}
		if !strings.Contains(stderr, "stale") {
			t.Errorf("the close's warning does not say the stale flag could not be written: %q", stderr)
		}
		if after := dfrStat(t, path); after != before {
			t.Error("the close saved the digest without its lock (an unlocked write is the lost update)")
		}
		for name, ctx := range map[string]context.Context{"read path": context.Background(), "lifecycle": dfrLifecycleCtx(fx.agent)} {
			d, err := loadDigestFresh(ctx, fx.root, formula)
			if err != nil {
				t.Errorf("%s loader with digest-state/ unusable: %v", name, err)
				continue
			}
			if _, ok := d.Lookup(key); !ok {
				t.Errorf("%s loader with digest-state/ unusable read the unreplaced digest as fresh: it lacks %+v", name, key)
			}
			if after := dfrStat(t, path); after != before {
				t.Errorf("%s loader saved without the lock or the flag channel", name)
			}
		}
	}

	t.Run("a plain file at digest-state", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		state := digestStateDir(fx.root)
		if err := os.RemoveAll(state); err != nil {
			t.Fatalf("remove digest-state: %v", err)
		}
		if err := os.WriteFile(state, []byte("blocked"), 0o644); err != nil {
			t.Fatalf("block digest-state: %v", err)
		}
		check(t, fx, formula, key)
	})

	t.Run("an unwritable digest-state with no lock file", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes through a read-only directory")
		}
		fx, formula, key := dfrUnrecordedFixture(t)
		state := digestStateDir(fx.root)
		if err := os.RemoveAll(state); err != nil {
			t.Fatalf("remove digest-state: %v", err)
		}
		if err := os.Mkdir(state, 0o555); err != nil {
			t.Fatalf("mkdir digest-state: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(state, 0o755) })
		check(t, fx, formula, key)
	})

	t.Run("control: a usable digest-state is not re-derived", func(t *testing.T) {
		fx, formula, _ := dfrUnrecordedFixture(t)
		calls := 0
		orig := digestRederive
		digestRederive = func(root, f string) (tokenomics.Digest, error) { calls++; return orig(root, f) }
		t.Cleanup(func() { digestRederive = orig })
		if _, err := loadDigestFresh(context.Background(), fx.root, formula); err != nil {
			t.Fatalf("loadDigestFresh: %v", err)
		}
		if calls != 0 {
			t.Errorf("a formula neither stale nor dead, with digest-state/ usable, was re-derived %d times", calls)
		}
	})
}

// TestWriterClearsDeadMarkerEntries: a writer's locked re-derive whose save succeeded removes the
// dead writers' marker entries it found under the lock, as it clears .stale, so a dead entry
// does not make every later band, compare and status read re-derive the formula when no lifecycle
// loader runs (tokenomics disarmed, RL-88). A live close's entry is left alone.
func TestWriterClearsDeadMarkerEntries(t *testing.T) {
	fx, formula, key := dfrUnrecordedFixture(t)
	dead := dfrWriteMarker(t, fx.root, formula, 99999999, time.Now())
	live := dfrWriteMarker(t, fx.root, formula, os.Getpid(), time.Now())

	if d := updateLearnedDigest(fx.root, dfrCloseEvent(formula), nil); d == nil {
		t.Fatal("the close derived nothing")
	}
	if _, ok := dfrDigest(t, fx.root, formula).Lookup(key); !ok {
		t.Fatalf("the close's save lacks %+v", key)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("a writer whose locked save succeeded left a dead writer's marker entry; stat err = %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("a writer removed a live close's marker entry: %v", err)
	}
	if err := os.Remove(live); err != nil {
		t.Fatalf("remove live entry: %v", err)
	}

	calls := 0
	orig := digestRederive
	digestRederive = func(root, f string) (tokenomics.Digest, error) { calls++; return orig(root, f) }
	t.Cleanup(func() { digestRederive = orig })
	if _, err := loadDigestFresh(context.Background(), fx.root, formula); err != nil {
		t.Fatalf("loadDigestFresh: %v", err)
	}
	if calls != 0 {
		t.Errorf("a read after the writer's save re-derived %d times; the dead entry it found should be gone", calls)
	}
}

// TestHandOffDecidedUnderTheWritersLock: a close decides its hand-off while it still holds the
// formula's lock, so no other close of the formula can stamp, write and remove its entry between
// this close's derive and its decision; such a close is either live at the check (the admission
// reads through the loader and waits for it) or stamped after the decision (KR-6).
// A second close is driven into exactly that gap.
func TestHandOffDecidedUnderTheWritersLock(t *testing.T) {
	fx, formula, keyA := dfrUnrecordedFixture(t)
	keyB := dfrKey(formula, "P3")
	dir := config.TelemetryDir(fx.root)
	lock := digestLockPath(fx.root, formula)

	var once sync.Once
	bDone := make(chan struct{})
	heldAtCheck := false
	orig := digestHandOffCheckHook
	digestHandOffCheckHook = func() {
		once.Do(func() {
			bm := announceDigestClose(fx.root, formula)
			if bm == nil {
				t.Error("the second close could not announce itself")
			}
			seedClosedRun(t, dir, fx.agent, formula, "P3", 3)
			closeB := func() {
				defer close(bDone)
				updateLearnedDigest(fx.root, dfrCloseEvent(formula), bm)
				bm.remove()
			}
			if dfrLockIsFree(t, lock) {
				closeB() // nothing holds the writers off: the second close completes inside the gap
				return
			}
			heldAtCheck = true
			go closeB()
		})
	}
	t.Cleanup(func() { digestHandOffCheckHook = orig })

	am := announceDigestClose(fx.root, formula)
	if am == nil {
		t.Fatal("the close could not announce itself")
	}
	derived := updateLearnedDigest(fx.root, dfrCloseEvent(formula), am)
	if derived == nil {
		t.Fatal("the close derived nothing")
	}
	if _, ok := derived.Lookup(keyA); !ok {
		t.Fatalf("the close's derive lacks its own step %+v", keyA)
	}
	got := am.handOff(derived)
	select {
	case <-bDone:
	case <-time.After(30 * time.Second):
		t.Fatal("the second close never finished")
	}
	if !heldAtCheck {
		t.Error("the hand-off was decided after the close released the formula's lock")
	}
	if got != nil {
		if _, ok := got.Lookup(keyB); !ok {
			t.Fatalf("the hand-off lacks %+v, a step another close stamped and wrote before this close decided its hand-off (KR-6)", keyB)
		}
		return
	}
	d, err := loadDigestFresh(dfrLifecycleCtx(fx.agent), fx.root, formula)
	if err != nil {
		t.Fatalf("the admission's loader: %v", err)
	}
	if _, ok := d.Lookup(keyB); !ok {
		t.Errorf("the admission's loader lacks %+v (KR-6)", keyB)
	}
}
