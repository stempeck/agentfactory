package telemetry

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestCostRecordsNeverExported pins RL-69: a drain of a store whose cost file holds every cost
// kind sends spans for the step records only. It fails against a reader merged over steps/ and
// cost/ and against an encoder that renders a cost kind.
func TestCostRecordsNeverExported(t *testing.T) {
	dir := mkStore(t)
	for i := 1; i <= 3; i++ {
		if err := AppendEvent(dir, ev("a", "i1", "step-"+string(rune('0'+i)), i)); err != nil {
			t.Fatalf("AppendEvent: %v", err)
		}
	}
	const settleMark, scopeMark = "settle-NEVER-EXPORTED", "scope-NEVER-EXPORTED"
	for _, kind := range costKinds() {
		c := costAt("a", kind, settleMark, "2026-07-22T18:00:05.000Z")
		c.Scope = scopeMark
		if err := AppendCostEvent(dir, c); err != nil {
			t.Fatalf("AppendCostEvent(%s): %v", kind, err)
		}
	}
	if info, err := os.Stat(liveFile(dir, "cost", "a")); err != nil || info.Size() == 0 {
		t.Fatalf("non-vacuity: the cost file is missing or empty (err %v)", err)
	}

	st, err := Stats(dir, "a")
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.Backlog != 3 {
		t.Errorf("Backlog = %d, want 3: the backlog counts step records only", st.Backlog)
	}
	steps, _ := readAll(t, dir, "a")
	for _, e := range steps {
		for _, kind := range costKinds() {
			if e.Event == kind {
				t.Errorf("ReadEvents returned a %s record", kind)
			}
		}
	}

	var bodies []string
	stubTransport(t, func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		bodies = append(bodies, string(b))
		return fakeResponse(200, `{}`), nil
	})
	if _, err := Drain(dir, testConfig(), "a", 100); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	if len(bodies) == 0 || !strings.Contains(strings.Join(bodies, ""), "step-1") {
		t.Fatalf("non-vacuity: no payload carrying the step records was sent (%d bodies)", len(bodies))
	}
	for _, b := range bodies {
		for _, forbidden := range append(costKinds(), settleMark, scopeMark, `"af.scope"`, `"af.settle_id"`) {
			if strings.Contains(b, forbidden) {
				t.Errorf("an export payload carries %q; cost records are never exported", forbidden)
			}
		}
	}
}
