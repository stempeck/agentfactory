package telemetry

import (
	"fmt"
	"os"
	"testing"
)

// TestRotationInTheHealthySteadyState pins rotation for an exporter that is KEEPING UP, the case
// every lagging-cursor test misses. The cursor bookmarks the newest record of each exported batch,
// so a caught-up exporter's bookmark always sits in the live file. A rotation rule that consults
// the cursor about a closed generation alone cannot find it there; the old rule read that absence
// as "unexported", refused to rotate until a hard cap and then booked delivered records as loss.
//
// Rotation no longer consults the cursor and deletes nothing, so the healthy steady state must
// show: the live file kept at its threshold, closed generations named g<seq>, every record still
// readable, and zero loss of any kind.
func TestRotationInTheHealthySteadyState(t *testing.T) {
	shrinkCaps(t, 800)

	dir := mkStore(t)
	const agent = "a"
	const n = 400

	for i := 1; i <= n; i++ {
		e := ev(agent, "i1", fmt.Sprintf("s%d", i), i)
		if err := AppendEvent(dir, e); err != nil {
			t.Fatalf("AppendEvent %d: %v", i, err)
		}
		if err := markExported(dir, agent, []StepEvent{e}); err != nil {
			t.Fatalf("markExported %d: %v", i, err)
		}
	}

	st, err := Stats(dir, agent)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.DroppedUnexported != 0 {
		t.Errorf("DroppedUnexported = %d, want 0: every record was exported before the next was "+
			"appended, so no record can have failed to reach a backend", st.DroppedUnexported)
	}
	if st.Dropped != 0 {
		t.Errorf("Dropped = %d, want 0: rotation deletes nothing", st.Dropped)
	}
	if st.Backlog != 0 {
		t.Errorf("Backlog = %d, want 0 (sanity: the exporter is caught up by construction)", st.Backlog)
	}

	// Requiring the live file to have stayed under the threshold proves rotation kept happening,
	// not merely that a rename happened once.
	info, err := os.Stat(stepsPath(dir, agent))
	if err != nil {
		t.Fatalf("stat live log: %v", err)
	}
	if info.Size() > rotateAtBytes {
		t.Errorf("live log is %d bytes, above the %d rotation threshold: rotation is being refused "+
			"in the healthy steady state", info.Size(), rotateAtBytes)
	}
	if gens := generations(t, dir, "steps", agent); len(gens) == 0 {
		t.Errorf("no closed g<seq> generation exists after %d records across a %d-byte rotation "+
			"threshold: rotation never happened at all", n, rotateAtBytes)
	}
	if !absent(stepsPath(dir, agent) + ".1") {
		t.Errorf("rotation wrote <agent>.jsonl.1; new code closes generations as g<seq> only")
	}

	all, _ := readAll(t, dir, agent)
	if len(all) != n {
		t.Errorf("readable = %d records, want all %d: rotation deletes nothing, and nothing here is "+
			"13 months old or near the guard", len(all), n)
	}
}

// TestCountUnexportedFullSpanSemanticsAreUnchanged is the regression guard on the fix for
// the test above. countUnexported is shared by three callers; only ONE of them asks a subset
// question. The other two — ReadEvents' pending selection and Stats' backlog — pass the full
// kept+live span, where "the bookmark is absent, so treat everything as unexported" is the
// correct and safe answer.
//
// A fix that changes countUnexported's own semantics instead of scoping the rotation caller
// would make ReadEvents return an empty pending slice, Drain send nothing and report no
// error, and the cursor never advance — an exporter that has silently stopped, which is
// strictly worse than the defect being fixed. This test fails if that happens.
func TestCountUnexportedFullSpanSemanticsAreUnchanged(t *testing.T) {
	dir := mkStore(t)
	const agent = "a"

	for i := 1; i <= 5; i++ {
		if err := AppendEvent(dir, ev(agent, "i1", fmt.Sprintf("s%d", i), i)); err != nil {
			t.Fatalf("AppendEvent %d: %v", i, err)
		}
	}

	t.Run("an absent bookmark means everything is pending", func(t *testing.T) {
		st, err := Stats(dir, agent)
		if err != nil {
			t.Fatalf("Stats: %v", err)
		}
		if st.Backlog != 5 {
			t.Errorf("Backlog = %d with no cursor written, want 5: a store that has never "+
				"exported has everything pending", st.Backlog)
		}
		pending, _, err := ReadEvents(dir, Filter{Agent: agent, Unexported: true})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if len(pending) != 5 {
			t.Errorf("pending = %d records, want 5: an empty pending set with an absent "+
				"bookmark is an exporter that has silently stopped", len(pending))
		}
	})

	t.Run("a bookmark mid-span leaves only what follows it pending", func(t *testing.T) {
		all, _ := readAll(t, dir, agent)
		if err := markExported(dir, agent, all[:3]); err != nil {
			t.Fatalf("markExported: %v", err)
		}
		st, err := Stats(dir, agent)
		if err != nil {
			t.Fatalf("Stats: %v", err)
		}
		if st.Backlog != 2 {
			t.Errorf("Backlog = %d after exporting 3 of 5, want 2", st.Backlog)
		}
		pending, _, err := ReadEvents(dir, Filter{Agent: agent, Unexported: true})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if len(pending) != 2 {
			t.Errorf("pending = %d after exporting 3 of 5, want 2", len(pending))
		}
	})
}
