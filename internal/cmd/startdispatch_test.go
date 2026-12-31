package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// writeDispatchJSON writes root/.agentfactory/dispatch.json with the given body.
func writeDispatchJSON(t *testing.T, root, body string) {
	t.Helper()
	afDir := filepath.Join(root, ".agentfactory")
	if err := os.MkdirAll(afDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(afDir, "dispatch.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func opRecorded(ops []string, substr string) bool {
	for _, op := range ops {
		if strings.Contains(op, substr) {
			return true
		}
	}
	return false
}

// startDispatch is benign when the dispatcher session is already present: it
// must not create a new session and must not error (the af-up path, distinct
// from the strict CLI error in TestDispatchStart_AlreadyRunning).
func TestStartDispatch_AlreadyRunningBenign(t *testing.T) {
	root := t.TempDir()
	writeDispatchJSON(t, root, `{"repos":["test/repo"],"trigger_label":"agentic","mappings":[{"label":"test","agent":"mgr"}],"interval_seconds":300}`)

	fake, _ := setupHermeticSessions(t)
	fake.present[dispatchSessionName] = true

	if err := startDispatch(&cobra.Command{}, root, fake); err != nil {
		t.Fatalf("startDispatch already-running should be benign, got error: %v", err)
	}
	if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("startDispatch must NOT create a session when already running; ops=%v", fake.ops)
	}
}

// HIGH-1: an absent dispatch.json (ErrNotFound) must friendly-skip, not abort.
func TestStartDispatch_AbsentConfigFriendlySkip(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}
	// No dispatch.json written.

	fake, _ := setupHermeticSessions(t)

	if err := startDispatch(&cobra.Command{}, root, fake); err != nil {
		t.Fatalf("absent dispatch.json must friendly-skip, got error: %v", err)
	}
	if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("absent config must not launch a session; ops=%v", fake.ops)
	}
}

// HIGH-1: an unfilled dispatch.json (empty repos + empty mappings) fails
// validateDispatchConfig with ErrMissingField and must also friendly-skip.
func TestStartDispatch_EmptyDefaultConfigFriendlySkip(t *testing.T) {
	root := t.TempDir()
	writeDispatchJSON(t, root, `{"repos":[],"trigger_label":"","notify_on_complete":"","mappings":[]}`)

	fake, _ := setupHermeticSessions(t)

	cmd := &cobra.Command{}
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)

	if err := startDispatch(cmd, root, fake); err != nil {
		t.Fatalf("unfilled dispatch.json must friendly-skip, got error: %v", err)
	}
	if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("unfilled config must not launch a session; ops=%v", fake.ops)
	}
	if want := "not configured: missing required field: dispatch config must have at least one repo"; !strings.Contains(out.String(), want) {
		t.Errorf("the skip line must name the missing field %q; got %q", want, out.String())
	}
}

func TestStartDispatch_NotConfiguredNamesTheMissingField(t *testing.T) {
	t.Run("missing repos", func(t *testing.T) {
		root := t.TempDir()
		writeDispatchJSON(t, root, `{"repos":[],"trigger_label":"agentic","mappings":[{"labels":["bug"],"agent":"worker"}]}`)
		fake, _ := setupHermeticSessions(t)
		cmd, out, errBuf := phase3Cmd()

		if err := startDispatch(cmd, root, fake); err != nil {
			t.Fatalf("a not-configured dispatch.json must friendly-skip, got error: %v", err)
		}
		want := "skipping dispatch (dispatch.json not configured: missing required field: dispatch config must have at least one repo)\n"
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want it to contain %q", out.String(), want)
		}
		if combined := out.String() + errBuf.String(); strings.Contains(combined, "warning") {
			t.Errorf("a not-configured dispatch.json must not warn; got %q", combined)
		}
		if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
			t.Errorf("a not-configured dispatch.json must not launch a session; ops=%v", fake.ops)
		}
	})

	t.Run("absent file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
			t.Fatal(err)
		}
		fake, _ := setupHermeticSessions(t)
		cmd, out, _ := phase3Cmd()

		if err := startDispatch(cmd, root, fake); err != nil {
			t.Fatalf("absent dispatch.json must friendly-skip, got error: %v", err)
		}
		if got := out.String(); got != "skipping dispatch (dispatch.json not configured)\n" {
			t.Errorf("absent dispatch.json stdout = %q, want exactly %q", got, "skipping dispatch (dispatch.json not configured)\n")
		}
	})
}

func TestStartDispatch_WarnsWhenAMappingNamesAMissingAgent(t *testing.T) {
	const dispatchBody = `{"repos":["acme/widget"],"trigger_label":"agentic","mappings":[{"labels":["bug"],"agent":"worker"}],"interval_seconds":300}`
	const warnPrefix = "warning: dispatch cycles will fail until this is fixed:"
	for _, c := range []struct {
		name     string
		agents   string
		wantWarn []string
	}{
		{"mapped agent missing", agentsBody("manager"), []string{warnPrefix, `unknown agent "worker"`}},
		{"no agents.json", "", []string{warnPrefix, "agents.json"}},
		{"mapped agent and notify agent present", agentsBody("worker", "manager"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeDispatchJSON(t, root, dispatchBody)
			if c.agents != "" {
				writeAgentsJSON(t, root, c.agents)
			}
			fake, _ := setupHermeticSessions(t)
			cmd, out, errBuf := phase3Cmd()

			if err := startDispatch(cmd, root, fake); err != nil {
				t.Fatalf("startDispatch must launch anyway and return nil, got: %v", err)
			}
			if !opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
				t.Errorf("the dispatcher must still launch; ops=%v", fake.ops)
			}
			if c.wantWarn == nil {
				if combined := out.String() + errBuf.String(); strings.Contains(combined, "warning") {
					t.Errorf("a config whose cycles will pass must not warn; got %q", combined)
				}
				return
			}
			for _, want := range c.wantWarn {
				if !strings.Contains(errBuf.String(), want) {
					t.Errorf("stderr = %q, want it to contain %q", errBuf.String(), want)
				}
			}
		})
	}
}

// A malformed dispatch.json (JSON parse error) is a real config error, not an
// unconfigured file: it must surface a warning instead of the friendly
// "not configured" skip, must not launch, and must still return nil (the af-up
// path never aborts).
func TestStartDispatch_MalformedJSONWarns(t *testing.T) {
	root := t.TempDir()
	writeDispatchJSON(t, root, `{not valid json`)

	fake, _ := setupHermeticSessions(t)

	cmd := &cobra.Command{}
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)

	if err := startDispatch(cmd, root, fake); err != nil {
		t.Fatalf("malformed dispatch.json must not abort af up, got error: %v", err)
	}
	if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("malformed config must not launch a session; ops=%v", fake.ops)
	}
	combined := out.String() + errBuf.String()
	if !strings.Contains(combined, "warning") || !strings.Contains(combined, "dispatch") {
		t.Errorf("malformed dispatch.json must surface a warning, got %q", combined)
	}
	if strings.Contains(combined, "not configured") {
		t.Errorf("a parse error must NOT be reported as the friendly 'not configured' skip; got %q", combined)
	}
}

// A dispatch.json that parses but fails validation with ErrInvalidType (bad
// mapping source) is misconfigured, not unconfigured: warn, don't skip silently.
func TestStartDispatch_InvalidTypeWarns(t *testing.T) {
	root := t.TempDir()
	writeDispatchJSON(t, root, `{"repos":["t/r"],"trigger_label":"agentic","mappings":[{"label":"x","agent":"mgr","source":"bogus"}],"interval_seconds":300}`)

	fake, _ := setupHermeticSessions(t)

	cmd := &cobra.Command{}
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)

	if err := startDispatch(cmd, root, fake); err != nil {
		t.Fatalf("invalid-type dispatch.json must not abort af up, got error: %v", err)
	}
	if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("invalid config must not launch a session; ops=%v", fake.ops)
	}
	combined := out.String() + errBuf.String()
	if !strings.Contains(combined, "warning") {
		t.Errorf("ErrInvalidType must surface a warning, got %q", combined)
	}
	if strings.Contains(combined, "not configured") {
		t.Errorf("ErrInvalidType must NOT be reported as the friendly 'not configured' skip; got %q", combined)
	}
}

// An unreadable dispatch.json (IO error that is not IsNotExist — here: the path
// is a directory) must surface a warning, not the friendly skip.
func TestStartDispatch_ReadIOErrorWarns(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory", "dispatch.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	fake, _ := setupHermeticSessions(t)

	cmd := &cobra.Command{}
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)

	if err := startDispatch(cmd, root, fake); err != nil {
		t.Fatalf("unreadable dispatch.json must not abort af up, got error: %v", err)
	}
	if opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("unreadable config must not launch a session; ops=%v", fake.ops)
	}
	combined := out.String() + errBuf.String()
	if !strings.Contains(combined, "warning") {
		t.Errorf("an IO error must surface a warning, got %q", combined)
	}
	if strings.Contains(combined, "not configured") {
		t.Errorf("an IO error must NOT be reported as the friendly 'not configured' skip; got %q", combined)
	}
}

// Pins the friendly-skip contract the discrimination must preserve: an absent
// dispatch.json keeps the "not configured" message and emits no warning.
func TestStartDispatch_FriendlySkipMessagePinned(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agentfactory"), 0o755); err != nil {
		t.Fatal(err)
	}

	fake, _ := setupHermeticSessions(t)

	cmd := &cobra.Command{}
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)

	if err := startDispatch(cmd, root, fake); err != nil {
		t.Fatalf("absent dispatch.json must friendly-skip, got error: %v", err)
	}
	combined := out.String() + errBuf.String()
	if !strings.Contains(combined, "not configured") {
		t.Errorf("absent config must keep the friendly 'not configured' skip; got %q", combined)
	}
	if strings.Contains(combined, "warning") {
		t.Errorf("absent config must NOT warn; got %q", combined)
	}
}

// A valid dispatch.json launches: records NewSession + SendKeys for the session.
func TestStartDispatch_ValidConfigLaunches(t *testing.T) {
	root := t.TempDir()
	writeDispatchJSON(t, root, `{"repos":["test/repo"],"trigger_label":"agentic","mappings":[{"label":"test","agent":"mgr"}],"interval_seconds":300}`)

	fake, _ := setupHermeticSessions(t)

	if err := startDispatch(&cobra.Command{}, root, fake); err != nil {
		t.Fatalf("valid config should launch without error, got: %v", err)
	}
	if !opRecorded(fake.ops, "NewSession "+dispatchSessionName) {
		t.Errorf("valid config must record a NewSession op; ops=%v", fake.ops)
	}
	if !opRecorded(fake.ops, "SendKeys "+dispatchSessionName) {
		t.Errorf("valid config must record a SendKeys op; ops=%v", fake.ops)
	}
}
