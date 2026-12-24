//go:build !integration

package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/issuestore"
)

// The exact reason "no session" relies on the default build's tmux guard, whose HasSession answers false
// without a server; the integration build talks to real tmux.
func TestDecisionRaise_NoSupervisorFiledNotNotified(t *testing.T) {
	root, _, inner := dvSetup(t)
	dvAsAgent(t, root, "alice")

	out, err := execDecision(t, "", "raise", "--title", dvTitle, "--question", dvQuestion, "--option", "a=Yes", "--option", "b=No")
	if err != nil {
		t.Fatalf("raise with no supervisor session: %v\n%s", err, out)
	}
	lines := dvLines(out)
	id := lines[0]
	rootIss, err := inner.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("line 1 = %q is not a stored record: %v", id, err)
	}
	if !dvHasLabel(rootIss.Labels, "decision:true") {
		t.Errorf("record %s labels = %v, want decision:true", id, rootIss.Labels)
	}
	wantLine2 := fmt.Sprintf("Filed for supervisor: DECISION %s raised: %s (no session)", id, dvTitle)
	if len(lines) < 2 || lines[1] != wantLine2 {
		t.Errorf("line 2 = %q, want %q", strings.Join(lines[1:], "\n"), wantLine2)
	}

	wakes := dvList(t, inner, issuestore.Filter{Assignee: "supervisor", Labels: []string{"msg-type:decision-wake"}})
	if len(wakes) != 1 {
		t.Fatalf("wake records = %d, want 1 (no isTestBinary short-circuit)", len(wakes))
	}
	w := wakes[0]
	if !dvHasLabel(w.Labels, "from:af") {
		t.Errorf("wake labels = %v, want from:af", w.Labels)
	}
	hasThread := false
	for _, l := range w.Labels {
		if strings.HasPrefix(l, "thread:") && len(l) > len("thread:") {
			hasThread = true
		}
	}
	if !hasThread {
		t.Errorf("wake labels = %v, want a thread: label with a non-empty id", w.Labels)
	}
	if w.Priority != issuestore.PriorityNormal || w.Type != issuestore.TypeTask {
		t.Errorf("wake priority=%v type=%v, want normal task (B2-5)", w.Priority, w.Type)
	}

	if err := os.Remove(filepath.Join(root, ".agentfactory", "messaging.json")); err != nil {
		t.Fatal(err)
	}
	rootsBefore := len(dvRoots(t, inner))
	out, err = execDecision(t, "", "raise", "--title", "Without messaging", "--question", "Still raised?")
	if err != nil {
		t.Fatalf("raise without messaging.json must still exit 0: %v\n%s", err, out)
	}
	if n := len(dvRoots(t, inner)); n != rootsBefore+1 {
		t.Errorf("raise without messaging.json created %d root(s), want 1", n-rootsBefore)
	}
	lines = dvLines(out)
	notFiled := fmt.Sprintf("Not delivered to supervisor: DECISION %s raised: Without messaging (", lines[0])
	if len(lines) < 2 || !strings.HasPrefix(lines[1], notFiled) {
		t.Errorf("line 2 without messaging.json = %q, want it to start %q", strings.Join(lines[1:], "\n"), notFiled)
	}
}
