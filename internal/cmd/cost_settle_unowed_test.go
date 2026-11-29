//go:build !integration

package cmd

import (
	"strings"
	"testing"
	"time"
)

var overlappingWindowsSettledAt = setlAt(15*time.Minute + costForceHorizon + time.Minute)

func overlappingWindowsRun(t *testing.T, legacy bool) *costfxFactory {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	r := f.run("alpha", "inst-old")
	r.Legacy = legacy
	r.instanceStart(costfxT0)
	r.sessionStart(costfxT0.Add(time.Second), "s1")
	r.stepStart(setlAt(10*time.Second), "st-1", 1, "s1")
	r.stepStart(setlAt(5*time.Minute), "st-2", 2, "s1")
	r.stepEnd(setlAt(10*time.Minute), "st-1", 1, "s1")
	r.stepEnd(setlAt(15*time.Minute), "st-2", 2, "s1")
	f.pane("alpha", "s1", setlAt(15*time.Minute+30*time.Second),
		costfxPrompt(setlAt(11*time.Second), "go"),
		discAsst("m-1", setlAt(time.Minute), "end_turn", discU(1)),
		discAsst("m-2", setlAt(6*time.Minute), "end_turn", discU(2)),
		costfxHostEnd())
	return f
}

func settleWarnsPending(res costSettleResult) bool {
	for _, w := range res.Warnings {
		if strings.Contains(w, "inst-old") && strings.Contains(w, "pending") {
			return true
		}
	}
	return false
}

// A run recorded before cost rules existed owes no scope, so nothing about it can stay pending.
func TestSettleUnowedRunWithInconsistentWindowsDoesNotWarnPending(t *testing.T) {
	f := overlappingWindowsRun(t, true)
	p, err := settleAgentScopesInMemory(f.Root, "alpha", overlappingWindowsSettledAt, time.Now().Add(time.Minute), time.Time{}, time.Time{}, "inst-old")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, mr := range p.mem.requests {
		ids[mr.req.ID] = true
	}
	if !ids["m-1"] || !ids["m-2"] {
		t.Errorf("the --requests rows of the run lost its requests: %v", ids)
	}
	if res := f.settle("alpha", overlappingWindowsSettledAt); settleWarnsPending(res) {
		t.Errorf("a run owing no scope is reported pending: %q", res.Warnings)
	}
}

func TestSettleOwedRunWithInconsistentWindowsStillWarnsPending(t *testing.T) {
	f := overlappingWindowsRun(t, false)
	if res := f.settle("alpha", overlappingWindowsSettledAt); !settleWarnsPending(res) {
		t.Errorf("an owed run whose windows cannot be placed is not reported pending: %q", res.Warnings)
	}
}
