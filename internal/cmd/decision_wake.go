package cmd

import (
	"context"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/mail"
)

const decisionWakeType = "decision-wake"

const decisionWakeSkippedReason = "the caller is the supervisor's own session"

// decisionWake files through the verb's guarded generic store: a wake is mail, carries no decision label, and
// mail.NewRouter needs a full issuestore.Store. Every failure is reported in the Delivery's Reason as well as
// returned, because the caller prints the Delivery and never fails the verb over a wake (RL-15).
func decisionWake(ctx context.Context, store issuestore.Store, root, subject string) (mail.Delivery, error) {
	router, err := mail.NewRouter(root, store)
	if err != nil {
		return mail.Delivery{Reason: err.Error()}, err
	}
	// NewMessage, not a literal: a literal's zero Priority is urgent and its empty ThreadID files a bare
	// "thread:" label (B2-5).
	msg := mail.NewMessage("af", escalationTarget, subject, "Run af decision list --json for the decision named in the subject.")
	msg.Type = decisionWakeType
	d, err := router.SendReporting(ctx, msg)
	if err != nil {
		return mail.Delivery{Reason: err.Error()}, err
	}
	return d, nil
}

func decisionWakeSubject(id, what, title string) string {
	return "DECISION " + id + " " + what + ": " + title
}
