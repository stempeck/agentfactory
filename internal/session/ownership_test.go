package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

type rootRecordStub struct {
	value string
	err   error
	reads []string
}

func (s *rootRecordStub) GetEnvironment(name, key string) (string, error) {
	s.reads = append(s.reads, name+" "+key)
	return s.value, s.err
}

func countOpsWithPrefix(ops []string, prefix string) int {
	n := 0
	for _, op := range ops {
		if strings.HasPrefix(op, prefix) {
			n++
		}
	}
	return n
}

func lastOpIndex(ops []string, prefix string) int {
	for i := len(ops) - 1; i >= 0; i-- {
		if strings.HasPrefix(ops[i], prefix) {
			return i
		}
	}
	return -1
}

// The read must use tmux's exact-match target: a bare name is a prefix match, so a session
// that exits between the probe and the read could be answered by a different session.
func assertExactRootRead(t *testing.T, s *rootRecordStub, name string) {
	t.Helper()
	want := "=" + name + " AF_ROOT"
	if len(s.reads) != 1 || s.reads[0] != want {
		t.Errorf("ownership reads = %q, want exactly [%q]", s.reads, want)
	}
}

func TestCheckOwner_FourRows(t *testing.T) {
	const name = "af-solver"
	root := t.TempDir()
	other := t.TempDir()
	link := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	cases := []struct {
		name           string
		recorded       string
		role           string
		wantUnrecorded bool
		wantUnowned    bool
		wantForeign    bool
	}{
		{name: "owned_no_role", recorded: root},
		{name: "owned_agent_role", recorded: root, role: "witness"},
		{name: "owned_via_symlink", recorded: link, role: "witness"},
		{name: "foreign", recorded: other, wantForeign: true},
		{name: "unrecorded_no_role", wantUnrecorded: true},
		{name: "unrecorded_agent_role", role: "witness", wantUnrecorded: true, wantUnowned: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &rootRecordStub{value: tc.recorded}
			unrecorded, err := CheckOwner(stub, name, root, tc.role)

			assertExactRootRead(t, stub, name)
			if unrecorded != tc.wantUnrecorded {
				t.Errorf("unrecorded = %v, want %v", unrecorded, tc.wantUnrecorded)
			}
			switch {
			case tc.wantForeign:
				assertForeign(t, err, name, other)
			case tc.wantUnowned:
				if !errors.Is(err, ErrUnownedSession) {
					t.Errorf("err = %v, want ErrUnownedSession", err)
				} else if want := "session records no factory root; an agent may not stop or replace it"; err.Error() != want {
					t.Errorf("err text = %q, want %q", err.Error(), want)
				}
			default:
				if err != nil {
					t.Errorf("err = %v, want nil", err)
				}
			}
		})
	}
}

func TestCheckOwner_ReadErrorIsUnrecorded(t *testing.T) {
	const name = "af-solver"
	readErr := errors.New("show-environment failed")

	t.Run("no_role", func(t *testing.T) {
		stub := &rootRecordStub{err: readErr}
		unrecorded, err := CheckOwner(stub, name, t.TempDir(), "")
		assertExactRootRead(t, stub, name)
		if !unrecorded || err != nil {
			t.Errorf("CheckOwner = (%v, %v), want (true, nil): a failed read is a missing record", unrecorded, err)
		}
	})

	t.Run("agent_role", func(t *testing.T) {
		stub := &rootRecordStub{value: "", err: readErr}
		unrecorded, err := CheckOwner(stub, name, t.TempDir(), "witness")
		assertExactRootRead(t, stub, name)
		if !unrecorded || !errors.Is(err, ErrUnownedSession) {
			t.Errorf("CheckOwner = (%v, %v), want (true, ErrUnownedSession)", unrecorded, err)
		}
		if errors.Is(err, readErr) {
			t.Errorf("err = %v must not surface the read error; a failed read is a missing record", err)
		}
	})
}

// presentStopTarget returns a Manager whose session is present and carries no AF_ROOT record;
// newTestManager's ownerRoot fallback is cleared so each test seeds exactly the record it means.
func presentStopTarget(t *testing.T, agent string, entry config.AgentEntry) (*Manager, *fakeTmux, string) {
	t.Helper()
	fake := installHermeticSession(t)
	root := t.TempDir()
	mgr := newTestManager(root, agent, entry)
	fake.ownerRoot = ""
	fake.present[mgr.SessionID()] = true
	return mgr, fake, root
}

func assertForeign(t *testing.T, err error, session, owner string) {
	t.Helper()
	var fe *ForeignSessionError
	if !errors.As(err, &fe) {
		t.Errorf("err = %v, want *ForeignSessionError", err)
		return
	}
	if fe.Session != session || fe.Owner != owner {
		t.Errorf("ForeignSessionError = %+v, want Session %q Owner %q", *fe, session, owner)
	}
	if want := session + ": in use by another factory (" + owner + ")"; err.Error() != want {
		t.Errorf("err text = %q, want %q", err.Error(), want)
	}
}

func assertNoDisruption(t *testing.T, ops []string) {
	t.Helper()
	if n := countOpsWithPrefix(ops, "KillSession"); n != 0 {
		t.Errorf("want 0 KillSession calls, got %d; ops=%v", n, ops)
	}
	if n := countOpsWithPrefix(ops, "SendKeysRaw"); n != 0 {
		t.Errorf("want 0 SendKeysRaw calls (no C-c), got %d; ops=%v", n, ops)
	}
}

func assertGracefulKill(t *testing.T, ops []string, id string) {
	t.Helper()
	ctrlC := firstOpIndex(ops, "SendKeysRaw "+id+" C-c")
	kill := firstOpIndex(ops, "KillSession "+id)
	if ctrlC < 0 || kill < 0 || ctrlC > kill {
		t.Errorf("want SendKeysRaw %s C-c then KillSession %s, ops=%v", id, id, ops)
	}
	if n := countOpsWithPrefix(ops, "KillSession"); n != 1 {
		t.Errorf("want exactly 1 KillSession, got %d; ops=%v", n, ops)
	}
}

func TestStop_ForeignSession_NoKillNoCtrlC(t *testing.T) {
	for _, role := range []struct{ name, role string }{{"operator", ""}, {"agent_role", "witness"}} {
		t.Run(role.name, func(t *testing.T) {
			mgr, fake, _ := presentStopTarget(t, "solver", config.AgentEntry{Type: "autonomous"})
			setAmbientCallerRole(t, role.role)
			id := mgr.SessionID()
			other := t.TempDir()
			fake.env[id] = map[string]string{"AF_ROOT": other}

			err := mgr.Stop()

			assertForeign(t, err, id, other)
			assertNoDisruption(t, fake.ops)
		})
	}
}

func TestStop_UnrecordedAgentRole_Refused(t *testing.T) {
	cases := []struct {
		name  string
		agent string
		entry config.AgentEntry
		role  string
	}{
		{name: "nonself_autonomous", agent: "solver", entry: config.AgentEntry{Type: "autonomous"}, role: "witness"},
		{name: "self", agent: "solver", entry: config.AgentEntry{Type: "autonomous"}, role: "solver"},
		// The ownership read precedes the K9 interlock, so an unrecorded interactive target is
		// refused as unowned, not as control-plane teardown.
		{name: "nonself_interactive_ownership_first", agent: "manager", entry: config.AgentEntry{Type: "interactive"}, role: "witness"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr, fake, _ := presentStopTarget(t, tc.agent, tc.entry)
			setAmbientCallerRole(t, tc.role)

			var err error
			stderr := captureStderr(t, func() { err = mgr.Stop() })

			if !errors.Is(err, ErrUnownedSession) {
				t.Errorf("Stop() = %v, want ErrUnownedSession", err)
			}
			assertNoDisruption(t, fake.ops)
			if strings.Contains(stderr, "note:") {
				t.Errorf("a refused stop must not print the proceed note; stderr=%q", stderr)
			}
		})
	}
}

func TestStop_AbsentSession_NoOwnershipRead(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		fake := installHermeticSession(t)
		mgr := newTestManager(t.TempDir(), "solver", config.AgentEntry{Type: "autonomous"})

		if err := mgr.Stop(); !errors.Is(err, ErrNotRunning) {
			t.Fatalf("Stop() = %v, want ErrNotRunning", err)
		}
		if n := countOpsWithPrefix(fake.ops, "GetEnvironment"); n != 0 {
			t.Errorf("want 0 GetEnvironment calls on an absent session, got %d; ops=%v", n, fake.ops)
		}
	})

	// Without this control the absent case's zero would hold even if Stop never read the record.
	t.Run("present_control", func(t *testing.T) {
		mgr, fake, root := presentStopTarget(t, "solver", config.AgentEntry{Type: "autonomous"})
		id := mgr.SessionID()
		fake.env[id] = map[string]string{"AF_ROOT": root}

		if err := mgr.Stop(); err != nil {
			t.Fatalf("Stop() = %v, want nil", err)
		}
		if n := countOpsWithPrefix(fake.ops, "GetEnvironment "+id+" AF_ROOT"); n != 1 {
			t.Errorf("want exactly 1 GetEnvironment %s AF_ROOT on a present session, got %d; ops=%v", id, n, fake.ops)
		}
	})
}

func TestStop_OwnedSession_Kills(t *testing.T) {
	for _, role := range []struct{ name, role string }{{"operator", ""}, {"agent_role", "witness"}} {
		t.Run(role.name, func(t *testing.T) {
			mgr, fake, root := presentStopTarget(t, "solver", config.AgentEntry{Type: "autonomous"})
			setAmbientCallerRole(t, role.role)
			id := mgr.SessionID()
			fake.env[id] = map[string]string{"AF_ROOT": root}

			var err error
			stderr := captureStderr(t, func() { err = mgr.Stop() })

			if err != nil {
				t.Fatalf("Stop() = %v, want nil", err)
			}
			assertGracefulKill(t, fake.ops, id)
			if strings.Contains(stderr, "note:") {
				t.Errorf("an owned session needs no note; stderr=%q", stderr)
			}
		})
	}
}

func TestStop_UnrecordedOperator_KillsWithNote(t *testing.T) {
	mgr, fake, _ := presentStopTarget(t, "solver", config.AgentEntry{Type: "autonomous"})
	setAmbientCallerRole(t, "")

	var err error
	_ = captureStderr(t, func() { err = mgr.Stop() })

	if err != nil {
		t.Fatalf("Stop() = %v, want nil", err)
	}
	assertGracefulKill(t, fake.ops, mgr.SessionID())
}

// Kept apart from TestStop_UnrecordedOperator_KillsWithNote, which pins the unchanged kill and
// must pass before the ownership check exists; the note is new behaviour.
func TestStop_UnrecordedOperator_NoteText(t *testing.T) {
	mgr, fake, _ := presentStopTarget(t, "solver", config.AgentEntry{Type: "autonomous"})
	setAmbientCallerRole(t, "")
	id := mgr.SessionID()

	var err error
	stderr := captureStderr(t, func() { err = mgr.Stop() })

	if err != nil {
		t.Fatalf("Stop() = %v, want nil", err)
	}
	if want := "note: " + id + " records no factory root; stopping it as this factory's\n"; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", stderr, want)
	}
	read := firstOpIndex(fake.ops, "GetEnvironment "+id+" AF_ROOT")
	ctrlC := firstOpIndex(fake.ops, "SendKeysRaw "+id+" C-c")
	if read < 0 || ctrlC < 0 || read > ctrlC {
		t.Errorf("want the AF_ROOT read before the C-c, ops=%v", fake.ops)
	}
}

// zombieStart returns a Start-ready Manager whose session is present with Claude dead and no
// AF_ROOT record.
func zombieStart(t *testing.T) (*Manager, *fakeTmux) {
	t.Helper()
	mgr, fake := startMouseAgent(t, nil)
	fake.ownerRoot = ""
	id := mgr.SessionID()
	fake.present[id] = true
	fake.claudeRunning[id] = false
	return mgr, fake
}

func TestStart_ZombieOwnership(t *testing.T) {
	t.Run("foreign", func(t *testing.T) {
		mgr, fake := zombieStart(t)
		setAmbientCallerRole(t, "")
		id := mgr.SessionID()
		other := t.TempDir()
		fake.env[id] = map[string]string{"AF_ROOT": other}

		var err error
		_ = captureStderr(t, func() { err = mgr.Start() })

		assertForeign(t, err, id, other)
		if n := countOpsWithPrefix(fake.ops, "KillSession"); n != 0 {
			t.Errorf("want 0 KillSession calls, got %d; ops=%v", n, fake.ops)
		}
		if n := countOpsWithPrefix(fake.ops, "NewSession"); n != 0 {
			t.Errorf("want 0 NewSession calls, got %d; ops=%v", n, fake.ops)
		}
	})

	t.Run("unrecorded_agent_role", func(t *testing.T) {
		mgr, fake := zombieStart(t)
		setAmbientCallerRole(t, "witness")

		var err error
		_ = captureStderr(t, func() { err = mgr.Start() })

		if !errors.Is(err, ErrUnownedSession) {
			t.Errorf("Start() = %v, want ErrUnownedSession", err)
		}
		if n := countOpsWithPrefix(fake.ops, "KillSession"); n != 0 {
			t.Errorf("want 0 KillSession calls, got %d; ops=%v", n, fake.ops)
		}
		if n := countOpsWithPrefix(fake.ops, "NewSession"); n != 0 {
			t.Errorf("want 0 NewSession calls, got %d; ops=%v", n, fake.ops)
		}
	})

	t.Run("unrecorded_no_role", func(t *testing.T) {
		mgr, fake := zombieStart(t)
		setAmbientCallerRole(t, "")
		id := mgr.SessionID()

		var err error
		stderr := captureStderr(t, func() { err = mgr.Start() })

		if err != nil {
			t.Fatalf("Start() = %v, want nil", err)
		}
		read := firstOpIndex(fake.ops, "GetEnvironment "+id+" AF_ROOT")
		kill := firstOpIndex(fake.ops, "KillSession "+id)
		create := firstOpIndex(fake.ops, "NewSession "+id+" ")
		if read < 0 || kill < 0 || create < 0 || read > kill || kill > create {
			t.Errorf("want AF_ROOT read, then KillSession, then NewSession; ops=%v", fake.ops)
		}
		if want := "note: " + id + " records no factory root; replacing it as this factory's\n"; !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	})
}

func TestStart_RootRecordWriteFails_KillsSession(t *testing.T) {
	mgr, fake := startMouseAgent(t, nil)
	id := mgr.SessionID()
	writeErr := errors.New("set-environment failed")
	fake.setEnvErr["AF_ROOT"] = writeErr

	var err error
	_ = captureStderr(t, func() { err = mgr.Start() })

	if !errors.Is(err, writeErr) {
		t.Errorf("Start() = %v, want an error wrapping the AF_ROOT write failure", err)
	}
	if want := "recording factory root on " + id; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Start() = %v, want an error containing %q", err, want)
	}
	create := firstOpIndex(fake.ops, "NewSession "+id+" ")
	write := firstOpIndex(fake.ops, "SetEnvironment "+id+" AF_ROOT=")
	kill := lastOpIndex(fake.ops, "KillSession "+id)
	if create < 0 || write < create || kill < write {
		t.Errorf("want NewSession, then the failed AF_ROOT write, then KillSession; ops=%v", fake.ops)
	}
	if n := countOpsWithPrefix(fake.ops, "SendKeysDelayed"); n != 0 {
		t.Errorf("want no launch after a failed root record, got %d SendKeysDelayed; ops=%v", n, fake.ops)
	}
}
