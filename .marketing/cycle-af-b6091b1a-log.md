# Cycle af-b6091b1a — Execution Log

## Assignment (bead af-b6091b1a, urgent)

Bead text, verbatim: "new cycle, focus marketing on positively highlighting the new agent additions"

Reading applied to this cycle: a full marketing cycle (not release-only). The story focus is set by the
operator: the agents added since the last cycle, told positively. Per the runbook voice rules that means
leading with what an operator can DO with the new agents, never with limits, gotchas or asides.

## Step 1 — Load context and verify assignment

- Authenticated identity: `gh api user -q .login` → `stempeck`. This matches the runbook `## Operator`
  section (GitHub `stempeck`). No mismatch.
- Repository: `gh repo view` → `stempeck/agentfactory`, description "Multi-agent orchestration CLI for
  Claude Code — declarative TOML workflows, autonomous agents, context-compression recovery, inter-agent
  mail."
- Runbook: `.marketing/approach.md` is present and was read in full. It has `Runbook-Decision: APPROVED`
  and `Privacy-Decision: COMMITTED`.
- Ledger: `.marketing/announced-ledger.md` is present. The last row is the v0.5.0 release (2026-11-15,
  tag → `637fa507`). It was a release-only cycle with no social row.
- Delta since v0.5.0 (`git log v0.5.0..origin/main`): two commits.
  - `54e6f114` (#141): marketing close-out state for cycle af-4073aec6. It is not a product change.
  - `760ee7d4` (#143): the new agents `rapid-soldesign-engineer` and `design-phase-impl` take a reviewed
    plan to a pull request phase by phase. It also adds exact per-step token/time/dollar cost, agent-pane
    scrollback, and resume of stopped agents from the web console, along with pin updates, on-demand
    advisory healing, in-place console upgrades and tightened shipped formulas. Resolves #142.
- Artifact location: `af root` resolves to this worktree
  (`/home/dev/af/agentfactory/.agentfactory/worktrees/wt-2380b5`), so `$(af root)/.marketing/` is the
  worktree's committed `.marketing/`. All cycle artifacts are written there.
- Mail: `af mail inbox` → no unread messages.

## Step 2 — Bootstrap runbook

Runbook present and approved: `grep '^Runbook-Decision: APPROVED$'` matches, and
`grep -E '^Privacy-Decision: (COMMITTED|PRIVATE)$'` matches (COMMITTED).
`git check-ignore --no-index -v .marketing/approach.md` prints nothing (exit 1), so git agrees with
committed mode. No interview needed.

## Step 3 — Working branch

Worktree mode: stayed on the worktree's own branch `af/marketing-cycle-2380b5`. A worktree is pinned to its
branch, so no `marketing/cycle-*` branch was created. `git fetch origin` then `git rebase origin/main` →
"up to date"; HEAD = origin/main = `760ee7d4`. The one dirty file at start was the launch-regenerated
`.agentfactory/agents/marketing-cycle/CLAUDE.md` (a one-line Working-directory path rewrite). It was
restored with `git checkout --` so it cannot ride a PR. The only stash entry
(`wt-52363c-pr733-cruft-claudemd`) belongs to another session on the shared stash stack and was left
alone. The remaining change is this log, which is a cycle artifact.

## Step 4 — Design contract

`ls .designs/af-b6091b1a/design-doc.md` → no design contract found. The runbook is the contract, together
with the operator's focus in bead af-b6091b1a. Verification points for self-verify:
1. Story focus: the new agent additions (#143: `rapid-soldesign-engineer`, `design-phase-impl`), told
   positively. Lead with what an operator can DO and the outcome they get. No limits, gotchas or
   "worth saying plainly" asides (Voice calibration 2026-11-01).
2. Every command, flag, count and agent name in public copy is checked against source before it is
   written (runbook "Honesty"; Claim Verification Map). Anything that can't be verified is omitted and
   flagged.
3. Tier B is draft-only: the operator posts. Drafts are presented inline in a GitHub PR, never as a
   worktree path (runbook §0 review surface).
4. Branch → PR; only the operator merges; never push to `main` (runbook §0).
5. Operator voice: spaced hyphens " - ", no em dashes in his copy, no self-congratulatory emotion, show
   real output. Short LinkedIn (~140 words, two-link footer).

## Step 5 — Tests on main

HEAD = origin/main = `760ee7d4`, so no checkout was needed. `make test` (the runbook's test command; never
`make test-integration` locally) → exit 0, every package `ok`, wall time 2m41s. Main CI: the `test`
workflow push run 46301550658 on `760ee7d4` completed **success**. The earlier scheduled runs on
`54e6f114` failed. #143 also changes the advisory audit, but the v0.5.0 baseline is superseded. Main is
green, so there is nothing to file and nothing blocks a release decision.

## Step 6 — Phase 1 audit

Wrote `.marketing/cycle-af-b6091b1a-audit.md`.
- Snapshot: the description, 18 topics, homepage and pins are unchanged. The latest release is v0.5.0 with
  binaries.
- Delta: #141 (records only) and #143 (user-facing).
- NEW: six #143 items, led by the two new agents (`rapid-soldesign-engineer`, `design-phase-impl`) and the
  seeded `feature-workflow` dispatch chain. `sanitizeSeed` clears `repos` and `crons` and keeps
  `workflows` (`seed_configs.go:159–195`).
- STALE (S1–S6): formula count 26 → 28 and the table omits both new formulas; no CHANGELOG entry for #143;
  `af telemetry report` and the console Telemetry view are undersold (cost columns); the telemetry default
  wording is imprecise against `af install --agents`; the Roadmap lists release binaries as future although
  v0.4.0/v0.5.0 ship them.
- Every README command path was verified against the HEAD binary's `Available Commands` lists and
  positional usage lines (not against `--help` exit codes).
- Not verified and flagged: no public end-to-end run of `feature-workflow` / `rapid-soldesign-engineer`
  exists in this repo to cite.

## GATE-1

1. **Is every STALE claim backed by quoted evidence from the Claim Verification Map commands? — YES.**
   - S1: `ls internal/cmd/install_formulas/*.toml | wc -l` = 28, against README.md:266 "Twenty-six formulas
     ship with the factory". The table names 26, and `rapid-soldesign-engineer` and `design-phase-impl`
     are present in `install_formulas/`.
   - S2: `grep -c '#143' CHANGELOG.md` = 0. The top section is `## v0.5.0 — 2026-11-14`.
   - S3: README.md:367 "per-step latency table for every agent" and :445 "per-step latency table (local
     records)", against the HEAD binary's `af telemetry --help`: "per-step timing, tokens and list-price
     dollars, with totals by agent, model and run".
   - S4: README.md:389–392, against `web/internal/web/static/app.js:2579` (column 'List-price equivalent
     (USD)') and the by-model / by-run tables at :2656 and :2756.
   - S5: README.md:377 "Nothing is recorded unless you turn telemetry on", against `install.go:984–996`
     (`gate := "on"` unless `--no-telemetry`) and the flag help "without the flag, a successful redeploy
     turns recording on".
   - S6: README.md:487 "Prebuilt release binaries (GoReleaser) so `af` installs without a Go toolchain",
     against `gh release view v0.4.0 --json assets` → `agentfactory_v0.4.0_linux_amd64.tar.gz
     agentfactory_v0.4.0_linux_arm64.tar.gz SHA256SUMS`, and the same three for v0.5.0.
   Every STALE item has a **Fix:** line in the audit.
2. **Is every NEW feature absent from `announced-ledger.md`, checked and not assumed? — YES.**
   The ledger grep for `soldesign-engineer|design-phase-impl|#143|#142|scrollback|list-price|ADR-030|open
   step` matches only ledger:98, an untold-backlog line about self-recovery ("resume on the open step").
   That is not a told row. The first draft of the audit wrongly said "no match", and it was corrected
   before this gate. No table row (ledger:8–20) claims any NEW item.
3. **Does the snapshot record the description, topic count, latest release and homepage as they are now?
   — YES.** It records the live `gh repo view --json description,repositoryTopics,latestRelease,homepageUrl`
   from 2026-11-29: the description quoted, 18 topics listed, the latest release v0.5.0
   (2026-11-15T15:28:32Z), the homepage `…three-things-my-agent-factory-couldnt-do-last-month-4c98d4a7c1b4`
   (allowlisted), and the pinned repositories `agentfactory` and `stempeck` from the GraphQL `pinnedItems`.
4. **Were any gh calls skipped due to auth or scope errors? — NO (none skipped).** `gh api user`,
   `gh repo view`, the GraphQL `pinnedItems` query, `gh pr view 143`, `gh issue view 142`,
   `gh release view v0.4.0/v0.5.0`, `gh run list`, `gh issue list` and `gh label list` all returned data.

GATE-1 VERDICT: PASS

## Step 8 — Phase 2 story proposal

Wrote `.marketing/cycle-af-b6091b1a-story.md`. `flagship_hint` was empty, and the bead's operator focus ("new
agent additions") sets the subject. The ranking was still run on the four runbook criteria.
- Flagship: **`rapid-soldesign-engineer` + `design-phase-impl` — a reviewed plan becomes a pull request**. It
  ranks HIGH on pain, fit and reach, and MED-HIGH on demo.
- Supporting beats: per-step cost (as support only, per #125), the Floor stopped-agent Up button and readable
  panes.
- Tier A: S1–S6.
- Release: v0.6.0 is flagged for the deliver gate.
- Channels question: Medium + LinkedIn is the default, and GitHub-only is offered, given the 2026-11-01
  "not posting to social media" decision.
- Honesty flag carried: no public engineer run exists, so the piece claims no run result unless the operator
  supplies one.
The Operator Decision form is untouched (`Decision: ______`).

## GATE 2 — HOLD for operator story approval

- The feedback form at the end of `cycle-af-b6091b1a-story.md` is present and untouched (`Decision: ______`).
- Notify issue: https://github.com/stempeck/agentfactory/issues/144 (created 2026-11-29). It carries the pick,
  rationale, ranking, Tier A list, the v0.6.0 heads-up and the channels question inline. The operator replies
  with a comment (`APPROVE` / `REORDER: <feature>` / `END-CYCLE`). Per runbook §0, nothing is asked of him
  inside the worktree.
- Gate id: `af-6a103538` (the step's own bead id; `af step current` shows `gate_id` empty).
- **HOLDING.** `af done --phase-complete --gate af-6a103538` is NOT run until a real Decision keyword is
  recorded in the story file from the operator's comment, verified by `reviewDecision` / author `stempeck`
  on #144. Agents share that login, so the comment's content and timing are checked too.
- **RESOLVED 2026-11-29T20:00:20Z:** #144 comment 7261729465 by `stempeck` (OWNER, not via an app):
  "APPROVE + MEDIUM (no LinkedIn)". Recorded in the story file's Operator Decision: `Decision: APPROVE`, with
  channels set to Medium only. LinkedIn is SKIP by operator decision. Notify issue #144 to be closed with a
  short ack.

## Step 10 — Phase 3 Tier A refresh

Commit `4150eca0` on `af/marketing-cycle-2380b5`:
- **S1:** README formula count "Twenty-six" → "Twenty-eight". `rapid-soldesign-engineer` was added to the
  Implementation row and `design-phase-impl` to the Design row. There is a new Usage §4 "Hand the factory a
  reviewed plan, get back a pull request". Every command and flag in it was checked:
  - `af sling --agent/--var` comes from `af sling --help`, and `--var` reaches specialist dispatch through
    `buildSpecialistCLIVars` (sling.go:378).
  - The `start_phase` / `impl_name` inputs are in rapid-soldesign-engineer.formula.toml:82–98.
  - `rapid-soldesign-plan` takes an issue URI (inputs.issue_uri).
  - `fable-implement` picks the newest `IMPLREADME_PHASE{N}.md` on a plan PR (fable-implement.formula.toml:129–141).
  - `COMPLETE` / `BLOCKED` are mailed to `{{orchestrator}}`, which `sling.go:807` resolves to the caller
    identity.
  - The CI fix is bounded by finalize's attempt cap (formula :93–94).
- **S2:** CHANGELOG `## Unreleased` section for #143. Release naming is deferred to the deliver gate.
- **S3:** `af telemetry report` is now described as per-step timing, tokens and list-price dollars, with
  totals by agent, model and run (README :396, :478), matching `af telemetry --help`.
- **S4:** The console Telemetry view gets the same figures, filters and breakdowns (USING_TELEMETRY.md:153–163;
  app.js:2579/2656/2756).
- **S5:** "Recording is off in a new factory, and `af install --agents` turns it on (add `--no-telemetry` to
  keep it off)" (install.go:984–996). "Nothing is recorded unless…" was removed.
- **S6:** The Roadmap bullet for prebuilt binaries was removed. An Installation line now says each release
  since v0.4.0 attaches `af` + `webui` for linux amd64/arm64 with `SHA256SUMS`. This was verified by
  `gh release view v0.4.0/v0.5.0 --json assets` and `tar -tzf` of the v0.5.0 amd64 tarball, which lists
  `af`, `webui`, `CHANGELOG.md` and `LICENSE`.
- Web Console paragraph: a stopped agent with an open step shows it and an **Up** button. This is verified
  by app.js:3161–3186 and by `exec/runner.go:332` (`af up <name>`). Session snapshot scrollback is verified
  by readmodel/capture.go:95 (`capture-pane -S -N`) and tmux.go:251 (history-limit 50000). Console
  in-place upgrade at the same address is verified by rendezvous.go:4–6.
Commit `29c32b56`: this cycle's `.marketing/` records (committed mode).

Issues filed: none. The only gap found is that this repo has no `feature-workflow` / `soldesign-plan` /
`soldesign-engineer` labels for the chain its own `dispatch.json` wires. Creating them arms the pipeline on
this public repo, so that is an operator decision, raised on the deliver PR, not filed or done here.

Release decision for deliver-tier-a (noted, not executed): #143 is a meaningful boundary (two new agents,
exact per-step cost, console restart of stopped work). Propose **v0.6.0**, with `## Unreleased` renamed to
`## v0.6.0 — <date>` on this branch before merge if the operator agrees. Tag only after merge, on a green main.
