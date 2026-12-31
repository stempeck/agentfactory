package cmd

import (
	"context"
	"fmt"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// readDecisionLedger is the unarchived ledger: the store lists only records still open, and a decided
// decision's root stays open until the sweep archives it, so settled and delivered decisions are in it.
// settle and an intake round both read it here, so their exclusion inputs cannot differ.
func readDecisionLedger(ctx context.Context, store decisionRecordStore) ([]issuestore.Issue, []decision.Decision, error) {
	byLabel := func(label string) issuestore.Filter {
		return issuestore.Filter{Assignee: decision.Assignee, Labels: []string{label}}
	}
	roots, err := store.List(ctx, byLabel(decision.LabelDecision))
	if err != nil {
		return nil, nil, fmt.Errorf("listing decision records: %w", err)
	}
	events, err := store.List(ctx, byLabel(decision.LabelEvent))
	if err != nil {
		return nil, nil, fmt.Errorf("listing decision events: %w", err)
	}
	byParent := map[string][]issuestore.Issue{}
	for _, ev := range events {
		byParent[ev.Parent] = append(byParent[ev.Parent], ev)
	}
	var kept []issuestore.Issue
	var ledger []decision.Decision
	for _, root := range roots {
		if !isDecisionRoot(root) {
			continue
		}
		d, err := decision.Fold(root, byParent[root.ID])
		if err != nil {
			return nil, nil, err
		}
		kept, ledger = append(kept, root), append(ledger, d)
	}
	return kept, ledger, nil
}

// decisionLink is the effective link the fold derives (stored, then the src:review: label, then a
// settlement's asked); decisionStoredLink is only what a root or a located event wrote.
func decisionLink(d decision.Decision) int64 {
	if d.PR == nil {
		return 0
	}
	return d.PR.Comment
}

func decisionStoredLink(d decision.Decision) int64 {
	if d.StoredPR == nil {
		return 0
	}
	return d.StoredPR.Comment
}

// decisionReviewFacts are the ledger facts decision self needs on pull request pr. owners is wider
// than linked because a settled decision still owns its thread.
type decisionReviewFacts struct {
	refs        []string
	linked      map[int64]bool
	owners      map[int64]string  // link → decision id, every other review decision on pr, any status
	deliveredBy map[string]string // comment fragment of each delivery ref → the decision that recorded it
}

func decisionReviewInputs(ledger []decision.Decision, self string, pr int) decisionReviewFacts {
	f := decisionReviewFacts{
		refs:        decision.LedgerDeliveryRefs(ledger),
		linked:      decision.LedgerLinks(ledger, self),
		owners:      map[int64]string{},
		deliveredBy: map[string]string{},
	}
	for _, d := range ledger {
		for _, e := range d.Thread {
			if p, ok := e.Payload.(decision.DeliveryEvent); ok && p.Ref != "" {
				f.deliveredBy[decision.CommentFragment(p.Ref)] = d.ID
			}
		}
		if d.ID == self || d.Kind != decision.KindReview || d.PR == nil || d.PR.Num != pr || decisionLink(d) == 0 {
			continue
		}
		f.owners[decisionLink(d)] = d.ID
	}
	return f
}
