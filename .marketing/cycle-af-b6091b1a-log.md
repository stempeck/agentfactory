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

## GATE-3

Scope: `git diff origin/main...HEAD -- README.md CHANGELOG.md`, the public surface. The `.marketing/` records in
the same diff cite their own evidence inline. Every backticked token and URL was extracted mechanically
(`grep -oE '\`[^\`]+\`'`, `grep -oE 'https?://…'`) and checked one by one.

1. **Commands, flags or subcommands asserted without proof this session — NONE.**
   - **Agent names** `af sling --agent rapid-soldesign-plan|rapid-soldesign-engineer|design-phase-impl|fable-implement`:
     each is in `.agentfactory/agents.json` with a matching `formula`, and each formula is in
     `internal/cmd/install_formulas/`.
   - **`--var start_phase=<N>`, `--var impl_name=<agent>`:** `af sling --help` lists `--var stringArray`, and
     `sling.go:378` passes `slingVars` into specialist dispatch. The inputs are at
     rapid-soldesign-engineer.formula.toml:82–98.
   - **`af telemetry report` flags** `--agent --instance --model --step --since --until --json --requests`:
     all appear in the HEAD binary's `af telemetry --help` (built from `760ee7d4`).
   - **Agent list and statusline:**
     - `af agents list --json` and its `open_step_id` / `open_step_title` fields: `af agents list --help`
       ("names the agent's open formula step in open_step_id and open_step_title") and agents.go:87–88.
     - `af statusline status`: `af statusline --help`.
     - Alarms off the pane: statusline.go:320.
     - The agent name leads line 1: statusline/render.go:87–92.
   - **Install and lifecycle:**
     - `af install --agents` and `--no-telemetry`: `af install --help` and install.go:103–104, 984–996.
     - `af up`: root `Available Commands`.
   - **`gh workflow run test.yml`:** `.github/workflows/test.yml:49` has `workflow_dispatch:`, and the job
     comment at :30–34 names "an operator's `gh workflow run test.yml`".
   - **Build gate:** `make build && make test` is the phase gate in the formula description.
   - **`q` returns to the live view:** USING_AGENTFACTORY.md:858.
   - **Agent-written files** `engineering-progress.md`, `implementation_plan_outline.md` and
     `IMPLREADME_PHASE{N}.md`: in the rapid-soldesign-engineer and design-phase-impl formula descriptions.
   - **Mails and dispatch chain:**
     - `COMPLETE` / `BLOCKED` mails: formula :650 and :664/:731 (`af mail send {{orchestrator}} -s "COMPLETE…"`
       and `-s "BLOCKED…"`). `{{orchestrator}}` is the caller identity (`sling.go:807`).
     - The `feature-workflow` chain: `.agentfactory/dispatch.json` `.workflows[0]` together with the mappings.
       It is seeded inert because `sanitizeSeed` clears `repos` and `crons` and keeps `workflows`
       (seed_configs.go:159–195).
   - **Web console:**
     - Up: app.js:3161–3186 and `exec/runner.go:332` (`up <name>`).
     - Snapshot scrollback: `readmodel/capture.go:95` (`capture-pane -S -N`) and `tmux.go:251` (history-limit 50000).
     - In-place upgrade at the same address: `rendezvous.go:4–6` ("stops the old server and binds the address
       the old one published") and `webui-relaunch.sh` (called by `make install`, Makefile:44/54).
   - **Gateway env:** no database settings or remote price list, from `quickstart.sh:2643/2652` (`env -u DATABASE_URL …`,
     `LITELLM_LOCAL_MODEL_COST_MAP=True`).
   - **Formula and skill fixes, each seen in the #143 diff:**
     - fable-increment: DEFERRED threads finish (`+each remaining thread is DEFERRED…`).
     - fable-review: sibling-PR sweep (formula :768).
     - mergepatrol: dedupe (:182, :229).
     - lineage: `git fetch … HEAD..origin/HEAD` stale-base check.
     - fable-implement / rapid-implement: `gh pr diff --allow-escape-sequences` for the newer gh.
     - github-issue skill: "objective and measurable key results".
     - perfeval-agent: "Rank the steps by what they cost".
2. **Counts asserted without a recount — NONE.**
   - "Twenty-eight formulas": `ls internal/cmd/install_formulas/*.formula.toml | wc -l` = 28 (recounted at GATE 3).
   - "13 months", "250 MiB": `internal/telemetry/store.go` `recordRetentionMonths = 13` and
     `recordRetentionGuardBytes = 250 << 20`.
   - LiteLLM **1.111.0**: `py/litellm-requirements.in:4`. gh **2.106.0**: `quickstart.sh:87` `GH_VERSION`.
     OpenObserve **v1.1.2**: `quickstart.sh:75`, and its three exceptions were re-reviewed with recheck
     2026-12-27 (`.github/advisory-exceptions.json`).
   - "since v0.4.0 … linux amd64 and arm64 … `SHA256SUMS`": `gh release view v0.4.0` and `v0.5.0 --json assets`.
     `tar -tzf` on the v0.5.0 amd64 tarball → `af`, `webui`, `CHANGELOG.md`, `LICENSE`.
   - ADR-030: `docs/architecture/adrs/ADR-030-pins-move-to-the-lowest-advisory-free-version-and-hold-while-they-meet-the-bar.md` exists.
3. **URLs not fetched or constructed from a verified pattern — NONE.** The diff adds exactly one URL,
   `https://github.com/stempeck/agentfactory/releases`. It is the same URL as README.md:10's Release badge link
   (existing, rendering). The repo and its releases were fetched live via `gh release view v0.5.0`.
4. **Unshipped promises outside the Roadmap — NONE.** `grep -iE 'coming soon|will ship|planned|future|soon'`
   over the added lines → no match. Everything described is merged on `main` (`760ee7d4`). `## Unreleased`
   means merged but not yet tagged, which is the deliver gate's decision. The only Roadmap change removes a
   bullet for a feature that shipped.

GATE-3 VERDICT: PASS

## Step 12 — Phase 4 Tier B drafts

- **Voice recalibrated first.** I reread the runbook §1 voice law and the 2026-09-22 and 2026-11-01
  calibrations, `cycle-1-linkedin.md` (the top block, his hook), `cycle-af-a6b105d1-medium.md` (his reconciled
  PR #129 text) and `cycle-af-91fe0795-medium.md` (the last live Medium piece).
- **Long-form:** `.marketing/cycle-af-b6091b1a-medium.md`, with a DRAFT header and an Operator Decision form.
  - Title: "I hand my agent factory a reviewed plan. It hands me back a pull request." It claims no number.
  - Subtitle: carries "autonomous agents", "Claude Code" and "multi-agent orchestration".
  - Body: failure-mode hook (a reviewed plan was where the factory stopped) → what shipped → what the
    operator can DO (commands, console, `feature-workflow`) → repo link → question + "Happy to help" +
    "Learn it, Live it, Share it!".
  - There is no limitations set piece (Voice calibration 2026-11-01) and no claimed run result.
  - One fact was corrected while drafting: rapid-soldesign-plan's cross-review is one-way (the analyst
    reviews the design and the designer incorporates it), per the formula Workflow step 4. The draft no
    longer says "cross-review each other".
  - `fable-implement` "on the same pull request" is verified at fable-implement.formula.toml:114–117 and
    :1197–1198 (MODE=pr pushes back to the PR's branch).
- **Short-form (LinkedIn): SKIP by operator decision**, from #144 "APPROVE + MEDIUM (no LinkedIn)". No draft
  was written, so there is no `cycle-af-b6091b1a-linkedin.md`.
- **Figures (both captured, no bare placeholders):**
  - `cycle-af-b6091b1a-diagram.png`: the plan-to-PR pipeline as HTML boxes, rendered with the bundled
    Chromium through `/usr/lib/node_modules/playwright`. Every label comes from the formulas. The render was
    checked for label collisions: the first render had dead space and wrapped commands, which were fixed and
    re-rendered.
  - `cycle-af-b6091b1a-screen-sling.png`: the live console (127.0.0.1:34643), Sling screen,
    rapid-soldesign-engineer selected, showing the prefilled `extract_name=design-phase-impl` and
    `impl_name=fable-implement`. Nothing was submitted.
  - Considered and dropped:
    - a real Floor "Up" capture. No stopped agent had an open step at capture time, so a real one could not
      be shown, and it was not staged.
    - a Telemetry-view capture. It was cluttered, and cost is a supporting beat only (#125).
- **Paste vehicle:** `.marketing/cycle-af-b6091b1a-paste.html`. It is semantic `h2`/`strong`/`a`/`pre`/`code`,
  with images by relative src.
  - Verified headless: both images load (naturalWidth 2800 and 2560), there are four `h2`, and no literal
    markdown appears outside `pre`.
  - The only non-code-looking match was the shell comment `# review the plan` inside a code block.
  - The repo link is stable, so there is no not-yet-live URL to placeholder.

## GATE 4 — HOLD for operator draft approval

- The Medium draft ends with the Operator Decision form, untouched (`Decision: ______`). There is no LinkedIn
  draft (SKIP per #144).
- Review surface per runbook §0: the branch `af/marketing-cycle-2380b5` was pushed, and PR
  https://github.com/stempeck/agentfactory/pull/145 was opened with the full Medium draft and both figures
  inline in its description (images via `blob/…?raw=true` on the branch). The Tier A summary and the
  READY / EDITED / SKIP instructions are in the same PR. Notify issue: https://github.com/stempeck/agentfactory/issues/146.
- Gate id: `af-1b234ebd` (the step's own bead id).
- **HOLDING.** `af done --phase-complete --gate af-1b234ebd` is not run until the operator's keyword is
  recorded in the draft's form. The keyword comes from a PR #145 comment, inline review or review, or an
  issue #146 comment, by `stempeck`. Agents share that login, so content and context are checked too.
- **RESOLVED 2026-11-29T20:28:20Z:** PR #145 review 6104650394 by `stempeck` (OWNER), body "READY". Recorded in
  `cycle-af-b6091b1a-medium.md` as `Decision: READY`. There were no edits, so the paste vehicle already
  matches. LinkedIn stays SKIP (#144). Notify issue #146 closed with an ack.
- Seen while holding: the CLAassistant comment on #145 reports the commit author `agentfactory` as "not a
  GitHub user" (license/cla pending). This is carried to deliver-tier-a as a merge-readiness item.

## SELF-REVIEW

Reviewed `git diff origin/main...HEAD` (7 cycle commits, 9 files: README.md, CHANGELOG.md, and 7 `.marketing/`
cycle artifacts).
- **Stale claims reintroduced: none.** README Command Reference :478 still says "(off by default)" for
  `af telemetry on|off|status`. That is consistent with the new Observability wording ("Recording is off in a new
  factory, and `af install --agents` turns it on"), so it was kept.
- **Links:** the diff adds one URL (`…/agentfactory/releases`, the same as the existing Release badge). Every
  in-page anchor the diff touches (`#observability`, `#web-console-optional`) still resolves to an unchanged
  heading.
- **Rendering on the repo host:** README.md and CHANGELOG.md were rendered through GitHub's own
  `POST /markdown` (gfm, repo context). After stripping `pre`/`code`, there are zero lines with literal `**`,
  backticks, `](` or leading `#`. The new `### 4. Hand the factory…` heading and the `## Unreleased` section
  both render.
- **Cruft:** no TODO/FIXME/XXX. The only images are the two Medium figures
  (`cycle-af-b6091b1a-diagram.png`, `-screen-sling.png`). Render sources, probe screenshots, scripts and the
  audit binary live in the git-ignored agent dir (`.gitignore:63 .agentfactory/agents/**`) and are removed at
  cleanup. `cycle-af-b6091b1a-paste.html` is a regenerable paste vehicle. It rides this PR the same way
  cycle af-91fe0795's did (#119) and is deleted at Phase 6, in the state PR.
- **Privacy mode:** COMMITTED, and `.marketing/` cycle artifacts appear alongside the doc changes, as
  required.
- **Finding carried to deliver:** `license/cla` is PENDING on #145 (CLAassistant: commit author `agentfactory`
  is "not a GitHub user"). The same PENDING state is on #137, #141 and the operator's own #143, all merged.
  `main` has no required status checks (`branches/main/protection` → 404 "Branch not protected"). It is not a
  new blocker, and it is stated on the PR at deliver.

SELF-REVIEW VERDICT: PASS

## Step 15 — Tests and build

- `make test` on `af/marketing-cycle-2380b5` → exit 0, 23 packages `ok`, no `FAIL`. The doc-statement tests
  that read the manuals and README pass with the new text.
- `go build ./...` → clean.
- The `web/` module is untouched by this diff, and CI's `web-unit` passed.
- PR #145 CI at this point: `web-unit`, `toml-conformance`, `supply-chain-lint`, `regen` and `advisory-decay` are
  **pass**. `unit` and `integration` are pending. `license/cla` is pending, the standing state; see SELF-REVIEW.
  The merge request at deliver waits for `unit` and `integration` to go green.

## SELF-VERIFY

Contract = the approved runbook + the bead focus (Step 4 verification points 1–5), checked point by point.
- **Tier A: every STALE audit claim has a fix in the diff; no unverified claim entered — YES.**
  - S1: README "Twenty-eight", with both formulas in the table and Usage §4.
  - S2: CHANGELOG `## Unreleased` for #143.
  - S3: `af telemetry report` described as "per-step timing, tokens and list-price dollars", at both
    occurrences.
  - S4: the console Telemetry paragraph rewritten.
  - S5: "Recording is off in a new factory, and `af install --agents` turns it on (add `--no-telemetry` to
    keep it off)".
  - S6: the Roadmap binaries bullet was removed and an Installation line added.
  - Every command, count and URL in the diff is proved in GATE-3.
- **Tier B: every draft operator-resolved; none self-approved — YES.**
  - The Medium draft has `Decision: READY` from the operator's PR #145 review 6104650394 (OWNER,
    2026-11-29T20:28:20Z).
  - LinkedIn is **SKIP** by operator decision on #144 ("APPROVE + MEDIUM (no LinkedIn)"), so no draft was
    written. The story gate is `Decision: APPROVE` (#144 comment 7261729465).
- **Tier law: zero external posts by me — YES.**
  - Every outward action was on GitHub surfaces the operator owns (Tier A): issues #144 and #146 (notify and
    ack, both closed), PR #145, and the branch push.
  - Nothing was posted to Medium, LinkedIn or any off-GitHub venue. Nothing was scheduled.
  - The console's Sling form was opened for a screenshot only, and nothing was submitted.
- **Voice law — YES (n/a for EDITED).** The draft was approved READY with no operator edits, so there are no
  reconciliation changes to enumerate.
  - The publishable copy (paste vehicle body) has zero em dashes and uses spaced hyphens. The only `—` in
    the .md are inside the two `[FIGURE: …]` agent notes, which are replaced by images.
  - The body has no "proud / favorite / honest about / worth saying / limitation / gotcha" wording, and no
    operator-facing diagnostic commands.
- **Privacy mode: the diff matches the declared mode — YES.** `Privacy-Decision: COMMITTED`.
  `git diff --stat origin/main...HEAD` shows the 7 `.marketing/cycle-af-b6091b1a-*` artifacts alongside
  README.md and CHANGELOG.md.
- **Bead focus, told positively — YES.** The flagship is the two new agents. The copy leads with the commands
  typed and the outcome (a reviewed plan → a pull request) and claims no run result. No limits set piece.
- **Branch → PR, operator merges, no push to `main` — YES so far.** All work is on `af/marketing-cycle-2380b5`
  → PR #145. Merge belongs to the operator at deliver.

Deviations (justified):
1. No short-form draft, although Phase 4 asks for one. The operator chose Medium only *before* drafting
   (#144). Drafting a piece he had already declined would be invented work.
2. The README `--no-telemetry` / "turns it on" sentence states a behaviour, not a limitation. It is Tier A
   precision (runbook "Honesty": never overclaim), not Tier B copy, so the 2026-11-01 no-gotchas rule for
   public social copy does not apply to it.

SELF-VERIFY VERDICT: PASS

## Step 17 — Deliver

PR #145 is already open, created at GATE 4 per runbook §0. Its CI history, recorded honestly:
- Run 46305348554 (`11aeff51`) and run 46306771184 (`d894fbb4`) were **cancelled** by the workflow concurrency
  rule. My own log-commit pushes superseded them. Learning recorded: stop pushing to the deliver PR once CI is
  running.
- Run 46305377763 (`32f3ae37`) **failed** `integration`: `panic: test timed out after 6m0s` in `internal/cmd`
  (360.017s; the test running was `TestWorktreeLifecycle_GitTrackedSkillsMerge` at 0s). On `main`'s passing
  push run 46301550658, the same package took 294.113s of the 360s budget, so this is runner variance on a
  borderline budget. Every other job passed. The Step-15 note that `unit` and `integration` were "pending" was
  a snapshot taken before this result.
- Run 46307188185 (`a8f3509a`, the current head), attempt 1, **failed** `integration` on
  `TestDownAgent_CleansUpWorktree`: "af down solver: exit status 1 / killing session: no tmux server running".
  This is a tmux-server flake of the kind already on record. The package took 277.682s, so it was not a
  timeout. Every other job passed.
- The diff is docs and `.marketing/` only. No integration test reads README.md, CHANGELOG.md or `.marketing/`
  (the grep matches only `testdata/dispatch_README.md`). `unit`, which carries the doc-statement tests, passed
  on every run.
- Action: `gh run rerun 46307188185 --failed` → attempt 2. A merge is requested only on green. If it stays red,
  the PR says "not ready, here's why" and the flake is routed. It is never "your call" while red.
- Attempt 2 of run 46307188185 passed every job on `a8f3509a`. The deliver comment
  (https://github.com/stempeck/agentfactory/pull/145#issuecomment-7262373550) asked `A` (cut v0.6.0,
  recommended) / `B` and `LABELS` / `NO-LABELS`; manager mailed the same.
- **Merged:** the operator merged #145 at 2026-11-29T21:44:12Z as `47a1df5e`, then mailed "merged, please ship
  the release" — release decision **YES (v0.6.0)**. The merge tree `afe6f020` equals the PR-head tree that
  passed CI, so the tag was cut at once without waiting for main CI.
- **CHANGELOG heading:** the operator merged before the `## Unreleased` → `## v0.6.0 — 2026-11-29` rename that
  option `A` described. The release was not held for another merge round-trip; the tagged tree keeps
  `## Unreleased`, the notes say so, and the rename goes in the Phase-7 close-out PR.
- **Released:** https://github.com/stempeck/agentfactory/releases/tag/v0.6.0, tag → `47a1df5e`, Latest, with
  `agentfactory_v0.6.0_linux_{amd64,arm64}.tar.gz` + `SHA256SUMS` (Go 1.27.4 = CI pin, `CGO_ENABLED=0`,
  `-trimpath`, deterministic tar). Verified: `gh release download` + `sha256sum -c` OK for both, `af` and
  `webui` mode 0755 in the archive, the downloaded arm64 `af --version` prints `af version v0.6.0`.
- **Labels:** no `LABELS` reply, so none were created.

## Step 18 — Phase 5: Publish support (HOLD)

- **Pieces:** Medium only; LinkedIn SKIP (operator, #144).
- **Paste vehicle:** `cycle-af-b6091b1a-paste.html` unchanged. It is byte-identical to `main`, carries the
  approved READY copy, and has no not-yet-live URL to refresh (its only link is the repo). Both figures
  (`-diagram.png`, `-screen-sling.png`) and the vehicle return HTTP 200 from raw.githubusercontent.com on
  `main` and `v0.6.0`. No literal markdown outside `<pre>`. Figure positions checked against the `<h2>`s.
- **Checklist:** `cycle-af-b6091b1a-publish-checklist.md`: title, subtitle (small-T), the runbook's 5 topics,
  pre-publish checks, fallback figure URLs, URL form. Notify issue:
  https://github.com/stempeck/agentfactory/issues/147.
- **Homepage:** currently the af-91fe0795 article. It changes only after the recorded URL passes the
  `https://medium.com` allowlist check.
- HOLD until the operator records the Medium URL (or SKIP) on #147.
- **Correction (fidelity gate, 21:54Z):** I first left the vehicle unchanged because it had no not-yet-live link.
  That skipped action 1's refresh: the figures had become live URLs when #145 merged, and the vehicle still
  loaded them by relative `src`. Both `src` now point at
  `https://raw.githubusercontent.com/stempeck/agentfactory/v0.6.0/.marketing/…` (commit `682f2902`), and the
  copy is unchanged (word-diff: only the two `src` and the header comment). Rendered headless from a lone copy
  with no figures beside it: both images loaded from the live URLs (HTTP 200, 2800×1478 and 2560×1644),
  with no literal markdown. The refreshed file is not on `main` yet, so the checklist's step 1 downloads it
  pinned to `682f2902` from the pushed cycle branch (pushes to non-`main` branches run no CI). #147's body
  was updated to match, with a comment saying so.
- **Gate resolved:** operator mail af-bd8e10ea: "medium was already published, please release" with
  https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e.
  The value was treated as data: it passed the runbook allowlist (`https://medium.com`). A headless browser
  got HTTP 200 (curl gets 403 from Medium), author meta `Glenn Stempeck`, title as the operator set it ("GitHub
  issues turned into autonomous solution design, plan, implementation, code review with fixes ready to merge";
  operator edit, canonical), 2 content figures on the Medium CDN, 3 code blocks, the repo link.
  `gh repo edit --homepage` set the homepage to it, confirmed by read-back. LinkedIn SKIP. "please release":
  v0.6.0 was already cut at deliver (https://github.com/stempeck/agentfactory/releases/tag/v0.6.0), so there
  was nothing further to release. #147 closed with the record.

## PHASE-6

Mode: full. A headless Chromium (node Playwright, cached chromium-1248) fetched and screenshotted the page.
Plain `curl` gets HTTP 403 from Medium, so the browser is the fetch. A Medium sign-up modal covered the first
captures; it was dismissed (0 dialogs visible) and every screenshot was retaken. Page content was treated as data.

### URL 1 — Medium: https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e
HTTP 200, canonical = this URL, author meta `Glenn Stempeck`, "4 min read". Title (operator's own, canonical):
"GitHub issues turned into autonomous solution design, plan, implementation, code review with fixes ready to merge".
1. Literal `##`, `**`, backtick fences, raw `[text](url)`: **none.** I scanned all 23 text blocks outside
   `<pre>` for `^#{1,6} `, `**`, triple backticks, `](`, `[FIGURE`, and raw `<img>`/`<p>`/`<h2>` tags: 0 hits. The
   only `#` lines are the 2 shell comments inside the approved code blocks ("# review the plan, then build every
   phase:", "# look at the result, then ask for the next one"). All 3 code blocks render as code (screenshot).
2. Missing, duplicated or placeholder images, stray alt-text paragraphs: **none.** There are 2 `<figure>`s, both
   distinct Medium CDN assets (`1*76tkoAoL4FAPpTcKdf8e9Q.png` = pipeline diagram, `1*4lJJ15-3gPGaZI1jDmMxlg.png` = Sling
   screen), loaded at 699 px and 680 px natural width and checked by element screenshot. No duplicates, no
   captions, and no alt-text or `[FIGURE …]` paragraph in the body.
3. Subtitle as a body paragraph, or a stray leading `# `: **none.** The first body block after the title is the
   approved opening paragraph. The draft subtitle's text appears nowhere in the body, and no block starts with `#`.
4. Repo checks: **none outstanding.** `gh repo view --json homepageUrl` = the article URL. Topics include every
   Positioning topic (claude-code, ai-agents, multi-agent-systems, agentic-ai), and
   `/search/repositories?q=topic:<t>+agentfactory` lists `stempeck/agentfactory` for each of the four.

Observations (operator choices, not defects; for the report and runbook calibration):
- No subtitle was set, so Medium's meta description falls back to the first paragraph. This is optional: the
  operator can set the subtitle under "Story settings → preview subtitle".
- Medium topics are the operator's 4 (Agentic Workflow, Agentic Ai Architecture, Agentic Coding, Agentic Ai), not
  the runbook's 5-topic formula. His choice becomes the new calibration (Phase 7).
- Medium's smart punctuation turned some spaced hyphens into em dashes. That is the platform, not a copy change.
- The Medium URL slug comes from the opening paragraph. Post-publish edits keep the URL, so nothing to fix.

No findings, so no search/replace pairs were posted. The diagnostics (screenshots, fetch dump, audit scripts,
vehicle render copy, release-download check) and the paste vehicle `cycle-af-b6091b1a-paste.html` were deleted
from the working tree.

PHASE-6 VERDICT: PASS

## PHASE-7 — Ledger, report, state

- **Ledger:** `announced-ledger.md` gets 3 rows (Medium flagship, the Tier A refresh on PR #145, the v0.6.0
  release), a cycle note (LinkedIn SKIP per #144; operator's title, topics, no subtitle), and a new
  "Untold backlog (updated cycle af-b6091b1a)" section with the top 3. The af-4073aec6 backlog is demoted
  to "Prior backlog".
- **Report:** `cycle-af-b6091b1a-report.md`: shipped / published / skipped and why / operator-click items /
  voice calibration (his title and topics; decisions arriving by web-console mail) / process notes / top 3 /
  recrawl ≈2026-12-13. It corrects a claim carried from the af-91fe0795 report: `visibility-health.yml`
  checks topics, description, release and badges, not the homepage (no `homepage` in either workflow).
- **CHANGELOG:** `## Unreleased` → `## v0.6.0 — 2026-11-29`, as the deliver comment, the release notes and
  the ledger promise. No test, workflow, script or Makefile reads CHANGELOG.md.
- **Standing Assets:** `cycle-af-b6091b1a-screen-sling.png` declared (a live-embedded Medium figure, same
  pattern as af-91fe0795). The manifest gate prints "MANIFEST: all files accounted for".
- **Persist (committed mode, Tier A already merged):** the cycle commits are rebased onto `origin/main`
  (`a8f3509a` tree == `47a1df5e` tree) and pushed to `marketing/cycle-af-b6091b1a-state`, with a PR opened
  at once.
