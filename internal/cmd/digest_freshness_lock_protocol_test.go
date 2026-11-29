package cmd

// #780 Phase 3 (K8): a lifecycle loader's locked re-derive
// takes turns with the formula's writers, so neither's save lands inside the other's read-modify-write
// (RL-85); a stale flag written by a path that does not hold the lock survives a concurrent locked
// re-derive that read the records before the flagged close (RL-92, KR-6); a formula name that cannot
// name a digest file is refused before any path is composed from it (RL-86); and a close whose
// announcement in <formula>.closing/ fails is still announced, so no decision reads past it (RL-84,
// DD:357).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// lockProtoRederivePark lets every loader re-derive read the records, then parks it before it returns,
// so the test can act between a locked re-derive's read and its save.
type lockProtoRederivePark struct {
	derived  chan struct{}
	rel      chan struct{}
	dOnce    sync.Once
	relOnce  sync.Once
	inFlight sync.WaitGroup
}

func lockProtoParkAfterDerive(t *testing.T) *lockProtoRederivePark {
	t.Helper()
	p := &lockProtoRederivePark{derived: make(chan struct{}), rel: make(chan struct{})}
	orig := digestRederive
	digestRederive = func(root, formula string) (tokenomics.Digest, error) {
		p.inFlight.Add(1)
		defer p.inFlight.Done()
		d, err := orig(root, formula)
		p.dOnce.Do(func() { close(p.derived) })
		<-p.rel
		return d, err
	}
	t.Cleanup(func() {
		p.release()
		p.inFlight.Wait()
		digestRederive = orig
	})
	return p
}

func (p *lockProtoRederivePark) release() { p.relOnce.Do(func() { close(p.rel) }) }

// lockProtoStartLifecycleLoad starts a lifecycle loader of a stale formula and returns once its re-derive
// has read the records and is parked; done is closed when the loader has returned.
func lockProtoStartLifecycleLoad(t *testing.T, fx lifecycleFixture, formula string) (*lockProtoRederivePark, chan struct{}, *error) {
	t.Helper()
	// The parked re-derive must not overrun: this test is about turns, not the bound.
	dfrLowerWaitBound(t, time.Minute)
	dfrFlagStale(t, fx.root, formula)
	p := lockProtoParkAfterDerive(t)
	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = loadDigestFresh(dfrLifecycleCtx(fx.agent), fx.root, formula)
	}()
	select {
	case <-p.derived:
	case <-done:
		t.Fatalf("the loader returned (%v) without re-deriving; the fixture proves nothing", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the loader never reached its re-derive")
	}
	return p, done, &err
}

func lockProtoWait(t *testing.T, done chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s never finished", what)
	}
}

// lockProtoDigestHolds reports whether the formula's digest file holds key; an unreadable file holds
// nothing.
func lockProtoDigestHolds(root string, key tokenomics.DigestKey) bool {
	d, err := tokenomics.LoadDigest(telemetry.LearnedDigestPath(config.TelemetryDir(root), key.Formula))
	if err != nil {
		return false
	}
	_, ok := d.Lookup(key)
	return ok
}

// lockProtoAssertNotHidden is the KR-6 invariant every test here ends on: a step whose record is on disk
// is in the digest file, or the formula still says it must be re-derived (stale, or a close entry
// left behind). A file that lacks the step with neither is read as fresh by the next decision.
func lockProtoAssertNotHidden(t *testing.T, root string, key tokenomics.DigestKey, why string) {
	t.Helper()
	if lockProtoDigestHolds(root, key) {
		return
	}
	live, dead := digestMarkerEntries(root, key.Formula)
	if digestIsStale(root, key.Formula) || live > 0 || len(dead) > 0 {
		return
	}
	t.Errorf("%s: the digest on disk lacks %s %s, and the formula is neither stale nor announced, so the next decision reads it as fresh (KR-6)", why, key.Formula, key.StepID)
}

// TestLoaderRederiveTakesTurnsWithWriters: a lifecycle loader re-derives and saves a stale formula
// under the same lock the writers take (RL-85). A writer that arrives while the loader's re-derive is
// in flight saves after it, so the loader's older derive never lands over the writer's newer file;
// and a loader never saves while a writer holds the lock.
func TestLoaderRederiveTakesTurnsWithWriters(t *testing.T) {
	t.Run("a writer arriving mid re-derive saves after the loader", func(t *testing.T) {
		fx, formula, _ := dfrUnrecordedFixture(t)
		keyP3 := dfrKey(formula, "P3")
		p, loaderDone, loaderErr := lockProtoStartLifecycleLoad(t, fx, formula)

		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P3", 3)
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			updateLearnedDigest(fx.root, dfrCloseEvent(formula), nil)
		}()
		interleaved := false
		select {
		case <-writerDone:
			interleaved = true
		case <-time.After(time.Second):
		}
		p.release()
		lockProtoWait(t, loaderDone, "the loader")
		lockProtoWait(t, writerDone, "the writer")
		if *loaderErr != nil {
			t.Fatalf("loadDigestFresh: %v", *loaderErr)
		}
		if interleaved {
			t.Error("a writer derived and saved the formula while a lifecycle loader's re-derive of it was in flight: the loader does not hold the writers' lock (RL-85)")
		}
		if !lockProtoDigestHolds(fx.root, keyP3) {
			t.Errorf("after a writer and a lifecycle loader of one formula overlapped, the digest on disk lacks %+v, a step the writer derived: an older re-derive was saved over it (RL-85, KR-6)", keyP3)
		}
		lockProtoAssertNotHidden(t, fx.root, keyP3, "after the overlap")
	})

	t.Run("a loader does not save while a writer holds the lock", func(t *testing.T) {
		fx, formula, _ := dfrUnrecordedFixture(t)
		dfrLowerWaitBound(t, 300*time.Millisecond)
		dfrFlagStale(t, fx.root, formula)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
		before := dfrStat(t, path)
		release := dfrHoldLock(t, digestLockPath(fx.root, formula))
		_, err := loadDigestFresh(dfrLifecycleCtx(fx.agent), fx.root, formula)
		after := dfrStat(t, path)
		stale := digestIsStale(fx.root, formula)
		release()
		var inProgress errDigestCloseInProgress
		if !errors.As(err, &inProgress) {
			t.Errorf("a lifecycle loader of a formula whose lock a writer holds = %v, want the no-data error once its bound ran out (RL-85, DD:358)", err)
		}
		if after != before {
			t.Error("a lifecycle loader saved the formula's digest while a writer held its lock (RL-85)")
		}
		if !stale {
			t.Error("a lifecycle loader cleared .stale while a writer held the formula's lock (RL-85)")
		}
	})
}

// TestStaleFlagSurvivesAConcurrentLockedRederive: the stale flags written without the formula's lock
// — a close that is abandoned, a writer that cannot read the roster, a writer that cannot take the
// lock — are not erased by a locked re-derive that read the records before the flagged close
// appended its step (RL-92, KR-6).
func TestStaleFlagSurvivesAConcurrentLockedRederive(t *testing.T) {
	cases := []struct {
		name string
		// flag appends P3's record as a close would and then runs the unlocked path that flags it.
		flag func(t *testing.T, fx lifecycleFixture, formula string)
	}{
		{"an abandoned close", func(t *testing.T, fx lifecycleFixture, formula string) {
			m := announceDigestClose(fx.root, formula)
			if m == nil {
				t.Fatal("the close could not announce itself")
			}
			seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P3", 3)
			m.abandon()
		}},
		{"a close whose writer cannot read the roster", func(t *testing.T, fx lifecycleFixture, formula string) {
			m := announceDigestClose(fx.root, formula)
			if m == nil {
				t.Fatal("the close could not announce itself")
			}
			seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P3", 3)
			roster := config.AgentsConfigPath(fx.root)
			good, err := os.ReadFile(roster)
			if err != nil {
				t.Fatalf("read roster: %v", err)
			}
			if err := os.WriteFile(roster, []byte("{not json"), 0o644); err != nil {
				t.Fatalf("corrupt roster: %v", err)
			}
			captureStderr(t, func() { m.handOff(updateLearnedDigest(fx.root, dfrCloseEvent(formula), m)) })
			if err := os.WriteFile(roster, good, 0o644); err != nil {
				t.Fatalf("restore roster: %v", err)
			}
		}},
		{"a close whose writer cannot take the lock", func(t *testing.T, fx lifecycleFixture, formula string) {
			m := announceDigestClose(fx.root, formula)
			if m == nil {
				t.Fatal("the close could not announce itself")
			}
			seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P3", 3)
			// The lock file is moved aside (the parked loader keeps its lock on it) and its name made a
			// dangling link, so the writer's open fails whoever runs the test.
			lock := digestLockPath(fx.root, formula)
			if err := os.Rename(lock, lock+".aside"); err != nil {
				t.Fatalf("move lock aside: %v", err)
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "absent", "lock"), lock); err != nil {
				t.Fatalf("dangling lock link: %v", err)
			}
			stderr := captureStderr(t, func() { m.handOff(updateLearnedDigest(fx.root, dfrCloseEvent(formula), m)) })
			if !strings.Contains(stderr, "locking the learned digest") {
				t.Fatalf("the writer did not fail on its lock (stderr %q); the fixture proves nothing", stderr)
			}
			if err := os.Remove(lock); err != nil {
				t.Fatalf("remove lock link: %v", err)
			}
			if err := os.Rename(lock+".aside", lock); err != nil {
				t.Fatalf("restore lock: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx, formula, _ := dfrUnrecordedFixture(t)
			keyP3 := dfrKey(formula, "P3")
			p, loaderDone, loaderErr := lockProtoStartLifecycleLoad(t, fx, formula)
			tc.flag(t, fx, formula)
			if !digestIsStale(fx.root, formula) {
				t.Fatal("the unlocked path left no stale flag; the fixture proves nothing")
			}
			p.release()
			lockProtoWait(t, loaderDone, "the loader")
			if *loaderErr != nil {
				t.Fatalf("loadDigestFresh: %v", *loaderErr)
			}
			if lockProtoDigestHolds(fx.root, keyP3) {
				t.Fatal("the loader's re-derive holds P3, which was appended after it read; the fixture proves nothing")
			}
			lockProtoAssertNotHidden(t, fx.root, keyP3, "after a locked re-derive that read before the flagged close")

			// Recovery: the next lifecycle loader re-derives over P3 and may then clear the flag.
			d, err := loadDigestFresh(dfrLifecycleCtx(fx.agent), fx.root, formula)
			if err != nil {
				t.Fatalf("the next lifecycle loader: %v", err)
			}
			if _, ok := d.Lookup(keyP3); !ok {
				t.Errorf("the next lifecycle loader lacks %+v", keyP3)
			}
			if !lockProtoDigestHolds(fx.root, keyP3) || digestIsStale(fx.root, formula) {
				t.Errorf("the next lifecycle loader's save did not land and clear .stale (holds P3 %v, stale %v)",
					lockProtoDigestHolds(fx.root, keyP3), digestIsStale(fx.root, formula))
			}
		})
	}
}

// TestStaleFlagMidClearStillReadsStale: while a locked clear compares a stale flag it holds it at
// <formula>.stale-clearing; a clearer that died there leaves the formula stale (loaders re-derive, a
// read path saves nothing) until a locked save clears it.
func TestStaleFlagMidClearStillReadsStale(t *testing.T) {
	fx, formula, key := dfrUnrecordedFixture(t)
	path := telemetry.LearnedDigestPath(config.TelemetryDir(fx.root), formula)
	before := dfrStat(t, path)
	if err := os.WriteFile(digestClearingPath(fx.root, formula), []byte("1-2-3\n"), 0o644); err != nil {
		t.Fatalf("leave a clearer's file: %v", err)
	}
	if !digestIsStale(fx.root, formula) {
		t.Error("a formula whose stale flag a clear was comparing reads as fresh")
	}
	d, err := loadDigestFresh(context.Background(), fx.root, formula)
	if err != nil {
		t.Fatalf("read-path loader: %v", err)
	}
	if _, ok := d.Lookup(key); !ok {
		t.Errorf("the read-path loader read the file lacking %+v as fresh while a clear's file was left", key)
	}
	if dfrStat(t, path) != before {
		t.Error("a read-path loader saved the digest (RL-87)")
	}
	if _, err := loadDigestFresh(dfrLifecycleCtx(fx.agent), fx.root, formula); err != nil {
		t.Fatalf("lifecycle loader: %v", err)
	}
	if !lockProtoDigestHolds(fx.root, key) || digestIsStale(fx.root, formula) {
		t.Errorf("a lifecycle loader's save over a dead clearer's file: holds %v, stale %v (want true, false)",
			lockProtoDigestHolds(fx.root, key), digestIsStale(fx.root, formula))
	}
}

// TestWritersCaptureTheStaleFlagBeforeTheyRead: a close's writer captures the stale flag before it
// reads the records, so a flag another close writes without the lock after that read — here an
// abandoned close that appended its step meanwhile — survives the writer's clear.
func TestWritersCaptureTheStaleFlagBeforeTheyRead(t *testing.T) {
	fx, formula, _ := dfrUnrecordedFixture(t)
	keyP3 := dfrKey(formula, "P3")
	orig := digestWriterDerive
	var once sync.Once
	digestWriterDerive = func(dir string, agents []string, f, updatedAt string) (tokenomics.Digest, bool, bool, telemetry.RebuildStats) {
		merged, unreadable, found, stats := orig(dir, agents, f, updatedAt)
		once.Do(func() {
			m := announceDigestClose(fx.root, formula)
			if m == nil {
				t.Error("the second close could not announce itself")
				return
			}
			seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P3", 3)
			m.abandon()
		})
		return merged, unreadable, found, stats
	}
	t.Cleanup(func() { digestWriterDerive = orig })

	if updateLearnedDigest(fx.root, dfrCloseEvent(formula), nil) == nil {
		t.Fatal("the writer derived nothing")
	}
	if lockProtoDigestHolds(fx.root, keyP3) {
		t.Fatal("the writer's save holds P3, appended after it read; the fixture proves nothing")
	}
	lockProtoAssertNotHidden(t, fx.root, keyP3, "after a writer that read before an abandoned close")
}

// TestFailedStaleFlagKeepsTheCloseAnnounced: a close whose digest outcome must be flagged stale, and
// whose flag cannot be written, keeps its own entry instead of removing it, so the formula is still
// announced (live, then dead once the process is gone, which a loader re-derives over) rather than
// read as fresh (RL-92, KR-6).
func TestFailedStaleFlagKeepsTheCloseAnnounced(t *testing.T) {
	failFlag := func(t *testing.T) {
		orig := digestStaleWrite
		digestStaleWrite = func(dir, pattern, path string, body []byte) error {
			return errors.New("injected: no space left on device")
		}
		t.Cleanup(func() { digestStaleWrite = orig })
	}

	t.Run("an abandoned close", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		m := announceDigestClose(fx.root, formula)
		if m == nil {
			t.Fatal("the close could not announce itself")
		}
		failFlag(t)
		stderr := captureStderr(t, m.abandon)
		if !strings.Contains(stderr, "could not flag the learned digest") {
			t.Fatalf("the flag did not fail (stderr %q); the fixture proves nothing", stderr)
		}
		m.remove()
		lockProtoAssertNotHidden(t, fx.root, key, "after an abandoned close whose stale flag failed")
	})

	t.Run("a close whose writer cannot read the roster", func(t *testing.T) {
		fx, formula, key := dfrUnrecordedFixture(t)
		m := announceDigestClose(fx.root, formula)
		if m == nil {
			t.Fatal("the close could not announce itself")
		}
		roster := config.AgentsConfigPath(fx.root)
		if err := os.WriteFile(roster, []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt roster: %v", err)
		}
		failFlag(t)
		captureStderr(t, func() { m.handOff(updateLearnedDigest(fx.root, dfrCloseEvent(formula), m)) })
		m.remove()
		lockProtoAssertNotHidden(t, fx.root, key, "after a close whose writer failed and whose stale flag failed")
	})
}

// TestUnsafeFormulaNameIsRefusedByTheLoader: a formula name SafeDigestSegment rejects composes no
// path; the loader refuses it, and compare --formula answers with its error rather than decoding a
// file outside the digest directory (RL-86).
func TestUnsafeFormulaNameIsRefusedByTheLoader(t *testing.T) {
	fx, formula, _ := dfrUnrecordedFixture(t)
	dir := config.TelemetryDir(fx.root)
	inside, err := os.ReadFile(telemetry.LearnedDigestPath(dir, formula))
	if err != nil {
		t.Fatalf("read digest: %v", err)
	}
	// A real digest one level above digest/, where "../outside" points.
	if err := os.WriteFile(filepath.Join(dir, "outside.json"), inside, 0o644); err != nil {
		t.Fatalf("plant outside digest: %v", err)
	}
	const unsafe = "../outside"
	if telemetry.SafeDigestSegment(unsafe) {
		t.Fatal("the name is safe; the fixture proves nothing")
	}

	d, err := loadDigestFresh(context.Background(), fx.root, unsafe)
	if err == nil {
		t.Errorf("loadDigestFresh(%q) answered (%d aggregates): it decoded a file outside the digest directory (RL-86)", unsafe, tokenomics.Coverage(d))
	}
	if tokenomics.Coverage(d) != 0 {
		t.Errorf("loadDigestFresh(%q) returned %d aggregates from outside the digest directory", unsafe, tokenomics.Coverage(d))
	}
	if v := digestVersionOf(fx.root, unsafe); v.hasFile {
		t.Error("digestVersionOf read a file outside the digest directory for an unsafe name (RL-86)")
	}

	_, err = compareReportDTO(fx.root, compareRequest{formula: unsafe, surface: compareSurfaceB,
		before: []string{"a"}, after: []string{"b"}, fidelity: map[string]compareFidelity{}})
	if err == nil || !strings.Contains(err.Error(), "cannot name a learned digest") {
		t.Errorf("compare --formula %q: err = %v, want its existing error path refusing the name (RL-86)", unsafe, err)
	}
	if err != nil && strings.Contains(err.Error(), unsafe) {
		t.Errorf("the refusal echoes the rejected name: %q", err.Error())
	}
}

// TestFailedCloseAnnouncementStillHoldsDecisions: when a close cannot create its entry in
// <formula>.closing/ it is still announced, so a decision that starts after its stamp waits for its
// digest write (or answers no verdict), never reading the file that lacks the step; its own hand-off
// still checks for other closes (RL-84, RL-92, DD:357).
func TestFailedCloseAnnouncementStillHoldsDecisions(t *testing.T) {
	setup := func(t *testing.T) (lifecycleFixture, string, tokenomics.DigestKey) {
		fx := dfrNewFactory(t, true)
		const formula = "annc-f"
		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P1", 1)
		dfrRebuild(t)
		// A plain file where the marker directory goes: MkdirAll fails, as it does on any
		// filesystem refusing the directory.
		if err := os.WriteFile(digestMarkerPath(fx.root, formula), []byte("squat"), 0o644); err != nil {
			t.Fatalf("squat marker dir: %v", err)
		}
		return fx, formula, dfrKey(formula, "P2")
	}

	t.Run("a decision after the stamp does not read past the close", func(t *testing.T) {
		fx, formula, key := setup(t)
		dfrLowerWaitBound(t, 300*time.Millisecond)
		var m *digestCloseMarker
		captureStderr(t, func() { m = announceDigestClose(fx.root, formula) })
		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P2", 2) // the stamp

		d, err := loadDigestFresh(context.Background(), fx.root, formula)
		var inProgress errDigestCloseInProgress
		if err == nil {
			if _, ok := d.Lookup(key); !ok {
				t.Errorf("a decision that started after the close's stamp read a digest lacking %+v: the failed announcement left the close invisible (RL-92, KR-6)", key)
			}
		} else if !errors.As(err, &inProgress) {
			t.Errorf("loadDigestFresh during the close: %v", err)
		}
		band, bandErr := bandReportDTO(fx.root, "", "")
		if bandErr == nil && decisionReadBandRuns(band, key.Formula, key.StepID) != 1 {
			t.Errorf("band during the close answered without %+v (KR-6)", key)
		} else if bandErr != nil && !errors.As(bandErr, &inProgress) {
			t.Errorf("band during the close: %v", bandErr)
		}

		derived := updateLearnedDigest(fx.root, dfrCloseEvent(formula), m)
		m.handOff(derived)
		m.remove()
		d, err = loadDigestFresh(context.Background(), fx.root, formula)
		if err != nil {
			t.Fatalf("loadDigestFresh after the close: %v", err)
		}
		if _, ok := d.Lookup(key); !ok {
			t.Errorf("after the close the digest lacks %+v", key)
		}
		if live, dead := digestMarkerEntries(fx.root, formula); live != 0 || len(dead) != 0 {
			t.Errorf("the close left %d live and %d dead entries behind", live, len(dead))
		}
	})

	t.Run("its hand-off still sees another close", func(t *testing.T) {
		fx, formula, _ := setup(t)
		var other, m *digestCloseMarker
		captureStderr(t, func() {
			other = announceDigestClose(fx.root, formula)
			m = announceDigestClose(fx.root, formula)
		})
		defer other.remove()
		seedClosedRun(t, config.TelemetryDir(fx.root), fx.agent, formula, "P2", 2)
		derived := updateLearnedDigest(fx.root, dfrCloseEvent(formula), m)
		if derived == nil {
			t.Fatal("the close derived nothing")
		}
		if got := m.handOff(derived); got != nil {
			t.Error("a close whose announcement failed handed its own admission its derive while another close of the formula was in progress")
		}
	})
}
