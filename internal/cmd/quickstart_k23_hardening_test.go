package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// This file pins sudo -n hardening at the two npm-install sibling sites, the codex-install sudo
// that must stay untouched, and the exact-match (`-t =name`) form at every litellm and telemetry
// has-session site: a bare `-t name` is a prefix match, so a session named telemetry-foo would
// answer for the backend.

func quickstartScriptContent(t *testing.T) string {
	t.Helper()
	root := findModuleRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "quickstart.sh"))
	if err != nil {
		t.Fatalf("reading quickstart.sh: %v", err)
	}
	return string(data)
}

// has-session -t =litellm sites: _write_codex_compat_module's restart guard, _reconcile_gateway's
// two probes, and the generated gateway-relaunch.sh's session check, which it repeats under its
// launch lock. Pinned exactly so a new site is a deliberate, reviewed change.
func TestQuickstartLitellmHasSessionUsesExactMatchCount(t *testing.T) {
	content := quickstartScriptContent(t)
	got := strings.Count(content, "has-session -t =litellm")
	if got != 5 {
		t.Errorf("has-session -t =litellm count = %d, want 5 (the compat-module restart guard, _reconcile_gateway's two probes, the relaunch script's check and its repeat under the lock)", got)
	}
}

// Every privileged npm global install goes through _npm_install_pinned, which installs only a
// digest-verified local tarball and uses `sudo -n` (never a password prompt) for a root-owned
// prefix.
func TestQuickstartSudoNpmInstallHardened(t *testing.T) {
	content := quickstartScriptContent(t)
	pinned := topLevelShellFunction(content, "_npm_install_pinned")
	if pinned == "" {
		t.Fatal("_npm_install_pinned() is not defined at top level")
	}
	if got := strings.Count(pinned, "sudo -n npm install"); got < 1 {
		t.Errorf("_npm_install_pinned() has %d `sudo -n npm install` lines, want >= 1", got)
	}
	if got, inside := strings.Count(content, "sudo -n npm install"), strings.Count(pinned, "sudo -n npm install"); got != inside {
		t.Errorf("%d `sudo -n npm install` occurrence(s) sit outside _npm_install_pinned()", got-inside)
	}
	if m := regexp.MustCompile(`sudo\s+npm\b`).FindAllString(content, -1); len(m) != 0 {
		t.Errorf("quickstart.sh has %d bare `sudo npm` call(s); sudo must always be `sudo -n`", len(m))
	}
	outside := strings.Replace(content, pinned, "", 1)
	for _, line := range strings.Split(outside, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if regexp.MustCompile(`(^|[\s;&|(])npm\s+install\s+-g\b`).MatchString(line) {
			t.Errorf("an `npm install -g` invocation sits outside _npm_install_pinned(): %s", strings.TrimSpace(line))
		}
	}
}

// The codex CLI is installed through _npm_install_pinned, never by a registry-spec `npm install -g
// @openai/codex` (sudo'd or not). _npm_install_pinned decides the sudo route with `sudo -n true`
// BEFORE it reaches `sudo -n npm install -g`, so an infeasible route never prompts.
func TestQuickstartCodexInstallSudoIsHardened(t *testing.T) {
	content := quickstartScriptContent(t)
	for _, banned := range []string{"sudo -n npm install -g @openai/codex", "sudo npm install -g @openai/codex"} {
		if strings.Contains(content, banned) {
			t.Errorf("quickstart.sh still installs codex from the registry by name: %q", banned)
		}
	}
	install := extractShellFunction(content, "_install_codex")
	if install == "" {
		t.Fatal("could not extract the nested _install_codex() from quickstart.sh")
	}
	if !strings.Contains(install, "_npm_install_pinned @openai/codex") {
		t.Errorf("_install_codex() does not call `_npm_install_pinned @openai/codex`; body:\n%s", install)
	}
	pinned := topLevelShellFunction(content, "_npm_install_pinned")
	probe, sudoInstall := strings.Index(pinned, "sudo -n true"), strings.Index(pinned, "sudo -n npm install -g")
	if probe < 0 || sudoInstall < 0 || probe > sudoInstall {
		t.Errorf("_npm_install_pinned() must probe `sudo -n true` before its `sudo -n npm install -g` (probe at %d, install at %d)", probe, sudoInstall)
	}
}

// The telemetry has-session sites use the exact form: the generated relaunch.sh's session check
// and its repeat under the launch lock, and setup_telemetry's two checks. A prefix match would let
// any session whose name starts with "telemetry" stop the backend from relaunching.
func TestQuickstartTelemetryHasSessionSitesUseExactMatch(t *testing.T) {
	content := quickstartScriptContent(t)
	if got := strings.Count(content, "has-session -t telemetry"); got != 0 {
		t.Errorf("has-session -t telemetry (prefix form) count = %d, want 0", got)
	}
	if got := strings.Count(content, "has-session -t =telemetry"); got != 4 {
		t.Errorf("has-session -t =telemetry count = %d, want 4 (the relaunch script's check and its repeat under the lock, "+
			"setup_telemetry's two checks)", got)
	}
}

// AC #4 (bash -n stays clean) is already pinned by TestQuickstartScriptIsSyntacticallyValidBash
// (quickstart_provisioning_shape_test.go) — that existing test IS this phase's protective
// assertion for AC #4 and must keep passing unmodified.
