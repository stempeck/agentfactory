package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/session"
)

// teardownRefusalFormat is the ux.md Option U1 (L18-27) contract text every teardown
// gate emits when an agent context attempts a factory-wide teardown (AC-6). Like
// mismatchError it is a raw multi-line const consumed through fmt.Sprintf; %[1]s is the
// refused surface — "af down", "af down --reset", "af install --agents",
// "af dispatch stop", or "af plugin install" — the ONLY token that varies. The body is
// identical across every surface so all gates assert one contract: the blast radius (YOU, every sibling agent,
// the interactive manager), the do-not-retry / skip-and-continue directive, and the
// operator-redirect. It deliberately never names the detection mechanism (AF_ROLE, the
// tmux session identity, the session env): ux.md L36-39 forbids handing the agent a
// bypass recipe.
const teardownRefusalFormat = `teardown refused: agent context (%[1]s)
This command stops the whole factory: it would kill YOU (this session), every
sibling agent, and the interactive manager. Factory-wide teardown is an operator
action.
Do NOT retry, do NOT look for another way to stop agents. Skip this step and
continue with your remaining work. If you believe a factory teardown is genuinely
required, tell your operator (af mail send manager -s "teardown request" -m "...")
and move on.`

// teardownRefusal renders the K1 refusal for the given command surface.
func teardownRefusal(surface string) string {
	return fmt.Sprintf(teardownRefusalFormat, surface)
}

// internal/session must not read named env (env_hermetic_test.go, issue #98), so the caller's
// role is read here at the cmd boundary and injected into the session package.
func init() { session.SetAmbientCallerRole(callerAgentRole) }

// Authority is the caller class for a teardown-class operation. AuthorityOperator is returned
// ONLY when no agent-context signal is observed. The ancestry signal fails open on purpose: an
// ancestor whose environ cannot be read is skipped, and a status read error, a missing /proc or
// the depth limit ends the walk as "no agent ancestor", leaving the two environment signals to
// decide. A false positive (operator misread as agent) would break the operator's regeneration
// shell fleet-wide (AC-3); a false negative (agent misread as operator) would re-open the
// agent-initiated factory-wide teardown the issue closes (AC-1).
type Authority int

const (
	AuthorityOperator Authority = iota // no agent-context signal observed
	AuthorityAgent                     // any agent-context signal observed (fail-closed)
)

// callerAuthority classifies the calling process as Operator or Agent using three
// independent ambient signals (security.md SEC-A2), returning Agent if ANY fires:
//
//	Signal 1 — AF_ROLE is set. The session manager exports it for every launched agent
//	           (and its children inherit it), so this covers the ordinary case.
//	Signal 2 — the caller's OWN tmux session name is a production af identity. This
//	           survives `env -u AF_ROLE` because the name lives in the tmux server, not
//	           the process env — it is what catches the incident vector (an af down
//	           spawned inside an agent's pane after AF_ROLE was scrubbed).
//	Signal 3 — an ancestor process carries AF_ROLE (readAgentLineage). This survives
//	           scrubbing both AF_ROLE and $TMUX: no process can rewrite an ancestor's environ.
//
// Signal 2 is gated on $TMUX being set: `display-message -p '#S'` only reflects OUR
// pane's session when we are actually inside one; consulting it from a bare host shell
// that merely has a running af server would echo an unrelated session's name and
// false-positive a real operator. The query is read through the newCmdTmux seam so a
// test can spoof an af-identity vs a non-af name (the real query returns "" under the
// guarded default build).
func callerAuthority() Authority {
	if os.Getenv("AF_ROLE") != "" {
		return AuthorityAgent
	}
	if os.Getenv("TMUX") != "" {
		if name, err := newCmdTmux().CurrentSessionName(); err == nil && isAfProductionSession(name) {
			return AuthorityAgent
		}
	}
	if readAgentLineage().Role != "" {
		return AuthorityAgent
	}
	return AuthorityOperator
}

// callerAgentRole is the one fact about the caller the session layer can see: its own AF_ROLE,
// else the role of the agent it descends from.
func callerAgentRole() string {
	if role := os.Getenv("AF_ROLE"); role != "" {
		return role
	}
	return readAgentLineage().Role
}

// isAfProductionSession reimplements tmux.isProductionIdentity (tmux.go:731-733), which is
// unexported and unreachable from this package (cmd imports tmux, so importing the symbol
// back would not help — it is not exported). session.Prefix ("af-") is the importable,
// drift-pinned half (TestKillScopeDrift asserts it matches the tmux.go literal); the
// "af-test-" hermetic-namespace exclusion is a raw literal, mirroring tmux.go.
func isAfProductionSession(name string) bool {
	return strings.HasPrefix(name, session.Prefix) && !strings.HasPrefix(name, "af-test-")
}

// requireOperatorTeardown is the single authority gate every teardown-class surface calls.
// It returns nil (zero output — AC-3's byte-for-byte operator path) for an Operator, and a
// *teardownRefusedError carrying the K1 refusal text for an Agent (Execute prints it and exits
// 3 — api.md A4 rejected any silent / false-success shape). On the Agent branch it also appends
// a best-effort forensic artifact (K4) and the teardown record.
func requireOperatorTeardown(surface string) error {
	if callerAuthority() == AuthorityOperator {
		return nil
	}
	writeTeardownRefusedArtifact(surface)
	appendTeardownRecord(teardownRecord{Root: refusalRecordRoot(), Refused: true})
	noteRefusalEffect(os.Args[1:], observedTeardownSignals())
	return &teardownRefusedError{surface: surface}
}

// refusalRecordRoot resolves the root inside the gate because af dispatch stop refuses before it
// resolves one; io.Discard keeps the refusal's stderr unchanged. Outside any factory it is "",
// and nothing is recorded.
func refusalRecordRoot() string {
	wd, err := getWd()
	if err != nil {
		return ""
	}
	root, err := resolveInvokerRootWarn(wd, io.Discard)
	if err != nil {
		return ""
	}
	return root
}

type teardownRefusedError struct{ surface string }

func (e *teardownRefusedError) Error() string { return teardownRefusal(e.surface) }

// requireOperator gates the surfaces that change what third-party code agents run (af plugin
// install of an integration batch, acquire, remove). Its text is deliberately not the teardown
// refusal: nothing is being torn down.
func requireOperator(surface string) error {
	if callerAuthority() == AuthorityOperator {
		return nil
	}
	return fmt.Errorf("af %s is operator-only: it changes what third-party code agents run", surface)
}

// isSelfSession reports whether target is the caller's own session — the agent-legitimate
// self-scope (an agent stopping its own session, e.g. af done). Identity is the trusted
// AF_ROLE name mapped through the single session-naming authority.
func isSelfSession(target string) bool {
	return target == session.SessionName(os.Getenv("AF_ROLE"))
}

// isSelfTmuxSession reports whether target is the tmux session this process is running in.
//
// It is the AF_ROLE-free half of isSelfSession, and #622 G10 is why it has to exist. The `af done`
// self-terminate fallback runs precisely when detectAgentName failed, and that can only happen with
// AF_ROLE unset (resolveAgentName consults AF_ROLE last, helpers.go:549) — so isSelfSession there
// compares against session.SessionName(""), which matches nothing. callerAuthority already trusts
// this exact query to conclude the caller IS an agent (authority.go:79-83); a guard that reads
// CurrentSessionName to say "you are an agent" but refuses to read it to say "and that is your own
// session" would leave af done unable to kill the very session tmux just named for it, while
// terminateSession had already written .runtime/last_termination — a durable record of a
// termination that did not happen.
//
// This grants nothing an AF_ROLE-carrying caller could not already do; it closes an inconsistency
// in how one signal is read. Best-effort: outside tmux, or on any query error, false (fail-closed
// toward refusal). No recursion — only KillSession is overridden, so CurrentSessionName delegates
// straight through the embed.
func isSelfTmuxSession(target string) bool {
	if target == "" || os.Getenv("TMUX") == "" {
		return false
	}
	name, err := newCmdTmux().CurrentSessionName()
	return err == nil && name != "" && name == target
}

// isSelfSessionID reports whether target matches the caller's own raw .runtime/session_id value —
// the Claude Code hook's session id, NOT session.SessionName(AF_ROLE) (Discrepancy Ledger D9).
//
// #622 Phase 2 removed its only production caller: `af done`'s fallback handed that UUID to
// KillSession as though it were a tmux session name, which is the LOW-3 bug, and it now resolves a
// real name through isSelfTmuxSession instead. The predicate is RETAINED rather than retired
// because narrowing the kill guard's permit set is an authority-model decision that belongs to
// ADR-021, not to a step-context phase. Kept SEPARATE from isSelfSession so K11's downSelfScoped
// equality stays a pure name compare; only the K8 guard consults this superset. Best-effort: any
// read error or an empty file yields false (fail-closed toward refusal).
func isSelfSessionID(target string) bool {
	wd, err := getWd()
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(wd, ".runtime", "session_id"))
	if err != nil {
		return false
	}
	id := strings.TrimSpace(string(raw))
	return id != "" && target == id
}

// isSpecialistTarget reports whether entry is a formula-backed specialist — the same axis
// resolveSpecialistAgent enforces (sling.go:276-278). This predicate itself keys only on
// Formula; AgentEntry.Type (interactive/autonomous) IS consulted separately by
// scopedStopAllowed's manager tier — a deliberate, ADR-021-recorded #548 extension of the
// original self+dispatcher model, not a silent reversal.
func isSpecialistTarget(entry config.AgentEntry) bool {
	return entry.Formula != ""
}

// scopedStopAllowed reports whether the agent-context caller may stop the single named
// target, and which tier grants it. Three ordered tiers, fail-closed (any resolution error
// or no match ⇒ "", false):
//
//	self       — target is the caller's own session (isSelfSession, unchanged)
//	dispatcher — target is a formula-backed specialist the caller dispatched
//	             (isSpecialistTarget && callerDispatched; predicate unchanged, its provenance
//	             substrate repaired by the #548 dispatch_owner split)
//	manager    — the caller resolves (resolveAgentName + the agents map) to an
//	             interactive-type entry, AND the target entry exists AND
//	             isSpecialistTarget(target) AND the target is autonomous
//
// The manager tier is keyed on the interactive TYPE, never a "manager" name literal, and its
// autonomous-specialist target predicate excludes the manager itself, any interactive agent,
// a non-formula supervisor, and the watchdog/dispatcher (not agents.json entries). Returning
// the granting tier — not a bare bool — lets Phase 2's granted-audit record which authority
// stopped the target. isSelfSession wants a session name (af-<agent>); the entry lookups and
// callerDispatched want the bare agent name.
func scopedStopAllowed(target string, agents map[string]config.AgentEntry) (tier string, ok bool) {
	if isSelfSession(session.SessionName(target)) {
		return "self", true
	}
	entry, exists := agents[target]
	if exists && isSpecialistTarget(entry) && callerDispatched(target) {
		return "dispatcher", true
	}
	if exists && isSpecialistTarget(entry) && entry.Type == "autonomous" && callerIsInteractive(agents) {
		return "manager", true
	}
	return "", false
}

// callerIsInteractive reports whether the agent-context caller resolves to an
// interactive-type entry in the agents map — the manager tier's caller gate. Caller
// identification reuses resolveAgentName (path-derived, agents.json-validated, AF_ROLE
// fallback). Fail-closed: any resolution error, an unknown caller, or a non-interactive type
// ⇒ false.
func callerIsInteractive(agents map[string]config.AgentEntry) bool {
	wd, err := getWd()
	if err != nil {
		return false
	}
	root, err := config.FindLocalRoot(wd)
	if err != nil {
		return false
	}
	caller, err := resolveAgentName(wd, root)
	if err != nil || caller == "" {
		return false
	}
	entry, ok := agents[caller]
	return ok && entry.Type == "interactive"
}

// callerDispatched reports whether the caller dispatched target — i.e. the dispatcher identity
// recorded for target equals the caller's own identity. This binds a sibling-stop right to
// dispatch ownership (H-1). A missing/unreadable datum or an unresolvable caller ⇒ false
// (fail-closed toward refusal).
//
// The read is topology-robust (#548 P4). It reads target's provenance — primary
// .runtime/dispatch_owner (session-scoped, survives formula completion), compat
// .runtime/formula_caller for a pre-#548 dispatch — from target's resolved agent dir, which
// resolveAgentDir locates via worktree.FindByAgent from the local root. When the local root
// cannot see target (a worktree caller whose target is registered under the enclosing
// factory), it retries under FindEnclosingRoot. This is a fallback read LOCATION only, not a
// resolver change (T-INT-4): FindLocalRoot stays primary.
func callerDispatched(target string) bool {
	wd, err := getWd()
	if err != nil {
		return false
	}
	localRoot, err := config.FindLocalRoot(wd)
	if err != nil {
		return false
	}
	caller, err := resolveAgentName(wd, localRoot)
	if err != nil || caller == "" {
		return false
	}
	if owner := readDispatchProvenance(resolveAgentDir(localRoot, target)); owner != "" {
		return owner == caller
	}
	if enclosing, err := config.FindEnclosingRoot(localRoot); err == nil && enclosing != "" {
		if owner := readDispatchProvenance(resolveAgentDir(enclosing, target)); owner != "" {
			return owner == caller
		}
	}
	return false
}

// readDispatchProvenance returns the dispatcher identity recorded for an agent dir: the
// primary .runtime/dispatch_owner (session-scoped — #548 P3), falling back to the legacy
// .runtime/formula_caller for a dispatch minted by a pre-#548 binary (the compat pin
// TestCallerDispatched_Provenance depends on this fallback). Empty ⇒ no provenance found;
// the caller treats that as fail-closed.
func readDispatchProvenance(workDir string) string {
	if owner := readDispatchOwner(workDir); owner != "" {
		return owner
	}
	return readFormulaCaller(workDir)
}

// writeTeardownRefusedArtifact appends one forensic line to the caller's own
// <agent-dir>/.runtime/teardown_refused (data.md DA3a). It is BEST-EFFORT — every error is
// swallowed, because a refusal must never fail just because the breadcrumb could not be
// written, and af never reads this file. It intentionally uses O_APPEND (not the truncating
// done.go:639-640 idiom) so repeated refusals accumulate, and resolves the agent dir through
// teardownArtifactDir, which ends in the worktree-aware resolveAgentDir. (The agent-dir .runtime
// is a REAL directory even inside a worktree — worktree.go:598-602; only the worktree-ROOT
// .runtime is a symlink — so the resolution matters for locating the right agent dir, not for
// symlink-following.)
func writeTeardownRefusedArtifact(surface string) {
	agentDir, ok := teardownArtifactDir()
	if !ok {
		return
	}
	runtimeDir := filepath.Join(agentDir, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(runtimeDir, "teardown_refused"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s surface=%s argv=%q signals=%s\n",
		time.Now().UTC().Format(time.RFC3339), surface, strings.Join(os.Args[1:], " "), observedTeardownSignals())
}

// writeTeardownGrantedArtifact is the allow-path mirror of writeTeardownRefusedArtifact (#548 P2 /
// C-5): when an agent-context scoped stop is GRANTED, it appends one forensic line to the caller's
// own <agent-dir>/.runtime/teardown_granted recording which tier (self/dispatcher/manager) granted
// the stop and the target. It shares the refusal writer's caller-dir resolution
// (teardownArtifactDir), its best-effort O_APPEND idiom (every error swallowed; af never reads
// the file), the same RFC3339-UTC stamp, and the same argv TAIL (os.Args[1:], not the full argv). It lives at the af down gate allow-path (down.go), NOT
// inside scopedStopAllowed — P5 also calls scopedStopAllowed per-target, so a write there would
// misfire on a partially-allowed multi-target command (refused as a whole).
func writeTeardownGrantedArtifact(tier, target string) {
	agentDir, ok := teardownArtifactDir()
	if !ok {
		return
	}
	runtimeDir := filepath.Join(agentDir, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(runtimeDir, "teardown_granted"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s tier=%s target=%s argv=%q signals=%s\n",
		time.Now().UTC().Format(time.RFC3339), tier, target, strings.Join(os.Args[1:], " "), observedTeardownSignals())
}

// teardownArtifactDir resolves the caller's own agent dir for the teardown breadcrumbs. The
// caller's own identity (cwd, else its own AF_ROLE) wins over the agent ancestor's, because the
// caller is that agent; the lineage only locates the dir when that chain names no agent, so an
// agent recognised by its lineage alone, from a cwd outside any factory, still leaves a record.
func teardownArtifactDir() (string, bool) {
	if wd, err := getWd(); err == nil {
		if root, err := config.FindLocalRoot(wd); err == nil {
			if name, err := resolveAgentName(wd, root); err == nil && name != "" {
				return resolveAgentDir(root, name), true
			}
		}
	}
	if l := readAgentLineage(); l.Role != "" && l.Root != "" {
		return resolveAgentDir(l.Root, l.Role), true
	}
	return "", false
}

// observedTeardownSignals renders which agent-context signals fired, for the K4 breadcrumb
// (e.g. "AF_ROLE=soldesign-engineer"). It mirrors callerAuthority's reads so the forensic
// record reflects the same decision inputs.
func observedTeardownSignals() string {
	var parts []string
	if role := os.Getenv("AF_ROLE"); role != "" {
		parts = append(parts, "AF_ROLE="+role)
	}
	if os.Getenv("TMUX") != "" {
		if name, err := newCmdTmux().CurrentSessionName(); err == nil && isAfProductionSession(name) {
			parts = append(parts, "tmux="+name)
		}
	}
	if l := readAgentLineage(); l.Role != "" {
		parts = append(parts, "lineage="+l.Role)
	}
	return strings.Join(parts, ",")
}
