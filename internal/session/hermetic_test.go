package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
)

// fakeTmux mirrors the canonical hermetic fake in internal/cmd/hermetic_test.go.
// Go does NOT compile _test.go symbols into a package's importable surface, so
// internal/session cannot import the cmd-side fake; this is the documented
// duplicate the design permits (Round-2 LOW-1: "ONE fake; accept documented
// duplication only if cross-package visibility makes a single shared type
// impossible"). It implements the cmd twin's union plus the session-only
// ShowOption read-back (Issue #412 Phase 4) and configurable liveness fields; here
// it is consumed as a tmuxClient. Like its twin, it records ops and performs NO
// real I/O, never sleeps, and never shells out.
type fakeTmux struct {
	ops           []string
	present       map[string]bool
	paneCommand   map[string]string
	running       map[string]bool
	claudeRunning map[string]bool
	// currentSession mirrors the cmd twin's spoofable self-session field (K2
	// CurrentSessionName); unused by the session seam, kept for byte-mirror fidelity.
	currentSession string
	// optionVals records the value of each set option (key: sess+"\x00"+name) so
	// ShowOption can read it back, modelling a successful apply by default.
	optionVals map[string]string
	// suppressOption[name]=true makes SetOption record the op but NOT store the
	// value, simulating a silent apply failure so the #412 read-back warning fires.
	suppressOption map[string]bool
	// env holds what SetEnvironment stored (session -> key -> value). ownerRoot answers an
	// AF_ROOT read on a present session with no stored value, so a test Manager owns the
	// sessions it finds without every test seeding a record.
	env       map[string]map[string]string
	ownerRoot string
	setEnvErr map[string]error // key -> error SetEnvironment returns for that key
	getEnvErr error
}

func newFakeTmux() *fakeTmux {
	return &fakeTmux{
		present:        map[string]bool{},
		paneCommand:    map[string]string{},
		running:        map[string]bool{},
		claudeRunning:  map[string]bool{},
		optionVals:     map[string]string{},
		suppressOption: map[string]bool{},
		env:            map[string]map[string]string{},
		setEnvErr:      map[string]error{},
	}
}

func (f *fakeTmux) record(op string) { f.ops = append(f.ops, op) }

// --- methods shared by tmuxClient and cmdTmux ---

func (f *fakeTmux) HasSession(name string) (bool, error) {
	f.record("HasSession " + name)
	return f.present[name], nil
}

func (f *fakeTmux) NewSession(name, workDir string) error {
	f.record(fmt.Sprintf("NewSession %s %s", name, workDir))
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
	if !f.suppressOption[name] {
		f.optionVals[sess+"\x00"+name] = value
	}
	return nil
}

func (f *fakeTmux) ShowOption(sess, name string) (string, error) {
	f.record(fmt.Sprintf("ShowOption %s %s", sess, name))
	return f.optionVals[sess+"\x00"+name], nil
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

// --- cmdTmux-only methods (unused here; kept identical to the cmd twin) ---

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

// CurrentSessionName mirrors the cmd twin's #541 K2 method to keep the two fakes a
// byte-mirror. The session tmuxClient seam does not require it in Phase 1; it is kept
// here only so the documented duplication stays in lockstep.
func (f *fakeTmux) CurrentSessionName() (string, error) {
	f.record("CurrentSessionName")
	return f.currentSession, nil
}

// Compile-time proof: the session-side fake satisfies the session tmuxClient seam.
var _ tmuxClient = (*fakeTmux)(nil)

// hashName derives a deterministic hex tag from a test name (see the cmd twin).
func hashName(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])[:8]
}

// installHermeticSession redirects the two session seams to a per-test namespace
// + the fake, reverting via t.Cleanup. Session-package tests use this directly;
// internal/cmd reaches the same redirect through the exported InstallHermeticForTest.
func installHermeticSession(t *testing.T) *fakeTmux {
	t.Helper()
	fake := newFakeTmux()
	prefix := "af-test-" + hashName(t.Name()) + "-"
	restore := InstallHermeticForTest(prefix, func() TmuxForTest { return fake })
	t.Cleanup(restore)
	return fake
}

func TestInstallHermeticForTest(t *testing.T) {
	fake := installHermeticSession(t)

	wd := WatchdogSessionName()
	if !strings.HasPrefix(wd, "af-test-") {
		t.Fatalf("WatchdogSessionName() = %q, want an af-test-<hex>- prefix", wd)
	}
	if wd == "af-watchdog" {
		t.Fatalf("WatchdogSessionName() leaked the production name %q", wd)
	}

	// NewManager must use the redirected newManagerTmux (i.e. the hermetic fake).
	m := newTestManager("/root", "manager", config.AgentEntry{})
	if _, ok := m.tmux.(*fakeTmux); !ok {
		t.Fatalf("NewManager did not use the hermetic fake; got %T", m.tmux)
	}
	if m.tmux.(*fakeTmux) != fake {
		t.Fatal("NewManager used a different fake instance than the one installed")
	}
}

// newTestManager is NewManager plus empty contributions, so a test that is not about the composer
// can Start and build a line without the nil refusal standing in its way.
func newTestManager(factoryRoot, agentName string, entry config.AgentEntry) *Manager {
	m := NewManager(factoryRoot, agentName, entry)
	m.SetLaunchContributions(&LaunchContributions{})
	if fake, ok := m.tmux.(*fakeTmux); ok {
		fake.ownerRoot = factoryRoot
	}
	return m
}

func startupLine(t *testing.T, m *Manager) string {
	t.Helper()
	line, err := m.BuildStartupCommand()
	if err != nil {
		t.Fatalf("BuildStartupCommand: %v", err)
	}
	return line
}

// assertNoTmuxEnvKey fails if Start wrote key into the session's tmux environment. tmux carries only
// the identity quintet, so a config-derived value there would be a second emitter the launch line
// can disagree with.
func assertNoTmuxEnvKey(t *testing.T, ops []string, sess, key string) {
	t.Helper()
	for _, op := range ops {
		if strings.HasPrefix(op, "SetEnvironment "+sess+" "+key+"=") {
			t.Errorf("Start wrote %s into the tmux env (%q); it belongs on the launch line only", key, op)
		}
	}
}

// sentLine returns the launch line Start typed into sess's pane.
func sentLine(t *testing.T, ops []string, sess string) string {
	t.Helper()
	prefix := "SendKeysDelayed " + sess + " "
	for _, op := range ops {
		if rest, ok := strings.CutPrefix(op, prefix); ok {
			return rest[:strings.LastIndex(rest, " ")]
		}
	}
	t.Fatalf("Start typed no launch line into %s; ops=%v", sess, ops)
	return ""
}
