# Cycle af-d58272f2 — Audit

Assignment (bead af-d58272f2): "https://github.com/stempeck/agentfactory/pull/165". This is a full cycle:
audit, story, Tier A, Tier B drafts and publish support. The subject is the work merged in PR #165
(resolves #164), merged 2026-12-31T21:24:20Z as `50565df2`.

Identity: `gh api user -q .login` → `stempeck`, which matches the runbook's Operator section. Repo:
`stempeck/agentfactory`. Runbook `Runbook-Decision: APPROVED`, `Privacy-Decision: COMMITTED`, and
`git check-ignore --no-index` on `.marketing/approach.md` is clean.

## Snapshot (live, 2026-12-31)

- Description: "Multi-agent orchestration CLI for Claude Code — declarative TOML workflows, autonomous
  agents, context-compression recovery, inter-agent mail." This is unchanged from last cycle.
- Topics: 18. They are agentic, agentic-ai, agentic-coding, agentic-workflow, claude, claude-code,
  claude-skills, enterprise, agentfactory, ai-agents, agent-framework, anthropic, autonomous-agents, cli,
  golang, llm-orchestration, multi-agent-systems and workflow-automation. All four runbook primary
  discovery topics (claude-code, ai-agents, multi-agent-systems, agentic-ai) are present, unchanged.
- Latest release: **v0.8.0**, published 2026-12-27T17:28:48Z (tag → `772c2862`). No release contains #165.
- Homepage: https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
  (the cycle af-2c7791e3 article). It passes the runbook `### homepage-allowlist` prefix
  `https://medium.com`.
- Pinned repositories (`stempeck`): agentfactory and stempeck, unchanged.
- Main CI: the `test` workflow on `50565df2` (push, the #165 merge) is green. The scheduled runs on
  2026-12-30 and 12-31 on `563fde1c` are green too.
- `make test` on `50565df2` exits 0 with 24 packages ok and no failures (Step 5).
- This factory: `af decision list --json` gives `state: ok`, `open: 0`, `decided: 5` (3 acknowledged,
  2 withdrawn). None of them is `settled`, so no PR-reply settlement is on record yet.
  `.agentfactory/agents.json` has no `singularity` entry because this factory has not run
  `af install --agents` since #165. `.runtime/teardown.log` holds 4 real lines from 2026-12-31: an
  operator `af down --reset` that stopped `af-marketing-cycle, af-supervisor, af-manager, af-watchdog,
  af-dispatch`, and two operator `af sling --reset` lines for this cycle's own dispatch.

## Development since the last cycle

`git log v0.8.0..origin/main --oneline`:

- `563fde1c` (#163): marketing close-out state for cycle af-2c7791e3 (ledger, report, verification
  record). It is not a product change.
- `50565df2` (#165, resolves #164): 292 files, +31,659 / −1,775. Its PR body ("What you get") is the
  feature list below. #165 did **not** touch `README.md`, `CHANGELOG.md` or `docs/*.md`. It updated
  USING_AGENTFACTORY.md, USING_LITELLM.md, USING_TELEMETRY.md, USING_ADVISORYLOOPS.md,
  USING_RECOVERY.md and ADRs 007/018/021/027/028/030/031, and added ADR-033.

## NEW (untold features — none of these has a ledger row)

All of #165 is untold. Nothing from it is in the README, the CHANGELOG or any release.

1. **singularity: an agent that improves your repository on its own, one proven pull request at a
   time** (the headline of #165).
   - A new formula `singularity` (`internal/cmd/install_formulas/singularity.formula.toml`, 848 lines),
     role template `internal/templates/roles/singularity.md.tmpl`, and a new skill `singularity`
     (`internal/cmd/install_skills/singularity/SKILL.md` + `scripts/singularity.py`, 1,894 lines).
   - Every other agent works on what you hand it, while singularity finds the work itself. Each cycle
     it registers one claim that is false today and a probe that fails today for a predicted reason
     (`claim`). A ruler script it does not own measures the committed change in clean clones: the probe
     fails three of three on the old version and passes three of three on the new one, and every green
     check stays green (`measure`). Three fresh sub-agents judge old against new without being told
     which is new; two of three must choose it and none may find a blocker (`blind`, `vote`, `settle`).
   - A kept version goes out as one issue and one pull request, cut from the default branch. The
     dispatcher runs fable-review and fable-increment on it, and the next cycle waits for that review,
     never for the operator.
   - The operator's answer is the score: a merge with nothing said scores 10, and findings, change
     requests, questions and closes cost points (SKILL.md "The scoreboard"). Ambition rises after five
     answers averaging 9 or more and asks for a less obvious idea, never a bigger change. After ten
     decided pull requests it may change one of its own steps, and it is told to go back if the next ten
     are worse by more than luck explains.
   - It never comments on, labels, merges or closes its own pull requests.
   - Run: `af up singularity` (cycle after cycle), `af sling --agent singularity "<what matters now>"`
     (one cycle), or a `crons` entry in `dispatch.json`. Needs `gh`, Python 3 and a
     `pr-review-increment-workflow` dispatch workflow + label.
   - **Real output available now:** `singularity.py prove` against a throwaway repo, run this cycle
     inside the agent's git-ignored dir, printed 92 `ok` lines and
     "92 of 92 known cases judged correctly. Ruler d1d03b9ffb43." in 42.6 s, with no model calls. Cases
     include "a probe that already passes is refused", "a candidate that empties a script behind a check
     is rejected", "an edited ledger is refused" and "a change that made it clearly worse is taken back".
     The copy inside this checkout refused to run: "refused: this copy of the ruler is inside the work
     being judged".
   - **No real cycle is on record:** this repo has no `pr-review-increment-workflow` label, no issue or
     PR from singularity, and this factory has not generated the agent.
2. **Agents can no longer stop your factory, and every stop stays in its own factory.** Any process
   that descends from an agent's session is recognised as an agent, so a factory-wide stop from inside
   one is refused (`af down --help`: "Factory-wide teardown is an operator action … A stop acts only on
   the sessions of the factory it is run in"). A same-named session of another factory is left running.
   A refused stop exits 3, and `agent-gen-all.sh:59` reads it. Every stop appends a line to
   `.runtime/teardown.log` (`internal/cmd/teardown_record.go:36`). The web console's launch guard
   declines inside an agent's lineage. `make verify-teardown` proves it against decoy factories, and CI
   runs it. ADR-021 calls it a guardrail, not a security boundary.
3. **Answer a code-review question once, on the pull request.** A reply to a review thread settles the
   question by reference. The Decisions page shows "Settled on the pull request" with the reply and its
   link (`web/internal/web/static/app.js:3765`, `:3985`). A settlement never pretends to be the
   operator's answer: a Decisions-page or chat answer outranks it, and `af decision reopen` undoes it.
   Agents sign every PR comment `[agent: <role>]`, and the containment hook refuses an unsigned
   review-thread reply (`internal/cmd/reply_signature_guard.go:19`, `:31`). `af decision track` links a
   decision to its review comment. ADR-033 was added.
4. **Login shells and Bash calls no longer pay for a LiteLLM import.** The gateway and telemetry relaunch
   scripts check whether the service runs first, and exit. Before, a sub-agent fan-out could hold a
   container at its CPU and memory limits. `af install --agents` rewrites both scripts.
   `af gateway auth status --json` reports the launch record again, and `af up` and the watchdog wait at
   most 120 s for a gateway relaunch.
5. **A new factory dispatches at once.** `af install --agents` writes the project's GitHub repository
   (from `origin`) into `dispatch.json` `repos`, so the first `af up` starts the dispatcher
   (USING_AGENTFACTORY.md:197). `af up` says why it skips the dispatcher, and warns when it would start
   before its agents exist.
6. **Test runs leave no tmux servers behind.** Before, about 408 servers were left per passing
   `internal/cmd` run.
7. **Signals you can believe.** `recovering` ends when the recovery stops counting; fable-implement's
   GATE 6 follows the test runner's exit status; `af prime`'s pre-flight lists only real missing commands.
8. **A shorter CI integration job:** nine stub-only test files run once, in the unit job.
9. **Codex 0.180.0 and current gateway models:** `gpt-6.2-sol`, `gpt-6.2-astra`, `gpt-6.3-astra`; the
   advisory audit reports `models-behind` (ADR-030 amended); every `claude-*` alias routes to the newest
   model of its size family; the shipped `codex-subscription` profile moves to them.
10. **fable-secure keeps its findings at the factory root and out of git.**
11. **Formula refinements:** fable-increment, fable-review, rapid-soldesign-engineer, design-v7,
    mergepatrol, rapid-soldesign-plan.

Carried untold (from the ledger's backlog): the dogfooding story told head-on; "the daily audit caught
it, the pins moved"; the `af remoteonly` social piece (draft on `main`, unpublished); the issue-to-merge
chain run for real; mergepatrol conflict resolution on record; agents run on the context window they
really get (#135); the durable memory vault; a `fable-secure` reference scanner (#128).

## Claim-verification pass (README + docs/)

Map used: the runbook `## Claim Verification Map`. Commands and flags were checked with `--help` on an
`af` built from this tree (`go build ./cmd/af`, HEAD `50565df2`; the installed `af` is
`v0.8.0-2-g50565df`, the same commit). Formulas were counted in `internal/cmd/install_formulas/` and
skills in `internal/cmd/install_skills/`. Agent roles were checked in `internal/templates/roles/`,
`internal/cmd/seed_configs.go` and `.agentfactory/startup.json`. The map covered every claim type
found, so it is not extended.

| Claim (file:line) | Verdict | Evidence |
|---|---|---|
| README:343 "Twenty-eight formulas" + table | **STALE** | `ls internal/cmd/install_formulas/*.formula.toml \| wc -l` → **29**; `singularity` is in no table row |
| README:356 "Thirteen skills" + 13 rows | **STALE** | `ls -d internal/cmd/install_skills/*/` → **14**; `/singularity` has no row |
| README:145–146 "list the repository in `repos` of only one factory's `.agentfactory/dispatch.json`" | **STALE** | since #165 every install fills `repos` from `origin` (`internal/cmd/install.go:64–65`; USING_AGENTFACTORY.md:197), so each factory's `af up` starts a dispatcher; the fix is USING_AGENTFACTORY.md:843 (`start_dispatch = false` in every other factory) |
| README:186 `af up` "start the agents in .agentfactory/startup.json (the manager and the supervisor) and the watchdog" | **STALE** (incomplete) | `internal/cmd/up.go:512` starts the dispatcher when configured; the seeded `startup.json` has `"start_dispatch": true` and `repos` is now filled at install, so a new factory's first `af up` also starts the dispatcher |
| README:506 `af down [agents...] [--all]` "factory-wide teardown is operator-only" | VERIFIED | `af down --help`: "AUTHORITY: Factory-wide teardown is an operator action"; `--all` "Also kill orphaned Claude agent processes" |
| README:505–567 every other Command Reference verb and flag | VERIFIED | `af <cmd> --help` for each: up, down `--all`, attach, install `--init`/`--agents`/`--no-telemetry`/`--no-build`/`--litellm`, remoteonly on/off/status, mail send/inbox/read/reply `-m`, decision list `--json`, sling `--agent`/`--formula`/`--var`, formula agent-gen, prime, done, telemetry on/off/status/report/usage/band/compare/rebuild (+ report `--agent/--instance/--model/--step/--since/--until/--json`, usage/band/compare `--json`), tokenomics on/off/status, improvement on/off `--agent`, config models show/set, config fingerprint `--json`, recovery reset, memory add/list/show/status, statusline on/off/status/render, fidelity on/off/status `--agent`, plugin list/install/verify `--all`/check/remove, gateway auth import `--from` / status `--json` |
| README:141–142 `quickdocker.sh --name`, also `--shell`, `--web`, `--codex-auth` | VERIFIED | `quickdocker.sh:12` usage line |
| README:102 Go 1.24+ | VERIFIED | `go.mod` `go 1.24.2` |
| README:186 `af up` starts the manager and the supervisor | VERIFIED | `.agentfactory/startup.json` `agents: ["manager","supervisor"]` |
| README:257–279 Decisions section | VERIFIED but incomplete | still true; it does not say a PR reply settles a review question (#165). This is a NEW item, not a stale claim |
| README:397 `.runtime/webui_server.json` rendezvous | VERIFIED | `web/internal/rendezvous/rendezvous.go:2`, `:144` |
| docs/agent-lifecycle.md commands (`af agents list --json`, `af attach`, `af up --model`, `af sling --reset`, `af prime --hook`, `af mail check --inject`, `af memory check --inject`, `af compact-handoff`, `af formula show`, `af statusline status`, `af recovery reset`, `af dispatch`) | VERIFIED | `--help` for each |
| docs/agent-lifecycle.md:111 `af down --all # stop everything` | **STALE** (imprecise since #165) | `af down --help`: "A stop acts only on the sessions of the factory it is run in"; `--all` adds orphaned agent processes. A same-named session of another factory is now left running (#165) |
| docs/formulas.md, docs/recovery-model.md commands | VERIFIED | same `--help` pass; neither page states a formula or skill count |
| CHANGELOG.md | **STALE** (missing) | no entry for #165; the top section is `## v0.8.0 — 2026-12-27` |

## STALE (each with its fix)

1. **README:343.** "Twenty-eight formulas" → "Twenty-nine formulas", and add `singularity` to the
   formula table. It belongs in its own family row (for example "Self-improvement"), because it is the
   one agent that finds its own work.
2. **README:356.** "Thirteen skills" → "Fourteen skills", and add a `/singularity` row ("Decide whether a
   change is really better: a probe that fails today, clean-clone measurement, blind judges").
3. **README:145–146.** Replace "so list the repository in `repos` of only one factory's
   `.agentfactory/dispatch.json`" with: each one's install lists the repository in `repos`, so let only
   one of them dispatch, and in every other factory, before `af up`, run
   `jq '.start_dispatch = false' .agentfactory/startup.json | af config startup set`
   (USING_AGENTFACTORY.md:843, verbatim command).
4. **README:186.** Comment → "start the agents in .agentfactory/startup.json (the manager and the
   supervisor), the watchdog and the dispatcher", with one line saying `repos` is filled from `origin` at
   install, so a new factory dispatches at once once the labels exist.
5. **docs/agent-lifecycle.md:111.** `af down --all # stop everything` → "stop every agent of this
   factory, and orphaned agent processes".
6. **CHANGELOG.md.** Add a `## Unreleased` section for #165, renamed to the release heading if a release
   is cut at deliver.

Additions (NEW, not stale) for the Tier A refresh, subject to the GATE-2 story choice: a README section
for singularity; one sentence in the Decisions section that a PR reply settles a review question;
`af down` stop scoping and `.runtime/teardown.log` in Agent lifecycle.

## STORY-WORTHY (for Phase 2)

1. **singularity: the agent that finds its own work and sends only what is proven better** (#165
   headline). Pain: high. Every other agent needs to be handed work, and an unproven AI pull request
   costs review time. singularity proves before it builds, is judged blind, and is scored by the
   operator's merge. Demonstrable: `singularity.py prove` is real, runs in under a minute with no model
   calls, and ends "92 of 92 known cases judged correctly". `status` and `loop` are runnable once the
   agent is generated. Fit: autonomous agents, Claude Code, multi-agent orchestration, plus
   "self-improving agents". Reach: anyone who has watched an agent claim a change helped without proof.
   Gap: no real kept version or PR is on record. The 2026-12-27 voice rule ("tell the entire story,
   with real state … ask him for it, never stage it") means the full story needs a real singularity
   cycle the operator starts, or an article limited to what is real today (`prove`, the rules, the
   commands).
2. **Agents can no longer stop your factory** (#165). Pain: high for anyone who has had an agent run a
   factory-wide stop. Demonstrable from real state: `.runtime/teardown.log` lines and a refused stop
   (exit 3). Fit: autonomous agents and the security positioning (#125).
3. **Answer a review question once, on the pull request** (#165). It continues the Decisions article.
   Demonstrable only with a real settled decision; none is on record in this factory.
4. Supporting beats: a new factory dispatches at once; login shells skip the LiteLLM import; Codex 0.180.0
   and the current gateway models.
