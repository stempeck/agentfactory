# Architecture Decision Records

Nygard-format ADRs for the architecturally load-bearing decisions
visible in the codebase. Each ADR states the Context, Decision,
Consequences, and links back to the corpus (`idioms.md`,
`invariants.md`, `history.md`, subsystem docs) where the rationale is
anchored to file:line or commit SHA.

**Status codes:** `Accepted` (live in code), `Superseded`
(decision changed), `Deprecated` (left for history).

---

## Index

| # | Title | Status | Primary anchor |
|---|-------|--------|----------------|
| [001](ADR-001-mcp-over-sqlite.md) | MCP server over direct SQLite library for the issue store | Accepted | `history.md#theme-1`, `f174c5e` |
| [002](ADR-002-includeallagents-idiom.md) | `IncludeAllAgents: true` opt-out idiom over adapter-seam bypass | Accepted | `idioms.md#1`, commit `63307bb` (deleted counter-design) |
| [003](ADR-003-no-identity-overrides.md) | No user-facing identity override flags | Accepted | `invariants.md#INV-2`, `trust-boundaries.md` |
| [004](ADR-004-library-env-hermeticity.md) | Library layer reads no env vars | Accepted | `invariants.md#INV-3`, commit `d020a5e` |
| [005](ADR-005-runtime-precondition-over-types.md) | Runtime precondition, not type-level interlock, for session ↔ worktree | Accepted | `history.md` R-ENF-1, commit `b78e24f` |
| [006](ADR-006-loopback-no-auth.md) | Python MCP server binds loopback only, no auth | Accepted | `invariants.md#INV-4`, `subsystems/py-issuestore.md` |
| [007](ADR-007-hooks-never-block.md) | Hooks never block; enforcement via mail to agent inbox; no escalation into a void | Accepted | `subsystems/hooks.md`, `seams.md#9` |
| [008](ADR-008-embed-with-drift-test.md) | `go:embed` source-of-truth with mechanical drift test | Accepted | `invariants.md#INV-8`, commit `871e9f9` |
| [009](ADR-009-package-var-seams.md) | Package-var seams for test swapping of binary-dependent callouts | Accepted | `idioms.md#9`, commits `c93f9ef`, `c3cf1f1` |
| [010](ADR-010-endpoint-file-rendezvous.md) | MCP endpoint rendezvous via file under `.runtime/` | Accepted | `seams.md#2`, commit `ef0411c` |
| [011](ADR-011-status-istermial-gate.md) | 6-value `Status` enum with `IsTerminal()` as the single gate | Accepted | `invariants.md#INV-5`, D11/C-1 |
| [012](ADR-012-python-preflight.md) | Python 3.12 enforced before any filesystem mutation | Accepted | Constraint C-16, commit `c93f9ef` |
| [013](ADR-013-minimal-go-mod-dependencies.md) | Minimal direct-dependency policy for `go.mod` | Accepted | Precedent `bab1271`, `fc4f703`; grandfathered set at HEAD `f0c481d` |
| [014](ADR-014-no-interactive-prompting.md) | No interactive prompting in agent-runtime code paths | Accepted | Near-miss: `internal/cmd/sling.go:389-401` (#126 staged); permitted shape: `internal/cmd/prime.go:232-253` |
| [015](ADR-015-formula-three-location-lifecycle.md) | Three-location formula lifecycle with ordered sync | Accepted | Extends ADR-008; `discover.go:18-42`, `install.go:22-23`, issue #139 |
| [016](ADR-016-no-skill-provenance-in-formulas.md) | No skill provenance annotations in formulas | Accepted | `formula-create/skillmd-mode.md:79,137`; 60 annotations across 8 formulas |
| [017](ADR-017-no-customer-repo-mutations.md) | af infrastructure commands must not delete customer data; integration external writes are listed, never deleted | Accepted | `internal/cmd/formula.go:102-108`; designs 170/173 incident history |
| [018](ADR-018-tests-never-disturb-running-factory.md) | Tests must never disturb a running factory | Accepted | `internal/session/names.go:7-12`; issues #309/#316/#317 |
| [019](ADR-019-no-container-recreation.md) | af changes must never require recreating or destroying an existing factory container | Accepted | `quickdocker.sh:325-337,486-493`; `.designs/425` Rev-2; issue #428 |
| [020](ADR-020-explicit-agent-installation.md) | Agent installation is explicit and customer-owned | Accepted | `internal/cmd/install.go:161`; `todos/stempeck_publish_oss.sh:273-280` |
| [022](ADR-022-memory-vault-holds-durable-cross-task-learnings.md) | Memory vault holds durable cross-task learnings; ephemeral per-task/handoff state stays in mail and checkpoints | Accepted | `internal/memory/note.go:15-24`; `.designs/515/design-doc.md:16,19,66` |
| [023](ADR-023-sessionstart-context-surface.md) | SessionStart context is three independent writers, one hook entry each; identity is delivered by every carrier except that hook | Accepted | `internal/claude/config/settings-autonomous.json:49-67`; `internal/cmd/prime.go:287`; `internal/cmd/identity_parity_test.go:67`; `.designs/675/design-doc.md:126,172` |
| [024](ADR-024-gateway-shims-and-litellm-pin-gate.md) | Gateway protocol shims are af-owned LiteLLM callbacks; the LiteLLM pin moves only on a session-shaped probe | Proposed | `quickstart.sh:993,1061,1390`; `internal/cmd/config_models.go:937`; pre-decision state `4eb42139` |
| [025](ADR-025-plugin-repositories-trust-boundary.md) | Plugin repositories are acquired inert outside the consumed store; plugins.json is a load-bearing provenance manifest whose readers fail closed | Proposed | `internal/config/plugins.go`; `internal/cmd/plugin.go`; `agent-gen-all.sh`; `.designs/538/design-doc.md`; PR #539 |
| [026](ADR-026-most-secure-way-to-run-an-agent.md) | agentfactory will be the de facto standard for running agents securely; its security is improved continuously and never weakened | Accepted | `internal/cmd/authority.go:101`; `internal/cmd/install_formulas/fable-secure.formula.toml:69` at `5dbd77f` |
| [027](ADR-027-bootstrap-convergence-contract.md) | Every bootstrap run converges each installed component to its pin, and a required component that does not converge fails the run | Proposed | `quickstart.sh:252` (`_converge`), `:57` (`CONVERGE_FAILURES`), `:3657` (`_converge_report`); `.github/advisory-audit.sh:515`; `.github/workflows/test.yml` (`advisory-decay` job) |
| [028](ADR-028-starter-configs-derive-from-source-clone.md) | Starter configs derive from the bootstrapping source clone; af ships no copy of them | Proposed | Extends ADR-020; `internal/cmd/seed_configs.go`; issue #654, PR #655 |
| [029](ADR-029-prediction-and-observation-the-record-is-memory-not-an-authority.md) | Prediction and observation; the record is memory, not an authority | Proposed | `internal/config/models.go`, `internal/cmd/window_facts.go`, `internal/cmd/window_gate.go`, `internal/cmd/window_detector.go`, `internal/memory/pinned.go`, `internal/cmd/memory_injected.go` |
| [030](ADR-030-pins-move-to-the-lowest-advisory-free-version-and-hold-while-they-meet-the-bar.md) | A pin moves to the lowest compatible version with no known advisories, and holds while no advisory can affect agentfactory; a standalone tool moves to its newest release with no known advisory; a pin never moves below the version it already holds; an agent harness also moves when its newest clean release adds models | Accepted | Extends ADR-026 and ADR-027; written against `411c5577` |
| [031](ADR-031-remoteonly-guard.md) | While remote-only delivery is on, a PreToolUse guard refuses a tool call that would open a new pull request, and nothing else; it fails open with a record | Accepted | Amends ADR-007; `internal/cmd/remoteonly_guard.go`, `internal/cmd/containment.go`, `internal/cmd/remoteonly_classify.go` |
| [033](ADR-033-pr-reply-settles-by-reference.md) | A pull-request reply settles a review decision by reference; only the doors answer | Proposed | Extends ADR-026; amends ADR-007 (the reply-signature guard); `internal/cmd/decision_settle.go`, `internal/decision/fold.go`, `internal/cmd/reply_signature_guard.go` |

---

## How ADRs are updated

- An ADR is **Accepted** when the decision is reflected in code and
  cited by at least one corpus file.
- An ADR is **Superseded** when a later commit reverses the decision;
  the superseding ADR is linked from both directions.
- Never delete an ADR. If a decision is reversed, add a successor —
  deletion loses the history of what was tried (see commit `63307bb`
  for the project's rationale about preserving rejected designs visibly).
