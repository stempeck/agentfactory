package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runRefreshRelaunchScripts runs _refresh_relaunch_scripts the way main() does: a plain statement
// in a `set -euo pipefail` shell that holds only quickstart.sh's Configuration globals (plus the
// given overrides) and no setup_* locals, so a writer reading a caller's local fails here.
func runRefreshRelaunchScripts(t *testing.T, r *relaunchRig, globals ...string) string {
	t.Helper()
	harness := convergeHarness(t, r.root, "_refresh_relaunch_scripts", "_write_gateway_relaunch_script",
		"_write_telemetry_relaunch_script", "_litellm_auth_mode_read", "_litellm_auth_mode_write",
		"log_step", "log_info", "log_success", "log_warn", "log_error")
	harness += strings.Join(globals, "\n") + "\n"
	out, rc := runConvergeHarness(t, harness, "cd "+shq(r.root)+"\n_refresh_relaunch_scripts\ntrue", r.env())
	if rc != 0 {
		t.Fatalf("_refresh_relaunch_scripts exited %d:\n%s", rc, out)
	}
	return out
}

func installFixture(t *testing.T, r *relaunchRig, fixture, rel string, mode os.FileMode) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("__FACTORY_ROOT__"), []byte(r.root))
	r.write(rel, string(data))
	if err := os.Chmod(filepath.Join(r.root, rel), mode); err != nil {
		t.Fatal(err)
	}
	return data
}

func readRel(t *testing.T, r *relaunchRig, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestRefreshRelaunchScripts is T-2 (issue 934 KR-2, C-7, C-8): a plain bootstrap run (no
// --litellm) rewrites the relaunch scripts a factory already has, from the same writers a fresh
// bootstrap uses, and writes nothing else.
func TestRefreshRelaunchScripts(t *testing.T) {
	const gw = ".agentfactory/gateway-relaunch.sh"
	const tele = ".agentfactory/telemetry/relaunch.sh"
	const marker = ".agentfactory/telemetry/openobserve.version"

	setup := func(t *testing.T) *relaunchRig {
		r := newRelaunchRig(t)
		r.seedTelemetry("v1.2.0")
		installFixture(t, r, "telemetry-relaunch-probe-first.sh", tele, 0o755)
		if err := os.WriteFile(filepath.Join(r.home, ".bash_profile"), []byte("# BEGIN agentfactory litellm login guard\n\"x\"\n# END agentfactory litellm login guard\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return r
	}
	untouched := func(t *testing.T, r *relaunchRig, markerBefore, profileBefore string) {
		t.Helper()
		if got := readRel(t, r, marker); got != markerBefore {
			t.Errorf("the rewrite changed openobserve.version: %q -> %q", markerBefore, got)
		}
		profile, err := os.ReadFile(filepath.Join(r.home, ".bash_profile"))
		if err != nil || string(profile) != profileBefore {
			t.Errorf("the rewrite changed ~/.bash_profile (err %v):\n%s", err, profile)
		}
	}
	bakedTelemetry := func(t *testing.T, r *relaunchRig) {
		t.Helper()
		s := readRel(t, r, tele)
		for _, want := range []string{
			`tmux has-session -t =telemetry`,
			`ZO_HTTP_PORT="5080"`,
			`ZO_ROOT_USER_EMAIL="root@agentfactory.local"`,
			`ZO_DATA_DIR="` + r.root + `/.agentfactory/telemetry/openobserve"`,
			r.root + `/.agentfactory/secrets/telemetry.auth`,
		} {
			if !strings.Contains(s, want) {
				t.Errorf("the rewritten telemetry script lacks %q:\n%s", want, s)
			}
		}
		if info, err := os.Stat(filepath.Join(r.root, tele)); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("telemetry script mode: %v %v, want 0755", info, err)
		}
	}
	bakedGateway := func(t *testing.T, r *relaunchRig) {
		t.Helper()
		s := readRel(t, r, gw)
		for _, want := range []string{`FACTORY_ROOT="` + r.root + `"`, `LITELLM_PORT="4000"`, `tmux has-session -t =litellm`} {
			if !strings.Contains(s, want) {
				t.Errorf("the rewritten gateway script lacks %q:\n%s", want, s)
			}
		}
		if strings.Contains(s, `LITELLM_AUTH_MODE="api-key"`) || strings.Contains(s, `LITELLM_AUTH_MODE="codex-subscription"`) {
			t.Errorf("the rewritten gateway script still bakes an auth mode:\n%s", s)
		}
		if info, err := os.Stat(filepath.Join(r.root, gw)); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("gateway script mode: %v %v, want 0700", info, err)
		}
	}

	t.Run("record_driven_script_with_record_is_rewritten", func(t *testing.T) {
		r := setup(t)
		r.seedGateway("codex-subscription")
		old := installFixture(t, r, "gateway-relaunch-record-driven.sh", gw, 0o700)
		markerBefore := readRel(t, r, marker)
		profileBefore, _ := os.ReadFile(filepath.Join(r.home, ".bash_profile"))

		out := runRefreshRelaunchScripts(t, r)
		if readRel(t, r, gw) == string(old) {
			t.Fatalf("the old gateway script was not rewritten:\n%s", out)
		}
		bakedGateway(t, r)
		bakedTelemetry(t, r)
		untouched(t, r, markerBefore, string(profileBefore))
		if got := strings.TrimSpace(readRel(t, r, ".agentfactory/litellm-auth-mode")); got != "codex-subscription" {
			t.Errorf("the mode record changed to %q", got)
		}

		r.sessionUp("litellm")
		r.sessionUp("telemetry")
		r.resetLog()
		for _, script := range []string{gw, tele} {
			if out, err := r.run([]string{filepath.Join(r.root, script)}); err != nil {
				t.Fatalf("%s: %v\n%s", script, err, out)
			}
		}
		calls := r.calls()
		if len(calls) != 2 || countLines(calls, "tmux has-session -t =litellm") != 1 || countLines(calls, "tmux has-session -t =telemetry") != 1 {
			t.Errorf("with both services running the rewritten scripts must make one session check each and nothing else:\n%s", strings.Join(calls, "\n"))
		}
	})

	for _, global := range []string{"", "LITELLM_AUTH_MODE=codex-subscription"} {
		t.Run("baked_mode_script_without_record"+map[bool]string{true: "", false: "_ignores_flag_global"}[global == ""], func(t *testing.T) {
			r := setup(t)
			r.seedGateway("api-key")
			if err := os.Remove(filepath.Join(r.root, ".agentfactory/litellm-auth-mode")); err != nil {
				t.Fatal(err)
			}
			old := installFixture(t, r, "gateway-relaunch-baked-mode.sh", gw, 0o700)
			markerBefore := readRel(t, r, marker)
			profileBefore, _ := os.ReadFile(filepath.Join(r.home, ".bash_profile"))

			out := runRefreshRelaunchScripts(t, r, global)
			if got := strings.TrimSpace(readRel(t, r, ".agentfactory/litellm-auth-mode")); got != "api-key" {
				t.Fatalf("mode record = %q, want api-key, the mode the old script baked; output:\n%s", got, out)
			}
			if readRel(t, r, gw) == string(old) {
				t.Fatalf("the baked-mode gateway script was not rewritten:\n%s", out)
			}
			bakedGateway(t, r)
			bakedTelemetry(t, r)
			untouched(t, r, markerBefore, string(profileBefore))
		})
	}

	t.Run("record_driven_script_without_record_is_left_alone", func(t *testing.T) {
		r := setup(t)
		old := installFixture(t, r, "gateway-relaunch-record-driven.sh", gw, 0o700)
		markerBefore := readRel(t, r, marker)
		profileBefore, _ := os.ReadFile(filepath.Join(r.home, ".bash_profile"))

		out := runRefreshRelaunchScripts(t, r)
		if readRel(t, r, gw) != string(old) {
			t.Errorf("a gateway script whose mode cannot be attributed was rewritten")
		}
		if r.exists(".agentfactory/litellm-auth-mode") {
			t.Error("a mode record was invented for a script that bakes none")
		}
		var warns []string
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "[WARN]") {
				warns = append(warns, l)
			}
		}
		if len(warns) != 1 || !strings.Contains(warns[0], "--litellm") {
			t.Errorf("want exactly one warning naming --litellm, got %q\n%s", warns, out)
		}
		bakedTelemetry(t, r)
		untouched(t, r, markerBefore, string(profileBefore))
	})

	// An older script baked its mode before the per-mode config files existed: its codex branch
	// launches litellm.yaml, and only `--litellm` seeds litellm.codex-subscription.yaml. Migrating
	// that mode into the record makes the rewritten script launch a file the factory lacks.
	installBaked := func(t *testing.T, r *relaunchRig, mode string) string {
		t.Helper()
		data := installFixture(t, r, "gateway-relaunch-baked-mode.sh", gw, 0o700)
		data = bytes.ReplaceAll(data, []byte(`LITELLM_AUTH_MODE="api-key"`), []byte(`LITELLM_AUTH_MODE="`+mode+`"`))
		r.write(gw, string(data))
		if err := os.Chmod(filepath.Join(r.root, gw), 0o700); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for mode, config := range map[string]string{
		"api-key":            ".agentfactory/litellm.yaml",
		"codex-subscription": ".agentfactory/litellm.codex-subscription.yaml",
	} {
		t.Run("baked_"+mode+"_without_its_config_is_left_alone", func(t *testing.T) {
			r := setup(t)
			r.seedGateway(mode)
			for _, rel := range []string{".agentfactory/litellm-auth-mode", config} {
				if err := os.Remove(filepath.Join(r.root, rel)); err != nil {
					t.Fatal(err)
				}
			}
			old := installBaked(t, r, mode)
			markerBefore := readRel(t, r, marker)
			profileBefore, _ := os.ReadFile(filepath.Join(r.home, ".bash_profile"))

			out := runRefreshRelaunchScripts(t, r)
			if r.exists(".agentfactory/litellm-auth-mode") {
				t.Errorf("a %s record was written with no %s:\n%s", mode, config, out)
			}
			if readRel(t, r, gw) != old {
				t.Errorf("the baked %s script was rewritten with no %s:\n%s", mode, config, out)
			}
			if r.exists(config) {
				t.Errorf("the refresh created %s", config)
			}
			var warns []string
			for _, l := range strings.Split(out, "\n") {
				if strings.Contains(l, "[WARN]") {
					warns = append(warns, l)
				}
			}
			if len(warns) != 1 || !strings.Contains(warns[0], "--litellm") || !strings.Contains(warns[0], config) || !strings.Contains(warns[0], mode) {
				t.Errorf("want exactly one warning naming %s, %s and --litellm, got %q\n%s", mode, config, warns, out)
			}
			if len(warns) == 1 && strings.Contains(warns[0], "names no auth mode") {
				t.Errorf("the warning says the script names no auth mode, but it bakes %s: %q", mode, warns[0])
			}
			bakedTelemetry(t, r)
			untouched(t, r, markerBefore, string(profileBefore))
		})
	}

	t.Run("baked_codex-subscription_with_its_config_migrates", func(t *testing.T) {
		r := setup(t)
		r.seedGateway("codex-subscription")
		if err := os.Remove(filepath.Join(r.root, ".agentfactory/litellm-auth-mode")); err != nil {
			t.Fatal(err)
		}
		old := installBaked(t, r, "codex-subscription")

		out := runRefreshRelaunchScripts(t, r)
		if got := strings.TrimSpace(readRel(t, r, ".agentfactory/litellm-auth-mode")); got != "codex-subscription" {
			t.Fatalf("mode record = %q, want codex-subscription, the mode the old script baked; output:\n%s", got, out)
		}
		if readRel(t, r, gw) == old {
			t.Fatalf("the baked codex-subscription script was not rewritten:\n%s", out)
		}
		bakedGateway(t, r)
	})

	t.Run("no_scripts_writes_nothing", func(t *testing.T) {
		r := newRelaunchRig(t)
		out := runRefreshRelaunchScripts(t, r)
		if r.exists(gw) || r.exists(tele) || r.exists(".agentfactory/litellm-auth-mode") {
			t.Errorf("a factory with no relaunch scripts gained one:\n%s", out)
		}
	})
}

// TestTelemetryLiteralsHaveOneHome: the relaunch writer and setup_telemetry both start OpenObserve,
// so the root e-mail and data dir they pass must come from one Configuration assignment. A second
// copy could drift while bakedTelemetry, which pins the values, stays green.
func TestTelemetryLiteralsHaveOneHome(t *testing.T) {
	content := readQuickstart(t)
	start := strings.Index(content, "\n# Configuration\n")
	end := strings.Index(content, "\n# Logging Helpers\n")
	if start < 0 || end < start {
		t.Fatal("quickstart.sh's Configuration block banners not found")
	}
	for _, lit := range []string{`"root@agentfactory.local"`, `/telemetry/openobserve"`} {
		total, inBlock := strings.Count(content, lit), strings.Count(content[start:end], lit)
		if total != 1 || inBlock != 1 {
			t.Errorf("%s: %d occurrence(s) in quickstart.sh, %d in the Configuration block; want exactly one, in the block", lit, total, inBlock)
		}
	}
}

// TestRefreshRelaunchScriptsRunsBeforeConvergeOnEveryRun pins where main() calls the rewrite: as a
// plain statement after the --check exit, between configure_shell and converge_present_components,
// so every non-check run heals and the converge pass already runs the new scripts.
func TestRefreshRelaunchScriptsRunsBeforeConvergeOnEveryRun(t *testing.T) {
	var order []string
	for _, l := range strings.Split(cvCode(topLevelShellFunction(readQuickstart(t), "main")), "\n") {
		switch tl := strings.TrimSpace(l); tl {
		case "configure_shell", "_refresh_relaunch_scripts", "converge_present_components":
			order = append(order, tl)
		}
	}
	if got := strings.Join(order, ","); got != "configure_shell,_refresh_relaunch_scripts,converge_present_components" {
		t.Errorf("main() order = %s", got)
	}
}
