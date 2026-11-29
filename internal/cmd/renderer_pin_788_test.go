package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// c788HostilePaneEnv is what a pane can inherit from the tmux global env of whoever started the
// server: Claude's background-session marker, a falsy pin and the fullscreen opt-in.
var c788HostilePaneEnv = []string{
	"CLAUDE_CODE_SESSION_KIND=bg",
	"CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=0",
	"CLAUDE_CODE_NO_FLICKER=1",
}

// c788ExecWithAmbient runs the line like k14Fixture.exec, but inside a pane environment that already
// carries the given variables, so the assertion reads what the line leaves the process after it
// overrides (or fails to override) what the pane inherited.
func c788ExecWithAmbient(t *testing.T, fx *k14Fixture, line string, ambient ...string) map[string]string {
	t.Helper()
	if line == "" {
		t.Fatal("no launch line was captured; the path never reached the emitter")
	}
	out := t.TempDir()
	c := exec.Command("bash", "-c", line)
	c.Dir = fx.agentDir
	c.Env = append([]string{"PATH=" + fx.stubDir + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + fx.home, "K14_OUT=" + out}, ambient...)
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("bash -c <line>: %v\n%s\nline: %s", err, b, line)
	}
	envData, err := os.ReadFile(filepath.Join(out, "env"))
	if err != nil {
		t.Fatalf("the stub claude never ran (%v); line: %s", err, line)
	}
	env := map[string]string{}
	for _, kv := range strings.Split(strings.TrimRight(string(envData), "\n"), "\n") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

func c788AssertClassicRenderer(t *testing.T, env map[string]string, line string) {
	t.Helper()
	if v, ok := env["CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN"]; v != "1" {
		t.Errorf("the launched claude saw CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=%q (set %v), want \"1\"\nline: %s", v, ok, line)
	}
	if v := env["CLAUDE_CODE_SESSION_KIND"]; v != "" {
		t.Errorf("the launched claude saw CLAUDE_CODE_SESSION_KIND=%q, want empty (not a background session)\nline: %s", v, line)
	}
}

// TestLaunchContributionsParity_RendererPinnedOnEveryPath pins KR-1 (D1, D1b, D17): start, dispatch and
// both relaunch shapes hand the process the classic renderer, and the line beats a hostile pane env.
func TestLaunchContributionsParity_RendererPinnedOnEveryPath(t *testing.T) {
	fx := newK14Fixture(t)
	fake, _ := setupHermeticSessions(t)
	paths := []struct {
		name   string
		launch k14Launch
	}{
		{"up", fx.up(t, fake)},
		{"sling", fx.sling(t, fake, "")},
		{"respawn_watchdog", fx.respawn(t, false)},
		{"respawn_handoff", fx.respawn(t, true)},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			if p.launch.err != nil {
				t.Fatalf("launch failed: %v\n%s", p.launch.err, p.launch.output)
			}
			t.Run("clean_env", func(t *testing.T) {
				c788AssertClassicRenderer(t, fx.exec(t, p.launch.line).env, p.launch.line)
			})
			t.Run("hostile_pane_env", func(t *testing.T) {
				env := c788ExecWithAmbient(t, fx, p.launch.line, c788HostilePaneEnv...)
				if env["CLAUDE_CODE_NO_FLICKER"] != "1" {
					t.Fatalf("the hostile pane env never reached the launched claude (NO_FLICKER=%q); the leg proves nothing", env["CLAUDE_CODE_NO_FLICKER"])
				}
				c788AssertClassicRenderer(t, env, p.launch.line)
			})
		})
	}
}
