# Cycle af-d58272f2 — Execution Log

## Assignment (bead af-d58272f2, urgent)

Bead text, verbatim: "https://github.com/stempeck/agentfactory/pull/165"

Reading applied to this cycle: a full marketing cycle whose subject is the work merged in PR #165
(resolves #164). PR #165 merged 2026-12-31T21:24:20Z as `50565df2`. No `flagship_hint` was passed, so
the story is ranked, proposed and held for approval at GATE 2.

## Step 1 — Load context and verify assignment

- Authenticated identity: `gh api user -q .login` → `stempeck`. This matches the runbook `## Operator`
  section (GitHub `stempeck`). No mismatch.
- Repository: `gh repo view` → `stempeck/agentfactory`.
- Runbook: `.marketing/approach.md` is present and was read in full. It has `Runbook-Decision: APPROVED`
  and `Privacy-Decision: COMMITTED`.
- Ledger: `.marketing/announced-ledger.md` is present. The last row is the v0.8.0 release (2026-12-27,
  tag → `772c2862`). Cycle af-2c7791e3's state PR #163 has since merged (`563fde1c`).

## Steps 2–5

- Step 2: runbook present and approved (`grep '^Runbook-Decision: APPROVED$'` and the
  `Privacy-Decision: COMMITTED` grep both pass; `git check-ignore --no-index` is clean).
- Step 3: on worktree branch `af/marketing-cycle-ec6488`; `HEAD == origin/main == 50565df2`, so the
  rebase is a no-op. The one unstaged change is the factory's rewrite of the agent `CLAUDE.md`
  working-directory line; it is never committed.
- Step 4: no `.designs/af-d58272f2/design-doc.md`; the runbook is the contract.
- Step 5: `make test` on `50565df2` → exit 0, 24 packages ok, none failed. Main CI `test` on `50565df2`
  is green.

## GATE-1

1. **Is every STALE claim backed by quoted evidence from the Claim Verification Map commands?** Yes.
   - README:343 "Twenty-eight formulas": `ls internal/cmd/install_formulas/*.formula.toml | wc -l` → `29`.
   - README:356 "Thirteen skills": `ls -d internal/cmd/install_skills/*/ | wc -l` → `14` (adds `singularity`).
   - README:145–146 `repos` of only one factory: USING_AGENTFACTORY.md:843 "each one's install lists the
     repository in `repos`, so each one's `af up` starts a dispatcher"; `internal/cmd/install.go:64–65`
     "dispatch.json's repos is set to this project's own GitHub repository, read from its origin remote".
   - README:186 `af up` comment: `internal/cmd/up.go:512` "start the dispatcher when configured";
     `.agentfactory/startup.json` `"start_dispatch": true`.
   - docs/agent-lifecycle.md:111 "stop everything": `af down --help` "A stop acts only on the sessions of
     the factory it is run in."
   - CHANGELOG.md: `sed -n '1,8p' CHANGELOG.md` → the top section is `## v0.8.0 — 2026-12-27`; `git show
     --stat 50565df2` lists no CHANGELOG.md.
2. **Is every NEW feature absent from `announced-ledger.md`?** Yes, checked with `grep -ciF`:
   `singularity` 0, `Settled on the pull request` 0, `settle` 0, `LiteLLM import` 0, `login shell` 0,
   `dispatches at once` 0, `tmux servers` 0, `Codex 0.180` 0, `gpt-6` 0, `models-behind` 0, `GATE 6` 0,
   `verify-teardown` 0, `ADR-033` 0, `ADR-021` 0. `teardown` has 4 hits: line 13 is the v0.2.0 row
   "operator-only factory teardown" (the earlier feature; #165's lineage detection, per-factory scoping,
   exit 3 and `.runtime/teardown.log` are not in it), and lines 167/180/187 are the memory vault's
   "remember across teardowns". `recovering` has 3 hits, all "self-recovering agents", not #165's
   `recovering` signal fix. `repos` has 1 hit, the af-2c7791e3 `quickdocker.sh --name` row, which does
   not mention `repos` being filled at install.
3. **Does the snapshot record description, topic count, latest release and homepage right now?** Yes. The
   audit snapshot quotes `gh repo view --json description,repositoryTopics,latestRelease,homepageUrl`
   run 2026-12-31: the description verbatim, 18 topics, latest release v0.8.0 published
   2026-12-27T17:28:48Z, homepage the cycle af-2c7791e3 Medium URL, and pinned items `agentfactory`,
   `stempeck`.
4. **Were any gh calls skipped due to auth/scope errors?** No. `gh api user`, `gh repo view`,
   `gh api graphql` (pinnedItems), `gh pr view 165`, `gh pr list`, `gh issue list`, `gh label list` and
   `gh run list` all returned data.

GATE-1 VERDICT: PASS

## Step 6 — Phase 1 audit (summary)

- `.marketing/cycle-af-d58272f2-audit.md` written: NEW (11 items from #165), STALE (6, each with a fix),
  STORY-WORTHY (4).
- Real output captured for the flagship candidate: `singularity.py prove` run against a throwaway git repo
  in the git-ignored agent dir (`--repo …/sgrepo --state …/sgstate`) → 92 `ok` lines, "92 of 92 known
  cases judged correctly. Ruler d1d03b9ffb43.", real 42.6 s, exit 0, no model calls. The copy inside this
  checkout refused, by design: "refused: this copy of the ruler is inside the work being judged. Run the one
  under /home/dev/af/agentfactory/.claude/skills/singularity".

## Step 8 — Phase 2 story proposal

- `.marketing/cycle-af-d58272f2-story.md` written: pick = **singularity** (#165 headline); ranking of 7;
  default plan = Tier A now, Medium draft waits for one real singularity cycle the operator starts;
  alternative "prove only"; channels default Medium only; v0.9.0 flagged for the deliver gate.

## GATE 2 — HOLD for operator story approval

- Notify issue: **#166** https://github.com/stempeck/agentfactory/issues/166 (proposal inline, signed
  `[agent: marketing-cycle]`).
- Decisions page: raised **af-9c38e658** "Marketing story for #165: singularity?" (`--issue 166`, options
  approve / prove-only / end-cycle, each with its implication; non-blocking).
- HOLD: `af done --phase-complete --gate` is not run until an operator keyword is recorded in the story
  file's `## Operator Decision` form.
- **2026-12-31T22:40:03Z — resolved: APPROVE** by `stempeck` (OWNER, unsigned, not via an app) on #166,
  https://github.com/stempeck/agentfactory/issues/166#issuecomment-8267173498. Verbatim: "APPROVE". No
  notes: defaults hold (singularity; Medium only; the draft waits for one real singularity cycle the operator
  starts). Recorded in the story form; #166 closed with a signed comment; Decisions twin af-9c38e658:
  `af decision withdraw` refused ("af decision withdraw is for the supervisor or the operator"), so the
  supervisor was mailed to withdraw it as answered on #166.

## Step 10 — Phase 3 Tier A refresh

Commit `e91cce03` on `af/marketing-cycle-ec6488` (README.md, docs/agent-lifecycle.md, CHANGELOG.md). Every
audit STALE item is fixed:
1. README:343 → "Twenty-nine formulas"; new table row "Self-improvement | `singularity`".
2. README:356 → "Fourteen skills"; new `/singularity` row.
3. README Docker `--name`: each install lists the repository in `repos`; turn the dispatcher off in every
   other factory with `jq '.start_dispatch = false' .agentfactory/startup.json | af config startup set`
   (USING_AGENTFACTORY.md:843, verbatim).
4. README §2 `af up` comment adds "and the dispatcher", plus `repos` is filled from `origin` at install,
   linked to USING_AGENTFACTORY.md#dispatch-commands--configuration.
5. docs/agent-lifecycle.md: `af down --all` → "stop every agent of this factory, and orphaned agent
   processes", plus a paragraph: per-factory stops, agent-run factory stops refused with exit 3,
   `.runtime/teardown.log`.
6. CHANGELOG: `## Unreleased` for #165.

Additions: README §7 "Let an agent improve your repository, one proven pull request at a time" (singularity);
README §6 one paragraph on PR-reply settlement; Command Reference `af down` comment.

New claims verified before writing (source → claim):
- `internal/cmd/install_formulas/singularity.formula.toml:590–595` three judges; `singularity.py` `tally`
  `need = len(side) // 2 + 1` (two of three) and any blocker sinks it; `PROBE_RUNS = 3`; `quality()` caps at
  10 (`max(1, 10 - …)` for a landed PR, 0 otherwise); `FOUND`/`SAID` costs.
- formula:827–833 loop via `af handoff`, stops on `af down singularity` or removing the schedule;
  `internal/config/dispatch.go:28,59,61` `crons` with `name`/`every`; formula:142 default label
  `pr-review-increment-workflow`; role template "you do not comment on it, label it, approve it, merge it or
  close it"; `agent-gen-all.sh:168` generates every shipped formula.
- `singularity.py` `factory_root` + main: the factory-root copy runs at the factory root
  (`top == root`), so README uses `S="$(af root)/.claude/skills/singularity/scripts/singularity.py"`; the
  skill is tracked at `.claude/skills/singularity/SKILL.md`.
- `internal/cmd/root.go:30` `teardownRefusedExitCode = 3`; `agent-gen-all.sh:59`;
  `internal/cmd/teardown_record.go:32–36` `.runtime/teardown.log`; `af down --help` per-factory text;
  `.github/workflows/test.yml:227–228` `make verify-teardown`.
- `app.js:3765` "Settled on the pull request"; `af decision reopen --help` (operator only);
  `af decision track --help`; `reply_signature_guard.go:19,31`; fable-review / gpt-fable-review /
  ultra-review added "a question is answered by a reply in its thread; resolving a thread without a reply…".
- `quickstart.sh:100` `CODEX_VERSION="0.180.0"` (was `0.164.0` at `50565df2^`); `.agentfactory/litellm.yaml`
  `gpt-6.2-sol`, `gpt-6.1-terra`, `gpt-6-luna`; `.github/advisory-audit.sh:632,684` `models-behind`;
  `internal/cmd/gateway_backend.go:100` `gatewayRelaunchBound = 120 * time.Second`.

Issues filed: none. The audit found no real gap beyond the stale claims fixed here.

Release decision (noted, not executed): #165 is merged at `50565df2`, unreleased, and main is green. A new
agent, the teardown guard and PR-reply settlement is a meaningful boundary for **v0.9.0**. Asked at the
deliver gate.

## GATE-3

Diff checked: `git diff origin/main...HEAD` at `4144b910` (public docs: README.md, CHANGELOG.md,
docs/agent-lifecycle.md; plus this cycle's `.marketing` records). Added lines were extracted mechanically
(`grep '^+'`) and every command, flag, count and link was pulled out with `grep -oE`.

1. **Commands, flags or subcommands not proven this session: none.** Every one was checked with `--help` on
   an `af` built from this tree: `af config dispatch set`, `af config startup set`, `af decision reopen`,
   `af decision track`, `af gateway auth status --json`, `af install --agents`, `af install --litellm`,
   `af root`, `af up`, `af down`, `af down --all`, `af sling --agent`, `af prime` → all "ok". `af up
   singularity` / `af down singularity` / `af up supervisor` / `af down supervisor` are `af up|down
   <agent>` (`af up [agents...]`, `af down [agent...]`). `singularity.py status` / `loop` are subcommands
   in `singularity.py --help` ("status  the scoreboard…", "loop  which links of the self-improvement loop
   are closed…"). `jq '.start_dispatch = false' …` is verbatim from USING_AGENTFACTORY.md:843; the
   `jq '.workflows += …'` line and `gh label create pr-review-increment-workflow` are verbatim from the #165
   body and #164, and the label is the formula default (`singularity.formula.toml:142`).
2. **Counts not recounted: none.** "Twenty-nine formulas" ← `ls internal/cmd/install_formulas/*.formula.toml
   | wc -l` → 29. "Fourteen skills" ← `ls -d internal/cmd/install_skills/*/ | wc -l` → 14. "three runs of
   three" ← `PROBE_RUNS = 3`. "Three fresh sub-agents … Two of the three" ← formula:590–595 and `tally`
   `need = len(side) // 2 + 1`. "scores 10" ← `quality()` `10 - …`. "ten decided pull requests" ←
   `WINDOW = 10`. "exits 3" ← `internal/cmd/root.go:30`. "120 seconds" ← `gateway_backend.go:100`. Codex
   "0.180.0 (from 0.164.0)" ← `quickstart.sh:100` and `git show 50565df2^:quickstart.sh`. Two counts that
   could not be recounted from the tree ("about 408" tmux servers, "Nine" stub-only test files, both from
   the #165 body) were **removed** in `4144b910`; `grep -cE '408|Nine'` on the added lines → 0.
3. **URLs not fetched or built from a verified pattern: none.** The public docs diff adds no absolute URL
   (`grep -oE 'https?://…'` → empty). Its relative links are all tracked files (`git ls-files
   --error-unmatch`): `.claude/skills/singularity/SKILL.md`, `USING_LITELLM.md`, `docs/formulas.md`,
   ADR-021, ADR-030 and ADR-033 at their exact paths. The anchor
   `USING_AGENTFACTORY.md#dispatch-commands--configuration` is GitHub's slug for the heading
   `### Dispatch Commands & Configuration` (present once). The `.marketing` records' URLs come from gh
   output this session: #166 and its comment (`gh issue create`, `gh api …/comments/8267173498`), PR #165
   (the bead), and the homepage (`gh repo view`).
4. **Unshipped promises outside a Roadmap: none.** `grep -niE 'soon|coming|planned|future|will (be|ship|land|add)|upcoming|roadmap'`
   on the added lines → no match (exit 1).

GATE-3 VERDICT: PASS

## Step 12 — Phase 4 Tier B drafts

- Voice recalibrated first: runbook §1 Voice (2026-09-22, 2026-11-01 and 2026-12-27 calibrations) and §Voice;
  the newest final `cycle-af-2c7791e3-medium.md` revision 3 (read in full, incl. revision notes) and the live
  article's operator title "A factory of agents need you to decide things ALL the time".
- **Long-form (Medium):** `.marketing/cycle-af-d58272f2-medium.md`, revision 1, with a DRAFT header and the
  GATE-4 feedback form. Title "Every agent in my factory waits for me to hand it work. This one finds its own -
  and has to PROVE it." Subtitle (131 chars) carries "Claude Code", "multi-agent orchestration",
  "self-improving". Body: hook (who hands out work nobody noticed? better according to whom?) → claim before
  build → ruler + `prove` → blind judges → one change, one PR → my merge is the score → also landed (teardown
  guard with the operator's #164 words; PR-reply settlement) → get it → question + "Happy to help." + motto.
  No limitations set piece and no token-cost line (runbook Step 4 and the 2026-11-01 calibration; both stay in
  the README and SKILL.md).
- Claims added in Phase 4, verified: `STEP, HIGH = 5, 9` (five answers averaging 9+); `FOUND` blocker 3 /
  should-fix 1, `SAID` change 2 / question 1 / overrule 0; `quality()` 0 for an unlanded PR; role template
  "In agentfactory's own repository, you improve agentfactory: the formulas, the binary, the other agents and
  yourself."; issue #164 Objective quote "The GOAL is to PREVENT the agents, not to recover or inform.
  PREVENTION." (operator).
- **Figure 1 captured:** `.marketing/cycle-af-d58272f2-screen-prove.png` (1760×1352, 2× render of a terminal
  HTML built verbatim from the command's output). The command was run from the throwaway repo `sgrepo/`:
  `python3 -B "$S" --state ../ledger prove | tail -25` → exit 0; the output is byte-identical to an earlier
  `--state ../sgstate` run (`diff` → IDENTICAL). Declared in the runbook's Standing Assets.
- **Figures 2 and 3 not captured, noted at their marks:** `-screen-pr.png` (singularity's first real PR) and
  `-screen-status.png` (the real `status` scoreboard after the operator answers). Both wait for the real
  singularity cycle the operator approved waiting for (#166). As of this step the factory has no
  `pr-review-increment-workflow` label and `singularity` is `stopped` in `af agents list --json`.
- **Short-form (LinkedIn): SKIP**, by the approved default "Medium draft only" (#166). No draft written.
- **Paste vehicle:** `.marketing/cycle-af-d58272f2-paste.html` rendered from the draft by md2paste.py (the
  memory-note copy, adapted to read `![alt](src)` images and show each pending figure as a red dashed
  "FIGURE PENDING - do not paste this box" block; the repo link is an `<a>`). Checked with a headless-Chromium
  screenshot: headings, code, figure 1, both pending boxes, links and list render.

## GATE 4 — HOLD for operator draft approval

- Branch pushed: `af/marketing-cycle-ec6488` at `41fbd5e9`.
- Review PR: **#167** https://github.com/stempeck/agentfactory/pull/167. Tier A summary, then the Medium draft
  revision 1 inline (figure 1 by `blob/af/marketing-cycle-ec6488/…?raw=true`, HTTP 200 image/png), the four
  commands that start the real singularity cycle, the "prove only" alternative, the circle-origin question,
  and READY / EDITED / SKIP. Signed `[agent: marketing-cycle]`.
- Notify issue: **#168** https://github.com/stempeck/agentfactory/issues/168 (points to #167).
- HOLD: `af done --phase-complete --gate` is not run until the medium draft's `## Operator Decision` form
  carries READY, EDITED-and-reconciled, or SKIP. Under the approved plan, READY also needs figures 2 and 3
  from a real singularity cycle, or the operator's "prove only".

### GATE 4 — operator comment on #167 (2026-12-31T23:58:37Z, stempeck)

Verbatim: "unit test failing. also, you won't have actual screenshots of singularity running unless you
actually run it, take the screen shots you want along the way, and then put them in the article. I approve
of you slinging it to let it run and whatever it comes up with we can just leave as an open pull request so
that you can get screenshots along the way. make the additions and fix whatever broke the unit test."

Not a Decision keyword: the gate stays held. It is the operator's instruction for the additions.

- **Unit test:** `TestQuickdockerName_KR3_DerivedNameUnchanged/git@github.com:owner/repo.git/--web` failed in
  run 53051020413. Cause: the docker stand-in appended each call with bash `printf`, which flushes at every
  newline, so the bridge relay's multi-line `python3 -c` record went out in several writes and the
  concurrent `docker inspect` record landed between them. Reproduced with 400 concurrent multi-line
  records (12-33 corrupted old, 0 new, three rounds). Fix in `internal/cmd/quickdocker_test.go`: one line
  per record (`\x1d` for newline, restored by `readCalls`).
- **Singularity slung:** `af sling --agent singularity --bare` → instance af-e92c54da (18 steps). `--bare`
  because the operator gave no direction. No review label created and `dispatch.json` untouched: its pull
  request stays a plain open PR, per the operator.
- Reply on #167: https://github.com/stempeck/agentfactory/pull/167#issuecomment-8268716309
- **Singularity stopped, re-dispatch via manager:** slung from this session it shared wt-ec6488 (a
  specialist caller shares its worktree, #188; `sling.go` worktree resolution), and its branch-setup step 6
  runs `git checkout -B singularity-try origin/main` in its checkout. Stopped with `af down singularity` on
  step 1, before any git operation; branch and working tree intact. Mailed the manager to run
  `af sling --agent singularity --bare --reset` (own worktree; closes af-e92c54da's beads; `FindByAgent`
  finds no worktree listing singularity, so wt-ec6488 is untouched). Correction posted on #167. Leftover
  untracked `.agentfactory/agents/singularity/` in wt-ec6488, removed at cleanup.
- **2027-01-01T02:15Z — still held.** PR #167 CI is green on `07384e85` (unit, web-unit, integration, regen,
  toml-conformance, supply-chain-lint, advisory-decay pass; only `license/cla` pending). No operator Decision
  keyword on #167 or #168. `singularity` is still `stopped` and the manager is idle. Worktree metas list no
  singularity (wt-754468 supervisor, wt-ec6488 marketing-cycle, wt-ef576b manager), so a `--reset` from the
  manager removes no worktree. Sent the manager a follow-up with the exact command and the operator's words.
- **Singularity running (verified).** Manager mail af-8686c916: instance af-dced6ce5, slung with
  `af sling --agent singularity --bare --reset`. Checked: `af agents list --json` → `running: true`, step
  "Make the charter say what must never get worse (Poka-yoke)"; `git worktree list` → `wt-968924
  [singularity-try]`, its own worktree; tmux `af-singularity` present; wt-ec6488 still on
  `af/marketing-cycle-ec6488`, clean against origin. Inputs: `direction` empty, `review_workflow`
  `pr-review-increment-workflow` (no such label exists, so no review workflow fires), `operator_handle` and
  `orchestrator` `manager`. Screenshot capture starts now, read-only.

### GATE 4 — operator comment on #167 (2027-01-01T03:02:03Z, stempeck, OWNER, not via an app)

Verbatim: "I don't see the screenshots in [file:///…/.marketing/cycle-af-d58272f2-paste.html], either add them or
remove the placeholder and don't add them. I prefer we add them but they're not there." (Also pinged by web-console
mail af-ec1f0e9c.) Not a Decision keyword: the gate stays held. Acted on it as the draft's additions:

- **Watcher:** `sg-captures/watch.sh` (git-ignored agent dir) saves singularity's tmux pane (`capture-pane -e`) at
  every step change, read-only. Steps seen by 03:02Z: charter → floor → look → imagine → register claim → build.
- **Figure 2 added:** `cycle-af-d58272f2-screen-claim.png` (1560×1490), rows 351-380 of the step-5 save
  `05-end-20270101T025903Z.ansi`, rendered by `fig-src/ansi2html.py` (the pane's own SGR colours) and
  screenshotted at 2× in headless Chromium. It shows `s001 registered against 50565df295be: The unit test that
  proves the ruler no longer fails when a correct proof takes longer than three minutes: it waits for as long as
  go test's -timeout allows.` The new paragraph under it is verified: "first" ← claim id `s001`; 3-minute deadline
  and slow host ← singularity's step-4 summary and the probe's name "slow-host probe"; "fail three times … before
  it built anything" ← `probe_fails_as_said` (`PROBE_RUNS` runs, each must fail as predicted) and the
  step-closed line.
- **Status placeholder removed:** it needed the operator's answer on singularity's pull request, and the operator
  asked for that pull request to stay open.
- **PR figure still marked:** captured when singularity opens its pull request.
- Paste vehicle re-rendered with `fig-src/md2paste.py`; headless-Chromium check: both `<img>` load (natural width
  1560 and 1760), one pending box (the PR figure), headings, code and links render.
- Runbook Standing Assets: figure 2 declared.

### GATE 4 — singularity's cycle finished; revision 3 of the Medium draft

- Watcher `steps.log`: 14 steps from 02:15Z to 04:06Z (charter, floor, look, imagine, register claim, build, read,
  be measured, be judged, verify honesty, keep or drop, get better, clean up and push, hand over), then
  `singularity not running (status stopped)` at 04:06:56Z. Dispatched, so the session ended after one cycle
  (formula: "Woken by the schedule or dispatched: the session ends here").
- Its output: issue **#169** and PR **#170** "The ruler's proof test no longer fails when the host is slow"
  (`singularity-s001` → `main`, 1 file `internal/cmd/singularity_test.go`, +9/-2, OPEN). Left open per the
  operator. Nothing of it was touched: no comment, label or review from this agent.
- **Figure 3** `cycle-af-d58272f2-screen-judges.png` (1624×928) and **figure 4** `cycle-af-d58272f2-screen-pr.png`
  (1820×1144): clips of https://github.com/stempeck/agentfactory/pull/170 (public), unauthenticated headless
  Chromium, light theme, 2×. Clip boxes were taken from the DOM (`h3` "How it was tested" to the end of the judges'
  `li`; title to the end of "Problem", with the sidebar excluded).
- New paragraphs, each verified against PR #170's body: "3 of 3 judges chose it … 1.67 of 10" ← "3 of 3 blind judges
  chose it, worth 1.67 of 10"; "barely … could not reproduce the slow proof" ← the third judge; "One test file, 9
  lines in and 2 out" ← `gh pr view 170` files/additions/deletions; "failed 3 of 3 before and passed 3 of 3 after" ←
  How it was tested; "what I give up" ← What changes for you; "one of two failing tests on that host … may be
  luck" ← Known and left.
- The pull-request placeholder was replaced. No placeholder remains (`grep -c '\[FIGURE'` → 0). Paste vehicle
  re-rendered; headless check: 4 `<img>` load (natural widths 1560, 1760, 1624, 1820), 0 pending boxes.
- Runbook Standing Assets: figures 3 and 4 declared.

### GATE 4 — resolved: READY (2027-01-01T05:46:56Z)

- stempeck (OWNER, unsigned, not via an app) on #167,
  https://github.com/stempeck/agentfactory/pull/167#issuecomment-8274237737. Verbatim: "APPROVE. I'll post to
  medium later, go ahead with finalizing and release." Also pinged by web-console mail af-01dabf0c.
- Mapped to **READY** ("READY to approve for publishing"): an unqualified approval of the draft with no edits.
  Branch head unchanged (`bf268eb7`), so the approved copy is revision 3 and the paste vehicle stands.
- Recorded in the medium draft's `## Operator Decision` form. LinkedIn stays SKIP (approved default, #166).
- Carried forward: "go ahead with finalizing and release" is the operator's release go-ahead for the deliver
  step (v0.9.0 proposed there); "I'll post to medium later" means Phase 5/6 wait for the operator's post.
- Notify issue #168 closed with a signed comment.

## SELF-REVIEW

Reviewed `git diff origin/main...HEAD` and `git log --oneline origin/main..HEAD` at `e3360668` (11 commits;
origin/main `50565df2` is an ancestor, so the branch is on current main). 14 files: README.md, CHANGELOG.md,
docs/agent-lifecycle.md, internal/cmd/quickdocker_test.go, and this cycle's `.marketing/` records.

1. **Stale claims reintroduced: none.** The public docs diff is unchanged since GATE-3 (`4144b910`); later commits
   touch only `.marketing/` and `internal/cmd/quickdocker_test.go`. README counts stay "Twenty-nine formulas" and
   "Fourteen skills" (recounted at GATE-3: 29, 14).
2. **Broken relative links: none.** Every relative link on an added line is a tracked file (`git ls-files
   --error-unmatch`): `.claude/skills/singularity/SKILL.md`, `USING_LITELLM.md`, `docs/formulas.md`,
   ADR-021/030/033 at their exact paths. The anchor `USING_AGENTFACTORY.md#dispatch-commands--configuration` has
   its heading at USING_AGENTFACTORY.md:187. No in-page anchor was added. The README has no table of contents, and
   the numbered sections run 1-7 in order.
3. **Markdown that renders differently on the host: none found.** The new README §7 uses plain bullets and fenced
   `bash` blocks. `git diff --check` (excluding PNGs) → clean. The paste vehicle was checked in headless Chromium:
   4 images load, 0 pending boxes.
4. **Cruft: none.** No TODO/FIXME/XXX/debug lines on added lines. Watcher, renderers, pane saves and scratch figures
   stay in the git-ignored agent dir (`.gitignore:64 .agentfactory/agents/**`). The four committed PNGs are the
   article's declared figures (runbook Standing Assets). The untracked `.agentfactory/agents/singularity/` left from
   the first, stopped sling is not in the diff; it is removed at cleanup (Step 21).
5. **The code change:** `quickdocker_test.go` changes only the test's docker stand-in (one write per record,
   `\x1d` for newline, restored in `readCalls`). Its comment says WHY: a workaround for a bash flush race. PR #167 CI
   on `07384e85` is green (unit, web-unit, integration).
6. **Privacy mode: COMMITTED** (runbook `Privacy-Decision: COMMITTED`). `.marketing/` cycle artifacts appear next to
   the doc changes, as they should.
7. **Finding, noted and not changed (approved Tier B copy):** the Medium article's "`fable-review` and
   `fable-increment` go over it before I ever do" describes singularity with its review workflow configured (README
   §7 states that requirement). In this run the operator chose no review label, so PR #170 has no reviews. A reader
   who opens #170 will see that. The text is operator-approved (READY), so it is not edited. It is flagged to the
   operator at the deliver step, with the option to add the label or adjust the line.

SELF-REVIEW VERDICT: PASS

## Step 15 — Tests and build

- **`make test` (runbook test command) on `6348815b`: exit 2.** 23 packages ok; `internal/cmd` FAIL, 602.6 s:
  `TestSingularity_RulerCatchesKnownCheats` (199.90 s, "the ruler failed its own proof: signal: killed"),
  `TestQuickstartWaiterKeysOnTerminalPhase/gives_up` (184.84 s, "_webui_waiter did not return within 3m0s"),
  then "panic: test timed out after 10m0s" with `TestAdvisoryDecay_FailsOnFixtureAdvisory` subtests running.
  Load average at the end 40.73 on 18 cores.
- **Cause is host load, not this branch.** None of those tests is touched: the branch's only Go change is
  `quickdocker_test.go`'s docker stand-in (`qnStubDocker`, `readCalls`), used only in that file. The first failure is
  the one singularity's PR #170 fixes ("ran past 180 seconds and was killed … load average 28 to 60").
  - The three failed tests on their own on this branch (`-count=1 -timeout 20m`, `make test`'s env): `ok … 66.622s`.
  - The whole `internal/cmd` package on its own, default 10 m timeout: `ok … 439.162s`, exit 0.
  - CI on `6348815b` (run 53097865574): unit, web-unit, regen, toml-conformance, supply-chain-lint, advisory-decay
    success; integration in progress. CI on `bf268eb7` (same code; later commits are `.marketing/` only): all jobs
    success (run 53086478884).
- **`make build`: exit 0** ("Formulas in sync", "Skills in sync"). It says `-dirty` only for the factory's unstaged
  rewrite of the agent `CLAUDE.md`, which is never committed.

## SELF-VERIFY

Contract: the approved runbook `.marketing/approach.md` (`Runbook-Decision: APPROVED`); no design doc for this
bead. Checked at `2801f4a5`.

1. **Tier A: every STALE audit claim has a fix in the diff. PASS.** `grep -c -F` on `git diff origin/main...HEAD`,
   one hit each: (1) "+Twenty-nine formulas" and the "Self-improvement | `singularity`" row; (2) "+Fourteen skills"
   and the "`/singularity`" row; (3) the "`repos` of only one factory's" line removed and the verbatim
   `jq '.start_dispatch = false' .agentfactory/startup.json | af config startup set` added; (4) "the watchdog and
   the dispatcher" and "The install fills `repos`"; (5) docs/agent-lifecycle.md "stop every agent of this factory,
   and orphaned agent processes"; (6) CHANGELOG "## Unreleased" (renamed at deliver if a release is cut).
   **No unverified claim entered:** GATE-3 PASS covered every public command, count and URL; the public docs have
   not changed since. Every Tier B claim added after it is verified in this log (Phase 4; revisions 2 and 3
   against singularity's screen, `probe_fails_as_said`, and PR #170's body).
2. **Tier B: every draft is operator-resolved; none self-approved. PASS.** Medium: `- Decision: READY`, from
   stempeck's "APPROVE. I'll post to medium later, go ahead with finalizing and release." on #167 (05:46:56Z,
   OWNER, unsigned, not via an app), recorded verbatim in the form. LinkedIn: SKIP, the operator-approved default
   "Medium draft only" (#166 APPROVE); no LinkedIn draft exists (`ls .marketing | grep -c d58272f2-linkedin` → 0).
   Story: `- Decision: APPROVE` (operator, #166).
3. **Tier law: zero external posts by this agent. PASS.** My writes were all on the operator's own GitHub repository:
   branch pushes, Tier A PR #167, notify issues #166 and #168 (signed; search count of signed issues since
   2026-12-31 → 2), and signed comments on #166/#167/#168. Nothing on Medium, LinkedIn, social media or another
   repository. No release yet (`gh release list` → latest v0.8.0, 2026-12-27). Singularity's issue #169 and PR
   #170 were opened by singularity (dispatched by the manager, the operator approved it on #167) on the same
   repository; I did not comment on, label, review or merge them. The Medium post is the operator's to make
   ("I'll post to medium later").
4. **Voice law: no EDITED drafts. PASS (not applicable).** The operator approved revision 3 with no edits (branch
   head unchanged at approval, `bf268eb7`). There are no operator words to reconcile and no changes to enumerate.
5. **Privacy mode: COMMITTED, and the diff matches. PASS.** `Privacy-Decision: COMMITTED`; `.marketing/`
   artifacts appear in `git diff --stat origin/main...HEAD` next to README.md, CHANGELOG.md and
   docs/agent-lifecycle.md. Agent-dir tooling and captures stay git-ignored.

**Deviations, with justification:**
- **Local `make test` red, CI green** (Step 15). The cause is host load (load average about 40 on 18 cores). The
  failed tests pass on their own, and the whole `internal/cmd` package passes on its own (439 s). CI unit passes on
  this code. No branch change touches those tests.
- **Singularity was first slung from this session** (af-e92c54da) and shared this worktree. It was stopped on
  step 1, before any git operation, and re-dispatched by the manager into its own worktree (af-dced6ce5,
  wt-968924). No branch or file of PR #167 was affected. Recorded as a memory gotcha.
- **The status-scoreboard figure was dropped.** That was the operator's choice ("either add them or remove the
  placeholder") together with their instruction to leave singularity's PR open; a post-answer scoreboard cannot
  exist this cycle. The judges figure was added in its place, from real PR #170.
- **"APPROVE" recorded as READY.** The form's keywords are READY/EDITED/SKIP; "APPROVE" with no edits is READY
  ("READY to approve for publishing"). The verbatim text is kept in the form.
- **Decisions twin af-9c38e658** (GATE-2): `status: withdrawn` (the supervisor withdrew it on request).
- **Open note for the operator (self-review item 7):** the approved article says `fable-review` and
  `fable-increment` review singularity's PRs, but #170 has none, because the operator chose no review label for
  this run. Raised at deliver; the approved text is not changed.

SELF-VERIFY VERDICT: PASS

## STEP-17 DELIVER

- Release decision: **YES, v0.9.0.** Operator on #167 (05:46:56Z): "go ahead with finalizing and release". The
  CHANGELOG's #165 section is headed `## v0.9.0 — 2027-01-01` on the branch (`fa179348`), before the merge, so the
  tag carries its own heading.
- Main health: `origin/main` = `50565df2` (#165), push CI success; the branch is 0 commits behind it.
- CI on `fa179348` (PR head): all 7 checks green (unit, web-unit, integration, regen, supply-chain-lint,
  toml-conformance, advisory-decay); `license/cla` is the CLA bot.
- Deliver record on #167: https://github.com/stempeck/agentfactory/pull/167#issuecomment-8275581196 (CI, main,
  release plan, and self-review item 7: #170 has no reviews while the approved article says `fable-review` and
  `fable-increment` review singularity's PRs; the `pr-review-increment-workflow` label does not exist in the repo).
- Manager has the org record by af mail.
- **HOLD** for the operator's merge. This log entry is committed locally, not pushed, so the PR head stays the
  tested `fa179348`.
- Re-check 2027-01-01T09:08Z (watchdog relaunch): #167 still OPEN, not merged, head `fa179348`; 7/7 CI checks
  pass (`license/cla` pending, the CLA bot); `origin/main` still `50565df2`; no operator comment or review since the
  07:08Z deliver record; no mail. Still HOLDING for the merge.
- Re-check 2027-01-01T11:09Z (watchdog relaunch): #167 still OPEN, not merged, head `fa179348`; `origin/main`
  still `50565df2`; no comment, review or review comment on #167 since the 07:08Z deliver record; no mail. Still
  HOLDING for the merge; `--phase-complete` is not run before it.
- Re-check 2027-01-01T13:09Z (watchdog relaunch): #167 still OPEN, not merged, head `fa179348`; 7/7 CI checks
  pass (`license/cla` pending, the CLA bot); `origin/main` still `50565df2`; no comment, review or review comment on
  #167 since the 07:08Z deliver record; no mail; no open decision. Still HOLDING for the merge; `--phase-complete`
  is not run before it.
- **MERGED.** stempeck merged #167 at 2027-01-01T15:36:54Z as `0f5ae474` (verified with `gh pr view 167`, not
  only from the operator's web-console mail af-ea664037: "MERGED, no need to hold for medium post, proceed with
  release"). `0f5ae474^{tree}` == `fa179348^{tree}` (`a16e9d09`), so the PR's green CI tested exactly this tree
  and the tag is cut at once, without waiting for CI on main.
- **RELEASED v0.9.0** at 15:38:40Z: https://github.com/stempeck/agentfactory/releases/tag/v0.9.0. Tag ->
  `0f5ae474` == `origin/main`. Title: "v0.9.0 — an agent that improves your repository one proven pull request
  at a time, agents can no longer stop your factory, answer a review question once on the pull request, new
  factories dispatch at once". The notes are the CHANGELOG's `## v0.9.0 — 2027-01-01` section plus Downloads,
  with soft wraps unwrapped (the word sequence is unchanged, checked by a diff) and relative links moved to
  `blob/v0.9.0/` (all 5 targets exist at the tag).
- Assets: `agentfactory_v0.9.0_linux_{amd64,arm64}.tar.gz` (`af` + `webui`, Go 1.27.5, `CGO_ENABLED=0`,
  `-trimpath`) + `SHA256SUMS`. Verified: `gh release download` + `sha256sum -c` gives 2/2 OK; arm64
  `af --version` gives `v0.9.0`; amd64 `af` is an x86-64 ELF; `body_html` has 0 `<br>`; Latest, not a draft or
  prerelease.
- Deviation: the step's `git checkout main && git pull` was not run. The release targets the merge commit SHA,
  which is `origin/main`'s tip, because a checkout would move this worktree off the branch that holds this
  cycle's uncommitted state.
- Carried into Phase 5: the operator will post the approved Medium article later and asked not to hold for it.

## STEP-18 PUBLISH SUPPORT

- Channels for this cycle: Medium only. LinkedIn is SKIP (the operator approved "Medium draft only" on #166).
- The paste vehicle `.marketing/cycle-af-d58272f2-paste.html` is NOT refreshed. Its only link is the repository
  (stable), it has no placeholders, and on `main` it matches the approved revision 3 (the only edit since
  `bf268eb7` is the decision form). Lint: 0 `**`, 0 `#` headings, 0 `](`, 0 backticks in the body text; 4/4 images;
  7 h2.
- Checklist: `.marketing/cycle-af-d58272f2-publish-checklist.md` (committed `2558f4ea`). Notify issue:
  https://github.com/stempeck/agentfactory/issues/171.
- The operator said (mail af-ea664037) "no need to hold for medium post". The gate's exit still needs a recorded
  URL or SKIP for every piece, and the operator gave neither, so I do not write SKIP for them. The checklist
  offers both: the URL when the article is live (Phase 6 check, homepage, ledger), or SKIP to close the cycle now.
  **HOLD** for one of them.
- Open note carried onto the checklist: the approved line "`fable-review` and `fable-increment` go over it before
  I ever do." isn't true of #170 yet (OPEN, 0 reviews, no `pr-review-increment-workflow` label). The approved text
  stands unless the operator edits it in Medium.
- **GATE RESOLVED: Medium SKIP.** The operator's web-console mail af-7072fc49 (2027-01-01T17:14:50Z), verbatim:
  "Not publishing to medium for now, wrap it up. Don't expect that to happen." It is recorded in the checklist's
  Operator Record as `Medium URL: SKIP`; LinkedIn is SKIP from #166. Every piece now has a URL or SKIP. The homepage
  is not changed (no article shipped); it stays on the cycle af-2c7791e3 article. #171 is closed with the record.

## PHASE-6 (Step 19, 2027-01-01) — verify every published page

Tier B URLs: none. The operator chose SKIP for Medium (mail af-7072fc49) and LinkedIn (#166), so no social page
exists. The surfaces published this cycle are Tier A, so they are verified against the same checklist: the v0.9.0
release page, and the README and `docs/agent-lifecycle.md` on `main`. Mode: full. Screenshots were taken with the
bundled headless Chromium (`~/.cache/ms-playwright/chromium-1248`, with a `?cb=` cache-buster), together with a
full-content fetch of GitHub's own rendered HTML from the API (`application/vnd.github.html`). Code spans and `<pre>`
were excluded from the marker counts.

URL: https://github.com/stempeck/agentfactory/releases/tag/v0.9.0
1. Literal `##` / `**` / fences / raw `[text](url)`: none. Counts in `body_html`: heading markers 0, `**` 0,
   fences 0, raw links 0, stray backticks 0, `<br>` 0; 6 `<h3>` sections, 21 list items. The screenshot
   confirms it: every command renders as code, and no sentence breaks mid-line.
2. Missing, duplicated or placeholder images, stray alt text: none. The notes carry no images. The API lists 3
   uploaded assets (amd64 and arm64 tar.gz, SHA256SUMS), each once; the page shows "Assets 5" with the 2 source
   archives. `gh release download` + `sha256sum -c` gives 2/2 OK. All 6 links return 200: blob/v0.9.0 CHANGELOG.md,
   USING_LITELLM.md, ADR-021, ADR-030, ADR-033, and #165.
3. Subtitle as body paragraph / stray leading `# `: none. The title is in the release title field with the Latest
   badge; the tag reads `v0.9.0` -> `0f5ae47` with a verified check; the body opens with the summary paragraph.
4. Repo checks: the homepageUrl is unchanged on purpose. It is still the cycle af-2c7791e3 article, because no
   article shipped this cycle (Step 18 exit criterion). That article is live: curl gets 403 from Medium, as
   expected, and the author RSS has 3 matches for `d4ebac7a9fee`. Topics include all 4 runbook primary topics
   (claude-code, ai-agents, multi-agent-systems, agentic-ai; 18 topics in all), and
   `search/repositories?q=topic:<t>+agentfactory` lists `stempeck/agentfactory` for each of the 4. The README's
   shields release badge now reads v0.9.0. The `test` push run on `0f5ae474` is success.

URL: https://github.com/stempeck/agentfactory#7-let-an-agent-improve-your-repository-one-proven-pull-request-at-a-time (README on `main`)
1. Literal `##` / `**` / fences / raw `[text](url)`: none. The whole rendered README and the §7 slice both give 0 for
   every marker and 0 `<br>`. §7 renders as an h3, with 4 bold-led list items and 2 `<pre>` blocks. The screenshots
   (§7, and §2's new "The install fills `repos`" paragraph with its Dispatch link) confirm it. §6's new
   "A code-review question is answered once" paragraph also renders with its `af decision reopen` and
   `[agent: <role>]` code spans.
2. Missing, duplicated or placeholder images, stray alt text: none. The README's 4 images are the badges
   (test.yml, go-version, license, release), and all return 200. The links resolve:
   `.claude/skills/singularity/SKILL.md` and `docs/formulas.md` exist on main, and the
   `USING_AGENTFACTORY.md#dispatch-commands--configuration` and in-page `#creating-custom-agents-from-skills-the-real-value`
   anchors exist (1 each).
3. Subtitle as body paragraph / stray leading `# `: none. "### 7." renders as an h3 under Usage, numbered after §6.
4. Repo checks: same repo-level results as above (homepage unchanged on purpose, 4/4 primary topics indexed).

URL: https://github.com/stempeck/agentfactory/blob/main/docs/agent-lifecycle.md
1. Literal `##` / `**` / fences / raw `[text](url)`: none. The rendered HTML gives 0 for every marker, with 8 h2,
   11 list items and 6 `<pre>`. The screenshot shows the new teardown paragraph ("A stop acts only on the
   sessions…", `.runtime/teardown.log` as code) and the `af down --all` comment "stop every agent of this factory,
   and orphaned agent processes".
2. Missing, duplicated or placeholder images, stray alt text: none (no images).
3. Subtitle as body paragraph / stray leading `# `: none. The page title renders as the h1.
4. Repo checks: same repo-level results as above.

Findings to post on the publish issue: none, so no search/replace pairs were needed.
Cleanup: deleted the diagnostic screenshots and fetch dumps (`agents/marketing-cycle/p6/`, `p6scan.py`), the release
build and re-download directories (`release-v0.9.0/`, `verify-v0.9.0/`) and the notes intermediates. Removed the
paste vehicle `.marketing/cycle-af-d58272f2-paste.html` with `git rm`; it can be regenerated from the approved
draft with `fig-src/md2paste.py` if the operator later decides to publish the article.

PHASE-6 VERDICT: PASS

## PHASE-7 (Step 20, 2027-01-01) — ledger and report

- Ledger `.marketing/announced-ledger.md`: 2 rows for #165 (the Tier A docs refresh on PR #167 -> `0f5ae474`, and
  the v0.9.0 release). No social row, because Medium and LinkedIn are SKIP; a cycle note records both SKIPs verbatim
  with their sources. The untold backlog is updated (`## Untold backlog (updated cycle af-d58272f2)`; the previous one
  becomes `## Prior backlog (cycle af-2c7791e3)`). Top 3 for next cycle: singularity told with its score, agents
  can no longer stop your factory, and the audit/pins or dogfooding story.
- Report `.marketing/cycle-af-d58272f2-report.md`: shipped autonomously, published by the operator (nothing),
  skipped and why, operator-click items (profile pins, social preview, #170 awaiting the operator, optional Medium),
  voice and channel calibration, process notes, top 3, and the recrawl check for about 2027-01-15.
- Runbook Standing Assets: a note that the four cycle-af-d58272f2 figures belong to an approved, unpublished draft
  kept for reuse.
- Persisted (Privacy-Decision: COMMITTED): #167 is already merged, so the state rides a short branch
  `marketing/cycle-af-d58272f2-state` cut from `origin/main` (`0f5ae474`). It carries the `.marketing` changes
  from `fa179348` (the merged PR head) to this branch's HEAD, and its PR is opened at once.
- State PR: https://github.com/stempeck/agentfactory/pull/172 (`marketing/cycle-af-d58272f2-state`, base `main`),
  opened at once. Its tree equals this branch's tree; nothing outside `.marketing/` changes.

## Step 21 — Clean up workspace

- Removed the leftover untracked `.agentfactory/agents/singularity/` from the first, stopped singularity instance
  (af-e92c54da; its lock PID 429280 is dead and there is no singularity tmux session). The live re-dispatch ran in
  its own worktree, wt-968924.
- Restored the generated working-directory line in `.agentfactory/agents/marketing-cycle/CLAUDE.md`. It is
  machine-specific and is not committed.
- Deleted git-ignored diagnostics from the agent dir: test and prove logs, the `af-head` test build, gate and PR
  body drafts, singularity's pane captures, the throwaway prove repo and its state, and the figure render
  intermediates. The reusable scripts are kept (`fig-src/*.py|*.js`, the release scripts, the watchers).
- `git status --porcelain` is empty. The one stash entry (`af/fable-increment-52363c`) belongs to another worktree's
  session on the shared stash stack, so it is left alone. No `cycle-*-paste.html` remains.
  MANIFEST: all files accounted for.
