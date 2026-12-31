package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const subscriptionYamlTarget = ".agentfactory/litellm.codex-subscription.yaml"

// supersededAliasHarness runs the real _ensure_mode_yaml gate and, on its keep-existing arm, the real
// _warn_superseded_aliases against dir's subscription yaml, with the live seed body as the oracle.
func supersededAliasHarness(t *testing.T, dir string) (string, error) {
	t.Helper()
	root := findModuleRoot(t)
	content := quickstartScriptContent(t)
	var b strings.Builder
	b.WriteString("set -euo pipefail\nRED='' GREEN='' YELLOW='' BLUE='' NC=''\n")
	for _, n := range []string{"log_info", "log_warn", "log_success", "log_error", "_ensure_mode_yaml", "_warn_superseded_aliases"} {
		fn := extractShellFunction(content, n)
		if fn == "" {
			t.Fatalf("could not extract %s() from quickstart.sh", n)
		}
		b.WriteString(fn + "\n")
	}
	b.WriteString("cd " + shellQuote(dir) + "\n")
	b.WriteString(realSubscriptionBodyAssignment(t, setupLitellmSource(t, root)) + "\n")
	b.WriteString(`if _ensure_mode_yaml "codex-subscription"; then
  echo GATE_SAID_WRITE
else
  echo GATE_SAID_SKIP
  _warn_superseded_aliases "` + subscriptionYamlTarget + `" "$subscription_yaml_body"
fi
echo REACHED
`)
	out, err := exec.Command("bash", "-c", b.String()).CombinedOutput()
	return string(out), err
}

// seedSupersededLanes are the lanes the live seed serves that are not the newest lane of their family
// in the seed: the lanes it keeps only because model profiles name them, mapped to their successor.
func seedSupersededLanes(t *testing.T) map[string]string {
	t.Helper()
	served := servedLanes(parseLitellmSeedEntries(t, subscriptionSeedBlock(t, setupLitellmSource(t, findModuleRoot(t)))))
	superseded := map[string]string{}
	for lane := range served {
		if family, _, ok := gptLane(lane); ok {
			if newest := newestServedLane(served, family); newest != lane {
				superseded[lane] = newest
			}
		}
	}
	return superseded
}

func writeSubscriptionYaml(t *testing.T, dir string, body []byte) time.Time {
	t.Helper()
	path := filepath.Join(dir, subscriptionYamlTarget)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2003, 4, 4, 4, 4, 4, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return old
}

// namesID reports whether line names id as a whole token: claude-opus-5 must not match inside
// claude-opus-5-5, which a \b boundary would allow.
func namesID(line, id string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9._-])` + regexp.QuoteMeta(id) + `($|[^A-Za-z0-9._-])`).MatchString(line)
}

func warnLines(out string) []string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "[WARN]") {
			lines = append(lines, l)
		}
	}
	return lines
}

func requireNoSupersededWarning(t *testing.T, body []byte) {
	t.Helper()
	dir := t.TempDir()
	writeSubscriptionYaml(t, dir, body)
	out, err := supersededAliasHarness(t, dir)
	if err != nil || !strings.Contains(out, "REACHED") {
		t.Fatalf("the bootstrap did not continue past the check (err %v):\n%s", err, out)
	}
	if w := warnLines(out); len(w) != 0 {
		t.Errorf("warned on a yaml whose aliases route to no superseded seed lane:\n%s", strings.Join(w, "\n"))
	}
}

// PR #942 T1: a factory seeded before the reroute keeps its file (ADR-028), so the re-run must say which
// of its claude-* aliases still route to a lane the seed has superseded, and what to do about it.
func TestQuickstartWarnsWhenAnExistingSubscriptionYamlRoutesAnAliasToASupersededLane(t *testing.T) {
	superseded := seedSupersededLanes(t)
	if len(superseded) == 0 {
		t.Fatal("the live seed serves no superseded lane, so nothing below can warn")
	}

	t.Run("main's pre-reroute yaml warns per superseded lane and is left untouched", func(t *testing.T) {
		before, err := os.ReadFile(filepath.Join("testdata", "litellm.codex-subscription.81ef5e14.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		oldTime := writeSubscriptionYaml(t, dir, before)

		out, err := supersededAliasHarness(t, dir)
		if err != nil {
			t.Fatalf("the check aborted the bootstrap under set -euo pipefail: %v\n%s", err, out)
		}
		if !strings.Contains(out, "GATE_SAID_SKIP") || !strings.Contains(out, "REACHED") {
			t.Fatalf("want the gate to keep the existing file and the script to continue:\n%s", out)
		}

		aliasesByLane := map[string][]string{}
		for _, e := range parseLitellmSeedEntries(t, string(before)) {
			if lane := laneOfBackend(e.backend); strings.HasPrefix(e.name, "claude-") && superseded[lane] != "" {
				aliasesByLane[lane] = append(aliasesByLane[lane], e.name)
			}
		}
		if len(aliasesByLane) == 0 {
			t.Fatal("the fixture routes no alias to a superseded seed lane")
		}
		warns := warnLines(out)
		for lane, aliases := range aliasesByLane {
			var line string
			for _, w := range warns {
				if namesID(w, lane) && strings.Contains(w, superseded[lane]) {
					line = w
				}
			}
			if line == "" {
				t.Errorf("no warning names lane %s and its successor %s:\n%s", lane, superseded[lane], out)
				continue
			}
			if !strings.Contains(line, subscriptionYamlTarget) {
				t.Errorf("the %s warning does not name the file: %s", lane, line)
			}
			if want := "routes " + strings.Join(aliases, ", ") + " to " + lane + ";"; !strings.Contains(line, want) {
				t.Errorf("the %s warning does not name its aliases as %q: %s", lane, want, line)
			}
		}
		remedy := strings.Join(warns, "\n")
		for _, want := range []string{"USING_LITELLM.md", "plan", "--litellm-auth=codex-subscription"} {
			if !strings.Contains(remedy, want) {
				t.Errorf("the warnings do not name the remedy's %q:\n%s", want, remedy)
			}
		}
		if len(warns) != len(aliasesByLane)+1 {
			t.Errorf("want one warning per superseded lane (%d) plus one remedy line, got %d:\n%s", len(aliasesByLane), len(warns), remedy)
		}

		after, err := os.ReadFile(filepath.Join(dir, subscriptionYamlTarget))
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Error("the check rewrote the operator's subscription yaml")
		}
		info, err := os.Stat(filepath.Join(dir, subscriptionYamlTarget))
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(oldTime) {
			t.Errorf("the operator's subscription yaml mtime changed: got %v, want %v", info.ModTime(), oldTime)
		}
	})

	t.Run("a quoted route with a trailing comment is still read", func(t *testing.T) {
		body := []byte("model_list:\n" +
			"  - model_name: gpt-5.6-sol\n    litellm_params:\n      model: chatgpt/responses/gpt-5.6-sol\n" +
			"  - model_name: \"claude-opus-5-5\"   # pinned by hand\n    litellm_params:\n" +
			"      model: \"chatgpt/responses/gpt-5.6-sol\"   # old lane\n")
		dir := t.TempDir()
		writeSubscriptionYaml(t, dir, body)
		out, err := supersededAliasHarness(t, dir)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if w := strings.Join(warnLines(out), "\n"); !strings.Contains(w, "claude-opus-5-5") || !strings.Contains(w, superseded["gpt-5.6-sol"]) {
			t.Errorf("a quoted, commented alias on gpt-5.6-sol drew no warning naming it and %s:\n%s", superseded["gpt-5.6-sol"], out)
		}
	})

	t.Run("the current seed and the checked-in yaml draw no warning", func(t *testing.T) {
		requireNoSupersededWarning(t, subscriptionSeedFileContent(t, findModuleRoot(t)))
		checkedIn, err := os.ReadFile(filepath.Join(findModuleRoot(t), subscriptionYamlTarget))
		if err != nil {
			t.Fatal(err)
		}
		requireNoSupersededWarning(t, checkedIn)
	})

	// decisions.md D2: only a lane the seed itself supersedes is flagged, so the plan-serving route the
	// subscription Gotchas recommend (gpt-6.1-sol) and any id outside the family grammar stay silent.
	t.Run("an operator's own route is not called superseded", func(t *testing.T) {
		seed := string(subscriptionSeedFileContent(t, findModuleRoot(t)))
		route := func(s, alias, backend string) string {
			re := regexp.MustCompile(`(?m)(- model_name: ` + regexp.QuoteMeta(alias) + `\s*\n\s+litellm_params:\s*\n\s+model: )\S+`)
			if !re.MatchString(s) {
				t.Fatalf("the seed has no %s entry to reroute", alias)
			}
			return re.ReplaceAllString(s, "${1}"+backend)
		}
		custom := route(seed, "claude-opus-5", "chatgpt/responses/gpt-5.5")
		custom = route(custom, "claude-opus-5-5", "chatgpt/responses/gpt-6.1-sol")
		custom = strings.Replace(custom, "model_list:\n",
			"model_list:\n  - model_name: claude-custom\n    litellm_params:\n      model: chatgpt/responses/gpt-6.2-sol\n", 1)
		requireNoSupersededWarning(t, []byte(custom))
	})

	t.Run("a yaml with no claude-* alias does not abort the bootstrap", func(t *testing.T) {
		requireNoSupersededWarning(t, []byte("model_list:\n  - model_name: gpt-5.6-sol\n    litellm_params:\n      model: chatgpt/responses/gpt-5.6-sol\n"))
	})
}

// PR #942 T1: the check runs on the keep-existing arm of the one subscription seed gate, before the
// compat wiring and the smoke that can exit 1, so a re-run states the cause before anything fails.
func TestQuickstartSubscriptionBranchWarnsOnTheExistingFilePath(t *testing.T) {
	setup := setupLitellmSource(t, findModuleRoot(t))
	const gate = `if _ensure_mode_yaml "codex-subscription"; then`
	const wiring = `_ensure_codex_compat_wiring "` + subscriptionYamlTarget + `"`
	i, j := strings.Index(setup, gate), strings.Index(setup, wiring)
	if i < 0 || j < i {
		t.Fatalf("setup_litellm() lacks the subscription gate %q followed by %q", gate, wiring)
	}
	arm := regexp.MustCompile(`\n\s*else\n\s*_warn_superseded_aliases "` + regexp.QuoteMeta(subscriptionYamlTarget) + `" "\$subscription_yaml_body"\n\s*fi\n`)
	if !arm.MatchString(setup[i:j]) {
		t.Errorf("the subscription gate has no else arm calling _warn_superseded_aliases on the kept file before the compat wiring:\n%s", setup[i:j])
	}
}
