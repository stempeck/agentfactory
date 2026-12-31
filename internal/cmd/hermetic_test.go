package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/session"
)

// fakeTmux is the single hermetic tmux double for issue #309 Phase 2. It
// satisfies BOTH the internal/session tmuxClient (13 methods, incl. the #412
// Phase-4 ShowOption read-back) and the internal/cmd cmdTmux (13 methods, incl. the
// #541 K2 CurrentSessionName and the #822 K3 AttachedClients) seam interfaces — the 21-method distinct union — recording
// every would-be op in order and returning benign values. It performs NO real I/O, never sleeps, and never shells out; a
// default-suite test that installs it via setupHermeticSessions cannot reach the
// real tmux server.
//
// Per-session liveness is configurable so later phases can drive both the
// healthy (skip) and dead (kill+relaunch) watchdog branches:
//   - present       drives HasSession      (default: absent -> (false, nil))
//   - paneCommand    drives GetPaneCommand  (default: "" -> ("", nil))
//   - running        drives IsAgentRunning  (default: false)
//   - claudeRunning  drives IsClaudeRunning (default: false)
//   - currentSession drives CurrentSessionName (default: "" -> ("", nil)); Phase 5's
//     signal matrix sets it to an af-identity vs a non-af session name (K2)
//   - attachedClients    drives AttachedClients (default: 0 -> (0, nil))
//   - attachedClientsErr drives the AttachedClients probe-fault path (#822 RL-16 fails closed)
type fakeTmux struct {
	ops            []string
	present        map[string]bool
	hasSessionErr  map[string]error // session -> error HasSession returns (drives the fail-closed probe-fault path)
	paneCommand    map[string]string
	running        map[string]bool
	claudeRunning  map[string]bool
	env            map[string]map[string]string // session -> key -> value (K9b GetEnvironment)
	currentSession string                       // spoofed self-session name (K2 CurrentSessionName)
	// ownerRoot answers an AF_ROOT read on a present session with no stored value, so a test
	// factory owns the sessions it finds without every test seeding a record.
	ownerRoot string
	setEnvErr map[string]error // key -> error SetEnvironment returns for that key
	getEnvErr error

	attachedClients    map[string]int
	attachedClientsErr map[string]error
}

func newFakeTmux() *fakeTmux {
	return &fakeTmux{
		present:       map[string]bool{},
		hasSessionErr: map[string]error{},
		paneCommand:   map[string]string{},
		running:       map[string]bool{},
		claudeRunning: map[string]bool{},
		env:           map[string]map[string]string{},
		setEnvErr:     map[string]error{},

		attachedClients:    map[string]int{},
		attachedClientsErr: map[string]error{},
	}
}

func (f *fakeTmux) record(op string) { f.ops = append(f.ops, op) }

// --- methods shared by tmuxClient and cmdTmux ---

func (f *fakeTmux) HasSession(name string) (bool, error) {
	f.record("HasSession " + name)
	if err := f.hasSessionErr[name]; err != nil {
		return false, err
	}
	return f.present[name], nil
}

func (f *fakeTmux) NewSession(name, workDir string) error {
	f.record(fmt.Sprintf("NewSession %s %s", name, workDir))
	return nil
}

func (f *fakeTmux) NewSessionWithCommand(name, workDir, command string) error {
	f.record(fmt.Sprintf("NewSessionWithCommand %s %s %s", name, workDir, command))
	return nil
}

func (f *fakeTmux) KillSession(name string) error {
	f.record("KillSession " + name)
	return nil
}

func (f *fakeTmux) SendKeysDelayed(sess, keys string, delayMs int) error {
	f.record(fmt.Sprintf("SendKeysDelayed %s %s %d", sess, keys, delayMs))
	return nil
}

func (f *fakeTmux) SetEnvironment(sess, key, value string) error {
	f.record(fmt.Sprintf("SetEnvironment %s %s=%s", sess, key, value))
	if err := f.setEnvErr[key]; err != nil {
		return err
	}
	if f.env[sess] == nil {
		f.env[sess] = map[string]string{}
	}
	f.env[sess][key] = value
	return nil
}

// GetEnvironment strips one leading "=" because the ownership read uses tmux's exact-match
// target form, while sessions are seeded and recorded by bare name.
func (f *fakeTmux) GetEnvironment(sess, key string) (string, error) {
	sess = strings.TrimPrefix(sess, "=")
	f.record(fmt.Sprintf("GetEnvironment %s %s", sess, key))
	if f.getEnvErr != nil {
		return "", f.getEnvErr
	}
	if v, ok := f.env[sess][key]; ok {
		return v, nil
	}
	if key == "AF_ROOT" && f.present[sess] {
		return f.ownerRoot, nil
	}
	return "", nil
}

// --- tmuxClient-only methods ---

func (f *fakeTmux) SetOption(sess, name, value string) error {
	f.record(fmt.Sprintf("SetOption %s %s=%s", sess, name, value))
	return nil
}

// ShowOption models a successful apply for this no-op recorder fake: it returns
// "on" so the Issue #412 best-effort mouse read-back in Manager.Start() stays
// silent on the cmd-side hermetic paths (a return of "" would trip the warning).
func (f *fakeTmux) ShowOption(sess, name string) (string, error) {
	f.record(fmt.Sprintf("ShowOption %s %s", sess, name))
	return "on", nil
}

func (f *fakeTmux) IsClaudeRunning(sess string) bool {
	f.record("IsClaudeRunning " + sess)
	return f.claudeRunning[sess]
}

func (f *fakeTmux) WaitForShellReady(sess string, timeout time.Duration) error {
	f.record("WaitForShellReady " + sess)
	return nil
}

func (f *fakeTmux) WaitForCommand(sess string, excludeCommands []string, timeout time.Duration) error {
	f.record("WaitForCommand " + sess)
	return nil
}

func (f *fakeTmux) AcceptBypassPermissionsWarning(sess string) error {
	f.record("AcceptBypassPermissionsWarning " + sess)
	return nil
}

func (f *fakeTmux) NudgeSession(sess, message string) error {
	f.record(fmt.Sprintf("NudgeSession %s %s", sess, message))
	return nil
}

func (f *fakeTmux) SendKeysRaw(sess, keys string) error {
	f.record(fmt.Sprintf("SendKeysRaw %s %s", sess, keys))
	return nil
}

// --- cmdTmux-only methods ---

func (f *fakeTmux) IsAvailable() bool {
	f.record("IsAvailable")
	return true
}

func (f *fakeTmux) SendKeys(sess, keys string) error {
	f.record(fmt.Sprintf("SendKeys %s %s", sess, keys))
	return nil
}

func (f *fakeTmux) GetPaneCommand(sess string) (string, error) {
	f.record("GetPaneCommand " + sess)
	return f.paneCommand[sess], nil
}

func (f *fakeTmux) IsAgentRunning(sess string, expectedPaneCommands ...string) bool {
	f.record("IsAgentRunning " + sess)
	return f.running[sess]
}

func (f *fakeTmux) CurrentSessionName() (string, error) {
	f.record("CurrentSessionName")
	return f.currentSession, nil
}

func (f *fakeTmux) AttachedClients(sess string) (int, error) {
	f.record("AttachedClients " + sess)
	if err := f.attachedClientsErr[sess]; err != nil {
		return 0, err
	}
	return f.attachedClients[sess], nil
}

// Compile-time proofs: the SINGLE fake satisfies BOTH seam surfaces. The session
// side uses the exported alias because session.tmuxClient is unexported.
var _ cmdTmux = (*fakeTmux)(nil)
var _ session.TmuxForTest = (*fakeTmux)(nil)

// hashName derives a short, deterministic hex tag from a test name so the
// per-test namespace is stable across reruns and collision-free without
// t.Parallel. Derived from t.Name() (never rand/clock) per ADR-018: the seam is
// set directly, never read from the environment.
func hashName(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])[:8]
}

// setupHermeticSessions swaps ALL FOUR seams to a per-test hermetic substrate
// and returns the recording fake plus the in-memory issue store:
//   - sessionPrefixFn -> "af-test-<hex>-" (hex = sha256(t.Name())[:8])
//   - newManagerTmux  -> the fake (via the internal/session exported hook)
//   - newCmdTmux      -> the same fake
//   - newIssueStore   -> memstore (via installMemStore)
//
// Every swap is reverted via t.Cleanup (LIFO). Call this AFTER any t.TempDir()
// so the seam restores run before the temp-dir delete (design R-7). The
// helper-using test MUST NOT call t.Parallel — the seams are package globals.
//
// It also points CLAUDE_CONFIG_DIR at an empty per-test temp dir when the test has not
// set one (D52): TestMain's tmuxisolation.Setup wipes the CLAUDE_* family, so
// claudeConfigDir() would otherwise read the developer's real ~/.claude, whose
// enabledPlugins the user-scope detector in af up reports. A caller's own fixture wins.
func setupHermeticSessions(t *testing.T) (*fakeTmux, *memstore.Store) {
	t.Helper()
	if os.Getenv(claudeConfigDirEnv) == "" {
		t.Setenv(claudeConfigDirEnv, t.TempDir())
	}
	fake := newFakeTmux()
	prefix := "af-test-" + hashName(t.Name()) + "-"

	// internal/cmd cannot assign session's unexported sessionPrefixFn /
	// newManagerTmux, so it redirects them through the exported session hook.
	restoreSession := session.InstallHermeticForTest(prefix, func() session.TmuxForTest { return fake })
	t.Cleanup(restoreSession)

	origCmdTmux := newCmdTmux
	newCmdTmux = func() cmdTmux { return fake }
	t.Cleanup(func() { newCmdTmux = origCmdTmux })

	store := installMemStore(t)

	return fake, store
}

func TestSetupHermeticSessions(t *testing.T) {
	fake, store := setupHermeticSessions(t)
	if store == nil {
		t.Fatal("setupHermeticSessions returned a nil memstore")
	}

	// Names resolve under the per-test namespace, never the production name.
	wd := session.WatchdogSessionName()
	if !strings.HasPrefix(wd, "af-test-") {
		t.Fatalf("WatchdogSessionName() = %q, want an af-test-<hex>- prefix", wd)
	}
	if wd == "af-watchdog" {
		t.Fatalf("WatchdogSessionName() leaked the production name %q", wd)
	}

	// The namespace is deterministic from t.Name() (no rand/clock).
	wantPrefix := "af-test-" + hashName(t.Name()) + "-"
	if !strings.HasPrefix(wd, wantPrefix) {
		t.Fatalf("namespace not deterministic: %q lacks prefix %q", wd, wantPrefix)
	}

	// A cmdTmux op records against the af-test name, never a production name.
	tm := newCmdTmux()
	if err := tm.NewSession(wd, "/root"); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if _, err := tm.HasSession(session.DispatchSessionName()); err != nil {
		t.Fatalf("HasSession: %v", err)
	}
	if len(fake.ops) == 0 {
		t.Fatal("fake recorded no ops")
	}
	for _, op := range fake.ops {
		if strings.Contains(op, "af-watchdog") || strings.Contains(op, "af-dispatch") {
			t.Fatalf("recorded op targets a production session name: %q", op)
		}
	}
	foundTestNS := false
	for _, op := range fake.ops {
		if strings.Contains(op, "af-test-") {
			foundTestNS = true
			break
		}
	}
	if !foundTestNS {
		t.Fatalf("no recorded op targeted the af-test- namespace; ops=%v", fake.ops)
	}

	// Liveness is configurable and defaults to absent.
	if ok, _ := fake.HasSession("af-test-probe"); ok {
		t.Fatal("an unset session must default to absent")
	}
	fake.present["af-test-probe"] = true
	if ok, _ := fake.HasSession("af-test-probe"); !ok {
		t.Fatal("present[...]=true must make HasSession return true")
	}
}

// TestSetupHermeticSessions_ClaudeConfigDirIsEmptyTempDir (D52, spec L866-867): TestMain's
// tmuxisolation.Setup wipes the CLAUDE_* family, so without the helper claudeConfigDir() falls
// back to the developer's real ~/.claude and the user-scope detector wired into af up would read
// its enabledPlugins. setupHermeticSessions points CLAUDE_CONFIG_DIR at an empty per-test temp
// dir. ("Not the real one" is judged against HOME/.claude, not HOME: TMPDIR itself may live
// under HOME, e.g. ~/.cache.)
func TestSetupHermeticSessions_ClaudeConfigDirIsEmptyTempDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	realClaude := filepath.Join(home, ".claude")
	within := func(path, dir string) bool {
		rel, err := filepath.Rel(dir, path)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}

	setupHermeticSessions(t)

	dir := os.Getenv(claudeConfigDirEnv)
	if dir == "" {
		t.Fatalf("setupHermeticSessions must point %s at an empty temp dir (D52); it is unset, so claudeConfigDir() reads %s", claudeConfigDirEnv, claudeConfigDir())
	}
	if got := claudeConfigDir(); got != dir {
		t.Errorf("claudeConfigDir() = %q, want the hermetic %s %q", got, claudeConfigDirEnv, dir)
	}
	if home != "" && within(dir, realClaude) {
		t.Errorf("%s = %q is the developer's real Claude config dir %s", claudeConfigDirEnv, dir, realClaude)
	}
	if !within(dir, os.TempDir()) {
		t.Errorf("%s = %q must be a temp dir under %s", claudeConfigDirEnv, dir, os.TempDir())
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("%s = %q must name an existing directory (err %v)", claudeConfigDirEnv, dir, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("%s = %q must be empty; entries %v (err %v)", claudeConfigDirEnv, dir, entries, err)
	}
	scope, err := readClaudeUserScope()
	if err != nil || len(scope.Plugins) != 0 || scope.HasHooks {
		t.Errorf("the user-scope reader must see nothing under the hermetic dir; scope=%+v err=%v", scope, err)
	}
}

// TestSetupHermeticSessions_KeepsCallerClaudeConfigDir is protective for D52: a test that pins its
// own CLAUDE_CONFIG_DIR fixture before calling the helper (the detector and install tests do)
// keeps it; the helper only fills an unset value.
func TestSetupHermeticSessions_KeepsCallerClaudeConfigDir(t *testing.T) {
	fixture := t.TempDir()
	t.Setenv(claudeConfigDirEnv, fixture)

	setupHermeticSessions(t)

	if got := os.Getenv(claudeConfigDirEnv); got != fixture {
		t.Errorf("setupHermeticSessions replaced the caller's %s fixture %q with %q", claudeConfigDirEnv, fixture, got)
	}
}
