package mail

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

// K2: a decision's delivery event cites the mail it filed by Delivery.ID, so the
// id must be the one a later store.Get resolves. Message.ID ("msg-"+hex) is
// generated client-side and never stored.
func TestSendReporting_DeliveryIDIsStoreID(t *testing.T) {
	ctx := context.Background()
	r, store := newTestRouterWithStore(t)
	installNotifier(t, &recordingNotifier{present: map[string]bool{}, claudeRunning: map[string]bool{}})

	msg := NewMessage("manager", "supervisor", "s", "b")
	d, err := r.SendReporting(ctx, msg)
	if err != nil {
		t.Fatalf("SendReporting: %v", err)
	}
	if !d.Filed {
		t.Fatalf("Delivery = %+v, want Filed", d)
	}
	if d.ID == "" {
		t.Fatalf("Delivery.ID is empty, want the created store record's id")
	}
	if d.ID == msg.ID || strings.HasPrefix(d.ID, "msg-") {
		t.Errorf("Delivery.ID = %q is the client-side Message.ID (%q), never stored", d.ID, msg.ID)
	}
	got, err := store.Get(ctx, d.ID)
	if err != nil {
		t.Fatalf("store.Get(Delivery.ID=%q): %v", d.ID, err)
	}
	if got.Title != "s" {
		t.Errorf("store record %s has Title %q, want %q", d.ID, got.Title, "s")
	}
	inbox, err := NewMailbox("supervisor", store).List(ctx)
	if err != nil {
		t.Fatalf("listing supervisor's mailbox: %v", err)
	}
	if len(inbox) != 1 || inbox[0].ID != d.ID {
		ids := make([]string, len(inbox))
		for i, m := range inbox {
			ids[i] = m.ID
		}
		t.Errorf("supervisor's mailbox ids = %v, want exactly [%s]", ids, d.ID)
	}

	t.Run("create_failure_reports_no_id", func(t *testing.T) {
		root := setupTestFactory(t)
		fr, err := NewRouter(root, createFailingStore{Store: memstore.New()})
		if err != nil {
			t.Fatalf("NewRouter: %v", err)
		}
		d, err := fr.SendReporting(ctx, NewMessage("manager", "supervisor", "s", "b"))
		if err == nil {
			t.Fatalf("SendReporting over a failing Create returned nil error")
		}
		if d != (Delivery{}) {
			t.Errorf("Delivery = %+v, want the zero Delivery (nothing filed, no id)", d)
		}
	})
}

// A group send fans out to several records, so no single id can stand for it.
func TestSendReporting_GroupDeliveryHasNoID(t *testing.T) {
	ctx := context.Background()
	r, store := newTestRouterWithStore(t)
	installNotifier(t, &recordingNotifier{present: map[string]bool{}, claudeRunning: map[string]bool{}})

	single, err := r.SendReporting(ctx, NewMessage("operator", "supervisor", "solo", "b"))
	if err != nil {
		t.Fatalf("SendReporting(single): %v", err)
	}
	if single.ID == "" {
		t.Fatalf("single-recipient Delivery.ID is empty; the group assertion below would be vacuous")
	}

	d, err := r.SendReporting(ctx, NewMessage("operator", "@all", "broadcast", "b"))
	if err != nil {
		t.Fatalf("SendReporting(@all): %v", err)
	}
	if !d.Filed {
		t.Errorf("Delivery = %+v, want Filed", d)
	}
	if d.ID != "" {
		t.Errorf("group Delivery.ID = %q, want empty", d.ID)
	}
	if n := mailboxCount(t, store, "manager"); n != 1 {
		t.Errorf("manager's mailbox has %d messages, want 1 (the group fan-out)", n)
	}
}

type createFailingStore struct {
	issuestore.Store
}

func (createFailingStore) Create(context.Context, issuestore.CreateParams) (issuestore.Issue, error) {
	return issuestore.Issue{}, errors.New("store unavailable")
}
