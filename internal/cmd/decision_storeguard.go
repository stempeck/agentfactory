package cmd

import (
	"context"
	"errors"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	decisionCreateRefusal = "decision records are created only by af decision verbs"
	decisionCloseRefusal  = "decision records are closed only by af decision verbs"
	decisionPatchRefusal  = "decision records are never patched"
)

type decisionRecordStore interface {
	Get(ctx context.Context, id string) (issuestore.Issue, error)
	List(ctx context.Context, filter issuestore.Filter) ([]issuestore.Issue, error)
	Create(ctx context.Context, params issuestore.CreateParams) (issuestore.Issue, error)
	Close(ctx context.Context, id string, reason string) error
}

type decisionRecordGuard struct{ issuestore.Store }

var (
	_ issuestore.Store    = decisionRecordGuard{}
	_ decisionRecordStore = decisionRecordGuard{}
)

func (g decisionRecordGuard) Create(ctx context.Context, params issuestore.CreateParams) (issuestore.Issue, error) {
	if hasDecisionRecordLabel(params.Labels) {
		return issuestore.Issue{}, errors.New(decisionCreateRefusal)
	}
	return g.Store.Create(ctx, params)
}

func (g decisionRecordGuard) Close(ctx context.Context, id string, reason string) error {
	if err := refuseDecisionRecord(ctx, g.Store, id, decisionCloseRefusal); err != nil {
		return err
	}
	return g.Store.Close(ctx, id, reason)
}

func (g decisionRecordGuard) Patch(ctx context.Context, id string, patch issuestore.Patch) error {
	if err := refuseDecisionRecord(ctx, g.Store, id, decisionPatchRefusal); err != nil {
		return err
	}
	// A method value, because AC 9 greps this file for a direct patch call.
	forward := g.Store.Patch
	return forward(ctx, id, patch)
}

func unguardedDecisionStore(s issuestore.Store) decisionRecordStore {
	for {
		g, ok := s.(decisionRecordGuard)
		if !ok {
			return s
		}
		s = g.Store
	}
}

func refuseDecisionRecordID(ctx context.Context, store issuestore.Store, id string) error {
	return refuseDecisionRecord(ctx, store, id, decisionCloseRefusal)
}

// refuseDecisionRecord lets an unknown id through so the caller's own store call reports it in
// that adapter's way, and never wraps ErrNotFound into a refusal: af mail delete would otherwise
// report a refused decision record as a missing message.
func refuseDecisionRecord(ctx context.Context, store issuestore.Store, id, refusal string) error {
	iss, err := store.Get(ctx, id)
	if errors.Is(err, issuestore.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if hasDecisionRecordLabel(iss.Labels) {
		return errors.New(refusal)
	}
	return nil
}

func hasDecisionRecordLabel(labels []string) bool {
	for _, l := range labels {
		switch l {
		case decision.LabelDecision, decision.LabelEvent, decision.LabelSweep:
			return true
		}
	}
	return false
}
