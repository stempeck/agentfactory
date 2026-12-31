# ADR-021: Agent-initiated factory-wide teardown is foreclosed by an in-process authority guardrail

**Status:** Accepted
**Date:** 2026-07-14
**Updated:** 2026-07-18 (#548 — the scoped `af down <agent>` axis elevated from the
#541 binary model into three tiers; factory-wide axis unchanged)
**Amended:** 2026-12-27 (#908 — process-lineage caller signal, stops scoped to their own factory, limits restated; Proposed while OD-2a, OD-2b, OD-3, OD-8 and decision af-9fb9036c are open)

## Context

An agent runs as an autonomous Claude process inside an af-managed tmux session
(`af-<agent>`); the human operator drives the factory from a host shell. The two
share one uid and one working tree. Twice, an *agent* has torn down the whole
factory — issue #541's incident, and the earlier `make test-integration` crash
recorded at `internal/testsupport/tmuxisolation/ciguard.go:16-18`. Both were the
*accidental* class: a factory-wide `af down --all` / `af install --agents` /
`af dispatch stop` (or a raw kill) reached from inside an agent session, killing
that session, every sibling agent, and the interactive manager.

The only true capability removal — per-agent OS users — is barred as a mandatory
change by ADR-019 (no af change may require recreating an existing container) and
by the shared-state topology both trust domains read-write. Every other
process/privilege option fails on mechanism at the same uid: uid-keyed tmux
sockets, PID namespaces that don't block socket-mediated `KillSession`, a
same-uid broker that is itself killable. So a hard security boundary is not
reachable in-repo under ADR-019.

**Elevation (#548).** #541 admitted only a binary Operator/Agent split, which was
too coarse for the *scoped* question — *who may run `af down <agent>` against one
named target*, as opposed to factory-wide teardown. Two roles the factory depends
on were misclassified: a genuine dispatcher could not release the specialist it
dispatched (its provenance was borrowed from a mail-routing artifact whose lifetime
is wrong for authorization), and the interactive manager — the operator's own fleet
proxy — collapsed into the Agent class and could stop only itself. #548 elevates the
scoped axis into three tiers — **self**, **dispatcher-scoped**, and
**manager-scoped** — while the factory-wide axis (bare `af down` / `--all` /
`--reset` / `af install --agents` / `af dispatch stop`) stays **operator-only** and
byte-identical. The tiers live only inside the per-target scoped check; the
factory-wide disqualifiers are evaluated first, so a tier can never widen a
factory-wide shape.

## Decision

**Foreclose agent-initiated factory-wide teardown as a class with an in-process,
fail-closed authority guardrail — accepted deliberately as a guardrail, not a
boundary — and authorize the scoped `af down <agent>` axis by a three-tier
caller/target model.**
*(Superseded in part by the Amendment (2026-12-27) below: the classifier gains a third signal and every stop is scoped to its own factory; the claim this ADR makes is the one that replaces the former guardrail paragraph after the authorization matrix.)*

1. **Classify the caller (K3).** `callerAuthority` (`internal/cmd/authority.go:75`)
   returns `AuthorityAgent` if either signal fires: `AF_ROLE` is set, or the
   caller's own tmux session name is an af production identity (the signal that
   survives an `env -u AF_ROLE` scrub). It is fail-closed — only a no-signal
   caller resolves `AuthorityOperator`. `requireOperatorTeardown`
   (`internal/cmd/authority.go:101`) is the single gate every factory-wide
   teardown-class surface calls; it returns `nil` for an operator (byte-for-byte
   unchanged) and the K1 refusal (`internal/cmd/authority.go:25-32`) for an agent,
   appending a best-effort K4 forensic breadcrumb.

2. **Gate the command surfaces (K5/K6/K7) with a three-tier scoped carve-out (K11).**
   `runDown` (`internal/cmd/down.go`, `downSelfScoped`), `runInstallAgents`
   (`internal/cmd/install.go:699`), and `runDispatchStop`
   (`internal/cmd/dispatch.go`) refuse factory-wide shapes in agent context. The
   scoped per-target check is one fail-closed decision function,
   `scopedStopAllowed` (`internal/cmd/authority.go:165-177`), with three ordered
   tiers (any resolution error refuses):
   - **self** — the target is the caller's own session (`isSelfSession`, unchanged);
   - **dispatcher-scoped** — the target is a formula-backed specialist the caller
     dispatched (`isSpecialistTarget && callerDispatched`; predicate unchanged,
     substrate repaired — see Decision 5);
   - **manager-scoped** — the caller resolves to an **interactive**-type entry AND
     the target is an **autonomous, formula-backed** worker specialist
     (`isSpecialistTarget(target) && target.Type == "autonomous" && callerIsInteractive`).
     Keyed on the interactive type only — no `"manager"` name literal.

   The `sling --reset` running-session stop reuses the same function
   (`internal/cmd/sling.go:160-175`), so AC-3's sibling-refusal invariant holds on
   **every** surface that can stop a named target. Bare / `--all` / `--reset` / a
   non-dispatched sibling still refuse. On the allow path an agent-context scoped
   stop appends a best-effort **granted-stop** breadcrumb (ts, caller, granting
   tier, target, argv) to the caller's `.runtime/teardown_granted`
   (`writeTeardownGrantedArtifact`, `internal/cmd/authority.go:292-316`), mirroring
   the K4 refusal-breadcrumb idiom.

3. **Backstop the primitives structurally (K8/K9/K10) so a missing gate is
   non-fatal (C-1).** The `authKillGuard` decorator wraps every cmd-layer
   `KillSession` (`internal/cmd/helpers.go:67-86`); `Manager.Stop` refuses to stop
   an interactive agent from agent context (`internal/session/session.go:715`) —
   which is exactly why the manager tier targets autonomous entries only; the
   orphan-sweep `pkill` is behind the `runPkill` seam
   (`internal/cmd/down.go:269-294`). A structural scanner
   (`internal/cmd/teardown_scanner_enforce_test.go`, K13) fails the build if a
   future surface reaches a teardown primitive without a gate. The watchdog's
   untargetability is hardened from a naming convention to an interlock:
   `"watchdog"` is now a reserved name (`internal/config/config.go:75`), rejected at
   load time by `ValidateAgentName` (`:314-315`) symmetric with the `"dispatch"`
   reservation, so no roster entry can alias the `af-watchdog` control-plane session.

4. **The interactive manager is agent-class for factory-wide teardown only.** It
   runs `AF_ROLE=manager` inside `af-manager` and, for factory-wide shapes, exempting
   it would create a confused deputy — teardown typed into the manager's Claude pane
   is refused and redirected; the operator channel is a host shell (or any non-af
   context). The **manager-scoped** tier of Decision 2 is a deliberate,
   ADR-recorded extension of this classification, not a silent reversal: the manager
   may run a *scoped* `af down <worker>` against an autonomous formula-backed worker
   (dispatched or not) so the human can direct fleet teardown through the manager in
   a crisis, but factory-wide teardown remains operator-only. Scoped `--reset` rides
   the tier grant (amended post-#553): every tier already carried the identical
   stop + state-reset authority via `sling --reset`, so a down-side refusal only
   forced the sling spelling — the authorization matrix below governs both surfaces.

5. **Provenance handle separation (Decision 2, superseded).** #541 recorded
   dispatch provenance as `.runtime/formula_caller`. That file is a **mail-routing**
   artifact whose formula-scoped delete-at-completion lifecycle
   (`internal/cmd/done.go:574`) is correct for WORK_DONE mail but wrong for
   authorization, which needs session-scoped lifetime. Authorization gets its own
   datum, **`.runtime/dispatch_owner`** (`internal/cmd/sling.go:249`), written only
   on the dispatch path (never by self-instantiation — a self-slung formula must not
   mint stop-rights), surviving formula completion (that survival **is** AC-1),
   destroyed when the session stops (`finishDispatchedSession`,
   `internal/cmd/done.go:333`; `af down` stop cleanup; `resetAgentState`) and cleared
   on relaunch (`internal/cmd/up.go:235,238`). `formula_caller` is left byte-identical
   for mail. `callerDispatched` reads `dispatch_owner` first and **falls back to
   `formula_caller`** at the same resolved dir when it is absent
   (`internal/cmd/authority.go:242-247`), keeping mid-formula releases for
   specialists dispatched by a pre-upgrade binary.

6. **Boundary decisions and the resolver escape.**
   - **C-3 CONFIRMED for factory-wide shapes; scoped `--reset` narrowed post-#553** —
     bare `af down`, `--all`, no-target `--reset`, and the transitive
     install/regen/dispatch-stop paths stay refused for agents *and* the manager.
     Scoped `--reset` was initially kept operator-only, then aligned with the
     authorization matrix below: a granted tier covers `--reset` on its targets,
     exactly as `sling --reset` already did, so the down and sling surfaces share one
     authority model. The kept-worktree hint points at `af down <agent> --reset`
     again.
   - **C-4 safe reading** — boundary decision #2 preserves control-plane protection:
     the manager tier reaches only autonomous, formula-backed worker specialists. The
     manager itself and any future interactive agent (type check), the supervisor
     (`Formula == ""` — not a specialist target), and the watchdog/dispatcher
     (control-plane sessions, never agents.json entries in the scoped path) stay
     operator-only. Control-plane reach was proposed and **rejected**.
   - **T-INT-4** — `callerDispatched` gains an **enclosing-root fallback**
     (`config.FindEnclosingRoot`, `internal/cmd/authority.go:229`): on a local-root
     miss it retries the read at the target's own agent dir, so a target registered
     in its own worktree is found from any caller location. This is a fallback **read
     location**, not a resolver unification (the four resolvers stay distinct per
     commit `4ff8d457`) — recorded here as a deliberate resolver decision.

**Authorization matrix (scoped `af down <target>` / `sling --reset`).** Factory-wide
shapes are refused for every non-operator caller and are not in this table.

| Caller ↓ / Target → | Own session (self) | Own dispatched specialist | Non-dispatched autonomous worker | Control plane (manager / supervisor / watchdog / dispatcher) |
|---|---|---|---|---|
| Operator (host shell / non-af) | allow | allow | allow | allow |
| Interactive manager | allow | allow | **allow (manager tier)** | refuse |
| Dispatcher agent | allow | **allow (dispatcher tier)** | refuse | refuse |
| Non-dispatching sibling agent | allow | refuse | refuse | refuse |

**af refuses a factory-wide stop from any process that descends from an agent's session, whatever its environment, and a stop acts only on the factory it is run in. This is not a security boundary: a process of the same user can still signal others directly, detach itself from its session, or run an older af.**
The scoped tiers above are unchanged by this: every tier signal (`AF_ROLE`, cwd-derived
identity, the agents.json roster, the provenance datum) is still forgeable by a same-uid
process, so a tier guards against an *accidental* scoped stop inside the caller's own
factory; the session-ownership check of the Amendment (2026-12-27) keeps any stop, granted
or forged, from reaching another factory. *(Introduced by the Amendment (2026-12-27) below.)*

## Consequences

- The accident class — the actor that has actually caused harm — is stopped at
  the point of action for factory-wide shapes, and the fail-closed guardrail
  deploys binary-only across the existing fleet (the only ADR-019-compatible
  unconditional rollout).
- Every **operator** path (host shell, CI, `make check-regen`) and every
  **sanctioned** scoped stop — an orchestrator releasing its own dispatched worker,
  or the manager stopping an autonomous worker in a crisis — keep working
  byte-for-byte. The regen path is the sharpest deployment risk and is pinned by an
  operator-context acceptance test.
- **Owned residuals, accepted explicitly (none silently):** R1 `env -u AF_ROLE`
  outside any af pane; R2 raw `pkill`/`kill`/`tmux kill-server` at the same uid;
  R3 a loopback call to the web console's down endpoints; R4 a hermetic harness
  that scrubs env and runs outside a pane. *(Superseded in part by the Amendment (2026-12-27) below: R1 and R4 are closed for environment removal by any process that descends from an agent's session; R2 and R3 stand as rows of its limits table.)*
  **R5 (mail-driven confused deputy) —
  reopened-narrow-accepted (C-5).** The manager-scoped tier means a manager acting on
  a forged or mistaken mailed request can scope-stop a worker it was told to stop.
  Corrected blast radius: scoped multi-target enumeration can reach the whole
  **worker fleet** in one command, **never the control plane** (manager/supervisor/
  watchdog/dispatcher are unreachable in the scoped path); the state is recoverable
  via re-sling / `af up` plus the surviving worktree / bead / `hooked_formula`
  substrate — the watchdog does **not** bring a cleanly-downed session back
  (`pollAgents` skips non-running sessions, `internal/cmd/watchdog.go:481-484`, and
  monitors only `startup.json.watchdog_agents`). Mitigants: human supervision, the
  factory-wide refusals still intact, and the granted-stop audit trail
  (`.runtime/teardown_granted`) that makes an enumeration reconstructable. The
  manager-side mitigation is guidance to verify mailed teardown requests
  independently (`af agents list`), not a change to the verbatim K1 refusal text.
- **Additional owned residuals:**
  - **Tier-spoof (Gap 4).** `AF_ROLE`, the cwd-derived identity, a runtime
    `agents.json` edit, and `sling --caller` (which mints `dispatch_owner` directly,
    `internal/cmd/sling.go:240,249`) are all forgeable at the same uid, so any tier
    signal can be spoofed. Uncloseable under ADR-019/ADR-021; this is the accepted
    ceiling, not a defect. *(Superseded in part by the Amendment (2026-12-27) below: a spoofed tier still acts only inside the caller's own factory, and what remains is listed in its limits table, not an accepted ceiling.)*
  - **Stale `dispatch_owner` after abnormal session death (RS-D1).** If a dispatched
    session dies without running its stop/reset/relaunch cleanup, its `dispatch_owner`
    can briefly outlive it. The window is bounded by the mandatory relaunch-clear
    (`up.go:235,238`), stop cleanup, and `--reset`.
  - **`sling --reset` stop surface (RS-3).** Now gated by `scopedStopAllowed`, with a
    not-running carve-out (first-dispatch / redispatch-after-crash proceed) and a
    **dispatch-daemon carve-out** — the `af dispatch` daemon re-slings specialists it
    did not dispatch and is admitted by its own session identity
    (`CurrentSessionName() == DispatchSessionName()`), whose same-uid spoofability is
    Gap 4's ceiling, no worse than the tier signals.
  - **`af memory status --nag` hygiene pass (RS-3b, #515 Phase 5).** The second site to
    trust the daemon's session identity, and the reason it needs one is the same: the
    pass is operator-tier, the dispatch loop invokes it once per cycle
    (`internal/cmd/dispatch.go` `buildDispatchLoopCmd`), and the daemon classifies
    `AuthorityAgent` by signal 2, so without the carve-out the only caller it was built
    for would be refused into `.runtime/dispatch.log` forever. Scope is deliberately
    narrower than RS-3: `callerIsDispatchDaemon` (`internal/cmd/memory_nag.go`) is
    reachable from the `--nag` branch of one verb, gates a curation surface rather than
    a teardown one, adds the `$TMUX` precondition `callerAuthority` documents as
    load-bearing, and does not touch the classifier — a third `Authority` value stays
    rejected for the reason recorded above. This ADR remains the enumerated inventory of
    where this signal is trusted; a third site needs another entry here.
  - **Runtime roster edits (Gap 13).** A same-uid edit of `agents.json` between load
    and check is ungoverned by the CI type-pin. The **watchdog-aliasing half** of this
    class is **CLOSED**, not a residual: `"watchdog"` is a reserved name
    (`config.go:75`, H-2 interlock), so no roster entry can alias the control-plane
    session. *Upgrade note:* because `ValidateAgentName` runs on every `LoadAgentConfig`,
    a pre-existing `agents.json` entry literally named `watchdog` now fails to load —
    every `af` command errors until it is renamed; none is expected to exist (the
    reservation closes exactly that latent alias).
  - **R6 (a future ungated surface)** is **not** accepted — it is closed structurally
    by K8/K9/K10 + the K13 scanner.

  See `.designs/541/design-doc.md` (Same-User Capability Boundary Decision, R1–R6
  table) and `.designs/548/design-doc.md` (tier model, corrected R5 blast radius) —
  the guardrail must not be documented as closing R1–R5. *(Superseded in part by the Amendment (2026-12-27) below: R1 and R4 are closed for environment removal; R2, R3 and R5 stay open.)*
- Because the guardrail is in-process at the same uid, it can be circumvented by a
  determined same-user process; that is the accepted ceiling, not a defect. *(Superseded in part by the Amendment (2026-12-27) below: what a same-user process can still do is the limits table there.)*

## Alternatives considered

- **Store-altitude provenance** (dispatch provenance as a durable issuestore record
  instead of a `.runtime` datum). Rejected: the formula-instance epic is *closed* at
  completion (`done.go`), so lifetime must be redefined regardless, and it would put a
  new authorization-time dependency on the Python MCP server (client/start timeouts)
  inside a refusal path that is zero-op today. The session-scoped file datum plus the
  enclosing-root fallback read buys the same root-invariance without that coupling.
- **A capability/authority enum** (a third `Authority` value). Rejected: existing
  `== AuthorityAgent` consumers would fail *open* if a new value slipped past them;
  the tiers live in the decision function and this ADR, not in the `Authority` type.

## Amendment (2026-12-27): A third caller signal, stops scoped to their own factory, and the limits restated

**Status:** Proposed. The wording follows the defaults of OD-1 to OD-8 recorded below.
OD-1 and OD-4 to OD-7 are answered with their defaults; OD-2a, OD-2b, OD-3, OD-8 and the
backgrounded-command route (decision af-9fb9036c) are open, and an answer that differs from
its default changes the text that answer names. The Decision above stands: this amendment
adds a signal to the classifier, narrows what a stop reaches, and replaces the normative
paragraph after the authorization matrix.

On 2026-12-26 a script an agent ran removed both environment signals, the classifier
answered operator, and the factory-wide stop reached every factory on the machine (#908;
design `.designs/908/design-doc.md`, cited as text: the OSS repository does not carry
`.designs/`).

**What changed.**

1. **A third caller signal.** `callerAuthority` (`internal/cmd/authority.go:75`) also answers `AuthorityAgent` when
   any ancestor of the calling process was launched with `AF_ROLE` in its environment, read
   from `/proc` (`internal/cmd/agent_lineage_linux.go:23`). Signals only add up to agent; none subtracts. An
   ancestor whose environment cannot be read is skipped; without `/proc` the signal is absent
   and the two environment signals still apply. No `Authority` value is added (see
   Alternatives). This reverses `.designs/541/design-doc.md:292` ("optional /proc ancestry
   OFF in v1"; cited as text: the OSS repository does not carry `.designs/`).
2. **The lineage reader is a signal inside `callerAuthority`, not a new site that trusts a session name.**
   The RS-3/RS-3b inventory is unchanged, and its "a third site needs another entry here"
   does not apply. The ownership check below trusts a different datum, the factory root each
   af session records in its tmux session environment, and is recorded here.
3. **Session ownership.** Every kill or respawn addressed by session name (`Manager.Stop`,
   the zombie kill in `Manager.Start`, the watchdog and dispatcher kills, the by-name
   respawns, `af done`'s self-terminate; `internal/cmd/helpers.go:627`,
   `internal/session/ownership.go:25`) first compares the session's recorded factory root with the
   caller's: the same root proceeds; another factory's session is refused, left running and
   named; no recorded root with an agent role is refused; no recorded root without one
   proceeds with a printed note. It applies to every caller, the operator included, and
   never consults the classifier.
4. **A factory-scoped process sweep.** `af down --all` signals only Claude launch processes
   whose launch environment records the caller's factory root (`internal/cmd/orphan_sweep.go:79`). `pkill` and
   the `runPkill` seam (Decision 3 and Corpus links above) are gone; PIDs are signalled
   through the `signalProcess` seam. Without `/proc` the sweep is skipped with a message and
   never falls back to an unscoped kill. This supersedes "Keep (WHO-not-WHAT)" in
   `.designs/541/design-doc.md:301` (cited as text: the OSS repository does not carry
   `.designs/`).
5. **A refusal exits 3** (`internal/cmd/root.go:32`), departing from
   `.designs/541/design-doc.md:296` ("no consumer exists for a dedicated code"; cited as
   text: the OSS repository does not carry `.designs/`): `agent-gen-all.sh` run from an
   agent session reports the refused stop, keeps regenerating and skips the rebuild of af.
6. **The console's launch guard** (`web/internal/rendezvous/agentsession.go:50`) reads the same lineage signal.
   Its stop endpoints are unchanged (R3).
7. Every stop appends one line to `.runtime/teardown.log`
   naming the caller, what was stopped and what was left alone.

**Residuals R1-R5.** R1 (`env -u AF_ROLE` outside any af pane) and R4 (a hermetic harness
that scrubs env and runs outside a pane) are closed for environment removal by any process
that descends from an agent's session; a detached command is not (limits table). R2 and R3
are unchanged and are rows of the limits table. R5 (mail-driven confused deputy) stays open:
the manager tier and its mitigations are untouched. Tier-spoof (Gap 4) stays a residual for
scoped stops inside the caller's own factory; the ownership check keeps it there.

**The normative sentence.** The paragraph after the authorization matrix that limited the
claim to accidental invocation and banned the word "prevents" is replaced by Decisions row
10 of the design:

af refuses a factory-wide stop from any process that descends from an agent's session, whatever its environment, and a stop acts only on the factory it is run in. This is not a security boundary: a process of the same user can still signal others directly, detach itself from its session, or run an older af.

**Limits.** What a same-user process can still do. Each row needs an OS boundary between
agents and the operator, which one shared user with passwordless sudo rules out for an
existing container (ADR-019), or a change to what an old binary can find.

| Limit | What remains possible | Why it is not closed here | Decision |
|---|---|---|---|
| Detached command | An agent that detaches a command from its session (`setsid -f` or a double fork), removes its environment and runs the stop in the factory's own folder is taken for the operator. In any other folder the stop no longer reaches this factory. | Closing it needs separate OS users for agents (a new container only) or a signal with false positives for operators (working directory). | OD-1 |
| Backgrounded command | An agent that runs a command in the background (a trailing `&` whose shell exits before the command does), removes its environment and runs the stop in the factory's own folder is taken for the operator. In any other folder the stop no longer reaches this factory. | Open: the operator has not decided whether this route is closed or stated as a limit. | af-9fb9036c (open) |
| Older af binary | An af built before this change still stops same-named tmux sessions on any tmux server it can see. Launch line unchanged: the process sweep of an older af still matches every Claude session af launches. | Only a tmux server per factory hides sessions from an older binary. | OD-2a, OD-2b, OD-3 |
| Raw signals and sudo | `kill`, `pkill`, `tmux kill-server` or `kill-session` run directly, with or without the agent user's passwordless `sudo` (`.designs/908/codebase-snapshot.md:21`, fact 11; cited as text: the OSS repository does not carry `.designs/`). This is R2. | af cannot stop one process of a user from signalling another. | — |
| Commands the tmux server runs | A command started through the tmux server (`tmux run-shell`, a new window) is a child of the server, not of the agent, and carries no agent signal (snapshot M-6). | Same as a raw tmux command. | — |
| Console stop endpoint | Any same-user process can call the web console's loopback stop endpoint, or its generate endpoint (`POST /api/factory/generate`), which runs `af install --agents` from the console's own process, outside any agent's process tree. This is R3 (ADR-006). | Removing it refuses an operator action; authenticating it needs a secret the agent user cannot read. | OD-5 |
| Non-Linux hosts | Without `/proc` the lineage signal is absent (the two environment signals remain) and `af down --all` skips the process sweep with a message. | No reader is measured on another OS; native macOS factories are assumed not to exist. | OD-4 |
| Record rewritten by a same-user process | A same-user process can rewrite a session's recorded factory (`tmux set-environment`) or a process's memory (`ptrace`), so the ownership check reads what it was told. | It takes a deliberate raw command, not removing variables or running af; this is the raw-primitive class tracked in this repository's issue #720. | none (design-doc.md Risk Registry) |
| quickstart.sh shared-name stops | `quickstart.sh:734` (`tmux kill-session -t =litellm`) and `:781` (`tmux kill-session -t telemetry`) stop by a name every factory on the machine shares; those sessions record no factory root. | Outside the key results (neither is the manager, supervisor, watchdog, dispatcher or an agent). Open for the operator: if `litellm` and `telemetry` are meant to be one per machine this row is by design; if one per factory it is a defect to file. | operator (open) |

**Operator decisions.** The defaults this text follows; the operator's answers replace
`pending` and move this amendment to Accepted.

| OD | Question | Default taken | Operator answer |
|---|---|---|---|
| OD-1 | A detached (`setsid -f`, double fork), scrubbed command run in the real factory folder is a stated limit | Yes | default (af-984a37d7) |
| OD-2a | Launch Claude with a command line no earlier af's sweep matches | Yes, if one interactive launch behaves the same | pending (af-26c13c81) |
| OD-2b | Commission a separate design for a tmux server per factory | Not now | pending (af-8446131d) |
| OD-3 | "Installed af" in KR-1 is the merged build, run after the operator installs it | Yes | pending (af-af9572dd) |
| OD-4 | Factories run natively on macOS | Assumed no | default (af-84b85171) |
| OD-5 | The console's loopback stop endpoint stays the limit R3 records | Yes | default (af-855620a0) |
| OD-6 | `af install --agents` and `af plugin install` stay refused for agents; an agent regenerates a throwaway factory with `agent-gen-all.sh` | Yes | default (af-9fdba44f) |
| OD-7 | `af dispatch stop` outside a factory folder fails with "not in an agentfactory workspace" | Yes | default (af-5dd6c4c6) |
| OD-8 | Every stop appends one line to `.runtime/teardown.log` | Yes | pending (af-a4cc681a) |

## Corpus links

- ADR-006 — loopback console trust ceiling (same machine = same user); governs R3
- ADR-009 — package-var seams for shell-outs (the K10 `runPkill` idiom)
- ADR-019 — no container recreation; bars per-agent-uid as a mandatory change
- `internal/cmd/authority.go:25-32` — K1 refusal message (normative body)
- `internal/cmd/authority.go:75,101` — K3 classifier + single factory-wide teardown gate
- `internal/cmd/authority.go:165-177` — `scopedStopAllowed` three-tier decision function
- `internal/cmd/authority.go:229,242-247` — enclosing-root fallback (T-INT-4) + `formula_caller` compat read
- `internal/cmd/authority.go:292-316` — `writeTeardownGrantedArtifact` (granted-stop audit)
- `internal/cmd/down.go` — K5 `runDown` gate + K11 carve-out; K10 `runPkill` seam (:269-294)
- `internal/cmd/sling.go:160-175,249` — `sling --reset` gate + `dispatch_owner` write
- `internal/cmd/sling.go:194-197` — RS-3 dispatch-daemon carve-out (the shape RS-3b copies)
- `internal/cmd/memory_nag.go` — `callerIsDispatchDaemon`, the RS-3b carve-out; gated at `internal/cmd/memory.go` `runMemoryStatus`
- `internal/cmd/done.go:333,574` — `dispatch_owner` session-end delete; `formula_caller` completion delete (unchanged)
- `internal/cmd/up.go:235,238` — relaunch-clear of `dispatch_owner`
- `internal/cmd/watchdog.go:481-484` — `pollAgents` skips non-running sessions (R5 basis)
- `internal/config/config.go:75,314-315` — `"watchdog"` reserved-name interlock (H-2)
- `internal/cmd/install.go:699` — K6 `af install --agents` refusal
- `internal/cmd/dispatch.go` — K7 `af dispatch stop` refusal
- `internal/cmd/helpers.go:67-86` — K8 `authKillGuard` KillSession decorator
- `internal/session/session.go:715` — K9 `Manager.Stop` interlock
- `internal/cmd/teardown_scanner_enforce_test.go` — K13 structural scanner
- `.designs/541/design-doc.md` — Same-User Capability Boundary Decision; R1–R6 residuals
- `.designs/548/design-doc.md` — scoped-stop tier model; corrected R5 blast radius
- `internal/cmd/authority.go:75` — `callerAuthority`, third signal: an ancestor launched with `AF_ROLE` (Amendment 2026-12-27)
- `internal/cmd/agent_lineage.go:12`, `internal/cmd/agent_lineage_linux.go:23`, `internal/cmd/agent_lineage_other.go:5` — the lineage reader seam, its `/proc` walk, and the `!linux` stub that reports no ancestor
- `internal/cmd/helpers.go:627`, `internal/session/ownership.go:25` — session-ownership check (`checkSessionOwner`, `CheckOwner`); `Manager.Stop` and the zombie kill in `Manager.Start` call it at `internal/session/session.go:866,504`
- `internal/cmd/orphan_sweep.go:79,34` — the factory-scoped sweep `killOrphanedClaudeProcesses` and the `signalProcess` seam; called from `runDown`
- `internal/cmd/root.go:30,32` — `teardownRefusedExitCode` and `Execute`: a refusal exits 3
- `agent-gen-all.sh:57-64,269` — the refused stop is reported and the rebuild of af is skipped
- `web/internal/rendezvous/agentsession.go:50` — `InsideAgentSession`, the console launch guard, reads the lineage signal
- `internal/cmd/teardown_record.go:28` — `writeTeardownRecord`, one `.runtime/teardown.log` line per stop
- `quickstart.sh:734,781` — the shared-name `litellm` and `telemetry` stops (limits table)
