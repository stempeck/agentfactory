package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory-web/internal/rendezvous"
)

func TestMain_LaunchGuardBeforeEnsure(t *testing.T) {
	// A guard misplaced after Ensure would otherwise resolve whatever factory the cwd sits in.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agentfactory", "factory.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_ROOT", root)
	// Blanked so a main that bypasses the insideAgentSession seam cannot pass on the ambient af-* pane
	// the test happens to run in: it sees no session at all, or (in an agent pane) only the ancestor's
	// role, never the seam's af-alice that the assertion below looks for.
	t.Setenv("TMUX", "")
	t.Setenv("AF_ROLE", "")

	origInside, origEnsure, origExit := insideAgentSession, ensure, exit
	t.Cleanup(func() { insideAgentSession, ensure, exit = origInside, origEnsure, origExit })

	insideAgentSession = func() (string, bool) { return "af-alice", true }
	ensureCalled := false
	ensure = func(root, sessionID string, bind func(addr string) (string, error)) (string, bool, error) {
		ensureCalled = true
		return "", false, nil
	}
	exitCode, exited := 0, false
	exit = func(code int) {
		exitCode, exited = code, true
	}

	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	main()

	if !exited {
		t.Errorf("main never exited for an agent session")
	} else if exitCode != rendezvous.AgentSessionExitCode {
		t.Errorf("exit code = %d, want rendezvous.AgentSessionExitCode (%d)", exitCode, rendezvous.AgentSessionExitCode)
	}
	if want := rendezvous.AgentSessionDeclineLine("af-alice"); want == "" || !strings.Contains(buf.String(), want) {
		t.Errorf("log lacks the decline line %q; log:\n%s", want, buf.String())
	}
	if ensureCalled {
		t.Errorf("rendezvous.Ensure ran before the launch guard declined")
	}
}
