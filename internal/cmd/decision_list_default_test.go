//go:build !integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
)

// This file is default-build only: the raise's wake goes through the mail router's own tmux
// seam, which only the default build's tmux guard keeps off a real server.

func dlRaiseCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := execDecision(t, "", append([]string{"raise"}, args...)...)
	if err != nil {
		t.Fatalf("af decision raise %v: %v\n%s", args, err, out)
	}
	id := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if id == "" {
		t.Fatalf("raise printed no id on line 1:\n%s", out)
	}
	return id
}

func dlMailDelete(t *testing.T, id string) error {
	t.Helper()
	var buf bytes.Buffer
	rootCmd.SetOut(&buf)
	rootCmd.SetErr(&buf)
	rootCmd.SetArgs([]string{"mail", "delete", id})
	err := rootCmd.Execute()
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	rootCmd.SetArgs(nil)
	return err
}

// dlStable is what no mail delete, agent reset or supervisor recycle may change about a decision.
// run_current, holding and blocking are left out on purpose: a reset legitimately ends the run.
func dlStable(t *testing.T, raw map[string]json.RawMessage) []string {
	t.Helper()
	var rows []string
	for _, section := range []string{"open", "decided"} {
		for _, it := range dlRawItems(t, raw, section) {
			var b strings.Builder
			b.WriteString(section)
			for _, k := range []string{"id", "kind", "status", "title", "question", "options", "answer"} {
				b.WriteString("|")
				b.Write(it[k])
			}
			rows = append(rows, b.String())
		}
	}
	return rows
}

func TestDecisionList_SurvivesMailDeleteResetAndRecycle(t *testing.T) {
	f := dlSetup(t)
	ctx := context.Background()
	f.formulaRun("alice", "fable-implement", "")

	t.Setenv("AF_ROLE", "alice")
	t.Chdir(f.agentDir("alice", ""))
	blocking := dlRaiseCLI(t, "--title", "Cache key", "--question", "Which cache key?",
		"--option", "a=Per profile", "--option", "b=Global", "--blocking")
	plain := dlRaiseCLI(t, "--title", "Log level", "--question", "Which log level?",
		"--option", "a=info", "--option", "b=debug")
	t.Setenv("AF_ROLE", "")
	t.Chdir(f.root)

	l, raw := f.list()
	s0 := dlStable(t, raw)
	if len(s0) != 2 {
		t.Fatalf("listed %d decisions after two raises, want 2: %v", len(s0), s0)
	}
	if it := l.mustFind(t, blocking); !it.RaisedBy.RunCurrent || !it.Blocking {
		t.Fatalf("control: a fresh blocking raise must read run_current and blocking true, got %+v blocking=%v", it.RaisedBy, it.Blocking)
	}
	l.mustFind(t, plain)

	mails, err := f.store.List(ctx, issuestore.Filter{Assignee: "supervisor", Labels: []string{"mail:true"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(mails) == 0 {
		t.Fatalf("the raises filed no wake mail to the supervisor")
	}

	steps := []struct {
		name string
		do   func()
	}{
		{"(a) the supervisor deletes the wake mail", func() {
			t.Setenv("AF_ROLE", "supervisor")
			t.Chdir(f.agentDir("supervisor", ""))
			for _, m := range mails {
				if err := dlMailDelete(t, m.ID); err != nil {
					t.Fatalf("af mail delete %s: %v", m.ID, err)
				}
			}
			t.Setenv("AF_ROLE", "")
			t.Chdir(f.root)
		}},
		{"(b) alice is reset", func() {
			if err := resetAgentState(ctx, io.Discard, f.root, "alice", config.CloseReasonResetDown); err != nil {
				t.Fatalf("resetAgentState(alice): %v", err)
			}
		}},
		{"(c) the supervisor is reset", func() {
			if err := resetAgentState(ctx, io.Discard, f.root, "supervisor", config.CloseReasonResetDown); err != nil {
				t.Fatalf("resetAgentState(supervisor): %v", err)
			}
		}},
		{"(d) the supervisor recycles", func() {
			sess := session.SessionName("supervisor")
			f.fake.present[sess] = !f.fake.present[sess]
			if err := os.RemoveAll(filepath.Join(f.agentDir("supervisor", ""), ".runtime")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, step := range steps {
		step.do()
		l, raw := f.list()
		if s := dlStable(t, raw); !reflect.DeepEqual(s, s0) {
			t.Errorf("%s changed the decisions:\n got %v\nwant %v", step.name, s, s0)
		}
		if step.name == "(b) alice is reset" {
			it := l.mustFind(t, blocking)
			if it.RaisedBy.RunCurrent || it.Blocking {
				t.Errorf("after alice's reset: run_current=%v blocking=%v, want both false", it.RaisedBy.RunCurrent, it.Blocking)
			}
		}
	}
}
