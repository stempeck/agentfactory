package cmd

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestQuickstartSyncsBeforeBuild(t *testing.T) {
	data, err := os.ReadFile("../../quickstart.sh")
	if err != nil {
		t.Fatalf("read quickstart.sh: %v", err)
	}
	body := string(data)

	syncIdx := strings.Index(body, "make sync-formulas")
	if syncIdx == -1 {
		t.Fatal("quickstart.sh does not contain 'make sync-formulas'")
	}

	buildIdx := strings.Index(body, "make build")
	if buildIdx == -1 {
		t.Fatal("quickstart.sh does not contain 'make build'")
	}

	if syncIdx >= buildIdx {
		t.Errorf("quickstart.sh: 'make sync-formulas' (offset %d) must appear before 'make build' (offset %d)", syncIdx, buildIdx)
	}

	// The first-index comparison above is only meaningful if no other "make build" text (a log
	// line or comment in a helper hoisted above install_af) can come first.
	t.Run("no make build text above install_af", func(t *testing.T) {
		at := strings.Index(body, "\ninstall_af() {")
		if at < 0 {
			t.Fatal("quickstart.sh has no top-level install_af()")
		}
		if strings.Contains(body[:at], "make build") {
			t.Error("quickstart.sh has \"make build\" text above install_af(); the sync-before-build ordering must be decided inside install_af")
		}
	})

	t.Run("install_af syncs before it builds", func(t *testing.T) {
		fn := topLevelShellFunction(body, "install_af")
		if fn == "" {
			t.Fatal("could not extract install_af()")
		}
		sync, build := strings.Index(fn, "make sync-formulas"), strings.Index(fn, "make build")
		if sync < 0 || build < 0 || sync > build {
			t.Errorf("install_af(): 'make sync-formulas' (offset %d) must precede 'make build' (offset %d)", sync, build)
		}
	})

	// K8/D-46: an installed web console that cannot be rebuilt would keep serving the old build
	// against a new af, so the rebuild is required once the console exists.
	t.Run("an installed webui is rebuilt as a required step", func(t *testing.T) {
		fn := topLevelShellFunction(body, "install_af")
		if !regexp.MustCompile(`\[ -[efx] "\$HOME/\.local/bin/webui" \]`).MatchString(fn) {
			t.Error(`install_af() does not test for an installed "$HOME/.local/bin/webui" before building the console`)
		}
		if !regexp.MustCompile(`CONVERGE_FAILURES[^\n]*webui`).MatchString(fn) {
			t.Error("install_af() does not ledger a failed build-webui as `webui` when the console is installed")
		}
	})

	// RL-160: quickstart no longer stops a running console itself; the launch guard's rebuilt binary
	// replaces an older build, or declines and says why.
	t.Run("the rebuilt webui replaces the running console through the launch guard", func(t *testing.T) {
		if fn := topLevelShellFunction(body, "_restart_rebuilt_webui"); fn != "" {
			t.Error("_restart_rebuilt_webui() is still defined; the launch guard replaces an older console (RL-160)")
		}
		if strings.Contains(body, "WEBUI_REBUILT") {
			t.Error("quickstart.sh still mentions WEBUI_REBUILT; nothing reads a rebuild flag once the guard replaces the console (RL-160)")
		}
		begin := strings.Index(body, "# >>> phase5 webui launch guard >>>")
		end := strings.Index(body, "# <<< phase5 webui launch guard <<<")
		if begin == -1 || end < begin {
			t.Fatal("quickstart.sh lost the phase5 webui launch guard sentinels")
		}
		guard := cvCode(body[begin:end])
		if !strings.Contains(guard, "$!") {
			t.Error("the launch guard does not compare the rendezvous record's pid with the launched child's $! (D16)")
		}
		if !regexp.MustCompile(`\bsed\b[^\n]*pid|pid[^\n]*\bsed\b`).MatchString(guard) {
			t.Error("the launch guard does not read the record's pid with sed (D16, D17)")
		}
		if !regexp.MustCompile(`wait "\$[A-Za-z_]+" \|\| [A-Za-z_]+=\$\?`).MatchString(guard) {
			t.Error(`the launch guard does not collect the child's status as wait "$pid" || rc=$?; a bare failing wait aborts under set -e (D16)`)
		}
		for _, outcome := range []string{
			`log_success "Web UI started (optional)"`,
			`log_info "Web UI declined: the old console keeps serving (see /tmp/webui.log)"`,
			`log_warn "Web UI launch failed (see /tmp/webui.log); continuing"`,
		} {
			if !strings.Contains(guard, outcome) {
				t.Errorf("the launch guard does not print %s (D16)", outcome)
			}
		}
	})

	// RL-155: a binary a console or an agent is executing is replaced by a new inode, never
	// overwritten in place.
	t.Run("install_af installs af by rename and the console in its two branches", func(t *testing.T) {
		fn := cvCode(topLevelShellFunction(body, "install_af"))
		if m := regexp.MustCompile(`(?m)^[ \t]*cp [^\n]*"\$HOME/\.local/bin/af"`).FindString(fn); m != "" {
			t.Errorf("install_af() copies af over the installed binary in place (%s); install it by `install -m 0755` or a temp file and `mv -f` (RL-155)", strings.TrimSpace(m))
		}
		m := regexp.MustCompile(`install -m 0755 (?:"\$SCRIPT_DIR/af"|af) ("[^"]+"|[^ \t&;]+)`).FindStringSubmatch(fn)
		switch {
		case m == nil:
			t.Error(`install_af() does not install af with install -m 0755 (RL-155)`)
		case m[1] != `"$HOME/.local/bin/af"`:
			mv := `mv -f ` + m[1] + ` "$HOME/.local/bin/af"`
			if !strings.Contains(fn, mv) {
				t.Errorf("install_af() installs af to %s but never renames it into place with %s (RL-155)", m[1], mv)
			}
		}
		if n := strings.Count(fn, `install -m 0755 webui "$HOME/.local/bin/webui"`); n != 2 {
			t.Errorf(`install_af() has %d install -m 0755 webui "$HOME/.local/bin/webui" lines; want 2, the rebuild and the first install`, n)
		}
	})
}

func TestAgentGenAllSyncsBeforeLoop(t *testing.T) {
	data, err := os.ReadFile("../../agent-gen-all.sh")
	if err != nil {
		t.Fatalf("read agent-gen-all.sh: %v", err)
	}
	body := string(data)

	syncIdx := strings.Index(body, "syncing formulas from source")
	if syncIdx == -1 {
		t.Fatal("agent-gen-all.sh does not contain a formula sync block ('syncing formulas from source')")
	}

	regenIdx := strings.Index(body, "af formula agent-gen")
	if regenIdx == -1 {
		t.Fatal("agent-gen-all.sh does not contain the formula regeneration call ('af formula agent-gen')")
	}

	if syncIdx >= regenIdx {
		t.Errorf("agent-gen-all.sh: sync block (offset %d) must appear before regeneration (offset %d)", syncIdx, regenIdx)
	}

	if !strings.Contains(body, "removed orphan:") {
		t.Error("agent-gen-all.sh sync block does not remove orphan formulas (missing orphan removal loop)")
	}
}

// TestAgentGenAllOrphanDeletionGuardedBySourceRepo is a Gap-15 characterization
// test (issue #538). It pins the CURRENT orphan/sync behavior of agent-gen-all.sh
// that Phase 4 will edit, so an accidental change flips it red. It complements the
// already-present pins (TestAgentGenAllSyncsBeforeLoop pins sync-before-regen +
// orphan-removal presence; TestAgentGenAllRegenLoopDoesNotDeleteExistingAgent pins
// the regen loop) by covering the passes those do NOT: the is_source_repo guard on
// orphan deletion, the realpath-equality detection (not the old go.mod heuristic),
// the customer-formula preservation branch, and the template-orphan builtin skip.
//
// It is a hermetic content assertion, not a script invocation: agent-gen-all.sh runs
// `af down --all` and `af formula agent-gen` (needs af on PATH), so the behavioral
// e2e lives in the //go:build integration lane instead.
func TestAgentGenAllOrphanDeletionGuardedBySourceRepo(t *testing.T) {
	data, err := os.ReadFile("../../agent-gen-all.sh")
	if err != nil {
		t.Fatalf("read agent-gen-all.sh: %v", err)
	}
	body := string(data)

	// Detection is realpath-equality of PROJECT vs AF_SRC, not the go.mod heuristic
	// that was too broad (it deleted customer formulas as orphans).
	for _, marker := range []string{"proj_real", "afsrc_real", "is_source_repo=true"} {
		if !strings.Contains(body, marker) {
			t.Errorf("agent-gen-all.sh no longer detects the source repo via %q — orphan deletion may run against customer factories", marker)
		}
	}

	// Orphan deletion must be GUARDED by is_source_repo: the guard has to appear
	// before the first "removed orphan:" so a non-source factory never deletes.
	guardIdx := strings.Index(body, `if [ "$is_source_repo" = true ]`)
	if guardIdx == -1 {
		t.Fatal("agent-gen-all.sh missing the is_source_repo guard around orphan deletion")
	}
	orphanIdx := strings.Index(body, "removed orphan:")
	if orphanIdx == -1 {
		t.Fatal("agent-gen-all.sh missing the 'removed orphan:' formula-orphan removal")
	}
	if guardIdx >= orphanIdx {
		t.Errorf("agent-gen-all.sh: is_source_repo guard (offset %d) must precede orphan removal (offset %d) — else orphan deletion runs ungated", guardIdx, orphanIdx)
	}

	// The non-source-repo branch preserves customer formulas instead of deleting them.
	if !strings.Contains(body, "preserving") || !strings.Contains(body, "customer formula") {
		t.Error("agent-gen-all.sh no longer preserves customer formulas in the non-source-repo branch")
	}

	// The template-orphan pass skips builtin roles (they have no formula by design).
	if !strings.Contains(body, "manager|supervisor") {
		t.Error("agent-gen-all.sh template-orphan pass no longer skips builtin roles (manager|supervisor) — builtins would be deleted as orphans")
	}
}

func TestSyncFormulasIncrementalCopy(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	body := string(data)

	targetIdx := strings.Index(body, "sync-formulas:")
	if targetIdx == -1 {
		t.Fatal("Makefile does not contain 'sync-formulas:' target")
	}

	targetBody := body[targetIdx:]
	nextTarget := strings.Index(targetBody[1:], "\n\n")
	if nextTarget > 0 {
		targetBody = targetBody[:nextTarget+1]
	}

	if !strings.Contains(targetBody, "basename") {
		t.Error("sync-formulas target does not use incremental per-file copy (missing 'basename')")
	}
}

// TestAgentGenAllRegenLoopDoesNotDeleteExistingAgent pins issue #527's fix at the
// shell-script layer: agent-gen-all.sh:134-153's per-formula regen loop must not
// call `af formula agent-gen ... --delete` before regenerating a formula that
// still exists in FORMULA_DIR. The loop's domain is always a still-existing
// formula (`for f in "$FORMULA_DIR"/*.formula.toml`), so that delete call never
// performed genuine orphan cleanup — it only ever destroyed the on-disk
// AgentEntry the immediately-following regen's operator-field merge
// (formula.go:245-249) depends on, silently wiping continuous_improvement,
// model, sparse_paths, base_url, and auth_token on every `af install --agents`
// redeploy. See https://github.com/stempeck/agentfactory-pro/issues/527.
//
// This is a source-content assertion, not a behavioral end-to-end run, because
// the behavioral equivalent (TestAgentGenAllRegenLoop_PreservesOperatorFields,
// internal/cmd/agent_gen_redeploy_integration_test.go, //go:build integration)
// requires a real `af` subprocess and is refused by the CI-only containment guard
// (internal/testsupport/tmuxisolation/ciguard.go) when run from inside a live
// agent factory worktree, as this development session is. This test is the
// locally-runnable half of the pin; the integration test is the CI-runnable half.
func TestAgentGenAllRegenLoopDoesNotDeleteExistingAgent(t *testing.T) {
	data, err := os.ReadFile("../../agent-gen-all.sh")
	if err != nil {
		t.Fatalf("read agent-gen-all.sh: %v", err)
	}
	body := string(data)

	const startMarker = "# --- Regenerate each formula"
	const endMarker = "# --- Rebuild af"
	startIdx := strings.Index(body, startMarker)
	if startIdx == -1 {
		t.Fatal("agent-gen-all.sh missing regen-loop start marker")
	}
	endIdx := strings.Index(body[startIdx:], endMarker)
	if endIdx == -1 {
		t.Fatal("agent-gen-all.sh missing regen-loop end marker")
	}
	loopBlock := body[startIdx : startIdx+endIdx]

	// A reintroduced field-wipe is caught regardless of flag order (e.g. a
	// `--delete` moved after `--af-src`), while the loop's own comments — which
	// legitimately mention the flag by name — are ignored. See
	// regenLoopReintroducesDelete.
	if regenLoopReintroducesDelete(loopBlock) {
		t.Errorf("agent-gen-all.sh's per-formula regen loop still calls --delete before regenerating a still-existing formula — this reintroduces issue #527's operator-field wipe on every redeploy:\n%s", loopBlock)
	}
}

// regenDeletePattern matches an `agent-gen` invocation that also carries a
// `--delete`, in any flag order (the `.*` spans intervening flags but not a
// newline — Go's `.` does not match `\n` — so a match is always same-command).
var regenDeletePattern = regexp.MustCompile(`agent-gen\b.*--delete`)

// regenLoopReintroducesDelete reports whether the regen loop block reintroduces
// issue #527's operator-field wipe: a `--delete` on the same `af formula
// agent-gen` command as the regeneration. Matching is order-independent (so a
// `--delete` moved after `--af-src` is still caught, not just the exact
// historical `agent-gen "$name" --delete` form) and comment lines are skipped,
// so the block's own documentation of the standalone `--delete` — which is
// unaffected by the loop — never trips the guard.
func regenLoopReintroducesDelete(loopBlock string) bool {
	for _, line := range strings.Split(loopBlock, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if regenDeletePattern.MatchString(line) {
			return true
		}
	}
	return false
}

func TestRegenLoopReintroducesDelete_Detects(t *testing.T) {
	cases := []struct {
		name  string
		block string
		want  bool
	}{
		{"correct-current-script", `    if af formula agent-gen "$name" --af-src "$AF_SRC"; then`, false},
		{"original-bug-delete-after-name", `    if ! af formula agent-gen "$name" --delete --af-src "$AF_SRC" 2>&1; then`, true},
		{"reordered-delete-after-afsrc", `    if ! af formula agent-gen "$name" --af-src "$AF_SRC" --delete 2>&1; then`, true},
		{"reordered-delete-before-name", `    af formula agent-gen --delete "$name" --af-src "$AF_SRC"`, true},
		{"comment-only-mention", "# standalone `af formula agent-gen <name> --delete`, unaffected by this loop", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := regenLoopReintroducesDelete(tc.block); got != tc.want {
				t.Errorf("regenLoopReintroducesDelete(%q) = %v, want %v", tc.block, got, tc.want)
			}
		})
	}
}
