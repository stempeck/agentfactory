//go:build !integration

package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// TestReportExportDoesNotSpendTheReadBound: `report --export` drains the backlog before it reads,
// and the drain is unbounded by design. The report's self-bound covers the read trigger and the
// fold, so a backend slower than the whole bound still leaves the table every row the store holds,
// never the cold-start sentence or a read that did not finish.
func TestReportExportDoesNotSpendTheReadBound(t *testing.T) {
	w := cstFoldFixture(t)
	writeTelemetryJSON(t, w.f.Root, `{"endpoint":"http://127.0.0.1:5080"}`)
	const bound = 300 * time.Millisecond
	origExport, origBound := telemetry.Export, reportSelfBound
	t.Cleanup(func() { telemetry.Export, reportSelfBound = origExport, origBound })
	reportSelfBound = bound
	calls := 0
	telemetry.Export = func(config.TelemetryConfig, []byte) error {
		calls++
		if calls == 1 {
			time.Sleep(bound + 200*time.Millisecond)
		}
		return nil
	}

	out := costFilterTable(t, "export", "true")
	if calls == 0 {
		t.Fatal("fixture: --export sent nothing to the backend, so the slow sink proves nothing")
	}
	for _, bad := range []string{"No step records yet", "The read did not finish"} {
		if strings.Contains(out, bad) {
			t.Errorf("after an export slower than the %v bound the table says %q over a store with rows:\n%s", bound, bad, out)
		}
	}
	if !strings.Contains(out, "Totals") {
		t.Errorf("after a slow export the table has no Totals block:\n%s", out)
	}
}
