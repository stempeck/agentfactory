package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/checkpoint"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/mail"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/templates"
	"github.com/stempeck/agentfactory/internal/tmux"
	"github.com/stempeck/agentfactory/internal/worktree"
)

// fallbackCaller is the routable default recipient synthesized when no
// dispatching agent can be resolved. Must be a real, seeded mailbox so that
// {{orchestrator}} step signals and WORK_DONE mail are deliverable (unlike the
// former "@cli" sentinel, which the mail router rejects as an unknown @group).
const fallbackCaller = "manager"

var (
	slingFormulaName  string
	slingVars         []string
	slingAgent        string
	slingNoLaunch     bool
	slingReset        bool
	slingCaller       string
	slingPersistent   bool
	slingModel        string
	slingSkipFitness  bool
	slingAcceptWindow bool
	slingBare         bool
	slingInputDigest  string
)

// InstantiateParams contains parameters for formula instantiation.
// Decoupled from package globals so both runFormulaInstantiation()
// and dispatchToSpecialist() can provide values.
type InstantiateParams struct {
	Ctx             context.Context
	FormulaName     string
	CLIVars         []string
	AgentName       string
	Root            string
	WorkDir         string
	TaskDescription string
	CallerIdentity  string

	// Model is this launch's --model selection. It is carried here rather than read from the
	// package global because the marker on disk is not written until session launch, i.e.
	// after instantiation records what model the run began with.
	Model string

	// InputDigest is the caller's attestation of what this run was based on (#678 K1), threaded
	// like CLIVars rather than read from the global so instantiation stays a function of its
	// arguments — a record field whose value depended on the previously-run test's leftovers would
	// be exactly the kind of unattributable figure this family exists to eliminate.
	InputDigest string

	Cmd *cobra.Command
}

var slingCmd = &cobra.Command{
	Use:   "sling [task]",
	Short: "Instantiate a formula or dispatch a task to a specialist agent",
	Long: `Sling parses a formula TOML file, creates step beads with DAG
dependencies via bd, and launches an agent in a tmux session.

Specialist dispatch mode: when --agent names a specialist (an agent with a
formula field in agents.json), the agent's formula is instantiated with the
task injected as a variable and embedded in the bead description.

Formula succession: if a prior formula is still active in the target workspace,
sling errors and directs you to --reset. See USING_AGENTFACTORY.md "Formula
Succession" for details.

Examples:
  af sling --formula my-workflow --var issue=bd-42 --agent manager
  af sling --agent my-agent "implement issue #42"
  af sling --agent my-agent --bare`,
	Args: cobra.MaximumNArgs(1),
	RunE: runSling,
}

func init() {
	slingCmd.Flags().StringVar(&slingFormulaName, "formula", "", "Formula name to instantiate")
	// StringArrayVar (not StringSliceVar): each --var is taken verbatim as one element,
	// so a comma in a value (e.g. --var pr_uri=a,b) is preserved instead of being
	// CSV-split into a malformed second var. --var is repeatable for multiple variables.
	slingCmd.Flags().StringArrayVar(&slingVars, "var", nil, "Variable in key=val format (repeatable)")
	slingCmd.Flags().StringVar(&slingAgent, "agent", "", "Agent to dispatch to or launch")
	slingCmd.Flags().BoolVar(&slingNoLaunch, "no-launch", false, "Create beads only, skip tmux session launch")
	slingCmd.Flags().BoolVar(&slingReset, "reset", false, "Force-reset target agent: close beads, remove worktree (even if dirty), clean all runtime state")
	slingCmd.Flags().StringVar(&slingCaller, "caller", "", "Explicit caller identity for WORK_DONE mail (used by dispatch)")
	slingCmd.Flags().MarkHidden("caller")
	slingCmd.Flags().BoolVar(&slingPersistent, "persistent", false, "Keep session alive after formula completion (do not auto-terminate). !IMPORTANT! ONLY used in formulas instructions, not ad-hoc specialist dispatch. Use with caution: the session will not auto-terminate on formula completion.")
	slingCmd.Flags().StringVar(&slingModel, "model", "", "Per-agent model profile (or raw model id) from models.json — overrides the per-agent default for this launch")
	slingCmd.Flags().BoolVar(&slingSkipFitness, "skip-fitness", false, "Launch a non-loopback model profile without a fitness attestation (loud override; see `af config models attest`)")
	slingCmd.Flags().BoolVar(&slingAcceptWindow, "accept-window", false, "Launch despite a measured or recorded context-window shortfall (always prints the warning)")
	slingCmd.Flags().BoolVar(&slingBare, "bare", false, "Sling an --agent with no task, for a recurring or scheduled re-sling (creates no assignment bead)")
	slingCmd.Flags().StringVar(&slingInputDigest, "input-digest", "", "SHA-256 (64 lowercase hex) of the frozen inputs this run is based on, recorded on the instance_start record")
	rootCmd.AddCommand(slingCmd)
}

func runSling(cmd *cobra.Command, args []string) error {
	start := time.Now()

	if err := validateSlingArgs(slingFormulaName, slingAgent, args, slingBare); err != nil {
		return err
	}

	// Rejected here, before anything is created, and REJECTED rather than ignored (#678 K1). This
	// value is an attestation: it says the run was based on inputs whose content hashes to exactly
	// this. A malformed digest accepted and recorded would be an attestation to nothing, and the
	// records carrying it would be indistinguishable from records carrying a real one — so the
	// failure has to happen while it is still the caller's problem.
	if err := validateInputDigest(slingInputDigest); err != nil {
		return err
	}

	wd, err := getWd()
	if err != nil {
		return err
	}

	root, err := resolveInvokerRoot(wd)
	if err != nil {
		return err
	}

	// Both paths below already carry cmd.Context() into the frame that records, so replacing
	// the command's context here reaches the recording site without changing a single
	// signature — and the pipeline those signatures front carries dozens of test call sites.
	cmd.SetContext(withVerbTelemetry(cmd.Context(), verbTelemetry{
		verb:    "sling",
		start:   start,
		enabled: telemetryFactoryEnabled(root),
	}))

	fmt.Fprintf(cmd.OutOrStdout(), "factory: %s\n", root)

	// Specialist dispatch: --agent without --formula
	if slingFormulaName == "" && slingAgent != "" {
		// A bare sling reaches here with no positional argument at all, so the task is read
		// defensively rather than indexed. Downstream, an empty task is the signal for every
		// task-conditional behaviour: no assignment bead, no positional-text bridge, no synthetic
		// task var.
		task := ""
		if len(args) > 0 {
			task = args[0]
		}
		return dispatchToSpecialist(cmd, root, wd, slingAgent, task)
	}

	// Formula instantiation path (existing behavior)
	return runFormulaInstantiation(cmd, root, wd, args)
}

// validateSlingArgs checks that the flag/arg combination is valid.
//
// bare is threaded as a parameter rather than read from the package global so this stays a pure
// predicate: sling_web_argv_contract_test.go asserts the web console's argv against it directly,
// and a global read would make that cross-module contract depend on whatever the previously-run
// test left behind. It follows the precedent --skip-fitness set, which was likewise threaded
// through its call sites instead of reaching for the flag variable.
func validateSlingArgs(formulaName, agent string, args []string, bare bool) error {
	if formulaName == "" && agent == "" {
		return fmt.Errorf("--formula is required unless --agent is provided with a task")
	}
	if formulaName == "" && agent != "" && !bare {
		// Specialist dispatch requires a task string. --bare waives exactly this rule and nothing
		// else: a recurring schedule has no triggering item to describe (issue #610), so the
		// dispatcher's fire argv carries no positional task at all. Every taskless invocation that
		// does not opt in stays rejected with this message byte-for-byte.
		if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
			return fmt.Errorf("task description required: af sling --agent %s \"<task>\"", agent)
		}
	}
	return nil
}

// inputDigestPattern is the shape of a SHA-256 hex digest and nothing else. Lowercase only, because
// a digest is compared for equality by every consumer that will ever read it and two spellings of
// the same hash would compare unequal — the check exists to make "same inputs" mean same inputs.
var inputDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// inputDigestAnyCasePattern exists only to tell the caller WHICH rule it broke; it is never a
// gate. Nothing is accepted through it.
var inputDigestAnyCasePattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// validateInputDigest accepts an absent digest and rejects a malformed one. The error NAMES the rule
// rather than reporting a bad value, because the caller is a script that computed the hash and needs
// to know which property it failed, not that its own argument came back.
//
// A correct-length digest is reported on its case rather than its length. `sha256sum | tr a-f A-F`,
// or any of the several hashers that emit uppercase, produces exactly 64 characters, and telling
// that caller "got 64 characters" describes the one property of its argument that was right.
func validateInputDigest(digest string) error {
	if digest == "" || inputDigestPattern.MatchString(digest) {
		return nil
	}
	const rule = "--input-digest must be 64 lowercase hexadecimal characters (a SHA-256 digest)"
	if inputDigestAnyCasePattern.MatchString(digest) {
		return fmt.Errorf("%s, got uppercase hexadecimal", rule)
	}
	return fmt.Errorf("%s, got %d characters", rule, len(digest))
}

// dispatchToSpecialist instantiates the specialist agent's formula and launches
// the agent session. The task is injected as a synthetic CLI variable and
// embedded in the formula instance bead description. Session launch uses
// launchAgentSession (no initial prompt), so the startup nudge fires and
// af prime delivers formula context.
func dispatchToSpecialist(cmd *cobra.Command, root, callerWd, agentName, task string) error {
	// 1. Validate the agent is a specialist
	entry, err := resolveSpecialistAgent(root, agentName)
	if err != nil {
		return err
	}

	// Refuse before the --reset branch stops a live agent or a worktree is created, so a refused dispatch
	// leaves nothing behind; the admission inside instantiateFormulaWorkflow stays authoritative.
	if err := precheckNamedFormula(root, entry.Formula); err != nil {
		var r *integrationRefusal
		if errors.As(err, &r) {
			reportSlingRefusal(cmd.OutOrStdout(), cmd.ErrOrStderr(), root, dispatchCaller(callerWd, root), agentName, dispatchRefusalItem(task, entry.Formula), r)
		}
		return err
	}
	if !slingNoLaunch && !slingAcceptWindow {
		if err := precheckWindowGate(root, agentName, slingModel, entry.Model, cmd.ErrOrStderr()); err != nil {
			var wr *windowRefusal
			if errors.As(err, &wr) {
				reportWindowRefusal(cmd.OutOrStdout(), wr)
			}
			return err
		}
	}

	agentDir := config.AgentDir(root, agentName)

	// Pre-flight: check if agent is already running BEFORE creating beads
	mgr := session.NewManager(root, agentName, entry)
	if slingReset {
		// #548 P5: gate the reset stop through the same tiered authority model as `af down`. The
		// operator path short-circuits to a byte-identical no-op BEFORE any probe (the web console
		// spawns this as an Operator; parity gap 1). In agent context, refuse (reusing the K1
		// refusal verbatim) only when the target is RUNNING, the stop is not tier-granted by
		// scopedStopAllowed, and the caller is not the dispatch daemon — the daemon re-slings
		// specialists it did not dispatch and is admitted by its own session identity
		// (CurrentSessionName() == DispatchSessionName()). The not-running carve-out keeps
		// first-dispatch and redispatch-after-crash working.
		if callerAuthority() == AuthorityAgent {
			agentsCfg, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
			if err != nil {
				return err
			}
			tx := newCmdTmux()
			running, err := tx.HasSession(session.SessionName(agentName))
			if err != nil {
				// Fail closed: an unreadable running-state must not let an unauthorized
				// agent-context caller fall through to mgr.Stop() + resetAgentState (a
				// destructive reset). Treat the target as running so the refusal below can
				// fire; the scoped/daemon carve-outs still admit legitimate callers.
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot determine if %s is running (%v); treating as running and requiring operator authority\n", agentName, err)
				running = true
			}
			_, scoped := scopedStopAllowed(agentName, agentsCfg.Agents)
			isDaemon := false
			if cur, curErr := tx.CurrentSessionName(); curErr == nil {
				isDaemon = cur == session.DispatchSessionName()
			}
			if running && !scoped && !isDaemon {
				return requireOperatorTeardown("af sling --reset")
			}
		}
		err := mgr.Stop() //af:teardown:gated
		rec := teardownRecord{Root: root}
		var foreign *session.ForeignSessionError
		switch {
		case err == nil:
			rec.Stopped = []string{session.SessionName(agentName)}
		case errors.As(err, &foreign):
			rec.Skipped = []string{skippedSession(foreign)}
		}
		appendTeardownRecord(rec)
		if err != nil && !errors.Is(err, session.ErrNotRunning) {
			return fmt.Errorf("af sling --reset: %s not stopped, nothing reset: %w", agentName, err)
		}
		if err := resetAgentState(cmd.Context(), cmd.OutOrStdout(), root, agentName, config.CloseReasonResetSling); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: reset incomplete for %s: %v\n", agentName, err)
		}
	} else if !slingNoLaunch {
		// Not resetting — check if agent is running and fail early
		sessionID := session.SessionName(agentName)
		t := tmux.NewTmux()
		if running, _ := t.HasSession(sessionID); running {
			return fmt.Errorf("%s is already running; use --reset to stop and re-dispatch, "+
				"or af down %s first", agentName, agentName)
		}
	}

	// Load factory config for MaxWorktrees cap
	factoryCfg, fcErr := config.LoadFactoryConfig(config.FactoryConfigPath(root))
	if fcErr != nil {
		return fmt.Errorf("loading factory config: %w", fcErr)
	}

	// Worktree resolution — unified start-time check (issue #86).
	envWT := os.Getenv("AF_WORKTREE")
	envWTID := os.Getenv("AF_WORKTREE_ID")
	creator, _ := resolveAgentName(callerWd, root)

	// Issue #188: non-specialist callers (orchestrators like manager/supervisor)
	// dispatch independent work — each agent needs its own worktree. Only
	// specialists (formula-bearing agents) do collaborative dispatch where
	// worktree sharing is correct.
	if creator != "" {
		if callerEntry, err := resolveCallerAgent(root, creator); err == nil && callerEntry.Formula == "" {
			envWT = ""
			envWTID = ""
			creator = ""
		}
	}

	worktreePath, worktreeID, outcome, wtErr := worktree.ResolveOrCreate(root, agentName, creator, envWT, envWTID, worktree.CreateOpts{MaxWorktrees: factoryCfg.MaxWorktrees})
	if wtErr != nil {
		return fmt.Errorf("worktree creation failed for %s: %w", agentName, wtErr)
	}
	if worktreePath != "" {
		wtAgentDir, setupErr := worktree.SetupAgent(root, worktreePath, agentName, outcome.IsCreated())
		if setupErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: worktree SetupAgent: %v\n", setupErr)
		} else {
			agentDir = wtAgentDir
		}
		if outcome.IsCreated() {
			fmt.Fprintf(cmd.OutOrStdout(), "Created worktree %s for %s\n", worktreeID, agentName)
		}
	}

	// 2. Persist caller identity for WORK_DONE mail routing.
	// Remove any stale caller file from a previous dispatch, then write.
	// This MUST happen BEFORE instantiateFormulaWorkflow because
	// persistFormulaCaller has no-overwrite semantics.
	os.Remove(filepath.Join(agentDir, ".runtime", "formula_caller"))
	os.Remove(filepath.Join(agentDir, ".runtime", "hooked_formula"))
	os.Remove(filepath.Join(agentDir, ".runtime", "dispatch_owner"))
	os.Remove(integrationPinPath(agentDir))
	var callerIdentity string
	if slingCaller != "" {
		callerIdentity = slingCaller
		persistFormulaCaller(agentDir, callerIdentity)
	} else {
		callerIdentity = ensureCallerIdentity(callerWd, root, agentDir, cmd.ErrOrStderr())
	}
	// Provenance for scoped-stop authorization (#548 P3). Written on the DISPATCH path only —
	// never by instantiateFormulaWorkflow (a self-slung formula must not mint stop-rights) —
	// and paired with the stale-remove above rather than persistFormulaCaller's no-overwrite
	// idiom, so a --persistent re-dispatch replaces the previous owner instead of inheriting it.
	writeDispatchOwner(agentDir, callerIdentity)
	if !slingPersistent {
		writeDispatchedMarker(agentDir, callerIdentity)
	}

	if !templates.New().HasRole(agentName) {
		fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: agent %q template not embedded in binary. Agent will function via workspace CLAUDE.md.\n", agentName)
	}

	// 3. Instantiate the agent's formula with the task as a synthetic CLI var
	params := InstantiateParams{
		Ctx:             cmd.Context(),
		FormulaName:     entry.Formula,
		CLIVars:         buildSpecialistCLIVars(slingVars, task),
		AgentName:       agentName,
		Root:            root,
		WorkDir:         agentDir,
		TaskDescription: task,
		CallerIdentity:  callerIdentity,
		Model:           slingModel,
		InputDigest:     slingInputDigest,
		Cmd:             cmd,
	}

	if _, _, _, err := instantiateFormulaWorkflow(params, cmd.OutOrStdout()); err != nil {
		var r *integrationRefusal
		if errors.As(err, &r) {
			if worktreePath != "" && outcome.IsCreated() {
				removeRefusedWorktree(cmd, root, worktreeID, agentName)
			}
			reportSlingRefusal(cmd.OutOrStdout(), cmd.ErrOrStderr(), root, callerIdentity, agentName, dispatchRefusalItem(task, entry.Formula), r)
		} else if callerIdentity != "" && callerIdentity != "@cli" {
			if store, storeErr := storeForMail(root); storeErr == nil {
				if router, routerErr := mail.NewRouter(root, store); routerErr == nil {
					msg := mail.NewMessage(agentName, callerIdentity, "SKILL_MISSING: "+agentName, fmt.Sprintf("Dispatch to %s failed: %v", agentName, err))
					_ = router.Send(cmd.Context(), msg)
				}
			}
		}
		return err
	}

	clearSlingRefusalReports(root, agentName, dispatchRefusalItem(task, entry.Formula))
	fmt.Fprintf(cmd.OutOrStdout(), "Dispatched to %s: %s\n", session.SessionName(agentName), task)

	// 4. Launch the agent session (unless --no-launch)
	if slingNoLaunch {
		return nil
	}

	if err := launchAgentSession(cmd, root, agentName, worktreePath, worktreeID, slingModel, launchGates{SkipFitness: slingSkipFitness, AcceptWindow: slingAcceptWindow}); err != nil {
		var wr *windowRefusal
		if errors.As(err, &wr) {
			reportWindowRefusal(cmd.OutOrStdout(), wr)
		}
		return err
	}
	ensureSlingWatchdog(cmd, root)
	return nil
}

// buildSpecialistCLIVars appends the synthetic task var to the operator's --var list, and only
// when there is a task to carry.
//
// The synthetic element goes on LAST and parseCLIVars is last-wins, so appending it
// unconditionally would let an empty task blank out a caller's own `--var task=...`. That is not
// hypothetical: a bare sling is precisely the taskless case, and a recurring schedule's standing
// vars are the one place a `task` key is likely to be set deliberately. A bare sling therefore
// carries no task var at all — matching the design's "no auto-bead, no task var" — while a
// task-bearing dispatch is byte-identical to before.
//
// The input slice is copied rather than appended to in place: slingVars is a package global backed
// by a shared array, and two dispatches in one process must not see each other's synthetic var.
func buildSpecialistCLIVars(vars []string, task string) []string {
	out := make([]string, len(vars), len(vars)+1)
	copy(out, vars)
	if task == "" {
		return out
	}
	return append(out, fmt.Sprintf("task=%s", task))
}

// resolveSpecialistAgent loads agents.json and validates that the named agent
// is a specialist (has a formula field).
func resolveSpecialistAgent(root, agentName string) (config.AgentEntry, error) {
	agentsPath := config.AgentsConfigPath(root)
	agentsCfg, err := config.LoadAgentConfig(agentsPath)
	if err != nil {
		return config.AgentEntry{}, fmt.Errorf("loading agents config: %w", err)
	}

	entry, ok := agentsCfg.Agents[agentName]
	if !ok {
		return config.AgentEntry{}, fmt.Errorf("agent %q not found in agents.json", agentName)
	}

	if entry.Formula == "" {
		return config.AgentEntry{}, fmt.Errorf("agent %q is not a specialist (no formula field in agents.json)", agentName)
	}

	if err := refusePluginAgentWithoutTemplate(root, agentName); err != nil {
		return config.AgentEntry{}, err
	}

	return entry, nil
}

// refusePluginAgentWithoutTemplate is the K14 gated runtime refusal (issue #538). A
// manifest-owned agent whose role template is NOT embedded in THIS binary would launch
// under a substituted generic identity: its CLAUDE.md is rendered from the
// manager/autonomous template, and templates.RenderIdentity only warns on stderr. A
// warning is not a refusal, so we refuse here, upstream of prime (whose HasRole warning
// is stderr-to-nobody in the headless hook path) and of dispatch (membership-only,
// config/dispatch.go:113-116). Dormant
// without plugins.json: LoadPluginsConfig returns an empty map for an absent file, so
// OwnsAgent is always false and this never fires (AC-6).
//
// An embedded agent is never refused: substitution happens only when the role is not
// embedded, so no manifest state can put it at risk. For a non-embedded agent a present
// but unloadable plugins.json fails closed — its ownership is unknowable, and treating it
// as unowned would reopen exactly the substitution this guard exists to stop.
func refusePluginAgentWithoutTemplate(root, agentName string) error {
	if templates.New().HasRole(agentName) {
		return nil
	}
	manifestPath := config.PluginsConfigPath(root)
	manifest, err := config.LoadPluginsConfig(manifestPath)
	if err != nil {
		return fmt.Errorf("agent %q has no role template embedded in this binary and plugin ownership is unknown because %s cannot be loaded: %w; refusing to launch it under a substituted identity — repair or restore plugins.json, then retry", agentName, manifestPath, err)
	}
	if plugin, owned := manifest.OwnsAgent(agentName); owned {
		return fmt.Errorf("agent %q is owned by plugin %q but its role template is NOT embedded in this binary; re-run `af plugin install %s` from the main checkout, then `af plugin verify %s`", agentName, plugin, plugin, plugin)
	}
	return nil
}

// resolveCallerAgent loads agents.json and returns the entry for the named agent.
func resolveCallerAgent(root, agentName string) (config.AgentEntry, error) {
	agentsCfg, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		return config.AgentEntry{}, err
	}
	entry, ok := agentsCfg.Agents[agentName]
	if !ok {
		return config.AgentEntry{}, fmt.Errorf("agent %q not found", agentName)
	}
	return entry, nil
}

// recordInlineResetBoundary ends the run in wd's .runtime, which the inline reset is about to
// remove. When --agent names someone other than wd's agent, the beads closed and the .runtime
// removed belong to two different agents, so no one run is ended and no boundary is written.
func recordInlineResetBoundary(root, wd string) {
	agent, err := detectAgentName(wd, root)
	if err != nil || (slingAgent != "" && slingAgent != agent) {
		return
	}
	recordRunBoundary(root, wd, agent, "sling")
}

// runFormulaInstantiation is the original formula-based sling path.
// It constructs InstantiateParams from package globals and delegates
// to instantiateFormulaWorkflow. The launch decision stays here.
func runFormulaInstantiation(cmd *cobra.Command, root, wd string, args []string) error {
	if slingReset {
		// A refused formula must not close the agent's beads and wipe its .runtime first (D20).
		if err := precheckNamedFormula(root, slingFormulaName); err != nil {
			return err
		}
		if !slingNoLaunch && !slingAcceptWindow {
			agent := slingAgent
			if agent == "" {
				agent, _ = detectAgentName(wd, root)
			}
			// --reset never stops a running session, so a live agent is not launched and not gated.
			if entry, err := resolveCallerAgent(root, agent); err == nil && !agentSessionLive(root, agent) {
				if err := precheckWindowGate(root, agent, slingModel, entry.Model, cmd.ErrOrStderr()); err != nil {
					var wr *windowRefusal
					if errors.As(err, &wr) {
						reportWindowRefusal(cmd.OutOrStdout(), wr)
					}
					return err
				}
			}
		}
		if verbTelemetryFrom(cmd.Context()).enabled {
			recordInlineResetBoundary(root, wd)
		}
		if slingAgent != "" {
			store, err := newIssueStore(root, slingAgent)
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: cannot initialize store for bead cleanup: %v\n", slingAgent, err)
			} else {
				closedCount := closeAgentBeads(cmd.Context(), store, slingAgent, config.CloseReasonResetFormulaSling)
				if closedCount > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s: closed %d formula beads\n", slingAgent, closedCount)
				}
			}
		}
		os.RemoveAll(filepath.Join(wd, ".runtime"))
		checkpoint.Remove(wd)
	}

	params := InstantiateParams{
		Ctx:         cmd.Context(),
		FormulaName: slingFormulaName,
		CLIVars:     slingVars,
		AgentName:   slingAgent,
		Root:        root,
		WorkDir:     wd,
		Model:       slingModel,
		InputDigest: slingInputDigest,
		Cmd:         cmd,
	}

	_, _, agentName, err := instantiateFormulaWorkflow(params, cmd.OutOrStdout())
	if err != nil {
		return err
	}

	// Launch agent session (unless --no-launch)
	if slingNoLaunch {
		return nil
	}

	if agentName == "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: no agent specified and could not detect role, skipping session launch\n")
		return nil
	}

	// K14 must run before worktree setup, which would otherwise render a substituted
	// CLAUDE.md for a non-embedded plugin agent. Fatal, like a window refusal below
	// and unlike any other launch failure.
	if err := refusePluginAgentWithoutTemplate(root, agentName); err != nil {
		return fmt.Errorf("formula beads for %s were created, but its session was not set up or launched: %w; after remediating, run `af up %s`", agentName, err, agentName)
	}

	fmFactoryCfg, fmFcErr := config.LoadFactoryConfig(config.FactoryConfigPath(root))
	if fmFcErr != nil {
		return fmt.Errorf("loading factory config: %w", fmFcErr)
	}

	envWT := os.Getenv("AF_WORKTREE")
	envWTID := os.Getenv("AF_WORKTREE_ID")
	creator, _ := resolveAgentName(wd, root)
	worktreePath, worktreeID, outcome, wtErr := worktree.ResolveOrCreate(root, agentName, creator, envWT, envWTID, worktree.CreateOpts{MaxWorktrees: fmFactoryCfg.MaxWorktrees})
	if wtErr != nil {
		return fmt.Errorf("worktree creation failed for %s: %w", agentName, wtErr)
	}
	if worktreePath != "" {
		if _, setupErr := worktree.SetupAgent(root, worktreePath, agentName, outcome.IsCreated()); setupErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: worktree SetupAgent: %v\n", setupErr)
			return fmt.Errorf("worktree setup failed for %s: %w", agentName, setupErr)
		}
		if outcome.IsCreated() {
			fmt.Fprintf(cmd.OutOrStdout(), "Created worktree %s for %s\n", worktreeID, agentName)
		}
	}

	if err := launchAgentSession(cmd, root, agentName, worktreePath, worktreeID, slingModel, launchGates{SkipFitness: slingSkipFitness, AcceptWindow: slingAcceptWindow}); err != nil {
		// A running session receives the new beads, so a refusal against it launched nothing that failed.
		var wr *windowRefusal
		if errors.As(err, &wr) && !agentSessionLive(root, agentName) {
			reportWindowRefusal(cmd.OutOrStdout(), wr)
			if outcome.IsCreated() {
				removeRefusedWorktree(cmd, root, worktreeID, agentName)
			}
			return fmt.Errorf("formula beads for %s were created, but its session was not launched: %w", agentName, err)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: session launch failed: %v\n", err)
		// Non-fatal — beads were created successfully
	} else {
		ensureSlingWatchdog(cmd, root)
	}

	return nil
}

// instantiateFormulaWorkflow performs the full formula instantiation pipeline:
// formula discovery, parsing, variable resolution, bead creation, DAG wiring,
// and runtime file persistence. It does not read package globals.
// Callers must populate params.Ctx (both production call sites pass
// cmd.Context(); tests should pass t.Context()).
func instantiateFormulaWorkflow(params InstantiateParams, w io.Writer) (string, map[string]string, string, error) {
	ctx := params.Ctx

	// 1. Find formula file — pass the already-validated root (thread 7a); never cwd.
	formulaPath, err := formula.FindFormulaFile(params.FormulaName, params.Root)
	if err != nil {
		return "", nil, "", fmt.Errorf("finding formula: %w", err)
	}

	// 2. Parse and validate (Parse calls Validate internally)
	f, err := formula.ParseFile(formulaPath)
	if err != nil {
		return "", nil, "", fmt.Errorf("parsing formula %s: %w", formulaPath, err)
	}

	// 2.1 Validate declared agents against agents.json (AC-3 from GH#122).
	agentsCfg, err := config.LoadAgentConfig(config.AgentsConfigPath(params.Root))
	if err != nil {
		return "", nil, "", fmt.Errorf("loading agents config: %w", err)
	}
	if err := f.ValidateAgents(agentsCfg); err != nil {
		return "", nil, "", fmt.Errorf("validating formula agents: %w", err)
	}

	// 2.2 Validate declared skills are available (AC-1, AC-2 from GH#241).
	skillsDir := filepath.Join(params.Root, ".claude", "skills")
	if err := f.ValidateSkills(skillsDir); err != nil {
		return "", nil, "", fmt.Errorf("validating formula skills: %w", err)
	}

	// 2.3 Admit declared integrations before any bead, hooked_formula or pin exists.
	bound, integrationReports, err := admitFormulaIntegrations(ctx, params.Cmd, params.Root, f)
	for _, r := range integrationReports {
		fmt.Fprintln(w, r)
	}
	if err != nil {
		return "", nil, "", err
	}

	// 3. Resolve variables
	cliVars, err := parseCLIVars(params.CLIVars)
	if err != nil {
		return "", nil, "", err
	}

	// 3.1. Detect caller identity early (before variable resolution)
	// so {{orchestrator}} can be injected into resolvedVars for expandStepVars.
	callerIdentity := params.CallerIdentity
	if callerIdentity == "" {
		callerIdentity, _, _ = detectRole(params.WorkDir, params.Root)
		if callerIdentity == "" {
			callerIdentity = fallbackCaller
			if _, ok := agentsCfg.Agents[fallbackCaller]; !ok {
				fmt.Fprintf(w, "warning: fallback caller %q is not present in agents.json; WORK_DONE/orchestrator mail may be undeliverable (run `af install --init` to re-seed it)\n", fallbackCaller)
			}
		}
	}

	agentName := params.AgentName
	if agentName == "" {
		agentName, _ = detectAgentName(params.WorkDir, params.Root)
	}
	if agentName == "" {
		return "", nil, "", fmt.Errorf("--agent is required: formula step Assignee cannot be resolved without it")
	}

	priorInstanceID := readHookedFormulaID(params.WorkDir)
	if priorInstanceID != "" {
		return "", nil, agentName, fmt.Errorf(
			"prior formula %s is still active; use --reset to clean runtime state and re-sling",
			priorInstanceID,
		)
	}

	// The pin precedes the first bead: a pin that cannot be written must refuse before any step bead exists,
	// or the beads are orphaned without the hooked_formula that would block the next sling (D72).
	if err := pinAdmittedIntegrations(params.Root, params.WorkDir, f.Name, bound, integrationReports); err != nil {
		return "", nil, agentName, err
	}
	// Every failure below leaves no hooked_formula, and a pin without one would switch the guard on for a
	// session that runs no instance.
	hooked := false
	defer func() {
		if hooked {
			return
		}
		if err := clearIntegrationPin(params.WorkDir); err != nil {
			fmt.Fprintf(w, "warning: %v\n", err)
		}
	}()

	actor := os.Getenv("AF_ACTOR")
	store, err := newIssueStore(params.WorkDir, actor)
	if err != nil {
		return "", nil, agentName, fmt.Errorf("initializing issue store: %w", err)
	}

	// Auto-create assignment bead for specialist dispatch when no issue provided
	if params.TaskDescription != "" && cliVars["issue"] == "" {
		iss, err := store.Create(ctx, issuestore.CreateParams{
			Type:        issuestore.TypeTask,
			Title:       assignmentTitle(params.TaskDescription),
			Description: params.TaskDescription,
			Labels:      []string{"assignment"},
		})
		if err != nil {
			return "", nil, agentName, fmt.Errorf("creating assignment bead: %w", err)
		}
		cliVars["issue"] = iss.ID
		fmt.Fprintf(w, "Created assignment bead: %s\n", iss.ID)
	}

	resolveCtx := formula.ResolveContext{CLIArgs: cliVars, EnvLookup: os.Getenv}

	if formulaUsesBeadSources(f.Vars) && agentName != "" {
		beadID := readHookedFormulaID(params.WorkDir)
		if beadID != "" {
			iss, err := store.Get(ctx, beadID)
			if err != nil {
				fmt.Fprintf(w, "warning: failed to resolve bead metadata for %s: %v\n", beadID, err)
			} else {
				resolveCtx.HookedBeadID = beadID
				resolveCtx.BeadTitle = iss.Title
				resolveCtx.BeadDescription = iss.Description
				fmt.Fprintf(w, "Resolved bead metadata from hooked bead %s\n", beadID)
			}
		}
	}

	// 3.2. Merge inputs to vars (workflow formulas only)
	mergedVars := f.Vars
	if f.Type == formula.TypeWorkflow {
		mergedVars, err = formula.MergeInputsToVars(f.Inputs, f.Vars)
		if err != nil {
			return "", nil, agentName, fmt.Errorf("merging inputs to vars: %w", err)
		}
	}

	// Bridge positional text to unsatisfied required inputs (specialist dispatch only).
	if params.TaskDescription != "" && f.Type == formula.TypeWorkflow && len(f.Inputs) > 0 {
		unsatisfied := findUnsatisfiedRequiredInputs(f.Inputs, cliVars)
		if len(unsatisfied) == 1 {
			cliVars[unsatisfied[0]] = params.TaskDescription
		} else if len(unsatisfied) > 1 {
			return "", nil, agentName, fmt.Errorf(
				"formula %q has %d required inputs not provided: %s; "+
					"provide all but one via --var flags, the remaining one "+
					"receives the positional text argument",
				f.Name, len(unsatisfied), strings.Join(unsatisfied, ", "))
		}
	}

	resolvedVars, err := formula.ResolveVars(mergedVars, resolveCtx)
	if err != nil {
		return "", nil, agentName, fmt.Errorf("resolving variables: %w", err)
	}

	// 3.3. Inject orchestrator into resolved vars (after resolve, before expand)
	if callerIdentity != "" {
		resolvedVars["orchestrator"] = callerIdentity
	}

	// 3.4. Inject detected default branch (after resolve, before expand) — A1 ambient token.
	// {{default_branch}} is NOT a declared formula var, so ResolveVars never applied a
	// --var override to it; honor the override by reading cliVars directly.
	if v, ok := cliVars["default_branch"]; ok {
		resolvedVars["default_branch"] = v // operator override wins (A4)
	} else if db := detectDefaultBranch(params.WorkDir); db != "" {
		resolvedVars["default_branch"] = db
		fmt.Fprintf(w, "Default branch: %s\n", db) // K9 success echo (U2)
	} else {
		// K9 fail-loud: visible warning, do NOT silently bake "main".
		fmt.Fprintf(w, "warning: could not detect repository default branch (origin/HEAD unset, no GitHub remote); re-run with --var default_branch=<name>\n")
		resolvedVars["default_branch"] = "main" // last-resort sentinel, surfaced by the warning above
	}

	// 4. Topological sort for execution order
	sortedIDs, err := f.TopologicalSort()
	if err != nil {
		return "", nil, agentName, fmt.Errorf("sorting steps: %w", err)
	}

	// 5. Expand variables in step descriptions
	expandStepVars(f, resolvedVars)

	// 5.5. Embed dispatch task in parent bead description (specialist dispatch)
	if params.TaskDescription != "" {
		f.Description = f.Description + "\n\n---\nDispatch task: " + params.TaskDescription
	}

	// 6. Create beads
	instanceID, stepIDs, err := instantiateFormula(ctx, store, f, sortedIDs, agentName, params.Root)
	if err != nil {
		return "", nil, agentName, err
	}

	// 6.0. A formula instance now exists. Recorded at the call site rather than inside
	// instantiateFormula because only this frame knows the working directory the correlation
	// markers live in. The worktree id is legitimately empty on the interactive path — the
	// worktree is resolved after this function returns — and an empty field is the honest
	// answer, not a reason to reorder a launch sequence around a record.
	if vt := verbTelemetryFrom(ctx); vt.enabled {
		ev := telemetryRecordFor(ctx, params.Root, params.WorkDir, agentName, instanceID, params.Model)
		ev.Event = telemetry.EventInstanceStart
		ev.Formula = telemetryFormulaName(f.Name)
		// formulaPath and not f: expandStepVars has already rewritten this run's --var values into
		// the parsed formula above, so hashing f would give one file as many identities as it had
		// invocations. Inside the gate because a digest with no record to ride on has nowhere to
		// go, and a telemetry-off sling should pay no extra read — which is also why the read sits
		// here rather than beside FindFormulaFile: nothing rewrites the file in between, so the
		// only thing moving it earlier would buy is a read that a telemetry-off sling still paid.
		//
		// The error is dropped deliberately. An unreadable formula file yields "", and an omitempty
		// empty string is "nobody recorded this" — the honest answer on a lifecycle path where
		// observability never blocks work.
		ev.FormulaDigest, _ = formulaSHA256(formulaPath)

		// #678 K1: what binary, on what tree, under what posture, from what inputs. Settled once, at
		// instantiation, and deliberately not echoed onto the step records — a per-step copy of a
		// per-run fact invites a reader to believe a step whose value differed had observed
		// something, when all it could ever be is a re-read of the same state.
		//
		// No effort_level: that is a property of a SESSION, and at this point in a formula launch no
		// session exists to have one. The record kind that carries it is session_start.
		ev.AFVersion, ev.AFCommit = Version, Commit
		ev.TokenomicsState = tokenomicsState(params.Root)
		ev.CheckoutCommit = checkoutCommit(params.WorkDir)
		ev.SlingDigest = params.InputDigest
		ev.CostRule = telemetry.CostRule
		appendTelemetryRecord(params.Root, ev)
	}

	// 6.1. Persist the resolved variables on a dedicated metadata child bead so
	// an external read model (`af agents list --json`) can surface "what inputs
	// was this agent given" (AC-1(ii) / H-2). This is strictly additive and
	// FAIL-OPEN: it runs on the AC-8 hot path (every interactive AND dispatched
	// run reaches here), so persisting inputs — a read-model convenience — must
	// never break instantiation. Any failure is logged and swallowed (H-P2).
	persistResolvedVars(ctx, store, instanceID, agentName, resolvedVars, w)

	// 7. Add DAG dependencies
	if err := addStepDependencies(ctx, store, f, stepIDs); err != nil {
		return instanceID, stepIDs, agentName, err
	}

	fmt.Fprintf(w, "Formula %q instantiated: %s (%d steps)\n", f.Name, instanceID, len(stepIDs))
	for _, id := range sortedIDs {
		beadID := stepIDs[id]
		fmt.Fprintf(w, "  %s → %s\n", id, beadID)
	}

	// 7.5. Persist formula instance ID for af prime, after the pin: an instance af prime can find must never
	// run without the pin that guards it.
	if agentName != "" {
		persistFormulaInstanceID(params.WorkDir, instanceID)
		hooked = true
	}

	// 7.6. Persist caller identity for af done WORK_DONE mail
	if agentName != "" {
		ensureCallerIdentity(params.WorkDir, params.Root, params.WorkDir, w)
	}

	return instanceID, stepIDs, agentName, nil
}

// parseCLIVars parses --var key=val flags into a map.
func parseCLIVars(vars []string) (map[string]string, error) {
	result := make(map[string]string, len(vars))
	for _, v := range vars {
		parts := strings.SplitN(v, "=", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid --var format %q: expected key=val", v)
		}
		result[parts[0]] = parts[1]
	}
	return result, nil
}

// expandStepVars applies variable substitution to all step/leg/template descriptions.
func expandStepVars(f *formula.Formula, vars map[string]string) {
	for i := range f.Steps {
		f.Steps[i].Description = formula.ExpandTemplateVars(f.Steps[i].Description, vars)
		f.Steps[i].Title = formula.ExpandTemplateVars(f.Steps[i].Title, vars)
	}
	for i := range f.Legs {
		f.Legs[i].Description = formula.ExpandTemplateVars(f.Legs[i].Description, vars)
		f.Legs[i].Title = formula.ExpandTemplateVars(f.Legs[i].Title, vars)
	}
	for i := range f.Template {
		f.Template[i].Description = formula.ExpandTemplateVars(f.Template[i].Description, vars)
		f.Template[i].Title = formula.ExpandTemplateVars(f.Template[i].Title, vars)
	}
}

// instantiateFormula creates the parent bead and step beads via the issue store.
// Returns the instance bead ID and a map of step ID → bead ID.
// persistResolvedVars writes the resolved formula variables as JSON onto a
// dedicated metadata bead so machine consumers of `af agents list --json` can
// report the inputs an agent was slung with (H-2). The carrier:
//   - is keyed to the instance by the unique label resolvedVarsInstanceLabel
//     (NOT by Parent: instanceID). Keying via a label rather than parentage keeps
//     the carrier out of the formula's step DAG: a child bead would inflate
//     Ready.TotalSteps (corrupting af prime's "Step X of N" on every run) and
//     could be reported as the active step by `af step current`. This preserves
//     GAP-1's intent — a dedicated, instance-keyed, queryable metadata bead — and
//     mirrors the existing orphan, labeled "assignment" bead above;
//   - holds the map in Description, NOT Notes — Notes is a whole-field overwrite
//     target (`af bead update`, GAP-1) and would be silently clobbered;
//   - is closed immediately so it never lingers in open-work listings.
//
// It is entirely FAIL-OPEN (H-P2): marshal failure, store.Create failure, a
// store.Close failure, or a panic are caught, logged to w, and swallowed — the
// caller's instantiation result is identical to the pre-feature behavior. This
// is mandatory because the function runs for every interactive `af sling` AND
// every autonomous `af dispatch` auto-sling (the AC-8 success path).
func persistResolvedVars(ctx context.Context, store issuestore.Store, instanceID, assignee string, vars map[string]string, w io.Writer) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(w, "warning: resolved_vars persistence panicked (ignored): %v\n", r)
		}
	}()

	data, err := json.Marshal(vars)
	if err != nil {
		fmt.Fprintf(w, "warning: could not marshal resolved_vars (ignored): %v\n", err)
		return
	}

	carrier, err := store.Create(ctx, issuestore.CreateParams{
		Type:        issuestore.TypeTask,
		Title:       "resolved-vars",
		Description: string(data),
		Assignee:    assignee,
		Labels:      []string{resolvedVarsLabel, resolvedVarsInstanceLabel(instanceID)},
	})
	if err != nil {
		fmt.Fprintf(w, "warning: could not persist resolved_vars (ignored): %v\n", err)
		return
	}

	if err := store.Close(ctx, carrier.ID, "resolved_vars metadata carrier"); err != nil {
		// Non-fatal: an open carrier is still readable (agents.go reads with
		// IncludeClosed) and, being label-keyed not Parent-keyed, never pollutes
		// the formula DAG even while open.
		fmt.Fprintf(w, "warning: could not close resolved_vars carrier (ignored): %v\n", err)
	}
}

func instantiateFormula(ctx context.Context, store issuestore.Store, f *formula.Formula, sortedIDs []string, slingAgent, root string) (string, map[string]string, error) {
	// Create parent formula instance bead
	parent, err := store.Create(ctx, issuestore.CreateParams{
		Type:        issuestore.TypeEpic,
		Title:       fmt.Sprintf("Formula: %s", f.Name),
		Description: f.Description,
		Labels:      []string{"formula-instance"},
		Assignee:    slingAgent,
	})
	if err != nil {
		return "", nil, fmt.Errorf("creating formula instance bead: %w", err)
	}
	instanceID := parent.ID

	// Create step beads as children
	stepIDs := make(map[string]string, len(sortedIDs))
	for _, stepID := range sortedIDs {
		title, desc := stepInfo(f, stepID)

		step, err := store.Create(ctx, issuestore.CreateParams{
			Type:        issuestore.TypeTask,
			Parent:      instanceID,
			Title:       fmt.Sprintf("Step: %s", title),
			Description: desc,
			Assignee:    assigneeForStep(f, stepID, slingAgent),
			Labels:      []string{"formula-step", stepIDLabelPrefix + stepID},
		})
		if err != nil {
			return instanceID, stepIDs, fmt.Errorf("creating step bead for %q: %w", stepID, err)
		}
		stepIDs[stepID] = step.ID
	}

	return instanceID, stepIDs, nil
}

// assigneeForStep resolves the Assignee for a step bead. Prefers the
// formula's declared agent (step → leg → template → formula); falls back to
// the CLI-resolved slingAgent. Panics if both are empty — UX-2 in
// instantiateFormulaWorkflow ensures slingAgent is non-empty before this
// runs, so the panic is a defense-in-depth assertion.
func assigneeForStep(f *formula.Formula, stepID, slingAgent string) string {
	if a := f.AgentFor(stepID); a != "" {
		return a
	}
	if slingAgent == "" {
		panic("assigneeForStep: slingAgent empty — UX-2 CLI validation missed?")
	}
	return slingAgent
}

// stepInfo returns the title and description for a step/leg/template/aspect by ID.
func stepInfo(f *formula.Formula, id string) (string, string) {
	if s := f.GetStep(id); s != nil {
		return s.Title, s.Description
	}
	if l := f.GetLeg(id); l != nil {
		return l.Title, l.Description
	}
	if t := f.GetTemplate(id); t != nil {
		return t.Title, t.Description
	}
	if a := f.GetAspect(id); a != nil {
		return a.Title, a.Description
	}
	return id, ""
}

// addStepDependencies registers the DAG edges for each step's needs via the issue store.
func addStepDependencies(ctx context.Context, store issuestore.Store, f *formula.Formula, stepIDs map[string]string) error {
	allIDs := f.GetAllIDs()
	for _, id := range allIDs {
		deps := f.GetDependencies(id)
		beadID, ok := stepIDs[id]
		if !ok {
			continue
		}
		for _, depID := range deps {
			depBeadID, ok := stepIDs[depID]
			if !ok {
				return fmt.Errorf("dependency %q for step %q has no bead ID", depID, id)
			}
			// beadID depends on depBeadID
			if err := store.DepAdd(ctx, beadID, depBeadID); err != nil {
				return fmt.Errorf("adding dependency %s→%s: %w", id, depID, err)
			}
		}
	}
	return nil
}

// persistFormulaInstanceID writes the formula instance bead ID to
// <agentDir>/.runtime/hooked_formula so af prime can find it.
func persistFormulaInstanceID(agentDir, instanceID string) {
	runtimeDir := filepath.Join(agentDir, ".runtime")
	os.MkdirAll(runtimeDir, 0o755)
	os.WriteFile(filepath.Join(runtimeDir, "hooked_formula"), []byte(instanceID), 0o644)
}

// assignmentTitle derives a bead title from a task string.
// Uses the first line, truncated to 80 characters.
func assignmentTitle(task string) string {
	line, _, _ := strings.Cut(task, "\n")
	if len(line) > 80 {
		return line[:77] + "..."
	}
	return line
}

// ensureCallerIdentity resolves the caller role and persists it. If the caller
// cannot be detected (e.g., dispatching from the factory root), it falls back to
// the routable fallbackCaller mailbox and emits a warning so WORK_DONE mail is
// delivered to a real recipient rather than silently lost.
func ensureCallerIdentity(callerWd, root, agentDir string, w io.Writer) string {
	callerRole, _, _ := detectRole(callerWd, root)
	if callerRole == "" {
		callerRole = fallbackCaller
		fmt.Fprintf(w, "warning: no resolvable dispatching agent; defaulting WORK_DONE/orchestrator recipient to %s (use --caller to set an explicit recipient)\n", fallbackCaller)
	}
	persistFormulaCaller(agentDir, callerRole)
	return callerRole
}

// persistFormulaCaller writes the caller identity to <agentDir>/.runtime/formula_caller
// so that af done knows who to mail WORK_DONE to.
// If the file already exists, it is NOT overwritten — the original dispatcher
// identity is preserved across formula re-instantiation and step transitions.
//
// H-4 / D15 atomic-write ordering invariant: this function is called from
// dispatchToSpecialist (sling.go L156/L158) BEFORE the formula bead is created
// via instantiateFormulaWorkflow. If the process crashes between writing the
// caller file and creating the bead, the next dispatch can proceed without a
// stale bead hanging around — and conversely, af done will never observe a
// formula bead without a corresponding caller file. Pinned by
// done_test.go::TestDone_NoCallerFile_NoMail (the converse case: a missing
// caller file means no dispatcher is waiting, so WORK_DONE mail is skipped).
//
// Note: instantiateFormulaWorkflow (the non-dispatch path) also calls
// ensureCallerIdentity AFTER bead creation. That ordering is acceptable
// because non-dispatch sessions are not waited on by a parent — H-4 only
// constrains the dispatch path (peer-review Gap #3).
func persistFormulaCaller(agentDir, caller string) {
	runtimeDir := filepath.Join(agentDir, ".runtime")
	os.MkdirAll(runtimeDir, 0o755)
	callerPath := filepath.Join(runtimeDir, "formula_caller")
	if _, err := os.Stat(callerPath); err == nil {
		return // preserve existing caller identity
	}
	os.WriteFile(callerPath, []byte(caller), 0o644)
}

// writeDispatchOwner records the dispatcher identity for scoped-stop provenance (#548 P3) in
// <agentDir>/.runtime/dispatch_owner. Unlike persistFormulaCaller it has NO no-overwrite
// guard: the dispatch site always pairs it with a stale-remove, so a re-dispatch replaces the
// previous owner rather than inheriting a stale one. Best-effort — authorization fails closed
// on an absent datum, so a write error is not fatal.
func writeDispatchOwner(agentDir, owner string) {
	runtimeDir := filepath.Join(agentDir, ".runtime")
	os.MkdirAll(runtimeDir, 0o755)
	os.WriteFile(filepath.Join(runtimeDir, "dispatch_owner"), []byte(owner), 0o644)
}

// detectAgentName tries to detect the current agent name from the working directory.
// Delegates to resolveAgentName (helpers.go) for three-tier resolution.
func detectAgentName(wd, root string) (string, error) {
	return resolveAgentName(wd, root)
}

// launchAgentSession starts the agent in a tmux session.
//
// Declared as a package-level var so tests can substitute a no-op
// implementation (see installNoopLaunchSession in sling_test.go). The
// real path blocks in tmux.WaitForCommand until claude writes a readiness
// sentinel; on CI where claude is absent, that never happens and the
// test suite hits its global timeout. The seam mirrors newIssueStore in
// helpers.go and lets dispatch-path tests exercise the full pipeline
// without depending on tmux + claude being present on PATH.
var launchAgentSession = func(cmd *cobra.Command, root, agentName, worktreePath, worktreeID, cliModel string, gates launchGates) error {
	t := newCmdTmux()
	if !t.IsAvailable() {
		return fmt.Errorf("tmux is not installed or not available")
	}

	agentsPath := config.AgentsConfigPath(root)
	agentsCfg, err := config.LoadAgentConfig(agentsPath)
	if err != nil {
		return err
	}

	entry, ok := agentsCfg.Agents[agentName]
	if !ok {
		return fmt.Errorf("agent %q not found in agents.json", agentName)
	}

	if err := refusePluginAgentWithoutTemplate(root, agentName); err != nil {
		return err // K14: never launch a plugin-owned agent whose template isn't embedded
	}

	mgr := session.NewManager(root, agentName, entry)
	if worktreePath != "" {
		if err := mgr.SetWorktree(worktreePath, worktreeID); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: SetWorktree for %s: %v\n", agentName, err)
			return err
		}
	}

	// Compose (and fail fast on an unknown profile or incomplete endpoint) BEFORE mgr.Start():
	// a half-configured tmux session must never launch. The marker dir matches where a respawn
	// will read it (worktree agent dir when a worktree exists).
	agentDir := config.AgentDir(root, agentName)
	if worktreePath != "" {
		agentDir = config.AgentDir(worktreePath, agentName)
	}
	ensureFactoryIntegrationServices(cmd.Context(), cmd, root, cmd.ErrOrStderr())
	gates.ReportCoverage = true
	c, reports, err := launchContributions(cmd.Context(), root, agentName, agentDir, entry, cliModel, gates, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	mgr.SetLaunchContributions(&c)
	// Persist ONLY an explicit per-launch --model override (precedence step 2); a
	// durable agents-map/agents.json default writes no marker (it resolves durably).
	if cliModel != "" && reports.ModelName != "" {
		writeModelOverride(agentDir, reports.ModelName)
	}

	// launchAgentSession has no liveness guard of its own, and a sling to a running agent must leave
	// that session's launch fact alone.
	if err := reports.startWithWindowLaunchFact(root, agentName, !mgr.Live(), cmd.ErrOrStderr(), mgr.Start); err != nil {
		if err == session.ErrAlreadyRunning {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: already running\n", session.SessionName(agentName))
			return nil
		}
		return err
	}
	reports.mailIntegrations(root, cmd.ErrOrStderr())

	var parts []string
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
		fmt.Fprintf(cmd.OutOrStdout(), "Launched %s (%s)\n", session.SessionName(agentName), strings.Join(parts, ", "))
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Launched %s\n", session.SessionName(agentName))
	}
	return nil
}

// ensureSlingWatchdog sits outside the launchAgentSession seam so a no-op launch stub cannot hide
// it; TestMain stubs it because a direct call would meet the real tmux.
var ensureSlingWatchdog = startSlingWatchdog

// startSlingWatchdog returns before launchWatchdog when the watchdog is healthy, because
// launchWatchdog prints its pane-inert line ahead of its own healthy check. In agent context a
// present-but-dead watchdog is not handed over: authKillGuard refuses the kill a zombie needs, and
// its refusal would tell an agent its command stops the whole factory.
func startSlingWatchdog(cmd *cobra.Command, root string) {
	t := newCmdTmux()
	name := session.WatchdogSessionName()
	present, _ := t.HasSession(name)
	if present && t.IsAgentRunning(name, "af") {
		return
	}
	if present && callerAuthority() == AuthorityAgent {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning: the watchdog session is present but not running; an agent cannot replace it — run 'af up' from an operator shell")
		return
	}
	agentsCfg, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: watchdog not started: %v\n", err)
		return
	}
	startupCfg, err := config.LoadStartupConfig(root)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: watchdog not started: %v\n", err)
		return
	}
	if err := launchWatchdog(cmd, newCmdTmux(), root, startupCfg.WatchdogAgents, agentsCfg); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: watchdog not started: %v\n", err)
	}
}

// resolveLaunchModelEnv resolves the per-agent model-env export set for a launch
// (issue #480). It loads models.json, reads the .runtime/model_override marker
// (precedence step 2), applies the unknown-profile / incomplete-endpoint fail-fast,
// and runs the pure config.ResolveModelEnv. The launch paths reach the shared body through the
// launch composer; this wrapper keeps the launch-shaped call the resolver tests drive.
//
// A non-empty cliModel makes the launch "profile-selecting": a broken models.json or
// a bad selection fails loud (a structured error the caller must return BEFORE
// mgr.Start()). A launch that selects no profile (cliModel == "", e.g. every respawn)
// treats a load/resolve error as non-fatal — it warns and falls through to the global
// default (empty set) so one bad models.json cannot brick default-model agents.
//
// The marker is read here in the cmd layer and passed INTO the pure resolver; the
// resolver never reads a file or the environment (ADR-004).
func resolveLaunchModelEnv(root, agentName, agentDir, cliModel, legacyModel string, skipFitness bool, warn io.Writer) (string, []config.EnvVar, error) {
	return resolveModelEnvForSession(root, agentName, agentDir, cliModel, legacyModel, launchGates{SkipFitness: skipFitness, ReportCoverage: true}, warn)
}

// resolveRespawnModelEnv re-resolves the export set for a session being rebuilt in place — handoff,
// compact-handoff, watchdog. It is resolveLaunchModelEnv with the launch REPORTS suppressed: a
// respawn is a continuation, not a decision, so it adds no REPORT line, and repeating a coverage
// warning on every compact would train the operator to ignore it. The fail-safe warnings a respawn
// has always emitted (a broken models.json, a missing secret) are untouched, as is the resolved env.
// The production respawn, respawnSession → launchContributions, fills HarnessVersion and so does print
// the window warning; this wrapper passes none and reaches no window gate.
func resolveRespawnModelEnv(root, agentName, agentDir, legacyModel string, warn io.Writer) (string, []config.EnvVar, error) {
	return resolveModelEnvForSession(root, agentName, agentDir, "", legacyModel, launchGates{}, warn)
}

// resolveModelEnvForSession is the shared body. gates.ReportCoverage distinguishes a fresh launch from a
// respawn, which cliModel cannot: a plain `af up` passes no --model and is still a launch the
// operator is watching, so gating the coverage report on profile SELECTION would silence it on the
// one path that runs most.
func resolveModelEnvForSession(root, agentName, agentDir, cliModel, legacyModel string, gates launchGates, warn io.Writer) (string, []config.EnvVar, error) {
	profileSelecting := cliModel != ""

	cfg, err := config.LoadModelsConfig(root)
	if err != nil {
		if profileSelecting {
			return "", nil, fmt.Errorf("cannot select model %q: %w", cliModel, err)
		}
		fmt.Fprintf(warn, "warning: ignoring models.json (%v); using the global default model\n", err)
		return "", nil, nil
	}

	// Unknown-profile fail-fast: an explicit --model naming something not in a populated
	// registry is a typo, not a raw-id passthrough — the pure resolver would silently
	// pass it through (models.go raw-id branch). A raw model id with NO registry stays a
	// passthrough (`--model claude-opus-4-8` works with no models.json).
	if profileSelecting && len(cfg.Models) > 0 {
		if _, ok := cfg.Models[cliModel]; !ok {
			return "", nil, fmt.Errorf("unknown model profile %q: not defined in models.json (defined: %s)", cliModel, knownProfiles(cfg))
		}
	}

	marker := readModelOverride(agentDir)
	name, env, ok, err := config.ResolveModelEnv(cfg, agentName, cliModel, marker, legacyModel)
	if err != nil {
		if profileSelecting {
			return "", nil, fmt.Errorf("model %q: %w", name, err)
		}
		fmt.Fprintf(warn, "warning: ignoring models.json model %q (%v); using the global default model\n", name, err)
		return "", nil, nil
	}
	if !ok {
		// Ambient-endpoint escape (issue #598): the operator's shell exports ANTHROPIC_BASE_URL and
		// this launch resolved no profile, so the agent runs against a gateway af never selected and
		// has no coverage verdicts for.
		//
		// None of the redirect hygiene catches this one. The launch line's KEY='' clear that WOULD
		// reach it sits inside the resolved-model-env branch, which this path never enters; and the
		// profile-key universe clears only keys some profile in models.json declares — so a registry
		// with no endpoint profile, the likeliest one to launch with nothing resolved, clears nothing
		// at all.
		//
		// Presence only. The value is never read into the message, because an endpoint URL can carry
		// credentials in its userinfo and this warning reaches a terminal and a log.
		if gates.ReportCoverage && os.Getenv(baseURLKey) != "" {
			warnAboutCoverageOnce(warn, "", "warning: %s is set in the environment but this launch resolved no model profile; the agent will inherit that endpoint unchecked — unset it in your shell rc, or define a profile so af can select a gateway and verify its class coverage\n", baseURLKey)
		}
		return "", nil, nil
	}

	// Launch preflight (issue #508): a resolved ANTHROPIC_AUTH_TOKEN carrying a
	// file: secret reference must point at a real, non-empty file BEFORE mgr.Start(). The
	// cmd layer may do this I/O (ADR-004 confines only the library). A selecting launch
	// fails fast naming profile + path; a respawn (cliModel "") warns naming the abandoned
	// model and falls through to the global default so one missing secret can never brick a
	// default-model agent (the 43052536 posture). The path resolves like Phase-2's emission
	// deref: relative to the factory root, absolute as-is.
	if tok := modelEnvValue(env, "ANTHROPIC_AUTH_TOKEN"); strings.HasPrefix(tok, "file:") {
		path := secretRefPath(root, tok)
		if info, statErr := os.Stat(path); statErr != nil || info.IsDir() || info.Size() == 0 {
			if profileSelecting {
				return "", nil, fmt.Errorf("model %q: secret reference ANTHROPIC_AUTH_TOKEN → %s: file not found", name, path)
			}
			fmt.Fprintf(warn, "warning: agent %s: model %q secret %s missing; falling back to %s\n", agentName, name, path, globalDefaultDesc(legacyModel))
			return "", nil, nil
		}
	}

	// Subscription credential audit (issue #686 Phase 2): a launch of a gateway profile in derived
	// subscription mode (a file: gateway secret, D1, with the Phase-1 handle present on disk) must not
	// proceed on a credential the gateway cannot actually use. The hard-fail set matches checkProfile's
	// own (D13/subscriptionHardFailState) so `af config models check` and a launch never disagree about
	// the same record; `unverified` is a warning, never a refusal (D9). Gated on gates.ReportCoverage, not
	// profileSelecting (F2/BODY-1/D4): a plain `af up` passes no --model yet is a launch the operator
	// is watching (K4 names `af up` explicitly), so gating on profile SELECTION would skip the very
	// path that runs most; a respawn (gates.ReportCoverage == false) still never reaches it, so a routine
	// handoff can never brick on a credential problem it cannot fix mid-session. Expiry is judged
	// from the LIVE handle's own exp (F1/D7), never the .runtime mirror LiteLLM lets go stale; an
	// unreadable/no-exp handle is "unknown" — surfaced, never judged expired and never backfilled
	// from the mirror. Mode is derived from the persisted gatewayAuthMode(root) record (issue #693
	// Phase 6 K17), not raw credential presence, so a stray credential on disk can never suppress or
	// wrongly trigger the audit once a record is written. An unresolvable mode (gatewayAuthMode
	// error — no record, both credentials present, INV-2 ambiguous) is swallowed as "not confirmed
	// subscription mode" and skips the audit (decisions.md D1): offline af cannot decide which
	// credential the gateway uses, so a launch must not refuse on the subscription handle's state —
	// `af config models check` is the surface that reports that ambiguity.
	mode, _, modeErr := gatewayAuthMode(root)
	if tok := modelEnvValue(env, "ANTHROPIC_AUTH_TOKEN"); gates.ReportCoverage && strings.HasPrefix(tok, secretPrefix) && modeErr == nil && mode == gatewayAuthProfileName {
		_, state := readGatewayAuthState(root)
		if subscriptionHardFailState(state) {
			return "", nil, fmt.Errorf("model %q: E5: subscription credential state %q refuses launch — run `af gateway auth import` after `codex login`", name, state)
		}
		if state == gatewayAuthStateUnverified {
			fmt.Fprintf(warn, "warning: model %q: subscription credential state is unverified; run `af config models check` to confirm it\n", name)
		} else if exp, known := gatewayHandleExpiresAt(root); !known {
			fmt.Fprintf(warn, "warning: model %q: subscription credential expiry unknown — the handle carries no decodable exp; run `af gateway auth import` after `codex login`\n", name)
		} else if !time.Now().UTC().Before(time.Unix(exp, 0).UTC()) {
			return "", nil, fmt.Errorf("model %q: E5: subscription credential has expired — run `af gateway auth import` after `codex login`", name)
		}
	}

	// Fitness attestation interlock (issue #508): a selecting launch of a profile
	// with a NON-loopback endpoint requires a recorded fitness attestation (af config models
	// attest) unless --skip-fitness is passed. Loopback profiles are exempt, a profile with
	// no endpoint (a plain model-id passthrough) is not gated at all, and a respawn
	// (non-selecting) never reaches the refuse branch — so a routine handoff can never brick.
	if endpoint := modelEnvValue(env, "ANTHROPIC_BASE_URL"); profileSelecting && endpoint != "" && !config.IsLoopbackEndpoint(endpoint) {
		if gates.SkipFitness {
			fmt.Fprintf(warn, "warning: --skip-fitness: launching model %q on non-loopback endpoint %s without a fitness attestation (operator override)\n", name, endpoint)
		} else if !hasFitnessAttestation(root, name) {
			return "", nil, fmt.Errorf("model %q targets a non-loopback endpoint with no fitness attestation; run `af config models attest %s` after verifying it, or pass --skip-fitness to override", name, name)
		}
	}

	if err := windowGate(root, agentName, name, cfg.Models[name], gates, warn); err != nil {
		return "", nil, err
	}

	// Class-coverage report (issue #598): `af config models check` records which model classes the
	// gateway actually serves, and a launch relays that record. It reads a FILE and never probes — a
	// gateway still coming up must not stall or fail a launch — and it only ever warns, unlike the
	// attestation interlock above, because a class the operator never uses being unserved is not a
	// reason to refuse the ones that are.
	if endpoint := modelEnvValue(env, "ANTHROPIC_BASE_URL"); gates.ReportCoverage && endpoint != "" {
		if warning, ok := modelCoverageWarning(root, name); ok {
			warnAboutCoverageOnce(warn, name, "warning: %s\n", warning)
		}
	}

	return name, env, nil
}

// modelCoverageWarned dedupes the launch-time coverage and ambient-endpoint warnings by profile
// (the empty key is the ambient warning, which resolves no profile). `af up` calls the resolver once
// per agent from a loop in its caller, so a per-call variable cannot suppress anything and a
// ten-agent factory would print the same line ten times. Mirrors the package-level per-run maps
// recoveryTracks and recoveredAgentUntil already in this package.
var modelCoverageWarned = map[string]bool{}

// resetModelCoverageWarnings clears the dedupe. Production never calls it — a run of `af up` wants
// exactly the once-per-profile suppression — but a test binary runs every case in one process, so
// without it the first case to trip a warning silently suppresses it for every later case, which
// fails as a false green rather than as a red. Mirrors resetRecoveryTracks.
func resetModelCoverageWarnings() { modelCoverageWarned = map[string]bool{} }

func warnAboutCoverageOnce(warn io.Writer, key, format string, args ...any) {
	if modelCoverageWarned[key] {
		return
	}
	modelCoverageWarned[key] = true
	fmt.Fprintf(warn, format, args...)
}

// modelCoverageWarning reports what the last `af config models check` observed for an endpoint
// profile, and says nothing when the record is present, current and fully served — so a factory that
// has done the work launches as quietly as it did before.
//
// Staleness is the record predating models.json rather than a wall-clock age: a check does not
// expire, but a profile edited after it was measured is no longer the profile it measured. Everything
// the record cannot vouch for — absent, corrupt, wrong version, wrong profile — warns, so the quiet
// path is only ever reached by a real, current measurement.
func modelCoverageWarning(root, profile string) (string, bool) {
	remedy := fmt.Sprintf("run `af config models check %s`", profile)

	rec, disqualified := currentCoverageRecord(root, profile)
	switch disqualified {
	case coverageAbsent:
		return fmt.Sprintf("model %q: no coverage check on record for this endpoint profile, so no class coverage is known; %s", profile, remedy), true
	case coverageUnusable:
		return fmt.Sprintf("model %q: the coverage record is unusable, so no class coverage is known; %s", profile, remedy), true
	case coverageStale:
		return fmt.Sprintf("model %q: the coverage check (%s) predates the current models.json, so its verdicts may no longer describe this profile; %s", profile, rec.CheckedAt, remedy), true
	case coverageEmpty:
		return fmt.Sprintf("model %q: the last coverage check (%s) reached no verdicts, so no class coverage is known; %s", profile, rec.CheckedAt, remedy), true
	}
	if unserved := unservedCoverageClasses(rec); len(unserved) > 0 {
		return fmt.Sprintf("model %q: last coverage check (%s) found %s NOT SERVED; %s", profile, rec.CheckedAt, strings.Join(unserved, ", "), remedy), true
	}
	return "", false
}

// unservedCoverageClasses names the classes the record found unserved, deduped: a registry naming
// two fable ids records two fable-class rows, and a warning that said "fable-class, fable-class"
// would read as a rendering bug rather than as the two aliases it is. `check` is where the
// per-id detail belongs; the launch is only relaying which classes to go and look at.
func unservedCoverageClasses(rec modelCoverageRecord) []string {
	seen := map[string]bool{}
	var classes []string
	for _, verdict := range rec.Classes {
		if verdict.Served || seen[verdict.Class] {
			continue
		}
		seen[verdict.Class] = true
		classes = append(classes, verdict.Class)
	}
	return classes
}

// globalDefaultDesc names the fallback target for a non-selecting launch whose selected
// profile's secret is missing: the agent's legacy default model when it has one, else the
// implicit global default. Used to name both the abandoned and the fallback model in the
// respawn secret-missing warning.
func globalDefaultDesc(legacyModel string) string {
	if legacyModel != "" {
		return fmt.Sprintf("global default model %s", legacyModel)
	}
	return "global default model"
}

// launchModelKeyUniverse returns every env key any models.json profile defines — the
// profile-key universe the session manager clears by (issue #602). It bounds what hygiene may
// remove, so it must be derived from the same config the emitted set is derived from: the two
// hardcoded family lists in internal/session cannot see an operator-added key, which is how
// CLAUDE_CODE_AUTO_COMPACT_WINDOW came to be emitted on launch and cleared by nothing.
//
// A registry that fails to load yields an empty universe, so nothing is cleared and the launch
// line is exactly today's — one bad models.json must never brick a launch, and the caller has
// already warned about it (resolveModelEnvForSession shares this load; warning again would
// double-print). An absent models.json is not an error: LoadModelsConfig returns an empty
// config, whose nil map ranges zero times and yields the same empty universe.
//
// Deliberately a sibling of resolveModelEnvForSession rather than a fourth return value on it: the
// universe must be present on EVERY branch that still launches — including the one where no
// profile resolves at all, which is precisely the switch-away case that must clear. Expressing
// that as one function body makes it structural, instead of a rule nine separate returns each
// have to get right.
func launchModelKeyUniverse(root string) []string {
	cfg, err := config.LoadModelsConfig(root)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, profile := range cfg.Models {
		for key := range profile {
			seen[key] = true
		}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	// Sorted because this order reaches the launch line verbatim as `unset K1 K2 …`. Go
	// randomizes map iteration per range statement, so an unsorted union would emit a
	// different command on every process — nondeterminism the session package cannot repair.
	sort.Strings(keys)
	return keys
}

// knownProfiles returns the sorted, comma-joined profile names defined in cfg, so a
// fail-fast error can point the operator at the valid choices.
func knownProfiles(cfg *config.ModelsConfig) string {
	names := make([]string, 0, len(cfg.Models))
	for n := range cfg.Models {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// modelEnvValue returns the value of the first export with the given key, or "".
func modelEnvValue(env []config.EnvVar, key string) string {
	for _, e := range env {
		if e.Key == key {
			return e.Value
		}
	}
	return ""
}

// writeModelOverride persists the resolved per-launch model override to
// <agentDir>/.runtime/model_override (issue #480). Written unconditionally
// (mirrors writeDispatchedMarker) so a fresh --model overwrites a stale marker; the
// existing --reset .runtime wipe cleans it. Only the per-launch --model override is
// persisted here — never an agents.json/models.json.agents default (those resolve
// durably without a marker, so a one-off override never becomes sticky).
func writeModelOverride(agentDir, name string) {
	runtimeDir := filepath.Join(agentDir, ".runtime")
	os.MkdirAll(runtimeDir, 0o755)
	os.WriteFile(filepath.Join(runtimeDir, "model_override"), []byte(name), 0o644)
}

// readModelOverride reads the per-launch model override marker from
// <workDir>/.runtime/model_override (mirrors readHookedFormulaID). Returns "" when
// absent; the value is passed into the pure resolver as the precedence-step-2 marker.
func readModelOverride(workDir string) string {
	data, err := os.ReadFile(filepath.Join(workDir, ".runtime", "model_override"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// formulaUsesBeadSources returns true if any variable in the formula uses a bead-based source.
func formulaUsesBeadSources(vars map[string]formula.Var) bool {
	for _, v := range vars {
		switch v.Source {
		case "hook_bead", "bead_title", "bead_description":
			return true
		}
	}
	return false
}

// findUnsatisfiedRequiredInputs returns the names of required inputs that have no
// default and are not yet present in cliVars. RequiredUnless is evaluated against
// cliVars only, not ENV-resolved variables — this is a known design boundary.
func findUnsatisfiedRequiredInputs(inputs map[string]formula.Input, cliVars map[string]string) []string {
	var unsatisfied []string
	for name, inp := range inputs {
		if !inp.Required || inp.Default != "" {
			continue
		}
		if _, ok := cliVars[name]; ok {
			continue
		}
		skip := false
		for _, unless := range inp.RequiredUnless {
			if _, ok := cliVars[unless]; ok {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		unsatisfied = append(unsatisfied, name)
	}
	sort.Strings(unsatisfied)
	return unsatisfied
}

// writeDispatchedMarker writes the dispatch marker to <agentDir>/.runtime/dispatched.
// The content is the caller identity (dispatcher's agent name or the fallbackCaller default) for debugging.
// Only the file's existence matters functionally — Phase 2 reads it via isDispatchedSession().
// Each dispatch writes a fresh marker unconditionally (no no-overwrite semantics).
func writeDispatchedMarker(agentDir, callerIdentity string) {
	runtimeDir := filepath.Join(agentDir, ".runtime")
	os.MkdirAll(runtimeDir, 0o755)
	os.WriteFile(filepath.Join(runtimeDir, "dispatched"), []byte(callerIdentity), 0o644)
}
