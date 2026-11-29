//go:build !integration

package cmd

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/telemetry"
)

// tblTotalsLines is the table's totals block, one entry per "total ..." line under "Totals".
func tblTotalsLines(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "Totals" {
			continue
		}
		var block []string
		for _, x := range lines[i+1:] {
			if !strings.HasPrefix(x, "total") {
				break
			}
			block = append(block, x)
		}
		return block
	}
	t.Fatalf("no Totals block in the table:\n%s", out)
	return nil
}

// tblWantTotals renders the JSON's breakdowns in the table's totals form (RL-105): the table's
// totals and the JSON's are one fold, so each JSON entry is one line with the same figures.
func tblWantTotals(t *testing.T, p map[string]any) []string {
	t.Helper()
	bd := cstMap(t, cstField(t, p, "breakdowns", "report"), "breakdowns")
	var out []string
	for _, fam := range []struct{ family, dim, key string }{
		{"by_agent", "agent", "agent"}, {"by_model", "model", "reported_model"}, {"by_run", "run", "instance_id"},
	} {
		for i, e := range cstObjects(t, cstField(t, bd, fam.family, "breakdowns"), fam.family) {
			what := fmt.Sprintf("%s[%d]", fam.family, i)
			usd := "no rate"
			switch v := cstField(t, e, "usd", what); {
			case v != nil:
				usd = "$" + cstStr(t, v, what+".usd")
			case cstStr(t, cstField(t, e, "rate_state", what), what+".rate_state") == "partial":
				usd = "partial"
			}
			fig := cstFigJSON(t, e, what)
			out = append(out, fmt.Sprintf("total %s %s in=%d out=%d cache_read=%d cache_write=%d usd=%s",
				fam.dim, cstStr(t, cstField(t, e, fam.key, what), what+"."+fam.key),
				fig.In, fig.Out, fig.CacheRead, fig.CacheWrite, usd))
		}
	}
	return out
}

// TestTableShowsTotalsWhenOnlyRunLinesMatch: a read whose matches are all run lines (a run-line
// --step, or a time window holding only line closes) has a priced total on --json, so the table
// prints its totals block with the same figures, never the cold-start sentence that tells the
// operator to switch telemetry on. That sentence stays for a read that matched nothing.
func TestTableShowsTotalsWhenOnlyRunLinesMatch(t *testing.T) {
	cstFoldFixture(t)
	const coldStart = "No step records yet"
	for _, tc := range []struct {
		name  string
		pairs []string
	}{
		{"--step between_steps", []string{"step", "between_steps"}},
		{"--step before_first_step", []string{"step", "before_first_step"}},
		{"--step after_last_step", []string{"step", "after_last_step"}},
		// a-1's before_first_step line closes at 1m; no row closes inside the window.
		{"a window holding only a line close", []string{"since", costfxStamp(cstAt(30 * time.Second)), "until", costfxStamp(cstAt(90 * time.Second))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := cstReportJSON(t, tc.pairs...)
			if n := len(cstRows(t, p)); n != 0 {
				t.Fatalf("fixture: %d rows match, want none (the case is run lines only)", n)
			}
			if n := len(cstArr(t, cstField(t, p, "run_lines", "report"), "run_lines")); n == 0 {
				t.Fatalf("fixture: no run line matches")
			}
			want := tblWantTotals(t, p)
			if len(want) == 0 {
				t.Fatalf("fixture: the JSON has no breakdown entry to compare")
			}
			out := costFilterTable(t, tc.pairs...)
			if strings.Contains(out, coldStart) {
				t.Errorf("the table prints the cold-start sentence while the JSON has %d run lines and a total:\n%s",
					len(cstArr(t, p["run_lines"], "run_lines")), out)
			}
			got := tblTotalsLines(t, out)
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("table totals differ from the JSON's (RL-105):\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	t.Run("a filter that matches nothing keeps the cold-start sentence", func(t *testing.T) {
		out := costFilterTable(t, "instance", "no-such-run")
		if !strings.Contains(out, coldStart) {
			t.Errorf("a read that matched nothing does not print %q:\n%s", coldStart, out)
		}
	})
}

// TestTableRowWithoutFigurePrintsDashes: a row whose cost has no figure prints "-" in every figure
// column, never a zero, so an absent figure is never read as a measured nothing.
func TestTableRowWithoutFigurePrintsDashes(t *testing.T) {
	rp := &costReport{pricer: newCostPricer()}
	var row telemetryReportRow
	rp.decorateTableRow(&row, &costFoldRow{}, costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonTranscriptExpired))
	for name, v := range map[string]string{"IN": row.in, "OUT": row.out, "CACHE_READ": row.cacheRead,
		"CACHE_WRITE": row.cacheWrite, "USD": row.usd} {
		if v != "-" {
			t.Errorf("a row with no figure prints %s=%q, want \"-\"", name, v)
		}
	}

	// End to end: the legacy step of the fold fixture is before_upgrade with no figure.
	cstFoldFixture(t)
	out := costFilterTable(t, "instance", "L-1")
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) == 0 || f[0] != "beta" || !strings.Contains(l, "before_upgrade") {
			continue
		}
		last := f[len(f)-5:]
		for i, v := range last {
			if v != "-" {
				t.Errorf("the pre-upgrade row's figure column %d prints %q, want \"-\": %q", i, v, l)
			}
		}
		return
	}
	t.Fatalf("no before_upgrade row for L-1 in:\n%s", out)
}
