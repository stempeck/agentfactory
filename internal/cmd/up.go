package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/worktree"
)

var upCmd = &cobra.Command{
	Use:   "up [agent...]",
	Short: "Start agent sessions",
	Long: `Start agent tmux sessions. No args = start all agents from agents.json.

A bare 'af up' (no positional args) is driven by .agentfactory/startup.json:
  agents:           omit or null = start ALL agents; [] = start NONE; a subset
                    starts only those agents (the subset must be <= max_worktrees).
  quality/fidelity: "on"/"off" set the gate; default = leave the current gate
                    state unchanged (gates are set at 'af install --init' and
                    changed only via explicit 'af quality'/'af fidelity').
  start_dispatch:   true also starts the dispatcher ('af dispatch start').
  watchdog_agents:  names the agents whose PANES the watchdog monitors for error
                    patterns, silence and crashes. Omit/empty ⇒ that surface is
                    inert (no pane captured, no keystrokes sent), but the watchdog
                    still starts: its occupancy-recovery surface covers every live
                    agent regardless (issue #596 Decision 4).
  recovery:         tunes context-exhaustion recovery — enabled,
                    context_threshold_pct, context_advisory_pct, confirm_ticks,
                    staleness_secs, dark_grace_secs, post_recovery_progress_secs,
                    progress_backstop_secs, no_step_escalation_secs, max_attempts,
                    attempt_window_secs, rate_cap_max, rate_cap_window_secs and
                    exclude. Run 'af watchdog --help' for each key's meaning and
                    default.

'af up' is also what DELIVERS the statusLine settings key an agent needs before
it can be observed at all: it warns before launch about any agent whose settings
carry no such key (those write no occupancy snapshots, so recovery is blind to
them) and about a factory-wide statusline gate that is off. Re-running 'af up' or
'af sling' is the remediation — 'af install --init' reprovisions factory-root
agent dirs only.

A launch whose profile declares a larger context window than this Claude Code
version is recorded to apply is refused, naming both figures and the record;
--accept-window launches it anyway and prints the warning.

A start set larger than max_worktrees is warned about (not aborted) before launch.
Positional 'af up <names>' ignores startup.json and starts exactly those agents.`,
	RunE: runUp,
}

// upModel is the optional per-launch model profile (or raw model id) applied to
// EVERY agent started by an `af up` invocation (issue #480). It resolves through
// the same launch composer sling/respawn use, so fail-fast and precedence stay uniform
// across entrypoints.
var upModel string

// upSkipFitness applies the fitness-attestation-skip override (issue #508) to EVERY agent started by an
// `af up` invocation: launch a non-loopback model profile without a fitness attestation.
var upSkipFitness bool

// upAcceptWindow applies the --accept-window override to EVERY agent started by an `af up` invocation.
var upAcceptWindow bool

func init() {
	upCmd.Flags().StringVar(&upModel, "model", "", "Per-agent model profile (or raw model id) from models.json — applied to every agent started by this `af up`")
	upCmd.Flags().BoolVar(&upSkipFitness, "skip-fitness", false, "Launch non-loopback model profiles without a fitness attestation (loud override; see `af config models attest`)")
	upCmd.Flags().BoolVar(&upAcceptWindow, "accept-window", false, "Launch despite a measured or recorded context-window shortfall (always prints the warning)")
	rootCmd.AddCommand(upCmd)
}

func runUp(cmd *cobra.Command, args []string) error {
	wd, err := getWd()
	if err != nil {
		return err
	}

	root, err := resolveInvokerRoot(wd)
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "factory: %s\n", root)

	// A terminus for a recovery escalation (#673 item 2), beside `af statusline status`; agent
	// panes show no alarms (#788). Launch is when an operator is looking at the factory rather than
	// at a pane, so a breaker that halted while nobody was watching is named before any agent starts —
	// and named BEFORE the preflight cluster below, because an agent this reports on is one `af up`
	// is about to leave un-recovered. It joins that cluster's contract: it cannot fail a launch,
	// and it never precedes the `factory:` line every observability test greps for. WDOG is the one
	// class it drops, because this verb is the act that clears it (recoveryLaunchAlertsNote).
	if note := recoveryLaunchAlertsNote(root, time.Now()); note != "" {
		fmt.Fprint(cmd.OutOrStdout(), note)
	}

	// R1 (#515): the learnings vault is container-local and git-invisible, and ADR-019 bars
	// closing that by requiring container recreation — so the residual stays open and this is the
	// compensating control. Launch is the moment an operator is already thinking about the
	// factory's lifecycle, which makes it the cheapest place to hear "you have N notes and have
	// never backed them up". It joins the warn-to-stderr preflight cluster below and shares its
	// contract: it returns nothing and cannot fail a launch.
	warnVaultExportStaleness(cmd.ErrOrStderr(), root, time.Now())

	t := newCmdTmux()
	if !t.IsAvailable() {
		return fmt.Errorf("tmux is not installed or not available")
	}

	agentsPath := config.AgentsConfigPath(root)
	agentsCfg, err := config.LoadAgentConfig(agentsPath)
	if err != nil {
		return err
	}

	factoryCfg, err := config.LoadFactoryConfig(config.FactoryConfigPath(root))
	if err != nil {
		return fmt.Errorf("loading factory config: %w", err)
	}

	// Load startup config (C-4: an absent file yields defaults, never ErrNotFound;
	// surface only a real parse/validation error).
	startupCfg, err := config.LoadStartupConfig(root)
	if err != nil {
		return fmt.Errorf("loading startup config: %w", err)
	}

	// Resolve the agent list. Positional args ALWAYS win (R-2, the highest C-4 risk):
	// `af up <names>` stays byte-identical to today, so the startup.json-driven actions
	// below are gated on this `blanket` flag. A bare `af up` is driven by startup.json:
	// an explicit agents list (incl. the empty list) is honored, else all agents start.
	agents := args
	blanket := len(args) == 0
	if blanket {
		if startupCfg.Agents != nil {
			agents = startupCfg.Agents
			if len(agents) == 0 {
				// LOW-2: distinguish a deliberate empty set (Agents==[]) from the
				// nil "start all" default with a loud notice.
				fmt.Fprintf(cmd.OutOrStdout(), "startup.json present: 0 configured agents started\n")
			}
		} else {
			for name := range agentsCfg.Agents {
				agents = append(agents, name)
			}
		}
	}

	// SC11 subset×cap pre-flight (CRIT-1): warn — never abort — before the start loop
	// so the operator sees an actionable message instead of the opaque mid-loop cap
	// error. Blanket-only: byte-identical for `af up <names>`.
	if blanket && factoryCfg.MaxWorktrees > 0 && len(agents) > factoryCfg.MaxWorktrees {
		fmt.Fprintf(cmd.ErrOrStderr(),
			"warning: startup set of %d agents exceeds max_worktrees=%d; raise max_worktrees or reduce the agents list\n",
			len(agents), factoryCfg.MaxWorktrees)
	}

	// Omission warning (Gap-1/R-5 + PR2-HIGH-1): detection-only; a configured startup
	// subset that omits a known mail/notify/escalation sink leaves that sink's mail
	// unprocessed until it next runs. Only meaningful when startup.json explicitly
	// configures a subset (Agents != nil) on the blanket path.
	if blanket && startupCfg.Agents != nil {
		warnOmittedSinks(cmd, root, agentsCfg, agents)
	}

	type skippedAgent struct {
		name   string
		reason string
	}
	var skipped []skippedAgent

	// Loud, one-time setup check (issue #371 D-NOEXEC/ADR-014): if the af-managed
	// trailer hook can't actually execute (missing, non-exec bit, or a noexec
	// mount), say so visibly rather than letting a silent stream of trailer-less
	// commits go out. Never blocks startup.
	checkGitHooksExecutable(root, cmd.ErrOrStderr())

	allOK := true
	// K8 (issue #392 / AC-4): accumulate each agent's worktree-resolution Outcome
	// and formula-recovery result so the post-loop step can write a durable
	// factory-root breadcrumb and escalate any ambiguous recovery — neither of
	// which is visible from the per-agent stderr line under a bulk `af up`.
	var runRecords []agentRunRecord
	launchedEnv := map[string][]config.EnvVar{}
	for _, name := range agents {
		entry, ok := agentsCfg.Agents[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "%s: unknown agent\n", name)
			allOK = false
			continue
		}

		// K14 (issue #538): refuse a plugin-owned agent whose role template is not
		// embedded in this binary — it would otherwise launch under a substituted generic
		// identity, which RenderIdentity only warns about. Dormant without plugins.json.
		if err := refusePluginAgentWithoutTemplate(root, name); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", name, err)
			allOK = false
			continue
		}

		var agentFormula *formula.Formula
		if entry.Formula != "" {
			formulaPath, findErr := formula.FindFormulaFile(entry.Formula, root)
			if findErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: cannot find formula %s: %v\n", name, entry.Formula, findErr)
				allOK = false
				continue
			}
			f, parseErr := formula.ParseFile(formulaPath)
			if parseErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: cannot parse formula %s: %v\n", name, entry.Formula, parseErr)
				allOK = false
				continue
			}
			skillsDir := filepath.Join(root, ".claude", "skills")
			if skillErr := f.ValidateSkills(skillsDir); skillErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", name, skillErr)
				skipped = append(skipped, skippedAgent{name: name, reason: skillErr.Error()})
				allOK = false
				continue
			}
			agentFormula = f
		}

		envWT := os.Getenv("AF_WORKTREE")
		envWTID := os.Getenv("AF_WORKTREE_ID")
		creator, _ := resolveAgentName(wd, root)

		// Issue #188: non-specialist callers should not share worktrees.
		if creator != "" {
			if callerEntry, cErr := resolveCallerAgent(root, creator); cErr == nil && callerEntry.Formula == "" {
				envWT = ""
				envWTID = ""
				creator = ""
			}
		}

		wtPath, wtID, outcome, wtErr := worktree.ResolveOrCreate(root, name, creator, envWT, envWTID, worktree.CreateOpts{MaxWorktrees: factoryCfg.MaxWorktrees})
		if wtErr != nil {
			// PR2-HIGH-2: a worktree-creation failure (cap, disk, git) is best-effort
			// like every other af-up sub-action — warn, skip this agent, and continue
			// starting the rest. allOK=false keeps the aggregate exit non-zero.
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: worktree creation failed for %s: %v (skipping)\n", name, wtErr)
			allOK = false
			continue
		}
		if wtPath != "" {
			if _, setupErr := worktree.SetupAgent(root, wtPath, name, outcome.IsCreated()); setupErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: SetupAgent for %s in %s: %v\n", name, wtPath, setupErr)
			}
			if outcome.IsCreated() {
				fmt.Fprintf(cmd.OutOrStdout(), "Created worktree %s for %s\n", wtID, name)
			}
		}

		mgr := session.NewManager(root, name, entry)
		if wtPath != "" {
			if err := mgr.SetWorktree(wtPath, wtID); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: SetWorktree for %s: %v\n", name, err)
				allOK = false
				continue
			}
		}
		// af up on a live agent must change nothing, so this guard precedes every .runtime/
		// mutation below: those files are the running session's state, not a dead one's leftovers.
		// A live agent that was never going to launch is not an error, so it also skips
		// the launch composer's error path (an unresolvable --model no longer fails af up's exit
		// code), the model/telemetry warnings, and reconstructHookedFormula (its af_up_last_run line
		// reads recovered=false; no "Recovered in-flight formula" notice, no ambiguous-recovery
		// mail). A probe error reads as not live and falls through to Start, which probes again; a
		// session that turns live in that microsecond window is refused by Start as before.
		if mgr.Live() {
			runRecords = append(runRecords, agentRunRecord{Agent: name, Outcome: outcome})
			fmt.Fprintf(cmd.OutOrStdout(), "%s: already running\n", session.SessionName(name))
			if upModel != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: --model %s not applied: a running session is not relaunched\n", session.SessionName(name), upModel)
			}
			continue
		}
		// Relaunch clears the dispatched marker AND the scoped-stop provenance datum (#548 P3,
		// L-3) at both the main-root and worktree agent dirs: a fresh session must not inherit
		// the previous dispatch's stop-rights, and this bounds the stale-owner window after an
		// abnormal session death. The refusal breadcrumb is swept here for the same reason
		// done.go's formula-completion cleanup sweeps it (#677 F6): a refusal earned in the last
		// minutes of a session that died abnormally must not survive into the relaunched one, or
		// the observer relays a dead session's refusal against a step that never earned it. A fresh
		// session re-creates its own breadcrumb if it earns a refusal.
		os.Remove(filepath.Join(config.AgentDir(root, name), ".runtime", "dispatched"))
		os.Remove(filepath.Join(config.AgentDir(root, name), ".runtime", "dispatch_owner"))
		os.Remove(filepath.Join(config.AgentDir(root, name), ".runtime", dispatchLastRefusalName))
		if wtPath != "" {
			os.Remove(filepath.Join(config.AgentDir(wtPath, name), ".runtime", "dispatched"))
			os.Remove(filepath.Join(config.AgentDir(wtPath, name), ".runtime", "dispatch_owner"))
			os.Remove(filepath.Join(config.AgentDir(wtPath, name), ".runtime", dispatchLastRefusalName))
		}
		// A sub-agent whose session was torn down before it emitted SubagentStop leaves a
		// sequential.slot no reaper clears until its 2h TTL, so the relaunched session's first launch
		// would be falsely refused "one sub-agent is already running". Clear the whole reservation
		// ledger at relaunch, at both agent dirs, alongside the dispatched marker (#669 F5, scenario i).
		clearDispatchReservations(config.AgentDir(root, name))
		clearSubagentRouteBreadcrumbs(config.AgentDir(root, name))
		if wtPath != "" {
			clearDispatchReservations(config.AgentDir(wtPath, name))
			clearSubagentRouteBreadcrumbs(config.AgentDir(wtPath, name))
		}
		// K4 (issue #392): if the in-worktree .runtime/hooked_formula pointer was
		// lost (worktree relocated/removed), rebind it from the durable
		// formula-instance epic BEFORE the agent's first af prime runs — otherwise
		// outputFormulaContext returns silently and the in-flight formula is not
		// resumed. The agent dir is the worktree agent dir when running in a
		// worktree, else the factory-root agent dir (mirrors the dispatched-marker
		// removal above). Best-effort: never blocks or crashes af up (R12).
		agentDir := config.AgentDir(root, name)
		if wtPath != "" {
			agentDir = config.AgentDir(wtPath, name)
		}
		// Admission runs only here, past the Live() skip, so af up on a running agent runs no [check] (D7).
		if agentFormula != nil && formulaDeclaresIntegrations(agentFormula) {
			bound, admitReports, admitErr := admitFormulaIntegrations(cmd.Context(), cmd, root, agentFormula)
			for _, r := range admitReports {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", name, r)
			}
			if admitErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", name, admitErr)
				skipped = append(skipped, skippedAgent{name: name, reason: admitErr.Error()})
				allOK = false
				if outcome.IsCreated() {
					removeRefusedWorktree(cmd, root, wtID, name)
				}
				continue
			}
			// An existing pin is the in-flight instance's bound set; a relaunch must not replace it (D6).
			if _, found, _ := readIntegrationPin(agentDir); !found {
				if err := pinAdmittedIntegrations(root, agentDir, agentFormula.Name, bound, admitReports); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", name, err)
				}
			}
		}
		rr := reconstructHookedFormula(cmd.Context(), agentDir, name, cmd.OutOrStdout(), cmd.ErrOrStderr())
		runRecords = append(runRecords, agentRunRecord{
			Agent:     name,
			Outcome:   outcome,
			Recovered: rr.Recovered,
			Ambiguous: rr.Ambiguous,
			OpenCount: rr.OpenCount,
		})
		// Composed BEFORE Start so fail-fast and precedence stay uniform with sling and respawn. A
		// profile-selecting `--model` that cannot resolve is surfaced per-agent (warn + allOK=false +
		// continue), mirroring every other best-effort sub-failure in this loop — one bad agent must
		// not abort the rest. agentDir (worktree-aware) was derived just above.
		c, reports, err := launchContributions(cmd.Context(), root, name, agentDir, entry, upModel, launchGates{SkipFitness: upSkipFitness, AcceptWindow: upAcceptWindow, ReportCoverage: true}, cmd.ErrOrStderr())
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", name, err)
			allOK = false
			var wr *windowRefusal
			if errors.As(err, &wr) && outcome.IsCreated() {
				removeRefusedWorktree(cmd, root, wtID, name)
				runRecords = runRecords[:len(runRecords)-1]
			}
			continue
		}
		mgr.SetLaunchContributions(&c)
		launchedEnv[reports.ModelName] = c.ModelEnv
		if err := reports.startWithWindowLaunchFact(root, name, true, cmd.ErrOrStderr(), mgr.Start); err != nil {
			if errors.Is(err, session.ErrAlreadyRunning) {
				fmt.Fprintf(cmd.OutOrStdout(), "%s: already running\n", session.SessionName(name))
				continue
			}
			if errors.Is(err, session.ErrNotProvisioned) {
				fmt.Fprintf(cmd.OutOrStdout(), "%s: skipped (not provisioned, run af install %s)\n", name, name)
				continue
			}
			fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			allOK = false
			continue
		}
		reports.mailIntegrations(root, cmd.ErrOrStderr())
		var parts []string
		// Echo the RESOLVED model (issue #480 discoverability, design-doc.md:109),
		// falling back to the legacy entry.Model — mirrors the sling.go launch echo
		// (PR #482). Without this, --model on an empty-entry.Model agent prints no
		// model, and an overridden agent prints the stale original.
		displayModel := entry.Model
		if reports.ModelName != "" {
			displayModel = reports.ModelName
		}
		if displayModel != "" {
			parts = append(parts, "model: "+displayModel)
		}
		// Endpoint echo from the resolved set (names only, never auth_token), falling
		// back to the legacy field; empty when neither applies.
		endpoint := entry.BaseURL
		if u := modelEnvValue(c.ModelEnv, "ANTHROPIC_BASE_URL"); u != "" {
			endpoint = u
		}
		if endpoint != "" {
			parts = append(parts, "endpoint: "+endpoint)
		}
		if len(parts) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "Started %s (%s)\n", session.SessionName(name), strings.Join(parts, ", "))
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Started %s\n", session.SessionName(name))
		}
	}

	if len(skipped) > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: %d agent(s) skipped due to missing skills:\n", len(skipped))
		for _, s := range skipped {
			fmt.Fprintf(cmd.ErrOrStderr(), "  - %s: %s\n", s.name, s.reason)
		}
	}

	// K8 (issue #392 / AC-4): surface the per-agent recovery outcomes durably so
	// ambiguous recovery is never silent under an unattended bulk `af up`. Both
	// actions are best-effort and non-fatal (C-5) — mirroring every other af-up
	// sub-action — so a write or mail failure never aborts the start.
	//
	//   (a) A factory-root breadcrumb (.runtime/af_up_last_run) records each
	//       agent's Outcome + any ambiguity. It lives at the FACTORY root (LOW-1),
	//       which survives agent-worktree teardown — NOT the per-agent in-worktree
	//       .runtime, which is the teardown-fragile state #392 is about.
	//   (b) The durable AC-4 channel is the escalation mail: any agent with >1 open
	//       formula instance (could not auto-resume) is escalated to the supervisor.
	if err := writeUpLastRun(root, formatUpRunSummary(runRecords, time.Now())); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to write .runtime/af_up_last_run breadcrumb: %v\n", err)
	}
	var ambiguousAgents []string
	for _, rec := range runRecords {
		if rec.Ambiguous {
			ambiguousAgents = append(ambiguousAgents, rec.Agent)
		}
	}
	if len(ambiguousAgents) > 0 {
		// Non-fatal, discarded return — matches recoverAgent (watchdog.go) and
		// no-ops under isTestBinary() in unit tests.
		_ = sendHandoffMail(escalationTarget,
			fmt.Sprintf("af up: %d agent(s) with ambiguous formula recovery", len(ambiguousAgents)),
			fmt.Sprintf("These agents had more than one open formula-instance epic and could not "+
				"auto-resume: %s. Resolve manually; see .runtime/af_up_last_run for the run summary.",
				strings.Join(ambiguousAgents, ", ")))
	}

	// Defined action order (Gap-9): agents → gates → dispatch → watchdog, each
	// best-effort (warn+continue, never abort). Gates/dispatch are startup.json-driven
	// and blanket-only so `af up <names>` stays byte-identical (C-4).
	if blanket {
		// AC-3/AC-4: apply gates with the af-up-resolved root (R-7) — for the gate
		// files AND as the fidelity active-formula formulaDir, so the guard checks
		// root/.runtime/hooked_formula no matter which directory af up runs from.
		// applyGate no-ops on ""/"default" (C-4), so the echo guards keep the
		// silent-when-default path.
		if gErr := applyGate(root, root, "quality", startupCfg.Quality); gErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: quality gate: %v\n", gErr)
			allOK = false
		} else if startupCfg.Quality != "" && startupCfg.Quality != "default" {
			fmt.Fprintf(cmd.OutOrStdout(), "quality gate: %s\n", startupCfg.Quality)
		}
		if gErr := applyGate(root, root, "fidelity", startupCfg.Fidelity); gErr != nil {
			// active-formula refusal ⇒ warn + continue (best-effort).
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: fidelity gate: %v\n", gErr)
			allOK = false
		} else if startupCfg.Fidelity != "" && startupCfg.Fidelity != "default" {
			fmt.Fprintf(cmd.OutOrStdout(), "fidelity gate: %s\n", startupCfg.Fidelity)
		}
		if gErr := applyGate(root, root, "improvement", startupCfg.Improvement); gErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: improvement hook: %v\n", gErr)
			allOK = false
		} else if startupCfg.Improvement != "" && startupCfg.Improvement != "default" {
			fmt.Fprintf(cmd.OutOrStdout(), "improvement hook: %s\n", startupCfg.Improvement)
		}
		if gErr := applyGate(root, root, "telemetry", startupCfg.Telemetry); gErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: telemetry gate: %v\n", gErr)
			allOK = false
		} else if startupCfg.Telemetry != "" && startupCfg.Telemetry != "default" {
			fmt.Fprintf(cmd.OutOrStdout(), "telemetry gate: %s\n", startupCfg.Telemetry)
		}
		// fable-implement Step 1 (Root Cause A, issue #584): the gate above is
		// durable state re-asserted on every af up, but the backend it points every
		// session at is a single-shot process with no other autonomous relaunch
		// trigger. Called synchronously (not `go`) — af up is a one-shot CLI verb,
		// and a backgrounded goroutine risks the process exiting before a relaunch
		// attempt completes, silently discarding the cold-start attempt
		// (decisions.md D4). Best-effort by contract: never fails the verb.
		ensureTelemetryBackendFn(cmd.Context(), cmd, root)
		// K19 (fable-implement PR #694 Phase 7): same contract as the telemetry guard
		// above — synchronous, best-effort, never fails the verb.
		ensureGatewayBackendFn(cmd.Context(), cmd, root)
	}
	// Design 695 K10: reports and warnings, never a failed verb (D53). Unlike gates and dispatch it runs
	// for `af up <names>` too: the factory-scope services back every agent launched here (Phase 3 C21, D63).
	for _, r := range ensureIntegrationServicesFn(cmd.Context(), cmd, root, serviceScopeFactory) {
		fmt.Fprintln(cmd.ErrOrStderr(), r)
	}
	if blanket {
		if rows := withoutQuickstartUserScope(detectUnaccountedUserScopeFn(root)); len(rows) > 0 {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: user-scope Claude Code channels load in every agent session and no installed integration accounts for them: %s\n", strings.Join(rows, ", "))
		}

		// AC-5: start the dispatcher when configured (friendly-skips internally when
		// dispatch.json is absent/unconfigured, warns on real config errors; an
		// already-running dispatcher is a benign no-op). A real launch failure is
		// best-effort like every other af-up sub-action: warn + allOK=false.
		if startupCfg.StartDispatch {
			if dErr := startDispatch(cmd, root, t); dErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: dispatcher launch failed: %v\n", dErr)
				allOK = false
			}
		}
	}
	warnUserScopeEnvConflicts(cmd.ErrOrStderr(), launchedEnv)

	// N5 (issue #408 Phase 3): startup.json.watchdog_agents is the SOLE watchdog
	// scope source, applied on BOTH the blanket and positional `af up` paths (the
	// --agents/--agent flags are gone). Membership is checked here at the cmd layer
	// (startup.go defers it per ADR-004); warn-only — a monitoring-scope typo must
	// not fail the af up exit.
	watchdogScope := startupCfg.WatchdogAgents
	warnUnknownWatchdogAgents(cmd.ErrOrStderr(), watchdogScope, agentsCfg)
	warnStaleRoleDirectives(cmd.ErrOrStderr(), agentsCfg)

	// K20 (#596): say — before the watchdog exists to be blamed — which agents its
	// recovery surface will be unable to observe. This is the one guaranteed operator
	// touchpoint, and the failure it reports is otherwise completely silent.
	warnUnobservableAgents(cmd.ErrOrStderr(), root, agentsCfg)

	// Launch watchdog (best-effort). It always launches now (#596 Decision 4): an
	// empty/all-unknown scope makes the watchdog's PANE surface inert, reported here,
	// rather than withholding the process. The launch is a bare `af watchdog` — the
	// watchdog self-scopes from startup.json.
	if err := launchWatchdog(cmd, t, root, watchdogScope, agentsCfg); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: watchdog not started: %v\n", err)
	}

	if !allOK {
		return fmt.Errorf("some agents failed to start")
	}
	return nil
}

// checkGitHooksExecutable verifies the af-managed prepare-commit-msg hook is
// present AND actually executable in this environment (issue #371 D-NOEXEC). On a
// noexec mount the exec bit is set but the kernel refuses to run the hook, which
// silently drops the Co-authored-by trailer (Gap 2); this converts that silent
// failure into a loud, visible setup error (ADR-014). It never blocks startup —
// agents still run, just without the centralized trailer.
func checkGitHooksExecutable(root string, errw io.Writer) {
	hook := filepath.Join(config.GitHooksDir(root), "prepare-commit-msg")
	info, err := os.Stat(hook)
	if err != nil {
		fmt.Fprintf(errw, "warning: git trailer hook missing (%s): the Co-authored-by trailer will not be applied — run `af install --init`\n", hook)
		return
	}
	if info.Mode().Perm()&0111 == 0 {
		fmt.Fprintf(errw, "warning: git trailer hook %s is not executable: the Co-authored-by trailer will not be applied\n", hook)
		return
	}
	// Real exec probe: the hook no-ops (exit 0) with no args / no AF_COAUTHOR_* env,
	// so a non-nil error here means the kernel refused to exec it (noexec mount).
	if err := exec.Command(hook).Run(); err != nil {
		fmt.Fprintf(errw, "warning: git trailer hook %s is present but not executable in this environment (noexec mount?): the Co-authored-by trailer will not be applied — %v\n", hook, err)
	}
}

// warnUnknownWatchdogAgents warns (never blocks — same philosophy as the rest
// of startup.json handling) when watchdog_agents names an agent that does not
// exist in agents.json: the watchdog poll loop silently skips unknown names,
// so a typo would otherwise shrink monitoring coverage with no signal anywhere.
func warnUnknownWatchdogAgents(w io.Writer, scope []string, agentsCfg *config.AgentConfig) {
	if agentsCfg == nil {
		return
	}
	for _, name := range scope {
		if _, ok := agentsCfg.Agents[name]; !ok {
			fmt.Fprintf(w, "warning: startup.json watchdog_agents names unknown agent %q — it will NOT be monitored (check agents.json for the correct name)\n", name)
		}
	}
}

const (
	staleDirectiveFullList = "(af memory list)"
	pre630RoleDirective    = "Read your memory and docs, and prove it."
)

func staleRoleDirective(d string) bool {
	return strings.Contains(d, staleDirectiveFullList) || strings.TrimSpace(d) == pre630RoleDirective
}

func warnStaleRoleDirectives(w io.Writer, agentsCfg *config.AgentConfig) {
	for _, name := range []string{"manager", "supervisor"} {
		if e, ok := agentsCfg.Agents[name]; ok && staleRoleDirective(e.Directive) {
			fmt.Fprintf(w, "warning: %s's directive in .agentfactory/agents.json orders a full memory read, and af never rewrites that file; replace it with %q\n", name, builtinRoleDirective)
		}
	}
}

// warnOmittedSinks emits a best-effort, detection-only warning for any mail/notify/
// escalation sink that is absent from the resolved startup set, so an operator who
// configures a startup subset is told which sink's mail will sit unprocessed until
// it next runs. The detection set is the union of three sources: members of any
// messaging.json group, the dispatch NotifyOnComplete target (default "manager"),
// and escalationTargets() (the centralized escalation recipients, PR2-HIGH-1, so a
// new escalation sink cannot be added without this warning extending to cover it).
// Loading messaging/dispatch is best-effort: any error skips that source — it never
// aborts `af up`.
func warnOmittedSinks(cmd *cobra.Command, root string, agentsCfg *config.AgentConfig, startSet []string) {
	inSet := make(map[string]struct{}, len(startSet))
	for _, n := range startSet {
		inSet[n] = struct{}{}
	}

	sinks := map[string]struct{}{}
	if msgCfg, err := config.LoadMessagingConfig(config.MessagingConfigPath(root), agentsCfg); err == nil {
		for _, members := range msgCfg.Groups {
			for _, m := range members {
				sinks[m] = struct{}{}
			}
		}
	}
	notify := "manager"
	if dispCfg, err := config.LoadDispatchConfig(root); err == nil && dispCfg.NotifyOnComplete != "" {
		notify = dispCfg.NotifyOnComplete
	}
	sinks[notify] = struct{}{}
	for _, e := range escalationTargets() {
		sinks[e] = struct{}{}
	}

	var omitted []string
	for s := range sinks {
		if _, ok := inSet[s]; !ok {
			omitted = append(omitted, s)
		}
	}
	sort.Strings(omitted)
	for _, name := range omitted {
		fmt.Fprintf(cmd.ErrOrStderr(),
			"warning: %q is a mail/notify target but is not in the startup set; its mail will sit unprocessed until it next runs\n", name)
	}

	// #672 AC-5 startup half (decisions.md D6): an escalation recipient that CANNOT RECEIVE is a
	// louder failure than a sink that merely runs later. The neutral line above does not distinguish
	// "will run later" from "the recovery ladder has nowhere to deliver a halt": the baseline incident
	// was five "RECOVERY HALTED (escalation undelivered)" lines piling up with nothing reaching a
	// human. When recoveryRecipientReachable is false — the recipient is not in agents.json, or is
	// neither live nor in the startup set — say so prominently and specifically, so the route is fixed
	// before a halt needs it rather than after.
	//
	// Only escalationTarget receives recovery's mail, so only its line names the recovery halt. A
	// sink missing from agents.json is told to join the roster rather than startup.json:
	// recoveryRecipientReachable requires the roster first, and af install refuses a role it lacks.
	for _, e := range escalationTargets() {
		if reachable, _ := recoveryRecipientReachable(root, e); reachable {
			continue
		}
		if e == escalationTarget {
			fmt.Fprintf(cmd.ErrOrStderr(),
				"warning: escalation recipient %q CANNOT RECEIVE a recovery-halt escalation at startup "+
					"(not live and not in the startup set); RECOVERY HALTED escalations would go undelivered — "+
					"add %q to startup.json agents or start it now\n", e, e)
			continue
		}
		if _, ok := agentsCfg.Agents[e]; !ok {
			fmt.Fprintf(cmd.ErrOrStderr(),
				"warning: escalation recipient %q CANNOT RECEIVE an operator escalation: it is not in agents.json, "+
					"so its escalation mail would go undelivered — add it to agents.json, then run 'af install %s'\n", e, e)
			continue
		}
		fmt.Fprintf(cmd.ErrOrStderr(),
			"warning: escalation recipient %q CANNOT RECEIVE an operator escalation at startup "+
				"(not live and not in the startup set); its escalation mail would go undelivered — "+
				"add %q to startup.json agents or start it now\n", e, e)
	}
}

// launchWatchdog health-gates the long-lived af-watchdog session (#309 AC-4). It
// mirrors session.Manager.Start's zombie gate, but the watchdog pane runs the
// `af` binary, so liveness is af-pane liveness (IsAgentRunning(ws, "af")), NOT
// IsClaudeRunning. A confirmed-dead watchdog (session present but `af` not
// running) is killed and recreated; a healthy one is left undisturbed; an absent
// one is created. Per design R-5 it is conservative: it kills only a session it
// has confirmed present-but-not-live, never on an ambiguous read. The (re)created
// session is given AF_ROOT (W2) so the watchdog can resolve its factory root even
// if its own cwd is later deleted.
func launchWatchdog(cmd *cobra.Command, t cmdTmux, root string, scope []string, agentsCfg *config.AgentConfig) error {
	// #596 Decision 4 — DELIBERATE REVISION of the issue-#408 skip. `af up` used to
	// mirror the watchdog's own refusal by not creating the session at all on an empty
	// or all-unknown scope. It now always launches: the empty-scope case was leaving the
	// factory's own default configuration with no recovery process running, which is the
	// incident this design exists to prevent. What an empty scope narrows is the PANE
	// surface, and that narrowing is enforced inside the watchdog (resolveWatchdogScope),
	// not by withholding the process. Best-effort throughout: nothing here sets
	// allOK=false or changes af up's exit code (W1).
	pane := watchdogPaneScopeState(scope, agentsCfg)
	if pane.inert {
		fmt.Fprintf(cmd.OutOrStdout(),
			"watchdog: pane monitoring inert — %s; starting in recovery-only mode "+
				"(occupancy recovery still covers every live agent)\n", pane.reason)
		// Only a genuine misconfiguration earns the durable breadcrumb. An omitted
		// scope is a supported way to run, and writing an error record for the default
		// configuration would train operators to ignore the file.
		if pane.misconfigured {
			if err := writeWatchdogLastError(root, "af up: watchdog pane monitoring inert — "+pane.reason); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to write watchdog breadcrumb: %v\n", err)
			}
		}
	}

	watchdogSession := session.WatchdogSessionName()
	// Launch a BARE `af watchdog` (issue #408 Phase 3): the watchdog self-scopes from
	// startup.json.watchdog_agents (Phase 2) and the --agents flag no longer exists,
	// so the launch string carries no scope argument. Both the fresh-launch and
	// zombie-recreate paths fall through to the same SendKeysDelayed below.
	watchdogCmd := "af watchdog"
	if running, _ := t.HasSession(watchdogSession); running {
		// Checked before the healthy return, so another factory's healthy watchdog is not
		// taken for ours.
		if _, err := checkSessionOwner(cmd.ErrOrStderr(), t, watchdogSession, root); err != nil {
			return fmt.Errorf("%w; watchdog not replaced", err)
		}
		if t.IsAgentRunning(watchdogSession, "af") {
			return nil // healthy — leave it undisturbed
		}
		// Zombie — tmux session alive but `af watchdog` dead. Kill and recreate.
		if err := t.KillSession(watchdogSession); err != nil { //af:teardown:restorative
			return fmt.Errorf("failed to kill stale watchdog: %w", err)
		}
	}
	if err := t.NewSession(watchdogSession, root); err != nil {
		return fmt.Errorf("failed to create watchdog session: %w", err)
	}
	if err := t.SetEnvironment(watchdogSession, "AF_ROOT", root); err != nil {
		_ = unguardedTmux(t).KillSession(watchdogSession) //af:teardown:restorative
		return fmt.Errorf("recording factory root on %s: %w", watchdogSession, err)
	}
	if err := t.SendKeysDelayed(watchdogSession, watchdogCmd, 200); err != nil {
		return fmt.Errorf("failed to start watchdog: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Started %s\n", watchdogSession)
	return nil
}

// watchdogPaneState is what `af up` can say about the watchdog's PANE surface before
// launching it. inert means that surface will monitor nothing; misconfigured separates the
// two ways that happens, because they deserve different noise levels.
type watchdogPaneState struct {
	inert         bool
	reason        string
	misconfigured bool // names were configured but do not exist — an operator error, not a choice
}

// watchdogPaneScopeState predicts the watchdog's own pane-scope resolution
// (resolveWatchdogScope) so `af up` can report it at launch time instead of leaving the
// operator to read it out of a detached tmux session.
//
// It replaces watchdogLaunchSkip, whose name and contract both said "skip the launch" — a
// decision #596 Decision 4 removed. The membership rules it encodes are unchanged: it reuses
// the Phase-1 buildWatchdogScope contract (blank-trimmed, non-nil empty map) and the
// agents.json membership idiom, and it keeps the transient-read guard (R1-L1) — a nil
// agentsCfg means the read failed, so the configured scope is presumed live rather than
// declared inert on flaky evidence. A successfully-parsed but EMPTY map is NOT a transient
// read: every configured name really is unknown (#408/PR#410, T5).
func watchdogPaneScopeState(scope []string, agentsCfg *config.AgentConfig) watchdogPaneState {
	set := buildWatchdogScope(scope, "")
	if len(set) == 0 {
		return watchdogPaneState{inert: true, reason: "no watchdog_agents configured in startup.json"}
	}
	if agentsCfg == nil {
		return watchdogPaneState{} // membership unvalidated (transient read) ⇒ presume the configured scope
	}
	var unknown []string
	for name := range set {
		if _, ok := agentsCfg.Agents[name]; ok {
			return watchdogPaneState{} // ≥1 known name ⇒ a real pane scope
		}
		unknown = append(unknown, name)
	}
	sort.Strings(unknown)
	return watchdogPaneState{
		inert:         true,
		misconfigured: true,
		reason:        fmt.Sprintf("none of watchdog_agents {%s} exist in agents.json", strings.Join(unknown, ", ")),
	}
}

// warnUnobservableAgents is the K20 provisioning pre-check: it reports, BEFORE the watchdog
// is launched, every agent whose context occupancy the recovery engine will be unable to
// read. Without it such an agent renders no snapshot, the reader honestly reports "none",
// recovery correctly declines to act on absent evidence — and the operator gets no signal
// anywhere about why recovery never fires.
//
// Two independent conditions produce that same silence, and both are checked:
//
//   - the factory-wide statusline gate is off, which short-circuits the render path before
//     it writes any snapshot at all, blinding recovery for EVERY agent at once;
//   - an individual agent's .claude/settings.json predates the statusLine key, which is what
//     registers the snapshot writer for that agent's sessions.
//
// The remediation names `af up` / `af sling` because those are what actually deliver the
// settings template, via worktree.SetupAgent → claude.EnsureSettings. `af install --init`
// reprovisions factory-root agent dirs only, so it silently does nothing for an agent living
// in a worktree — which is most of them.
//
// It writes to stderr and never to writeWatchdogLastError: that breadcrumb is the watchdog
// process's own error record, and a provisioning warning appearing there would make a
// functional launch indistinguishable from a failed one.
func warnUnobservableAgents(w io.Writer, root string, agentsCfg *config.AgentConfig) {
	if !statuslineFactoryEnabled(root) {
		fmt.Fprintln(w, "warning: the statusline gate is off, so no agent writes context-occupancy "+
			"snapshots and context-exhaustion recovery is blind for the whole factory")
		fmt.Fprintln(w, "  remediation: run `af statusline on`")
		return // the per-agent check below cannot add anything the gate has not already decided
	}
	if agentsCfg == nil {
		return
	}

	var unobservable []string
	for name := range agentsCfg.Agents {
		// resolveAgentDir is worktree-aware, so this checks the settings the agent's live
		// session actually loads rather than a factory-root copy it may never read.
		agentDir := resolveAgentDir(root, name)
		if _, err := os.Stat(agentDir); err != nil {
			continue // never provisioned; the not-provisioned surface already covers that
		}
		if !agentSettingsHasStatusLine(agentDir) {
			unobservable = append(unobservable, name)
		}
	}
	if len(unobservable) == 0 {
		return
	}
	sort.Strings(unobservable)

	// The agent names are deliberately last on the line. `af up`'s tests detect
	// "this agent was processed" with the shapes "<name>: ", "for <name>\n" and
	// "af install <name>", and several assert an agent was NOT processed — so a warning
	// that named agents in any of those shapes would silently break them.
	fmt.Fprintf(w, "warning: context-exhaustion recovery cannot observe these agents — their "+
		".claude/settings.json carries no statusLine key, so they write no occupancy snapshots: %s\n",
		strings.Join(unobservable, ", "))
	fmt.Fprintln(w, "  remediation: re-run `af up`, or `af sling` them — that is what installs the "+
		"settings template. (`af install --init` reprovisions factory-root agent dirs only; agents "+
		"in worktrees pick the key up on their next up/sling.)")
}

// recoveryResult is the per-agent outcome of reconstructHookedFormula, surfaced
// so runUp can aggregate it into the K8 run-summary breadcrumb and decide whether
// to escalate. The zero value means "nothing recovered, not ambiguous".
type recoveryResult struct {
	Recovered  bool   // exactly one in-flight instance was rebound
	InstanceID string // the rebound epic ID when Recovered, else ""
	Ambiguous  bool   // >1 open instance — could not auto-resume (the AC-4 signal)
	OpenCount  int    // number of open in-flight instances found
}

// agentRunRecord captures, per agent, how `af up` resolved its worktree and
// whether formula recovery was clean or ambiguous. It feeds the durable
// factory-root breadcrumb (.runtime/af_up_last_run) and the supervisor
// escalation mail (issue #392 K8 / AC-4).
type agentRunRecord struct {
	Agent     string
	Outcome   worktree.Outcome
	Recovered bool
	Ambiguous bool
	OpenCount int
}

// formatUpRunSummary renders the per-agent run records into the breadcrumb body.
// It names every agent with its resolution Outcome and flags any agent whose
// formula recovery was ambiguous (>1 open instance) so an operator scrolling
// past a bulk `af up` can still find what could not auto-resume.
func formatUpRunSummary(records []agentRunRecord, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "af up last run: %s\n", now.Format(time.RFC3339))
	if len(records) == 0 {
		b.WriteString("(no agents resolved a worktree this run)\n")
		return b.String()
	}
	for _, rec := range records {
		fmt.Fprintf(&b, "agent %s: outcome=%s recovered=%t", rec.Agent, rec.Outcome, rec.Recovered)
		if rec.Ambiguous {
			fmt.Fprintf(&b, " AMBIGUOUS: %d open formula instances — manual resolution required", rec.OpenCount)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// writeUpLastRun writes the run-summary breadcrumb to the FACTORY-ROOT .runtime
// (LOW-1): that directory persists across agent-worktree teardown, unlike the
// per-agent in-worktree .runtime which is the very teardown-fragile state #392
// is about. Mirrors the writeLastError idiom (MkdirAll 0o755 → WriteFile 0o644);
// the caller warns-and-continues on error so a breadcrumb failure never fails
// `af up` (C-5).
func writeUpLastRun(root, content string) error {
	runtimeDir := filepath.Join(root, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(runtimeDir, "af_up_last_run"), []byte(content), 0o644)
}

// reconstructHookedFormula rebinds a lost <agentDir>/.runtime/hooked_formula
// pointer from the durable formula-instance epic (K4, issue #392). The pointer
// is a git-ignored in-worktree cache; when a worktree is relocated or removed it
// is lost, and the next `af prime` then returns silently (outputFormulaContext,
// prime.go) — reporting "no active formula" even though the formula is still in
// flight. This reconstruction runs in `af up` before the agent's first prime so
// resume survives worktree relocation/removal.
//
// It is best-effort and self-scoped:
//   - An already-present pointer is left untouched (the cache is intact).
//   - It reads the agent's OWN formula-instance epics via the explicit
//     Filter.Assignee overlay bypass (ADR-002) — never the cross-actor opt-out
//     flag; a cross-actor read is forbidden (Sec-5a-2).
//   - It keeps only epics with >=1 non-terminal (open OR blocked) child step.
//     A default nil-Statuses child list returns exactly the non-terminal
//     children, so counting them excludes both genuinely-finished formulas and
//     the entire pre-K5 legacy population of OPEN epics whose children are all
//     closed (the MED-1 backstop — "open" alone does not imply "in flight").
//   - Exactly one qualifying instance -> rebind the pointer + stdout notice.
//   - More than one -> a stderr WARNING and rebind nothing (operator resolves).
//   - Zero -> silent (the genuinely-new-agent path, AC-5(ii); byte-identical to
//     today).
//
// Any store/daemon error is reported and swallowed so `af up` is never blocked
// or crashed (R12) — mirroring every other best-effort sub-action in the loop.
//
// It returns a recoveryResult so the caller can aggregate per-agent outcomes for
// the K8 run-summary breadcrumb and the ambiguous-recovery escalation mail. All
// stdout/stderr prints are unchanged (byte-identical to the pre-K8 behavior); the
// return value is purely additive. The zero recoveryResult means "nothing
// recovered, not ambiguous" — returned on every fast-path / error exit.
func reconstructHookedFormula(ctx context.Context, agentDir, agentName string, out, errw io.Writer) recoveryResult {
	if readHookedFormulaID(agentDir) != "" {
		return recoveryResult{} // intact in-worktree cache — leave the existing fast path untouched
	}

	store, err := newIssueStore(agentDir, os.Getenv("AF_ACTOR"))
	if err != nil {
		fmt.Fprintf(errw, "warning: %s: formula-resume store unavailable: %v (continuing)\n", agentName, err)
		return recoveryResult{}
	}

	// Self-scoped read: explicit Assignee suppresses the actor overlay; the
	// default (non-IncludeClosed) filter already excludes terminal epics.
	epics, err := store.List(ctx, issuestore.Filter{
		Assignee: agentName,
		Labels:   []string{"formula-instance"},
	})
	if err != nil {
		fmt.Fprintf(errw, "warning: %s: formula-resume query failed: %v (continuing)\n", agentName, err)
		return recoveryResult{}
	}

	var inFlight []string
	for _, epic := range epics {
		// nil Statuses (NOT IncludeClosed) => exactly the non-terminal children,
		// counting ready AND blocked steps so a sequential formula momentarily at
		// "0 ready" between closing step N and step N+1 becoming ready is not
		// misread as finished (the L3 open-step filter).
		//
		// Assignee scopes this query to the agent's own steps, which — like the
		// epic query above — suppresses the actor overlay (ADR-002). `af up` runs
		// in the launcher's process, whose AF_ACTOR is frequently a different agent
		// (e.g. a manager bringing up a specialist); without the explicit Assignee
		// the overlay would hide every agent-assigned child, collapse the count to
		// 0, and silently defeat resume in exactly that cross-actor case.
		children, childErr := store.List(ctx, issuestore.Filter{Parent: epic.ID, Assignee: agentName})
		if childErr != nil {
			fmt.Fprintf(errw, "warning: %s: formula-resume child query for %s failed: %v (continuing)\n", agentName, epic.ID, childErr)
			return recoveryResult{}
		}
		if len(children) >= 1 {
			inFlight = append(inFlight, epic.ID)
		}
	}

	switch len(inFlight) {
	case 0:
		// Silent: a genuinely-new agent, or a completed one (AC-5(ii)).
		return recoveryResult{}
	case 1:
		persistFormulaInstanceID(agentDir, inFlight[0])
		fmt.Fprintf(out, "Recovered in-flight formula %s for %s (rebound .runtime/hooked_formula)\n", inFlight[0], agentName)
		return recoveryResult{Recovered: true, InstanceID: inFlight[0], OpenCount: 1}
	default:
		fmt.Fprintf(errw, "WARNING: %s: %d open formula instances — cannot auto-resume; resolve manually\n", agentName, len(inFlight))
		return recoveryResult{Ambiguous: true, OpenCount: len(inFlight)}
	}
}

// removeRefusedWorktree takes back a worktree that an af up or a dispatch created for an agent admission then
// refused, so a refusal leaves nothing behind. A worktree it merely joined belongs to others and is left alone.
func removeRefusedWorktree(cmd *cobra.Command, root, wtID, name string) {
	meta, empty, err := worktree.RemoveAgent(root, wtID, name)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: worktree RemoveAgent: %v\n", name, err)
		return
	}
	if !empty {
		return
	}
	// Forced: worktree setup re-renders the agent's scaffold, so a worktree created moments ago is already dirty.
	if err := worktree.ForceRemove(root, meta); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: removing refused worktree %s: %v\n", name, wtID, err)
		// A meta left behind with an owner and no agents is re-adopted by FindByOwner at the next launch.
		if rmErr := os.Remove(filepath.Join(worktree.WorktreesDir(root), meta.ID+".meta.json")); rmErr != nil && !os.IsNotExist(rmErr) {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: removing refused worktree %s meta: %v\n", name, wtID, rmErr)
		}
	}
}

var userScopeEnvFn = readUserScopeEnv

func readUserScopeEnv() map[string]json.RawMessage {
	scope, err := readClaudeUserScope()
	if err != nil {
		return nil
	}
	return scope.Env
}

// warnUserScopeEnvConflicts names a key the user-scope settings.json sets differently from a launched
// profile, because every session's processes see the user-scope value, which for a window key can override
// the profile's window. Values are printed only for the two window keys: user-scope env may hold credentials.
func warnUserScopeEnvConflicts(w io.Writer, launchedEnv map[string][]config.EnvVar) {
	env := userScopeEnvFn()
	if len(env) == 0 {
		return
	}
	path := filepath.Join(claudeConfigDir(), "settings.json")
	for _, profile := range sortedMapKeys(launchedEnv) {
		for _, e := range launchedEnv[profile] {
			raw, ok := env[e.Key]
			if !ok {
				continue
			}
			var value string
			if json.Unmarshal(raw, &value) != nil {
				value = string(raw)
			}
			if value == e.Value {
				continue
			}
			line := fmt.Sprintf("warning: user-scope Claude Code settings (%s) set env %s, which profile %q also exports with a different value; every session's processes see the user-scope value", path, e.Key, profile)
			if e.Key == config.EnvMaxContextTokens || e.Key == "CLAUDE_CODE_AUTO_COMPACT_WINDOW" {
				line += fmt.Sprintf(", which can override the profile's window (user scope %s, profile %s)", value, e.Value)
			}
			fmt.Fprintln(w, line)
		}
	}
}
