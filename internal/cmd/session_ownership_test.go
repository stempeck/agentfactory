package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/statusline"
)

// writeForeignFactory returns a second factory root with its own factory.json, so a session
// recorded to it is another factory's, not an unresolvable path.
func writeForeignFactory(t *testing.T) string {
	t.Helper()
	other := t.TempDir()
	writeAFFile(t, other, "factory.json", `{"type":"factory","version":1,"name":"other"}`)
	return other
}

func recordRoot(fake *fakeTmux, name, root string) {
	fake.env[name] = map[string]string{"AF_ROOT": root}
}

// installOwnedCmdSession makes the cmd tmux seam agree with a watchdog fake that shows agent's pane:
// recoverAgent probes again through newCmdTmux and respawns only a present session this factory owns.
func installOwnedCmdSession(t *testing.T, root, agent string) {
	t.Helper()
	name := session.SessionName(agent)
	recordRoot(installFakeTmuxPresent(t, name), name, root)
}

func opCount(ops []string, prefix string) int {
	n := 0
	for _, op := range ops {
		if strings.HasPrefix(op, prefix) {
			n++
		}
	}
	return n
}

// --- checkSessionOwner (1b File 3) ---

func TestCheckSessionOwner_AbsentSkipsRead(t *testing.T) {
	fake := newFakeTmux()
	t.Setenv("AF_ROLE", "manager")
	var w bytes.Buffer

	present, err := checkSessionOwner(&w, fake, "af-test-absent", t.TempDir())

	if present || err != nil {
		t.Fatalf("absent session: got (present=%v, err=%v), want (false, nil)", present, err)
	}
	if opRecorded(fake.ops, "GetEnvironment") {
		t.Errorf("an absent session must not be read for ownership (Z-2); ops=%v", fake.ops)
	}
	if w.Len() != 0 {
		t.Errorf("an absent session must print nothing; got %q", w.String())
	}
}

func TestCheckSessionOwner_ProbeErrorIsAbsent(t *testing.T) {
	fake := newFakeTmux()
	name := "af-test-probe-fault"
	fake.present[name] = true
	fake.hasSessionErr[name] = errors.New("tmux fault")

	present, err := checkSessionOwner(&bytes.Buffer{}, fake, name, t.TempDir())

	if present || err != nil {
		t.Fatalf("probe error: got (present=%v, err=%v), want (false, nil): a probe failure is absent, never a kill", present, err)
	}
	if opRecorded(fake.ops, "GetEnvironment") {
		t.Errorf("a failed probe must not be followed by an ownership read; ops=%v", fake.ops)
	}
}

func TestCheckSessionOwner_Rows(t *testing.T) {
	root := t.TempDir()
	writeAFFile(t, root, "factory.json", `{"type":"factory","version":1,"name":"test"}`)
	other := writeForeignFactory(t)
	const name = "af-test-owner-rows"
	note := "note: " + name + " records no factory root; treating it as this factory's\n"

	for _, tc := range []struct {
		row      string
		role     string
		record   string
		readErr  error
		wantErr  func(error) bool
		wantNote bool
	}{
		{row: "owned", record: root, wantErr: func(err error) bool { return err == nil }},
		{row: "foreign", record: other, wantErr: func(err error) bool {
			var f *session.ForeignSessionError
			return errors.As(err, &f) && f.Owner == other && f.Session == name
		}},
		{row: "unrecorded_operator", wantErr: func(err error) bool { return err == nil }, wantNote: true},
		{row: "unrecorded_agent_role", role: "manager", wantErr: func(err error) bool { return errors.Is(err, session.ErrUnownedSession) }},
		{row: "read_error_operator", readErr: errors.New("show-environment failed"), wantErr: func(err error) bool { return err == nil }, wantNote: true},
	} {
		t.Run(tc.row, func(t *testing.T) {
			t.Setenv("AF_ROLE", tc.role)
			fake := newFakeTmux()
			fake.present[name] = true
			if tc.record != "" {
				recordRoot(fake, name, tc.record)
			}
			fake.getEnvErr = tc.readErr
			var w bytes.Buffer

			present, err := checkSessionOwner(&w, fake, name, root)

			if !present {
				t.Errorf("a present session must report present=true")
			}
			if !opRecorded(fake.ops, "GetEnvironment "+name+" AF_ROOT") {
				t.Errorf("checkSessionOwner applied no ownership read to a present session; ops=%v", fake.ops)
			}
			if !tc.wantErr(err) {
				t.Errorf("err = %v (%T), not the %s answer", err, err, tc.row)
			}
			if got := w.String(); tc.wantNote && got != note {
				t.Errorf("output = %q, want the unrecorded note %q", got, note)
			} else if !tc.wantNote && got != "" {
				t.Errorf("output = %q, want none", got)
			}
		})
	}
}

// exactReadTmux keeps the raw target the ownership read used. The shared fake strips one leading
// "=", so it cannot tell an exact read from a prefix-matching one.
type exactReadTmux struct {
	*fakeTmux
	reads []string
}

func (e *exactReadTmux) GetEnvironment(sess, key string) (string, error) {
	e.reads = append(e.reads, sess)
	return e.fakeTmux.GetEnvironment(sess, key)
}

func TestCheckSessionOwner_ExactOwnershipRead(t *testing.T) {
	root := t.TempDir()
	const name = "af-test-exact"
	tx := &exactReadTmux{fakeTmux: newFakeTmux()}
	tx.present[name] = true
	recordRoot(tx.fakeTmux, name, root)

	_, _ = checkSessionOwner(&bytes.Buffer{}, tx, name, root)

	if len(tx.reads) != 1 || tx.reads[0] != "="+name {
		t.Fatalf("ownership read targets = %q, want exactly [%q]: a bare name lets tmux prefix-match a sibling session (PR-3)", tx.reads, "="+name)
	}
}

// --- af down (1b File 4) ---

func TestDown_ForeignAgentSession_NotStoppedCleanedUp(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	other := writeForeignFactory(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	sess := session.SessionName("solver")
	fake.present[sess] = true
	recordRoot(fake, sess, other)
	solverDir := config.AgentDir(root, "solver")
	writeRuntimeFile(t, solverDir, "dispatched", "manager\n")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	var err error
	stderr := captureStderr(t, func() { err = runDown(cmd, []string{"solver"}) })

	if err != nil {
		t.Errorf("another factory's session is not a stop failure; runDown returned %v (stderr %q)", err, stderr)
	}
	if hasOp(fake.ops, "KillSession "+sess) || hasOp(fake.ops, "SendKeysRaw "+sess+" C-c") {
		t.Errorf("another factory's session must get neither Ctrl-C nor a kill; ops=%v", fake.ops)
	}
	want := sess + ": in use by another factory (" + other + "); not stopped\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output must name the owner; want line %q in %q", want, out.String())
	}
	if _, statErr := os.Stat(filepath.Join(solverDir, ".runtime", "dispatched")); !os.IsNotExist(statErr) {
		t.Errorf("this factory's local cleanup for solver must still run (dispatched marker left behind, stat err %v)", statErr)
	}
}

func TestDown_ForeignDaemonSessions_NotStopped(t *testing.T) {
	_, fake := setupDownGateFactory(t)
	other := writeForeignFactory(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	daemons := []string{session.WatchdogSessionName(), session.DispatchSessionName()}
	for _, d := range daemons {
		fake.present[d] = true
		recordRoot(fake, d, other)
	}

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	var err error
	_ = captureStderr(t, func() { err = runDown(cmd, nil) })

	if err != nil {
		t.Errorf("runDown = %v, want nil: no roster agent was running", err)
	}
	for _, d := range daemons {
		if hasOp(fake.ops, "KillSession "+d) {
			t.Errorf("another factory's %s must not be killed; ops=%v", d, fake.ops)
		}
		want := d + ": in use by another factory (" + other + "); not stopped\n"
		if !strings.Contains(out.String(), want) {
			t.Errorf("want line %q in output %q", want, out.String())
		}
	}
}

func TestDown_UnrecordedOperator_StopsWithNote(t *testing.T) {
	t.Run("roster_agent", func(t *testing.T) {
		_, fake := setupDownGateFactory(t)
		fake.ownerRoot = "" // the fixture answers every present session as owned; this one records nothing
		t.Setenv("AF_ROLE", "")
		t.Setenv("TMUX", "")
		sess := session.SessionName("solver")
		fake.present[sess] = true

		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		var err error
		stderr := captureStderr(t, func() { err = runDown(cmd, []string{"solver"}) })

		if err != nil {
			t.Errorf("runDown = %v, want nil", err)
		}
		if !hasOp(fake.ops, "KillSession "+sess) {
			t.Errorf("an operator still stops an unrecorded session (KR-2); ops=%v", fake.ops)
		}
		note := "note: " + sess + " records no factory root; stopping it as this factory's"
		if !strings.Contains(stderr+out.String(), note) {
			t.Errorf("the stop of an unrecorded session must say so; want %q in stderr %q / out %q", note, stderr, out.String())
		}
	})

	t.Run("daemon", func(t *testing.T) {
		_, fake := setupDownGateFactory(t)
		fake.ownerRoot = "" // the fixture answers every present session as owned; this one records nothing
		t.Setenv("AF_ROLE", "")
		t.Setenv("TMUX", "")
		ws := session.WatchdogSessionName()
		fake.present[ws] = true

		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		var err error
		stderr := captureStderr(t, func() { err = runDown(cmd, nil) })

		if err != nil {
			t.Errorf("runDown = %v, want nil", err)
		}
		if !hasOp(fake.ops, "KillSession "+ws) {
			t.Errorf("an operator still stops an unrecorded watchdog (KR-2); ops=%v", fake.ops)
		}
		note := "note: " + ws + " records no factory root; treating it as this factory's"
		if !strings.Contains(stderr+out.String(), note) {
			t.Errorf("want %q in stderr %q / out %q", note, stderr, out.String())
		}
	})
}

// --- af dispatch stop (1b File 5) ---

func TestDispatchStop_OutsideFactory_ResolverError(t *testing.T) {
	fake := installFakeTmuxPresent(t, dispatchSessionName)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	t.Chdir("/")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	var err error
	_ = captureStderr(t, func() { err = runDispatchStop(cmd, nil) })

	if err == nil || !strings.Contains(err.Error(), "not in an agentfactory workspace") {
		t.Errorf("outside a factory there is no root to own the dispatcher; want the resolver error, got %v", err)
	}
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("no kill may follow an unresolved root; ops=%v", fake.ops)
	}
}

func TestDispatchStop_ForeignSession_NotStopped(t *testing.T) {
	_, fake := setupDownGateFactory(t)
	other := writeForeignFactory(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	fake.present[dispatchSessionName] = true
	recordRoot(fake, dispatchSessionName, other)

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := runDispatchStop(cmd, nil)

	var foreign *session.ForeignSessionError
	if !errors.As(err, &foreign) || foreign.Owner != other {
		t.Errorf("err = %v, want a ForeignSessionError naming %s", err, other)
	}
	if err == nil || !strings.HasSuffix(err.Error(), "; not stopped") {
		t.Errorf("err = %v, want it to end with \"; not stopped\"", err)
	}
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("another factory's dispatcher must not be killed; ops=%v", fake.ops)
	}
}

func TestDispatchStop_OwnedSession_Stopped(t *testing.T) {
	root, fake := setupDownGateFactory(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	fake.present[dispatchSessionName] = true
	recordRoot(fake, dispatchSessionName, root)

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := runDispatchStop(cmd, nil); err != nil {
		t.Fatalf("this factory's dispatcher must stop: %v", err)
	}
	if !hasOp(fake.ops, "KillSession "+dispatchSessionName) {
		t.Errorf("owned dispatcher was not killed; ops=%v", fake.ops)
	}
	if !strings.Contains(out.String(), "Dispatcher stopped\n") {
		t.Errorf("output = %q, want \"Dispatcher stopped\"", out.String())
	}
}

// G1: the agent gate comes before root resolution, so an agent outside any factory is refused,
// not told it is outside a factory.
func TestDispatchStop_AgentOutsideFactory_RefusesBeforeResolver(t *testing.T) {
	fake := installFakeTmuxPresent(t, dispatchSessionName)
	t.Setenv("AF_ROLE", "manager")
	t.Setenv("TMUX", "")
	t.Chdir("/")

	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := runDispatchStop(cmd, nil)

	assertTeardownRefused(t, err, "af dispatch stop")
	if strings.Contains(err.Error(), "not in an agentfactory workspace") {
		t.Errorf("the resolver ran before the agent gate: %v", err)
	}
	if opRecorded(fake.ops, "KillSession") {
		t.Errorf("refused stop recorded a kill; ops=%v", fake.ops)
	}
}

// --- watchdog recoverAgent (1b File 8, D8, G2) ---

type watchdogRecoverFixture struct {
	root  string
	agent string
	sess  string
	fake  *fakeTmux
	mail  *mailRecorder
}

// recoverAgent passes no Tx, so its respawn reaches the guarded real client. The hermetic prefix
// keeps that client inert, and the recovery log line every respawn writes is the evidence that the
// respawn was reached.
func newWatchdogRecoverFixture(t *testing.T) watchdogRecoverFixture {
	t.Helper()
	root := setupTestFactoryForDone(t, "supervisor")
	t.Chdir(root)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	fake, _ := setupHermeticSessions(t)
	return watchdogRecoverFixture{
		root:  root,
		agent: "supervisor",
		sess:  session.SessionName("supervisor"),
		fake:  fake,
		mail:  (&mailRecorder{}).install(t),
	}
}

func (f watchdogRecoverFixture) recover(t *testing.T) string {
	t.Helper()
	return captureStderr(t, func() {
		recoverAgent(f.root, f.agent, config.AgentEntry{Type: "autonomous", Description: "s"}, "test pattern", triggerErrorPattern, false)
	})
}

func (f watchdogRecoverFixture) respawnReached() bool {
	_, err := os.Stat(recoveryLogPath(f.root))
	return err == nil
}

func TestRecoverAgent_ForeignSession_NoRespawn(t *testing.T) {
	f := newWatchdogRecoverFixture(t)
	other := writeForeignFactory(t)
	f.fake.present[f.sess] = true
	recordRoot(f.fake, f.sess, other)

	stderr := f.recover(t)

	if f.respawnReached() {
		t.Errorf("another factory's pane was respawned (recovery log written); stderr %q", stderr)
	}
	if len(f.mail.sent) != 0 {
		t.Errorf("another factory's pane must trigger nothing here, but mail was sent: %+v", f.mail.sent)
	}
	if _, err := os.Stat(filepath.Join(resolveAgentDir(f.root, f.agent), ".runtime", "last_error")); !os.IsNotExist(err) {
		t.Errorf("another factory's pane must leave no last_error breadcrumb here (stat err %v)", err)
	}
	want := "watchdog: " + f.agent + ": " + f.sess + ": in use by another factory (" + other + "); not respawned"
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestRecoverAgent_ProbeError_NoRespawn(t *testing.T) {
	f := newWatchdogRecoverFixture(t)
	f.fake.hasSessionErr[f.sess] = errors.New("tmux fault: has-session failed")

	stderr := f.recover(t)

	if f.respawnReached() {
		t.Errorf("a failed probe must never turn into respawn-pane -k (D8); stderr %q", stderr)
	}
	if !strings.Contains(stderr, "not respawned") {
		t.Errorf("stderr = %q, want a \"not respawned\" line", stderr)
	}
}

func TestRecoverAgent_AbsentSession_NoRespawn(t *testing.T) {
	f := newWatchdogRecoverFixture(t)

	stderr := f.recover(t)

	if f.respawnReached() {
		t.Errorf("an absent session must not be respawned by name (D8); stderr %q", stderr)
	}
	if !strings.Contains(stderr, "not respawned") {
		t.Errorf("stderr = %q, want a \"not respawned\" line", stderr)
	}
}

func TestRecoverAgent_OwnedSession_Respawns(t *testing.T) {
	f := newWatchdogRecoverFixture(t)
	f.fake.present[f.sess] = true
	recordRoot(f.fake, f.sess, f.root)

	stderr := f.recover(t)

	if !f.respawnReached() {
		t.Errorf("this factory's own pane must still be respawned (KR-3); stderr %q", stderr)
	}
	if strings.Contains(stderr, "not respawned") {
		t.Errorf("owned session was refused: %q", stderr)
	}
}

// --- recovery recoverExhausted (1b File 9, D8, G2) ---

func countRespawns(t *testing.T) *int {
	t.Helper()
	orig := doRespawn
	n := 0
	doRespawn = func(RespawnOptions) error { n++; return nil }
	t.Cleanup(func() { doRespawn = orig })
	return &n
}

func (f *recoveryFixture) exhaust(t *testing.T) (stderr string, err error) {
	t.Helper()
	stderr = captureStderr(t, func() {
		err = recoverExhausted(f.root, f.agent, config.AgentEntry{Type: "autonomous"}, statusline.NoReading(),
			triggerContextExhaustion, f.cfg, time.Now())
	})
	return stderr, err
}

func TestRecoverExhausted_ForeignSession_NoRespawn(t *testing.T) {
	f := newRecoveryFixture(t, "worker")
	respawns := countRespawns(t)
	other := writeForeignFactory(t)
	sess := session.SessionName(f.agent)
	f.tmux.present[sess] = true
	recordRoot(f.tmux, sess, other)

	_, err := f.exhaust(t)

	if err == nil || !strings.Contains(err.Error(), "in use by another factory ("+other+")") || !strings.HasSuffix(err.Error(), "; not respawned") {
		t.Errorf("err = %v, want the foreign-session error ending \"; not respawned\"", err)
	}
	if *respawns != 0 {
		t.Errorf("doRespawn reached %d time(s) for another factory's pane", *respawns)
	}
	if st := loadRecoveryState(f.root, f.agent); st.Attempts != 0 {
		t.Errorf("breaker Attempts = %d, want 0: the check runs before noteRecoveryAttempt", st.Attempts)
	}
	if len(f.mail.sent) != 0 {
		t.Errorf("no recovery mail may go out for another factory's pane: %+v", f.mail.sent)
	}
}

func TestRecoverExhausted_ProbeError_NoRespawn(t *testing.T) {
	f := newRecoveryFixture(t, "worker")
	respawns := countRespawns(t)
	f.tmux.hasSessionErr[session.SessionName(f.agent)] = errors.New("tmux fault: has-session failed")

	stderr, _ := f.exhaust(t)

	if *respawns != 0 {
		t.Errorf("a failed probe reached doRespawn %d time(s) (D8); stderr %q", *respawns, stderr)
	}
}

func TestRecoverExhausted_AbsentSession_NoRespawn(t *testing.T) {
	f := newRecoveryFixture(t, "worker")
	respawns := countRespawns(t)

	stderr, _ := f.exhaust(t)

	if *respawns != 0 {
		t.Errorf("an absent session reached doRespawn %d time(s) (D8); stderr %q", *respawns, stderr)
	}
}

func TestRecoverExhausted_OwnedSession_Respawns(t *testing.T) {
	f := newRecoveryFixture(t, "worker")
	respawns := countRespawns(t)
	sess := session.SessionName(f.agent)
	f.tmux.present[sess] = true
	recordRoot(f.tmux, sess, f.root)

	if stderr, err := f.exhaust(t); err != nil {
		t.Fatalf("owned session recovery failed: %v (stderr %q)", err, stderr)
	}
	if *respawns != 1 {
		t.Errorf("doRespawn reached %d time(s), want 1 (KR-3)", *respawns)
	}
	if st := loadRecoveryState(f.root, f.agent); st.Attempts != 1 {
		t.Errorf("breaker Attempts = %d, want 1", st.Attempts)
	}
}

// --- launchWatchdog and launchDispatchSession (1b Files 5 and 6, D10) ---

func TestLaunchWatchdog_ForeignSession_NotReplaced(t *testing.T) {
	for _, tc := range []struct {
		name    string
		healthy bool
	}{{"zombie", false}, {"healthy", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := setupHermeticSessions(t)
			t.Setenv("AF_ROLE", "")
			t.Setenv("TMUX", "")
			root := t.TempDir()
			writeAFFile(t, root, "factory.json", `{"type":"factory","version":1,"name":"test"}`)
			other := writeForeignFactory(t)
			ws := session.WatchdogSessionName()
			fake.present[ws] = true
			fake.running[ws] = tc.healthy
			recordRoot(fake, ws, other)

			cmd, _ := newTestCmd()
			scope, agentsCfg := knownScope("alpha")
			err := launchWatchdog(cmd, fake, root, scope, agentsCfg)

			if hasOp(fake.ops, "KillSession "+ws) || opCount(fake.ops, "NewSession "+ws) != 0 {
				t.Errorf("another factory's watchdog must be neither killed nor replaced; ops=%v", fake.ops)
			}
			var foreign *session.ForeignSessionError
			if !errors.As(err, &foreign) || !strings.HasSuffix(err.Error(), "; watchdog not replaced") {
				t.Errorf("err = %v, want a ForeignSessionError ending \"; watchdog not replaced\"", err)
			}
		})
	}
}

func TestLaunchWatchdog_RootRecordWriteFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent bool
	}{{"operator", false}, {"agent_context", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			fake, _ := setupHermeticSessions(t)
			injected := errors.New("set-environment AF_ROOT failed")
			fake.setEnvErr["AF_ROOT"] = injected
			root := t.TempDir()
			var tx cmdTmux = fake
			if tc.agent {
				t.Setenv("AF_ROLE", "manager")
				t.Setenv("TMUX", "")
				tx = authKillGuard{fake}
			} else {
				t.Setenv("AF_ROLE", "")
				t.Setenv("TMUX", "")
			}
			ws := session.WatchdogSessionName()

			cmd, out := newTestCmd()
			scope, agentsCfg := knownScope("alpha")
			err := launchWatchdog(cmd, tx, root, scope, agentsCfg)

			newIdx := opIndex(fake.ops, "NewSession "+ws+" "+root)
			if newIdx < 0 {
				t.Fatalf("precondition: the watchdog session was not created; ops=%v", fake.ops)
			}
			if killIdx := opIndex(fake.ops, "KillSession "+ws); killIdx < newIdx {
				t.Errorf("a watchdog that could not record its root must be killed after creation (K4); ops=%v", fake.ops)
			}
			if opCount(fake.ops, "SendKeysDelayed "+ws) != 0 || strings.Contains(out.String(), "Started "+ws) {
				t.Errorf("no watchdog may start without a root record; ops=%v out=%q", fake.ops, out.String())
			}
			if !errors.Is(err, injected) {
				t.Errorf("err = %v, want it to wrap the failed record %v", err, injected)
			}
		})
	}
}

func TestLaunchDispatchSession_RootRecordWriteFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent bool
	}{{"operator", false}, {"agent_context", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			fake, _ := setupHermeticSessions(t)
			injected := errors.New("set-environment AF_ROOT failed")
			fake.setEnvErr["AF_ROOT"] = injected
			root := t.TempDir()
			var tx cmdTmux = fake
			if tc.agent {
				t.Setenv("AF_ROLE", "manager")
				t.Setenv("TMUX", "")
				tx = authKillGuard{fake}
			} else {
				t.Setenv("AF_ROLE", "")
				t.Setenv("TMUX", "")
			}

			cmd := &cobra.Command{}
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			err := launchDispatchSession(cmd, root, tx, 300)

			if !errors.Is(err, injected) || !strings.Contains(err.Error(), "recording factory root on "+dispatchSessionName) {
				t.Errorf("err = %v, want \"recording factory root on %s: ...\" wrapping %v", err, dispatchSessionName, injected)
			}
			newIdx := opIndex(fake.ops, "NewSession "+dispatchSessionName+" "+root)
			if newIdx < 0 {
				t.Fatalf("precondition: the dispatch session was not created; ops=%v", fake.ops)
			}
			if killIdx := opIndex(fake.ops, "KillSession "+dispatchSessionName); killIdx < newIdx {
				t.Errorf("a dispatcher that could not record its root must be killed after creation (K4, D10); ops=%v", fake.ops)
			}
			if opCount(fake.ops, "SendKeys "+dispatchSessionName) != 0 {
				t.Errorf("no dispatch loop may start without a root record; ops=%v", fake.ops)
			}
		})
	}
}

// --- af done terminateSession (PR-3) ---

func TestTerminateSession_ForeignSession_NotKilled(t *testing.T) {
	dir := t.TempDir()
	writeAFFile(t, dir, "factory.json", `{"type":"factory","version":1,"name":"test"}`)
	if err := os.MkdirAll(filepath.Join(dir, ".runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := writeForeignFactory(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("TMUX", "")
	sid := "af-test-" + hashName(t.Name()) + "-worker"
	fake := installFakeTmuxPresent(t, sid)
	recordRoot(fake, sid, other)

	_, stderr := captureOutErr(t, func() { terminateSession(sid, dir, dir) })

	if hasOp(fake.ops, "KillSession "+sid) {
		t.Errorf("af done killed another factory's same-named session; ops=%v", fake.ops)
	}
	if _, err := os.Stat(filepath.Join(dir, ".runtime", "last_termination")); !os.IsNotExist(err) {
		t.Errorf("a skipped termination must leave no last_termination record (stat err %v)", err)
	}
	if !strings.Contains(stderr, "warning: auto-terminate skipped: ") {
		t.Errorf("stderr = %q, want the auto-terminate skipped warning", stderr)
	}
}
