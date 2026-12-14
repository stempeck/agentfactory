package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
)

// ============================================================================
// PR #473 unresolved-review-thread regression tests (issue #461 follow-up).
//   BODY-1: the TERMINAL pr-artifact gate must be dual-source-aware (phaseConsumesPR),
//           not the order-dependent first-match m.Source.
//   BODY-2: resling() must stall immediately on a gate↔sling resolve race, mirroring
//           advance(), instead of burning the attempt ceiling.
// Same harness conventions as dispatch_phase3_test.go / dispatch_source_aware_resolution_test.go:
// package-var seams, no t.Parallel (package globals), no live gh/tmux/sling. Each
// fails on the PR-head by VALUE (not a compile error) when only dispatch.go is reverted.
// ============================================================================

// BODY-1 KEYSTONE: a terminal DUAL-SOURCE phase of an ISSUE-started workflow must reach the
// PR gate. pr-iterate is dual-source with source:issue listed BEFORE source:pr (mirrors
// dispatch.json), so phaseMapping's first match is source:issue and m.Source=="issue". With a
// complete instance and a CLOSED linked PR, only a gate keyed on phaseConsumesPR(mappings, phase)
// stalls; the order-dependent m.Source guard would skip it and return phaseAdvance.
func TestEvaluatePhase_TerminalDualSourceIssueStarted_GatesOnPRState(t *testing.T) {
	store := installMemStore(t)
	cfg := featureWorkflowDualSourceFullCfg() // pr-iterate terminal, source:issue BEFORE source:pr
	wf := &cfg.Workflows[0]

	complete := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
	stubLinkedPRs(t, []int{42})
	stubItemState(t, "CLOSED")

	if _, ok := phaseMapping(cfg.Mappings, "pr-iterate"); !ok {
		t.Fatal("pr-iterate mapping missing from featureWorkflowDualSourceFullCfg")
	}
	outcome, reason := evaluatePhase(context.Background(), store, "owner/repo", terminalIssueItem(), "issue",
		terminalIterateRecord(complete.ID), cfg.Mappings, wf, "pr-iterate", nil, nil)

	if outcome != phaseStall {
		t.Fatalf("evaluatePhase(terminal dual-source pr-iterate, issue-started, PR CLOSED) = %v, "+
			"want phaseStall — the terminal gate must fire via phaseConsumesPR, not the order-dependent m.Source", outcome)
	}
	if want := `terminal pr phase "pr-iterate": linked PR #42 is closed without merging`; reason != want {
		t.Errorf("stall reason = %q, want %q", reason, want)
	}
}

// BODY-1 companion positive: the same terminal advances while the linked PR is open for the
// operator's review, approved or not and green or not (#755 D1).
func TestEvaluatePhase_TerminalDualSourceIssueStarted_AdvancesWhenPROpen(t *testing.T) {
	store := installMemStore(t)
	cfg := featureWorkflowDualSourceFullCfg()
	wf := &cfg.Workflows[0]

	complete := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
	stubLinkedPRs(t, []int{42})
	var asked []string
	stubItemStates(t, func(repo string, number int, source string) (string, error) {
		asked = append(asked, fmt.Sprintf("%s#%d/%s", repo, number, source))
		return "OPEN", nil
	})

	outcome, _ := evaluatePhase(context.Background(), store, "owner/repo", terminalIssueItem(), "issue",
		terminalIterateRecord(complete.ID), cfg.Mappings, wf, "pr-iterate", nil, nil)

	if outcome != phaseAdvance {
		t.Fatalf("evaluatePhase(terminal dual-source pr-iterate, issue-started, PR OPEN) = %v, want phaseAdvance", outcome)
	}
	if !equalStrs(asked, []string{"owner/repo#42/pr"}) {
		t.Errorf("ghItemState calls = %v, want the linked PR's state read once as a pr: [owner/repo#42/pr]", asked)
	}
}

// #755 D1 per-state table for a PR-consuming terminal phase: OPEN and MERGED complete, CLOSED and
// any unknown state stall with a reason, and a gh error retries with a reason naming the error.
func TestEvaluatePhase_TerminalPRStateTable(t *testing.T) {
	cases := []struct {
		name       string
		state      string
		err        error
		want       phaseOutcome
		wantReason string
	}{
		{"open_unapproved_red_completes", "OPEN", nil, phaseAdvance, ""},
		{"merged_completes", "MERGED", nil, phaseAdvance, ""},
		{"closed_stalls", "CLOSED", nil, phaseStall, `terminal pr phase "pr-iterate": linked PR #42 is closed without merging`},
		{"unknown_state_stalls", "DRAFTISH", nil, phaseStall, `terminal pr phase "pr-iterate": linked PR #42 has unknown state "DRAFTISH"`},
		{"gh_error_retries", "", errors.New("HTTP 502"), phaseRetry, "HTTP 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := installMemStore(t)
			cfg := featureWorkflowDualSourceFullCfg()
			complete := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
			stubLinkedPRs(t, []int{42})
			stubItemStates(t, func(string, int, string) (string, error) { return tc.state, tc.err })

			outcome, reason := evaluatePhase(context.Background(), store, "owner/repo", terminalIssueItem(), "issue",
				terminalIterateRecord(complete.ID), cfg.Mappings, &cfg.Workflows[0], "pr-iterate", nil, nil)

			if outcome != tc.want {
				t.Errorf("outcome = %v, want %v", outcome, tc.want)
			}
			if tc.err != nil {
				if !strings.Contains(reason, tc.wantReason) {
					t.Errorf("retry reason = %q, want it to name the gh error %q", reason, tc.wantReason)
				}
			} else if reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", reason, tc.wantReason)
			}
		})
	}
}

func terminalIssueItem() ghItem {
	return ghItem{Number: 7, URL: "https://github.com/owner/repo/issues/7",
		Labels: labels("agentic", "feature-workflow", "pr-iterate")}
}

func terminalIterateRecord(instanceID string) dispatchEntry {
	return dispatchEntry{
		Agent: "iterate", Workflow: "feature-workflow", Phase: "pr-iterate",
		PhaseInstanceID: instanceID, PhaseDispatchedAt: time.Now().Add(-time.Hour),
	}
}

// BODY-2 KEYSTONE (must FAIL on head): a gate↔sling resolve race in the RESLING path
// (current phase PR-consuming + issue-sourced, instance NOT complete, linked-PR count
// now 0) must route to an immediate detectable stall — NOT burn the attempt ceiling.
// advance() already does this (TestWorkflow_IssueStarted_PRCountRace_Stalls); resling()
// must too. On head resling's error block logs "dispatch failed" and increments Attempts.
func TestResling_ResolvePhaseInputRace_StallsImmediately_DoesNotBurnAttempt(t *testing.T) {
	fake, store := setupHermeticSessions(t)
	cfg := featureWorkflowDualSourceCfg() // pr-review dual-source ⇒ phaseConsumesPR("pr-review")==true
	wf := &cfg.Workflows[0]

	open := seedOpenEpic(t, store) // NOT complete ⇒ evaluatePhase ⇒ phaseIncomplete ⇒ resling
	stubLinkedPRs(t, []int{})      // 0 linked PRs ⇒ resolvePhaseInputURL ⇒ errResolvePhaseInput

	const key = "owner/repo#7"
	state := dispatchState{Dispatched: map[string]dispatchEntry{
		key: {
			Agent: "review", Workflow: "feature-workflow", Phase: "pr-review",
			PhaseInstanceID: open.ID, PhaseDispatchedAt: time.Now().Add(-100 * time.Hour), Attempts: 0,
		},
	}}
	item := ghItem{Number: 7, URL: "https://github.com/owner/repo/issues/7",
		Labels: labels("agentic", "feature-workflow", "pr-review")}

	cmd, _, errBuf := phase3Cmd()
	stats := &dispatchCycleStats{start: time.Now()}
	handleWorkflowItem(cmd, t.TempDir(), fake, &state, stats, cfg, "owner/repo", item, "issue", wf)

	if !strings.Contains(errBuf.String(), "stall") {
		t.Errorf("stderr = %q, want a distinctly-named 'stall' — resling's errResolvePhaseInput must route "+
			"through w.stall (like advance()), not the 'dispatch failed' attempt-burning path", errBuf.String())
	}
	// The resolve race is not a real attempt: it must NOT be counted toward the ceiling.
	// (Mirroring advance(), the stall arm leaves the record deleted; tolerate either absent
	// or present-but-not-incremented.)
	if e, ok := state.Dispatched[key]; ok && e.Attempts >= 1 {
		t.Errorf("Attempts after a resolve-race re-sling = %d, want it NOT burned toward the maxWorkflowAttempts ceiling "+
			"(an immediate stall, like advance()'s path)", e.Attempts)
	}
}

// ============================================================================
// #817 K7: an issue→pr handoff whose phase closed inside a remote-only on-interval with zero
// linked PRs finishes the workflow on its branch; every other combination keeps today's outcome.
// The instance's UpdatedAt is pinned through the memstore clock, because Close stamps it.
// ============================================================================

var rdpClosedAt = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func rdpHandoffReason(count int) string {
	return fmt.Sprintf("issue→pr handoff at phase %q resolved %d linked PRs (want exactly 1)", "soldesign-engineer", count)
}

// rdpHandoffOutcome evaluates the soldesign-engineer → pr-review handoff of an issue-started
// workflow whose soldesign-engineer instance completed at closedAt.
func rdpHandoffOutcome(t *testing.T, closedAt time.Time, prs []int, intervals []remoteonlyInterval) (phaseOutcome, string) {
	t.Helper()
	store := installMemStore(t)
	store.SetClock(func() time.Time { return closedAt })
	epic := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
	if !epic.UpdatedAt.Equal(closedAt) {
		t.Fatalf("fixture: instance UpdatedAt = %v, want the pinned close time %v", epic.UpdatedAt, closedAt)
	}
	stubLinkedPRs(t, prs)
	cfg := featureWorkflowDualSourceFullCfg()
	entry := dispatchEntry{
		Agent: "eng", Workflow: "feature-workflow", Phase: "soldesign-engineer",
		PhaseInstanceID: epic.ID, PhaseDispatchedAt: closedAt.Add(-2 * time.Hour),
	}
	return evaluatePhase(context.Background(), store, "owner/repo", issueItem("soldesign-engineer"), "issue",
		entry, cfg.Mappings, &cfg.Workflows[0], "soldesign-engineer", intervals, nil)
}

func rdpCovering() []remoteonlyInterval {
	return []remoteonlyInterval{{Start: rdpClosedAt.Add(-time.Hour), End: rdpClosedAt.Add(time.Hour)}}
}

func TestEvaluatePhase_RemoteonlyZeroLinkedOutsideIntervalStalls(t *testing.T) {
	T := rdpClosedAt
	cases := []struct {
		name      string
		closedAt  time.Time
		intervals []remoteonlyInterval
	}{
		{"no_interval", T, nil},
		{"interval_ended_before_the_close", T, []remoteonlyInterval{{Start: T.Add(-3 * time.Hour), End: T.Add(-2 * time.Hour)}}},
		{"interval_started_after_the_close", T, []remoteonlyInterval{{Start: T.Add(time.Hour), End: T.Add(2 * time.Hour)}}},
		{"interval_ends_one_ns_before_the_close", T, []remoteonlyInterval{{Start: T.Add(-time.Hour), End: T.Add(-time.Nanosecond)}}},
		{"interval_starts_one_ns_after_the_close", T, []remoteonlyInterval{{Start: T.Add(time.Nanosecond), End: T.Add(time.Hour)}}},
		// D27: a zero close time is no close time, even under the no-lower-edge fallback interval.
		{"zero_close_time_under_the_fallback_interval", time.Time{}, []remoteonlyInterval{{Start: time.Time{}, End: T}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, reason := rdpHandoffOutcome(t, tc.closedAt, []int{}, tc.intervals)
			if outcome != phaseStall {
				t.Fatalf("outcome = %v, want phaseStall (%v): zero linked PRs outside every on-interval stalls as today", outcome, phaseStall)
			}
			if want := rdpHandoffReason(0); reason != want {
				t.Errorf("reason = %q, want today's text %q", reason, want)
			}
		})
	}
}

func TestEvaluatePhase_RemoteonlyZeroLinkedInsideIntervalBranchDelivered(t *testing.T) {
	T := rdpClosedAt
	cases := []struct {
		name      string
		intervals []remoteonlyInterval
	}{
		{"interval_spans_the_close", rdpCovering()},
		{"fallback_interval_with_no_lower_edge", []remoteonlyInterval{{Start: time.Time{}, End: T.Add(time.Minute)}}},
		{"interval_starts_exactly_at_the_close", []remoteonlyInterval{{Start: T, End: T.Add(time.Hour)}}},
		{"interval_ends_exactly_at_the_close", []remoteonlyInterval{{Start: T.Add(-time.Hour), End: T}}},
		{"second_of_two_intervals_covers", []remoteonlyInterval{
			{Start: T.Add(-5 * time.Hour), End: T.Add(-4 * time.Hour)},
			{Start: T.Add(-time.Hour), End: T.Add(time.Hour)},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, reason := rdpHandoffOutcome(t, T, []int{}, tc.intervals)
			if outcome != phaseBranchDelivered {
				t.Fatalf("outcome = %v, want phaseBranchDelivered (%v): the phase closed inside an on-interval with zero linked PRs",
					outcome, phaseBranchDelivered)
			}
			if reason != "" {
				t.Errorf("reason = %q, want \"\" (D28: the finish carries no reason)", reason)
			}
		})
	}

	// DD K7 case table: a covering interval changes nothing off the non-terminal handoff branch.
	t.Run("terminal_pr_phase_still_stalls", func(t *testing.T) {
		store := installMemStore(t)
		store.SetClock(func() time.Time { return T })
		cfg := featureWorkflowDualSourceFullCfg()
		epic := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
		stubLinkedPRs(t, []int{})
		outcome, reason := evaluatePhase(context.Background(), store, "owner/repo", terminalIssueItem(), "issue",
			terminalIterateRecord(epic.ID), cfg.Mappings, &cfg.Workflows[0], "pr-iterate", rdpCovering(), nil)
		if outcome != phaseStall {
			t.Fatalf("outcome = %v, want phaseStall: a last phase that consumes a PR stalls on zero linked as today", outcome)
		}
		if want := `terminal pr phase "pr-iterate" resolved 0 linked PRs (want exactly 1)`; reason != want {
			t.Errorf("reason = %q, want %q", reason, want)
		}
	})
	t.Run("latch_path_still_advances", func(t *testing.T) {
		store := installMemStore(t)
		store.SetClock(func() time.Time { return T })
		cfg := featureWorkflowDualSourceFullCfg()
		seedClosedEpicFor(t, store, config.CloseReasonFormulaComplete, "eng")
		stubLinkedPRs(t, []int{})
		entry := dispatchEntry{Agent: "eng", Workflow: "feature-workflow", Phase: "soldesign-engineer",
			PhaseDispatchedAt: T.Add(-time.Hour)}
		outcome, reason := evaluatePhase(context.Background(), store, "owner/repo", issueItem("soldesign-engineer"), "issue",
			entry, cfg.Mappings, &cfg.Workflows[0], "soldesign-engineer", rdpCovering(), nil)
		if outcome != phaseAdvance || reason != "" {
			t.Fatalf("outcome = %v (reason %q), want phaseAdvance with no reason: the latch path has no close time to test", outcome, reason)
		}
	})
	t.Run("gh_error_still_retries", func(t *testing.T) {
		store := installMemStore(t)
		store.SetClock(func() time.Time { return T })
		cfg := featureWorkflowDualSourceFullCfg()
		epic := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
		stubLinkedPRsFunc(t, func(int) ([]int, error) { return nil, errors.New("HTTP 502") })
		entry := dispatchEntry{Agent: "eng", Workflow: "feature-workflow", Phase: "soldesign-engineer",
			PhaseInstanceID: epic.ID, PhaseDispatchedAt: T.Add(-time.Hour)}
		outcome, reason := evaluatePhase(context.Background(), store, "owner/repo", issueItem("soldesign-engineer"), "issue",
			entry, cfg.Mappings, &cfg.Workflows[0], "soldesign-engineer", rdpCovering(), nil)
		if outcome != phaseRetry {
			t.Fatalf("outcome = %v, want phaseRetry: a transient gh error proves nothing", outcome)
		}
		if want := "resolving linked PRs for the handoff: HTTP 502"; reason != want {
			t.Errorf("reason = %q, want %q", reason, want)
		}
	})
}

func TestEvaluatePhase_RemoteonlyTwoLinkedStallInBoth(t *testing.T) {
	for _, tc := range []struct {
		name      string
		intervals []remoteonlyInterval
	}{{"no_interval", nil}, {"covering_interval", rdpCovering()}} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, reason := rdpHandoffOutcome(t, rdpClosedAt, []int{41, 42}, tc.intervals)
			if outcome != phaseStall {
				t.Fatalf("outcome = %v, want phaseStall: more than one linked PR stalls whatever the mode", outcome)
			}
			if want := rdpHandoffReason(2); reason != want {
				t.Errorf("reason = %q, want %q", reason, want)
			}
		})
	}
}

func TestEvaluatePhase_RemoteonlyOneLinkedAdvancesInBoth(t *testing.T) {
	for _, tc := range []struct {
		name      string
		intervals []remoteonlyInterval
	}{{"no_interval", nil}, {"covering_interval", rdpCovering()}} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, reason := rdpHandoffOutcome(t, rdpClosedAt, []int{42}, tc.intervals)
			if outcome != phaseAdvance || reason != "" {
				t.Fatalf("outcome = %v (reason %q), want phaseAdvance with no reason: exactly one linked PR is handed on whatever the mode",
					outcome, reason)
			}
		})
	}
}

func TestEvaluatePhase_RemoteonlyPRSourcedItemUnchanged(t *testing.T) {
	var reasons []string
	for _, tc := range []struct {
		name      string
		intervals []remoteonlyInterval
	}{{"no_interval", nil}, {"covering_interval", rdpCovering()}} {
		t.Run(tc.name, func(t *testing.T) {
			store := installMemStore(t)
			store.SetClock(func() time.Time { return rdpClosedAt })
			cfg := crossSourceCfg()
			epic := seedClosedEpic(t, store, config.CloseReasonFormulaComplete)
			stubLinkedPRsFunc(t, func(int) ([]int, error) {
				t.Error("ghLinkedPRs called for a PR-sourced item: the tracking item is itself the pull request")
				return nil, nil
			})
			item := ghItem{Number: 7, URL: "https://github.com/owner/repo/pull/7",
				Labels: labels("agentic", "feature-workflow", "pr-review")}
			entry := dispatchEntry{Agent: "review", Workflow: "feature-workflow", Phase: "pr-review",
				PhaseInstanceID: epic.ID, PhaseDispatchedAt: rdpClosedAt.Add(-time.Hour)}
			outcome, reason := evaluatePhase(context.Background(), store, "owner/repo", item, "pr",
				entry, cfg.Mappings, &cfg.Workflows[0], "pr-review", tc.intervals, nil)
			if outcome != phaseAdvance {
				t.Fatalf("outcome = %v, want phaseAdvance: review, iterate and merge run on a PR-sourced item", outcome)
			}
			reasons = append(reasons, reason)
		})
	}
	if len(reasons) != 2 || reasons[0] != reasons[1] {
		t.Errorf("reasons = %q, want one identical reason with and without an interval", reasons)
	}
}
