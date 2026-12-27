# Cycle af-2c7791e3 — Execution Log

## Assignment (bead af-2c7791e3, urgent)

Bead text, verbatim: "https://github.com/stempeck/agentfactory/pull/157"

Reading applied to this cycle: a full marketing cycle whose subject is the work merged in PR #157
(resolves #156). PR #157 merged 2026-12-24T23:19:37Z as `6bebcd73`. It has no PR comments that narrow
the scope, and no `flagship_hint` was passed, so the story is ranked, proposed and held for approval at
GATE 2.

## Step 1 — Load context and verify assignment

- Authenticated identity: `gh api user -q .login` → `stempeck`. This matches the runbook `## Operator`
  section (GitHub `stempeck`). No mismatch.
- Repository: `gh repo view` → `stempeck/agentfactory`, description "Multi-agent orchestration CLI for
  Claude Code — declarative TOML workflows, autonomous agents, context-compression recovery, inter-agent
  mail."
- Runbook: `.marketing/approach.md` is present and was read in full. It has `Runbook-Decision: APPROVED`
  and `Privacy-Decision: COMMITTED`.
- Ledger: `.marketing/announced-ledger.md` is present. The last row is the v0.7.0 release (2026-12-14,
  tag → `346c1df8`). Cycle af-48b34859's state PR #155 has since merged (`4117dc12`).
- Delta since v0.7.0 (`git log v0.7.0..origin/main`): two commits.
  - `4117dc12` (#155): marketing close-out state for cycle af-48b34859. It is not a product change.
  - `6bebcd73` (#157, resolves #156): the supervisor keeps an operator decision ledger (`af decision`
    verbs, Decisions page in the web console, started by default); models.json `haiku_subagent_steps`
    routes opted-in steps' sub-agents to Haiku under token economics; console writes need no session
    token on loopback; `quickdocker.sh --name` for more containers per repo; advisory issues state
    ADR-030's amended pin rule; gh 2.108.0, OpenObserve v1.2.0, litellm 1.114.1; fable-review and
    formula refinements.
- Remote-only mode for this factory: `af remoteonly status` → `remoteonly: off`. This cycle may open
  pull requests as the runbook requires.
- Artifact location: `af root` resolves to this worktree
  (`/home/dev/af/agentfactory/.agentfactory/worktrees/wt-171d54`), so `$(af root)/.marketing/` is the
  worktree's committed `.marketing/`. All cycle artifacts are written there.
- Mail: `af mail inbox` → no unread messages.

## Step 2 — Bootstrap runbook

Runbook present and approved: `grep '^Runbook-Decision: APPROVED$'` matches, and
`grep -E '^Privacy-Decision: (COMMITTED|PRIVATE)$'` matches (COMMITTED).
`git check-ignore --no-index -v .marketing/approach.md` prints nothing (exit 1), so git agrees with
committed mode. No interview needed.

## Step 3 — Working branch

Worktree mode: stayed on the worktree's own branch `af/marketing-cycle-171d54`. A worktree is pinned to its
branch, so no `marketing/cycle-*` branch was created. `git fetch origin` then `git rebase origin/main` →
"up to date"; HEAD = origin/main = `6bebcd73`. The one dirty file at start was the launch-regenerated
`.agentfactory/agents/marketing-cycle/CLAUDE.md` (a one-line Working-directory path rewrite). It was
restored with `git checkout --` so it cannot ride a PR. The only stash entry
(`wt-52363c-pr733-cruft-claudemd`) belongs to another session on the shared stash stack and was left
alone. The remaining change is this log, which is a cycle artifact.

## Step 4 — Design contract

`ls .designs/af-2c7791e3/design-doc.md` → no design contract found. The runbook is the contract, together
with the assignment in bead af-2c7791e3 (PR #157). Verification points for self-verify:
1. Story subject: the work merged in PR #157 (resolves #156): the operator decision ledger (`af decision`
   verbs, the web console Decisions page), `haiku_subagent_steps` routing opted-in steps' sub-agents to
   Haiku, loopback console writes without a session token, `quickdocker.sh --name`, the amended ADR-030
   pin rule in advisory issues, and the gh / OpenObserve / litellm pins. Lead with what an operator can DO
   and the outcome they get. No limits, gotchas or "worth saying plainly" asides (Voice calibration
   2026-11-01). Security implications first where the story touches them (pins off known advisories).
2. Every command, flag, count and agent name in public copy is checked against source before it is
   written (runbook "Honesty"; Claim Verification Map). Anything that can't be verified is omitted and
   flagged.
3. Tier B is draft-only: the operator posts. Drafts are presented inline in a GitHub PR, never as a
   worktree path (runbook §0 review surface).
4. Branch → PR; only the operator merges; never push to `main` (runbook §0).
5. Operator voice: spaced hyphens " - ", no em dashes in his copy, no self-congratulatory emotion, show
   real output, no operator-facing diagnostic commands. Short LinkedIn (~140 words, two-link footer).

## Step 5 — Tests on main

HEAD = origin/main = `6bebcd73`, so no checkout or stash was needed. `make test` (root module,
`go test ./...`) → every package `ok`, exit 0 (`internal/cmd` 228.956s). Main is green.

Main CI (`gh run list --branch main --workflow test`): the push run on `6bebcd73` (51685237963) and the
scheduled runs on 2026-12-25, 12-26 and 12-27 all succeeded. Before #157, the scheduled runs on
`4117dc12` failed every day from 2026-12-17 to 2026-12-24 (eight red runs). Each was the
`advisory-decay` job (the other jobs were skipped). Run 51516977901 lists UNEXCUSED advisories against
`cli/cli 2.106.0` (GHSA-jxhj-jfw3-9f2v) and `openobserve/openobserve v1.1.2` (GHSA-w566-g8gq-53q4 and
more). *Corrected in Phase 4:* the same run lists 27 UNEXCUSED advisories against `BerriAI/litellm 1.112.2`
too, and the first red run (49983085413, 2026-12-17) lists 22 against litellm and 1 against gh. #157 moved
gh to 2.108.0, OpenObserve to v1.2.0 and litellm to 1.114.1, and main went green on the merge. No failure to
file. Nothing blocks a release.

## Step 6 — Phase 1 audit

Wrote `.marketing/cycle-af-2c7791e3-audit.md` (Snapshot, Development, NEW, claim-verification table,
STALE with fixes, STORY-WORTHY). Findings in brief:
- Surface unchanged since last cycle (description, 18 topics, pinned repos, homepage). Latest release
  v0.7.0; no release contains #157.
- #157 (307 files) touched neither README.md nor CHANGELOG.md, so all of it is untold.
- STALE, 9 items, each with a fix: #157 made the supervisor the decision facilitator ("never takes a
  formula and is never slung one", `supervisor.md.tmpl:5`) and the template fallback `autonomous`
  (`identity.go:28`). README §2/§3 still send work to the supervisor and README:287 /
  docs/formulas.md:103 still say "generic supervisor template". docs/agent-lifecycle.md repeats the
  supervisor-as-worker wording and has a SessionStart description stale since #104. CHANGELOG has no
  #157 entry.
- VERIFIED: 28 formulas, 13 skills, every Command Reference verb and flag, release binaries,
  `--no-telemetry`, web/README multiple factories.
- Claim Verification Map extended in `approach.md` with a row for agent-role and template-fallback
  claims.
- STORY-WORTHY: (1) the Decisions tab; (2) the daily audit caught it, the pins moved, a second time;
  (3) Haiku sub-agent routing (no routed launch on record yet).

## GATE-1

1. **STALE claims backed by Claim Verification Map evidence, not memory — yes.** Every STALE row in the
   audit cites a file:line or command output. Quoted from `cycle-af-2c7791e3-audit.md`:
   - README:180–184 → "`supervisor.md.tmpl:5` "You are not a worker. The supervisor never takes a formula
     and is never slung one"; USING_AGENTFACTORY.md:84–86"
   - README:286–287 → "`internal/templates/identity.go:28` `templateRole = entry.Type` →
     `autonomous.md.tmpl`; USING_AGENTFACTORY.md:727, :795"
   - docs/agent-lifecycle.md:51–58 → "`internal/claude/config/settings-autonomous.json:81–96` declares
     three separate entries … `internal/cmd/prime.go:280–281` "a hook prime delivers no identity""
   - CHANGELOG.md → "no entry for #157; top section is `## v0.7.0 — 2026-12-14`"
   The cited USING_AGENTFACTORY.md lines (57, 94, 104, 393, 496, 606, 727, 795) were re-checked with
   `grep -n` before this gate. The map lacked a row for agent-role / template-fallback claims; that row
   was added to `approach.md` `## Claim Verification Map` in Step 6.
2. **NEW features absent from `announced-ledger.md` — yes, checked.** `grep -c -i` on the ledger for
   `af decision`, `Decisions`, `decision ledger`, `haiku_subagent`, `Haiku`, `--name`, `first click`,
   `session token`, `pin never`, `backwards`, `2.108`, `v1.2.0`, `1.114.1`, `a2a-sdk`, `mutation`,
   `improve-agent`, `perfeval`, `ADR-007`, `autonomous.md` → 0 for every term. The only `decision`
   matches (ledger lines 27, 35, 49, 53) are prose about operator choices ("by operator decision"), not
   the feature. Audit: "All of #157 is untold. Nothing from it is in the README, the CHANGELOG or any
   release."
3. **Snapshot is current — yes.** Re-taken at 2026-12-27T14:58:24Z: description "Multi-agent
   orchestration CLI for Claude Code — declarative TOML workflows, autonomous agents,
   context-compression recovery, inter-agent mail."; topics=18; release v0.7.0 2026-12-14T12:50:03Z;
   homepage the cycle af-b6091b1a Medium URL. Audit snapshot: "Topics: 18 …", "Latest release:
   **v0.7.0**, published 2026-12-14T12:50:03Z", and the same Homepage URL (ending
   `…-aaa59c59175e`) — identical.
4. **gh calls skipped for auth/scope — none.** `gh api user` (→ `stempeck`), `gh repo view`,
   `gh api graphql` pinnedItems, `gh pr view 157`, `gh run list`, `gh run view --log-failed` and
   `gh release view v0.7.0` all returned data. No scope hint appeared.

GATE-1 VERDICT: PASS

## Step 8 — Phase 2 story proposal

`flagship_hint` is empty, so the NEW list was ranked on the runbook's four criteria. Wrote
`.marketing/cycle-af-2c7791e3-story.md` with the pick, a six-row ranking table, the rationale, SHOW-IT
plan, supporting Tier A list, the release flag (v0.8.0 is the operator's call at deliver), the channel
default, and an untouched `## Operator Decision` form.

- Pick: **the Decisions tab and the decision ledger** (#157 headline). HIGH on pain, demo, fit and reach.
- Supporting: the pins moving off advisories again (rank 2); Haiku sub-agent routing (rank 3, README and
  release notes only, as the operator set token economics aside as a social story on #125); `--name`,
  first-click console writes, fable-review (release notes).
- Angle claims were checked against the shipped page: `index.html:554` (halt meter), `:564` ("Halted
  only"), `:616–617` ("Nothing needs you" after the last sweep), `app.js` (51 `rephrase` matches), and
  `supervisor.md.tmpl` (restart of a stopped raiser after delivery).
- SHOW IT: a scratch-factory Playwright capture of the real Decisions page. This factory's ledger is empty,
  so the piece claims no decision from a real run.
- Channel default: Medium draft only (the operator chose Medium only on #144 and #151).

## Step 9 — GATE 2 (story approval) — HOLD

- `cycle-af-2c7791e3-story.md` ends with the untouched `## Operator Decision` form (Decision/Notes blank).
- Operator notified on GitHub: **#158** "MARKETING CYCLE af-2c7791e3: story pick awaiting approval"
  (https://github.com/stempeck/agentfactory/issues/158), 2026-12-27. The proposal is inline in the issue
  (pick, angle, why, SHOW-IT plan, supporting beats, ranking, Tier A list, v0.8.0 heads-up, channels, the
  three keywords). No af-mail fallback was needed.
- HOLD: no `af done` until a real decision is recorded in the story form. Watching #158 comments and the
  af inbox (cycle af-48b34859's decision arrived by web-console mail, not on GitHub).
- **Resolved 2026-12-27T15:10:35Z:** #158 comment by `stempeck` (OWNER, not via an app): "APPROVE"
  (https://github.com/stempeck/agentfactory/issues/158#issuecomment-8123454331). Accepted as the operator:
  no agent was tasked to answer #158, no relay mail exists, and it is the operator's terse register. No
  notes, so the proposal defaults hold (Medium draft only, scratch-factory figure, angle as written).
  Recorded verbatim in the story form; acknowledged on #158 and the issue closed. `af mail inbox` → no
  unread messages.

## Step 10 — Phase 3 Tier A refresh

All nine STALE claims fixed, plus the flagship and supporting features documented:
- README §2: `af up` (starts the startup.json agents — manager and supervisor — and the watchdog;
  `af up --help`), and "The supervisor is not a worker" with a link to §6. §3: dispatch example is
  `af sling --agent rapid-implement "<issue URL>"` (USING_AGENTFACTORY.md:94); the supervisor mail example is
  gone. Custom-agents step 3: "generic autonomous template" (`identity.go:28`). [STALE 1–4]
- docs/formulas.md:103 "generic autonomous template". docs/agent-lifecycle.md: mail example to
  `researcher`; "An autonomous agent needs no operator attention…" plus the Decisions pointer; SessionStart
  described as three entries (`settings-autonomous.json:81–96`), identity from `CLAUDE.md`
  (`prime.go:280–281`). [STALE 5–8]
- CHANGELOG `## Unreleased` for #157 (intro, Decisions, Haiku routing, Also). [STALE 9]
- README additions: new **§6 "Answer what your agents ask, from one page"**; Decisions in the Web Console
  list plus "every write works at the first click" on loopback; `af decision list [--json]` in the
  Messaging command block; a `haiku_subagent_steps` paragraph in Observability; `--name` in the Docker
  install section.

Verification of the new text (Claim Verification Map + the new roles row): `af up --help` (startup.json,
watchdog); `af decision list` (human and `--json`, exit 0); `af decision --help` (13 verbs);
`index.html:25,554,559–575,616–617` (nav count, halt meter, Open/Rephrasing/Decided, Halted only, Source
Mail/Doc/Gate/Review, Location On a PR/Branch only, "Nothing needs you"); `supervisor.md.tmpl` (finds the
questions, delivers, restarts a stopped raiser, never answers for the operator); `watchdog.go:814,957`
(no nudge while holding on a blocking decision); `startup.go:153` (`subagent_route`); `USING_TOKENOMICS.md:179`
anchor; `quickdocker.sh:12,346–349` (`--name`, `af_<name>`, `--web/--shell/--codex-auth`);
`internal/config/dispatch.go:20` (`repos`); `server.go:202,442` + `afweb/main.go:134` (token only off
loopback, still printed at startup); `quickstart.sh:75,87,844` (OpenObserve v1.2.0, gh 2.108.0, downgrade
refusal); `py/litellm-requirements.txt:9,1543` (a2a-sdk 1.1.0, litellm 1.114.1); ADR-030:134 (amendment);
`advisory_decay_test.go` (exception excuses nothing / pin falls back). Anchors checked:
`#6-answer-what-your-agents-ask-from-one-page`, `#messaging`, `USING_AGENTFACTORY.md#decisions`,
`USING_TOKENOMICS.md#sub-agent-model-routing`.

Issues: none filed. No real product gap was found beyond the docs this branch fixes. A formula-improvement
candidate goes in the report instead: marketing-cycle still sends its operator decisions only as GitHub
issues, so they don't appear on the new Decisions page (only `fable-implement` calls `af decision raise`).

Release decision for deliver-tier-a (noted, not executed): #157 is merged (`6bebcd73`) and unreleased. A new
operator surface, a changed supervisor role and pins off known advisories is a meaningful boundary for
**v0.8.0**. Main is green (push run 51685237963 and three scheduled runs). The operator decides at deliver.

## GATE-3

Scope: `git diff origin/main...HEAD` (commits `4c9b5fa2`, `73f40781`: README.md, CHANGELOG.md,
docs/agent-lifecycle.md, docs/formulas.md, .marketing/approach.md and this cycle's audit, story and log).

1. **Unproven commands, flags or subcommands — none.** Every `af`/`quickdocker.sh` command extracted from
   the public-doc added lines was proven this session: `af up` and `af attach manager|supervisor`
   (`af up --help`, `af attach --help`); `af sling --agent` (`af sling --help`); `af decision`,
   `af decision list [--json]`, `af decision raise` and the 13 verbs listed in the CHANGELOG
   (`af decision --help`; `af decision list` run in both modes, exit 0); `af config models set`
   ("Replace models.json from a JSON document on stdin"); `af tokenomics status` (run, lists the 24
   opted-in steps); `af mail check --inject`, `af memory check --inject`, `af prime --hook` (each
   `--help` shows the flag); `af down --all`, `af install --agents` / `--litellm`
   (`--help`); `./quickdocker.sh <repo> --name <name> [--shell|--web|--codex-auth]`
   (`quickdocker.sh:12,346–349`). Config keys: `haiku_subagent_steps` (`.agentfactory/models.json`),
   `tokenomics.subagent_route` (`internal/config/startup.go:153`), `repos` (`internal/config/dispatch.go:20`).
   Flags in the added lines: `--agent --agents --all --codex-auth --hook --inject --json --litellm --name
   --shell --web`, all shown above.
2. **Unrecounted counts — none.** Public docs: "three separate entries" (SessionStart) recounted with
   `jq '.hooks.SessionStart[0].hooks|length'` → 3 in both `settings-autonomous.json` and
   `settings-interactive.json`. "One page" / "one factory" are descriptions, not counts. The CHANGELOG
   names the verbs and formulas instead of counting them. Records: 28 formulas and 13 skills (`ls` in
   Step 6), 24 opted-in steps (`jq '[.haiku_subagent_steps[]|length]|add'` → 24), eight red scheduled runs
   (`gh run list`, 2026-12-17 → 12-24), 307 files (`git diff --stat 4117dc12 6bebcd73`), 18 topics
   (`gh repo view`, re-taken 14:58:24Z), "7 of the 9" stale claims (STALE 1–7 from the supervisor role
   change; 8 from #104; 9 the missing CHANGELOG entry).
3. **Unverified URLs — none.** `https://github.com/stempeck/agentfactory/issues/158` and its comment
   `#issuecomment-8123454331` (created/read with `gh` this session); `.../pull/157` (`gh pr view 157`);
   `https://medium.com` (runbook homepage-allowlist prefix); the Medium homepage URL (verbatim from
   `gh repo view --json homepageUrl`). A line-wrapped fragment of the Medium URL in the GATE-1 quote was
   replaced with a non-link reference before this verdict. Relative links added: `#6-answer-what-your-
   agents-ask-from-one-page`, `#messaging`, `#web-console-optional`, `USING_AGENTFACTORY.md#decisions`,
   `USING_TOKENOMICS.md#sub-agent-model-routing`, `../README.md#6-answer-what-your-agents-ask-from-one-page`,
   and the ADR-030 file path (`ls docs/architecture/adrs/`); each target heading or file exists.
4. **Unshipped promises outside a Roadmap — none.** `grep -inE 'coming soon|soon|will (be|ship|land)|planned|
   upcoming|in a future'` over the public-doc added lines → no match. Every added sentence describes code
   on `main` at `6bebcd73`. Position claim "between Dispatch and Prototypes" checked against the nav order in
   `index.html` (floor, sling, dispatch, decisions, prototypes, …).

GATE-3 VERDICT: PASS

## Step 12 — Phase 4 Tier B drafts

- Voice recalibrated first: runbook §1 voice law and the 2026-09-22 / 2026-11-01 calibrations, `## Voice`,
  cycle-1-linkedin.md top block, cycle-af-50cdad6b-linkedin.md (operator's short edit),
  cycle-af-a6b105d1-medium.md (operator-reconciled text), and cycle-af-48b34859-medium.md (last approved shape).
- **Long-form:** `.marketing/cycle-af-2c7791e3-medium.md`, with a DRAFT header, title, subtitle (search phrases:
  autonomous Claude Code agents, multi-agent orchestration), hook (questions scattered → "just make a
  reasonable decision") → what shipped (Decisions page, Send / Rephrase / Decided, the supervisor as decision
  facilitator, only the operator answers, the chat door) → "Also landed with it" (first-click console writes,
  `--name`, pins off advisories) → repo link → question close + motto. No limits set piece (runbook
  2026-11-01). The title claims no number. The feedback form is untouched.
- **Short-form:** not written. The operator approved "Medium draft only, no LinkedIn" on #158 (proposal
  default), as on #144 and #151.
- **Figure:** `.marketing/cycle-af-2c7791e3-screen-decisions.png`, a real screenshot of the Decisions page in
  this factory's own running console (webui pid 3751, `127.0.0.1:44677`), taken read-only. A Playwright script
  clicked `#nav-decisions` and logged no non-GET request. It shows "Nothing needs you", the supervisor online
  and swept 7m ago, 0/0/0, every filter, and the halt-meter legend.
  - Plan change vs. the story: the proposal said the figure would come from decisions raised and answered in a
    scratch factory. That cannot be done honestly. The console's launch guard (K19,
    `web/internal/rendezvous/agentsession.go`) refuses to start inside an agent session, and an agent-session
    `af decision answer` is refused (`decision_authority.go`). Getting around either means scrubbing
    `AF_ROLE`/`TMUX` to pass as the operator, which is exactly what the guard exists to stop. So there is no
    open-decision card in the figure. The GATE-4 PR tells the operator this and offers to capture the next
    real decision in his factory.
- **Correction found while drafting:** the red advisory runs also flagged `BerriAI/litellm 1.112.2` (22
  UNEXCUSED on 2026-12-17, 27 on 2026-12-24), not only gh and OpenObserve. The article names all three. The
  audit, story and Step 5 entries carry a marked correction, and #158 got a correction comment
  (issuecomment-8123625470).
- **Paste vehicle:** `.marketing/cycle-af-2c7791e3-paste.html`, rendered by md2paste.py (from memory note
  2026-12-14T1255Z, with only the ALT map changed): 19 blocks (h2, p, ul, pre/code, one img by relative src).
  A headless-Chromium screenshot shows no literal `**`, backticks, `#` or `[FIGURE`, and the figure renders.
  There is no not-yet-live URL in the piece; the repo link is stable.

## Step 13 — GATE 4 (draft approval) — HOLD

- `cycle-af-2c7791e3-medium.md` ends with the untouched READY/EDITED/SKIP form. It is the only draft
  (LinkedIn SKIP per #158).
- Branch `af/marketing-cycle-171d54` pushed. Review PR **#159** opened
  (https://github.com/stempeck/agentfactory/pull/159). It holds the Tier A summary, the draft inline exactly as it
  would publish (figure via the branch raw URL, which returns 200 image/png 568144 bytes), the plan change
  (no scratch-factory card; the guards stop an agent acting as the operator), the litellm correction, and the
  three keywords.
- Notify issue **#160** "MARKETING CYCLE af-2c7791e3: drafts awaiting your edit" points to #159.
- HOLD: no `af done` until a real decision is recorded in the draft form. Watching #159 (issue comments,
  reviews, inline review comments), #160 and the af inbox, counting only `stempeck` (CLAassistant comments on
  every PR).
- **2026-12-27T15:48–15:49Z — operator review (EDITED direction):** three inline comments on PR #159 by
  `stempeck` (OWNER): 5067123914 ("…while they hold my credentials." is tmi, remove it), 5067127626 (no point
  mentioning a session token nobody used; a bug/fix introduced while adding the Decisions UI, not article
  material), 5067131350 (capture a screenshot with a decision on it, plus a second of the decision-selection
  screen with multiple options; "let's tell the entire story!"). Relayed by web-console mail af-20b57de7.
  Reconciled as revision 2 of `cycle-af-2c7791e3-medium.md`, every change enumerated in the file and the
  revision-1 text kept under REFERENCE ONLY:
  - cuts applied: the credentials clause, and the first-click/session-token bullet (also removed from the
    README web-console paragraph; the CHANGELOG keeps its line because v0.7.0's formula-editor Save did prompt
    for the token: v0.7.0 `server.go:1189` guardWrite, `app.js:37` prompt).
  - figures: raised the real release question this cycle needs at deliver, `af decision raise` →
    **af-dbd3b326** "Release v0.8.0 for #157?" (three options with implications, non-blocking). The supervisor
    had already tracked **af-9850fa4d** by itself (kind DOC, detected scan, source PR #159 Medium draft form).
    Captured read-only from the operator's console (pid 3751) with a Playwright script that blocks every
    non-GET request (none attempted): `cycle-af-2c7791e3-screen-wall.png` (2 open decisions) and
    `cycle-af-2c7791e3-screen-pick.png` (the dialog for af-dbd3b326: 3 options + implications, note, "Where it
    goes: Will be mailed to marketing-cycle, which is online.", Rephrase this / Send to supervisor). Nothing was
    selected or sent. The "Nothing needs you" figure was removed (`git rm`).
  - story told end to end: new "Pick an answer" and "Did it land?" sections; a third figure mark (Decided
    view) NOT YET CAPTURED, which exists only once the operator answers af-dbd3b326 on the page.
  - button labels made exact everywhere (article, README §6, CHANGELOG): "Send to supervisor", "Rephrase
    this" (`app.js:4472,4476`).
  - paste vehicle re-rendered (25 blocks, 2 images, the placeholder in red dashes); headless screenshot shows
    no literal markdown.
- **2026-12-27T16:31–16:32Z — operator answers on the Decisions page (web):**
  - `af-dbd3b326` "Release v0.8.0 for #157?" → **v080** "Release v0.8.0 when #159 merges" (16:31:22Z; delivered by
    mail af-6e2a70ea, acknowledged). Step 17 therefore renames the CHANGELOG's Unreleased section to v0.8.0 on
    #159 before the merge, then tags the merge commit and publishes the release with binaries and SHA256SUMS.
  - `af-ec2b8066` (the supervisor's DOC decision for revision 2's form) → **EDITED** (16:32:17Z; mail af-4353b421),
    verbatim: "I made a decision so that you can now capture the decision screenshot to include in the article.
    Include the screen as intended, and then we'll do one more cycle of feedback after I can review." Direction,
    not text; and it asks for another review round, so the form's Decision stays blank and the HOLD continues.
- **Figure 3 captured (16:36Z):** `cycle-af-2c7791e3-screen-decided.png`, the decided dialog for af-dbd3b326
  (ACKNOWLEDGED; the answer; "Answer mailed to marketing-cycle. Acknowledged by marketing-cycle."; Raised →
  Answered · web → Delivering → Delivered mail af-6e2a70ea → Acknowledged). Read-only: the Playwright script
  aborts every non-GET request; the ledger thread for af-dbd3b326 shows no entry after the 16:32:33Z delivery.
- **Bug found while capturing → issue #161:** with 0 open decisions, the Decided segment and the quiet card's
  "Review the 3 decided" button show no signs (`app.js:3226` sets `ledgerState='empty'`; `dcRenderBands`
  returns at `app.js:3592` unless the state is ok/offline). So figure 3 was opened through the route a sign
  click takes (`AppViewModel.navigate('decisions/<id>')`, `app.js:3072`): the same dialog, reached without the
  missing sign. The claim "Under Decided, each answer shows where it landed" (article, README §6,
  USING_AGENTFACTORY.md, CHANGELOG) holds only while something is open; flagged to the operator on #159, not
  changed on my own.
- **Revision 3** of `cycle-af-2c7791e3-medium.md`: placeholder → figure 3, one caption sentence, header
  provenance, changes 8–10 enumerated, the af-ec2b8066 answer recorded verbatim in the form's review line.
  Paste vehicle re-rendered (26 blocks, 3 images, all load at 2800×2000, no literal markdown).
- **2026-12-27T17:05:27Z — GATE 4 RESOLVED: READY.** The supervisor tracked revision 3's blank form as DOC decision
  `af-73ff67de` (raised 16:50:12Z); the operator answered **READY** "Publish revision 3 as written" on the
  Decisions page (via web), delivered by mail af-3346265b. Note, verbatim: "Published:
  https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
  We will not post LinkedIn this round, only Medium (as published). Proceed with release." Verified in
  `af decision list --json` (answer.choice READY, by operator, not from mail alone). Form set to
  `Decision: READY` with the note recorded. The operator already published; the live URL's slug suggests a
  title change, which Phase 6 verifies against the approved copy. LinkedIn SKIP stands. Release: v0.8.0 when
  #159 merges (af-dbd3b326). #161 was not addressed in the answer; it stays open and is noted at deliver.
  Notify issue #160 closed.

## SELF-REVIEW

Diff `origin/main...HEAD` (main still at `6bebcd73`, no drift): 8 commits, 13 files: README.md, CHANGELOG.md,
docs/agent-lifecycle.md, docs/formulas.md, `.marketing/approach.md` (one verification-map row) and this cycle's
`.marketing/` artifacts.

1. **Privacy mode: committed.** `git check-ignore` does not match `.marketing/`, and the artifacts appear in the
   diff next to the doc changes, as they should.
2. **Links and anchors: all resolve.** ADR-030 file exists; `USING_AGENTFACTORY.md#decisions` (`## Decisions`,
   l.827); `USING_TOKENOMICS.md#sub-agent-model-routing` (l.179); README `#6-answer-what-your-agents-ask-from-one-page`
   (l.257), `#messaging` (l.513), `#web-console-optional` (l.374); docs' `../README.md#6-…` and `recovery-model.md`.
3. **Stale claims reintroduced: none.** No sentence sends work to the supervisor; `af sling --agent rapid-implement`
   names an installed formula (`internal/cmd/install_formulas/rapid-implement.formula.toml`); button labels are
   the page's own ("Send to supervisor", "Rephrase this", `app.js:4472,4476`).
4. **Known limit of one claim: #161.** "Under Decided, each answer shows where it landed" (README §6, CHANGELOG,
   article) holds only while at least one decision is open. Flagged to the operator on #159 (issuecomment-8125288358)
   before the READY; the answer approved revision 3 as written and said "Proceed with release". Not changed; #161 stays
   open as the fix. Raised again at deliver.
5. **Rendering: no difference on GitHub.** No literal markdown, no `[FIGURE` mark, no TODO/FIXME/"coming soon" in
   added public lines. Two source lines in README §6 / CHANGELOG grew past the wrap width when revision 2 lengthened
   the button labels, and one README web-console line breaks after "A"; both are soft wraps that render the same, so
   they're left alone rather than churn approved text.
6. **Cruft: none.** No debug files or scratch output in the repo. The three screenshots are the published article's
   figures (committed-mode cycle record, as in earlier cycles). `cycle-af-2c7791e3-paste.html` is regenerable and
   goes at Phase 6 per its own header.
7. **Draft state:** `cycle-af-2c7791e3-medium.md` form is `Decision: READY` with the operator's note verbatim; the
   live Medium URL's slug differs from the draft title, which Phase 6 checks against the approved copy.

SELF-REVIEW VERDICT: PASS

## Step 15 — tests and build

- `make build` (runbook build) → exit 0, `./af` built from `cce0ee3f`.
- `make test` (runbook test command; never test-integration locally) → exit 0, 24 packages `ok`, no FAIL.
- Branch is docs and `.marketing/` only (no `.go`, no `web/`), so the web module is untouched; CI `web-unit` covers it.
- PR #159 CI on `1622aeb3` at 17:08Z: advisory-decay, regen, toml-conformance, unit (5m18s), web-unit,
  supply-chain-lint pass; integration pending; license/cla pending as on every PR (shared login).

## SELF-VERIFY

Contract: the approved runbook plus bead af-2c7791e3 (PR #157); no design doc (Step 4, points 1–5).

1. **Tier A: every STALE audit claim has its fix in the diff.** Audit STALE 1 README §2 → `af up` + "The supervisor is
   not a worker"; 2 README §3 → `af sling --agent rapid-implement "<issue URL>"`; 3 README §3 mail → "sling agents …
   keep in touch with them by mail (see Messaging)"; 4 README custom agents → "generic autonomous template"; 5
   docs/formulas.md:103 → same; 6 docs/agent-lifecycle.md:77 → `af mail send researcher`; 7 agent-lifecycle.md:84–85 →
   autonomous agent + Decisions link; 8 agent-lifecycle.md:51–58 → three SessionStart entries, identity from
   `CLAUDE.md`; 9 CHANGELOG → `## Unreleased` for #157 (renamed v0.8.0 at deliver per af-dbd3b326). The NEW additions
   (README §6, web-console list, `af decision list`, `haiku_subagent_steps`, `--name`) are all present. **No
   unverified claim entered:** GATE-3 PASS (every command, flag, count, URL checked against source); revision 2–3
   edits were checked against `app.js` (button labels l.4472/4476; decided dialog text from the live capture). The one
   known edge, "Under Decided …" with 0 open (#161), was disclosed to the operator before READY (see SELF-REVIEW 4).
2. **Tier B: every draft operator-resolved, none self-approved.** Medium: READY on revision 3 by the operator
   (af-73ff67de, Decisions page, via web, 17:05:27Z; confirmed in the ledger, not from mail alone). LinkedIn: SKIP by
   the operator (#158 default plan; restated 17:05Z "We will not post LinkedIn this round, only Medium").
3. **Tier law: zero external posts by me.** Everything I did was on GitHub (issues #158, #160, #161, PR #159 body and
   comments) or the factory's own ledger (`af decision raise` af-dbd3b326). The operator published the Medium article
   himself (URL in his READY note). Nothing scheduled.
4. **Voice law: changes enumerated.** Both EDITED rounds were direction-only (no operator prose to lift); every change
   is enumerated in `cycle-af-2c7791e3-medium.md` (revision 2: items 1–7; revision 3: items 8–10) with replaced text
   under REFERENCE ONLY. Publishable body has 0 em dashes. **Deviation fixed here:** the EDITED rule "note it in the
   runbook's Voice section" had not been done; `approach.md` now has §1 "Voice calibration — 2026-12-27" and a
   matching `## Voice` update.
5. **Privacy mode: committed, matches.** `.marketing/` is not git-ignored and appears in the diff next to the docs
   (SELF-REVIEW 1).
6. **Process points (Step 4 #3, #4):** the draft was reviewed inline on PR #159, never as a worktree path; nothing
   pushed to `main`; the operator merges.

SELF-VERIFY VERDICT: PASS

## STEP-17 DELIVER

- Release decision: **YES, v0.8.0** (af-dbd3b326 → `v080` "Release v0.8.0 when #159 merges", 16:31:22Z; restated in
  the GATE-4 READY note "Proceed with release"). Per that answer the CHANGELOG's `## Unreleased` section is renamed
  `## v0.8.0 — 2026-12-27` on #159 before the merge, so the tag carries its own heading (no close-out rename needed).
- Main health: `origin/main` = `6bebcd73` (#157), 0 commits ahead of the branch base; green at preflight (Step 5).
- #161 ("Decided shows nothing when no decision is open") stays open; the operator approved revision 3 as written and
  said "Proceed with release". Noted again on the PR.
- CI on `1eb8980a`: all 7 checks green (unit, web-unit, integration, regen, supply-chain-lint, toml-conformance,
  advisory-decay); license/cla is the CLA bot.
- **Merged** by the operator 17:27:34Z as `772c2862` (operator mail af-06d6c1aa, verified on GitHub).
  `772c2862^{tree}` == `1eb8980a^{tree}` == `40e272bd`, so the PR-tested tree is exactly main; tagged at once.
- Deliver record on #159 (issuecomment-8126218648); manager has the org record by af mail.
- **v0.8.0 published:** https://github.com/stempeck/agentfactory/releases/tag/v0.8.0, `--target main` after
  confirming `origin/main` == `772c2862`; tag resolves to `772c2862`; Latest, not draft or prerelease.
  - Title: "v0.8.0 — answer what your agents ask from one page, Haiku for the sub-agent steps you choose, more than
    one factory per repository, pins off known advisories".
  - Notes: the CHANGELOG `## v0.8.0 — 2026-12-27` section at `772c2862` plus Downloads (`release-notes.sh`), with the
    three relative links (USING_TOKENOMICS.md, ADR-030, USING_AGENTFACTORY.md) rewritten to `blob/v0.8.0/…`.
    The heading was renamed before the merge, so no close-out rename is needed this cycle.
  - Assets: `agentfactory_v0.8.0_linux_{amd64,arm64}.tar.gz` + `SHA256SUMS`, `release-build.sh v0.8.0 772c2862`,
    Go 1.27.5 (= test.yml pin), `CGO_ENABLED=0`, `-trimpath`.
  - amd64 `2f8e110a5f9d00153b67bbf2aa391993ccf2d7898196feaae601eccf48a562bc`
  - arm64 `170984e08c0b8c021dbb9f2a617bf8718242a91dbced2d1845ad0558e04f5ba4`
  - Verified from the published copy: `gh release download` → `sha256sum -c` OK for both; arm64 `af --version` →
    `af version v0.8.0`.

STEP-17 EXIT: PR merged; release cut because the decision was YES.

## STEP-18 PHASE 5 — PUBLISH SUPPORT: RESOLVED (2026-12-27)

- Medium: **PUBLISHED by the operator** before this step, from revision 3 (READY "Publish revision 3 as written").
  URL recorded in the READY answer on af-73ff67de (Decisions page, via web, 17:05:27Z; confirmed in
  `af decision list --json`). LinkedIn: **SKIP** (#158 default plan, restated in the same note).
- Checklist written: `.marketing/cycle-af-2c7791e3-publish-checklist.md`, `## Operator Record` filled from that answer
  verbatim with provenance; it lists the post-publish checks Phase 6 runs against the live page.
- Paste vehicle: not refreshed; the operator had already published from it. Phase 6 deletes it.
- Notify issue #162 opened from the checklist (`--body-file`) and closed at once with a resolution comment, since the
  gate's condition (every piece has a URL or SKIP) was already met.
- Homepage: recorded URL's host `https://medium.com` matches `### homepage-allowlist` → `gh repo edit --homepage`
  set; read back as the new Medium URL (was the cycle af-b6091b1a article). A plain curl gets 403 from Medium (bot
  block), so Phase 6 checks the page in a browser.

## PHASE-6

Mode: full. A headless Chromium (node Playwright, cached chromium-1248) fetched and screenshotted every page; GitHub's
own rendered HTML (API `html+json`) was scanned for the two GitHub pages. Plain `curl` gets HTTP 403 from Medium, so the
browser is the fetch. Medium's "Your Privacy Choices" modal covered the left edge of the first capture; it was
dismissed ("I understand", 0 dialogs visible) and the segment retaken. Page content was treated as data.

### URL 1 — Medium: https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
HTTP 200, canonical = this URL, author meta `Glenn Stempeck`, "4 min read". Title is the operator's own (canonical):
"A factory of agents need you to decide things ALL the time" (draft title was "I used to tell my agents to …").
Body vs approved revision 3: **24 of 24 paragraphs identical** after normalising Medium's smart quotes and dashes
(SequenceMatcher over the publishable body, figure marks and comments excluded). The only blocks not in the draft are
Medium's own subscribe widget ("Get Glenn Stempeck's stories in your inbox", "Join Medium for free…", "Remember me…").
1. Literal `##`, `**`, backtick fences, raw `[text](url)`: **none.** All text blocks outside `<pre>`/code scanned for
   `^#{1,6} `, `**`, triple backticks, `](`, `[FIGURE`, raw `<img>/<p>/<h2>` tags and a leading `#`: 0 hits. Six H2
   section heads render as headings; `fable-implement`, `af attach supervisor`, `./quickdocker.sh owner/repo --name
   review`, `--name review --shell`, `af install --agents`, `af up` render as code (screenshots seg1–seg4).
2. Missing, duplicated or placeholder images, stray alt-text paragraphs: **none.** 3 `<figure>`s, 3 distinct Medium CDN
   assets (`1*H9Ou4j5cyVaIqN1JGQ-VVg.png` = the wall, `1*PSY9qV2wFhDiu0soQjht1g.png` = the pick dialog,
   `1*EcGMst7CRPYj4hFiKuA97Q.png` = the decided dialog), natural widths 699/680/680 px, each checked by element
   screenshot and in page order. No captions, empty alt, no alt-text or `[FIGURE …]` paragraph in the body. The two
   caption sentences ("That's my own factory…", "That's my answer to the release question above…") sit as body
   paragraphs under figures 1 and 3, as approved.
3. Subtitle as a body paragraph, or a stray leading `# `: **none.** The first body block after the title is the
   approved opening paragraph; the draft subtitle ("A decision ledger for autonomous Claude Code agents …") appears
   nowhere on the page, and no block starts with `#`.
4. Repo checks: **none outstanding.** `gh repo view --json homepageUrl` = this article. Topics (18) include every
   Positioning topic (claude-code, ai-agents, multi-agent-systems, agentic-ai), and
   `/search/repositories?q=topic:<t>+agentfactory` lists `stempeck/agentfactory` for each of the four.

Observations (operator choices, not defects; for the report and runbook calibration):
- No subtitle was set, so Medium's meta description falls back to the title + first paragraph (same as af-b6091b1a).
- Medium topics are the operator's 5: AI Agent, Agentic Ai, Agents, Decision Making, Ai Agents In Action (not the
  runbook's formula; second cycle running the operator picks their own).
- Title: the operator retitled again, a plain statement lifted from the opening line ("they need you to decide things
  ALL the time"), CAPS kept. Calibration for Phase 7.
- Medium's smart punctuation turned some spaced hyphens into em dashes; platform, not a copy change.

### URL 2 — Tier A: https://github.com/stempeck/agentfactory/releases/tag/v0.8.0
Latest, not draft or prerelease; tag `v0.8.0` → `772c2862` with a green check; assets 5 (2 tarballs + SHA256SUMS + 2
source archives; downloads verified at Step 17).
- **Found and fixed here:** GitHub release bodies render every source newline as `<br>`, so the hard-wrapped CHANGELOG
  prose came out with a ragged edge (51 `<br>` in the rendered body; v0.7.0 has the same, 36). Re-published the notes
  with soft wraps joined (`gh release edit --notes-file`): word sequence proven identical to the original notes
  (token diff empty), 80 → 28 lines, rendered body now 0 `<br>`, page body height 1958 → 1404 px.
1. Literal `##`, `**`, fences, raw `[text](url)`: **none** (rendered `body_html`, code spans excluded: heading markers
   0, `**` 0, fences 0, raw links 0, `[FIGURE` 0, TODO/FIXME 0). 4 `<h3>` sections, 14 list items, 60 code spans; the
   screenshot (rel-seg1/2, cache-busted after the edit) shows every command as code.
2. Missing, duplicated or placeholder images, stray alt text: **none** (the notes carry no images).
3. Subtitle as a body paragraph, stray leading `# `: **none** (the title is the release name; the body opens with the
   CHANGELOG intro paragraph).
4. Links: all 5 distinct hrefs return 200 (blob/v0.8.0 CHANGELOG.md, USING_AGENTFACTORY.md#decisions,
   USING_TOKENOMICS.md#sub-agent-model-routing, ADR-030, PR #157); no relative link left.

### URL 3 — Tier A: README on main, https://github.com/stempeck/agentfactory#6-answer-what-your-agents-ask-from-one-page
1. Literal `##`, `**`, fences, raw `[text](url)`: **none** (rendered README HTML from the API: all six counts 0; 16
   `<h2>`, 22 `<h3>`, 29 `<pre>`). Anchor `user-content-6-answer-what-your-agents-ask-from-one-page` present.
2. Images: **none missing or duplicated**: 4 badges (CI, release, Go version, license), each once; the release badge
   reads the new Latest.
3. Stray leading `# ` / misplaced subtitle: **none** (§6 screenshot: heading, two paragraphs, the two-line code block,
   the "Upgrading an existing factory: see Decisions" link).
4. Repo checks: as URL 1.

No findings needing the operator, so no search/replace pairs were posted; the one defect (release-note line breaks)
was on a Tier A surface and fixed directly. Diagnostics (screenshots, fetch dumps, HTML scans, the downloaded release
copy, notes previews, the earlier figure-capture screenshots in the agent scratch dir) and the paste vehicle
`cycle-af-2c7791e3-paste.html` were deleted from the working tree.

PHASE-6 VERDICT: PASS

## STEP-20 PHASE 7 — ledger and report (2026-12-27)

- `announced-ledger.md` has three new rows: the Medium flagship (operator's title, published URL), the Tier A docs
  refresh for #157 (PR #159) and the v0.8.0 release. There is also a cycle note (LinkedIn SKIP, operator's title, 5
  topics of their choosing, no subtitle; which decisions came through the Decisions page and which through GitHub), and
  "Untold backlog (updated cycle af-2c7791e3)" with the top 3. The previous backlog is kept as "Prior backlog (cycle
  af-48b34859)". Two claims were corrected before commit: the story approval came as a #158 comment, not via the page,
  and v0.4.0/v0.5.0 tags already carried their own headings, so "first release with its own heading" was dropped.
- `cycle-af-2c7791e3-report.md` covers what shipped, what the operator published, what was skipped and why, the
  operator-click items (optional Medium subtitle, no-API surfaces, #161), voice and channel calibration (title from the
  opening line, topics as suggestion, answers via the ledger), process notes (heading renamed pre-merge, release-page
  `<br>` fix, Medium verification, containment), the top 3 for next cycle, and a recrawl check around 2027-01-10.
- Standing Assets: the three live-embedded figures `cycle-af-2c7791e3-screen-{wall,pick,decided}.png` are declared
  in the runbook (the gate's cycle-image pattern covers `-diagram.png` only). Manifest gate prints
  "MANIFEST: all files accounted for".
- Persisted in committed mode. #159 had already merged, so the post-merge commits (deliver record, publish checklist,
  Phase 6 + paste-vehicle removal, this ledger/report/runbook update) go on a short
  `marketing/cycle-af-2c7791e3-state` branch off `main` `772c2862`, PR'd immediately. No CHANGELOG rename rides along
  this time: it was done on #159.

## STEP-21 — cleanup (2026-12-27)

- The state PR from Phase 7 is #163 (https://github.com/stempeck/agentfactory/pull/163), from
  `marketing/cycle-af-2c7791e3-state` off `main` `772c2862`. It was built by cherry-picking the four post-merge commits
  (rebase refused because of the uncommitted harness `CLAUDE.md` rewrite, and the shared stash stack is not used); its
  tree equals the working branch's.
- Manifest gate: "MANIFEST: all files accounted for" (the three figures were declared in Phase 7). No
  `cycle-*-paste.html` remains in `.marketing/` or anywhere in the worktree.
- The git-ignored agent-dir scratch is deleted: the release build tree and downloaded copy (assets already on the
  release and checksum-verified), Phase 6 screenshots and fetch dumps, audit/capture scripts, `fig-src/` (figure
  capture scripts and `md2paste.py`, already verbatim in the vault since 2026-12-14), the `make test` log, issue/PR
  body drafts, and stale `.agent-checkpoint.json`/`.claude`/`.runtime` shadows a 16:37 compaction left under
  `scratch/` (the live ones in the agent dir are current). `release-build.sh`/`release-notes.sh` are in the vault
  (2026-11-29); the new link rewrite + `unwrap.py` were saved verbatim first (2026-12-27T1741Z).
- Stash: the one entry, "wt-52363c-pr733-cruft-claudemd", belongs to another worktree's session (shared stack), so it
  is left alone. The working-copy edit to `agents/marketing-cycle/CLAUDE.md` is the harness's worktree path rewrite,
  not cycle work, and is left uncommitted.
