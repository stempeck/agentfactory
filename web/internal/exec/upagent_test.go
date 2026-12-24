package exec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type upCtxKey struct{}

// TestUpOne_StartsAgent: a start is exactly the command an operator would type for that one agent,
// run under the caller's context.
func TestUpOne_StartsAgent(t *testing.T) {
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	ctx := context.WithValue(context.Background(), upCtxKey{}, "caller")

	if _, err := w.UpAgent(ctx, "alpha"); err != nil {
		t.Fatalf("UpAgent: %v", err)
	}
	if fr.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1", fr.callCount())
	}
	c := fr.calls[0]
	if c.Verb != "up" || !slices.Equal(c.Args, []string{"alpha"}) {
		t.Fatalf("argv = %s %v, want up [alpha]: no flag, no reset, no other agent", c.Verb, c.Args)
	}
	if c.Ctx != ctx {
		t.Fatalf("the runner received a different context than UpAgent was called with")
	}
}

// TestUpAgent_RejectsBadNames: nothing that is not a valid agent name reaches af, so no flag such as
// --accept-window can be smuggled in as a name.
func TestUpAgent_RejectsBadNames(t *testing.T) {
	for _, name := range []string{"a;rm", "../x", "--accept-window", "dispatch", ""} {
		fr := newFakeRunner()
		_, err := NewWrapper(fr, "").UpAgent(context.Background(), name)
		if !errors.Is(err, ErrInvalidAgentName) {
			t.Errorf("UpAgent(%q) err = %v, want ErrInvalidAgentName", name, err)
			continue
		}
		if want := ErrInvalidAgentName.Error() + ": " + ValidateAgentName(trimAgent(name)).Error(); err.Error() != want {
			t.Errorf("UpAgent(%q) err = %q, want %q", name, err, want)
		}
		if fr.callCount() != 0 {
			t.Errorf("UpAgent(%q) reached the runner %d time(s)", name, fr.callCount())
		}
	}
}

// TestUpAgent_IgnoresDispatchedMarker: af up removes the marker itself when it relaunches a stopped
// agent, so the console must not refuse a start the command line accepts. Down keeps its refusal.
func TestUpAgent_IgnoresDispatchedMarker(t *testing.T) {
	root := t.TempDir()
	agentRuntime := filepath.Join(root, ".agentfactory", "agents", "alpha", ".runtime")
	if err := os.MkdirAll(agentRuntime, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentRuntime, "dispatched"), []byte("@cli"), 0o644); err != nil {
		t.Fatal(err)
	}
	fr := newFakeRunner()
	w := NewWrapper(fr, root)

	if _, err := w.UpAgent(context.Background(), "alpha"); err != nil {
		t.Fatalf("UpAgent(dispatched) err = %v, want the start to reach af", err)
	}
	if fr.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1", fr.callCount())
	}
	if _, err := w.DownAgent(context.Background(), "alpha", false); !errors.Is(err, ErrAgentOrchestrated) {
		t.Fatalf("DownAgent(dispatched) err = %v, want ErrAgentOrchestrated", err)
	}
}

// TestUpAgent_SerializedPerAgent: while a start of alpha runs, another start, a Down or a Sling of
// alpha is busy, and a start of beta still runs.
func TestUpAgent_SerializedPerAgent(t *testing.T) {
	fr := newFakeRunner()
	fr.entered = make(chan string, 2)
	fr.block = make(chan struct{})
	release := sync.OnceFunc(func() { close(fr.block) })
	t.Cleanup(release)
	w := NewWrapper(fr, "")

	var wg sync.WaitGroup
	var firstErr error
	wg.Add(1)
	go func() { defer wg.Done(); _, firstErr = w.UpAgent(context.Background(), "alpha") }()
	waitEntered(t, fr.entered, "alpha")

	if _, err := w.UpAgent(context.Background(), "alpha"); err != ErrAgentBusy {
		t.Errorf("second UpAgent(alpha) err = %v, want ErrAgentBusy", err)
	}
	if _, err := w.DownAgent(context.Background(), "alpha", false); err != ErrAgentBusy {
		t.Errorf("DownAgent(alpha) during a start err = %v, want ErrAgentBusy", err)
	}
	if _, err := w.Sling(context.Background(), "alpha", "t", nil); err != ErrAgentBusy {
		t.Errorf("Sling(alpha) during a start err = %v, want ErrAgentBusy", err)
	}

	var betaErr error
	wg.Add(1)
	go func() { defer wg.Done(); _, betaErr = w.UpAgent(context.Background(), "beta") }()
	waitEntered(t, fr.entered, "beta")
	release()
	wg.Wait()

	if firstErr != nil || betaErr != nil {
		t.Fatalf("alpha err = %v, beta err = %v, want both to run", firstErr, betaErr)
	}
	if fr.callCount() != 2 {
		t.Fatalf("runner calls = %d, want 2 (alpha and beta)", fr.callCount())
	}
}

func waitEntered(t *testing.T, entered <-chan string, who string) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the start of %s never reached the runner", who)
	}
}

var agentIdentityKeys = []string{"AF_ROLE", "AF_ACTOR", "AF_WORKTREE", "AF_WORKTREE_ID"}

func envKeys(env []string) map[string][]string {
	m := map[string][]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = append(m[k], v)
	}
	return m
}

// TestUpAgent_DropsInheritedAgentIdentity: a console started from inside an agent's session must not
// hand that agent's identity, and so its worktree, to the agents it starts or to the decisions it
// answers. Only af up and af decision drop it.
func TestUpAgent_DropsInheritedAgentIdentity(t *testing.T) {
	for _, k := range agentIdentityKeys {
		t.Setenv(k, "inherited-"+k)
	}
	t.Setenv("AF_ROOT", "/factory")
	t.Setenv("AF_ACTOR_HINT", "keep")
	root := t.TempDir()

	for _, argv := range [][]string{{"up", "alpha"}, {"up"}, {"decision", "list", "--json"}, {"decision", "answer", "x", "--via=web", "--json"}} {
		er := NewExecRunner(root)
		var captured *osCmd
		captureCmdDir(er, &captured)
		_, _ = er.Run(context.Background(), argv[0], argv[1:]...)
		if captured == nil {
			t.Fatalf("%v never reached the execCommand seam", argv)
		}
		if captured.Env == nil {
			t.Fatalf("%v: Env is nil, so the child inherits the console's agent identity", argv)
		}
		env := envKeys(captured.Env)
		for _, k := range agentIdentityKeys {
			if _, ok := env[k]; ok {
				t.Errorf("%v: Env still carries %s", argv, k)
			}
		}
		for _, k := range []string{"PATH", "AF_ROOT", "AF_ACTOR_HINT"} {
			if _, ok := env[k]; !ok {
				t.Errorf("%v: Env lost %s, which is not an agent identity key", argv, k)
			}
		}
		if got := env["PWD"]; !slices.Equal(got, []string{root}) {
			t.Errorf("%v: PWD = %v, want exactly [%s], the pinned directory", argv, got, root)
		}
	}

	for _, argv := range [][]string{{"down", "alpha"}, {"sling", "--agent", "alpha"}, {"mail", "send", "alpha"}} {
		er := NewExecRunner(root)
		var captured *osCmd
		captureCmdDir(er, &captured)
		_, _ = er.Run(context.Background(), argv[0], argv[1:]...)
		if captured == nil {
			t.Fatalf("%v never reached the execCommand seam", argv)
		}
		if captured.Env != nil {
			t.Errorf("%v: Env = %v, want nil: only af up and af decision drop the identity", argv, captured.Env)
		}
	}
}

// TestDecisionVerbs_DropInheritedAgentIdentity drives the wrapper methods, not raw argv: a decision
// answered from a console inside an agent's session must be recorded as the operator's, never as that
// agent's.
func TestDecisionVerbs_DropInheritedAgentIdentity(t *testing.T) {
	for _, k := range agentIdentityKeys {
		t.Setenv(k, "inherited-"+k)
	}
	t.Setenv("AF_ROOT", "/factory")
	t.Setenv("AF_ACTOR_HINT", "keep")
	root := t.TempDir()
	ctx := context.Background()

	for _, tc := range []struct {
		method  string
		subverb string
		call    func(w *Wrapper)
	}{
		{"DecisionListJSON", "list", func(w *Wrapper) { _, _ = w.DecisionListJSON(ctx) }},
		{"DecisionAnswer", "answer", func(w *Wrapper) { _, _ = w.DecisionAnswer(ctx, "mem-6", "approve", "") }},
		{"DecisionRephrase", "rephrase", func(w *Wrapper) { _, _ = w.DecisionRephrase(ctx, "mem-6", "q", "") }},
	} {
		t.Run(tc.method, func(t *testing.T) {
			er := NewExecRunner(root)
			var captured *osCmd
			captureCmdDir(er, &captured)
			tc.call(NewWrapper(er, root))
			if captured == nil {
				t.Fatalf("%s never reached the execCommand seam", tc.method)
			}
			if len(captured.Args) < 3 || captured.Args[1] != "decision" || captured.Args[2] != tc.subverb {
				t.Fatalf("%s: argv = %q, want af decision %s ...", tc.method, captured.Args, tc.subverb)
			}
			if captured.Env == nil {
				t.Fatalf("%s: Env is nil, so the child inherits the console's agent identity", tc.method)
			}
			env := envKeys(captured.Env)
			for _, k := range agentIdentityKeys {
				if _, ok := env[k]; ok {
					t.Errorf("%s: Env still carries %s", tc.method, k)
				}
			}
			for _, k := range []string{"PATH", "AF_ROOT", "AF_ACTOR_HINT"} {
				if _, ok := env[k]; !ok {
					t.Errorf("%s: Env lost %s, which is not an agent identity key", tc.method, k)
				}
			}
			if got := env["PWD"]; !slices.Equal(got, []string{root}) {
				t.Errorf("%s: PWD = %v, want exactly [%s], the pinned directory", tc.method, got, root)
			}
		})
	}
}
