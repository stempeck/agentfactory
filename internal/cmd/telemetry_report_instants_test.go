//go:build !integration

package cmd

import (
	"testing"
)

// TestReportZeroInstantIsABound: 0001-01-01T00:00:00Z is an RFC 3339 instant like any other, so
// --until at it is the window [unset, year 1) that nothing closed inside, and --since at it is a
// lower bound, which leaves out what has not closed (DD:528). Neither reads as "no bound", and
// each is echoed as applied rather than as unset.
func TestReportZeroInstantIsABound(t *testing.T) {
	cstFoldFixture(t)
	const zero = "0001-01-01T00:00:00Z"
	const zeroEcho = "0001-01-01T00:00:00.000Z"
	filters := func(p map[string]any) map[string]any {
		return cstMap(t, cstField(t, p, "filters", "report"), "filters")
	}

	t.Run("--until at the zero instant is the empty window", func(t *testing.T) {
		p := cstReportJSON(t, "until", zero)
		if n := len(cstRows(t, p)); n != 0 {
			t.Errorf("--until %s has %d rows, want 0", zero, n)
		}
		if n := len(cstArr(t, cstField(t, p, "run_lines", "report"), "run_lines")); n != 0 {
			t.Errorf("--until %s has %d run_lines, want 0", zero, n)
		}
		if n := len(cstArr(t, cstField(t, p, "unattributed", "report"), "unattributed")); n != 0 {
			t.Errorf("--until %s has %d unattributed lines, want 0", zero, n)
		}
		if got := filters(p)["until"]; got != zeroEcho {
			t.Errorf("filters.until = %v, want %q (the applied value)", got, zeroEcho)
		}
	})
	t.Run("--since at the zero instant leaves out what has not closed", func(t *testing.T) {
		all := cstReportJSON(t)
		p := cstReportJSON(t, "since", zero)
		open := 0
		for _, row := range cstRows(t, all) {
			if row["end_ts"] == nil {
				open++
			}
		}
		if open == 0 {
			t.Fatal("fixture: no open row to leave out")
		}
		for _, row := range cstRows(t, p) {
			if row["end_ts"] == nil {
				t.Errorf("--since %s matches the open row %s, which closed inside no range (F-h)", zero, cstRowKey(t, row))
			}
		}
		if got, want := len(cstRows(t, p)), len(cstRows(t, all))-open; got != want {
			t.Errorf("--since %s has %d rows, want %d (every closed row)", zero, got, want)
		}
		if got := filters(p)["since"]; got != zeroEcho {
			t.Errorf("filters.since = %v, want %q (the applied value)", got, zeroEcho)
		}
	})
	t.Run("--since after a zero --until is refused", func(t *testing.T) {
		pairs := []string{"since", "2026-08-10T09:00:00Z", "until", zero}
		out, err := cstReportRaw(t, append([]string{"json", "true"}, pairs...)...)
		cstAssertEnvelope(t, out, err, "since after a zero until")
		if _, terr := cstReportRaw(t, pairs...); terr == nil {
			t.Error("the table accepts --since after a zero --until, want a non-zero exit")
		}
	})
}

// TestReportInstantsAreComparedAsGiven: a step's close is a millisecond stamp, and an instant the
// caller gives with finer precision is compared as given, so [since, until) holds for every value:
// a close at T is inside --until T+0.5ms and outside --since T+0.5ms, a --since after --until by
// less than a millisecond is refused, and the echo is the instant that was applied.
func TestReportInstantsAreComparedAsGiven(t *testing.T) {
	cstFoldFixture(t)
	const key = "a-1|s1|step"
	const half = "2026-08-10T09:05:00.0005Z" // a-1's s1 closed at 09:05:00.000
	if _, ok := cstRowMap(t, cstReportJSON(t))[key]; !ok {
		t.Fatalf("fixture: no row %s", key)
	}

	p := cstReportJSON(t, "until", half)
	if _, ok := cstRowMap(t, p)[key]; !ok {
		t.Errorf("--until %s leaves out %s, which closed at 09:05:00.000, inside the range", half, key)
	}
	if got := cstMap(t, cstField(t, p, "filters", "report"), "filters")["until"]; got != half {
		t.Errorf("filters.until = %v, want %q (the applied value)", got, half)
	}
	p = cstReportJSON(t, "since", half)
	if _, ok := cstRowMap(t, p)[key]; ok {
		t.Errorf("--since %s keeps %s, which closed at 09:05:00.000, before the range", half, key)
	}
	if got := cstMap(t, cstField(t, p, "filters", "report"), "filters")["since"]; got != half {
		t.Errorf("filters.since = %v, want %q (the applied value)", got, half)
	}

	pairs := []string{"since", "2026-08-10T09:05:00.0007Z", "until", "2026-08-10T09:05:00.0003Z"}
	out, err := cstReportRaw(t, append([]string{"json", "true"}, pairs...)...)
	cstAssertEnvelope(t, out, err, "since after until by less than a millisecond")
}
