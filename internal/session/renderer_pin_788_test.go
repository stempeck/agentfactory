package session

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
)

const (
	pin788DisableAlt  = "CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN"
	pin788SessionKind = "CLAUDE_CODE_SESSION_KIND"
)

var pin788Want = map[string]string{pin788DisableAlt: "'1'", pin788SessionKind: "''"}

// pin788HostileAmbient is what a pane can inherit from the tmux global env: Claude Code's own
// background-session marker and an opted-out renderer.
var pin788HostileAmbient = []string{pin788DisableAlt + "=0", pin788SessionKind + "=bg"}

func pin788ExportSegment(t *testing.T, line string) string {
	t.Helper()
	i := strings.Index(line, " && ")
	if i < 0 {
		t.Fatalf("launch line has no ` && ` after its export segment:\n%s", line)
	}
	return line[:i]
}

func pin788LastAssignment(segment, key string) (string, bool) {
	all := regexp.MustCompile(`(?:^| )`+regexp.QuoteMeta(key)+`=('[^']*')`).FindAllStringSubmatch(segment, -1)
	if len(all) == 0 {
		return "", false
	}
	return all[len(all)-1][1], true
}

func pin788AssertExportSegment(t *testing.T, line string) {
	t.Helper()
	segment := pin788ExportSegment(t, line)
	for _, key := range []string{pin788DisableAlt, pin788SessionKind} {
		got, ok := pin788LastAssignment(segment, key)
		if !ok {
			t.Errorf("launch line does not pin the renderer: export segment has no %s assignment (want %s=%s):\n%s", key, key, pin788Want[key], line)
			continue
		}
		if got != pin788Want[key] {
			t.Errorf("the export segment's last %s assignment is %s, want %s (af's pin must be the one that wins):\n%s", key, got, pin788Want[key], line)
		}
	}
}

// pin788Received runs everything before the claude literal under bash, from an ambient env that
// opts out of the classic renderer, and returns the env the claude process would be exec'd with.
func pin788Received(t *testing.T, line string) map[string]string {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH; skipping the received-env check")
	}
	cut := strings.LastIndex(line, " && claude ")
	if cut < 0 {
		t.Fatalf("launch line has no ` && claude ` segment:\n%s", line)
	}
	cmd := exec.Command("bash", "-c", line[:cut]+" && env")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, pin788HostileAmbient...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running the launch line's env segments: %v\n%s\nline: %s", err, out, line)
	}
	env := map[string]string{}
	for _, kv := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

func pin788AssertReceived(t *testing.T, line string) {
	t.Helper()
	env := pin788Received(t, line)
	if got := env[pin788DisableAlt]; got != "1" {
		t.Errorf("claude would receive %s=%q, want \"1\" (the launch line must beat the ambient opt-out):\n%s", pin788DisableAlt, got, line)
	}
	if got := env[pin788SessionKind]; got != "" {
		t.Errorf("claude would receive %s=%q, want empty (bg outranks the renderer pin):\n%s", pin788SessionKind, got, line)
	}
}

// TestBuildStartupCommand_PinsClassicRendererOnEveryShape pins KR-1 / D1, D1b, D17: every launch
// shape exports DISABLE_ALTERNATE_SCREEN='1' and an empty SESSION_KIND after every profile export, and
// no integration copy of either key reaches the line.
func TestBuildStartupCommand_PinsClassicRendererOnEveryShape(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(m *Manager)
		check func(t *testing.T, line string)
	}{
		{name: "bare"},
		{name: "initial_prompt", setup: func(m *Manager) { m.SetInitialPrompt("af prime") }},
		{
			name: "model_env_profile_opting_out",
			setup: func(m *Manager) {
				m.c.ModelEnv = []config.EnvVar{
					{Key: "ANTHROPIC_MODEL", Value: "claude-opus-4"},
					{Key: pin788DisableAlt, Value: "0"},
					{Key: pin788SessionKind, Value: "bg"},
				}
			},
		},
		{
			name: "legacy_entry_model_fields",
			setup: func(m *Manager) {
				m.agentEntry.Model = "claude-sonnet-4"
				m.agentEntry.BaseURL = "http://127.0.0.1:4000"
				m.agentEntry.AuthToken = "local-token"
			},
		},
		{name: "launch_kind_respawn", setup: func(m *Manager) { m.c.LaunchKind = "respawn" }},
		{
			name:  "universe_unset_segment",
			setup: func(m *Manager) { m.c.ModelKeyUniverse = []string{universeTestKey} },
			check: func(t *testing.T, line string) {
				if !hasUnsetToken(line, universeTestKey) {
					t.Fatalf("fixture did not produce the unset segment this row exists for:\n%s", line)
				}
			},
		},
		{
			name: "build_host",
			setup: func(m *Manager) {
				m.c.BuildHost = &config.BuildHostConfig{Mode: "ssh", Host: "mac.local", User: "builder", MountPath: "/mnt"}
			},
		},
		{
			name: "integration_env_hostile_copies",
			setup: func(m *Manager) {
				m.c.IntegrationEnv = []config.EnvVar{
					{Key: pin788DisableAlt, Value: "0"},
					{Key: pin788SessionKind, Value: "bg"},
					{Key: "ACME_INT_A", Value: "v"},
				}
			},
			check: func(t *testing.T, line string) {
				indexOrFail(t, line, " ACME_INT_A='v'")
				for _, key := range []string{pin788DisableAlt, pin788SessionKind} {
					if n := p724cAssignments(line, key); n != 1 {
						t.Errorf("%s assigned %d times, want exactly once (af's own; the integration copy must not be emitted):\n%s", key, n, line)
					}
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := integrationTestManager()
			if tc.setup != nil {
				tc.setup(m)
			}
			line := startupLine(t, m)
			if tc.check != nil {
				tc.check(t, line)
			}
			pin788AssertExportSegment(t, line)
			pin788AssertReceived(t, line)
			assertShellParses(t, respawnPrefix+line)
		})
	}
}

// TestStart_LaunchLineTypedIntoPanePinsRenderer pins KR-1 / D17 on the start path: the line Start
// types carries the pin, and the launch line is its single emitter (never the tmux session env).
func TestStart_LaunchLineTypedIntoPanePinsRenderer(t *testing.T) {
	mgr, fake := startMouseAgent(t, nil)
	if err := mgr.Start(); err != nil {
		t.Fatalf("Start: unexpected error: %v", err)
	}
	sess := mgr.SessionID()
	line := sentLine(t, fake.ops, sess)
	pin788AssertExportSegment(t, line)
	pin788AssertReceived(t, line)
	assertNoTmuxEnvKey(t, fake.ops, sess, pin788DisableAlt)
	assertNoTmuxEnvKey(t, fake.ops, sess, pin788SessionKind)
}

// TestUniverseHygiene_NeverUnsetsRendererPin pins D17: a profile-key universe that names the pin
// keys never emits `unset` for them, so the export survives to the claude exec.
func TestUniverseHygiene_NeverUnsetsRendererPin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		modelEnv []config.EnvVar
	}{
		{"no_profile", nil},
		{"profile_without_the_keys", []config.EnvVar{{Key: "ANTHROPIC_MODEL", Value: "claude-opus-4"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, fake := startMouseAgent(t, nil)
			mgr.c.ModelEnv = tc.modelEnv
			mgr.c.ModelKeyUniverse = []string{"ANTHROPIC_MODEL", pin788DisableAlt, pin788SessionKind, universeTestKey}
			if err := mgr.Start(); err != nil {
				t.Fatalf("Start: unexpected error: %v", err)
			}
			line := sentLine(t, fake.ops, mgr.SessionID())
			if !hasUnsetToken(line, universeTestKey) {
				t.Fatalf("fixture did not produce the universe unset segment:\n%s", line)
			}
			for _, key := range []string{pin788DisableAlt, pin788SessionKind} {
				if hasUnsetToken(line, key) {
					t.Errorf("the universe hygiene emits `unset %s`, wiping af's renderer pin:\n%s", key, line)
				}
			}
			pin788AssertExportSegment(t, line)
			pin788AssertReceived(t, line)
			assertShellParses(t, respawnPrefix+line)
		})
	}
}

// TestStaleTmuxEnvKeys_IncludesRendererPin pins D17: the pin keys are af-owned, so a respawn
// scrubs any tmux session-env copy of them.
func TestStaleTmuxEnvKeys_IncludesRendererPin(t *testing.T) {
	keys := p724d1ScrubKeys(t, LaunchContributions{})
	for _, key := range []string{pin788DisableAlt, pin788SessionKind} {
		if !slices.Contains(keys, key) {
			t.Errorf("StaleTmuxEnvKeys lacks %s, so a stale tmux session-env copy survives every recycle\nset: %v", key, keys)
		}
	}
}
