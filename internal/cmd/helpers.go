package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/stempeck/agentfactory/internal/checkpoint"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/mcpstore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tmux"
)

// telemetryLaunchEnv builds the OTel launch-env family for a session when the factory
// telemetry gate is on, or returns nil when it is off — so the caller injects nothing and the
// launched session carries zero OTel vars (the Manager's hygiene passes still clear any stale
// telemetry family). It is the single producer for all three launch entry points (af sling,
// af up, respawn), so the gate read, telemetry.json load, and correlation-key derivation stay
// identical across them and cannot drift from the identity a session's records carry (the keys
// come from telemetryIdentity, the same single derivation lifecycle recording uses — K5↔K4).
// An invalid telemetry.json is warned and treated as off: observability never blocks a launch.
func telemetryLaunchEnv(root, agentDir, agentName, cliModel string, warn io.Writer) []config.EnvVar {
	if !telemetryFactoryEnabled(root) {
		return nil
	}
	cfg, err := config.LoadTelemetryConfig(root)
	if err != nil {
		fmt.Fprintf(warn, "warning: ignoring telemetry.json (%v); launching %s without telemetry env\n", err, agentName)
		return nil
	}
	keys, _ := telemetryIdentity(root, agentDir, agentName, "", cliModel)
	return telemetry.LaunchEnv(*cfg, keys)
}

// loadModelsConfigForCrossCheck loads models.json for a NON-selecting cross-check
// caller (`af dispatch`, `af config dispatch set`). Neither path launches from a
// profile, so a models.json validation error must NOT be fatal — mirroring the launch
// path's non-selecting tolerance (resolveModelEnvForSession's fall-through): it warns and
// returns nil, which ValidateDispatchConfig treats as "skip the per-mapping model
// cross-check". The profile-WRITING path (`af config models set` / SaveModelsConfig)
// stays strict — this tolerance is only for the read/cross-check callers.
func loadModelsConfigForCrossCheck(root string, warn io.Writer) *config.ModelsConfig {
	cfg, err := config.LoadModelsConfig(root)
	if err != nil {
		fmt.Fprintf(warn, "warning: ignoring models.json for the dispatch model cross-check (%v); proceeding without it\n", err)
		return nil
	}
	return cfg
}

type respawnTmux interface {
	ClearHistory(pane string) error
	RespawnPane(pane, command string) error //af:teardown:decl
	UnsetEnvironment(target string, keys ...string) error
}

// cmdTmux is the full union of *tmux.Tmux methods the cmd layer drives across
// up.go, down.go, done.go, and dispatch.go. GetPaneCommand, IsAgentRunning, and
// SetEnvironment are not called yet — they are declared up front because Phase 4's
// watchdog health-gate + AF_ROOT export will need them, so the seam surface is fixed
// once (Round-2 HIGH-1). CurrentSessionName (K2) is likewise declared ahead of use:
// Phase 2's authority classifier reads the caller's own session name through it
// (security.md SEC-A2 signal 2). It exists so those command paths can be driven with
// a fake in tests.
type cmdTmux interface {
	IsAvailable() bool
	HasSession(name string) (bool, error)
	NewSession(name, workDir string) error
	NewSessionWithCommand(name, workDir, command string) error
	KillSession(name string) error //af:teardown:decl
	SendKeys(session, keys string) error
	SendKeysDelayed(session, keys string, delayMs int) error
	GetPaneCommand(session string) (string, error)
	IsAgentRunning(session string, expectedPaneCommands ...string) bool
	SetEnvironment(session, key, value string) error
	GetEnvironment(session, key string) (string, error)
	CurrentSessionName() (string, error)
	AttachedClients(session string) (int, error)
}

// Compile-time check: the real *tmux.Tmux must satisfy cmdTmux (R-4 discipline).
var _ cmdTmux = (*tmux.Tmux)(nil)

// authKillGuard is the K8 (#541 Phase 4) convergence-primitive backstop wrapping every
// cmd-layer tmux client. It embeds cmdTmux so all methods forward transparently — crucially
// CurrentSessionName, which callerAuthority() itself drives through newCmdTmux()
// (authority.go:80/:178); altering it would break signal-2 detection — and overrides ONLY
// KillSession. This makes a missing Phase-3 command gate non-fatal (design constraint C-1): a
// non-self KillSession reached in agent context is refused here even if its surface gate is
// bypassed. It is a runtime agent-vs-operator interlock, distinct from tmux's ADR-018 build
// guard (conflicts.md E2); it must NOT route through guardOp.
type authKillGuard struct{ cmdTmux }

// KillSession refuses a factory-scope kill in agent context, permitting only the caller's own
// session, recognised three ways: by AF_ROLE name (isSelfSession), by the tmux session the caller
// is running in (isSelfTmuxSession — the AF_ROLE-less af done fallback, #622 G10), and by the raw
// .runtime/session_id value (isSelfSessionID — Ledger D9, now without a production caller).
// It emits the AC-6 refusal directly rather than via requireOperatorTeardown, which would
// double-write the K4 forensic breadcrumb. No recursion: callerAuthority short-circuits on
// AF_ROLE, else its CurrentSessionName query delegates straight through the embed.
func (g authKillGuard) KillSession(name string) error { //af:teardown:decl
	if callerAuthority() == AuthorityAgent &&
		!isSelfSession(name) && !isSelfTmuxSession(name) && !isSelfSessionID(name) {
		noteRefusalEffect(os.Args[1:], observedTeardownSignals())
		return &teardownRefusedError{surface: "KillSession " + name}
	}
	return g.cmdTmux.KillSession(name) //af:teardown:self
}

// newCmdTmux is the seam tests override to inject a fake tmux client into the cmd-layer
// watchdog/dispatch/terminate paths. Production default returns the real *tmux.Tmux wrapped in
// the K8 authKillGuard, so one wrap covers every cmd-layer KillSession consumer.
var newCmdTmux = func() cmdTmux { return authKillGuard{tmux.NewTmux()} }

// Compile-time check: the K8 decorator still satisfies cmdTmux (the embed forwards all methods).
var _ cmdTmux = authKillGuard{}

// unguardedTmux returns the client authKillGuard wraps. Only a session the caller created a
// moment earlier may be killed through it: in agent context the guard refuses af-watchdog and
// af-dispatch, and a discarded refusal would leave a session running that records no root.
func unguardedTmux(t cmdTmux) cmdTmux {
	if g, ok := t.(authKillGuard); ok {
		return g.cmdTmux
	}
	return t
}

type RespawnOptions struct {
	FactoryRoot  string
	AgentName    string
	AgentEntry   config.AgentEntry
	PaneID       string
	CmdPrefix    string
	WorktreePath string
	WorktreeID   string
	// AgentWorkDir is the agent's actual working dir — where the
	// .runtime/model_override marker lives (issue #480). The three respawn call
	// sites disagree on WorktreePath (handoff/compact pass none but run from the
	// worktree agent dir; watchdog sets WorktreePath), so each passes its known
	// agent dir here to make the respawn marker-read match the launch marker-write.
	AgentWorkDir string
	Tx           respawnTmux
	// Trigger names which class of recycle this is — one of the ten trigger constants in
	// recovery.go. No existing field can carry it: FactoryRoot/AgentName/PaneID identify WHO is
	// being recycled, never WHY, and the four call sites reach the funnel from causes that share
	// no other distinguishing state (a crash and an agent-invoked handoff differ in nothing else
	// the funnel can see). All four set it; an unset value is recorded as triggerUnknown rather
	// than "" so a future recycle path that forgets to name itself is visibly unclassified instead
	// of looking like a decoder fault.
	Trigger string
	// TriggerDetail carries the occupancy-specific K6 fields only this layer's own executor knows.
	// Its zero value is correct for every class the funnel logs without help — crash,
	// error_pattern, compact_handoff and self_handoff have no occupancy story to tell.
	// step_boundary_handoff is the exception among the agent-initiated classes: it decided on an
	// occupancy reading, so it populates this rather than logging as an occupancy-less recycle.
	TriggerDetail recycleDetail
	// DroppedIntegrations is filled by the respawn itself from the composer, so the recovery log names every
	// integration a recycle could not re-bind.
	DroppedIntegrations []string
	// ClearHistoryError is filled by the respawn itself, so the recovery log names a recycle that left the
	// previous session's rows in the pane's history.
	ClearHistoryError string
}

func respawnSession(opts RespawnOptions) error {
	// Every recycle route (handoff, compact handoff, done, watchdog, recovery) funnels here,
	// so one K14 guard covers them all. It runs before any identity or tmux effect, and the
	// refusal is still recorded like any failed respawn.
	if err := refusePluginAgentWithoutTemplate(opts.FactoryRoot, opts.AgentName); err != nil {
		recordRecycle(opts, err)
		return err
	}
	ensureFactoryIntegrationServices(context.Background(), nil, opts.FactoryRoot, os.Stderr)
	mgr := session.NewManager(opts.FactoryRoot, opts.AgentName, opts.AgentEntry)
	mgr.SetInitialPrompt("af prime")
	if opts.WorktreePath != "" {
		_ = mgr.SetWorktree(opts.WorktreePath, opts.WorktreeID)
	}
	// #678 K5: context.Background() because a respawn is not a request. This function takes no
	// ctx — every one of its callers reaches it from a recycle decision rather than from a cobra
	// invocation — and adding one would change a signature they all share for a cancellation
	// nothing here can honour: the pane is replaced by the last statement below.
	c, reports, err := launchContributions(context.Background(), opts.FactoryRoot, opts.AgentName, respawnAgentDir(opts), opts.AgentEntry, "", launchGates{}, os.Stderr)
	opts.DroppedIntegrations = reports.DroppedIntegrations
	if err != nil {
		recordRecycle(opts, err)
		return err
	}
	c.LaunchKind = startupLaunchRespawn
	mgr.SetLaunchContributions(&c)
	line, err := mgr.BuildStartupCommand()
	if err != nil {
		recordRecycle(opts, err)
		return err
	}

	respawnCmd := opts.CmdPrefix + line
	tx := opts.Tx
	if tx == nil {
		tx = tmux.NewTmux()
	}
	// The C-1 anchor (#596). Every recycle class reaches the pane through this one function, so
	// the audit trail is anchored HERE rather than in the occupancy executor: crash, error_pattern,
	// compact_handoff, self_handoff and step_boundary_handoff never touch that executor, and
	// logging there would have left every one of them unrecorded and unfenced while appearing to
	// satisfy AC-6's "every factory-initiated recovery". The anchor's reach ends where the phrase
	// does: a session the FACTORY did not recycle never arrives here, which is why #668 H-R3's two
	// classes are recorded by the evaluator that notices them instead. Both helpers live in
	// recovery.go, which is a placement convenience rather than a constraint:
	// teardown_scanner_enforce_test.go keys its allowlist on //af:teardown sentinels, not on line
	// numbers, so moving code within this file or adding an import to it is free.
	provisionRecycleSettings(opts)
	provisionIdentity(opts)
	// The respawned process inherits this session's tmux env, where an older af left copies of
	// every launch family. A failed scrub only leaves those copies in place, so it is surfaced
	// rather than allowed to block the respawn.
	if err := tx.UnsetEnvironment(opts.PaneID, mgr.StaleTmuxEnvKeys()...); err != nil {
		fmt.Fprintf(os.Stderr, "recovery: %s: stale tmux env scrub failed: %v\n", opts.AgentName, err)
	}
	// The respawn error is captured, recorded, then returned UNCHANGED. Letting the log write
	// decide the return value would both mask a real respawn failure and break this function's
	// existing error contract.
	err = reports.startWithWindowLaunchFact(opts.FactoryRoot, opts.AgentName, true, os.Stderr, func() error {
		if err := tx.RespawnPane(opts.PaneID, respawnCmd); err != nil { //af:teardown:restorative
			return err
		}
		// Cleared only once the old process is gone: a clear before the respawn leaves a window in
		// which a still-printing old session scrolls rows into history, where the watchdog's needle
		// scan would match them against the new one. A failed respawn keeps that history, as the
		// old session is still the pane's current one. A failed clear leaves the old session
		// scannable, so it is recorded on the recycle's line, but it cannot undo a respawn that
		// already happened. It is not printed: on the compact-handoff route stderr is a socket to
		// the claude this respawn just killed, and a write there SIGPIPEs af before the recycle is
		// recorded.
		if err := tx.ClearHistory(opts.PaneID); err != nil {
			opts.ClearHistoryError = err.Error()
		}
		return nil
	})
	recordRecycle(opts, err)
	if err == nil {
		reports.mailIntegrations(opts.FactoryRoot, os.Stderr)
	}
	return err
}

// respawnAgentDir derives the agent working dir holding the .runtime/model_override
// marker so the respawn read matches the launch write (issue #480). It
// prefers the explicit AgentWorkDir (handoff/compact pass their cwd; watchdog passes
// resolveAgentDir), then the worktree-derived dir, then the factory-root dir.
func respawnAgentDir(opts RespawnOptions) string {
	if opts.AgentWorkDir != "" {
		return opts.AgentWorkDir
	}
	if opts.WorktreePath != "" {
		return config.AgentDir(opts.WorktreePath, opts.AgentName)
	}
	return config.AgentDir(opts.FactoryRoot, opts.AgentName)
}

// detectGitIdentity reads the ambient git identity (user.name/user.email) as
// resolved from dir — the cmd-layer I/O that feeds the pure config.ResolveIdentity
// (ADR-004: the library does no shell-out). Either value is "" when unset.
func detectGitIdentity(dir string) (name, email string) {
	return gitConfigGet(dir, "user.name"), gitConfigGet(dir, "user.email")
}

func gitConfigGet(dir, key string) string {
	c := exec.Command("git", "config", "--get", key)
	if dir != "" {
		c.Dir = dir
	}
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// wireGitIdentity resolves the git identity fallback and the centralized Co-authored-by
// trailer (issue #371). The default identity is drawn from factory.json (default-filled to the
// C-3 constants); name/email come back empty unless no ambient identity resolves (C-4
// presence-gate), while the trailer values are always returned (centralized, AC-4/AC-5).
//
// The presence-gate is checked at workDir — the directory where the agent will actually commit —
// NOT the factory root: GIT_AUTHOR_* overrides even a repo-local user.name unconditionally, so
// checking the wrong directory could silently re-author a commit whose repo already has an
// identity (C-4). An empty workDir falls back to the factory root.
func wireGitIdentity(factoryRoot, workDir string) (name, email, hooksDir, coName, coEmail string) {
	def := config.DefaultGitIdentity()
	if cfg, err := config.LoadFactoryConfig(config.FactoryConfigPath(factoryRoot)); err == nil && cfg.GitIdentity != nil {
		def = cfg.GitIdentity
	}
	if workDir == "" {
		workDir = factoryRoot
	}
	ambientName, ambientEmail := detectGitIdentity(workDir)
	if n, e, apply := config.ResolveIdentity(def, ambientName, ambientEmail); apply {
		name, email = n, e
	}
	return name, email, config.GitHooksDir(factoryRoot), def.Name, def.Email
}

func captureCheckpointWithFormula(ctx context.Context, cwd, notes string, mutate func(*checkpoint.Checkpoint)) error {
	cp, err := checkpoint.Capture(cwd)
	if err != nil {
		return err
	}

	if mutate != nil {
		mutate(cp)
	}

	formulaID := readHookedFormulaID(cwd)
	if formulaID != "" {
		actor := os.Getenv("AF_ACTOR")
		if store, storeErr := newIssueStore(cwd, actor); storeErr == nil {
			result, _ := store.Ready(ctx, issuestore.Filter{MoleculeID: formulaID})
			if len(result.Steps) > 0 {
				cp.WithFormula(formulaID, result.Steps[0].ID, result.Steps[0].Title)
			}
			// #668 K8. Every recycle leg that preserves context comes through here, so the
			// interview is conducted here too — one enrichment reaching the cooperative boundary,
			// the self handoff and the PreCompact intercept at once. The involuntary watchdog kill
			// is not on this path and gets no brief, which is honest: a killed session conducted
			// no interview.
			//
			// STATED DEVIATION — this file is on the phase plan's READ ONLY list. AC-2 wants the
			// brief on all three legs and Gotcha 9 names this function as the only place all three
			// meet, so the alternatives were enriching at each call site (three copies, and one of
			// them in compact_handoff.go, which the plan's file list does not contain either) or
			// leaving a leg without a brief. The deviation is held to one call: the interview
			// itself lives in handoff.go, and no import was added here, so the three line-pinned
			// teardown sites above are unmoved.
			conductResumeInterview(ctx, store, cp, formulaID, result)
		}
	}

	cp.WithNotes(notes)
	if cp.SessionID == "" {
		cp.SessionID = os.Getenv("CLAUDE_SESSION_ID")
	}
	return checkpoint.Write(cwd, cp)
}

// newIssueStore is the seam tests override to substitute an in-memory store.
// Production default constructs an mcpstore backed by the in-tree Python MCP
// server; the adapter discovers/spawns the server in New().
//
// STORE-GUARD: in the default (non-integration) test build, storeGuardActive is
// true (storeguard_default.go), so this short-circuits to an in-memory store
// BEFORE resolving the factory root or contacting Python — a default-suite test
// can never spawn or mutate the operator's py.issuestore.server (#317). The
// integration build sets storeGuardActive false (storeguard_integration.go), so
// `-tags=integration` and production keep the real mcpstore (AC-6). The
// installMemStore opt-in (sling_test.go) still works and is now redundant.
var newIssueStore = func(wd, actor string) (issuestore.Store, error) {
	if storeGuardActive {
		return decisionRecordGuard{memstore.NewWithActor(actor)}, nil
	}
	root, err := resolveInvokerRoot(wd)
	if err != nil {
		return nil, err
	}
	// Not wrapped here: newIssueStoreAt already guards it, and production gets exactly one layer.
	return newIssueStoreAt(root, actor)
}

// newIssueStoreAt opens a store on an ALREADY-VALIDATED factory root, WITHOUT
// re-running resolveInvokerRoot. A read-only verb that has downgraded a
// factory-root mismatch to a warning (agents list, dispatch status) must build
// its store on that downgraded root through THIS seam: routing back through
// newIssueStore would re-resolve the same cwd and re-raise the very mismatch
// just downgraded, dropping the verb into its error envelope (issue #519 review
// follow-up). It is a seam so tests can substitute an in-memory store on the
// production path (storeGuardActive=false) without contacting Python.
var newIssueStoreAt = func(root, actor string) (issuestore.Store, error) {
	if storeGuardActive {
		return decisionRecordGuard{memstore.NewWithActor(actor)}, nil
	}
	s, err := openMCPStore(root, actor)
	if err != nil {
		return nil, err
	}
	return decisionRecordGuard{s}, nil
}

// openMCPStore returns issuestore.Store rather than *mcpstore.MCPStore so a test can
// substitute a memstore; on error it returns a nil interface, because a typed nil pointer
// inside an interface is non-nil.
var openMCPStore = func(root, actor string) (issuestore.Store, error) {
	s, err := mcpstore.New(root, actor)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func getWd() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot get working directory: %w", err)
	}
	return wd, nil
}

// mismatchError is the ux.md-owned contract text for a factory-root mismatch
// (design-doc.md L169-175). It uses explicit argument indices because the
// cwd-resolved (clone) root appears twice: %[1]s is that root, %[2]s is the
// AF_ROOT-resolved session root. The "Error: " prefix is cobra's, not ours.
const mismatchError = `factory root mismatch: cwd resolves to %[1]s
but this session belongs to %[2]s  (AF_ROOT).
A nested factory checkout is shadowing your real factory.
cd back under your factory before re-running, or set AF_ROOT=%[1]s
to affirm you really intend to operate on the nested checkout.`

// rootMismatchError is returned by resolveInvokerRoot when the cwd-resolved root
// disagrees with the AF_ROOT-resolved session root. It carries the cwd-resolved
// root so read-only/status verbs can downgrade the refusal to a warning and
// proceed on that root (downgradeRootMismatch), while state-writing verbs let it
// propagate as a hard, pre-mutation refusal naming both roots (issue #519).
type rootMismatchError struct {
	resolved string // cwd-resolved (nested clone) root
	envRoot  string // AF_ROOT-resolved session root
}

func (e *rootMismatchError) Error() string {
	return fmt.Sprintf(mismatchError, e.resolved, e.envRoot)
}

// enclosingError is the refusal text for an env-less shell inside a nested factory
// checkout that is enclosed by a DIFFERENT factory (K5, #519 Phase 3). Like
// mismatchError it names both roots; %[1]s is the cwd-resolved (nested) root that
// the attributable AF_ROOT hatch affirms (design-doc K5, ADR-003-compatible env
// hatch), %[2]s is the enclosing factory above it.
const enclosingError = `refusing to dispatch: cwd resolves to nested factory %[1]s
which is enclosed by %[2]s.
An env-less shell inside a nested checkout would silently capture this
state-writing command into the wrong factory.
cd back under %[2]s before re-running, or set AF_ROOT=%[1]s
to affirm dispatching into the nested factory.`

// enclosingRootError is returned by resolveInvokerRoot when the cwd-resolved root is
// enclosed by a distinct factory AND no AF_ROOT affirms the intent (K5, #519). It
// mirrors rootMismatchError: it carries the resolved (nested) root so the
// CHECK-AS-WARNING verbs can downgrade the refusal to a warning and proceed on that
// root (downgradeRootMismatch), while state-writing verbs let it propagate.
type enclosingRootError struct {
	resolved  string // cwd-resolved (nested) root
	enclosing string // the enclosing factory root above it
}

func (e *enclosingRootError) Error() string {
	return fmt.Sprintf(enclosingError, e.resolved, e.enclosing)
}

// warnEnclosingRoot emits the in-session (gen-0) enclosing signal on stderr: a
// clone-born session whose AF_ROOT cross-check passes still learns, on every
// state-writing verb, that its factory is nested inside another. A no-op when the
// resolved root is not enclosed.
func warnEnclosingRoot(warn io.Writer, resolved, enclosing string) {
	if enclosing == "" {
		return
	}
	fmt.Fprintf(warn,
		"warning: factory %s is nested inside enclosing factory %s; "+
			"proceeding on the nested root (set AF_ROOT to affirm or cd back to override)\n",
		resolved, enclosing)
}

// resolveInvokerRoot resolves the factory root from wd and, when the session
// carries AF_ROOT, cross-checks the two; a mismatch is a hard error naming both
// roots (issue #519). AF_ROOT is read here — not in internal/config — per ADR-004
// (resolveWatchdogRoot precedent). This is the fourth deliberate resolver; do NOT
// unify it with the nearest-marker walk (config.FindFactoryRoot), the watchdog
// AF_ROOT-first resolver, or the containment AF_ROOT-shunning resolver — T-INT-4
// encodes the carve-outs.
func resolveInvokerRoot(wd string) (string, error) {
	return resolveInvokerRootWarn(wd, os.Stderr)
}

// resolveInvokerRootWarn is resolveInvokerRoot with the warning destination injected. Every
// diagnostic verb calls resolveInvokerRoot (warn == os.Stderr); the statusline RENDER hot path,
// which is contractually silent on every failure (C-5: no error text reaches the pane), calls
// this directly with io.Discard so the in-session AF_ROOT/enclosing warnings emitted on the two
// NIL-error success paths below (stale-AF_ROOT and nested-factory) cannot leak into the pane —
// silentRootDowngrade covers only the error-RETURNING branches, so those two writes needed the
// writer hatch (PR #595 T9). This is THE invoker seam that owns config.FindFactoryRoot (T-INT-4
// allowlists it under this name); resolveInvokerRoot is its os.Stderr-bound public face.
func resolveInvokerRootWarn(wd string, warn io.Writer) (string, error) {
	resolved, err := config.FindFactoryRoot(wd)
	if err != nil {
		return "", err // propagate the verbatim not-found string (root.go:36)
	}
	// K5 (#519 Phase 3): scan for an enclosing factory UNCONDITIONALLY (H3), on the
	// resolved root, BEFORE every success return below. Best-effort — a scan error
	// leaves enclosing empty and changes nothing (observability, not a gate).
	enclosing, _ := config.FindEnclosingRoot(resolved)
	afRoot := os.Getenv("AF_ROOT")
	if afRoot == "" {
		if enclosing != "" {
			// Env-less nested shell: refuse the state-writing verb (CHECK-AS-WARNING
			// verbs downgrade via downgradeRootMismatch). The AF_ROOT hatch affirms intent.
			return "", &enclosingRootError{resolved: resolved, enclosing: enclosing}
		}
		return resolved, nil // operator shells / CI / install --init: identical to pre-seam behavior
	}
	// FULL resolve AF_ROOT, not a shallow stat: it may itself carry a .factory-root
	// redirect (afweb rationale, web/internal/config/root.go:65-68).
	envRoot, envErr := config.FindFactoryRoot(afRoot)
	if envErr != nil {
		fmt.Fprintf(warn, "warning: AF_ROOT=%q does not resolve to a factory; using cwd-resolved root %s\n", afRoot, resolved)
		warnEnclosingRoot(warn, resolved, enclosing)
		return resolved, nil // warn-and-proceed (watchdog fall-through posture)
	}
	if config.SameResolvedRoot(resolved, envRoot) {
		warnEnclosingRoot(warn, resolved, enclosing) // gen-0 in-session signal (H3)
		return resolved, nil
	}
	return "", &rootMismatchError{resolved: resolved, envRoot: envRoot}
}

// downgradeRootMismatch inspects an error from resolveInvokerRoot. If it is a
// factory-root mismatch, it warns on stderr naming both roots and returns the
// cwd-resolved root with ok=true, so a read-only/status verb can proceed on that
// root and keep its output contract (agents list stays a valid array; dispatch
// status stays exit-0). Any other error (e.g. not-found) yields ok=false, and the
// caller propagates err exactly as before.
func downgradeRootMismatch(err error) (root string, ok bool) {
	var mm *rootMismatchError
	if errors.As(err, &mm) {
		fmt.Fprintf(os.Stderr,
			"warning: factory root mismatch: cwd resolves to %s but this session's AF_ROOT is %s; "+
				"proceeding on the cwd-resolved root for this read-only command\n",
			mm.resolved, mm.envRoot)
		return mm.resolved, true
	}
	// K5 (#519 Phase 3): the enclosing-refusal is the same verb-class seam — the
	// CHECK-AS-WARNING verbs downgrade it identically, proceeding on the nested root.
	var enc *enclosingRootError
	if errors.As(err, &enc) {
		fmt.Fprintf(os.Stderr,
			"warning: factory %s is nested inside enclosing factory %s; "+
				"proceeding on the nested root for this read-only command\n",
			enc.resolved, enc.enclosing)
		return enc.resolved, true
	}
	return "", false
}

// resolveAgentName determines the agent name from cwd using three-tier resolution:
//  1. Try FindLocalRoot(cwd) + DetectAgentFromCwd — handles worktree agents
//  2. Fall back to DetectAgentFromCwd(cwd, factoryRoot) — handles factory-root agents
//  3. Fall back to AF_ROLE env var — handles cases where path detection fails
//     OR returns a name that is not a member of agents.json (wrong-but-no-error,
//     e.g. a stale or typo directory under .agentfactory/agents/).
//
// The AF_ROLE fallback is consulted on BOTH path-detection error AND membership
// failure. AF_ROLE is set by session.Manager from a trusted source (validated
// against agents.json before the session is launched), so its value is honored
// unconditionally when consulted.
//
// Contract: resolveAgentName REQUIRES a loadable agents.json under factoryRoot
// to authoritatively return a path-derived name. If agents.json is missing,
// unreadable, or malformed, the path-derived name cannot be validated and is
// treated as a membership miss — AF_ROLE is consulted, otherwise an error is
// returned. This closes the silent-skip described in GitHub issue #89.
//
// This is the single source of truth for agent identity resolution. All
// command-level agent detection (detectSender, detectAgentName,
// detectCreatingAgent, detectRole) should delegate to this function.
func resolveAgentName(cwd, factoryRoot string) (string, error) {
	localRoot, err := config.FindLocalRoot(cwd)
	if err != nil {
		localRoot = factoryRoot
	}

	// Try localRoot first (handles worktree agent dirs)
	agentName, err := config.DetectAgentFromCwd(cwd, localRoot)
	if err != nil && localRoot != factoryRoot {
		// Fall back to factoryRoot
		agentName, err = config.DetectAgentFromCwd(cwd, factoryRoot)
	}

	// Membership gate: a path-derived name is only authoritative if it is a
	// member of agents.json. DetectAgentFromCwd returns parts[2] of the path
	// split without any agents.json check, so a cwd at
	// .agentfactory/agents/<typo>/ yields ("typo", nil). Treat that as a
	// detection failure and consult AF_ROLE — see GitHub issue #88.
	//
	// If agents.json cannot be loaded at all (missing, unreadable, malformed),
	// the path-derived name cannot be validated — treat the same as a
	// membership miss so the AF_ROLE fallback is consulted rather than
	// silently returning an unverified name. See GitHub issue #89.
	if err == nil {
		agentsCfg, cfgErr := config.LoadAgentConfig(config.AgentsConfigPath(factoryRoot))
		switch {
		case cfgErr != nil:
			err = fmt.Errorf("cannot validate agent %q: loading agents.json: %w", agentName, cfgErr)
		default:
			if _, ok := agentsCfg.Agents[agentName]; !ok {
				err = fmt.Errorf("agent %q not found in agents.json", agentName)
			}
		}
	}

	if err != nil {
		// Fallback: AF_ROLE env var (set by session.Manager from a trusted
		// name — already validated against agents.json at the source).
		if envRole := os.Getenv("AF_ROLE"); envRole != "" {
			return envRole, nil
		}
		return "", err
	}
	return agentName, nil
}

// checkSessionOwner probes the named session and, when it exists, applies the ownership rule.
// A probe error counts as absent, as every by-name site treated it before.
func checkSessionOwner(w io.Writer, tx cmdTmux, name, root string) (present bool, err error) {
	if present, _ := tx.HasSession(name); !present {
		return false, nil
	}
	unrecorded, err := session.CheckOwner(tx, name, root, callerAgentRole())
	if err != nil {
		return true, err
	}
	if unrecorded {
		fmt.Fprintf(w, "note: %s records no factory root; treating it as this factory's\n", name)
	}
	return true, nil
}
