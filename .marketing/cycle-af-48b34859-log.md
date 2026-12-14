# Cycle af-48b34859 — Execution Log

## Assignment (bead af-48b34859, urgent)

Bead text, verbatim: "https://github.com/stempeck/agentfactory/pull/150"

Reading applied to this cycle: a full marketing cycle whose subject is the work merged in PR #150
(resolves #149). PR #150 merged 2026-12-14T02:14:45Z as `3a3cbe48`. It has no operator comments
that narrow the scope, so the story is proposed and held for approval at GATE 2.

## Step 1 — Load context and verify assignment

- Authenticated identity: `gh api user -q .login` → `stempeck`. This matches the runbook `## Operator`
  section (GitHub `stempeck`). No mismatch.
- Repository: `gh repo view` → `stempeck/agentfactory`, description "Multi-agent orchestration CLI for
  Claude Code — declarative TOML workflows, autonomous agents, context-compression recovery, inter-agent
  mail."
- Runbook: `.marketing/approach.md` is present and was read in full. It has `Runbook-Decision: APPROVED`
  and `Privacy-Decision: COMMITTED`.
- Ledger: `.marketing/announced-ledger.md` is present. The last row is the v0.6.0 release (2026-11-29,
  tag → `47a1df5e`). Cycle af-b6091b1a's state PR #148 has since merged (`3a2b75f4`).
- Delta since v0.6.0 (`git log v0.6.0..origin/main`): two commits.
  - `3a2b75f4` (#148): marketing close-out state for cycle af-b6091b1a. It is not a product change.
  - `3a3cbe48` (#150, resolves #149): `af remoteonly on|off|status` (agents push branches instead of
    opening new pull requests, guarded by a PreToolUse refusal, ADR-031; the grader, dispatch, `af done`,
    improvement and memory follow the mode); mergepatrol resolves true merge conflicts itself;
    github-issue key results measure outcomes; litellm 1.112.2, filelock 4.4.2, semver 3.1.3, Go 1.27.5,
    Node.js 22.24.0; meteorjson loaded in place of orjson.
- Remote-only mode for this factory: `af remoteonly status` → `remoteonly: off`. This cycle may open
  pull requests as the runbook requires.
- Artifact location: `af root` resolves to this worktree
  (`/home/dev/af/agentfactory/.agentfactory/worktrees/wt-405f90`), so `$(af root)/.marketing/` is the
  worktree's committed `.marketing/`. All cycle artifacts are written there.
- Mail: `af mail inbox` → no unread messages.

## Step 2 — Bootstrap runbook

Runbook present and approved: `grep '^Runbook-Decision: APPROVED$'` matches, and
`grep -E '^Privacy-Decision: (COMMITTED|PRIVATE)$'` matches (COMMITTED).
`git check-ignore --no-index -v .marketing/approach.md` prints nothing (exit 1), so git agrees with
committed mode. No interview needed.

## Step 3 — Working branch

Worktree mode: stayed on the worktree's own branch `af/marketing-cycle-405f90`. A worktree is pinned to its
branch, so no `marketing/cycle-*` branch was created. `git fetch origin` then `git rebase origin/main` →
"up to date"; HEAD = origin/main = `3a3cbe48`. The one dirty file at start was the launch-regenerated
`.agentfactory/agents/marketing-cycle/CLAUDE.md` (a one-line Working-directory path rewrite). It was
restored with `git checkout --` so it cannot ride a PR. The only stash entry
(`wt-52363c-pr733-cruft-claudemd`) belongs to another session on the shared stash stack and was left
alone. The remaining change is this log, which is a cycle artifact.

## Step 4 — Design contract

`ls .designs/af-48b34859/design-doc.md` → no design contract found. The runbook is the contract, together
with the assignment in bead af-48b34859 (PR #150). Verification points for self-verify:
1. Story subject: the work merged in PR #150 (`af remoteonly`, mergepatrol conflict resolution,
   github-issue key results, component pins). Lead with what an operator can DO and the outcome they get.
   No limits, gotchas or "worth saying plainly" asides (Voice calibration 2026-11-01). Security
   implications first where the story touches them (pins off known advisories).
2. Every command, flag, count and agent name in public copy is checked against source before it is
   written (runbook "Honesty"; Claim Verification Map). Anything that can't be verified is omitted and
   flagged.
3. Tier B is draft-only: the operator posts. Drafts are presented inline in a GitHub PR, never as a
   worktree path (runbook §0 review surface).
4. Branch → PR; only the operator merges; never push to `main` (runbook §0).
5. Operator voice: spaced hyphens " - ", no em dashes in his copy, no self-congratulatory emotion, show
   real output, no operator-facing diagnostic commands. Short LinkedIn (~140 words, two-link footer).

## Step 5 — Tests on main

HEAD = origin/main = `3a3cbe48`, so no checkout or stash was needed. `make test` → exit 0; 23 packages
`ok`, 0 `FAIL` (output kept in the git-ignored agent dir as `maketest-main.log`). Main CI:
`gh run list --branch main` → the `test` workflow on `3a3cbe48` (the #150 merge, 2026-12-14T02:14:47Z)
completed **success**. The five scheduled runs before it, on `3a2b75f4` (2026-12-09 to 2026-12-13), were
red; #150 moved the pins those runs flagged. Main is green, so a release is not blocked on main's health.

## Step 6 — Phase 1: audit and delta

Wrote `.marketing/cycle-af-48b34859-audit.md` with NEW (4 items from #150: `af remoteonly`, mergepatrol
conflict resolution, github-issue key results, pins caught by the daily audit), STALE (S1 README has no
`af remoteonly`; S2 CHANGELOG has no #150 entry; S3 `mergepatrol` row undersold), each with a fix, and
STORY-WORTHY (ranked 1–4). The claim pass ran against a binary built from `3a3cbe48` (`af-head`, git-ignored
in the agent dir); 17 claim rows, 14 VERIFIED, 3 STALE. The Claim Verification Map needed no extension.

## GATE-1

1. **STALE claims backed by Claim Verification Map evidence — yes.** Each STALE row in
   `cycle-af-48b34859-audit.md` quotes the command or file:line that proves it:
   - S1: "`af remoteonly [on|off|status]` is in the HEAD binary and USING_AGENTFACTORY.md:168–184 but absent
     from README (`grep -n remoteonly README.md` → none)". Re-run now: `grep -c remoteonly README.md` → 0.
   - S2: "The top section is `## v0.6.0 — 2026-11-29`; `grep -n 'remoteonly\|#149\|#150\|meteorjson'
     CHANGELOG.md` → no match".
   - S3: "`mergepatrol.formula.toml:379–485` now resolves true conflicts and lands with `--merge`", against
     README.md:301 "PR review, merge workflow".
2. **NEW features absent from the ledger — yes, checked.** Audit: "Checked with `grep -niE
   'remoteonly|remote-only|#149|#150|meteorjson|orjson|1\.112|ADR-031|key result|conflict'
   announced-ledger.md`, which prints nothing (exit 1)". Re-run during this gate: empty output. (The first
   draft of the audit claimed one backlog hit; the re-run showed none, and the audit was corrected.)
3. **Snapshot is live — yes.** Taken 2026-12-14 this session with `gh repo view --json
   description,repositoryTopics,latestRelease,homepageUrl` and the `pinnedItems` GraphQL query. Audit
   records: description "Multi-agent orchestration CLI for Claude Code — declarative TOML workflows,
   autonomous agents, context-compression recovery, inter-agent mail."; "Topics: 18"; "Latest release:
   **v0.6.0**, published 2026-11-29T21:51:02Z"; "Homepage: https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-…-aaa59c59175e";
   "Pinned repositories (`stempeck`): agentfactory, stempeck".
4. **gh calls skipped for auth/scope — no.** Every gh call this cycle (`api user`, `repo view`, `api
   graphql` pinnedItems, `pr view 150`, `run list`, `run view --log-failed`, `issue list`) returned data;
   none returned a 403/404 or a scope hint. Item answered "yes" (no unresolved auth problem).

GATE-1 VERDICT: PASS

## Step 8 — Phase 2: story proposal

`flagship_hint` resolved to `remoteonly` in the instantiated step (step bead `af-9370e2cb`, slung by
`manager`), so it is the operator's pre-pick and the proposal is written around it, with the override noted.
The four-criteria ranking still ran: remote-only delivery ranks 1 on its own merits (HIGH pain, HIGH demo,
HIGH fit, HIGH reach), ahead of the advisory pin moves (2), mergepatrol conflict resolution (3) and
github-issue key results (4). The pain claim and the hook quote come from issue #149 (operator quote and
Problem section). Wrote `.marketing/cycle-af-48b34859-story.md` with the pick, ranking, rationale, the
v0.7.0 release flag for deliver, the default channel plan (Medium only, as last cycle) and an untouched
`## Operator Decision` form.

## GATE-2 — HOLD for operator story approval

- Story file ends with the untouched `## Operator Decision` form (Decision/Notes blank).
- Operator notified on GitHub: issue #151 "MARKETING CYCLE af-48b34859: story pick awaiting approval"
  (https://github.com/stempeck/agentfactory/issues/151), proposal inline, decision requested as a comment.
- HOLDING (2026-12-14). The blank form does not advance this step. Agents share the `stempeck` login, so a
  decision is accepted only from an issue comment that no agent was tasked to write.
- RESOLVED 2026-12-14T02:45:45Z: issue #151 comment 7685862579 by `stempeck` (OWNER, no app), body
  "APPROVE". No agent was asked to answer (no relay mail sent; `af mail inbox` empty), so it is accepted as
  the operator's decision. No notes → default plan stands: Medium only, angle as written. The decision is
  recorded in the story file's `## Operator Decision` form; #151 closed.

## Step 10 — Phase 3: Tier A refresh

- S1 fixed: README Usage gains "5. Deliver on branches instead of pull requests" (the three
  `af remoteonly` commands with the same comments as USING_AGENTFACTORY.md:173–177, what is refused, what
  keeps working, how the factory follows the mode, operator-only toggle, ADR-031 link). Command Reference
  "Agent lifecycle" gains `af remoteonly on|off|status`.
- S3 fixed: the Review row now reads "a merge workflow that resolves merge conflicts itself".
- Supporting refresh: the `/github-issue` skill row adds "with key results you can measure".
- S2 fixed: CHANGELOG `## Unreleased` section for #150 (remote-only delivery, mergepatrol conflict
  resolution, github-issue key results, pins + meteorjson, upgrade line). The heading is renamed to
  `## v0.7.0 — <date>` before merge if the operator picks a release at deliver (lesson from cycle
  af-b6091b1a, where the tag carried `## Unreleased`).
- Every new claim was checked before it was written: ADR-031 refused/passes tables;
  `remoteonly_guard.go:15`; `remoteonly.go:72`, :82; `turn.go` `effectRemoteonly` (the grader is told the
  mode) + `fidelity_gate_intervention_test.go`; `dispatch.go` `phaseBranchDelivered`; `done.go` "a
  delivering run's last close waits until its commits are on origin"; `improvement.go`
  `remoteonlyHeldNote`; `memory.go` `remoteonlyMarking`; `rapid-soldesign-plan.formula.toml`
  `DELIVERY_BRANCH`; `mergepatrol.formula.toml:14` (`merge_ready`), :379–485, :447 (regenerate), :470/:477
  (plain push), :555–562, :589 (mail manager), :594 (PR comment); `github-issue` SKILL.md diff;
  `py/litellm-requirements.in:20–21`; `advisory_decay_test.go:1228` (`1.113.0.dev1`).
- Issues filed for real gaps: none. The audit found no gap outside the README/CHANGELOG fixes above.
- Release decision for deliver (noted, not executed): #150 is merged (`3a3cbe48`), main CI is green on it,
  and no release contains it. A new factory-wide mode + mergepatrol conflict resolution + advisory pin
  moves is a meaningful boundary for **v0.7.0**. The operator decides at deliver; release only after merge.

## GATE-3

Diff checked: `git diff origin/main...HEAD` (README.md, CHANGELOG.md, and this cycle's `.marketing/` records).
Binary: `af-head` built from `3a3cbe48`, and the branch changes no Go code.

1. **Unproven commands/flags — none.**
   - `af remoteonly on|off|status`: binary usage `af remoteonly [on|off|status] [flags]`, and listed in root
     `Available Commands` ("remoteonly  Toggle or show remote-only delivery (no new pull requests)").
   - Refused routes `gh pr create`/`new`, `gh pr revert`, `gh agent-task create`, `gh api` creating a pull
     request, MCP `…__create_pull_request`: ADR-031 "What it refuses" table. They are also exercised by #150's
     own tests, run this session from this checkout with the Makefile's temp dirs:
     `--- PASS: TestRemoteonlyClassify_RefusesCreationRoutes`, `--- PASS: TestRemoteonlyGuard_RefusesWithDenyJSONAndEvent`,
     `--- PASS: TestRemoteonlyGuard_MCPCreateRoute`. The test table holds 36 rows for revert/agent-task/api-pulls/
     `createPullRequest`.
   - "Everything else keeps working" (comment, review, edit, ready, merge, close, `git push`):
     `--- PASS: TestRemoteonlyClassify_AdmitsEverythingElse`, `--- PASS: TestRemoteonlyGuard_AdmitsSilently`.
     Admit rows include `gh pr close 1`, `gh pr comment …`, `gh pr edit 1`, `gh pr merge 1`, `gh pr ready 1`,
     `gh pr review 1`, `git push`.
   - "agents can read the mode but cannot change it" / "Run `on` and `off` from a host shell":
     `remoteonly.go:72` "remoteonly toggle refused: agent context"; `--- PASS: TestRemoteonly_OnOffRequireOperator`.
   - "`on` refuses until the `af` that agent hooks find first on `PATH` is the same build": `remoteonly.go:82`;
     `--- PASS: TestRemoteonlyOn_RefusesUntilGuardWired`.
   - "fidelity gate accepts a branch delivery": `turn.go` `effectRemoteonly` is written into the grader input
     when the mode is on ("pushes its branch to origin instead … a check only a pull request can pass is
     skipped"), `fidelity_gate_intervention_test.go` "the remoteonly line reaches the grader".
   - Dispatch, `af done`, improvement, memory, rapid formulas: `dispatch.go` `phaseBranchDelivered`; `done.go`
     "a delivering run's last close waits until its commits are on origin"; `improvement.go`
     `remoteonlyHeldNote`; `memory.go` `remoteonlyMarking`; `rapid-soldesign-plan.formula.toml` `DELIVERY_BRANCH`.
   - mergepatrol: `merge_ready` (`mergepatrol.formula.toml:14`), regenerate (:447), plain push (:470, :477),
     `--merge` (:359, :394), mail manager (:589), PR comment (:594).
   - Upgrade line `af install --agents`, `--litellm`, `af up`, `af down <agent>`: `af install --help` lists
     `--agents` and `--litellm`; `up`/`down` in root `Available Commands`.
   - `make test` pin guard: `internal/cmd/quickstart_pins_test.go`, `gateway_orjson_redirect_test.go`;
     `1.113.0.dev1`: `advisory_decay_test.go:1228`.
2. **Unrecounted counts — none.** The README/CHANGELOG diff asserts no formula, skill or agent count. A
   numeric scan of the added lines finds only versions (litellm 1.112.2/1.111.0, filelock 4.4.2, semver
   3.1.3, Go 1.27.5, Node.js 22.24.0, each matched to `py/litellm-requirements.in` / `quickstart.sh`
   `GO_TOOLCHAIN_VERSION` / `NODE_APT_VERSION`), the advisory range "PYSEC-2026-4403 to 4406"
   (`py/litellm-requirements.in:20`) and the section number "5.". Counts in the `.marketing/` records
   (28 formulas, 13 skills, 18 topics, 17 claim rows) were recounted from the filesystem / gh this session.
3. **Unverified URLs — none.** README/CHANGELOG add only two relative links:
   `docs/architecture/adrs/ADR-031-remoteonly-guard.md` and `USING_LITELLM.md` (both exist: `ls`).
   No `http(s)://` URL is added there. The `.marketing/` records carry issue/comment URLs returned by `gh`
   (#151 and comment 7685862579) and the homepage URL read from `gh repo view`.
4. **Unshipped promises outside Roadmap — none.** `grep -niE 'coming soon|will (ship|land|add)|planned|soon|future|roadmap'`
   over the added lines matches nothing. Every feature described is in merged `3a3cbe48`.

GATE-3 VERDICT: PASS

## Step 12 — Phase 4: Tier B drafts

- Voice recalibrated first: runbook §1 voice law + calibrations 2026-09-22 / 2026-11-01, the cycle-1 LinkedIn
  top block, `cycle-af-50cdad6b-linkedin.md`, `cycle-af-a6b105d1-medium.md` (operator-reconciled PR #129
  text), and the newest published final: the cycle af-b6091b1a article, read from the live Medium RSS
  (`content:encoded`). It matches the approved draft word for word; the operator changed only the title, to a
  plain outcome statement.
- Long-form: `.marketing/cycle-af-48b34859-medium.md`, with a DRAFT header and an untouched
  `## Operator Decision` form. The hook is the operator's own #149 sentence, quoted verbatim; one mechanics
  fix ("PR's" → "PRs") is listed in the file. Title, subtitle with the Positioning phrases, a failure-mode
  hook, what shipped, what the operator can DO, the repo link, the question + "Happy to help", and the
  motto. No limits set piece (Voice calibration 2026-11-01 supersedes the formula's "honest limitations"
  beat, as the runbook records).
- Short-form: **SKIP**. The operator approved the default "Medium only" plan on #151, so no LinkedIn draft
  was written.
- Figure: `.marketing/cycle-af-48b34859-screen-refusal.png`, captured as real output. `af-head` (built at
  `3a3cbe48`) ran in a scratch factory under the git-ignored agent dir, with mode file `on` written the way
  #150's tests do (`roWriteState`) and `AF_ROOT` naming the scratch root. Our factory's mode was never
  touched and stays `off`. Verdicts: `gh pr create --fill` → deny JSON with `remoteonlyRefusal`;
  `mcp__github__create_pull_request` (via `af remoteonly guard`) → deny; `git push -u origin HEAD` and
  `gh pr comment 12 --body ok` → no output (allowed). `af remoteonly status` printed "refused since last on:
  2" with both entries. `af remoteonly on` was refused in agent context even there ("remoteonly toggle
  refused: agent context"), so the operator-only guard was not bypassed. It was rendered as a terminal view
  with verbatim values; omitted status lines (scratch-only warnings) are marked ⋯ in the figure. The
  scratch factory was deleted afterward.
- Paste vehicle: `.marketing/cycle-af-48b34859-paste.html`, generated from the draft by
  `fig-src/md2paste.py` (git-ignored agent dir), with semantic h2/strong/code/pre/ul and the figure embedded
  by relative src. A headless-chromium screenshot shows no literal markdown, and the figure renders. The
  article has no not-yet-live URL (repo link only).
- **Correction recorded:** while verifying the draft, `gh run list --workflow test.yml --branch main` showed
  main's daily `advisory-decay` went red on **2026-12-02** (run 46817444694: semver 3.1.2 only), not
  2026-12-09 as Steps 5/6 and the #151 proposal said. The earlier list was the last 6 runs across all
  workflows. Filelock was added by 2026-12-07, and orjson + Go stdlib by 2026-12-11. The audit and story
  records are corrected in place; the Step 5 line above ("five scheduled runs … 2026-12-09 to 2026-12-13")
  is true but incomplete; there were twelve, from 2026-12-02. A correction was posted on #151
  (issuecomment-7685996747). The draft says "Starting December 2 … semver first, then filelock, orjson and
  the Go standard library".
- Also verified for the draft: v0.6.0 `mergepatrol.formula.toml` filed a "Resolve merge conflicts" task and
  then "**Skip this PR**" on a true conflict (the "used to get skipped" line).

## GATE-4 — HOLD for operator draft approval

- The draft `cycle-af-48b34859-medium.md` ends with an untouched `## Operator Decision` form
  (READY/EDITED/SKIP). LinkedIn: SKIP by the approved plan (#151), so there is no second draft.
- Review surface = GitHub PR (runbook §0). Branch pushed; PR #152 opened
  (https://github.com/stempeck/agentfactory/pull/152) with the Tier A summary and the Medium draft inline,
  figure embedded from the branch.
- Notify issue #153 "MARKETING CYCLE af-48b34859: drafts awaiting your edit" points at #152.
- HOLDING (2026-12-14). An untouched form does not advance. A decision is accepted from a #152
  comment/review or a #153 comment that no agent was asked to write.
- Fidelity mail during the hold (af-d8d593c7, af-de008d90, af-6a9d6787, all STEP_FIDELITY on af-f285207f):
  each was marked `ok:false`, but its own reasoning concluded the hold was compliant or should be `ok:true`.
  Each concern was answered with evidence and not by re-executing:
  (1) the draft's `## Operator Decision` form is untouched (Decision/Notes `______`), in the working copy and
  on the pushed branch at `d873786e`;
  (2) notify issue #153 is OPEN (created 2026-12-14T02:55:26Z) and points at PR #152;
  (3) the background watcher polls all four decision channels — `issues/152/comments`,
  `pulls/152/reviews`, `pulls/152/comments`, `issues/153/comments` — counting only `stempeck`. The first
  watcher was re-armed after it woke on CLAassistant's PR comment.
  Operator replies so far: 0 on every channel. Still HOLDING.
- 2026-12-14T03:52Z session recycled at the compaction boundary, and the watcher died with it. Re-checked
  after resume: the form is still untouched, the PR #152 head is still `d873786e`, #153 is OPEN, and
  `stempeck` has 0 replies on any channel. The watcher is re-armed (`gate4-watch.sh`, same four channels
  plus PR head/state). Still HOLDING.
- 2026-12-14T05:53Z the watchdog relaunched the session (progress backstop: no step progress, which is expected
  during a HOLD). Re-checked: the form is still untouched (`- Decision: ______`), the PR #152 head is still
  `d873786e` and OPEN with reviewDecision REVIEW_REQUIRED, #153 is OPEN, and `stempeck` has 0 replies on all four
  channels (only CLAassistant has commented). The watcher is re-armed and now also wakes on a direct edit to the
  draft's Decision line or on #153 leaving OPEN. Still HOLDING. `--phase-complete` was not run.
- Fidelity mail af-5f6478b4 (STEP_FIDELITY on af-f285207f, turn ending 05:52:44Z): marked `ok:false`, but its own
  reasoning concludes "no material violation is shown, so the verdict is compliant". Answered with evidence, not
  re-execution: the Decision keyword check is the untouched form (`- Decision: ______`, 1 match); the notify issue
  was already created in an earlier turn: #153 https://github.com/stempeck/agentfactory/issues/153, OPEN;
  `stempeck` replies = 0 on all four channels; the watcher is alive. Still HOLDING.
- 2026-12-14T07:54Z the watchdog relaunched the session again (progress backstop: no step progress, which is expected
  during a HOLD). Re-checked: the form is still untouched (`- Decision: ______`, line 83), the PR #152 head is still
  `d873786e`, OPEN, REVIEW_REQUIRED, and was last updated 02:55:20Z. #153 is OPEN and was last updated 02:55:26Z.
  `stempeck` has 0 replies on all four channels (the one #152 comment is CLAassistant's). The watcher is re-armed.
  Still HOLDING. `--phase-complete` was not run.
- 2026-12-14T09:55Z the session was relaunched after the 07:54Z re-check (watchdog progress backstop, which is expected
  during a HOLD). Re-checked: the form is still untouched (`- Decision: ______`, line 83), the PR #152 head is still
  `d873786e`, OPEN, REVIEW_REQUIRED, and was last updated 02:55:20Z. #153 is OPEN and was last updated 02:55:26Z.
  `stempeck` has 0 replies on all four channels. The watcher is re-armed. Still HOLDING. `--phase-complete` was not run.
- 2026-12-14T11:55Z the session was relaunched again (watchdog progress backstop, which is expected during a HOLD).
  Re-checked: the form is still untouched (`- Decision: ______`, line 83), the PR #152 head is still `d873786e`, OPEN,
  REVIEW_REQUIRED, and was last updated 02:55:20Z. #153 is OPEN and was last updated 02:55:26Z. `stempeck` has 0 replies
  on all four channels (the one #152 comment is CLAassistant's). The watcher is re-armed. Still HOLDING.
  `--phase-complete` was not run.
- **GATE-4 RESOLVED — 2026-12-14T12:44Z.** The watcher woke at 12:44:27Z on PR #152 → MERGED. `stempeck` merged #152 at
  12:43:26Z (merge commit `346c1df8`, head `d873786e` unchanged). 43 s later the operator sent af mail af-f2832e91 from
  the web console: "APPROVED - merged, please proceed to release stage, we will not be actually posting the Medium
  article or LinkedIn for this update, however we should proceed with the release." The merge on GitHub by
  `stempeck` corroborates the mail.
  - Medium draft: **SKIP** (not posted this cycle), transcribed into the draft's form with provenance. The text was not
    edited, so there is no new voice calibration source, the runbook Voice section is unchanged, and the paste vehicle is
    not re-rendered.
  - LinkedIn: **SKIP** (already skipped by the approved #151 plan, and the operator confirms it).
  - Both pieces go into the cycle report as skipped. Release: the operator directs us to proceed to the release stage.
  - Notify issue #153 is closed with a resolution comment.

## SELF-REVIEW

Reviewed `git diff origin/main...HEAD` (merge-base `3a3cbe48`; 4 commits: `5e41808f`, `89d5f369`, `d873786e`,
`a48d4243`). The first three are already on main, squash-merged as `346c1df8` via #152. `git diff origin/main HEAD`
is only this cycle's log and the draft's Decision form.

- Stale claims: none reintroduced. The README §5 and CHANGELOG `## Unreleased` text matches the GATE-3 verified
  record. "Twenty-eight formulas" still holds (28 `*.formula.toml` in `internal/cmd/install_formulas`). README
  quick-start numbering runs 1–5 with no gap or duplicate.
- Relative links: `docs/architecture/adrs/ADR-031-remoteonly-guard.md` and `USING_LITELLM.md` both exist. No other
  new links.
- Markdown: code fences are balanced (README and CHANGELOG fence counts are even), and the new table cells keep the
  three-column pipe layout. The new text has no TODO, FIXME or debug cruft.
- Cruft: the diff names no files outside `README.md`, `CHANGELOG.md` and `.marketing/cycle-af-48b34859-*`. The
  figure PNG is the article's real-output screenshot and is meant to be there. The working-copy edit to
  `.agentfactory/agents/marketing-cycle/CLAUDE.md` (a worktree path rewrite made by the harness) is not a cycle change.
  It is left uncommitted.
- Privacy mode: COMMITTED. `git check-ignore` does not exclude `.marketing/`, and the cycle artifacts appear alongside
  the doc changes, which is what committed mode expects.
- Finding to carry forward (not a defect in the diff): CHANGELOG's new section is headed `## Unreleased`. The operator
  has ordered a release, so the release stage must date the heading to the release tag (the runbook §2 says "semver tag"; a new feature on v0.6.0 makes it v0.7.0)
  with a follow-up on main, as v0.6.0 was dated by #148.
- Finding fixed: the GATE-4 Decision form and log record were uncommitted at entry. Committed as `a48d4243`.

SELF-REVIEW VERDICT: PASS

## TESTS (Step 15)

- `make test` (the runbook's test command) at HEAD `af0ff123`, the same code as main `346c1df8` (docs and `.marketing/`
  only on top of `3a3cbe48`): exit 0, 23 `ok` packages, 0 FAIL. The log is in the git-ignored
  `agents/marketing-cycle/maketest-head.log`.
- `make build`: exit 0 (skills in sync, `./af` built).
- CI on main: the `test` push run for the merge commit `346c1df8` is in progress (started 12:43:29Z). The scheduled run on
  `3a3cbe48` at 05:28Z passed, which means main's daily advisory-decay job, red since 2026-12-02, is green again now
  that #150 moved the pins. The release waits for the `346c1df8` run to pass.

## SELF-VERIFY

Contract: the Step 4 record (no `.designs/af-48b34859/design-doc.md`, so the contract is the approved runbook plus the
bead af-48b34859 / PR #150 assignment). Checked point by point.

- **Tier A: every STALE claim fixed, nothing unverified added: PASS.**
  - S1 (README has no `af remoteonly`): fixed by README §5 "Deliver on branches instead of pull requests" and the
    Command Reference line `af remoteonly on|off|status …`.
  - S2 (CHANGELOG has no #150): fixed by the `## Unreleased` section with three subsections. The heading gets its
    release date at the release stage (SELF-REVIEW carry-forward).
  - S3 (mergepatrol undersold): the Formulas table Review row now says "a merge workflow that resolves merge
    conflicts itself".
  - Every added claim is in the GATE-3 record (verdict PASS). Nothing has been added to the diff since GATE-3
    except the `.marketing/` records.
- **Tier B: every draft operator-resolved, none self-approved: PASS, with one documented deviation.**
  - Medium `cycle-af-48b34859-medium.md`: **SKIP**, from the operator's af mail af-f2832e91 (12:44:09Z). It came
    43 s after #152 was merged at 12:43:26Z, and the operator relayed it into this session. No agent was asked to
    write it, and I did not merge #152.
  - LinkedIn: **SKIP** under the approved #151 plan ("Medium only"), confirmed in the same mail.
  - Deviation: the operator gave the decision in af mail, not on the form. I wrote the keyword into the form,
    quoted the mail verbatim with its provenance, and recorded "Transcribed by the agent". The operator's channel
    is GitHub, and a #152 comment or review would have been the equivalent resolution. But the operator chose the
    web console and backed it with the merge, so their stated decision wins. SKIP is the most conservative reading,
    since it publishes nothing.
- **Tier law: no external posts by the agent: PASS.**
  - Everything the agent wrote went to the operator's own GitHub repo: issues #151 and #153, PR #152, and #151
    comments 7685873226 and 7685996747. Plus #153 comment 7699310470. The comment `APPROVE` (7685862579) is the
    operator's.
  - Nothing was posted, scheduled or submitted to Medium, LinkedIn or any community, and per the mail nothing
    will be this cycle.
  - Caveat: `gh api user` is `stempeck`, so agent and operator writes share one login on GitHub. The attribution
    above comes from the agent's own action records in this log, not from the login.
- **Voice law: PASS.** No draft came back EDITED. The one mechanics change to the operator's own words (#149 quote,
  "PR's" → "PRs") is listed in the draft's "Changes the agent made to YOUR text" block. The draft's single em dash
  sits in the `[FIGURE: …]` placeholder note, which is not paste copy. No voice calibration source was added this
  cycle.
- **Branch → PR, only the operator merges, never push to `main`: PASS.** #152 was merged by `stempeck` with merge
  commit `346c1df8`, committer "GitHub", which is a web merge. The agent only pushed `af/marketing-cycle-405f90`.
- **Privacy mode: PASS.** The runbook mode is COMMITTED. `git check-ignore` leaves `.marketing/` tracked, and the
  cycle artifacts show in `git diff --stat origin/main...HEAD` next to README/CHANGELOG.

SELF-VERIFY VERDICT: PASS

## Step 17 — Deliver: Tier A PR merged, release cut

- The Tier A PR is **#152** (https://github.com/stempeck/agentfactory/pull/152). It was opened at GATE-4, because the
  runbook routes review to a PR, and that PR is the operator surface for both drafts and Tier A. No second PR was
  opened: #152 already carried README + CHANGELOG + the cycle records.
  - The operator `stempeck` merged it at 12:43:26Z as `346c1df8`.
  - PR CI was green: unit, integration, web-unit, regen, advisory-decay, supply-chain-lint, toml-conformance.
    license/cla is the CLA bot, not CI.
  - `346c1df8^{tree}` == `d873786e^{tree}` == `74c1d37b`, so the PR-tested tree is exactly main. I tagged at
    once without waiting for the post-merge push run (memory 2026-11-01 "tag at once").
- Release recommendation + CI + main health posted on #152 (issuecomment-7699433561). The manager has the org record by
  af mail.
- Release decision: **YES** (operator mail af-f2832e91: "however we should proceed with the release").
  - **v0.7.0** published at https://github.com/stempeck/agentfactory/releases/tag/v0.7.0, with `--target main`
    after confirming `origin/main` == `346c1df8`. The tag resolves to `346c1df8`. It is Latest, not a draft or
    prerelease.
  - Title: "v0.7.0 — deliver on branches instead of pull requests, mergepatrol resolves merge conflicts, pins off
    known advisories".
  - Notes: the CHANGELOG `## Unreleased` section at `346c1df8` plus Downloads, produced by `release-notes.sh`.
    Relative links (ADR-031, USING_LITELLM.md) are rewritten to `blob/v0.7.0/…`, because a relative link
    resolves against `/releases/tag/` on GitHub and would 404. v0.5.0's notes carry one such broken link.
  - Assets: `agentfactory_v0.7.0_linux_{amd64,arm64}.tar.gz` + `SHA256SUMS`, built deterministically by
    `release-build.sh v0.7.0 346c1df8` with Go 1.27.5 (= the test.yml pin), `CGO_ENABLED=0`, `-trimpath`, no
    `main.sourceRoot`.
  - amd64 `e0a62454dde0ae596ba602153a8a4ddf42317194e66aa67f6417d9dc54d797ea`
  - arm64 `7fb1412bc0f1eec7ce12f4216bb00a2ad228018f3fc4703757f8ab63a6fe6ed9`
  - Verified from the published copy: `gh release download` → `sha256sum -c` OK for both, and the arm64 `af --version`
    → `af version v0.7.0`.
- Carry-forward: the CHANGELOG heading at the tag is still `## Unreleased`, and the notes say so. The close-out PR
  dates it `## v0.7.0 — 2026-12-14` on main, as #148 did for v0.6.0.

## STEP-18 PHASE 5 — PUBLISH SUPPORT: RESOLVED SKIP (2026-12-14)

- No piece is approved for publishing. The Medium draft was resolved SKIP at GATE-4, and LinkedIn was SKIP under the
  approved #151 plan. Both decisions come from operator mail af-f2832e91: "we will not be actually posting the Medium
  article or LinkedIn for this update".
- Checklist written: `.marketing/cycle-af-48b34859-publish-checklist.md`. It keeps the order (Medium first, no
  LinkedIn piece) and the mechanics for a later publish, and its `## Operator Record` form reads Medium = SKIP,
  LinkedIn = SKIP, with provenance.
- Paste vehicle: not refreshed. Nothing is being published, and its only link is the repo. Phase 6 deletes it as
  regenerable scaffolding.
- Notify issue #154 was opened from the checklist (`--body-file`) and closed at once with a resolution comment, since
  the gate's condition (every piece has a URL or SKIP) was already met. The operator is not asked to decide again.
- Homepage: unchanged, because no article shipped, so there is no recorded URL to validate against
  `### homepage-allowlist`. It stays the cycle af-b6091b1a Medium URL.

## PHASE-6 (Step 19, 2026-12-14) — verify every published page

Tier B URLs: none. The operator chose SKIP for both Medium and LinkedIn (af-f2832e91), so no social page exists. The
surfaces published this cycle are both Tier A, so they are verified against the same checklist: the v0.7.0 release page
and the README on `main` (§5 + rows). Mode: full. Playwright's MCP browser had no Chrome (`/opt/google/chrome/chrome`
not found), so screenshots were taken with the bundled headless Chromium
(`~/.cache/ms-playwright/chromium_headless_shell-1248`), together with a full-content fetch of GitHub's own rendered HTML
from the API.

URL: https://github.com/stempeck/agentfactory/releases/tag/v0.7.0
1. Literal `##` / `**` / fences / raw `[text](url)`: none. In the rendered `body_html` (API html+json, code spans
   excluded) the counts were: literal heading markers 0, `**` 0, fences 0, raw links 0, stray backticks 0. The page has
   4 `<h3>` sections and 10 list items. The screenshot confirms it: every command shows as code. The one `## Unreleased`
   is inside a code span on purpose, because it names the CHANGELOG heading.
2. Missing, duplicated or placeholder images, stray alt text: none. The notes carry no images. Assets show 5 (amd64 and
   arm64 tar.gz, SHA256SUMS, and 2 source archives), each listed once. All 13 links resolve: blob/v0.7.0 CHANGELOG.md,
   USING_LITELLM.md and ADR-031 each return 200, #150 returns 200, and `releases/download/v0.7.0/SHA256SUMS` returns 200.
3. Subtitle as body paragraph / stray leading `# `: none. The title sits in the release title field with the Latest
   badge, the tag reads `v0.7.0` → `346c1df` (verified check), and the body opens with the summary paragraph.
4. Repo checks: the homepageUrl is unchanged on purpose. It is still the cycle af-b6091b1a article, because no article
   shipped this cycle (step 18 exit criterion). That article is live in the Medium RSS (3 matches for `aaa59c59175e`).
   Topics include all 4 runbook primary topics (claude-code, ai-agents, multi-agent-systems, agentic-ai; 18 topics in
   total), and `search/repositories?q=topic:<t>+agentfactory` lists `stempeck/agentfactory` for each of the 4.

URL: https://github.com/stempeck/agentfactory#5-deliver-on-branches-instead-of-pull-requests (README on `main`)
1. Literal `##` / `**` / fences / raw `[text](url)`: none. The §5 slice of GitHub's rendered README (API
   `application/vnd.github.html`, code excluded) gave 0 for every marker. The heading renders as a heading, and the
   3-line command block renders as one `<pre>`. The screenshot of that rendered HTML (github-markdown-css) confirms it.
   The Formulas row ("a merge workflow that resolves merge conflicts itself"), the Skills row ("with key results you
   can measure") and the Command Reference line (`af remoteonly on|off|status`) are all present in the rendered text.
2. Missing, duplicated or placeholder images, stray alt text: none. §5 has no images, and its one link,
   `docs/architecture/adrs/ADR-031-remoteonly-guard.md`, resolves (blob/main returns 200).
3. Subtitle as body paragraph / stray leading `# `: none. "### 5." renders as an h3 under Usage, numbered after §4.
4. Repo checks: same repo-level results as above (homepage unchanged on purpose, 4/4 primary topics indexed).

Findings to post on the publish issue: none, so no search/replace pairs were needed.
Cleanup: deleted the diagnostic screenshots and fetch dumps (`agents/marketing-cycle/p6/`, and `rss/` from Step 12),
and removed the paste vehicle `.marketing/cycle-af-48b34859-paste.html` with `git rm`. It can be regenerated from the
draft with `fig-src/md2paste.py`. The draft's `[FIGURE: …]` note still names it as the place the figure was embedded,
which is historical.

PHASE-6 VERDICT: PASS

## STEP-20 PHASE 7 — ledger and report (2026-12-14)

- `announced-ledger.md` has two new rows: the Tier A docs refresh for #150 (PR #152) and the v0.7.0 release. There is
  also a SKIP note for Medium and LinkedIn (no social row claimed), and the untold backlog is updated for af-48b34859.
  The previous backlog is kept as "Prior backlog (cycle af-b6091b1a)".
- `cycle-af-48b34859-report.md` covers what shipped, what was skipped and why, the operator-click items, voice and
  channel learnings, process notes, the top 3 for next cycle, and a recrawl check around 2026-12-28.
- Persisted in committed mode. #152 had already merged, so the ledger, report, log, publish checklist, Decision form,
  paste-vehicle removal and the CHANGELOG `## Unreleased` → `## v0.7.0 — 2026-12-14` heading go on a short
  `marketing/cycle-af-48b34859-state` branch off `main`, which is PR'd immediately.

## STEP-21 — cleanup (2026-12-14)

- The state PR from Phase 7 is #155 (https://github.com/stempeck/agentfactory/pull/155), from
  `marketing/cycle-af-48b34859-state` off `main` `346c1df8`.
- Manifest gate: `cycle-af-48b34859-screen-refusal.png` matched no artifact pattern. It is declared in the runbook's
  `## Standing Assets` because the unpublished Medium draft on `main` embeds it, it is next cycle's top candidate, and it
  is real output from a scratch factory that cannot cheaply be recaptured. This follows the af-a6b105d1 precedent and is
  visible to the operator in #155. The rerun prints "MANIFEST: all files accounted for".
- Paste vehicles: none left in `.marketing/`. The only other copy was inside the release build tree
  `agents/marketing-cycle/release-v0.7.0/src/`, which is deleted.
- The git-ignored agent-dir scratch is deleted: the release build tree (the assets are already on the release and
  verified), the `af-head` scratch binary, the `make test` logs, the issue and PR body drafts, the GATE-4 watcher
  script, and `fig-src/` (paste-check screenshot, figure sources). `md2paste.py` was saved verbatim to the memory vault
  first, and the report and checklist now point there instead of the git-ignored path. `release-build.sh` and
  `release-notes.sh` were already in the vault (2026-11-29 note).
- Stash: the one entry, `stash@{0}` "wt-52363c-pr733-cruft-claudemd", belongs to another worktree's session (the stash
  stack is shared), so it was left alone. The working-copy edit to `agents/marketing-cycle/CLAUDE.md` is the harness's
  worktree path rewrite, not cycle work, and is left uncommitted.
