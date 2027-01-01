# approach.md — Continuous Marketing Runbook for agentfactory

**Hand-off guide.** You are taking over the marketing cycle for agentfactory. This document is
the complete process: exact commands, decision criteria, platform traps, and what "done" looks
like. It was written by the engineer who ran the first cycle (2026-07-11/12); every warning in
here is a scar, not a hypothetical. Follow the steps in order. When a step says HOLD, you hold.

## 0. Standing context (read once, verify every cycle)

- **Operator:** Glenn Stempeck. GitHub `stempeck` (active; `gstempeck` is his work-connected
  account — never touch it, never cross-link from it). Medium `@glennstempeck`. LinkedIn
  `/in/glenn-stempeck/`.
- **Repo:** github.com/stempeck/agentfactory. Branch protection on main. You open PRs;
  ONLY the operator merges them. Never merge a PR, never push to main — no exceptions,
  regardless of urgency or CI status.
- **Review surface = GitHub, always (learned cycle-af-d7166cc1).** The operator reviews ALL
  cycle output — Tier A changes AND Tier B drafts — on GitHub, via a **PR** (or an issue that
  contains the content inline). He will NOT open files in an agent worktree/branch. His words:
  "I'm not going to go into the agent branch, it needs to communicate what I need via PR or
  Github issues." So: push the branch and open the review PR EARLY (at the draft-approval gate),
  present the drafts IN the PR (inline), and take his READY/EDITED/SKIP + edits as PR replies or
  pushes. NEVER ask him to edit a `## Operator Decision` form inside a worktree file.
- **Auth preflight:** `gh api user -q .login` must return `stempeck`. Repo edits need `repo`
  scope; profile edits need `user` scope. If a call 404s with a scope hint, tell the operator to
  run `gh auth refresh -h github.com -s <scope>` — you cannot do the browser dance for him.
- **This directory (`.marketing/`) is committed to the repo** — committed mode, detected
  2026-07-12 by the formula's `git check-ignore` test. The cycle records must survive
  container rebuilds and travel with clones. This repo is public, so everything in here
  is public, drafts included.
- **No API exists** for: profile pinned items (GraphQL schema has no mutation — verified by
  introspection), social-preview upload. Those are operator-clicks; put them in the report, not
  in your todo loop.

## 1. THE LAW: two tiers, one voice

**Tier A (you act):** anything on GitHub surfaces Glenn owns — README, docs, CHANGELOG,
releases, issues, topics, description, homepage, profile-repo README. Ship it autonomously via
branch → PR → CI → merge.

**Tier B (you draft, Glenn publishes):** anything appearing under Glenn's name off-GitHub —
LinkedIn, Medium, HN, Reddit, PRs to repos he doesn't own. You produce paste-ready drafts and
mechanics support. You never post, never schedule, never "just this once."

**Voice (the rule that got relearned twice):** Glenn's words are canonical. On text he wrote,
you fix ONLY spelling, broken grammar, and literal-markdown rendering — then enumerate every
change you made so he can audit you. You do NOT smooth his cadence. Concretely, his register:
spaced hyphens " - " (never em dashes), "=" shorthand, CAPS for emphasis, parenthetical asides,
and-chained long sentences, question hooks, Q&A rhythm ("Crash? It resumes."), closers like
"Happy to help" and "Learn it, Live it, Share it!". Polished parallel triads and tidy aphorisms
are DEFECTS in his content — they read as AI and undercut the "I built this" claim. When he
edits your draft, his edit becomes the new calibration source. Before drafting anything, reread
his latest published finals (cycle-1-linkedin.md top block, the live Medium article).

**Voice calibration — 2026-09-22 (PR #114 review, cycle af-d7166cc1).** Glenn's inline review of the
token-economics drafts is now the sharpest voice signal we have. What he cut, and the standing rule:
- NO self-congratulatory emotion attached to features — "the part I'm proudest of," "my favorite
  thing in the release," "the honesty valve." He named it "randomized happiness" and "AI slopping
  emotions alongside environment variables." Features earn their place by WHY they exist and what the
  operator gets, not by how the author feels about them.
- NO celebrating non-features — a "What it won't do" section, "honest about what it can't measure,"
  the null-vs-zero pitch. "We did nothing and were honest about it" is not a win. State a genuine limit
  once, inline, as an operator benefit ("stays out of your way on cloud") — never as its own set piece.
- NO reused signature framings — "in my factory of AI agents" is spent; don't open every piece with it.
- LEAD with the switches an operator actually types and the outcome they get. For this release that was
  `af telemetry on` / `af tokenomics on` / `af improvement on` + `af telemetry compare`: collect the
  numbers, spend them to run leaner, prove a change helped.
- SHOW IT. He wants real screenshots/output of outcomes ("the amazing outcomes we get TODAY"), not
  prose generalities and buzzwords. Capture live command output; render figures on approval.

**Voice calibration — 2026-11-01 (PR #129 review, cycle af-a6b105d1).** Glenn answered EDITED with five
inline review comments on the security draft — direction plus his own prose, not a replacement text.
Standing rules:
- SECURITY IMPLICATIONS FIRST. Reproducibility and drift are the means; the point is that agents holding
  your credentials are not running on packages that are "old and outdated, and subject to CVE's". Ask
  his question in the hook and answer it with the verified mechanism.
- His review prose IS copy. Lift it verbatim (mechanics-only), dropping reply-to-you openers like
  "Agree it's a trust problem." His framing: agents need a blueprint (formulas, personas) AND the most
  secure environment possible while keeping the freedom to do their job; fewest and safest packages,
  pinned, updated whenever a CVE could hit us; agentfactory enforces the blueprints, the container
  enforces good security practice.
- NO operator-facing diagnostic commands. `quickstart.sh --check` and the like belong to the `manager`
  agent: "If we have to know about commands to operate the factory, we've already failed the human
  operator." The win a human sees is `af install --agents` and USING agentfactory.
- NO limits, gotchas, counter-arguments or "worth saying plainly" asides ("Who asked? Who cares?").
  Focus on what people CAN DO. In public copy, honesty = never overclaim (precise wording; omit what
  can't be verified), not disclaimers. Supersedes the 2026-09-22 "state a genuine limit once, inline"
  allowance and the "honest limitations" beat in Step 4.

**Voice calibration — 2026-12-27 (PR #159 review and Decisions-page answers, cycle af-2c7791e3).** Glenn
answered EDITED twice with direction, not replacement text (three inline comments, then a Decisions-page
answer), and READY on revision 3. Standing rules:
- TELL THE ENTIRE STORY, WITH REAL STATE. An empty-state screenshot isn't the story. Show each step of the
  flow with real data (here: the page with real open decisions, the dialog with several options, the
  decided record). When a figure needs real state only he can create, ask him for it ("I made a decision so
  that you can now capture the decision screenshot") and never stage it.
- NO fixes to bugs introduced while building the same feature (a session token "no one ever used"). Not
  article material. The CHANGELOG may keep a line that is a real change since the last release.
- SECURITY FRAMING ONLY WHERE SECURITY IS THE STORY. "packages my agents run on while they hold my
  credentials" on a pin bump in a feature article was "tmi". The 2026-11-01 "security implications first"
  rule applies when security is the flagship.

**Honesty:** verify every URL, flag, command, and number against code or a live fetch before it
enters content; omit and flag what you can't verify. State limitations plainly. Be precise, not
harsh, about other tools ("no workflow-aware crash recovery", not "no crash recovery" — Claude
Code resumes sessions; it doesn't resume your place in a procedure). Limitations belong in records
and PRs to Glenn, not in public copy (Voice calibration 2026-11-01). Never manufacture activity.
Skip venues whose bar isn't met (awesome-go wants coverage badges) instead of burning the
one-shot submission.

## 2. The cycle

Trigger: each release tag, or monthly, whichever first. A cycle that finds nothing story-worthy
ends after Step 2 with an audit report — never invent a story.

### Step 1 — Audit & delta detection

1. Snapshot: `gh repo view stempeck/agentfactory --json description,repositoryTopics,latestRelease,homepageUrl`
   and `gh api graphql` for pinnedItems. Diff against last cycle's audit file.
2. Mine development: `git log <last-cycle-tag>..HEAD --oneline` + merged PR titles. Read
   CHANGELOG.md for what's already recorded.
3. Diff against `announced-ledger.md` (feature → where told → date → URL). Everything in the log
   but not the ledger is the **untold list** — expect it to be long; that's the backlog, not the
   assignment.
4. Claim-verification pass on public docs: for every command/flag/count the README and docs
   assert, grep the source (`internal/cmd/`, `internal/cmd/install_formulas/`). Stale claims go
   on the Tier A fix list. (First cycle caught: formula table said 5, code ships 19; a manual
   .gitignore step the installer already automates.)
5. Write `cycle-NN-audit.md` in this directory: new / stale / story-worthy.

**Exit:** audit file exists; untold list enumerated; every stale claim has a fix note.

### Step 2 — Select the story (HOLD for operator)

Rank untold features by: (a) user pain it kills, (b) 60-second demonstrability, (c) fit to
target phrases (multi-agent orchestration, Claude Code, autonomous agents), (d) audience reach.
Pick ONE flagship + supporting refresh items. Present pick and rationale to Glenn. **HOLD until
he confirms or reorders — his reorder is final.** If nothing ranks: say so, write the report,
end the cycle.

### Step 3 — Tier A refresh

1. Branch (never commit to main directly). Update README/docs/CHANGELOG for the selected
   features; verify each command against source *before* writing it.
2. Release only at a meaningful boundary: semver tag + themed notes
   (`gh release create vX.Y.Z --target main --title ... --notes ...`).
3. File real issues from real gaps (docs/architecture/gaps.md is a legitimate source); label
   good-first-issue only when genuinely scoped.
4. `gh pr create`, then `gh pr checks <n> --watch`; when green, notify the operator on the
   PR and HOLD — the operator merges, never you.
5. Confirm standing surface: topics ≥ the core set, badges render, description/homepage intact
   (the monthly visibility-health workflow alarms on drift; don't duplicate it, just don't
   break it).

**Exit:** PR merged, CI green, release (if cut) live, no stale claim from Step 1 survives.

### Step 4 — Tier B drafting (voice-critical)

1. Recalibrate: reread Glenn's newest published finals FIRST. Not optional.
2. **Medium article** (flagship story): title sells the destination or forces a double-take
   with a number ("95% reliable agents give you 86% reliable workflows"); if the title claims a
   number, the body must land that exact number. Subtitle carries the search phrases (~140
   chars before feed truncation). Body: failure-mode hook → what shipped → what the operator can
   DO with it → repo link → motto close (no limitations set piece — Voice calibration 2026-11-01). Export any diagram as PNG: screenshot GitHub's Mermaid render
   (watch for label collisions in the render — fix the diagram first, don't ship an occluded
   label).
3. **LinkedIn post**: 150–200 words, question hook, PLAIN TEXT — LinkedIn renders no markdown;
   any `*emphasis*` ships as literal asterisks. Blank lines between short paragraphs. Ends with
   a genuine question + "Happy to help."
4. Every draft starts with an HTML-comment DRAFT header and lands in this directory. **HOLD:**
   Glenn edits; incorporate his edits verbatim (mechanics-only fixes, enumerated); his version
   supersedes yours in the file, with your prior text preserved below as reference.

**Exit:** drafts marked ready by Glenn, not by you.

### Step 5 — Publish support (Glenn clicks, you handle mechanics)

Sequencing matters — each artifact feeds links to the next:

1. **LinkedIn post** goes out (repo link; lnkd.in shortening is his habit — fine).
2. **Medium**: Medium IGNORES pasted markdown — raw `##`/`**`/fences will ship as visible
   garbage. Provide the rich-text vehicle: render the article to a local HTML file (semantic
   h2/strong/a/pre/code, image via relative src), `open` it, have him select-all → copy → paste
   over the story body. Then: subtitle via the small-T style (it's also Google's meta
   description), exactly 5 topics (formula: 2 precise [AI Agents, Claude] + 1 giant reach
   [Artificial Intelligence] + 2 professional framing [Software Engineering, Agentic AI]),
   verify the image survived the paste, and check no `# ` or alt-text strays rode along.
3. **Repo homepage** → the live article URL: `gh repo edit stempeck/agentfactory --homepage <url>`.
4. Post-publish edits keep the same URL — deliver fixes as exact "search for / replace with"
   pairs he can run in Medium's editor.

### Step 6 — Verify the published surface

Fetch AND screenshot every published page (text-fetch alone missed the raw-markdown disaster
once — screenshots don't lie). Look for: literal `##`/`**`, raw `[text](url)`, backtick fences
as text, missing/duplicated images, stray alt text, subtitle sitting as a body paragraph.
Confirm via API: metadata intact, repo indexed under its topics
(`gh api '/search/repositories?q=topic:claude-code+agentfactory'`). Delete your screenshot
artifacts from the repo tree afterward.

### Step 7 — Ledger & report

Update `announced-ledger.md` (feature → venue → date → URL). Write the cycle report: shipped
autonomously / published by Glenn / skipped and why / top 3 candidates for next cycle. Queue the
+2-week search check (`"Glenn Stempeck" github`, topic pages).

**Cycle is done when:** report written, ledger current, no HOLD outstanding, no diagnostic
files left in the working tree.

## 3. Known failure modes (all hit once already)

| Symptom | Cause | Fix |
|---|---|---|
| `gh api PATCH /user` → 404 + scope hint | token lacks `user` scope | operator runs `gh auth refresh -s user`; you re-run |
| PR "base branch policy prohibits merge" | branch protection | `gh pr merge --squash --admin` after green CI |
| SVG→PNG renders square/zoomed | qlmanage thumbnails are square | wrap art in a square canvas SVG, render, `sips -c` center-crop |
| Published Medium page shows `##`, `**`, raw links | markdown pasted as plain text | rich-text HTML vehicle, repaste body |
| Draft file lost content after your edit | this dir has no git history | additive replacement only; keep superseded text as reference |
| Edit tool rejects: "file modified since read" | Glenn edited while you worked | re-read, apply against HIS text; his edits win |
| Your rewrite "sounds like AI" | you smoothed his cadence | revert to his words; mechanics-only; enumerate changes |
| Operator: "am I supposed to reach into the worktree?" | you pointed him at a worktree file path for review | push the branch, open a PR, present the content IN the PR; deliver ALL review on GitHub, never a worktree path (cycle-af-d7166cc1) |

## Machine-read sections (marketing-cycle v2 compatibility)

The generic formula greps the exact headers below. Content mirrors §0–§2 above.

## Operator
Glenn Stempeck — GitHub `stempeck`. Medium `@glennstempeck`. LinkedIn `/in/glenn-stempeck/`.

## Repository
stempeck/agentfactory — multi-agent orchestration CLI for Claude Code. AGPL-3.0.

## Positioning
Target phrases: multi-agent orchestration, Claude Code, autonomous agents, agentic workflows.
Primary discovery topics: claude-code, ai-agents, multi-agent-systems, agentic-ai.
Audience: Claude Code practitioners; hiring evaluators reading the operator's name.

## Channels
Medium (long-form; ignores pasted markdown — use the rich-text HTML vehicle; subtitle via
small-T; 5 topics: 2 precise + 1 giant + 2 professional). LinkedIn (short-form; renders no
markdown — plain text only; lnkd.in links are fine).

### homepage-allowlist
https://medium.com

## Voice
See §1 "The voice law" above — spaced hyphens " - ", "=" shorthand, CAPS emphasis,
parenthetical asides, and-chained sentences, question hooks, Q&A rhythm, "Happy to help",
"Learn it, Live it, Share it!". Calibration sources: cycle-1-linkedin.md top block,
the live Medium article.

Cycle-2 calibration update (2026-08-03): the operator EDITED the cycle-2 LinkedIn draft to
be markedly SHORTER — his note: "too long ... keep it short and concise or no one will read it
or everyone will suspect its AI written." LinkedIn posts should be tight (his cycle-2 final is
~140 words, three short paragraphs + a two-link footer "Read more: <article> | Get it: <repo>"),
not the 180-200 word range. New calibration sources: cycle-af-50cdad6b-linkedin.md (his edited
version, short-form) and cycle-af-50cdad6b-medium.md (approved as written, long-form).

Cycle af-a6b105d1 calibration update (2026-11-01): the operator EDITED via PR #129 inline review —
security implications first (stale packages, CVEs), his review prose lifted verbatim as copy, no
operator-facing diagnostic commands (`--check` is manager-level; `af install --agents` is the win), no
limits/gotchas/"worth saying plainly" asides — focus on what people CAN DO. Full rules in §1 "Voice
calibration — 2026-11-01". New calibration source: cycle-af-a6b105d1-medium.md (his reconciled text).

Cycle af-2c7791e3 calibration update (2026-12-27): EDITED by direction (PR #159 inline review, then a
Decisions-page answer), READY on revision 3: tell the entire story with real screenshots of real state at
each step, no in-feature bug fixes in articles, security framing only when security is the story. Full rules
in §1 "Voice calibration — 2026-12-27". New calibration source: cycle-af-2c7791e3-medium.md revision 3, and
the live article, whose title he changed at publish (recorded at Phase 6).

## Claim Verification Map
Commands/flags: grep `internal/cmd/`. Shipped formulas: count `internal/cmd/install_formulas/`.
Skills: `.claude/skills/`. Test command: `make test` (never `make test-integration` locally).
Agent roles and template fallback (what an agent is for, what it falls back to):
`internal/templates/roles/<role>.md.tmpl`, `internal/templates/identity.go` (RenderIdentity),
`internal/cmd/seed_configs.go` (builtinRoleEntries), `.agentfactory/startup.json` `agents`.
Build: `go build ./...`.

## Verification Capability
Screenshots available (Playwright browser tools on this Mac).

## Privacy Mode
Explicit operator choice (2026-07-12): artifacts are committed and ride cycle PRs. This
repo is public, so everything in `.marketing/` is public, drafts included.
Privacy-Decision: COMMITTED

## Standing Assets
Files here that no formula step produces, declared deliberately (the cleanup manifest
gate fails any undeclared file):
- social-preview.png (committed — repo social-preview image source)
- social-preview.svg (committed — editable source for the above)
- architecture-diagram.png (committed — cycle-1 diagram export, predates cycle-N-diagram.png naming)
- cycle-af-c967c569-screen-agentdetail.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-dispatch.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-floor.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-formulas.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-prototypes.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-settings.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-sling.png (committed — cycle-3 console-tour screenshot)
- cycle-af-c967c569-screen-telemetry.png (committed — cycle-3 console-tour screenshot)
- cycle-af-91fe0795-screen-plugin-verify.png (committed — cycle af-91fe0795 Medium figure, live-embedded)
- cycle-af-91fe0795-screen-gateway-auth.png (committed — cycle af-91fe0795 Medium figure, live-embedded)
- cycle-af-91fe0795-screen-models-check.png (committed — cycle af-91fe0795 Medium figure, live-embedded)
- cycle-af-d7166cc1-telemetry-report.png (committed — cycle af-d7166cc1 Medium figure source; retro-declared)
- cycle-af-d7166cc1-tokenomics-status.png (committed — cycle af-d7166cc1 Medium figure source; retro-declared)
- cycle-af-a6b105d1-screen-convergence.png (committed — cycle af-a6b105d1 Medium figure: real convergence.json render, to live-embed; delete at cleanup only if the operator SKIPs Medium at GATE 4)
- cycle-af-b6091b1a-screen-sling.png (committed — cycle af-b6091b1a Medium figure, live-embedded: web console Sling screen with rapid-soldesign-engineer selected)
- cycle-af-48b34859-screen-refusal.png (committed — cycle af-48b34859 Medium figure: real `af remoteonly` hook verdicts + status, captured in a scratch factory; the draft was SKIPped (not posted) and is kept for reuse as next cycle's top candidate)
- cycle-af-2c7791e3-screen-wall.png (committed — cycle af-2c7791e3 Medium figure 1, live-embedded: the Decisions page in the operator's running console with two real open decisions)
- cycle-af-2c7791e3-screen-pick.png (committed — cycle af-2c7791e3 Medium figure 2, live-embedded: the decision dialog for af-dbd3b326 with three options and what each implies)
- cycle-af-2c7791e3-screen-decided.png (committed — cycle af-2c7791e3 Medium figure 3, live-embedded: the decided record for af-dbd3b326, answer → mail af-6e2a70ea → acknowledged)
- cycle-af-d58272f2-screen-prove.png (committed — cycle af-d58272f2 Medium figure 1: the real output of `singularity.py --state ../ledger prove | tail -25`, run from a throwaway git repo, ending "92 of 92 known cases judged correctly. Ruler d1d03b9ffb43.")
- cycle-af-d58272f2-screen-claim.png (committed — cycle af-d58272f2 Medium figure 2: singularity's own tmux screen in cycle af-dced6ce5 while it registered claim s001 against 50565df295be, saved read-only at its step change and rendered verbatim with its colours, rows 351-380 of the saved pane)
- cycle-af-d58272f2-screen-judges.png (committed — cycle af-d58272f2 Medium figure 3: the "How it was tested" section of singularity's PR #170, captured read-only from github.com in headless Chromium at 2x: probe failed 3 of 3 before / passed 3 of 3 after, "3 of 3 blind judges chose it, worth 1.67 of 10", and the three judges' words)
- cycle-af-d58272f2-screen-pr.png (committed — cycle af-d58272f2 Medium figure 4: singularity's first pull request, #170 "The ruler's proof test no longer fails when the host is slow" (closes #169), title, branches, opening, Objective and Problem, captured the same way; GitHub shows it under the shared gh login `stempeck`)
  <!-- The four cycle-af-d58272f2 figures: the operator approved revision 3 (READY, #167) and then chose not to publish it
       (mail af-7072fc49). The draft and these figures are kept for reuse as next cycle's top candidate. -->
  <!-- The 8 cycle-3 screenshots are real Playwright captures produced by Phase 4/6 (operator
       directed actual screens, #105) and embedded in the live Medium article; they're declared
       here only because the cleanup manifest gate's cycle-image pattern recognizes
       `cycle-*-diagram.png` but not the `-screen-*.png` naming this cycle used. Formula-improvement
       filed: teach the gate a `cycle-*-screen-*.png` (or general `cycle-*.png`) pattern so future
       console-tour cycles don't accrete per-cycle screenshot lines here.
       Same gap hit cycle af-91fe0795 (3 `-screen-*.png` Medium figures) and surfaced two
       pre-existing undeclared figure PNGs from cycle af-d7166cc1 (telemetry-report, tokenomics-status),
       now retro-declared. The regenerable paste vehicle cycle-af-d7166cc1-paste.html — a prior-cycle
       straggler that escaped its own Phase-6 cleanup — was deleted here, not declared. cycle-*-paste.html
       files are NEVER declared here: they are regenerable paste vehicles, deleted at Phase 6 / cleanup. -->


## Sign-off
Blank the line below to force re-approval of this runbook before the next cycle.
Runbook-Decision: APPROVED
