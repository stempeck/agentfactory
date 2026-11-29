package cmd

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// TestRederiveOverUnreadableDigestDegrades: a stored digest that does not decode is unreadable to a
// decision whether the loader reads the file as it is or re-derives the formula first because it is
// flagged stale or holds a dead writer's marker. Band and compare count it and answer degraded in
// every case; the re-derive merges the records over nothing, which must not read as an ok answer.
func TestRederiveOverUnreadableDigestDegrades(t *testing.T) {
	for _, tc := range []struct {
		name string
		arm  func(t *testing.T, root string)
	}{
		{"read as it is", func(*testing.T, string) {}},
		{"flagged stale", func(t *testing.T, root string) { dfrFlagStale(t, root, compareTestFormula) }},
		{"a dead writer's marker", func(t *testing.T, root string) {
			dfrWriteMarker(t, root, compareTestFormula, 99999999, time.Now())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := dfrStaleCompareFixture(t)
			path := telemetry.LearnedDigestPath(config.TelemetryDir(root), compareTestFormula)
			if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
				t.Fatalf("corrupt digest: %v", err)
			}
			tc.arm(t, root)
			before := dfrStat(t, path)

			if s := dfrString(dfrDecodeMap(t, dfrBandOut(t)), "state"); s != telemetryStateDegraded {
				t.Errorf("band over an undecodable digest reads %q, want %q", s, telemetryStateDegraded)
			}
			cmp := dfrDecodeMap(t, dfrCompareOut(t, compareTestFormula, compareIDs("b", 5), compareIDs("a", 5)))
			if s := dfrString(cmp, "state"); s != telemetryStateDegraded {
				t.Errorf("compare over its formula's undecodable digest reads %q, want %q (error %q)", s, telemetryStateDegraded, dfrString(cmp, "error"))
			}
			if after := dfrStat(t, path); after != before {
				t.Error("a read path replaced the undecodable digest; band and compare save nothing")
			}
		})
	}

	t.Run("a saving loader replaces the file and still says it was unreadable", func(t *testing.T) {
		root, key := dfrStaleCompareFixture(t)
		path := telemetry.LearnedDigestPath(config.TelemetryDir(root), compareTestFormula)
		if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
			t.Fatalf("corrupt digest: %v", err)
		}
		dfrFlagStale(t, root, compareTestFormula)
		ctx := withVerbTelemetry(context.Background(), verbTelemetry{verb: "done", agent: compareTestAgent, start: time.Now(), enabled: true})
		if _, err := loadDigestFresh(ctx, root, compareTestFormula); !errors.Is(err, errDigestUndecodable) {
			t.Errorf("a saving loader over an undecodable digest answered err = %v, want errDigestUndecodable", err)
		}
		if _, ok := dfrDigest(t, root, compareTestFormula).Lookup(key); !ok {
			t.Error("the saving loader did not replace the undecodable digest with the re-derived one")
		}
		if _, err := os.Stat(digestStalePath(root, compareTestFormula)); !os.IsNotExist(err) {
			t.Errorf("a saving loader whose save succeeded left .stale; stat err = %v", err)
		}
	})
}
